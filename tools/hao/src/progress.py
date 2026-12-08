"""Backend commands seen through the console: their output goes to a log file, the screen gets steps in plain words.

hao's backends (golden-run --stage-kit, golden-assemble.sh and golden-image.py, the stick writer) print what they do
for developers: commands, JSON dumps, diskutil chatter. Runner runs such a command with its output going to the log
file only, and renders what it understands:

  STEP NAME                  golden-image.py's steps (LAYERS, "recipe NAME", "overlay NAME", "post NAME") and
                             golden-pristine.sh's sub-steps, as numbered phases and one line per step
  + COMMAND                  golden-run's commands while it stages a kit, as what is being prepared
  @hao {JSON}                an event any backend may print (the interface agreed with builder):
                               {"ev": "step", "name": NAME}                         as STEP NAME
                               {"ev": "progress", "done": N, "total": M, "unit": "bytes"|"files"|"%"}
                               {"ev": "item", "text": TEXT, "ok": true, "level": "steps"}
                               {"ev": "note", "text": TEXT}
                               {"ev": "stop", "what": ..., "why": ..., "cause": ..., "options": [...]}

Runner(c, command) is called like subprocess.call(argv) and returns the exit status, so a backend that takes a run=
function takes it unchanged. On a terminal the current step has a spinner and its time, redrawn in place; elsewhere a
"still working" line comes every 30 s. At --quiet the install is one bar with the phase's name.
"""
import collections
import datetime
import json
import os
from pathlib import Path
import queue
import re
import subprocess
import signal
import threading
import time

RATE_SECONDS = 10                 # the measuring time before a rate or a time left is shown
LONGEST_ESTIMATE = 24 * 3600      # a longer time left comes from a stall, not a measurement: not shown

# One ordered definition for the install plan, live screen and event log.
Phase = collections.namedtuple('Phase', 'title note steps finished')
INSTALL = (
    Phase('Partitioning the disk', 'Prepare the disk for macOS.', ('layout',), 'Partitioned the disk'),
    Phase('Copying macOS 27', 'Copy the operating system to the disk.',
          ('golden-system', 'group-volumes'), 'Copied macOS 27'),
    Phase('Adding support for this Mac', 'Install the drivers this Mac needs.',
          ('golden-finalize', 'boot-and-esp', 'hardware'), 'Added support for this Mac'),
    Phase('Building the kernel', 'Prepare the core of macOS and its drivers.',
          ('recipe darwin27-kernel',), 'Prepared the kernel'),
    Phase('Applying fixes', 'Adapt macOS to run on this Mac.', ('recipe', 'overlay'), 'Applied fixes'),
    Phase('Building system libraries', 'Prepare the libraries used by macOS and apps.',
          ('cache-build', 'cache-install'), 'Prepared system libraries'),
    Phase('Finishing the system', 'Check and save the installed system.', ('snapshot',), 'Finished the system'),
    Phase('Making the disk bootable', 'Set up the disk to start this Mac.',
          ('posts', 'post', 'efi-bundle'), 'Made the disk bootable'),
)
SAY = {step: phase.note for phase in INSTALL for step in phase.steps}
SAY.update({
    'tools': 'Preparing the installer',
    'golden-data': 'Preparing your data folders',
    'golden-firmlinks': 'Connecting the system and data folders',
    'tahoe-extensions': 'Installing drivers',
    'intel-kdk': 'Installing drivers',
    'darwin27-kernel-file': 'Preparing the core of macOS',
    'tahoe-native': 'Installing system programs',
    'recipe golden-gate-userspace': 'Preparing system programs',
    'recipe golden-gate-native-identities': 'Preparing app compatibility',
    'recipe hao-runtime': 'Adding support for apps',
})
STAGE = (   # golden-run --stage-kit's "+ COMMAND" lines, in the words the screen uses
    (r'inputs\.sh', 'every input checked against its sha256'),
    (r'minimal-native', 'Tahoe\'s Intel system programs'),
    (r'minimal-extensions', 'Tahoe\'s Intel kernel extensions'),
    (r'minimal-boot', 'Intel boot files'),
    (r'minimal-driverkit', 'Tahoe\'s DriverKit drivers'),
    (r'minimal-recovery', 'Recovery files'),
    (r'oclp-hardware', 'OCLP\'s legacy hardware files'),
    (r'build-efi\.py', 'OpenCore for this Mac'),
    (r'metallib|shader', 'Metal libraries'),
)
ERROR = re.compile(r'(error|failed|refused|exception|cannot|could not|not found|no such)', re.I)
NOISE = re.compile(r'^(\+ |INFO:|\{|\[|Volume |Started |Finished |Waiting |Unmounting|Mounting)')


def output_log(command, now=None, env=None):
    """Where COMMAND's backend output goes: the stick's logs folder when run from the stick (a Recovery's own disk
    is gone after a restart), else the command logs folder (src/report.py)."""
    env = os.environ if env is None else env
    stamp = (now or datetime.datetime.now()).strftime('%Y%m%d-%H%M%S')
    if env.get('HAO_STICK'):
        folder = Path(env['HAO_STICK']) / 'logs'
    else:
        import report
        folder = report.log_dir(env)
    return folder / ('%s-%s.log' % (command, stamp))


def tree_size(path, seen=None, shared=None):
    """(files, bytes) under PATH, symlinks not followed; (0, 0) when it is not there. A hard link's bytes count once;
    with SHARED (a set), a file under inputs/ counts once across calls (recipes share input rows, and the USB
    installer carries each once)."""
    files = size = 0
    seen = set() if seen is None else seen
    base = str(path)
    for root, dirs, names in os.walk(base):
        for n in names:
            full = os.path.join(root, n)
            try:
                st = os.lstat(full)
            except OSError:
                continue
            files += 1
            if st.st_nlink > 1:
                if (st.st_dev, st.st_ino) in seen:
                    continue
                seen.add((st.st_dev, st.st_ino))
            if shared is not None:
                rel = os.path.relpath(full, base)
                if rel.startswith('inputs' + os.sep):
                    key = (rel, st.st_size)
                    if key in shared:
                        continue
                    shared.add(key)
            size += st.st_size
    return files, size


