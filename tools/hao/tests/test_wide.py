"""The wide layout (dashboard.py): the tiers by width, the Build dashboard, its reflow when the window changes, the
finished steps it holds, and the terminal features by terminal."""
import io
import json
import os
from pathlib import Path
import sys
import unittest
from unittest import mock

HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE.parent / 'src'))
import console_ui as CON      # noqa: E402
import dashboard as DB        # noqa: E402
import progress as PROG       # noqa: E402

ENV = {'TERM': 'xterm-256color', 'HAO_THEME': 'dark'}


class Tty(io.StringIO):
    encoding = 'utf-8'

    def isatty(self):
        return True


def console(cols, env=None, clock=None):
    with mock.patch.dict(os.environ, COLUMNS=str(cols), LINES='47'):
        c = CON.Console('steps', out=Tty(), env=dict(ENV, **(env or {})), **({'clock': clock} if clock else {}))
    c.width = lambda: cols                  # the window this test draws in
    c.height = lambda: 47
    return c


def build(c, now):
    """A Build step half way: nine steps done, one running with bytes, the rest to come."""
    c.release, c.target_model, c.macos_line = 'v0.0.1', 'MacBook Pro (13-inch, Mid 2012)', 'macOS 27.2.1 (26B131)'
    c.build_task = c.task('[3/3] Build', 'quiet')
    c.build_task.drive_label = 'SanDisk Extreme Pro'
    runner = PROG.Runner(c, 'create-installer', log='/tmp/hao-test.log')
    view = PROG.InstallerBuild(runner)
    steps = json.loads((HERE.parent / 'data/build-steps.json').read_text())['steps'][:12]
    view.event(dict(ev='build.plan', steps=[dict(rows=s['rows']) for s in steps]))
    view.event(dict(ev='build.row', done=0, total=48, count=1, reserve=[3, 6]))
    for i, s in enumerate(steps[:9]):
        view.event(dict(ev='build.step', rows=s['rows'], state='start'))
        now[0] += 30
        view.event(dict(ev='build.step', rows=s['rows'], state='done', seconds=30))
        view.event(dict(ev='build.row', done=4 * (i + 1), total=48, count=1, reserve=[3, 6]))
    view.event(dict(ev='build.step', rows=steps[9]['rows'], state='start'))
    for i in range(60):
        now[0] += 5
        view.progress(i * 10 ** 7, 10 ** 9, 'bytes')
    runner.tail.append('interface units: 1640 of 1892 written')
    return view, steps


def frame(c, cols):
    """The live region as drawn at COLS columns, as plain text lines."""
    from rich.console import Console
    with mock.patch.dict(os.environ, COLUMNS=str(cols), LINES='47'):
        out = io.StringIO()
        Console(file=out, width=cols, force_terminal=True, color_system='truecolor').print(c.surface._renderable())
    return [CON.plain(l) for l in out.getvalue().splitlines()]


class Tiers(unittest.TestCase):
    def test_width_decides_the_layout(self):
        for cols, wide, card in ((80, False, 80), (100, False, 80), (119, False, 80), (120, True, 120),
                                 (214, True, 214), (300, True, 300)):   # owner 12-03: the full window
            with self.subTest(cols=cols):
                c = console(cols)
                self.assertEqual(c.wide(), wide)
                self.assertEqual(c.card_width(), card)
                c.close()

    def test_override_and_where_it_never_applies(self):
        self.assertFalse(console(214, {'HAO_LAYOUT': 'narrow'}).wide())
        for c in (CON.Console('steps', out=io.StringIO(), env=ENV),                 # a pipe: the log
                  CON.Console('json', out=Tty(), env=ENV),                          # --log json
                  CON.Console('steps', out=Tty(), env=dict(ENV, NO_COLOR='1'))):    # NO_COLOR
            with mock.patch.dict(os.environ, COLUMNS='214'):
                self.assertFalse(c.wide())

    def test_prose_stays_readable(self):
        c = console(214)
        c.print('word ' * 80)
        c.close()
        self.assertLessEqual(max(len(l) for l in CON.plain(c.out.getvalue()).splitlines()), DB.PROSE_MAX)


