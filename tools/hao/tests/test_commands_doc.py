"""docs/commands.md against hao's command table (src/frontdoor.py COMMANDS, DEVELOPER): every command has a section
and a row with its one line, every section and row names a command, and hao's parser has exactly those commands."""
from pathlib import Path
import re
import subprocess
import sys
import unittest

HERE = Path(__file__).resolve().parent
TOP = HERE.parents[2]
sys.path.insert(0, str(HERE.parent / 'src'))
import frontdoor as FD     # noqa: E402

DOC = TOP / 'docs' / 'commands.md'
ROW = re.compile(r'^\| \[`([a-z-]+)`\]\(#([a-z0-9-]+)\) \|(.*)\|\s*$')


def slug(heading):
    """GitHub's anchor for a heading."""
    return re.sub(r'[^a-z0-9 -]', '', heading.strip().lower()).replace(' ', '-')


@unittest.skipUnless(DOC.is_file(), 'no docs/commands.md: a staged copy of tools/hao without the docs')
class CommandsDoc(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.text = DOC.read_text()
        cls.lines = cls.text.splitlines()
        cls.headings = [l.lstrip('#').strip() for l in cls.lines if l.startswith('#')]
        cls.users = {c[0] for c in FD.COMMANDS}
        cls.developers = {c[0] for c in FD.DEVELOPER}

    def test_a_section_per_command(self):
        sections = [m.group(1) for m in (re.match(r'^### hao ([a-z-]+)', l) for l in self.lines) if m]
        self.assertEqual(len(sections), len(set(sections)), 'a command has two sections')
        self.assertEqual(set(sections), self.users | self.developers)

    def test_tables_carry_the_one_lines(self):
        rows = {}
        for l in self.lines:
            m = ROW.match(l)
            if m:
                name, anchor, cells = m.groups()
                self.assertNotIn(name, rows, '%s has two rows' % name)
                rows[name] = cells.split(' | ')[-1].strip()
                self.assertIn(anchor, {slug(h) for h in self.headings}, '%s links to no heading' % name)
                self.assertTrue(anchor.startswith('hao-' + name), '%s links to #%s' % (name, anchor))
        self.assertEqual(set(rows), self.users | self.developers)
        for name, text in rows.items():
            self.assertEqual(text, FD.line(name), 'docs/commands.md and hao disagree on %s' % name)


class Parser(unittest.TestCase):
    def test_parser_has_the_table_commands(self):
        r = subprocess.run([sys.executable, '-I', '-B', str(TOP / 'tools' / 'hao' / 'hao'), '--help'],
                           capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stderr)
        choices = re.search(r'\{([a-z,-]+)\}', r.stdout).group(1).split(',')
        self.assertEqual(set(choices) - {'help'}, {c[0] for c in FD.COMMANDS + FD.DEVELOPER})
        flat = ' '.join(r.stdout.split())         # argparse wraps the lines
        for name in set(choices) - {'help'}:      # `hao --help` shows the same line as `hao` (FD.line)
            self.assertIn('%s %s' % (name, ' '.join(FD.line(name).split())), flat)


if __name__ == '__main__':
    unittest.main()