def used_bytes(path):
    """Bytes in use on the volume mounted at PATH, or None when nothing is mounted there."""
    try:
        if not os.path.ismount(str(path)):
            return None
        st = os.statvfs(str(path))
    except OSError:
        return None
    return (st.f_blocks - st.f_bfree) * st.f_frsize


def recipe_folders(share):
    """{recipe: (files, bytes)} of a kit's hooks/NN-NAME and post/NN-NAME folders (what each recipe brings); an input
    row two recipes share counts for the first."""
    out, seen, shared = {}, set(), set()
    for sub in ('hooks', 'post'):
        base = Path(share) / sub
        if not base.is_dir():
            continue
        for d in sorted(base.iterdir()):
            if d.is_dir() and '-' in d.name:
                name = d.name.split('-', 1)[1]
                f, b = tree_size(d, seen, shared)
                of, ob = out.get(name, (0, 0))
                out[name] = (of + f, ob + b)
    return out


def pack_line(c, pack, files, size, extra=''):
    """The mockups' pack line: P(pack, 24), then its files (the size is in the events and the log)."""
    return '%-24s%s files%s' % (pack_name(pack), format(files, ','), extra)


TOP = Path(__file__).resolve().parents[3]
_DECLARED = {}


def declared(recipe, top=None):
    """[(path, origin, spec or None)] the recipe declares (patch.json "files", pipeline/patches.py), [] when none."""
    top = Path(top or TOP)
    if top not in _DECLARED:
        import contextlib
        import io
        import runpy
        by = {}
        try:
            with contextlib.redirect_stdout(io.StringIO()):
                patches = runpy.run_path(str(top / 'pipeline' / 'patches.py'))
                rows = patches['declared_files'](str(top / 'patches'))
                spec = runpy.run_path(str(top / 'src' / 'host-tools' / 'edit-engine' / 'src' / 'spec.py'))
        except (OSError, ValueError, KeyError, SyntaxError, SystemExit):
            rows, spec = [], None
        for name, rev, _, path, origin, sp, entry in rows:
            by.setdefault(name, []).append((path, origin, sp, rev))
        _DECLARED[top] = (by, spec)
    return _DECLARED[top][0].get(recipe, []), _DECLARED[top][1]


ORIGIN_KIND = {'apple': 'apple', 'ventura': 'apple', 'tahoe': 'tahoe', 'oclp': 'oclp', 'hao': 'hao'}


def edit_nodes(c, recipe, top=None):
    """[(label, [children])] for each file RECIPE declares: origin, every edit (bytes, asm, why) and signing; then
    one node for its whole files. Labels carry the palette's colours."""
    rows, S = declared(recipe, top)
    if not rows or S is None:
        return []
    out = []
    for path, origin, sp, rev in rows:
        if not sp:
            continue
        o = sp['origin']
        kids = [('origin  ' + c.paint(ORIGIN_KIND.get(o.get('kind'), 'dim'), S['origin_text'](o)), [])]
        n = len(sp['edits'])
        for i, e in enumerate(sp['edits'], 1):
            detail = []
            if e['kind'] == 'literal':
                before, after = S['hexbytes'](e['find']), S['hexbytes'](e['replace'])
                detail.append(('bytes  ' + ' '.join(c.paint('bad', '%02X' % b) if j < len(after) and after[j] != b
                                                    else '%02X' % b for j, b in enumerate(before)), []))
                detail.append(('   →   ' + ' '.join(c.paint('ok', '%02X' % b) if j < len(before) and before[j] != b
                                                    else '%02X' % b for j, b in enumerate(after)), []))
            if e.get('asm'):
                detail.append(('asm    %s  →  %s' % (e['asm']['before'], e['asm']['after']), []))
            detail.append(('why    ' + c.paint('dim', e['reason']), []))
            kids.append(('edit %d/%d  %s  %s' % (i, n, c.paint('bold', e['id']), c.paint('dim', S['edit_summary'](e))),
                         detail))
        kids.append(('sign    ' + S['sign_text'](sp.get('sign')), []))
        out.append((c.paint('bar', path), kids))
    whole = [o for _, o, sp, _ in rows if not sp]
    if whole:
        kinds = collections.Counter(S['origin_text'](o) for o in whole)
        out.append((c.paint('dim', '%d whole file%s from %s' % (len(whole), '' if len(whole) == 1 else 's', ', '.join(
            k + (' ×%d' % v if v > 1 else '') for k, v in kinds.most_common()))), []))
    return out


def show_edits(c, recipe, top=None, pack=None):
    """--show-edits: RECIPE's declared files and every edit to them (the mockups' level 4); a tree on a Rich
    terminal (recipe -> file -> edit -> bytes, asm, why), else indented lines."""
    nodes = edit_nodes(c, recipe, top) if c.at('edits') else []
    if not nodes:
        return
    plain = []

    def flat(items, depth):
        for label, kids in items:
            plain.append('  ' + '    ' * depth + label)
            flat(kids, depth + 1)
    plain.append('')
    plain.append('  ' + c.paint('bold', recipe) + ('  ' + c.paint('dim', pack_name(pack)) if pack else ''))
    flat(nodes, 1)

    def tree():
        from rich.text import Text
        from rich.tree import Tree
        from rich.padding import Padding
        root = Tree(Text.from_ansi(c.paint('bold', recipe) + ('  ' + c.paint('dim', pack_name(pack)) if pack else '')),
                    guide_style=c.style('dim'))

        def add(node, items):
            for label, kids in items:
                add(node.add(Text.from_ansi(label)), kids)
        add(root, nodes)
        return Padding(root, (1, 0, 0, 2))
    c.block(tree, plain, 'edits')


