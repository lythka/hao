"""The wide screens: what a terminal of WIDE columns or more shows instead of the 80-column layout.

Below WIDE columns (the Recovery's Terminal is 80x36) every screen is the 80-column one, unchanged. From WIDE columns
on, the cards (plan, erase, done, stopped) take the window's width up to CARD_MAX and set their parts side by side,
and the Build step, the one people watch for most of an hour, is a live dashboard: a header bar (hao, macOS, the Mac,
the drive, the time so far and left), every step with its origin and time on the left, the running step on the right
(what it does now, its bar with bytes, rate and time left, the throughput of the last minutes, the backend's last
lines, dim), the whole build's bar across the window and a footer (free space, what Ctrl-C does, the log).

The tier is read at every frame, so a window made narrower or wider reflows at once (Rich redraws ten times a
second). Nothing here decides what is shown, only how: the events, the piped log and --log json are the same at
every width. HAO_LAYOUT=narrow (or wide) overrides the width.

The terminal integration, each only where the terminal is known to support it (TERM_PROGRAM and its version):
the window title shows the build's progress (OSC 2), the tab and Dock show a progress bar (OSC 9;4: iTerm2 3.6 or
later, Ghostty, Windows Terminal, ConEmu), the log path is a link (OSC 8), and a long command that ends says so with
a bell and a macOS notification (not in the Recovery; HAO_NO_NOTIFY=1 turns it off). Apple's Terminal gets the title
only.
"""
import math
import os
import shutil
import subprocess
import sys
import time

WIDE = 120          # from this many columns the wide layout
CARD_MAX = 10 ** 4  # no cap: a card and the dashboard take the whole window (owner, 12-03: "use the full terminal size")
PROSE_MAX = 100     # the widest a paragraph's line is (longer lines are hard to read)
SPARK = {True: '▁▂▃▄▅▆▇█', False: '_.-=*#'}
NOTIFY_AFTER = 60   # seconds: a command that took this long rings and notifies when it ends


# -- the tier

def wide(c):
    """Whether C draws the wide layout now: a Rich terminal of WIDE columns or more (or HAO_LAYOUT=wide)."""
    layout = (getattr(c, 'env', None) or {}).get('HAO_LAYOUT', '')
    if layout == 'narrow' or not getattr(c, 'rich', None) or getattr(c, 'level', '') == 'json':
        return False
    return layout == 'wide' or c.width() >= WIDE


def card_width(c):
    """A card's width: the window's, up to CARD_MAX, in the wide layout; 80 columns (or the window's) otherwise."""
    return min(c.width(), CARD_MAX) if wide(c) else min(c.width(), 80)


# -- what the terminal supports

def _version(text):
    out = []
    for part in (text or '').split('.')[:3]:
        digits = ''.join(ch for ch in part if ch.isdigit())
        out.append(int(digits) if digits else 0)
    return tuple(out)


def features(env):
    """{'title', 'progress', 'links'}: what the terminal named by ENV supports, by name and version. Unknown terminals
    get the title only (OSC 2 is as old as xterm); never a sequence a terminal is not known to read."""
    prog = env.get('TERM_PROGRAM', '')
    term = env.get('TERM', '')
    got = set()
    if term and term != 'dumb' and not env.get('HAO_STICK'):
        got.add('title')
    if prog == 'iTerm.app':
        got.add('links')
        if _version(env.get('TERM_PROGRAM_VERSION')) >= (3, 6, 0):
            got.add('progress')
    elif prog in ('ghostty', 'WezTerm', 'vscode') or 'kitty' in term or env.get('WT_SESSION'):
        got.add('links')
        if prog == 'ghostty' or env.get('WT_SESSION'):
            got.add('progress')
    if env.get('ConEmuANSI') == 'ON':
        got.add('progress')
    if env.get('HAO_NO_OSC'):
        got = set()
    return got


