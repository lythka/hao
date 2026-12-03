"""The hao commands' output: five detail levels over one stream of events (the owner-endorsed console mockups).

  quiet   --quiet       progress and the one question that matters
  steps   (default)     one line per step, each with its check
  files   --show        one line per file or repair; full reports on failure
  edits   --show-edits  origin, bytes and reason of each change
  json    --log json    every event as one JSON line, for tools and CI

Every event is also kept (Console.events) so a command can write it into its record (the install record, a build
record). Lines a level does not show are still events. Output goes to OUT (stdout); questions read from ASK.

Colour (the mockups' palette): green check marks and "sha256 ✓", cyan progress, bold step headers and names, dim
notes and paths, yellow warnings and "will be erased", red ✗ and STOPPED, origin tags in their colours (Apple grey,
Tahoe orange, OCLP purple, hao teal). Only when the stream is a terminal, NO_COLOR is unset or empty and TERM is not
"dumb"; --log json is never coloured, and events never hold colour codes. The 256-colour values are chosen to read
on a white background (the Recovery's Terminal) as well as a dark one; a terminal without 256 colours gets the 8
basic ones.
"""
import json
import os
from pathlib import Path
import re
import shutil
import sys
import threading
import time

LEVELS = ('quiet', 'steps', 'files', 'edits', 'json')


# kind -> SGR parameters: the Hao Console Variations mockups' tokens at the nearest 256-colour values, one set for a
# dark terminal (the Recovery's, the mockups' dark cards) and one for a light one (the mockups' white installer cards).
#   kind   token  dark mockup -> 256          light mockup -> 256
#   ok     g      #62d394 -> 78  #5fd787      #1a7f37 -> 28  #008700
#   bar    -      bold (the bar's colour is the text's: blue is Tahoe's)
#   warn   y      #f1c453 -> 221 #ffd75f      #8f5d00 -> 94  #875f00
#   bad    r      #ff7a7a -> 210 #ff8787 bold #c62828 -> 160 #d70000 bold
#   dim    d      #8a8f99 -> 245 #8a8a8a      #6b7280 -> 243 #767676
#   apple  a      #c3c8d0 -> 251 #c6c6c6      #4b5563 -> 240 #585858
#   tahoe  t      #79c0ff -> 117 #87d7ff      #0a5fb4 -> 25  #005faf   (12-02: its own hue; amber is erase only)
#   oclp   o      #c79dff -> 183 #d7afff      #7a3fb8 -> 97  #875faf
#   hao    h      #5fd6b4 -> 79  #5fd7af      #00798c -> 30  #008787
#   bold   b      bold
SGR_DARK = {'ok': '38;5;78', 'bar': '1', 'warn': '38;5;221', 'bad': '1;38;5;210', 'dim': '38;5;245',
            'apple': '38;5;251', 'tahoe': '38;5;117', 'oclp': '38;5;183', 'hao': '38;5;79', 'bold': '1'}
SGR_LIGHT = {'ok': '38;5;28', 'bar': '1', 'warn': '38;5;94', 'bad': '1;38;5;160', 'dim': '38;5;243',
             'apple': '38;5;240', 'tahoe': '38;5;25', 'oclp': '38;5;97', 'hao': '38;5;30', 'bold': '1'}
SGR_256 = SGR_DARK


def _rgb(hexes, bold=('bad', 'bold', 'bar')):
    out = {}
    for kind, h in hexes.items():
        rgb = '38;2;%d;%d;%d' % tuple(int(h[i:i + 2], 16) for i in (0, 2, 4)) if h else ''
        out[kind] = ';'.join(x for x in ('1' if kind in bold else '', rgb) if x)
    return out


# with COLORTERM=truecolor (or 24bit): the mockups' own colours
TRUE_DARK = _rgb({'ok': '62d394', 'bar': '', 'warn': 'f1c453', 'bad': 'ff7a7a', 'dim': '8a8f99', 'apple': 'c3c8d0',
                  'tahoe': '79c0ff', 'oclp': 'c79dff', 'hao': '5fd6b4', 'bold': ''})
TRUE_LIGHT = _rgb({'ok': '1a7f37', 'bar': '', 'warn': '8f5d00', 'bad': 'c62828', 'dim': '6b7280', 'apple': '4b5563',
                   'tahoe': '0a5fb4', 'oclp': '7a3fb8', 'hao': '00798c', 'bold': ''})
SGR_8 = {'ok': '32', 'bad': '1;31', 'warn': '33', 'bar': '1', 'bold': '1', 'dim': '2',
         'apple': '90', 'tahoe': '34', 'oclp': '35', 'hao': '36'}
ORIGINS = {'apple': 'Apple', 'tahoe': 'Tahoe', 'oclp': 'OCLP', 'hao': 'hao'}
ANSI = re.compile(r'\033\[[0-9;]*m')
CONTROL = re.compile(r'\033\[[0-9;?]*[A-Za-z]')     # any control sequence: colours, cursor moves, modes
ERASED = re.compile(r'([Ee]verything on (?:it|\S+(?: [^.?]*?)?) will be erased|will be erased)')


_THEME = []


# Terminals that answer the OSC 11 background query (TERM_PROGRAM). Anything else is not asked: a terminal that does
# not answer shows the query as text ("]11;?"), and an answer arriving after the 0.2 s wait lands in the input.
ANSWERS_OSC11 = ('Apple_Terminal', 'iTerm.app', 'WezTerm', 'ghostty', 'vscode')


def theme(env=None, ask=None):
    """'dark' or 'light': HAO_THEME, else the terminal's background (an OSC 11 query, asked once and only of a terminal
    in ANSWERS_OSC11, which answers within 0.2 s), else 'dark' (the Recovery's Terminal is dark)."""
    env = os.environ if env is None else env
    if env.get('HAO_THEME') in ('dark', 'light'):
        return env['HAO_THEME']
    if not _THEME:
        rgb = (ask or ask_background)() if env.get('TERM_PROGRAM') in ANSWERS_OSC11 else None
        _THEME.append('dark' if rgb is None else ('light' if 0.299 * rgb[0] + 0.587 * rgb[1] + 0.114 * rgb[2] > 0.5
                                                  else 'dark'))
    return _THEME[0]