def pack_table(c, rows):
    """The packs applied: a table on a Rich terminal (pack, recipes, files, size, edits, ✓), else one line each."""
    import console_ui as console
    plain = [console.at_column('  ' + (pack_line(c, pack, files, size) if files else '%-24s%d recipe%s' % (
        pack_name(pack), len(names), '' if len(names) == 1 else 's')), c.col()) + c.ok
        for pack, names, files, size, edits in rows]

    def table():
        from rich.table import Table
        from rich import box
        t = Table(box=box.SIMPLE_HEAD, show_edge=False, pad_edge=False, padding=(0, 2), header_style=c.style('dim'))
        for name, just in (('pack', 'left'), ('recipes', 'right'), ('files', 'right'), ('size', 'right'),
                           ('edits', 'right'), ('', 'left')):
            t.add_column(name, justify=just, no_wrap=True)
        for pack, names, files, size, edits in rows:
            t.add_row(pack_name(pack), str(len(names)), format(files, ',') if files else '',
                      console.human_size(size) if files else '', format(edits, ',') if edits else '',
                      console.Text_ok(c))
        from rich.padding import Padding
        return Padding(t, (0, 0, 0, 2))
    c.block(table, plain)


def pack_name(pack):
    return 'other fixes' if pack in (None, '', '(no pack)') else pack


class Runner:
    """run(argv) -> exit status, like subprocess.call; see the module text."""

    def __init__(self, c, command, groups=None, log=None, popen=subprocess.Popen, env=None):
        self.c, self.command, self.popen = c, command, popen
        self.groups = groups or {}
        self.log = Path(log) if log else None
        self.env = env
        self.tail = collections.deque(maxlen=40)
        self.error = None            # the last line that reads like an error
        self.stop = None             # an "@hao stop" event's fields
        self.summary = {}            # what the last line counts: files from packs, kernel repairs
        self.asm = None
        self.view = None

    def pack_of(self, recipe):
        for pack, names in self.groups.items():
            if recipe in names:
                return pack
        return None

    def logfile(self):
        """The backend log: appended, never through a symlink, 0600 in a 0700 folder; when that folder cannot be
        used, a new private folder of this run (never a shared name in /tmp)."""
        import safety as SAFE
        import tempfile
        if self.log is None:
            self.log = output_log(self.command)
        try:
            return SAFE.open_log(self.log)                       # in its pinned folder (SAFE.Folder.open_log)
        except OSError:
            self.log = Path(tempfile.mkdtemp(prefix='hao-logs-')) / self.log.name
            return SAFE.open_log(self.log)

    def view_for(self, argv):
        words = [str(x) for x in argv]
        if self.command == 'create-installer' and getattr(self.c, 'build_task', None) is not None:
            if any(w.endswith('/installer-boot/prepare') for w in words):
                return InstallerBuild(self, phase='startup')
            return InstallerBuild(self, phase='kit' if '--stage-kit' in words else 'inputs')
        if any(w.endswith('golden-assemble.sh') for w in words):
            at = next(i for i, w in enumerate(words) if w.endswith('golden-assemble.sh'))
            return Assembly(self, kit=words[at + 1] if len(words) > at + 1 else None,
                            local=words[at + 2] if len(words) > at + 2 else None)
        if '--stage-kit' in words:
            return Kit(self, words)
        if '--collect-kit' in words:
            return Single(self, 'keep the sealed system images for the next build', level='files')
        return Single(self, ' '.join(Path(words[0]).name.split() + words[1:2]), level='files')

    def __call__(self, argv, **kw):
        c = self.c
        cancel_stdin = kw.pop('cancel_stdin', False)
        if cancel_stdin:
            kw['stdin'] = subprocess.PIPE
        self.view = view = self.view_for(argv)
        out = self.logfile()
        c.event('backend', argv=[str(x) for x in argv], log=str(self.log))
        out.write('\n### %s  %s\n' % (datetime.datetime.now().isoformat(timespec='seconds'),
                                      ' '.join(str(x) for x in argv)))
        out.flush()
        base = kw.pop('env', None) or (self.env if self.env is not None else os.environ)   # a caller's env wins
        env = dict(base, HAO_EVENTS='1', PYTHONUNBUFFERED='1')
        view.start()
        try:
            # Keep the controlling terminal for sudo's tty-scoped authorization;
            # a separate group still lets cancellation stop this helper safely.
            kw.setdefault('start_new_session', not cancel_stdin)
            if cancel_stdin:
                kw.setdefault('process_group', 0)
            p = self.popen([str(x) for x in argv], stdout=subprocess.PIPE, stderr=subprocess.STDOUT, env=env, **kw)
        except OSError as x:
            out.write('cannot start: %s\n' % x)
            out.close()
            self.error = str(x)
            view.end(127)
            return 127
        lines = queue.Queue()

        def read():
            for raw in iter(p.stdout.readline, b''):
                lines.put(raw.decode('utf-8', errors='replace'))
            lines.put(None)
        threading.Thread(target=read, daemon=True).start()
        ticked = time.monotonic()
        try:
            while True:
                try:
                    line = lines.get(timeout=1)
                except queue.Empty:
                    line = ''
                if time.monotonic() - ticked >= 1:
                    ticked = time.monotonic()
                    self.shown(view.tick)
                if line is None:
                    break
                if not line:
                    continue
                out.write(line)
                out.flush()
                self.shown(self.feed, view, line.rstrip('\n'))
            rc = p.wait()
        except KeyboardInterrupt:
            deadline = time.monotonic() + (45 if cancel_stdin else 25)
            try:
                if cancel_stdin and p.stdin:
                    c.item('Stopping safely. Closing the installer image...', 'quiet')
                    p.stdin.close()
                if cancel_stdin:
                    pass  # EOF is the single graceful signal; sudo may otherwise deliver a second SIGINT.
                elif getattr(p, 'pid', None):
                    os.killpg(p.pid, signal.SIGINT)
                else:
                    p.terminate()
                try:
                    # Startup preparation bounds each cleanup command at 5s plus
                    # 2s to stop it: 45s covers unmount, census, detach/retry and
                    # final census. Ordinary children get 25s so the frozen cache
                    # helper can finish its own 15s descendant cleanup first.
                    rc = p.wait(timeout=max(.1, deadline - time.monotonic())) if getattr(p, 'pid', None) else p.wait()
                except subprocess.TimeoutExpired:
                    rc = 130
                # The shell leader may exit before a recipe's cleanup finishes.
                # Keep its group alive for the frozen helper's descendant cleanup.
                if not cancel_stdin and getattr(p, 'pid', None):
                    while time.monotonic() < deadline:
                        try:
                            os.killpg(p.pid, 0)
                        except ProcessLookupError:
                            break
                        time.sleep(.1)
            finally:
                if getattr(p, 'pid', None):
                    try:
                        os.killpg(p.pid, signal.SIGKILL)
                    except ProcessLookupError:
                        pass
                    p.wait()
            view.end(rc or 130)
            out.close()
            raise
        out.write('### exit %d\n' % rc)
        if cancel_stdin and p.stdin:
            p.stdin.close()
        out.close()
        view.end(rc)
        return rc

    def shown(self, fn, *args):
        """FN(*ARGS), where FN only draws what the backend said: a fault in the drawing is kept as an event (the log has
        its traceback) and the backend goes on, so a screen bug never stops a long build or leaves its child running."""
        try:
            fn(*args)
        except Exception as x:
            if not getattr(self, 'view_failed', False):
                import traceback
                self.view_failed = True
                self.c.event('view.error', error='%s: %s' % (type(x).__name__, x), traceback=traceback.format_exc())

    def feed(self, view, line):
        import safety as SAFE
        self.c.event('backend.output', text=line)
        text = SAFE.text(line.strip())                  # external text: no control sequences reach the terminal
        if text.startswith('@hao '):
            try:
                ev = SAFE.clean(json.loads(line.strip()[5:]))    # every decoded string shown as text
            except (ValueError, RecursionError):
                return
            if not isinstance(ev, dict):
                return
            kind = ev.get('ev')
            if hasattr(view, 'event'):
                view.event(ev)
            if kind == 'step':
                view.step(str(ev.get('name', '')))
            elif kind == 'progress':
                view.progress(ev.get('done'), ev.get('total'), ev.get('unit'))
            elif kind == 'item':
                self.c.item(SAFE.text(ev.get('text', '')), ev.get('level', 'steps'), ok=ev.get('ok'))
            elif kind == 'note':
                self.c.note(SAFE.text(ev.get('text', '')))
            elif kind == 'stop':
                self.stop = ev                                   # already cleaned when decoded
            return
        if text.startswith('STEP '):
            view.step(text[5:].strip())
            return
        if text.startswith('RESUME at '):
            view.resumed = True
            return
        if text.startswith('+ '):
            view.command(text[2:])
        elif text:
            view.line(text)
        if text:
            self.tail.append(text)
            if ERROR.search(text) and not text.startswith(('+ ', 'RESULT rc=0')):
                self.error = text

    def explain(self, x):
        """Fill a Stopped report from what the backend said: its own stop event, else its last error line, and the
        log's path."""
        if self.stop:
            for k in ('what', 'why', 'cause', 'untouched'):
                if self.stop.get(k):
                    setattr(x, k, self.stop[k])
            x.options = list(self.stop.get('options') or []) + [o for o in x.options if o not in
                                                                 (self.stop.get('options') or [])]
        elif self.c.at('files') and not x.cause and self.error:
            x.cause = 'the last message was: ' + self.error[:200]
        if self.log and not x.log:
            x.log = str(self.log)
        seen = getattr(self.view, 'seen', None)
        if seen is not None and not x.untouched:
            x.untouched = 'The destination disk may be incomplete. Start from the USB installer to try again.'
        return x