class Terminal:
    """The window title, the tab's progress bar and the end-of-command notice, for one Console. Each sequence is
    written only when it changes, under the Rich console's lock, so it never lands inside a frame."""

    def __init__(self, c):
        self.c = c
        self.has = features(c.env) if getattr(c, 'animate', False) else set()
        self.title = None
        self.pct = None

    def _write(self, seq):
        rich = getattr(self.c, 'rich', None)
        try:
            if rich is not None:
                with rich.rc._lock:
                    rich.rc.file.write(seq)
                    rich.rc.file.flush()
            else:
                self.c.out.write(seq)
                self.c.out.flush()
        except (OSError, ValueError):
            pass

    def set_title(self, text):
        if 'title' in self.has and text != self.title:
            self.title = text
            self._write('\033]2;%s\007' % ''.join(ch for ch in text if ch.isprintable()))

    def progress(self, fraction):
        """The tab's progress bar at FRACTION (0..1); None takes it away."""
        if 'progress' not in self.has:
            return
        pct = None if fraction is None else max(0, min(100, int(fraction * 100)))
        if pct != self.pct:
            self.pct = pct
            self._write('\033]9;4;0;0\007' if pct is None else '\033]9;4;1;%d\007' % pct)

    def link(self, path):
        """A Rich style link for PATH where the terminal opens links, else None."""
        return ('file://' + str(path)) if 'links' in self.has and str(path).startswith('/') else None

    def finished(self, ok, text, seconds):
        """The command ended: the tab's bar goes, the window gets its own title back, and after
        a long command a bell and a notification, so someone in another window knows."""
        if not self.has and not getattr(self.c, 'animate', False):
            return
        self.progress(None)         # cleared either way: a bar left in the tab would outlive hao
        if self.title is not None:          # the window's own title again (an empty title is the terminal's default)
            self.title = None
            if 'title' in self.has:
                self._write('\033]2;\007')
        if seconds >= NOTIFY_AFTER and notify_allowed(self.c):
            self._write('\007')
            notify('hao', text)


def notify_allowed(c):
    env = c.env
    if env.get('HAO_NO_NOTIFY') or env.get('HAO_STICK') or not getattr(c, 'animate', False):
        return False
    try:
        return os.isatty(c.out.fileno()) and sys.platform == 'darwin'
    except (AttributeError, OSError, ValueError):
        return False


def notify(title, text):
    """A macOS notification (Notification Center), in the background; nothing when it cannot be shown."""
    quote = lambda s: '"%s"' % str(s).replace('\\', '\\\\').replace('"', '\\"')[:200]
    try:
        subprocess.Popen(['/usr/bin/osascript', '-e', 'display notification %s with title %s' % (quote(text), quote(title))],
                         stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                         start_new_session=True)
    except OSError:
        pass


# -- small parts

def sparkline(values, width, utf=True):
    """VALUES (rates, oldest first) as WIDTH cells of block heights, scaled to their own maximum."""
    cells = SPARK[utf]
    values = list(values)[-width:]
    top = max(values) if values else 0
    if top <= 0:
        return cells[0] * len(values)
    return ''.join(cells[min(len(cells) - 1, int(v / top * (len(cells) - 1) + .5))] for v in values)


def rate_words(per_second):
    for unit, scale in (('GB/s', 1e9), ('MB/s', 1e6), ('KB/s', 1e3)):
        if per_second >= scale:
            return '%.1f %s' % (per_second / scale, unit)
    return '%d B/s' % per_second


