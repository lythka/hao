"""src/progress.py: a backend's output goes to the log; the screen gets the install's phases in plain words."""
import io
import json
import os
from pathlib import Path
import re
import sys
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / 'src'))
import console_ui as CON      # noqa: E402
import progress as PROG    # noqa: E402

ASSEMBLY = '''golden-assemble.sh: caffeinate -dimsu keeps this Mac awake until the assembly ends (pid 1241)
tar: Could not pack extended attributes: Too many levels of symbolic links
STEP layout
Started partitioning on disk0
STEP golden-system
STEP golden-system
RESULT rc=0
STEP group-volumes
STEP golden-finalize
STEP golden-data
STEP tahoe-extensions
STEP boot-and-esp
STEP hardware
{"installed": ["AppleIntelHD4000Graphics.kext"]}
STEP recipes
STEP recipe darwin27-kernel
STEP recipe golden-gate-userspace
@hao {"ev": "progress", "done": 3, "total": 4, "unit": "files"}
STEP recipe golden-gate-hello
STEP recipe golden-gate-store
STEP cache-build
STEP cache-install
STEP snapshot
STEP posts
STEP post hao-opencore
STEP post golden-gate-shader-caches
STEP efi-bundle
Volume EFI on disk0s1 unmounted
RESULT rc=0
'''
GROUPS = {'base': ['darwin27-kernel', 'golden-gate-userspace', 'hao-opencore'],
          'metal-3802': ['golden-gate-hello'], 'intel-hd4000': ['golden-gate-shader-caches'],
          '(no pack)': ['golden-gate-store']}


def sq(text):
    """TEXT with each run of spaces after a word made two: the check-mark column's padding is not what is tested."""
    return re.sub(r'(?<=\S) {2,}', '  ', text)


class Pipe(io.StringIO):
    encoding = 'utf-8'

    def isatty(self):
        return False


class Tty(Pipe):
    def isatty(self):
        return True


class FakeProcess:
    def __init__(self, text, rc):
        self.stdout = io.BytesIO(text.encode())
        self.rc = rc

    def wait(self):
        return self.rc

    def terminate(self):
        pass


def popen_of(text, rc=0, seen=None):
    def popen(argv, **kw):
        if seen is not None:
            seen.append((argv, kw))
        return FakeProcess(text, rc)
    return popen


def render(text=ASSEMBLY, rc=0, level='steps', out=None, env=None):
    out = out if out is not None else Pipe()
    c = CON.Console(level, out=out, err=out, env=env if env is not None else {'TERM': 'xterm-256color', 'HAO_THEME': 'dark'})
    with tempfile.TemporaryDirectory() as d:
        log = Path(d) / 'install.log'
        r = PROG.Runner(c, 'install', groups=GROUPS, log=log, popen=popen_of(text, rc), env={})
        got = r(['sh', '/Volumes/HAO/kit/assembly-source/golden-assemble.sh', 'KIT', 'LOCAL'])
        logged = log.read_text()
    return got, sq(out.getvalue()), logged, r, c


