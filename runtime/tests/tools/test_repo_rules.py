"""Repository rules that a reviewer would otherwise have to remember.
Each failure says what to change. Every rule reads the checkout as it is, so it fails before the commit does;
only the commit rules read commits (the ones origin/main does not have).
    python3.14 -I -B tests/tools/test_repo_rules.py"""
import os
from pathlib import Path
import re
import runpy
import subprocess
import unittest

TOP = Path(__file__).resolve().parents[2]


def git(*args):
    return subprocess.run(['git', '-C', str(TOP), *args], capture_output=True, text=True)


def files():
    out = git('ls-files', '-z', '--cached', '--others', '--exclude-standard').stdout
    return sorted({n for n in out.split('\0') if n and (TOP / n).is_file()})


def text(name):
    return (TOP / name).read_text(errors='replace')


def entries():
    """tests/check.list as (name, mode, command)."""
    for line in text('tests/check.list').splitlines():
        if line.strip() and not line.startswith('#'):
            name, _, mode, command = line.split(None, 3)
            yield name, mode, command


def without_comments(source):
    return re.sub(r'/\*.*?\*/|//[^\n]*', lambda m: re.sub(r'[^\n]', ' ', m[0]), source, flags=re.S)


# ---- rules: each takes its inputs, so the tests below can also show that it fails

# A fix follows from the ABI, an instruction or the OS, never from which program runs. Entitlement names are
# OS interface; com.hao and org.hao are the runtime's own.
IDENTITY = re.compile(
    r'"(?:com|org|net|io)\.(?!apple\.security\.|hao[."])[a-z][\w.-]*\.?[\w.-]*"'      # a bundle identifier
    r'|"[^"\n]*[A-Za-z0-9]\.(?:app|appex|xpc)(?:/[^"\n]*)?"'                        # a bundle by name
    r'|"[0-9A-Fa-f]{8}-(?:[0-9A-Fa-f]{4}-){3}[0-9A-Fa-f]{12}"|"[0-9A-Fa-f]{32}"')   # an image UUID


def keyed_on_program(name, source):
    out = []
    for n, line in enumerate(without_comments(source).splitlines(), 1):
        for m in IDENTITY.finditer(line):
            out.append('%s:%d: %s names a program or image; key the fix on the behaviour' % (name, n, m[0]))
    return out


def unbuilt(sources, build_text):
    out = []
    for name in sources:
        stem = Path(name).stem
        if name not in build_text and not re.search(r'/%s\.o\b' % re.escape(stem), build_text):
            out.append('%s: no build rule names it; add it to CORE or RT in the Makefile' % name)
    return out


def unrun(scripts, texts):
    """Test scripts that no list, rule or other script runs."""
    return ['%s: nothing runs it; add it to tests/check.list' % s for s in scripts
            if not any(os.path.basename(s) in t for n, t in texts.items() if n != s)]


def no_header(name, source):
    lines = [l for l in source.splitlines() if not l.startswith('#!') and l.strip()]
    if not lines or not re.match(r'#|"""|/[/*]', lines[0]):
        return ['%s: no comment at the top saying what it checks (tests/check.sh --list prints it)' % name]
    return []


PATH = re.compile(r'(?<![\w/.~-])((?:docs|src|tests|tools|include|kext|releases)/[\w./+-]*\w)')
LINK = re.compile(r'\]\((?!https?:|#|mailto:)([^)#\s]+)')


def dead_paths(name, body, known, names):
    """Repository paths the text names that are not there. known: files and directories; names: check.list entries.
    A path may leave out a suffix (tests/guest/cli) and may hold an upper-case placeholder (src/NAME_gen.inc)."""
    out = []
    base = os.path.dirname(name)
    for m in LINK.finditer(body):
        if os.path.normpath(os.path.join(base, m[1])) not in known:
            out.append('%s: link to %s, which is not in the repository' % (name, m[1]))
    for m in PATH.finditer(re.sub(r'https?://\S+', '', body)):
        p = m[1].rstrip('.')
        if p in known or p in names or re.search(r'\b(NAME|VER|DIR|UUID)\b|NAME_', p):
            continue
        if not any(k.startswith(p) for k in known):
            out.append('%s: names %s, which is not in the repository' % (name, p))
    return sorted(set(out))


def message(commit, body):
    subject = body.split('\n', 1)[0]
    out = []
    if len(subject) > 72:
        out.append('%s: the subject is %d characters; 72 is the limit' % (commit, len(subject)))
    if not re.search(r'^Tested: \S', body, re.M):
        out.append('%s: no "Tested:" line naming the checks that ran' % commit)
    if re.search(r'^(co-authored-by:.*(claude|anthropic|copilot|codex|openai)|claude-session:)|generated with \[?claude', body, re.I | re.M):
        out.append('%s: attributes the commit to a tool; remove those lines' % commit)
    return out