def download_view(c, acquire, origin_of=lambda row: ''):
    """ACQUIRE (tools/acquire's functions) with a fetch that shows each download as a line with its bar, size and
    "sha256 ✓" (the mockups' Download step); the events still reach the caller's on_event, except the byte counts,
    which only the bar shows."""
    fetch = acquire['fetch']

    def shown(rows, cache, *args, on_event=None, **kw):
        by_name = {r['name']: r for r in rows}
        live = {}
        forward = on_event or (lambda ev: None)

        def label(name):
            return '%s %-44s' % (c.paint.origin(origin_of(by_name.get(name, {})), 6), name)

        def on(ev):
            k, name = ev.get('ev'), ev.get('name')
            if k == 'progress':
                t = live.get(name)
                if t is None:
                    t = live[name] = c.task('  ' + label(name), total=ev.get('size') or by_name.get(name, {}).get('size'),
                                            unit='bytes', name=name)
                t.update(done=ev.get('done'))
                return
            if k == 'ok':
                t = live.pop(name, None) or c.task('  ' + label(name), total=by_name.get(name, {}).get('size'),
                                                   unit='bytes', name=name)
                t.final_note = c.paint('ok', 'sha256 ') + c.ok
                t.end(None)
            elif k == 'reused':
                c.item('%s %s' % (label(name), c.paint('dim', 'already downloaded, sha256')), ok=True)
            elif k == 'streamed':
                c.item('%s %s' % (label(name), c.paint('dim', 'read in parts as it is used')), ok=True)
            elif k == 'mirror-failed':
                t = live.pop(name, None)
                if t:
                    t.end(False)
            forward(ev)
        try:
            return fetch(rows, cache, *args, on_event=on, **kw)
        finally:
            for t in live.values():
                t.end(False)
    return dict(acquire, fetch=shown)


def _steps():
    import json
    from pathlib import Path
    f = Path(__file__).resolve().parents[1] / 'data' / 'build-steps.json'
    try:
        return json.loads(f.read_text())['steps']
    except (OSError, ValueError, KeyError):
        return []