class Steps(unittest.TestCase):
    def test_phases_in_plain_words(self):
        rc, out, logged, _, c = render()
        self.assertEqual(rc, 0)
        self.assertEqual([e['step'] for e in c.events if e['ev'] == 'step.start'],
                         [p.title for p in PROG.INSTALL])
        self.assertEqual(len([e for e in c.events if e['ev'] == 'step.end']), 8)
        self.assertIn('[8/8] Made the disk bootable', out)
        for word in ('recipe', 'BootKC', 'Preboot', 'Tahoe', 'OCLP', 'packs'):
            self.assertNotIn(word, out)


    def test_internal_names_and_chatter_only_in_the_log(self):
        _, out, logged, _, _ = render()
        for word in ('golden-gate-userspace', 'caffeinate', 'tar:', 'RESULT', 'Volume EFI', 'AppleIntelHD4000Graphics.kext', 'recipe darwin'):
            self.assertNotIn(word, out)
            self.assertIn(word, logged)
        self.assertIn('### exit 0', logged)

    def test_failure_names_the_last_error_and_the_log(self):
        text = ASSEMBLY.split('STEP snapshot')[0] + 'STEP snapshot\nunmount of /Volumes/macOS refused: Resource busy\nRESULT rc=1\n'
        rc, out, _, r, c = render(text, rc=1)
        self.assertEqual(rc, 1)
        self.assertIn('Finishing the system stopped', out)
        x = r.explain(CON.Stopped('the build onto /dev/disk0 failed (exit 1) in step snapshot',
                                  why='the disk is erased and incomplete; it will not start', options=['run it again']))
        self.assertIsNone(x.cause)
        self.assertIn('Resource busy', r.error)
        self.assertTrue(x.log.endswith('install.log'))
        err = Pipe()
        c2 = CON.Console('steps', out=err, err=err, env={})
        c2.stopped(x)
        report = sq(err.getvalue())
        for part in ('STOPPED', 'The build onto /dev/disk0 failed', 'Why', 'The disk is erased and incomplete',
                     'What you can do', '1  Run it again', 'Full log  ', 'Now  '):
            self.assertIn(part, report)

    def test_a_stop_between_lines_marks_its_step(self):
        text = ASSEMBLY.split('STEP post hao-opencore')[0] + 'unmount of /Volumes/macOS refused\n'
        _, out, _, _, _ = render(text, rc=1)
        self.assertIn('Making the disk bootable stopped', out)
        self.assertNotIn('/Volumes', out)

    def test_a_backend_stop_event_replaces_the_generic_report(self):
        text = 'STEP layout\n@hao {"ev": "stop", "what": "the disk is too small", "options": ["use a 256 GB disk"]}\n'
        _, _, _, r, _ = render(text, rc=2)
        x = r.explain(CON.Stopped('the build failed (exit 2)', options=['run it again']))
        self.assertEqual(x.what, 'the disk is too small')
        self.assertEqual(x.options, ['use a 256 GB disk', 'run it again'])

    def test_quiet_is_one_bar(self):
        _, out, _, _, c = render(level='quiet')
        self.assertNotIn('%', out)
        self.assertNotIn('Prepare the disk', out)
        self.assertEqual(len([e for e in c.events if e['ev'] == 'step.end']), 8)
        self.assertIn('Made the disk bootable', out)


    def test_json_level_prints_events_only(self):
        _, out, _, _, c = render(level='json')
        import json
        evs = [json.loads(l) for l in out.splitlines()]
        self.assertIn('step.start', {e['ev'] for e in evs})
        self.assertIn('backend', {e['ev'] for e in evs})
        self.assertFalse(any('\033[' in l for l in out.splitlines()))

    def test_terminal_redraws_in_place_with_colour(self):
        _, out, _, _, c = render(out=Tty())
        self.assertIsInstance(c.surface, CON.RichSurface)             # the vendored Rich draws the live line
        self.assertIn('\033[?25l', out)                                # cursor hidden while a line is live
        self.assertIn('\033[2K', out)                                  # the live line erased, its final line drawn
        self.assertIn('[1/8] Partitioning the disk', CON.plain(out))
        self.assertIn('\033[38;5;78m✓\033[0m', out)

    def test_the_given_environment_wins_over_the_process(self):
        # Rich used to read os.environ: a runner started from TERM=dumb or with NO_COLOR set drew nothing live and
        # no colour although the console had been given a colour terminal (the v0.0.1 pre-release CI run).
        from unittest import mock
        with mock.patch.dict(os.environ, {'TERM': 'dumb', 'NO_COLOR': '1'}):
            _, out, _, _, c = render(out=Tty())
        self.assertIsInstance(c.surface, CON.RichSurface)
        self.assertIn('\033[?25l', out)
        self.assertIn('\033[38;5;78m✓\033[0m', out)

    def test_without_rich_the_console_redraws_itself(self):
        _, out, _, _, c = render(out=Tty(), env={'TERM': 'xterm-256color', 'HAO_THEME': 'dark', 'HAO_NO_RICH': '1'})
        self.assertIsInstance(c.surface, CON.PlainSurface)
        self.assertIn('\r\033[K', out)
        self.assertIn('\033[38;5;78m✓\033[0m', out)

    def test_record_saves_what_was_drawn(self):
        with tempfile.TemporaryDirectory() as d:
            svg = Path(d) / 'run.svg'
            _, _, _, _, c = render(out=Tty(), env={'TERM': 'xterm-256color', 'HAO_THEME': 'dark', 'HAO_RECORD': str(svg)})
            self.assertTrue(c.save_record())
            text = svg.read_text()
        self.assertIn('<svg', text)
        self.assertIn('Partitioned&#160;the&#160;disk', text)
        self.assertNotIn('raw command', text)                        # finished lines only, no live frames

    def test_no_colour_and_dumb_terminal_are_plain(self):
        for env in ({'NO_COLOR': '1', 'TERM': 'xterm'}, {'TERM': 'dumb'}):
            _, out, _, _, _ = render(out=Tty(), env=env)
            self.assertNotIn('\033[', out)
            self.assertNotIn('\r', out)

    def test_the_child_knows_it_is_rendered(self):
        seen = []
        c = CON.Console('steps', out=Pipe(), env={})
        with tempfile.TemporaryDirectory() as d:
            PROG.Runner(c, 'x', log=Path(d) / 'x.log', popen=popen_of('', 0, seen), env={'A': 'b'})(['true'])
        self.assertEqual(seen[0][1]['env']['HAO_EVENTS'], '1')
        self.assertEqual(seen[0][1]['env']['A'], 'b')

    def test_stage_kit_lines_and_packs(self):
        with tempfile.TemporaryDirectory() as d:
            share = Path(d) / 'w' / 'share'
            for folder, size in (('hooks/01-darwin27-kernel', 3000), ('hooks/06-golden-gate-hello', 1000),
                                 ('post/03-golden-gate-shader-caches', 2000), ('hooks/12-golden-gate-store', 10)):
                (share / folder).mkdir(parents=True)
                (share / folder / 'f').write_bytes(b'x' * size)
            src = Path(d) / 'minimal-native-r15'
            src.mkdir()
            (src / 'a').write_bytes(b'y' * 5000)
            text = ('+ zsh /x/pipeline/stages/inputs.sh %s t\nINFO:root:- Adding Lilu.kext 1.7.2\n\033[3J\033[H\033[2J\n'
                    '+ ditto %s %s/assembly-inputs/native\n+ /k/py/bin/python3.12 -I /x/build-efi.py --out e\n'
                    'Kit staged: /k\n' % (share, src, share))
            out = Pipe()
            c = CON.Console('steps', out=out, env={})
            r = PROG.Runner(c, 'create-installer', groups=GROUPS, log=Path(d) / 'c.log', popen=popen_of(text), env={})
            rc = r(['python3', '-I', 'golden-run', 'a.json', '--stage-kit', '--work', str(share.parent)])
        self.assertEqual(rc, 0)
        self.assertEqual([sq(l) for l in out.getvalue().splitlines()], [sq(l) for l in [
            "  stage each recipe's inputs, every one checked against its sha256  ✓",
            '  base  1 files  ✓',
            '  metal-3802  1 files  ✓',
            '  intel-hd4000  1 files  ✓',
            '  other fixes  1 files  ✓',
            "  copy Tahoe's Intel system programs  ████████████████████ 5.0 / 5.0 KB  ✓",
            '  OpenCore for this Mac  ✓']])

    def test_kernel_lines_and_the_proven_build(self):
        with tempfile.TemporaryDirectory() as d:
            kit = Path(d) / 'kit'
            pre = kit / 'hooks' / '01-darwin27-kernel' / 'prelinked'
            pre.mkdir(parents=True)
            (pre / 'prelinked.json').write_text('{"files": {"BootKernelExtensions.kc": "875abf7d221c8ea0ffff"}}')
            text = ('STEP recipes\nSTEP recipe darwin27-kernel\n'
                    'Linked the Darwin 27 kernel (prelinked): Boot 875abf7d221c8ea0 and System collections\n'
                    'STEP posts\nSTEP post hao-opencore\nstamped /x/HaoExec.kext for kernel 037e7b860ac83c67afb8\n'
                    'Installed 4 recorded kernel repairs and IntelCommpage.kext; retained target OCLP settings\n')
            out = Pipe()
            c = CON.Console('steps', out=out, env={})
            r = PROG.Runner(c, 'install', groups=GROUPS, log=Path(d) / 'i.log', popen=popen_of(text), env={})
            r(['sh', str(kit / 'assembly-source' / 'golden-assemble.sh'), str(kit), 'LOCAL'])
        got = sq(out.getvalue())
        self.assertNotIn('BootKC', got)
        self.assertNotIn('HaoExec stamped', got)                      # at -v only; the bind line says it
        self.assertNotIn('IntelCommpage', got)