class Rules(unittest.TestCase):
    def none(self, found):
        if found:
            self.fail('\n' + '\n'.join(found))

    def test_distribution(self):
        self.none(runpy.run_path(str(TOP / 'tools/check_distribution.py'))['check_worktree'](TOP))

    def test_fixes_are_not_keyed_on_a_program(self):
        hand = [f for f in files() if re.match(r'(src|include)/.*\.(c|h|S|m|swift)$', f)]
        self.none([e for f in hand for e in keyed_on_program(f, text(f))])

    def test_every_source_is_built(self):
        build = text('Makefile') + ''.join(text(f) for f in files() if f.startswith('tools/') and Path(f).suffix in ('', '.py', '.sh'))
        self.none(unbuilt([f for f in files() if re.match(r'src/.*\.(c|S|m|swift)$', f)], build))

    # run by hand or on the target system, not by a gate
    BY_HAND = {'tests/fuzz/make_seeds.sh', 'tests/guest/fpscalar_stable.sh',
               'tests/guest/debugger-snapshot/laptop-accept.sh', 'tests/xcode-fixtures/run-demo.sh'}

    def test_every_test_script_is_run(self):
        texts = {f: text(f) for f in files() if f.startswith(('tests/', 'tools/')) and not f.endswith('.md')}
        texts['Makefile'] = text('Makefile')
        self.none(unrun([f for f in files() if re.match(r'tests/.*\.sh$', f) and f not in self.BY_HAND], texts))

    def test_every_entry_says_what_it_checks(self):
        found = []
        for name, _, command in entries():
            script = next((w for w in command.split() if w.startswith('tests/')), None)
            if script and not (TOP / script).exists():
                found.append('tests/check.list: %s runs %s, which is not there' % (name, script))
            elif script and (TOP / script).is_file():
                found += no_header(script, text(script))
        self.none(sorted(set(found)))

    # records of past work, which name files as they were
    HISTORY = {'docs/ISSUES.md'}

    def test_documents_name_files_that_exist(self):
        present = files()
        known = set(present) | {str(p) for f in present for p in Path(f).parents}
        names = {n for n, _, _ in entries()}
        docs = [f for f in present if f.endswith('.md') and f not in self.HISTORY]
        docs += [f for f in ('AGENTS.md', 'CLAUDE.md') if (TOP / f).is_file() and f not in docs]    # not tracked
        self.none([e for f in docs for e in dead_paths(f, text(f), known, names)])

    def test_commit_messages(self):
        log = git('log', '--no-merges', '--format=%h%x00%B%x1e',
                  'origin/main..HEAD', '^24d8d751ea762ee2d835e57d7eb6b5ace37888a9', '--', '.')
        if log.returncode:
            self.skipTest('no origin/main')
        found = []
        for entry in filter(str.strip, log.stdout.split('\x1e')):
            commit, _, body = entry.strip().partition('\0')
            found += message(commit, body)
        self.none(found)


class RulesFail(unittest.TestCase):
    """Each rule on an input that breaks it."""

    def test_program_identity(self):
        for bad in ('if (!strcmp(id, "com.apple.weather"))', 'strstr(p, "/Applications/Maps.app/")', 'x = "Notes.app";',
                    'uuid("262FA161-F25B-34F2-B18B-C7ED4369D620")', '"262FA161F25B34F2B18BC7ED4369D620"'):
            self.assertTrue(keyed_on_program('src/a.c', bad), bad)
        for good in ('"com.apple.security.get-task-allow"', 'os_log_create("com.hao", "diag")', 'strstr(p, ".app/Contents/")',
                     '/* seen in "com.apple.weather" */', '"0123456789abcdef"'):
            self.assertFalse(keyed_on_program('src/a.c', good), good)

    def test_sources_and_scripts(self):
        self.assertTrue(unbuilt(['src/new.c'], 'RT := src/bridge/abi/bridge.c'))
        self.assertFalse(unbuilt(['src/new.c', 'src/loader/code_identity.c'], 'RT := src/new.c\n$(B)/codeid/code_identity.o'))
        self.assertTrue(unrun(['tests/guest/a.sh'], {'tests/guest/a.sh': 'a.sh', 'tests/check.list': 'b.sh'}))
        self.assertTrue(no_header('a.sh', '#!/bin/sh\nset -eu\n'))
        self.assertFalse(no_header('a.sh', '#!/bin/sh\n# What it checks.\nset -eu\n'))

    def test_documents(self):
        known = {'docs', 'docs/a.md', 'src/translate/jit.c'}
        self.assertTrue(dead_paths('docs/a.md', 'See [it](gone.md).', known, set()))
        self.assertTrue(dead_paths('a.md', 'See docs/DISTRIBUTION.md.', known, set()))
        self.assertFalse(dead_paths('a.md', 'See docs/a.md, `src/translate/jit.c`, src/NAME_gen.inc and ~/x/tools/y.', known, set()))

    def test_messages(self):
        good = 'Fix a thing\n\nWhy.\n\nTested: make check'
        self.assertEqual([], message('1', good))
        self.assertTrue(message('1', 'x' * 73 + '\n\nTested: make check'))
        self.assertTrue(message('1', 'Fix a thing\n\nWhy.'))
        self.assertTrue(message('1', good + '\nCo-Authored-By: Claude <noreply@anthropic.com>'))


if __name__ == '__main__':
    unittest.main()