def step_info(rows):
    """The make-on-mac step that makes ROWS, from tools/hao/data/build-steps.json: label, origin, kind (its colour)
    and doing (what it is doing while it runs). An unnamed step shows its first row."""
    for st in _steps():
        if set(rows) & set(st['rows']):
            return dict(label=st['label'], origin=st['origin'], kind=st.get('kind', ''), doing=st.get('doing', ''))
    return dict(label=(rows[0].replace('_', ' ') if rows else 'a step'), origin='', kind='', doing='')


def step_name(rows):
    """(plain name, origin) of the step that makes ROWS."""
    i = step_info(rows)
    return i['label'], i['origin']


def step_row(c, mark, label, origin, kind='', when='', style=''):
    """One step under Build, its mark first (as every step row is): name, origin in its colour, time, in 80 columns."""
    name = '%-35s' % label[:34]
    o = '%-14s' % origin[:14]
    return ('    %s %s %s %s' % (mark, c.paint(style, name) if style else name, c.paint(kind, o) if kind else o,
                                  c.paint('dim', when.rjust(9)) if when else '')).rstrip()


def show_step(c, mark, st, when, ok=None):
    """A finished, kept or failed step as its own line above the live region (and an event). While the wide dashboard
    shows every step, the line waits (Console.deferred) and is printed when the dashboard goes."""
    import console_ui as console
    row = step_row(c, mark, st['label'], st['origin'], st.get('kind', ''), when)
    c.event('build.step.shown', text=console.plain(row).strip(), ok=ok, rows=list(st.get('rows') or ()))
    if getattr(getattr(c, 'live', None), 'dashboard', None) and c.wide() and c.at('steps') and not c.muted:
        c.deferred.append(row)
        return
    c.print(row, 'steps')


def left_words(seconds):
    """An estimate as people say it: whole minutes, never to the second."""
    import math
    if seconds < 60:
        return 'less than a minute left'
    m = math.ceil(seconds / 60)
    return 'about %d h %02d min left' % divmod(m, 60) if m >= 90 else 'about %d min left' % m


WRITE_STEP = 'Write and check the USB drive'


def plan_mark(c, est, key, state, seconds=None, origin=None):
    """Set the state of plan entry KEY (a row name, or 'write') in the build estimate EST; a step that is done prints
    its line above the live region."""
    for st in est.get('plan') or ():
        if st['key'] == key or key in st.get('rows', ()):
            st['state'] = state
            if origin:
                st['origin'] = origin
            if state == 'running':
                st['started'] = c.clock()
                est['sub'] = None
            if state == 'done':
                import console_ui as console
                st['took'] = console.elapsed(seconds or 0)
                show_step(c, c.ok, st, st['took'], ok=True)
            return st
    return None