class Dashboard(unittest.TestCase):
    def test_wide_frame_holds_every_step_and_fits(self):
        now = [0.0]
        c = console(214, clock=lambda: now[0])
        view, steps = build(c, now)
        lines = frame(c, 214)
        text = '\n'.join(lines)
        for s in steps:
            self.assertIn(s['label'][:24], text)                        # done, running and to come: all of them
        for part in ('Build · step 10 of 13', 'Overall', 'SanDisk Extreme Pro', 'MacBook Pro (13-inch, Mid 2012)',
                     'interface units', 'Ctrl-C stops safely', '/tmp/hao-test.log', 'MB/s'):
            self.assertIn(part, text)
        self.assertLessEqual(max(len(l.rstrip()) for l in lines), DB.CARD_MAX)
        self.assertTrue(any('Darwin 27 Intel kernel' in CON.plain(r) for r in c.deferred))  # held, not printed above
        c.build_task.drop()
        c.close()

    def test_narrow_window_reflows_to_the_80_column_region(self):
        now = [0.0]
        c = console(214, clock=lambda: now[0])
        build(c, now)
        c.width = lambda: 100               # the window made narrower
        lines = frame(c, 100)
        text = '\n'.join(lines)
        self.assertNotIn('Overall', text)                               # the dashboard is gone
        self.assertIn('✓ Darwin 27 Intel kernel', text)                 # its finished steps are in the region
        self.assertIn('[3/3] Build', text)
        self.assertLessEqual(max(len(l.rstrip()) for l in lines), 100)
        c.build_task.drop()
        c.close()

    def test_held_steps_are_printed_once_when_the_build_ends(self):
        now = [0.0]
        c = console(214, clock=lambda: now[0])
        build(c, now)
        self.assertTrue(c.deferred)
        printed = []                        # the lines that go above the live region (frames are redrawn, not kept)
        line = c.surface.line
        c.surface.line = lambda text, stream=None: (printed.append(CON.plain(text)), line(text, stream))
        c.build_task.end(True)
        c.close()
        self.assertEqual(sum('Darwin 27 Intel kernel' in t for t in printed), 1)
        self.assertLess(next(i for i, t in enumerate(printed) if 'Darwin 27 Intel kernel' in t),
                        next(i for i, t in enumerate(printed) if '[3/3] Build' in t))     # above the Build line
        self.assertEqual(c.deferred, [])

    def test_a_fault_in_the_dashboard_falls_back(self):
        now = [0.0]
        c = console(214, clock=lambda: now[0])
        build(c, now)
        c.build_task.dashboard = lambda: 1 / 0
        text = '\n'.join(frame(c, 214))
        self.assertIn('[3/3] Build', text)
        self.assertIsNone(c.build_task.dashboard)
        c.build_task.drop()
        c.close()

    def test_the_log_and_json_are_the_same_at_every_width(self):
        outs = []
        for cols in (80, 214):
            for level in ('steps', 'json'):
                with mock.patch.dict(os.environ, COLUMNS=str(cols)):
                    now = [0.0]
                    c = CON.Console(level, out=io.StringIO(), env=ENV, clock=lambda: now[0])
                    c.stamp = level == 'steps'
                    build(c, now)
                    c.build_task.end(True)
                    c.close()
                outs.append((level, '\n'.join(l[8:] if level == 'steps' else l for l in c.out.getvalue().splitlines())))
        self.assertEqual(outs[0], outs[2])
        self.assertEqual(outs[1], outs[3])
        self.assertNotIn('\033]', outs[0][1] + outs[1][1])               # no terminal sequences in a log