class Round5(unittest.TestCase):
    def test_binder_record_gives_the_bind_lines(self):
        with tempfile.TemporaryDirectory() as d:
            rec = Path(d) / 'local' / 'work' / 'post' / 'hao-opencore'
            rec.mkdir(parents=True)
            (rec / 'kc-binder.json').write_text(json.dumps({
                'mode': 'binder', 'commpage_table': {'load_time': True},
                'points': {'site': {'segment': '__TEXT', 'offset': '0x8ffa02', 'length': 104, 'fields': 9},
                           'pv_addresses.pv_zone': {'segment': '__DATA_CONST', 'offset': '0x111a0'}},
                'patches': [{'comment': 'Initialize early VM range', 'offset': '0x9efa02', 'length': 104}]}))
            text = 'STEP posts\nSTEP post hao-opencore\nInstalled 4 recorded kernel repairs and IntelCommpage.kext\n'
            for level, want, absent in (('steps', 'Made the disk bootable', 'early-vm.site'),
                                        ('edits', 'early-vm.site  __TEXT +0x8ffa02  104 bytes  9 fields  ✓', None)):
                out = Pipe()
                c = CON.Console(level, out=out, env={})
                PROG.Runner(c, 'install', groups=GROUPS, log=Path(d) / 'i.log', popen=popen_of(text), env={})(
                    ['sh', 'golden-assemble.sh', str(Path(d) / 'kit'), str(Path(d) / 'local')])
                got = sq(out.getvalue())
                self.assertIn(want, got)
                if level == 'edits':
                    self.assertIn('→ 1 OpenCore patches written · HaoExec stamped · IntelCommpage table filled', got)
                else:
                    self.assertNotIn('OpenCore patches', got)
                if absent:
                    self.assertNotIn(absent, got)

    def test_the_system_copy_is_a_bar(self):
        c = CON.Console('steps', out=Pipe(), env={})
        r = PROG.Runner(c, 'install', log='/dev/null', popen=popen_of(''), env={})
        view = PROG.Assembly(r)
        view.start()
        view.step('golden-system')
        view.event(dict(ev='progress', operation='copy-system', done=4_000_000_000,
                        total=10_000_000_000, unit='bytes', files_done=4, files_total=10))
        self.assertEqual((view.task.done, view.task.total, view.task.unit), (4_000_000_000, 10_000_000_000, 'bytes'))
        self.assertIn('4.0 / 10.0 GB', CON.plain(view.task.render()))
        view.step('group-volumes')
        self.assertIsNone(view.task.total)
        view.end(0)
        self.assertEqual([e for e in c.events if e['ev'] == 'step.end'][-1]['counter']['done'], 4_000_000_000)


    def test_stopped_says_what_was_left_untouched(self):
        text = 'STEP layout\nSTEP golden-system\nerror: copy failed\n'
        _, _, _, r, _ = render(text, rc=1)
        x = r.explain(CON.Stopped('the build onto /dev/disk0 failed (exit 1)'))
        self.assertEqual(x.untouched, 'The destination disk may be incomplete. Start from the USB installer to try again.')

    def test_unproven_mac_lists_what_is_not_proven(self):
        x = CON.Stopped('this Mac is not proven for this release', code=5,
                        unknown=[('GPU 8086:0126', 'Intel HD 3000: no pack')],
                        options=['install anyway: /Volumes/HAO/install --unproven'])
        for env, out in (({}, Pipe()), ({'TERM': 'xterm-256color', 'HAO_THEME': 'dark'}, Tty())):
            c = CON.Console('steps', out=out, err=out, env=env)
            c.stopped(x)
            text = CON.plain(out.getvalue())
            self.assertIn('Not proven on this Mac', text)
            self.assertIn('GPU 8086:0126', text)
            self.assertIn('Intel HD 3000: no pack', text)
        self.assertEqual(c.events[-1]['unknown'], [['GPU 8086:0126', 'Intel HD 3000: no pack']])

    def test_commands_in_what_you_can_do_are_bold(self):
        err = Tty()
        c = CON.Console('steps', out=err, err=err, env={'TERM': 'xterm-256color', 'HAO_THEME': 'dark', 'HAO_NO_RICH': '1'})
        c.stopped(CON.Stopped('x', options=['run it again: sudo ./hao create-installer', 'save a report: /Volumes/HAO/report (attach it)']))
        out = err.getvalue()
        self.assertIn('\033[1msudo ./hao create-installer\033[0m', out)
        self.assertIn('\033[1m/Volumes/HAO/report\033[0m (attach it)', out)
        c2 = CON.Console('steps', out=Tty(), err=Tty(), env={'TERM': 'xterm-256color', 'HAO_THEME': 'dark', 'HAO_NO_RICH': '1'})
        c2.stopped(CON.Stopped('x', options=['the logs: /Volumes/HAO/hao-install-1/local/work']))
        self.assertNotIn('\033[1m', c2.err.getvalue().split('What you can do')[1])      # a folder, not a command

    def test_truecolor_uses_the_mockups_colours(self):
        c = CON.Console('steps', out=Tty(), env={'TERM': 'xterm-256color', 'HAO_THEME': 'dark', 'COLORTERM': 'truecolor'})
        self.assertEqual(c.ok, '\033[38;2;98;211;148m✓\033[0m')