def ask_background(timeout=0.2):
    """The terminal's background as (r, g, b) in 0..1, or None: OSC 11 on /dev/tty, its answer read raw."""
    try:
        import select
        import termios
        import tty
        fd = os.open('/dev/tty', os.O_RDWR | os.O_NOCTTY)
    except (OSError, ImportError):
        return None
    try:
        old = termios.tcgetattr(fd)
    except termios.error:
        os.close(fd)
        return None
    answer = b''
    try:
        tty.setraw(fd)
        os.write(fd, b'\033]11;?\033\\')
        end = time.monotonic() + timeout
        while time.monotonic() < end and not (answer.endswith(b'\007') or answer.endswith(b'\033\\')):
            r, _, _ = select.select([fd], [], [], max(0, end - time.monotonic()))
            if not r:
                break
            answer += os.read(fd, 64)
    except OSError:
        pass
    finally:
        termios.tcsetattr(fd, termios.TCSAFLUSH, old)
        os.close(fd)
    m = re.search(rb'rgb:([0-9a-fA-F]+)/([0-9a-fA-F]+)/([0-9a-fA-F]+)', answer)
    if not m:
        return None
    return tuple(int(x, 16) / float(16 ** len(x) - 1) for x in m.groups())


def colour_for(stream, env=None):
    """Whether STREAM gets colour: a terminal, NO_COLOR unset or empty (no-color.org), TERM not "dumb"."""
    env = os.environ if env is None else env
    if env.get('NO_COLOR') or env.get('TERM') == 'dumb':
        return False
    try:
        return bool(stream.isatty())
    except (AttributeError, ValueError):
        return False


class Style:
    """paint(kind, text): TEXT in KIND's colour when ON, else TEXT unchanged."""

    def __init__(self, on, env=None):
        env = os.environ if env is None else env
        self.on = on
        # HAO_PALETTE=8|256 chooses; otherwise 256 colours where the terminal says it has them, for its background
        # (HAO_THEME=dark|light, else what the terminal answers when asked, else dark).
        palette = env.get('HAO_PALETTE', '')
        if not on:
            self.codes = SGR_8            # never drawn; and no question to the terminal when nothing is coloured
        elif palette == '8' or (palette != '256' and '256' not in env.get('TERM', '') and not env.get('COLORTERM')):
            self.codes = SGR_8
        else:
            light = theme(env) == 'light'
            if env.get('COLORTERM') in ('truecolor', '24bit') and palette != '256':
                self.codes = TRUE_LIGHT if light else TRUE_DARK
            else:
                self.codes = SGR_LIGHT if light else SGR_DARK

    def __call__(self, kind, text):
        if not self.on or not text:
            return text
        return '\033[%sm%s\033[0m' % (self.codes[kind], text)

    def origin(self, kind, width=0):
        """The origin tag of KIND (apple, tahoe, oclp, hao; '' for none), padded to WIDTH before it is coloured."""
        name = ORIGINS.get(kind, '')
        return self(kind, '%-*s' % (width, name)) if name else ' ' * width

    def erased(self, text):
        """TEXT with its "will be erased" phrase in the warning colour."""
        return ERASED.sub(lambda m: self('warn', m.group(1)), text) if self.on else text


# Spinner frames and bar cells: quarter and full blocks on a UTF-8 terminal, ASCII where the stream is not UTF-8 or
# HAO_ASCII is set. Only glyphs Menlo and SF Mono have themselves (✓ ✗ ▖ █ ░ … · →): a Recovery may lack the
# fallback fonts a full macOS draws braille spinners with.
SPIN = {True: '⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏', False: '-\\|/'}     # braille on UTF-8 terminals, ASCII elsewhere; the bar colour
CELLS = {True: ('█', '░'), False: ('#', '.')}
TICK = 0.1                    # seconds between redraws of a live line
SHOW_TIME = 30                # a finished line gives its time from this many seconds (the mockups: long steps only)
HEARTBEAT = 30                # seconds between "still working" lines when the output is not a terminal


def animate_for(stream, env=None):
    """Whether STREAM gets lines redrawn in place: a terminal, NO_COLOR unset or empty, TERM not "dumb"."""
    return colour_for(stream, env)