def free_words(path=None):
    try:
        free = shutil.disk_usage(str(path or os.path.expanduser('~'))).free
    except OSError:
        return ''
    return '%s GB free' % format(free // 10 ** 9, ',')


class Rates:
    """The byte rate of the running step, sampled at most once a second: its rate now (over the last 10 s) and one
    value per BUCKET seconds for the sparkline."""
    BUCKET = 5

    def __init__(self):
        self.key = None
        self.samples = []         # (time, done)
        self.buckets = []         # rate per BUCKET seconds

    def add(self, key, now, done):
        if key != self.key or (self.samples and done < self.samples[-1][1]):
            self.key, self.samples, self.buckets = key, [], []
        if self.samples and now - self.samples[-1][0] < 1:
            return
        self.samples.append((now, done))
        self.samples = [s for s in self.samples if now - s[0] <= 600]
        first = self.samples[0][0]
        n = int((now - first) // self.BUCKET)
        while len(self.buckets) < n:
            t1 = first + (len(self.buckets) + 1) * self.BUCKET
            t0 = t1 - self.BUCKET
            self.buckets.append(max(0.0, (self.at(t1) - self.at(t0)) / self.BUCKET))

    def at(self, t):
        """Bytes done at time T, read off the samples."""
        prev = self.samples[0]
        for s in self.samples:
            if s[0] >= t:
                if s[0] == prev[0]:
                    return s[1]
                return prev[1] + (s[1] - prev[1]) * (t - prev[0]) / (s[0] - prev[0])
            prev = s
        return prev[1]

    def now(self):
        if len(self.samples) < 2:
            return None
        recent = [s for s in self.samples if self.samples[-1][0] - s[0] <= 10] or self.samples
        if len(recent) < 2:
            recent = self.samples[-2:]
        dt = recent[-1][0] - recent[0][0]
        return (recent[-1][1] - recent[0][1]) / dt if dt > 0 else None


# -- the build dashboard

def dashboard(view):
    """The Build step's live region in the wide layout, for progress.InstallerBuild VIEW, or None when it has no plan
    yet (the 80-column region is drawn then)."""
    from rich.console import Group
    from rich.panel import Panel
    from rich.table import Table
    from rich.text import Text
    import console_ui as console
    c, e, task = view.r.c, view.estimate, view.task
    plan = e.get('plan')
    if not plan:
        return None
    W = card_width(c)
    H = max(12, c.height() - 2)
    utf = c.utf
    spin = getattr(c, 'spin', None) or console.SPIN[utf]
    frame = int(time.monotonic() / console.TICK)
    dim, bold = c.style('dim'), 'bold'
    now = c.clock()

    # the header bar: what is being made, then the time so far and left at the right
    spent = now - e.get('started', now)
    left = (task.tail or '').split(' · ')[0] if 'left' in (task.tail or '') else ''
    model = getattr(c, 'target_model', '') or ''
    drive = getattr(task, 'drive_label', '') or ''
    head_left = Text()
    head_left.append(' hao ', style='bold reverse')
    head_left.append(' ' + (getattr(c, 'release', None) or '').strip() + ' ', style='bold')
    for part in (getattr(c, 'macos_line', '') or 'macOS 27', model, drive):
        if part:
            head_left.append('· ', style=dim)
            head_left.append(part + ' ')
    head_right = Text()
    head_right.append(console.elapsed(spent) + ' so far', style=dim)
    if left:
        head_right.append('  ·  ', style=dim)
        head_right.append(left, style=bold)
    header = Table.grid(expand=True, padding=(0, 0, 0, 3))
    header.add_column(ratio=1, no_wrap=True, overflow='ellipsis')
    header.add_column(justify='right', no_wrap=True, min_width=head_right.cell_len)
    header.add_row(head_left, head_right)

    # the steps, every one: done (✓ and its time), kept, running (spinner, time so far), still to come (dim)
    steps = Table.grid(padding=(0, 1), expand=True)
    steps.add_column(width=1, no_wrap=True)
    steps.add_column(ratio=1, no_wrap=True, overflow='ellipsis')
    steps.add_column(no_wrap=True, min_width=max([len(st.get('origin') or '') for st in plan] + [0]) + 2)
    steps.add_column(justify='right', no_wrap=True, min_width=7)
    running = None
    rows = []
    for st in plan:
        state = st.get('state')
        origin = Text(st.get('origin') or '', style=c.style(st['kind']) if st.get('kind') in c.paint.codes else dim)
        if state == 'done':
            rows.append((Text.from_ansi(c.ok), Text(st['label']), origin, Text(st.get('took') or '', style=dim)))
        elif state == 'kept':
            rows.append((Text.from_ansi(c.ok), Text(st['label'], style=dim), origin, Text('done before', style=dim)))
        elif state == 'failed':
            rows.append((Text.from_ansi(c.bad), Text(st['label'], style=bold), origin, Text('failed', style=dim)))
        elif state == 'running':
            running = st
            took = console.elapsed(now - st.get('started', now))
            rows.append((Text(spin[frame % len(spin)], style=c.style('hao')), Text(st['label'], style=bold), origin,
                         Text(took, style=bold)))
        else:
            rows.append((Text('·', style=dim), Text(st['label'], style=dim), Text(st.get('origin') or '', style=dim),
                         Text('')))
    room = max(4, H - 7)
    if len(rows) > room:      # a short window: the running step stays in sight, the oldest done ones give way
        at = next((i for i, st in enumerate(plan) if st.get('state') == 'running'), 0)
        start = max(0, min(at - room // 2, len(rows) - room + 1))
        hidden = start
        rows = rows[start:start + room - 1]
        if hidden:
            rows.insert(0, (Text(''), Text('%d done above' % hidden, style=dim), Text(''), Text('')))
    for row in rows:
        steps.add_row(*row)
    done_n = sum(1 for st in plan if st.get('state') in ('done', 'kept'))

    # the running step: its name, what it does now, its bar with bytes, rate and time left, the throughput, the tail
    right = []
    # the steps pane is as wide as its longest row (mark, name, origin, time), never more than 2/3 of the panel; the
    # running step's pane takes the rest of the window, however wide (owner 12-03: no empty gap in the step list)
    natural = 2 + max([len(st['label']) for st in plan] + [10]) + 1 + \
        max([len(st.get('origin') or '') for st in plan] + [0]) + 2 + 1 + 8
    left_w = min(natural, (W - 13) * 2 // 3)
    pane = max(30, W - 16 - left_w)     # borders 2, panel padding 4, the rule 1, the gaps between the three cells 8
    if running:
        title = Text()
        title.append(running['label'], style='bold')
        if running.get('origin'):
            title.append('  ' + running['origin'], style=c.style(running['kind']) if running.get('kind') in
                         c.paint.codes else dim)
        right.append(title)
        if running.get('doing'):
            right.append(Text(running['doing'], style=dim, overflow='ellipsis', no_wrap=True))
        sub = e.get('sub')
        rates = e.get('rates') or Rates()        # sampled as the bytes arrive (progress.InstallerBuild.progress)
        if rates.key != running['key']:
            rates = Rates()
        if sub and sub[2] == 'bytes' and sub[1]:
            f = min(1.0, sub[0] / float(sub[1]))
            count = console.size_pair(sub[0], sub[1])
            line = Text()
            line.append(console.bar(f, max(10, pane - len(count) - 7), utf), style=c.style('hao'))
            line.append('  %3d%%  ' % int(f * 100), style='bold')
            line.append(count, style=dim)
            right += [Text(''), line]
            r = rates.now()
            if r:
                more = '%s · %s for this step' % (rate_words(r), console.elapsed((sub[1] - sub[0]) / r) + ' left'
                                                   if r > 0 and sub[0] < sub[1] else 'finishing')
                right.append(Text(more, style=dim))
            if len(rates.buckets) >= 2:
                spark = Text()
                spark.append(sparkline(rates.buckets, max(10, pane - 14), utf), style=c.style('hao'))
                spark.append('  last %d min' % max(1, len(rates.buckets[-(pane - 14):]) * Rates.BUCKET // 60), style=dim)
                right.append(spark)
        else:
            right += [Text(''), Text('working: this step reports no byte count', style=dim)]
    elif e.get('writing'):
        right.append(Text('saving the installer', style='bold'))
    else:
        right.append(Text('preparing the next step', style=dim))
    tail = [console.plain(t).strip() for t in list(getattr(view.r, 'tail', ()) or ())
            if console.plain(t).strip() and not t.startswith('@hao')][-4:]
    if tail:
        right += [Text('')] + [Text(t, style=dim, no_wrap=True, overflow='ellipsis') for t in tail]

    body = Table.grid(expand=True, padding=(0, 2))
    body.add_column(width=left_w)
    body.add_column(width=1)
    body.add_column(ratio=1)
    tall = max(len(rows), len(right))
    rule = Text('\n'.join(['│' if utf else '|'] * tall), style=dim)
    body.add_row(steps, rule, Group(*right))
    panel = Panel(body, title=Text(' Build · step %d of %d ' % (min(done_n + 1, len(plan)), len(plan)), style='bold'),
                  title_align='left', border_style=dim, padding=(1, 2), width=W)

    # the whole build's bar, across the window, and the footer
    fraction = (task.done / float(task.total)) if task.total else 0
    pct = '%3d%%' % int(fraction * 100)
    overall = Text()
    label = 'Overall '
    tail_words = ('  ' + left) if left else ''
    overall.append(label, style='bold')
    overall.append(console.bar(fraction, max(10, W - len(label) - len(pct) - len(tail_words) - 2), utf),
                   style=c.style('hao'))
    overall.append(' ' + pct, style='bold')
    overall.append(tail_words, style=dim)
    foot = Text(style=dim, no_wrap=True, overflow='ellipsis')
    free = free_words(getattr(c, 'space_path', None))
    words = [free] if free else []
    words.append(('Ctrl-C now leaves the USB drive incomplete; the same command makes it again'
                  if e.get('writing') else 'Ctrl-C stops safely: whatever is done is kept for the next run'))
    foot.append(' · '.join(words))
    log = getattr(view.r, 'log', None)
    if log:
        foot.append(' · log ')
        term = getattr(c, 'term', None)
        foot.append(_home(str(log)), style=('link ' + term.link(log)) if term and term.link(log) else None)
    from rich.constrain import Constrain
    return Constrain(Group(header, panel, overall, foot), W)


def _home(path):
    home = os.path.expanduser('~')
    return '~' + path[len(home):] if home and path.startswith(home + '/') else path


# -- the cards, side by side

def header_block(c, version, right, rows):
    """The first screen's header in the wide layout: hao and its version, what it makes at the right edge, a rule, and
    ROWS ((label, text, ok)) with each check mark at the right edge, all a card's width."""
    from rich.console import Group
    from rich.padding import Padding
    from rich.rule import Rule
    from rich.table import Table
    from rich.text import Text
    W = card_width(c) - 2
    top = Table.grid(expand=True)
    top.add_column(no_wrap=True)
    top.add_column(justify='right', no_wrap=True)
    title = Text()
    title.append('hao ', style='bold')
    title.append(version, style=c.style('hao'))
    top.add_row(title, Text(right, style=c.style('dim')))
    grid = Table.grid(expand=True, padding=(0, 1))
    grid.add_column(width=10, style=c.style('dim'), no_wrap=True)
    grid.add_column(ratio=1, overflow='fold')
    grid.add_column(width=2, justify='right', no_wrap=True)
    for label, text, ok in rows:
        grid.add_row(label, Text.from_ansi(text), Text.from_ansi(c.ok) if ok else Text(''))
    from rich.constrain import Constrain
    return Constrain(Padding(Group(top, Rule(style=c.style('dim'), characters='─' if c.utf else '-'), grid),
                             (0, 0, 0, 2)), W + 2)


def two_columns(left, right, gap=4, ratio=(1, 1)):
    """LEFT and RIGHT renderables side by side, each wrapping in its own column."""
    from rich.table import Table
    grid = Table.grid(expand=True, padding=(0, gap))
    grid.add_column(ratio=ratio[0])
    grid.add_column(ratio=ratio[1])
    grid.add_row(left, right)
    return grid


def done_card(c, card):
    """create-installer's Done card in the wide layout: what to do next on the left, the facts on the right."""
    from rich.console import Group
    from rich.panel import Panel
    from rich.table import Table
    from rich.text import Text
    from rich.padding import Padding
    left = [Text.from_ansi(card['title'])]
    if card.get('sub'):                     # under the title's words, also when it wraps
        left.append(Padding(Text(card['sub'], style=c.style('dim')), (0, 0, 0, 3)))
    if card.get('steps'):
        steps = Table.grid(padding=(0, 2))
        steps.add_column(style=c.style('hao'), no_wrap=True)
        steps.add_column(overflow='fold')
        for i, step in enumerate(card['steps'], 1):
            steps.add_row(str(i), Text.from_ansi(step))
        left += [Text(''), Text(card.get('steps_title') or 'Next', style='bold'), steps]
    if card.get('next'):
        left += [Text('')] + [Text.from_ansi(line) for line in card['next']]
    right = []
    grid = Table.grid(padding=(0, 3))
    grid.add_column(style=c.style('dim'), no_wrap=True)
    grid.add_column(overflow='fold')
    for label, value in card.get('rows', []):
        grid.add_row(label, Text.from_ansi(str(value)))
    if grid.row_count:
        right.append(grid)
    for note in card.get('notes') or ():
        right += [Text(''), Text(note, style=c.style('dim'))]
    if card.get('footer'):
        right += [Text(''), Text.from_ansi(c.paint('dim', '') + card['footer'])]
    body = two_columns(Group(*left), Group(*right), gap=6, ratio=(1, 1))
    return Panel(body, border_style=c.style('ok'), padding=(1, 3), width=card_width(c))


def plan_card(c, rows, statement):
    """The plan card in the wide layout: the plan's rows on the left, the security statement on the right."""
    from rich.console import Group
    from rich.panel import Panel
    from rich.table import Table
    from rich.text import Text
    grid = Table.grid(padding=(0, 3))
    grid.add_column(style=c.style('dim'), no_wrap=True)
    grid.add_column(overflow='fold')
    for k, v in rows:
        grid.add_row(k, Text.from_ansi(v))
    right = Group(Text('Security', style=c.style('warn')), Text(''), Text(statement))
    return Panel(two_columns(grid, right, gap=6, ratio=(3, 2)), title=Text(' Plan ', style='bold'), title_align='left',
                 border_style=c.style('dim'), padding=(1, 3), width=card_width(c))


def stopped_body(c, s, x, reasons, command):
    """The STOPPED report's body in the wide layout: what happened and why on the left, what to do on the right."""
    from rich.console import Group
    from rich.table import Table
    from rich.text import Text
    import console_ui as console
    dim = console.rich_style(s.codes['dim'])
    grid = Table.grid(padding=(0, 2))
    grid.add_column(style=dim, no_wrap=True)
    grid.add_column()
    for label, text in reasons:
        if text:
            grid.add_row(label, text)
    left = [Text(console.Console.sentence(x.what or 'it stopped'), style='bold')]
    if grid.row_count:
        left += [Text(''), grid]
    if x.unknown:
        gaps = Table.grid(padding=(0, 2))
        gaps.add_column(style=console.rich_style(s.codes['warn']), no_wrap=True)
        gaps.add_column(overflow='fold')
        for what, detail in x.unknown:
            gaps.add_row(what, detail)
        left += [Text(''), Text('Not proven on this Mac', style='bold'), gaps]
    right = []
    if x.options:
        todo = Table.grid(padding=(0, 2))
        todo.add_column(justify='right', style=dim)
        todo.add_column()
        for i, o in enumerate(x.options, 1):
            todo.add_row(str(i), Text.from_ansi(command(o)))
        right += [Text('What you can do', style='bold'), Text(''), todo]
    if x.log:
        right += [Text(''), Text('Full log  %s' % x.log, style=dim)]
    return two_columns(Group(*left), Group(*right), gap=6, ratio=(1, 1))