class Sizes(unittest.TestCase):
    def test_a_shared_input_row_counts_once(self):
        with tempfile.TemporaryDirectory() as d:
            for recipe in ('02-golden-gate-userspace', '16-golden-gate-native-identities'):
                f = Path(d) / 'hooks' / recipe / 'inputs' / 'golden_gate_userspace' / 'os.dmg'
                f.parent.mkdir(parents=True)
                f.write_bytes(b'z' * 4096)
                (Path(d) / 'hooks' / recipe / 'make.sh').write_bytes(b'#' * 10)
            got = PROG.recipe_folders(d)
        self.assertEqual(got, {'golden-gate-userspace': (2, 4106), 'golden-gate-native-identities': (2, 10)})


class Downloads(unittest.TestCase):
    def test_each_download_is_a_bar_with_its_check(self):
        rows = [{'name': 'InstallAssistant-26B131.pkg', 'size': 2000, 'url': 'https://swcdn.apple.com/x'},
                {'name': 'KDK_25G330.kdk', 'size': 10, 'url': 'https://x'}]
        seen = []

        def fetch(rows_, cache, on_event=None):
            on_event({'ev': 'fetch', 'name': rows_[0]['name'], 'url': 'u', 'size': 2000})
            for done in (500, 2000):
                on_event({'ev': 'progress', 'name': rows_[0]['name'], 'done': done, 'size': 2000})
            on_event({'ev': 'ok', 'name': rows_[0]['name'], 'sha256': 'ab'})
            on_event({'ev': 'reused', 'name': rows_[1]['name'], 'sha256': 'cd'})
        out = Pipe()
        c = CON.Console('steps', out=out, env={})
        acq = PROG.download_view(c, {'fetch': fetch, 'load': None}, lambda r: 'apple' if 'apple' in r.get('url', '') else '')
        acq['fetch'](rows, '/cache', on_event=seen.append)
        lines = [sq(l) for l in out.getvalue().splitlines()]
        self.assertEqual(lines, ['  Apple  InstallAssistant-26B131.pkg  ' + '█' * 20 + ' 2.0 / 2.0 KB  sha256 ✓',
                                 '         KDK_25G330.kdk  already downloaded, sha256 ✓'])
        self.assertEqual([e['ev'] for e in seen], ['fetch', 'ok', 'reused'])     # byte counts stay on the bar
        self.assertIs(acq['load'], None)


class Edits(unittest.TestCase):
    def test_show_edits_prints_a_recipes_declared_edits(self):
        out = Pipe()
        c = CON.Console('edits', out=out, env={})
        PROG.show_edits(c, 'golden-gate-hello')
        text = out.getvalue()
        for part in ('golden-gate-hello', 'System/Library/Frameworks/Metal.framework/Versions/A/Metal', 'origin  OCLP',
                     'edit 1/3', 'hello-not-skipped', 'bytes  B0 01', '→   B0 00', 'asm    mov al,1  →  mov al,0', 'why    ',
                     'sign    ad hoc, once'):
            self.assertIn(part, text)

    def test_a_tree_on_a_rich_terminal(self):
        out = Tty()
        c = CON.Console('edits', out=out, env={'TERM': 'xterm-256color', 'HAO_THEME': 'dark'})
        PROG.show_edits(c, 'golden-gate-hello', pack='metal-3802')
        text = CON.plain(out.getvalue())
        self.assertIn('golden-gate-hello  metal-3802', text)
        self.assertIn('└── ', text)                                     # Rich's tree guides
        self.assertIn('hello-not-skipped', text)

    def test_not_shown_below_the_edits_level(self):
        out = Pipe()
        PROG.show_edits(CON.Console('files', out=out, env={}), 'golden-gate-hello')
        self.assertEqual(out.getvalue(), '')