class InstallerBuild:
    """Keep the installer's single Build line while children write diagnostic events."""
    def __init__(self, runner, phase='inputs'):
        self.phase = phase
        self.r, self.task = runner, runner.c.build_task
        self.resumed = False
        if not hasattr(self.task, 'build_estimate'):
            self.task.build_estimate = dict(started=runner.c.clock(), done=0, total=0, count=1, fraction=0,
                                            reserve=[1, 1])
        self.estimate = self.task.build_estimate
        self.task.bar_at, self.task.width = 15, 12
        self.task.on_tick = lambda: self.draw(refresh=False)
        if phase != 'startup':
            import dashboard
            self.task.dashboard = lambda: dashboard.dashboard(self)     # the wide layout's Build screen

    def start(self):
        self.task.total = None
        self.task.update(done=0, tail='preparing automatic installer startup' if self.phase == 'startup'
                         else 'preparing the installer')

    def command(self, text):
        pass

    def line(self, text):
        pass

    def step(self, name):
        self.task.update(tail=SAY.get(name, 'preparing the installer'))

    def event(self, ev):
        c, e = self.r.c, self.estimate
        if ev.get('ev') == 'build.plan':
            # every step of this run, in order (prepared before or not), then the drive: all shown from the start
            e['plan'] = [dict(key=st['rows'][0], rows=list(st['rows']), state='kept' if st.get('kept') else 'todo',
                              **step_info(st['rows'])) for st in ev.get('steps') or () if st.get('rows')]
            if getattr(self.task, 'drive_label', None):     # a drive or an image is written (not for NetBoot)
                e['plan'].append(dict(key='write', rows=[], state='todo', label=WRITE_STEP, origin=self.task.drive_label,
                                      kind='', doing='OpenCore and the Recovery on HAOBOOT, the files on HAO, each read back'))
            self.draw()
            return
        if ev.get('ev') == 'build.step':
            # one step by name: done and kept steps become lines above the live region, the running one is drawn in
            # it with what it is doing, a failed one is named (and kept for the STOPPED message)
            rows, state = ev.get('rows') or (), ev.get('state')
            info = step_info(rows)
            if state == 'start':
                e['current'] = info['label']
                e['sub'] = None
                if plan_mark(c, e, rows[0], 'running') is None:
                    e.setdefault('plan', []).insert(0, dict(key=rows[0], rows=list(rows), state='running',
                                                            started=c.clock(), **info))
                self.draw()
            elif state == 'done':
                plan_mark(c, e, rows[0], 'done', seconds=ev.get('seconds'))
                e['current'] = None
            elif state == 'kept':
                plan_mark(c, e, rows[0], 'kept')
                show_step(c, c.ok, dict(info, rows=list(rows)), 'done before', ok=True)
            elif state == 'failed':
                plan_mark(c, e, rows[0], 'failed')
                e['failed'] = info['label']
                e['failed_why'] = ev.get('why')
                show_step(c, c.bad, dict(info, rows=list(rows)), 'failed', ok=False)
            return
        if ev.get('ev') == 'build.row':
            # units: make-on-mac's reference minutes per row; RESERVE: those of staging the kit and writing the drive
            self.estimate.update(done=ev['done'], total=ev['total'], count=ev.get('count', 1), fraction=0,
                                 reserve=list(ev.get('reserve') or [1, 1]))
            self.draw()

    def draw(self, refresh=True):
        if self.phase == 'startup':
            if refresh:
                self.task.update()
            return
        e = self.estimate
        if not e['total']:
            return
        completed = e['done'] + e['count'] * e['fraction']
        # then staging the kit and writing/checking the drive (reserve)
        total = e['total'] + sum(e['reserve'])
        spent = self.r.c.clock() - e['started']
        left = ''
        label = e.get('current') or 'preparing macOS'
        if e.get('writing'):
            label = 'saving the installer'
        expired = e.get('finish_at') is not None and self.r.c.clock() >= e['finish_at']
        if expired:
            label = 'finishing the installer'
        if completed > 0 and spent >= 30 and not expired:
            now = self.r.c.clock()
            seconds = (max(1, e['finish_at'] - now) if e.get('finish_at') else
                       max(1, spent * (total - completed) / completed))
            # smoothed: it counts down with the clock and rises only slowly (over about 100 s) when a step overruns
            # its share, so the figure never jumps up from one second to the next
            if e.get('left_at'):
                aged = max(1, e['left_at'][0] - (now - e['left_at'][1]))
                if seconds > aged:
                    seconds = aged + (seconds - aged) * min(1, (now - e['left_at'][1]) / 100)
            e['left_at'] = (seconds, now)
            left = left_words(seconds) + ' · '
        elif not expired:
            left = 'estimating the time left · '
        self.task.unit = '%'
        if e.get('plan') and self.r.c.animate:
            self.block(e)
            label = ''
        # the time left first: on a narrow terminal the line is cut at its end, so the step's name gives way
        fields = dict(done=completed, total=total, tail=(left + label).rstrip(' ·'))
        term = getattr(self.r.c, 'term', None)
        if term is not None and total:          # the window title and the tab's bar follow the build at every width
            pct = int(100 * min(1.0, completed / float(total)))
            term.set_title('hao · Build %d%%%s' % (pct, (' · ' + left.rstrip(' ·')) if left.strip(' ·') and
                                                   'estimating' not in left else ''))
            term.progress(completed / float(total))
        if refresh:
            self.task.update(**fields)
        else:
            for key, value in fields.items():
                setattr(self.task, key, value)

    def block(self, e):
        """The live region above the bar: the running step with what it is doing, then the steps still to come,
        dimmed. Finished steps are already printed above it."""
        import console_ui as console
        c = self.r.c
        spin = getattr(c, 'spin', None) or console.SPIN[c.utf]
        cap, todo = [], []
        for st in e['plan']:
            if st['state'] == 'running':
                took = console.elapsed(c.clock() - st.get('started', c.clock()))
                cap.append(step_row(c, c.paint('bar', spin[self.task.frame % len(spin)]), st['label'], st['origin'],
                                    st['kind'], took, style='bold'))
                sub = e.get('sub')
                more = (' · ' + console.size_pair(sub[0], sub[1])) if sub and sub[2] == 'bytes' else ''
                if st.get('doing') or more:
                    cap.append(c.paint('dim', '      %s ' % ('└' if c.utf else '-') + (st.get('doing') or '') + more))
            elif st['state'] == 'todo':
                todo.append(c.paint('dim', step_row(c, '·', st['label'], st['origin'])))
        self.task.caption = '\n'.join(cap) if cap else None
        self.task.description = '\n'.join(todo + ['']) if todo else None
        self.task.detail = c.paint('dim', '  Ctrl-C now leaves the USB drive incomplete; the same command makes it again.'
                                   if e.get('writing') else
                                   '  Ctrl-C stops safely: whatever is done is kept for the next run.')

    def progress(self, done, total, unit):
        if not isinstance(done, (int, float)) or not isinstance(total, (int, float)) or total <= 0:
            return
        self.estimate['sub'] = (done, total, unit)
        if unit == 'bytes':                       # the running step's byte rate, for the wide dashboard
            import dashboard
            key = next((st['key'] for st in self.estimate.get('plan') or () if st.get('state') == 'running'), None)
            self.estimate.setdefault('rates', dashboard.Rates()).add(key, self.r.c.clock(), done)
        if self.estimate['total']:
            self.estimate['fraction'] = max(self.estimate['fraction'], min(.99, max(0, done / total)))
            self.draw()
        else:
            self.task.unit = unit
            self.task.update(done=done, total=total)

    def tick(self):
        self.draw()

    def end(self, rc):
        if rc:
            self.task.end(False)
        elif self.phase == 'kit' and self.estimate['total']:
            self.estimate.update(done=self.estimate['total'] + self.estimate['reserve'][0], count=0, fraction=0)
            self.draw()


class Single:
    """One line for the whole command: a spinner and the time; what it is on now (from STAGE) after the text."""

    def __init__(self, runner, text, labels=(), level='steps'):
        self.r, self.text, self.labels, self.level = runner, text, labels, level
        self.task = None
        self.resumed = False

    def start(self):
        self.task = self.r.c.task('  ' + self.text, self.level)

    def command(self, cmd):
        for pattern, say in self.labels:
            if re.search(pattern, cmd):
                self.task.update(tail=say)
                return

    def step(self, name):
        self.task.update(tail=SAY.get(name, ''))

    def line(self, text):
        pass

    def progress(self, done, total, unit):
        self.task.unit = unit
        self.task.update(done=done, total=total)

    def tick(self):
        self.task.update()

    def end(self, rc):
        self.task.tail = ''
        self.task.end(rc == 0)