class TerminalFeatures(unittest.TestCase):
    def test_by_terminal(self):
        f = DB.features
        self.assertEqual(f({'TERM': 'xterm-256color', 'TERM_PROGRAM': 'Apple_Terminal'}), {'title'})
        self.assertEqual(f({'TERM': 'xterm-256color', 'TERM_PROGRAM': 'iTerm.app', 'TERM_PROGRAM_VERSION': '3.7.9'}),
                         {'title', 'links', 'progress'})
        self.assertEqual(f({'TERM': 'xterm-256color', 'TERM_PROGRAM': 'iTerm.app', 'TERM_PROGRAM_VERSION': '3.5.14'}),
                         {'title', 'links'})          # older iTerm2 reads OSC 9 as a notification: no progress there
        self.assertEqual(f({'TERM': 'xterm-256color', 'TERM_PROGRAM': 'ghostty'}), {'title', 'links', 'progress'})
        self.assertEqual(f({'TERM': 'xterm-256color', 'HAO_STICK': '1'}), set())      # the Recovery
        self.assertEqual(f({'TERM': 'dumb'}), set())
        self.assertEqual(f({'TERM': 'xterm-256color', 'TERM_PROGRAM': 'iTerm.app', 'TERM_PROGRAM_VERSION': '3.7.9',
                            'HAO_NO_OSC': '1'}), set())

    def test_title_and_progress_follow_the_build_and_are_cleared(self):
        now = [0.0]
        c = console(214, {'TERM_PROGRAM': 'iTerm.app', 'TERM_PROGRAM_VERSION': '3.7.9'}, clock=lambda: now[0])
        build(c, now)
        c.build_task.end(True)
        c.done('the USB installer is ready')
        out = c.out.getvalue()
        self.assertIn('\033]2;hao · Build ', out)
        self.assertIn('\033]9;4;1;', out)
        self.assertTrue(out.rstrip().count('\033]9;4;0;0\007') >= 1)
        self.assertLess(out.rindex('\033]2;hao'), out.rindex('\033]2;\007'))         # the title given back at the end

    def test_no_notification_without_a_real_terminal(self):
        c = console(214)
        self.assertFalse(DB.notify_allowed(c))
        with mock.patch.object(DB, 'notify') as n:
            c.term.finished(True, 'done', 3600)
        n.assert_not_called()

    def test_sparkline_and_rates(self):
        self.assertEqual(DB.sparkline([0, 0, 0], 3), '▁▁▁')
        self.assertEqual(DB.sparkline([1, 2, 4, 8], 4)[-1], '█')
        self.assertEqual(len(DB.sparkline(range(100), 10)), 10)
        r = DB.Rates()
        for t in range(0, 31):
            r.add('k', float(t), t * 10 ** 6)
        self.assertAlmostEqual(r.now(), 10 ** 6, delta=1)
        self.assertGreaterEqual(len(r.buckets), 5)
        r.add('other', 31.0, 5)                                   # another step starts its own count
        self.assertEqual(r.buckets, [])


if __name__ == '__main__':
    unittest.main()


class Synchronized(unittest.TestCase):
    """Owner 12-03: "It flickers". Every redraw reaches the terminal as one synchronized update (DEC mode 2026), so
    iTerm2 never shows the erased lines between two frames, nor a frame split into the 8 KB pieces stdout writes."""

    def frames(self, env=None):
        c = console(214, env=env)
        t = c.task('[3/3] Build', 'quiet', total=100, unit='bytes')
        for i in range(5):
            t.update(done=i * 10)
            c.surface.refresh()
        c.print('a finished line above the region')
        t.end()
        c.close()
        return c.out.getvalue()

    def test_every_write_is_one_whole_update(self):
        out = self.frames()
        self.assertGreater(out.count(CON.SYNC_BEGIN), 3)
        self.assertEqual(out.count(CON.SYNC_BEGIN), out.count(CON.SYNC_END))
        depth = 0
        for m in __import__('re').finditer(r'\033\[\?2026([hl])', out):
            depth += 1 if m.group(1) == 'h' else -1
            self.assertIn(depth, (0, 1))           # never nested, never closed twice
        self.assertEqual(depth, 0)
        for chunk in out.split(CON.SYNC_END)[:-1]:   # each erase is inside the update that draws the next frame
            self.assertIn(CON.SYNC_BEGIN, chunk)

    def test_off_when_asked_and_never_in_a_log(self):
        self.assertNotIn(CON.SYNC_BEGIN, self.frames(env={'HAO_NO_SYNC': '1'}))
        piped = io.StringIO()
        c = CON.Console('steps', out=piped, env=dict(ENV))
        with c.task('[3/3] Build', 'quiet', total=10, unit='bytes') as t:
            t.update(done=5)
        c.close()
        self.assertNotIn('\033[?2026', piped.getvalue())

    def test_plain_terminal_pairs_its_clear_and_draw(self):
        c = CON.Console('steps', out=Tty(), env=dict(ENV), colour=True)
        c.surface = CON.PlainSurface(c)
        c.live = type('T', (), {'render': lambda self: 'line', 'caption': '', 'description': '', 'detail': ''})()
        c._draw_live()
        for _ in range(3):
            c.surface.refresh()
        c.surface.stop()
        out = c.out.getvalue()
        self.assertEqual(out.count(CON.SYNC_BEGIN), 4)        # three redraws and the stop
        self.assertEqual(out.count(CON.SYNC_BEGIN), out.count(CON.SYNC_END))