class Live(unittest.TestCase):
    def test_bars_fit_80_columns(self):
        c = CON.Console('steps', out=Tty(), env={'TERM': 'xterm-256color', 'HAO_THEME': 'dark', 'HAO_NO_RICH': '1'})
        c.width = lambda: 80
        t = c.task('  copy Recovery files', total=1500 * 10 ** 6, unit='bytes')
        t.update(done=10 ** 9)
        self.assertLessEqual(len(CON.plain(t.render())), 80)
        q = c.task('Installing macOS 27', 'quiet', total=1000, unit='%')
        q.width, q.bar_at = 30, 0
        q.update(done=500)
        self.assertIn('█' * 15, CON.plain(q.render()))                 # the --quiet bar keeps its 30 cells
        q.drop()
        t.drop()

    def test_heartbeat_without_a_terminal(self):
        now = [0.0]
        out = Pipe()
        c = CON.Console('steps', out=out, env={}, clock=lambda: now[0])
        t = c.task('  build the system cryptex')
        now[0] = 31
        t.update()
        now[0] = 45
        t.update()
        now[0] = 62
        t.update()
        t.end(True)
        self.assertEqual([sq(l) for l in out.getvalue().splitlines()], [
            '  ... build the system cryptex (31s so far)',
            '  ... build the system cryptex (1m 02s so far)',
            '  build the system cryptex  ✓  1m 02s'])

    def test_ascii_when_not_utf8_or_asked(self):
        c = CON.Console('steps', out=Pipe(), env={'HAO_ASCII': '1'})
        self.assertFalse(c.utf)
        self.assertEqual(CON.bar(0.5, 4, utf=False), '##..')
        self.assertEqual(sq(plain_task(c, 2, 4)), '  x  ##########.......... 2/4 files')

    def test_palette_choice(self):
        c = CON.Console('steps', out=Tty(), env={'TERM': 'xterm-256color', 'HAO_PALETTE': '8'})
        self.assertEqual(c.ok, '\033[32m✓\033[0m')
        c = CON.Console('steps', out=Tty(), env={'TERM': 'xterm-256color', 'HAO_THEME': 'dark'})
        self.assertEqual(c.ok, '\033[38;5;78m✓\033[0m')
        c = CON.Console('steps', out=Tty(), env={'TERM': 'xterm-256color', 'HAO_THEME': 'light'})
        self.assertEqual(c.ok, '\033[38;5;28m✓\033[0m')
        # colour means one thing: checked green is not hao's teal, Tahoe is not the erase amber (12-02 review)
        for table in (CON.SGR_DARK, CON.SGR_LIGHT, CON.SGR_8, CON.TRUE_DARK, CON.TRUE_LIGHT):
            self.assertNotEqual(table['ok'], table['hao'])
            self.assertNotEqual(table['tahoe'], table['warn'])

    def test_no_question_to_the_terminal_without_colour(self):
        asked = []
        saved = CON.ask_background
        CON.ask_background = lambda timeout=0.2: asked.append(1)
        try:
            del CON._THEME[:]
            CON.Console('steps', out=Pipe(), env={'TERM': 'xterm-256color'})
            CON.Console('json', out=Tty(), env={'TERM': 'xterm-256color'})
        finally:
            CON.ask_background = saved
        self.assertEqual(asked, [])

    def test_theme_from_the_terminals_answer(self):
        del CON._THEME[:]
        terminal = {'TERM_PROGRAM': 'Apple_Terminal'}
        self.assertEqual(CON.theme(terminal, ask=lambda: (1.0, 1.0, 1.0)), 'light')
        del CON._THEME[:]
        self.assertEqual(CON.theme(terminal, ask=lambda: None), 'dark')
        del CON._THEME[:]

    def test_spinner_is_braille_on_utf8_and_ascii_elsewhere(self):
        # the 12-02 concept: a braille spinner where the terminal is UTF-8, the ASCII one where it is not
        self.assertEqual(CON.SPIN[True], '⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏')
        self.assertEqual(CON.SPIN[False], '-\\|/')

    def test_fit_keeps_a_redrawn_line_on_one_row(self):
        s = '\033[1mabcdefghij\033[0m'
        self.assertEqual(CON.plain(CON.fit(s, 5)), 'abcd…')
        self.assertEqual(CON.fit('abc', 5), 'abc')

    def test_elapsed(self):
        self.assertEqual([CON.elapsed(s) for s in (5, 232, 3725)], ['5s', '3m 52s', '1h 02m'])


def plain_task(c, done, total):
    t = c.task('  x', total=total, unit='files')
    t.update(done=done)
    line = CON.plain(t.render(final=True))
    t.drop()
    return line