class Kit:
    """golden-run --stage-kit: one line per part it stages (a bar for each copy), then one line per pack with the
    files and bytes the kit carries for it."""

    def __init__(self, runner, words):
        self.r, self.c = runner, runner.c
        work = words[words.index('--work') + 1] if '--work' in words else None
        self.share = Path(work) / 'share' if work else None
        self.task = None
        self.copy = None           # (source, destination, total bytes) of the copy on screen
        self.resumed = False
        self.packs_shown = False

    def start(self):
        pass

    def begin(self, text, total=None):
        self.finish()
        self.task = self.c.task('  ' + text, total=total, unit='bytes' if total else None)

    def finish(self, ok=True):
        if self.task:
            self.task.end(ok)
            self.task = None
        self.copy = None

    def command(self, cmd):
        import shlex
        try:
            words = shlex.split(cmd)
        except ValueError:
            words = cmd.split()
        say = next((s for pattern, s in STAGE if re.search(pattern, cmd)), None)
        if self.task and getattr(self.task, 'text_of', '') == 'inputs.sh' and not self.packs_shown:
            self.finish()
            self.show_packs()
        if words and words[0] == 'ditto' and len(words) >= 3:
            total = tree_size(words[-2])[1]
            self.begin('%-38s' % ('copy ' + (say or Path(words[-2]).name)), total=total or None)
            self.copy = (words[-2], words[-1])
            return
        if 'inputs.sh' in cmd:
            self.begin('stage each recipe\'s inputs, every one checked against its sha256')
            self.task.text_of = 'inputs.sh'
            return
        self.begin(say or ('prepare ' + Path(words[0]).name if words else 'prepare'))

    def show_packs(self):
        """One line per pack: what the kit carries for its recipes (hooks/ and post/)."""
        self.packs_shown = True
        if not self.share:
            return
        sizes = recipe_folders(self.share)
        packs = collections.OrderedDict()
        for recipe, (f, b) in sizes.items():
            pf, pb = packs.get(self.r.pack_of(recipe), (0, 0))
            packs[self.r.pack_of(recipe)] = (pf + f, pb + b)
        order = list(self.r.groups) + [p for p in packs if p not in self.r.groups]
        rows = []
        for pack in order:
            if pack in packs:
                f, b = packs[pack]
                names = self.r.groups.get(pack, [])
                edits = sum(len(sp['edits']) for n in names for _, _, sp, _ in declared(n)[0] if sp)
                rows.append((pack, names, f, b, edits))
                self.c.event('pack.staged', pack=pack, files=f, bytes=b, edits=edits)
        if rows:
            pack_table(self.c, rows)
        if self.c.at('edits'):
            for pack, names, _, _, _ in rows:
                for recipe in names:
                    show_edits(self.c, recipe, pack=pack)

    def step(self, name):
        pass

    def line(self, text):
        if text.startswith('Kit staged:'):
            self.finish()

    def progress(self, done, total, unit):
        if self.task:
            self.task.unit = unit
            self.task.update(done=done, total=total)

    def tick(self):
        if self.task and self.copy:
            self.task.update(done=tree_size(self.copy[1])[1])
        elif self.task:
            self.task.update()

    def end(self, rc):
        if rc == 0 and not self.packs_shown:
            self.finish()
            self.show_packs()
        self.finish(rc == 0)


