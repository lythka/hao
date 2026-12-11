"""Install-time recipe scripts quote every expansion, so a path with a space cannot split.

The user's install runs recipe scripts from the installer volume ("/Volumes/HAO 1"); an unquoted "$P/..." split at
the space and the install stopped ("Read-only file system: '1'"). The runner now starts them from a link without
spaces; this is the second line of defence. pipeline/shellquote.py lists each $NAME/${...} outside double quotes in
every apply.sh and src/*hook.sh; a deliberate split is allowed below with its reason. A few posts also run here from a
folder named "HAO 1", with stand-ins for install(1) and chown(1).
python3.14 -I -B -m unittest discover -s pipeline/tests -k shell_quoting"""
import fnmatch
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import tempfile
import unittest

TOP = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(TOP / 'pipeline'))
import shellquote   # noqa: E402

# Metal's recipes (CLAUDE.md lanes table): their scripts are metal's to change. Pending metal: each listed hit is a
# mode argument ("-m $1") in a put() helper, a single value, not a path (none left).
METAL = ('golden-gate-metal-*', 'golden-gate-metal27', 'golden-gate-hello', 'golden-gate-live-text-*',
         'golden-gate-shader-caches', 'metal-compiler-compat', 'metalold-selectors')
PENDING_METAL = set()
# Deliberate splits: (script, token) -> why the expansion is unquoted.
INTENTIONAL = {}


def scripts():
    return sorted(set(TOP.glob('patches/*/apply.sh')) | set(TOP.glob('patches/*/src/*hook.sh')))


def is_metal(path):
    return any(fnmatch.fnmatch(path.relative_to(TOP).parts[1], pat) for pat in METAL)


class Lexer(unittest.TestCase):
    def test_what_it_reports_and_skips(self):
        text = ('A=$P/x\n'                                   # assignment: one word
                'cp $P/a "$P/b"\n'                           # $P/a splits
                'H=$(cd "$(dirname "$0")" && pwd)\n'         # nested quoting levels
                'echo "n $(ls "$D" | wc -l) $(cat $F)"\n'    # $F splits inside $(...)
                "echo '$X' # $Y\n"
                'case $v in a) ;; esac\n'
                'i=$((i + $n))\n'
                "cat <<'EOF'\n$Z\nEOF\n"
                'put() { install -m $1 "$2"; }\n')
        self.assertEqual(shellquote.unquoted(text), [(2, '$P'), (4, '$F'), (11, '$1')])


class Quoting(unittest.TestCase):
    def test_every_expansion_is_quoted(self):
        found = set()
        for f in scripts():
            rel = str(f.relative_to(TOP))
            for line, tok in shellquote.unquoted(f.read_text()):
                found.add((rel, tok))
                if (rel, tok) in INTENTIONAL:
                    continue
                if is_metal(f):
                    self.assertIn((rel, tok), PENDING_METAL, 'metal recipe %s:%d %s: new unquoted expansion' % (rel, line, tok))
                    continue
                self.fail('%s:%d: %s is not quoted (a path with a space splits there)' % (rel, line, tok))
        # an allowance that no longer matches anything is dropped
        self.assertEqual(set(INTENTIONAL) - found, set())
        self.assertEqual(PENDING_METAL - found, set())


if __name__ == '__main__':
    unittest.main()