class Hooks(unittest.TestCase):
    def test_entry_point_routes_backends_through_the_console(self):
        import importlib.machinery
        import importlib.util
        import types
        loader = importlib.machinery.SourceFileLoader('hao_entry', str(HERE.parent / 'hao'))
        spec = importlib.util.spec_from_loader('hao_entry', loader)
        hao = importlib.util.module_from_spec(spec)
        loader.exec_module(hao)
        calls = []
        build = types.SimpleNamespace(
            resolve=lambda a, c, cmd: ({'model': 'MacBookPro9,2', 'packs': ['base']}, 'path', {'golden_build': '26B131'},
                                       {'base': ['x']}),
            show_steps=lambda c, cmd, groups: calls.append(('plan', cmd)),
            STEPS={'install': ('a', 'b')})
        inst = types.SimpleNamespace(prepare_kit=lambda a, c, path, run=None: calls.append(('kit', run)))
        c = CON.Console('steps', out=Pipe(), env={})
        c.run = PROG.Runner(c, 'install', log='/dev/null')
        a = types.SimpleNamespace(dry_run=False)
        hao.hook_backends(a, c, build, inst)
        build.resolve(a, c, 'install')
        self.assertEqual(c.run.groups, {'base': ['x']})
        build.show_steps(c, 'install', {})                  # default level, a real install: no plan before ERASE
        build.show_steps(c, 'create-installer', {})
        inst.prepare_kit(a, c, 'p')
        self.assertEqual(calls, [('plan', 'create-installer'), ('kit', c.run)])
        hao.hook_backends(a, c, build, inst)                  # twice wraps once
        out = Pipe()
        hao.detection(CON.Console('edits', out=out, env={}), {'packs': ['intel-hd4000', 'mbp92'], 'board_id': 'Mac-X',
                      'model': 'MacBookPro9,2', 'gpu_name': 'Intel HD Graphics 4000 (Ivy Bridge)',
                      'oclp_patchsets': ['Intel Ivy Bridge']})
        self.assertIn(sq('  GPU     Intel HD 4000                 → Intel Ivy Bridge          → intel-hd4000'), sq(out.getvalue()))
        self.assertIn(sq('  Board   Mac-X                         → MacBookPro9,2             → mbp92'), sq(out.getvalue()))
        self.assertEqual(hao.dev_label('v0.1.0-alpha.1-78-g73b28ae2e743'), 'dev 73b28ae2')
        self.assertEqual(hao.dev_label('v0.1.0-alpha.1-78-g73b28ae2e743-dirty'), 'dev 73b28ae2+')
        self.assertEqual(hao.dev_label('73b28ae2e743'), 'dev 73b28ae2')
        self.assertEqual(build.resolve.original.__name__, '<lambda>')


if __name__ == '__main__':
    unittest.main()



class RunnerEnv(unittest.TestCase):
    """installer.prepare_kit passes env= (KIT_ON_DRIVE) through the console's runner: it reaches the process once."""
    def test_caller_env_reaches_the_process(self):
        seen = []
        c = CON.Console('quiet', out=Pipe(), err=Pipe(), env={})
        with tempfile.TemporaryDirectory() as d:
            PROG.Runner(c, 'create-installer', log=Path(d) / 'c.log', popen=popen_of('', 0, seen), env={'A': 'b'})(
                ['true'], env={'KIT_ON_DRIVE': '/Volumes/HAO/.hao-build'})
        env = seen[0][1]['env']
        self.assertEqual(env.get('KIT_ON_DRIVE'), '/Volumes/HAO/.hao-build')
        self.assertEqual(env.get('HAO_EVENTS'), '1')