def elapsed(seconds):
    """41s, 3m 52s, 1h 02m."""
    s = int(round(seconds))
    if s < 60:
        return '%ds' % s
    if s < 3600:
        return '%dm %02ds' % divmod(s, 60)
    return '%dh %02dm' % (s // 3600, s % 3600 // 60)


def fit(text, width):
    """TEXT cut to WIDTH visible characters (colour codes kept, a reset added when cut), so a line redrawn with \\r
    never wraps."""
    if width <= 0 or len(plain(text)) <= width:
        return text
    out, seen, i = [], 0, 0
    while i < len(text) and seen < width - 1:
        m = ANSI.match(text, i)
        if m:
            out.append(m.group()); i = m.end(); continue
        out.append(text[i]); seen += 1; i += 1
    return ''.join(out) + '…' + ('\033[0m' if '\033[' in text else '')


COMMAND = re.compile(r'(^|: |as: |run |again: )((?:sudo )?(?:\./hao|hao|/Volumes/\S+/(?:install|report|hao))(?=\s|$)[^,;()]*?)(?=$| \(|,|;)')
MARK_COLUMN = 62              # where ✓ / ✗ stand on step and item lines, so they line up as in the mockups


HANG = re.compile(r'^( *(?:\S+(?: \S+)*?) {2,})(?=\S)')   # "  Why     ", "  › 1  ", "    –  ": where a line's text starts


def hang(text, width):
    """TEXT fitted to WIDTH columns, each wrapped line indented under where its text starts (a label's value, a
    numbered item's words), never back at column 0. Colour codes are kept and carried onto the next line."""
    if width < 20 or len(plain(text)) <= width:
        return text
    out = []
    for line in text.split('\n'):
        visible = plain(line)
        if len(visible) <= width:
            out.append(line)
            continue
        m = HANG.match(visible)
        indent = len(m.group(1)) if m and len(m.group(1)) <= width // 2 else len(visible) - len(visible.lstrip(' '))
        body = line.lstrip(' ')
        lead = line[:len(line) - len(body)]
        rows, row, size, active, first = [], lead, len(lead), '', True
        for word in body.split(' '):
            seen = len(plain(word))
            # a word too long for any line (a path) stays where it is, whole, for copying
            if not first and seen and size + 1 + seen > width and seen <= width - indent:
                rows.append(row.rstrip(' ') + ('\033[0m' if active else ''))
                row, size = ' ' * indent + active + word, indent + seen
            elif first:
                row, size = row + word, size + seen
            else:
                row, size = row + ' ' + word, size + 1 + seen
            first = False
            for code in ANSI.findall(word):
                active = '' if code in ('\033[0m', '\033[m') else active + code
        rows.append(row)
        out.extend(rows)
    return '\n'.join(out)


def at_column(text, column=MARK_COLUMN):
    """TEXT padded with spaces to COLUMN visible characters (unchanged when it is longer)."""
    return text + ' ' * max(2, column - len(plain(text)))


def bar(fraction, width, utf=True):
    full, empty = CELLS[utf]
    n = max(0, min(width, int(round(fraction * width))))
    return full * n + empty * (width - n)


def plain(text):
    return CONTROL.sub('', text) if isinstance(text, str) else text


def level_of(a):
    """The level an argparse namespace's --quiet / --show / --show-edits / --log json chose."""
    if getattr(a, 'log', None) == 'json':
        return 'json'
    if getattr(a, 'quiet', False):
        return 'quiet'
    if getattr(a, 'show_edits', False):
        return 'edits'
    if getattr(a, 'show', False):
        return 'files'
    return 'steps'


def add_level_flags(parser):
    g = parser.add_mutually_exclusive_group()
    g.add_argument('--quiet', action='store_true', help='progress only')
    g.add_argument('-v', '--show', action='store_true', help='one line per file or repair')
    g.add_argument('--show-edits', action='store_true', help='every edit: origin, bytes, reason')
    g.add_argument('--log', choices=['json'], help='every event as one JSON line')


VENDOR = Path(__file__).resolve().parents[1] / 'vendor'


def rich_modules(env=None):
    """(Console, Live, Text) from the vendored Rich (tools/hao/vendor, its LICENSE there; listed in NOTICE.md), or None
    when HAO_NO_RICH is set or it cannot be imported (the console then redraws lines itself)."""
    env = os.environ if env is None else env
    if env.get('HAO_NO_RICH'):
        return None
    if str(VENDOR) not in sys.path:
        sys.path.insert(0, str(VENDOR))
    try:
        from rich.console import Console as RichConsole
        from rich.live import Live
        from rich.text import Text
    except ImportError:
        return None
    return RichConsole, Live, Text


class PlainSurface:
    """A terminal without Rich: the live line is redrawn with \\r and erase-line by the task's own thread."""
    threaded = True

    def __init__(self, c):
        self.c = c

    def line(self, text, stream=None):
        print(text, file=stream or self.c.out, flush=True)

    def start(self, task):
        self.c._draw_live()

    def refresh(self):
        self.c._clear_live()
        self.c._draw_live()

    def stop(self):
        self.c._clear_live()
        self.c._end_sync()

    def release(self, task):
        self.c._clear_live()
        self.c._end_sync()

    def pause(self):
        self.c._clear_live()
        self.c._end_sync()

    def resume(self):
        self.c._draw_live()

    def save(self, path):
        return False


SYNC_BEGIN, SYNC_END = '\033[?2026h', '\033[?2026l'    # synchronized output (DEC mode 2026)


def synced(env):
    """Whether frames are sent as synchronized updates: the terminal shows a whole frame or none, so a redraw never
    shows its erased lines (iTerm2, Ghostty, kitty, WezTerm, foot, Windows Terminal; others ignore the mode).
    HAO_NO_SYNC=1 turns it off."""
    return not env.get('HAO_NO_SYNC') and env.get('TERM') not in ('dumb', 'linux')


class Synced:
    """A stream whose every write is one synchronized update: Rich writes each frame (erase, then the new lines) with
    one write, which a buffered stdout splits into 8 KB pieces the terminal would paint one by one."""

    def __init__(self, stream):
        self.stream = stream

    def write(self, text):
        if text:
            self.stream.write(SYNC_BEGIN + text + SYNC_END)
        return len(text)

    def __getattr__(self, name):
        return getattr(self.stream, name)


class RichSurface:
    """A terminal through Rich. Finished lines and blocks (rules, panels, tables, trees) print above one Live region
    that stays for the whole run: the line being worked on and, when a command sets c.footer, a calm footer (the
    overall phase, its bar, the time so far and left). Rich refreshes it (10 a second), hides the cursor meanwhile and
    measures cells. HAO_RECORD=FILE keeps the finished lines and blocks and saves them as SVG (or HTML) at the end."""
    threaded = False

    def __init__(self, c, modules, record=False):
        RichConsole, self.Live, self.Text = modules
        self.c = c
        # Rich reads TERM, NO_COLOR and the rest from os.environ unless told otherwise; it gets the console's own
        # environment, so a Console given an environment draws as that environment says (TERM=dumb or NO_COLOR
        # inherited by the process no longer turns the live region or the colours off behind the console's back).
        self.rc = RichConsole(file=Synced(c.out) if synced(c.env) else c.out, force_terminal=True,
                              color_system='truecolor', highlight=False, markup=False,
                              emoji=False, soft_wrap=False, width=c.width(), _environ=c.env)
        import io
        self.rec = RichConsole(file=io.StringIO(), force_terminal=True, color_system='256', highlight=False,
                               markup=False, emoji=False, soft_wrap=True, record=True, width=c.width(),
                               _environ=c.env) if record else None
        self.live = None

    # -- finished output
    def line(self, text, stream=None):
        if stream is not None and stream is not self.c.out:
            self.pause()
            print(text, file=stream, flush=True)
            self.resume()
            return
        self.show(self.Text.from_ansi(text), soft_wrap=not getattr(self.c, 'wrap', False))

    def sized(self):
        """Rich's width set to the window's now. When the window got narrower under a live frame, the terminal has
        rewrapped that frame's full-width lines: Rich is told how many rows it now takes, so it erases all of them."""
        w = self.c.width()
        old = self.rc.width
        if w != old:
            render = getattr(self.live, '_live_render', None) if self.live is not None else None
            shape = getattr(render, '_shape', None)
            if shape and w < old:
                render._shape = (w, shape[1] * -(-shape[0] // max(1, w)))
            self.rc.width = w
            if self.rec is not None:
                self.rec.width = w

    def show(self, renderable, **kw):
        kw.setdefault('soft_wrap', False)       # blocks wrap inside their borders; plain lines pass soft_wrap=True
        self.sized()
        self.rc.print(renderable, **kw)
        if self.rec is not None:
            self.rec.print(renderable, **kw)

    # -- the live region
    def _renderable(self):
        from rich.console import Group
        parts = []
        task = self.c.live
        self.sized()
        if task is not None:
            if getattr(task, 'on_tick', None):
                try:
                    task.on_tick()      # a command's own redraw: a fault in it must not stop the line or the command
                except Exception:
                    task.on_tick = None
            task.frame = int(time.monotonic() / TICK)
            if getattr(task, 'dashboard', None) and self.c.wide():
                try:
                    board = task.dashboard()      # the wide Build screen; a fault in it falls back to the lines below
                except Exception:
                    board, task.dashboard = None, None
                if board is not None:
                    return board
            for row in getattr(self.c, 'deferred', None) or ():     # a window made narrow: the dashboard's finished
                parts.append(self.Text.from_ansi(row, no_wrap=True))  # steps show here until they are printed above
            if getattr(task, 'caption', None):
                parts.append(self.Text.from_ansi(task.caption, overflow='fold'))
            if getattr(task, 'description', None):
                parts.append(self.Text.from_ansi(task.description, overflow='fold'))
            parts.append(self.Text.from_ansi(fit(task.render(), self.c.width() - 1), no_wrap=True))
            if getattr(task, 'detail', None):
                parts.append(self.Text.from_ansi(task.detail, overflow='fold'))
        footer = self.c.footer() if self.c.footer else None
        if footer:
            parts.append(self.Text.from_ansi(fit(footer, self.c.width() - 1), no_wrap=True))
        return Group(*parts) if parts else self.Text('')

    def start(self, task):
        if self.live is None:
            self.live = self.Live(get_renderable=self._renderable, console=self.rc, refresh_per_second=1 / TICK,
                                  transient=True, redirect_stdout=False, redirect_stderr=False)
            self.live.start()
        else:
            self.live.refresh()

    def refresh(self):
        if self.live is not None:
            self.live.refresh()

    def release(self, task):
        """A line ended: the region stays (no blink between steps) while a footer is set, else it closes."""
        if self.c.footer:
            self.refresh()
        else:
            self.stop()

    def stop(self):
        if self.live is not None:
            self.live.stop()
            self.live = None

    def pause(self):
        if self.live is not None:
            self.live.stop()

    def resume(self):
        if self.live is not None:
            self.live.start()

    def save(self, path):
        if self.rec is None:
            return False
        if str(path).endswith('.html'):
            self.rec.save_html(str(path))
        else:
            self.rec.save_svg(str(path), title='hao')
        return True


def Text_ok(c):
    """The ✓ as a Rich Text, in the palette's colour."""
    from rich.text import Text
    return Text.from_ansi(c.ok)


def rich_style(code):
    """A Rich style from one of the palette's SGR codes ("1;38;5;210" -> "bold color(210)")."""
    out, parts, i = [], code.split(';'), 0
    while i < len(parts):
        if parts[i] == '1':
            out.append('bold')
        elif parts[i] == '2':
            out.append('dim')
        elif parts[i] == '38' and parts[i + 1] == '5':
            out.append('color(%s)' % parts[i + 2]); i += 2
        elif parts[i] == '38' and parts[i + 1] == '2':
            out.append('rgb(%s,%s,%s)' % tuple(parts[i + 2:i + 5])); i += 4
        elif parts[i].isdigit() and 30 <= int(parts[i]) <= 97:
            out.append({30: 'black', 31: 'red', 32: 'green', 33: 'yellow', 34: 'blue', 35: 'magenta', 36: 'cyan',
                        37: 'white', 90: 'bright_black'}.get(int(parts[i]), 'default'))
        i += 1
    return ' '.join(out) or 'none'


from console import Stopped  # Shared with the frozen recipe support module.


class Console:
    def __init__(self, level='steps', out=None, ask=None, clock=time.monotonic, colour=None, err=None, env=None):
        if level not in LEVELS:
            raise ValueError('level is one of %s' % ', '.join(LEVELS))
        self.level = level
        self.out = out or sys.stdout
        self.ask = ask or input
        self.clock = clock
        self.events = []
        self.total = 0
        self.index = 0
        self.started = clock()
        self._err, self._colour, self._env = err, colour, env
        self.paint = Style(level != 'json' and (colour_for(self.out, env) if colour is None else colour), env)
        enc = (getattr(self.out, 'encoding', None) or 'utf-8').lower()
        e = os.environ if env is None else env
        self.env = e              # the environment every decision here reads, Rich's included
        self.utf = 'utf' in enc and not e.get('HAO_ASCII')
        # braille spinner on this Mac's terminal; the installer's Recovery (HAO_STICK) may lack the fonts for it
        self.spin = SPIN[True] if self.utf and not e.get('HAO_STICK') else '-\\|/'
        if 'utf' not in enc:          # a terminal in a non-UTF-8 locale: a glyph it cannot encode shows as "?", never
            for stream in (self.out, err):           # raises (UnicodeEncodeError) in the middle of a long build
                try:
                    stream.reconfigure(errors='replace')
                except (AttributeError, ValueError, OSError):
                    pass
        self.ok = self.paint('ok', '✓' if self.utf else 'ok')
        self.bad = self.paint('bad', '✗' if self.utf else 'FAILED')
        self.animate = level != 'json' and (animate_for(self.out, env) if colour is None else colour)
        # the window's size, read each time (a window made wider or narrower reflows); prose and cards cap their own
        self.width = lambda: shutil.get_terminal_size((100, 24)).columns
        self.height = lambda: shutil.get_terminal_size((100, 24)).lines
        self.live = None          # the Task whose line is being redrawn, if any
        self.lock = threading.RLock()
        self.heartbeat = HEARTBEAT
        self.column = MARK_COLUMN     # where ✓ stands (the mockups: 60 for create-installer, 78 for install)
        self.bar_column = 46          # where a bar starts (the mockups' P(label, 44) after the two-space indent)
        self.bar_width = 20
        self.gap = False              # a blank line before each step header (create-installer's rhythm)
        self.muted = False            # print nothing (events are still kept): a backend's own header is replaced
        self.release = None           # the release (or dev COMMIT) the header names
        self.hide = ()                # lines (by their start) a command does not show
        self.footer = None            # a function giving the live region's last line (the overall phase), or None
        modules = rich_modules(e) if self.animate else None
        self.surface = RichSurface(self, modules, record=bool(e.get('HAO_RECORD'))) if modules else PlainSurface(self)
        self.record = e.get('HAO_RECORD')
        self.deferred = []            # finished build steps the wide dashboard shows; printed when it goes
        import dashboard
        self.term = dashboard.Terminal(self)

    def prose(self):
        """How wide a paragraph's lines are: the window's, up to 100 columns."""
        import dashboard
        return min(self.width(), dashboard.PROSE_MAX)

    def wide(self):
        """Whether the wide layout is drawn now (dashboard.wide)."""
        import dashboard
        return dashboard.wide(self)

    def card_width(self):
        import dashboard
        return dashboard.card_width(self)

    def flush_deferred(self):
        """Print the finished steps the dashboard was showing, in order (they stay in the scrollback)."""
        lines, self.deferred = self.deferred, []
        for line in lines:
            self.print(line, 'steps')

    # -- plumbing
    @property
    def err(self):
        """Where warnings and stop reports go: ERR, else sys.stderr as it is now."""
        return self._err or sys.stderr

    @property
    def paint_err(self):
        on = self.level != 'json' and (colour_for(self.err, self._env) if self._colour is None else self._colour)
        return Style(on, self._env)

    def at(self, level):
        """Whether text meant for LEVEL is shown (json shows events, not text)."""
        return self.level != 'json' and LEVELS.index(self.level) >= LEVELS.index(level)

    def print(self, text='', level='steps'):
        if self.hide and text and plain(text).startswith(self.hide):
            return
        if getattr(self, 'deferred', None) and not self.wide():
            self.flush_deferred()
        if self.at(level) and not self.muted:
            with self.lock:
                if isinstance(self.surface, PlainSurface):
                    self._clear_live()
                    if getattr(self, 'wrap', False):
                        text = hang(text, self.prose())
                    if getattr(self, 'stamp', False) and plain(text).strip():
                        # piped to a file or a program: a log, each line with the time it was written, never wrapped
                        now = time.strftime('%H:%M:%S')
                        text = '\n'.join('%s  %s' % (now if i == 0 else ' ' * len(now), line)
                                         for i, line in enumerate(text.split('\n')))
                    print(self.paint.erased(text), file=self.out, flush=True)
                    self._draw_live()
                else:
                    self.surface.line(self.paint.erased(hang(text, self.prose() if self.wide() else min(self.width(), 80))))

    @property
    def rich(self):
        """The Rich surface when output draws through Rich (a terminal), else None (pipes, logs, NO_COLOR, json)."""
        return self.surface if isinstance(getattr(self, 'surface', None), RichSurface) and self.level != 'json' else None

    def style(self, kind):
        return rich_style(self.paint.codes[kind])

    def close(self):
        """End the live region (before a question, a report on stderr, the last line)."""
        if getattr(self, 'surface', None) is not None:
            self.surface.stop()
        if getattr(self, 'deferred', None):
            self.flush_deferred()

    def block(self, renderable, plain_lines=(), level='steps'):
        """A Rich block (rule, panel, table, tree) on a Rich terminal, else PLAIN_LINES as ordinary lines."""
        if not self.at(level) or self.muted:
            return
        if self.rich:
            with self.lock:
                self.rich.show(renderable() if callable(renderable) else renderable)
        else:
            for line in plain_lines:
                self.print(line, level)

    def save_record(self):
        """HAO_RECORD=FILE: the run as drawn, saved (SVG, or HTML for a .html FILE). True when saved."""
        if not self.record:
            return False
        self.surface.stop()
        try:
            return self.surface.save(self.record)
        except OSError:
            return False

    def _clear_live(self):
        rows = getattr(self, '_live_rows', 0)
        if self.animate and rows:
            if synced(self.env) and not getattr(self, '_sync_open', False):
                self.out.write(SYNC_BEGIN)          # closed by the draw that follows (_draw_live) or by _end_sync
                self._sync_open = True
            self.out.write('\r\033[K')
            for _ in range(rows - 1):
                self.out.write('\033[1A\r\033[K')
            self._live_rows = 0

    def _draw_live(self):
        if self.live is not None and self.animate:
            import textwrap
            task = self.live
            parts = [getattr(task, 'caption', ''), getattr(task, 'description', ''), task.render(),
                     getattr(task, 'detail', ''), self.footer() if self.footer else '']
            lines = []
            for part in filter(None, parts):
                lines.extend(textwrap.wrap(plain(part), width=max(1, self.width() - 1), replace_whitespace=False))
            self.out.write('\n'.join(lines))
            self._live_rows = len(lines)
            self._end_sync()
            self.out.flush()
        else:
            self._end_sync()

    def _end_sync(self):
        if getattr(self, '_sync_open', False):
            self.out.write(SYNC_END)
            self.out.flush()
            self._sync_open = False

    def col(self):
        """The check column, moved left on a narrow terminal so a line with its time still fits."""
        return min(self.column, self.width() - 14) if self.animate else self.column

    def task(self, text, level='steps', total=None, unit=None, **fields):
        """A line that is being worked on: a spinner (or a bar, with TOTAL) and the time so far, redrawn in place on a
        terminal; elsewhere nothing until it ends, and a "still working" line every HEARTBEAT seconds. End it with
        .end(); as a context manager it ends with ✓, or ✗ when the block raises."""
        return Task(self, text, level, total, unit, fields)

    def event(self, ev, **fields):
        e = dict(ev=ev, t=round(self.clock() - self.started, 3), **{k: plain(v) for k, v in fields.items()})
        self.events.append(e)
        if self.level == 'json':
            print(json.dumps(e, default=str), file=self.out, flush=True)
        return e

    # -- the shapes the mockups use
    def banner(self, text, **fields):
        self.event('run.start', text=text, **fields)
        head, sep, rest = text.partition('  ')
        release = getattr(self, 'release', None)
        if release:
            head += ' ' + release
        self.print(self.paint('bold', head) + sep + rest)

    def steps(self, n):
        self.total, self.index = n, 0

    def step(self, title, note=None, quiet=True, **fields):
        """A numbered step's header ([N/M] TITLE  NOTE); at --quiet its title, unless QUIET is False (a command whose
        --quiet output is one bar)."""
        self.index += 1
        self.event('step.start', step=title, index=self.index, of=self.total, **fields)
        if self.level == 'quiet' and not quiet:
            return
        if self.level == 'quiet':
            self.print(self.paint('bold', '%s...' % title), 'quiet')
        else:
            head = '[%d/%d] %s' % (self.index, self.total, title) if self.total else title
            note_text = (note if '\033[' in note or not self.paint.on else self.paint('dim', note)) if note else ''
            if self.rich:
                from rich.rule import Rule
                from rich.text import Text
                label = Text.from_ansi(self.paint('bold', head) + ('  ' + note_text if note_text else ''))
                from rich.constrain import Constrain
                self.block(Constrain(Rule(label, align='left', style=self.style('dim'), characters='─'),
                                     self.card_width() if self.wide() else min(self.width(), 100)))
                return
            if self.gap and self.index > 1:
                self.print('')
            self.print(self.paint('bold', head) + ('  ' + note_text if note_text else ''))

    def item(self, text, level='steps', ok=None, **fields):
        """One line under a step; OK True adds the check mark. Kept as an event when FIELDS are given."""
        if fields:
            self.event(fields.pop('ev', 'item'), text=text, ok=ok, **fields)
        if ok and text.endswith('sha256'):   # "sha256 ✓" is one green check, as in the mockups
            self.print('  ' + text[:-6] + self.paint('ok', 'sha256 ') + self.ok, level)
            return
        self.print((at_column('  ' + text, self.col()) + self.ok) if ok else '  ' + text, level)

    def detail(self, text, level='edits'):
        self.print('            ' + self.paint('dim', text), level)

    def note(self, text, **fields):
        self.event('note', text=text, **fields)
        self.print('  ' + self.paint('warn', 'note') + '  ' + text, 'steps')

    def warning(self, text):
        self.event('warning', text=text)
        if self.level != 'json':
            if getattr(self, 'wrap', False):
                import textwrap
                text = textwrap.fill(plain(text), width=max(1, self.prose() - 9), replace_whitespace=False)
            with self.lock:
                if isinstance(self.surface, PlainSurface):
                    self._clear_live()
                    print(self.paint_err('warn', 'warning:') + ' ' + text, file=self.err, flush=True)
                    self._draw_live()
                else:
                    self.surface.line(self.paint_err('warn', 'warning:') + ' ' + text, stream=self.err)

    def confirm(self, question, word, given=None, then='continue'):
        """Ask QUESTION and require WORD typed (or GIVEN, from a flag): "Type WORD to THEN". False when it does not
        match."""
        import safety as SAFE
        question = SAFE.text(question)       # disk names come from the disk: shown as text
        self.event('confirm', question=question, word=word, given=given is not None)
        self.close()
        if self.rich and given is None:
            from rich.panel import Panel
            from rich.text import Text
            self.block(Panel(Text.from_ansi(self.paint.erased(question)), title=Text(' Erase ', style=self.style('warn')),
                             title_align='left', border_style=self.style('warn'), width=self.card_width(),
                             padding=(1, 2)))
        elif self.level != 'json' or given is None:
            if self.level != 'json':
                self.print(self.paint.erased(question), 'quiet')
            else:
                print(self.paint.erased(question), file=self.out, flush=True)
        try:
            answer = given if given is not None else self.ask('  Type %s to %s: ' % (self.paint('bold', word), then))
        except EOFError:          # Ctrl-D, or no keyboard: not confirmed (nothing is erased), never a crash report
            answer = ''
        ok = answer.strip() == word
        self.event('confirmed' if ok else 'declined')
        if ok and given is None and self.level != 'json':
            self.print('', 'quiet')                    # the mockups: a blank line after the typed word
        return ok

    def took(self):
        """The time since the command started, as the last line says it ("in 41m 18s")."""
        return elapsed(self.clock() - self.started)

    def done(self, text, lead=None, more=(), card=None, **fields):
        """The last line: LEAD (default ✓) and TEXT, with the time it took unless TEXT says it; then MORE, dim. On a
        Rich terminal, CARD ({'title', 'rows': [(label, value)], 'next': [lines]}) is drawn as a summary panel."""
        took = self.clock() - self.started
        self.event('run.end', ok=True, text=text, seconds=round(took, 1), **fields)
        self.footer = None
        self.close()
        self.term.finished(True, plain(card['title'] if card else text).strip(' ✓'), took)
        if card and self.rich and self.at('steps') and self.wide():
            import dashboard
            self.block(dashboard.done_card(self, card))
            for line in more[:len(more) - len(card.get('plain') or ())]:
                self.print(self.paint('dim', line), 'quiet')
            return
        if card and self.rich and self.at('steps'):
            from rich.console import Group
            from rich.panel import Panel
            from rich.table import Table
            from rich.text import Text
            grid = Table.grid(padding=(0, 3))
            grid.add_column(style=self.style('dim'), no_wrap=True)
            grid.add_column(overflow='fold')
            for label, value in card.get('rows', []):
                grid.add_row(label, Text.from_ansi(str(value)))
            parts = [Text.from_ansi(card['title'])]
            if card.get('sub'):
                parts.append(Text('   ' + card['sub'], style=self.style('dim')))
            if card.get('steps'):
                steps = Table.grid(padding=(0, 2))
                steps.add_column(style=self.style('hao'), no_wrap=True)
                steps.add_column(overflow='fold')            # a long step wraps under itself, not under its number
                for i, step in enumerate(card['steps'], 1):
                    steps.add_row(str(i), Text.from_ansi(step))
                parts += [Text(''), Text(card.get('steps_title') or 'Next', style='bold'), steps]
            for note in card.get('notes') or ():
                parts += [Text(''), Text(note, style=self.style('dim'))]
            if card.get('next'):
                parts += [Text('')] + [Text.from_ansi(line) for line in card['next']]
            if grid.row_count:
                parts += [Text(''), grid]
            if card.get('footer'):
                parts += [Text(''), Text.from_ansi(self.paint('dim', '') + card['footer'])]
            self.block(Panel(Group(*parts), border_style=self.style('ok'), padding=(1, 2), width=min(self.width(), 80)))
            # what the card does not hold (the kit kept on this Mac) still shows; its own lines are in the card
            for line in more[:len(more) - len(card.get('plain') or ())]:
                self.print(self.paint('dim', line), 'quiet')
            return
        self.print('%s %s%s' % (lead or self.ok, text, '  ' + self.paint('dim', 'in ' + elapsed(took))
                                if took >= 60 and ' in ' not in text and lead is None else ''), 'quiet')
        for line in more:
            self.print(self.paint('dim', line), 'quiet')

    @staticmethod
    def sentence(text):
        """TEXT with a capital first letter, unless its first word is a name that keeps its case (hao, hao-runtime,
        macOS, disk4, a file or a path)."""
        if not text or not text[0].islower():
            return text
        word = text.split(' ', 1)[0]
        if any(ch in word for ch in './-_:') or word.startswith(('hao', 'disk', 'macOS', 'sudo', 'curl')):
            return text
        return text[0].upper() + text[1:]

    @staticmethod
    def reasons(x, untouched):
        """The report's rows: Why (the actual cause first, then the rule it broke) and Safe (what is unchanged)."""
        why = ' '.join(t if t.endswith('.') else t + '.' for t in (x.cause, x.why) if t)
        # "Safe" only for what is in fact unchanged: a disk left incomplete is stated as it is ("Now")
        risky = any(w in (untouched or '') for w in ('incomplete', 'may not', 'will not start'))
        return [('Why', Console.sentence(why)), ('Now' if risky else 'Safe', Console.sentence(untouched))]

    def stopped(self, x):
        """The failure layout (variation 7): STOPPED and what was left untouched, then what happened, why it
        matters, the likely cause, numbered things to do, and the log."""
        self.event('run.end', ok=False, what=x.what, why=x.why, cause=x.cause, options=x.options, log=x.log,
                   unknown=[list(u) for u in x.unknown], code=x.code)
        with self.lock:
            if self.live is not None:
                self.live.end(False)
        if self.level == 'json':
            return
        self.footer = None
        self.close()
        self.term.finished(False, 'stopped: ' + (x.what or ''), self.clock() - self.started)
        w, s = self.err, self.paint_err

        def emit(text, file=w):
            if getattr(self, 'wrap', False):
                text = hang(text, self.prose())
            print(text, file=file)
        import safety as SAFE                  # the report quotes paths, device names and backend errors: shown as text
        x.what, x.why, x.cause, x.untouched, x.log = (SAFE.text(v) if v else v
                                                      for v in (x.what, x.why, x.cause, x.untouched, x.log))
        x.options = [SAFE.text(o) for o in x.options]
        x.unknown = [(SAFE.text(a), SAFE.text(b)) for a, b in x.unknown]
        untouched = x.untouched or ''
        if untouched:
            untouched = untouched + ('' if untouched.endswith('.') else '.')     # "STOPPED before anything ..." 
        if self.rich and s.on:
            self.stopped_panel(x, untouched)
            return
        emit('\n%s  %s\n' % (s('bad', 'STOPPED'), s('bold', self.sentence(x.what or ''))), file=w)
        for label, text in self.reasons(x, untouched):
            if text:
                emit('  %-8s%s' % (label, text), file=w)
        if x.unknown:
            emit('\n  Not proven on this Mac', file=w)
            for what, detail in x.unknown:
                emit('    %-22s%s' % (what, detail), file=w)
        if x.options:
            emit('\n  What you can do', file=w)
            for i, o in enumerate(x.options, 1):
                emit('    %d  %s' % (i, COMMAND.sub(lambda m: m.group(1) + s('bold', m.group(2)), self.sentence(o))),
                     file=w)
        if x.log:
            emit('\n  ' + s('dim', 'Full log  %s' % x.log), file=w)
        w.flush()


    def stopped_panel(self, x, untouched):
        """The STOPPED report in a red panel, on stderr (and in the record)."""
        from rich.console import Console as RichConsole, Group
        from rich.panel import Panel
        from rich.table import Table
        from rich.text import Text
        s = self.paint_err
        bad = rich_style(s.codes['bad'])
        grid = Table.grid(padding=(0, 2))
        grid.add_column(style=rich_style(s.codes['dim']), no_wrap=True)
        grid.add_column()
        for label, text in self.reasons(x, untouched):
            if text:
                grid.add_row(label, text)
        parts = [Text(self.sentence(x.what or 'it stopped'), style='bold')]
        if grid.row_count:
            parts += [Text(''), grid]
        if x.unknown:
            gaps = Table.grid(padding=(0, 2))
            gaps.add_column(style=rich_style(s.codes['warn']), no_wrap=True)
            gaps.add_column(overflow='fold')
            for what, detail in x.unknown:
                gaps.add_row(what, detail)
            parts += [Text(''), Text('Not proven on this Mac', style='bold'), gaps]
        if x.options:
            todo = Table.grid(padding=(0, 2))
            todo.add_column(justify='right', style=rich_style(s.codes['dim']))
            todo.add_column()
            for i, o in enumerate(x.options, 1):
                todo.add_row(str(i), Text.from_ansi(COMMAND.sub(lambda m: m.group(1) + s('bold', m.group(2)),
                                                                 self.sentence(o))))
            parts += [Text(''), Text('What you can do', style='bold'), todo]
        if x.log:
            parts += [Text(''), Text('Full log  %s' % x.log, style=rich_style(s.codes['dim']))]
        if self.wide():
            import dashboard
            body = dashboard.stopped_body(self, s, x, self.reasons(x, untouched),
                                          lambda o: COMMAND.sub(lambda m: m.group(1) + s('bold', m.group(2)),
                                                                self.sentence(o)))
            panel = Panel(body, title=Text(' Stopped ', style=bad), title_align='left', border_style=bad,
                          padding=(1, 3), width=self.card_width())
        else:
            panel = Panel(Group(*parts), title=Text(' Stopped ', style=bad), title_align='left', border_style=bad,
                          padding=(1, 2), width=min(self.width(), 100))
        RichConsole(file=self.err, force_terminal=True, color_system='truecolor', highlight=False, markup=False,
                    emoji=False, width=self.width(), _environ=self.env).print(panel)
        if self.rich and self.rich.rec is not None:
            self.rich.rec.print(panel)


class Task:
    """One line being worked on (Console.task). update() changes its text or count; end() prints its final line."""

    def __init__(self, c, text, level, total, unit, fields):
        self.c, self.text, self.level, self.total, self.unit = c, text, level, total, unit
        self.done = 0
        self.tail = ''
        self.started = c.clock()
        self.frame = 0
        self.ended = False
        self.shown = c.at(level)
        self.beat = self.started
        self.fields = fields
        c.event('task.start', text=text, total=total, unit=unit, **fields)
        if self.shown:
            with c.lock:
                if c.live is not None:          # one live line at a time: the older one ends as it stands
                    c.live.end(None)
                c.live = self
                if c.animate:
                    c.surface.start(self)
            self._thread = None
            if (c.animate and c.surface.threaded) or (not c.animate and getattr(c, 'wrap', False)):
                self._stop = threading.Event()
                self._thread = threading.Thread(target=self._spin, daemon=True)
                self._thread.start()

    def __enter__(self):
        return self

    def __exit__(self, kind, value, tb):
        if not self.ended:
            self.end(kind is None)
        return False

    def _spin(self):
        while not self._stop.wait(TICK):
            with self.c.lock:
                if self.ended:
                    return
                self.frame += 1
                if getattr(self, 'on_tick', None):
                    try:
                        self.on_tick()
                    except Exception:
                        self.on_tick = None
                if self.c.animate:
                    self.c._clear_live()
                    self.c._draw_live()
                elif self.c.clock() - self.beat >= self.c.heartbeat:
                    self.pulse()

    def seconds(self):
        return self.c.clock() - self.started

    def render(self, final=None):
        """The line as it stands: text, then a bar and count (with a total) or a spinner, then the time so far."""
        c, utf = self.c, self.c.utf
        line = self.text
        if self.total:
            f = min(1.0, self.done / float(self.total)) if self.total else 0
            at = getattr(self, 'bar_at', c.bar_column)
            line = at_column(line, at) if len(plain(line)) < at else line + ' '
            width = getattr(self, 'width', None) or (40 if c.wide() else c.bar_width)
            if c.animate:          # one width for every bar: room for "357.3 / 357.3 MB", the check and the time
                width = max(6, min(width, c.width() - max(len(plain(line)), getattr(self, 'bar_at', c.bar_column)) - 26))
            line += c.paint('bar', bar(f, width, utf)) + ' ' + self.count()
        if self.tail and final is None:
            line += '  ' + c.paint('dim', self.tail)
        if final is None:
            spin = getattr(c, 'spin', None) or SPIN[utf]
            line = at_column(line, c.col()) + c.paint('bar', spin[self.frame % len(spin)]) + '  ' + \
                c.paint('dim', elapsed(self.seconds()))
        return line

    def count(self):
        if self.unit == 'bytes':
            return size_pair(self.done, self.total)
        if self.unit == '%':
            return '%3d%%' % (100 * self.done // max(self.total, 1))
        return '%d/%d%s' % (self.done, self.total, ' ' + self.unit if self.unit else '')

    def update(self, text=None, done=None, total=None, tail=None):
        with self.c.lock:
            if text is not None:
                self.text = text
            if total is not None:
                self.total = total
            if done is not None:
                self.done = done
            if tail is not None:
                self.tail = tail
            if self.shown and not self.ended:
                if self.c.animate:
                    self.c.surface.refresh()
                elif self.c.clock() - self.beat >= self.c.heartbeat:
                    self.pulse()

    def pulse(self):
        """Without a terminal: one "still working" line (called by update and by Runner's ticks)."""
        if self.shown and not self.c.animate and not self.ended:
            self.beat = self.c.clock()
            what = plain(getattr(self, 'caption', None) or self.text).strip()
            more = ' · '.join(plain(x) for x in (getattr(self, 'description', ''),
                              self.count() if self.total else '', getattr(self, 'detail', ''), self.tail) if x)
            if getattr(self.c, 'stamp', False):      # a log: "18:27:30  working   Build · 24% · ... · 25s so far"
                line = 'working   %s%s · %s so far' % (what, ' · ' + more if more else '', elapsed(self.seconds()))
            else:
                line = '  ... %s%s (%s so far)' % (what, ' · ' + more if more else '', elapsed(self.seconds()))
            self.c.print(line, self.level)

    def drop(self, ok=True):
        """End without a final line (a line another one sums up)."""
        c = self.c
        with c.lock:
            if self.ended:
                return
            self.ended = True
            if c.live is self:
                c.live = None
                if c.animate:
                    c.surface.release(self)
            c.event('task.end', text=self.text, ok=ok, seconds=round(self.seconds(), 1), shown=False, **self.fields)
        if getattr(self, '_thread', None) is not None:
            self._stop.set()

    def end(self, ok=True, note=None, timed=True):
        """The final line: ✓ (OK True), ✗ (False) or nothing (None), NOTE, and the time it took when TIMED."""
        if self.ended:
            return
        c = self.c
        with c.lock:
            self.ended = True
            if self.total and ok:
                self.done = self.total
            mark = {True: c.ok, False: c.bad}.get(ok, '')
            line = self.render(final=True)
            note = note or getattr(self, 'final_note', None)
            line = (at_column(line, c.col()) + mark if mark else line) + ('  ' + note if note else '')
            secs = self.seconds()
            if timed and secs >= SHOW_TIME:
                line += '  ' + c.paint('dim', elapsed(secs))
            if c.live is self:
                c.live = None
                if c.animate:
                    c.surface.release(self)
            if getattr(c, 'deferred', None):
                c.flush_deferred()
            if self.shown:
                if c.animate:
                    c.surface.line(c.paint.erased(line))
                else:
                    c.print(line, self.level)
            c.event('task.end', text=self.text, ok=ok, note=note, seconds=round(secs, 1), **self.fields)
        if getattr(self, '_thread', None) is not None:
            self._stop.set()


def size_pair(done, total):
    """"14.8 / 14.8 GB": both in the total's unit, the unit once (the mockups' download lines)."""
    for unit, scale in (('TB', 1e12), ('GB', 1e9), ('MB', 1e6), ('KB', 1e3)):
        if total >= scale:
            width = len('%.1f' % (total / scale))
            return '%*.1f / %.1f %s' % (width, done / scale, total / scale, unit)
    return '%d / %d B' % (done, total)


def human_size(n):
    for unit in ('B', 'KB', 'MB', 'GB', 'TB'):
        if n < 1000 or unit == 'TB':
            return ('%d %s' if unit == 'B' else '%.1f %s') % (n, unit)
        n /= 1000.0