class Assembly:
    """One current phase; counters describe actual work, never a VM timing budget."""

    def __init__(self, runner, phases=INSTALL, kit=None, local=None):
        self.r, self.c, self.phases = runner, runner.c, phases
        self.kit = Path(kit) if kit else None
        self.local = Path(local) if local else None
        self.seen = set()
        self.index = 0
        self.task = None
        self.last = None
        self.resumed = False
        self.counter = None
        self.completed_counter = None
        self.samples = collections.deque()

    def phase_of(self, name):
        for i, phase in enumerate(self.phases, 1):
            if name in phase.steps:
                return i
        kind = name.split(' ', 1)[0]
        for i, phase in enumerate(self.phases, 1):
            if ' ' in name and kind in phase.steps:
                return i
        return None

    def start(self):
        self.began = self.c.clock()
        self.c.steps(len(self.phases))
        self.c.footer = self.footer

    def footer(self):
        import console_ui as console
        return 'Step %d of %d · %s so far' % (self.index, len(self.phases),
                                             console.elapsed(self.c.clock() - self.began))

    def enter(self, n):
        self.finish()
        self.index = n
        phase = self.phases[n - 1]
        self.c.index = n
        self.c.event('step.start', step=phase.title, index=n, of=len(self.phases))
        if not self.c.rich:
            self.c.print('[%d/%d] %s' % (n, len(self.phases), phase.title), 'steps')
            self.c.print('  ' + phase.note, 'steps')
        self.counter = self.completed_counter = None
        self.samples.clear()
        self.task = self.c.task('  ' + phase.title, 'quiet')
        self.task.bar_at, self.task.width = 2, 12
        self.task.caption = '[%d/%d] %s' % (n, len(self.phases), phase.title)
        self.task.description = phase.note
        self.task.update()

    def finish(self, ok=True):
        if not self.task:
            return
        import console_ui as console
        task, self.task = self.task, None
        seconds = task.seconds()
        task.drop(ok=ok)
        phase = self.phases[self.index - 1]
        count = ''
        counter = self.counter or self.completed_counter
        if counter and counter.get('unit') == 'bytes':
            count = console.human_size(counter['done']) + ' in '
        label = phase.finished if ok else phase.title + ' stopped'
        self.c.print('[%d/%d] %s  %s%s %s' % (self.index, len(self.phases), label, count,
                     console.elapsed(seconds), self.c.ok if ok else self.c.bad), 'quiet')
        self.c.event('step.end', step=phase.title, index=self.index, of=len(self.phases), ok=ok,
                     seconds=round(seconds, 3), counter=counter)

    def step(self, name):
        self.seen.add(name)
        if name == self.last:
            return
        self.last = name
        n = self.phase_of(name)
        if n and n > self.index:
            self.enter(n)
        if self.task is None:
            return
        if self.counter:
            self.completed_counter = self.counter
            self.counter = None
            self.samples.clear()
            self.task.total = None
            self.task.detail = None
            self.task.update(text='  ' + self.phases[self.index - 1].title, tail='')
        self.c.event('install.activity', name=name, phase=self.index)
        self.c.item(name, 'files')
        if self.c.at('edits') and name.startswith(('recipe ', 'overlay ', 'post ')):
            recipe = name.split(' ', 1)[1]
            show_edits(self.c, recipe, pack=self.r.pack_of(recipe))
        # Later recipes within the library step must not move the screen backwards.
        if name in SAY and not self.counter:
            self.task.description = SAY[name]
            self.task.update(tail='')

    def command(self, cmd):
        pass

    def line(self, text):
        if self.last == 'recipe darwin27-kernel' and re.fullmatch(
                r'Linked the Darwin 27 kernel \(.*\): Boot [0-9a-f]{16} and System collections', text):
            self.show_progress(dict(done=2, total=2, unit='collections', operation='Prepared the kernel'))
        if text.startswith('Shared cache: '):
            from cachebuild_ui import cache_activity
            activity = cache_activity(text[len('Shared cache: '):])
            if activity:
                self.event(dict(ev='activity', text=activity))
        if text.startswith('Installed ') and ' recorded kernel repairs' in text:
            match = re.match(r'Installed (\d+)', text)
            if match:
                self.r.summary['repairs'] = int(match.group(1))
                self.bind_detail(int(match.group(1)))
        self.c.item(text, 'files')

    def event(self, ev):
        if ev.get('ev') == 'progress':
            self.show_progress(ev)
        elif ev.get('ev') == 'activity' and self.task:
            # Only a producer's human-facing activity text reaches the default screen.
            self.c.event('install.activity', **{k: v for k, v in ev.items() if k != 'ev'})
            self.task.total = None
            self.task.detail = None
            self.counter = None
            self.samples.clear()
            self.task.description = ev.get('text', 'Working')
            self.task.update(text='  ' + self.phases[self.index - 1].title, tail='')

    def progress(self, done, total, unit):
        # Runner calls event() first, which retains all counter fields.
        pass

    def show_progress(self, ev):
        if not self.task:
            return
        done, total, unit = ev.get('done'), ev.get('total'), ev.get('unit')
        if not isinstance(done, (int, float)) or not isinstance(total, (int, float)) or total <= 0:
            return
        if unit not in ('bytes', 'files', 'libraries', 'collections', 'programs') or not 0 <= done <= total:
            return
        self.last_progress = dict(ev)
        operation = ev.get('operation', '')
        key = (unit, total, operation)
        if self.counter is None or self.counter.get('key') != key or done < self.counter['done']:
            self.samples.clear()
        now = self.c.clock()
        self.samples.append((now, done))
        while len(self.samples) > 2 and self.samples[1][0] < now - 15:
            self.samples.popleft()
        dt = now - self.samples[0][0]
        rate = (done - self.samples[0][1]) / dt if dt > 0 else 0
        # A rate or a time left is shown only once it is measured over RATE_SECONDS with progress in it: the first
        # seconds of a copy (or a stall) give "0.0 MB/s" and estimates of days, which say nothing.
        measured = dt >= RATE_SECONDS and rate > 0
        import console_ui as console
        tail = []
        if unit == 'bytes':
            files, count = ev.get('files_done'), ev.get('files_total')
            if isinstance(files, int) and isinstance(count, int):
                self.task.detail = '%s of %s files' % (format(files, ','), format(count, ','))
            if measured and rate >= 50_000:          # what would print as 0.0 MB/s is a stall: not shown
                tail.append('%.1f MB/s' % (rate / 1e6))
        if measured and done < total and (total - done) / rate <= LONGEST_ESTIMATE:
            tail.append('about %s left' % console.elapsed((total - done) / rate))
        self.counter = dict(key=key, done=done, total=total, unit=unit, rate=rate)
        self.c.event('install.progress', phase=self.index, operation=operation, done=done, total=total,
                     unit=unit, rate=rate, files_done=ev.get('files_done'), files_total=ev.get('files_total'))
        self.task.description = operation if operation and operation != 'copy-system' else self.phases[self.index - 1].note
        if unit != 'bytes':
            self.task.detail = None
        self.task.unit = unit
        self.task.update(text=' ', done=done, total=total, tail=' · '.join(tail))

    def tick(self):
        if self.task and self.counter:
            self.show_progress(self.last_progress)
        elif self.task:
            self.task.update()

    def end(self, rc):
        self.c.footer = None
        self.finish(rc == 0)

    def bind_detail(self, repairs):
        """The binder's record (post hao-opencore's kc-binder.json): the mockups' "bind N kernel repairs" line, what
        it wrote, and at --show-edits each site it bound. False when there is no record to read."""
        if not self.local:
            return False
        try:
            rec = json.loads((self.local / 'work' / 'post' / 'hao-opencore' / 'kc-binder.json').read_text())
        except (OSError, ValueError):
            return False
        c = self.c
        c.event('kernel.binding', record=rec)
        if not c.at('files'):
            return True
        patches, points = rec.get('patches', []), rec.get('points', {})
        c.item('bind  %d kernel repairs against the BootKC just linked' % repairs, ok=True, ev='kc.bind',
               repairs=repairs, mode=rec.get('mode'), patches=len(patches))
        table = rec.get('commpage_table') or {}
        c.print('        ' + c.paint('dim', '→ %d OpenCore patches written · HaoExec stamped · IntelCommpage table %s' % (
            len(patches), 'filled' if table.get('load_time') or table.get('sha256') else 'checked')))
        for name in ('site', 'range_call', 'pv_hook', 'pv_cave'):
            pt = points.get(name)
            if not pt:
                continue
            what = '%d fields' % pt['fields'] if pt.get('fields') else '%s bytes free' % pt.get('capacity', '?')
            c.print('    %-24s%-20s%-12s%s' % ('early-vm.' + name, '%s +%s' % (pt['segment'], pt['offset']),
                                              '%s bytes' % pt.get('length', pt.get('tail', '?')), what) +
                    '  ' + c.ok, 'edits')
        for key, pt in points.items():
            if '.' in key:
                c.print('      %-22s%-28s%s' % (key.split('.', 1)[1], '%s +%s' % (pt['segment'], pt['offset']), c.ok),
                        'edits')
        for pch in patches:
            c.print('    %s %s' % (c.paint('dim', 'patch'), '%s  (%s bytes at %s)' % (pch['comment'], pch['length'],
                                                                                    pch['offset'])), 'edits')
        return True