class InstallerOutput(unittest.TestCase):
    def test_child_output_is_only_in_events_and_log(self):
        noisy = '$ command.py /var/folders/example\nplaced 39\nGENERATE.md owner waiver\n'
        for level in ('steps', 'quiet', 'json'):
            with self.subTest(level=level), tempfile.TemporaryDirectory() as d:
                out = Pipe()
                c = CON.Console(level, out=out, colour=False)
                c.build_task = c.task('[3/3] Build', 'quiet')
                runner = PROG.Runner(c, 'create-installer', log=Path(d)/'backend.log',
                                     popen=popen_of(noisy + '@hao {"ev":"progress","done":4,"total":8,"unit":"bytes"}\n'))
                self.assertEqual(runner(['producer']), 0)
                self.assertEqual((c.build_task.done, c.build_task.total), (4, 8))
                c.build_task.end(True)
                captured = '\n'.join(e['text'] for e in c.events if e['ev'] == 'backend.output')
                for token in ('$ command.py', 'placed 39', 'GENERATE.md owner waiver'):
                    self.assertIn(token, captured)
                    self.assertIn(token, (Path(d)/'backend.log').read_text())
                    if level != 'json':
                        self.assertNotIn(token, out.getvalue())
                if level == 'json':
                    for line in out.getvalue().splitlines():
                        self.assertIsInstance(json.loads(line), dict)

    def test_build_clears_previous_counts_between_commands(self):
        c = CON.Console(out=Pipe(), colour=False)
        c.build_task = c.task('[3/3] Build')
        view = PROG.InstallerBuild(PROG.Runner(c, 'create-installer'))
        view.progress(8, 8, 'bytes')
        view.start()
        self.assertIsNone(c.build_task.total)
        self.assertEqual(c.build_task.tail, 'preparing the installer')
        c.build_task.drop()

    def test_plain_and_rich_lines_fit_terminal(self):
        from unittest import mock
        for colour in (False, True):
            for width in (60, 210):
                with self.subTest(colour=colour, width=width), mock.patch.dict(os.environ, COLUMNS=str(width)):
                    out = Pipe()
                    c = CON.Console(out=out, colour=colour, env={'TERM':'xterm-256color', 'HAO_THEME':'dark'})
                    c.wrap = True
                    c.print('word ' * 70)
                    c.close()
                    self.assertLessEqual(max(map(len, CON.plain(out.getvalue()).splitlines())), min(width,100))

    def test_interrupted_fetch_ends_as_failed(self):
        import installer
        from unittest import mock
        c = CON.Console(out=Pipe(), colour=False)
        class AcquireError(Exception):
            pass
        acquire = dict(load=lambda *a, **kw: [dict(name='file', size=10)],
                       fetch=mock.Mock(side_effect=KeyboardInterrupt), AcquireError=AcquireError)
        with self.assertRaises(KeyboardInterrupt):
            installer.download(c, 'release.json', 'cache', acquire, False)
        self.assertIsNone(c.live)
        self.assertFalse([e for e in c.events if e['ev'] == 'task.end'][-1]['ok'])

    def test_unexpected_failure_is_reported_without_traceback(self):
        import contextlib
        import runpy
        import types
        from unittest import mock
        hao = runpy.run_path(str(HERE.parent/'hao'))
        out, err, events = Pipe(), Pipe(), []
        def save(command, argv, rows):
            events.extend(rows)
            return 'create-installer.json'
        def fail(a, c):
            raise ValueError('internal command.py detail')
        with mock.patch.dict(hao['guarded'].__globals__, hook_backends=lambda *a: None,
                             finish_line=lambda *a: None), mock.patch.object(hao['REP'], 'save_log', save), \
             contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            rc = hao['guarded'](fail, log='create-installer')(types.SimpleNamespace(dry_run=True))
        self.assertEqual(rc, 1)
        self.assertIn('command stopped unexpectedly: a fault in hao', err.getvalue())
        self.assertIn('An internal error (ValueError)', err.getvalue())
        self.assertNotIn('Traceback', out.getvalue()+err.getvalue())
        self.assertNotIn('command.py', out.getvalue()+err.getvalue())
        self.assertIn('Full log  create-installer.json', out.getvalue())
        self.assertIn('ValueError', next(e['traceback'] for e in events if e['ev'] == 'crash'))

    def test_build_estimate_spans_rows_and_child_commands(self):
        now = [0]
        c = CON.Console(out=Pipe(), colour=False, clock=lambda: now[0])
        c.build_task = c.task('[3/3] Build')
        runner = PROG.Runner(c, 'create-installer')
        view = PROG.InstallerBuild(runner)
        view.event(dict(ev='build.row', done=2, total=20, count=2))
        now[0] = 120
        view.progress(50, 100, 'bytes')
        self.assertEqual(c.build_task.done, 3)
        self.assertEqual(c.build_task.total, 22)
        self.assertIn('min left', c.build_task.tail)
        next_view = PROG.InstallerBuild(runner, phase='kit')
        self.assertIs(next_view.estimate, view.estimate)
        self.assertEqual(next_view.estimate['started'], 0)
        next_view.end(0)
        self.assertEqual(c.build_task.done, 21)
        c.build_task.drop()

    def test_build_estimate_weighs_a_long_first_row(self):
        # the IPSW stream is most of the work: a quarter through it after 5 minutes is not "9 hours left"
        now = [0]
        c = CON.Console(out=Pipe(), colour=False, clock=lambda: now[0])
        c.build_task = c.task('[3/3] Build')
        view = PROG.InstallerBuild(PROG.Runner(c, 'create-installer'))
        view.event(dict(ev='build.row', done=0, total=40, count=20, reserve=[2, 8]))
        now[0] = 300
        view.progress(25, 100, 'bytes')
        self.assertEqual((c.build_task.done, c.build_task.total), (5, 50))
        self.assertIn('about 45 min left', c.build_task.tail)
        # the figure counts down and never jumps up: a slower stretch raises it only gradually
        now[0] = 310
        view.progress(25, 100, 'bytes')
        self.assertIn('about 45 min left', c.build_task.tail)
        c.build_task.drop()

    def test_build_steps_are_shown_by_name(self):
        # each make-on-mac step by name: done/kept become lines above the bar, the running one labels the bar, a
        # failed one is named for the STOPPED message
        now = [0]
        pipe = Pipe()
        c = CON.Console(out=pipe, colour=False, clock=lambda: now[0])
        c.build_task = c.task('[3/3] Build')
        view = PROG.InstallerBuild(PROG.Runner(c, 'create-installer'))
        view.event(dict(ev='build.row', done=0, total=40, count=10, reserve=[2, 8]))
        view.event(dict(ev='build.step', state='kept', rows=['golden_gate_userspace']))
        view.event(dict(ev='build.step', state='start', rows=['tahoe_kmutil', 'tahoe_basesystem']))
        now[0] = 120
        view.progress(50, 100, 'bytes')
        self.assertIn('Intel drivers, tools, Recovery', c.build_task.tail)
        self.assertLess(c.build_task.tail.index('min left'), c.build_task.tail.index('Intel drivers'))
        view.event(dict(ev='build.step', state='done', rows=['tahoe_kmutil'], seconds=271))
        view.event(dict(ev='build.step', state='failed', rows=['hao_runtime'], why='hao_runtime did not match'))
        c.build_task.drop()
        text = pipe.getvalue()
        self.assertIn("✓ macOS 27 system", text)          # the mark leads every step row
        self.assertIn('done before', text)
        self.assertIn('Tahoe 25G342', text)
        self.assertIn('✗ hao-runtime: ARM programs on Intel', text)
        self.assertIn('4m 31s', text)
        self.assertEqual(view.estimate['failed'], 'hao-runtime: ARM programs on Intel')
        # the step lines fit the Recovery Terminal's 80 columns (the live line is fitted to the terminal itself; the
        # "..." heartbeat is for pipes and logs)
        for line in text.splitlines():
            if not line.lstrip().startswith('...'):
                self.assertLessEqual(len(line), 80, line)

    def test_braille_spins_here_never_from_the_installer(self):
        self.assertEqual(CON.Console(out=Pipe(), colour=False, env={'LANG': 'en_US.UTF-8'}).spin, CON.SPIN[True])
        self.assertEqual(CON.Console(out=Pipe(), colour=False, env={'LANG': 'en_US.UTF-8', 'HAO_STICK': '1'}).spin,
                         '-\\|/')

    def test_netboot_plans_no_drive_step_and_the_write_hint_is_honest(self):
        c = CON.Console(out=Pipe(), colour=False, clock=lambda: 0)
        c.build_task = c.task('[3/3] Build')                      # NetBoot: no drive_label
        view = PROG.InstallerBuild(PROG.Runner(c, 'create-installer'))
        view.event(dict(ev='build.plan', steps=[dict(rows=['hao_runtime'], kept=False)]))
        self.assertEqual([st['key'] for st in view.estimate['plan']], ['hao_runtime'])
        c.build_task.drive_label = 'SanDisk'
        view.event(dict(ev='build.plan', steps=[dict(rows=['hao_runtime'], kept=False)]))
        self.assertEqual([st['key'] for st in view.estimate['plan']], ['hao_runtime', 'write'])
        view.estimate.update(writing=True)
        view.block(view.estimate)
        self.assertIn('incomplete', c.build_task.detail)
        c.build_task.drop()

    def test_every_weighed_build_row_has_a_name(self):
        import json
        w = json.loads((HERE.parents[2] / 'pipeline/build-weights.json').read_text())['rows']
        named = {r for s in json.loads((HERE.parent / 'data/build-steps.json').read_text())['steps'] for r in s['rows']}
        self.assertEqual(sorted(set(w) - named), [])

    def test_installer_nonterminal_heartbeat_stays_at_thirty_seconds(self):
        import contextlib
        import runpy
        import types
        from unittest import mock
        hao = runpy.run_path(str(HERE.parent/'hao'))
        seen = []
        with mock.patch.dict(hao['guarded'].__globals__, hook_backends=lambda *a: None,
                             finish_line=lambda *a: None), mock.patch.object(hao['REP'], 'save_log', return_value=None), \
             mock.patch.object(CON, 'animate_for', return_value=False), contextlib.redirect_stdout(Pipe()):
            rc = hao['guarded'](lambda a, c: seen.append(c.heartbeat) or 0,
                                log='create-installer')(types.SimpleNamespace(dry_run=True))
        self.assertEqual(rc, 0)
        self.assertEqual(seen, [30])


HANGUP_DRIVER = r'''
import runpy, signal, sys
from pathlib import Path
hao = runpy.run_path(sys.argv[1], run_name='hao_module')
for sig in (signal.SIGHUP, signal.SIGTERM):
    signal.signal(sig, hao['hangup'])
sys.path.insert(0, str(Path(sys.argv[1]).parent / 'src'))
import console_ui as CON, progress as PROG
c = CON.Console('steps', colour=False)
try:
    PROG.Runner(c, 'create-installer', log=Path(sys.argv[2]) / 'r.log', env={})(
        ['/bin/sh', '-c', 'echo $$ > %s/child.pid; exec sleep 60' % sys.argv[2]])
except KeyboardInterrupt:
    sys.exit(130)
'''


class Hangup(unittest.TestCase):
    def test_a_closed_terminal_stops_the_backend_it_was_running(self):
        # SIGHUP (the Terminal window closed) reaches hao's process group, not a backend in its own session: hao must
        # stop it, as Ctrl-C does, or it goes on writing to the USB drive while the next run erases it
        import signal
        import subprocess
        import time
        d = Path(tempfile.mkdtemp())
        p = subprocess.Popen([sys.executable, '-I', '-B', '-c', HANGUP_DRIVER, str(HERE.parent / 'hao'), str(d)],
                             process_group=0, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        pid_file = d / 'child.pid'
        for _ in range(200):
            if pid_file.is_file() and pid_file.read_text().strip():
                break
            time.sleep(.05)
        child = int(pid_file.read_text())
        os.killpg(p.pid, signal.SIGHUP)
        self.assertEqual(p.wait(timeout=30), 130)
        alive = True
        for _ in range(100):
            try:
                os.kill(child, 0)
            except ProcessLookupError:
                alive = False
                break
            time.sleep(.05)
        if alive:
            os.kill(child, signal.SIGKILL)
        self.assertFalse(alive, 'the backend outlived hao')


class Cancelled(unittest.TestCase):
    def test_ctrl_c_after_the_erase_says_the_drive_is_erased(self):
        # create-installer erases the drive before the downloads: a Ctrl-C (or a closed window) after that must not
        # end with a bare "cancelled" that leaves the user thinking the drive is as it was
        import contextlib
        import runpy
        import types
        from unittest import mock
        hao = runpy.run_path(str(HERE.parent / 'hao'))
        def interrupted(a, c):
            a.drive_erased = True
            raise KeyboardInterrupt
        out, err = Pipe(), Pipe()
        with mock.patch.dict(hao['guarded'].__globals__, hook_backends=lambda *a: None, finish_line=lambda *a: None), \
             mock.patch.object(hao['REP'], 'save_log', lambda *a: None), \
             contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            rc = hao['guarded'](interrupted, log='create-installer')(types.SimpleNamespace(dry_run=True))
        self.assertEqual(rc, 130)
        self.assertIn('Safe    The USB drive is erased and holds no installer yet', err.getvalue() + out.getvalue())
