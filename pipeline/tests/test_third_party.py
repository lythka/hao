"""third_party/: every submodule is pinned by a gitlink, shallow, sparse and in the components table; NOTICE.md's
third-party section is what the table generates; fetch checks out only the pinned commit's sparse paths."""
import os
from pathlib import Path
import runpy
import shutil
import subprocess
import sys
import tempfile
import unittest

TOP = Path(__file__).resolve().parents[2]
FETCH = TOP / 'third_party/fetch'


def git(*args, cwd):
    env = dict(os.environ, GIT_CONFIG_GLOBAL='/dev/null', GIT_CONFIG_NOSYSTEM='1', GIT_AUTHOR_NAME='t',
               GIT_AUTHOR_EMAIL='t@invalid', GIT_COMMITTER_NAME='t', GIT_COMMITTER_EMAIL='t@invalid')
    return subprocess.run(['git', *args], cwd=cwd, env=env, check=True, capture_output=True, text=True).stdout.strip()


class Table(unittest.TestCase):
    def test_notice_is_generated_from_the_table(self):
        run = subprocess.run([sys.executable, '-I', str(TOP / 'third_party/notice'), '--check'], capture_output=True,
                             text=True)
        self.assertEqual(0, run.returncode, run.stderr)

    def test_every_submodule_is_shallow_under_third_party_and_every_gitlink_is_declared(self):
        conf = git('config', '-f', '.gitmodules', '--get-regexp', r'^submodule\.', cwd=TOP).splitlines()
        names = {line.split()[0].split('.')[1] for line in conf}
        for name in names:
            self.assertEqual('true', git('config', '-f', '.gitmodules', 'submodule.%s.shallow' % name, cwd=TOP), name)
            self.assertEqual('third_party/' + name, git('config', '-f', '.gitmodules', 'submodule.%s.path' % name,
                                                         cwd=TOP))
        links = {line.split('\t')[1] for line in git('ls-files', '-s', cwd=TOP).splitlines()
                 if line.startswith('160000 ')}
        self.assertEqual({'third_party/' + n for n in names}, links)

    def test_sparse_files_say_what_the_source_is_for_then_list_paths(self):
        for sparse in sorted((TOP / 'third_party').glob('*.sparse')):
            lines = sparse.read_text().splitlines()
            self.assertTrue(lines[0].startswith('# '), sparse.name)
            self.assertTrue([l for l in lines if l and not l.startswith('#')], sparse.name)

    def test_bsd_4_clause_acknowledgement_is_the_licence_wording(self):
        """A BSD 4-Clause component's advertising clause names an exact acknowledgement; NOTICE.md and README.md
        carry it word for word, and no release text calls the component BSD 3-clause."""
        import json
        import re
        flat = lambda text: ' '.join(text.split())
        table = runpy.run_path(str(TOP / 'third_party/notice'))['rows']()
        bsd4 = [r for r in table if r['licence'] == 'BSD 4-Clause' and not r['where'].startswith('third_party/')]
        self.assertTrue(bsd4)
        for r in bsd4:
            text = flat((TOP / r['licence_text']).read_text())
            said = re.search(r'This product includes software developed by [^.]+\.', text).group(0)
            for doc in ('NOTICE.md', 'README.md'):
                self.assertIn(said, flat((TOP / doc).read_text()), '%s: %s' % (doc, r['name']))
        classes = json.loads((TOP / 'pipeline/release-classes.json').read_text())['rows']
        for name, row in classes.items():
            if 'OpenCore Legacy Patcher' in row.get('reason', '') or 'OpenCore-Legacy-Patcher' in row.get('upstream', ''):
                self.assertNotRegex(row.get('reason', ''), r'(?i)BSD[ -]?3', name)

    def test_no_producer_reads_the_removed_vendored_copies(self):
        found = subprocess.run(['git', 'grep', '-n', '-E', r'kernel-fixes/vendor|vendor/(frida-gum|swift-remote-mirror)'
                                r"|ROOT ?/ ?'vendor",
                                '--', ':!pipeline/tests/test_third_party.py'], cwd=TOP, capture_output=True, text=True)
        self.assertEqual('', found.stdout)


class Fetch(unittest.TestCase):
    """fetch against a local upstream: the pinned commit only, its sparse paths only, other submodules untouched."""

    def setUp(self):
        self.tmp = Path(tempfile.mkdtemp(prefix='third-party-')).resolve()
        self.addCleanup(shutil.rmtree, self.tmp, ignore_errors=True)
        up = self.tmp / 'upstream'
        up.mkdir()
        git('init', '-q', cwd=up)
        git('config', 'uploadpack.allowFilter', 'true', cwd=up)
        git('config', 'uploadpack.allowAnySHA1InWant', 'true', cwd=up)
        (up / 'keep').mkdir()
        (up / 'keep/a.h').write_text('first\n')
        (up / 'skip.c').write_text('not wanted\n')
        git('add', '.', cwd=up)
        git('commit', '-q', '-m', 'one', cwd=up)
        self.pinned = git('rev-parse', 'HEAD', cwd=up)
        (up / 'keep/a.h').write_text('second\n')
        git('commit', '-q', '-am', 'two', cwd=up)
        top = self.tmp / 'top'
        (top / 'third_party').mkdir(parents=True)
        shutil.copy2(FETCH, top / 'third_party/fetch')
        git('init', '-q', cwd=top)
        (top / '.gitmodules').write_text('[submodule "lib"]\n\tpath = third_party/lib\n\turl = %s\n\tshallow = true\n'
                                         '[submodule "other"]\n\tpath = third_party/other\n\turl = %s\n'
                                         '\tshallow = true\n' % (up.as_uri(), up.as_uri()))
        (top / 'third_party/lib.sparse').write_text('# what lib is for\n/keep/\n')
        (top / 'third_party/other.sparse').write_text('# what other is for\n/*\n')
        git('update-index', '--add', '--cacheinfo', '160000,%s,third_party/lib' % self.pinned, cwd=top)
        git('update-index', '--add', '--cacheinfo', '160000,%s,third_party/other' % self.pinned, cwd=top)
        self.top = top

    def fetch(self, *args):
        env = dict(os.environ, GIT_CONFIG_GLOBAL='/dev/null', GIT_CONFIG_NOSYSTEM='1')
        return subprocess.run([sys.executable, '-I', str(self.top / 'third_party/fetch'), *args], cwd=self.tmp,
                              env=env, capture_output=True, text=True)

    def test_fetches_the_pinned_commit_with_its_sparse_paths_only(self):
        run = self.fetch('lib')
        self.assertEqual(0, run.returncode, run.stderr)
        lib = self.top / 'third_party/lib'
        self.assertEqual('first\n', (lib / 'keep/a.h').read_text())
        self.assertFalse((lib / 'skip.c').exists())
        self.assertEqual('true', git('rev-parse', '--is-shallow-repository', cwd=lib))
        self.assertFalse((self.top / 'third_party/other/.git').exists())
        self.assertIn('already fetched', self.fetch('lib').stdout)
        listing = self.fetch('--list').stdout
        self.assertIn('fetched', listing.splitlines()[0])
        self.assertIn('not fetched', listing.splitlines()[1])
        checkout = runpy.run_path(str(self.top / 'third_party/fetch'))['checkout']
        self.assertEqual(lib, checkout('lib'))
        with self.assertRaisesRegex(SystemExit, 'run third_party/fetch other'):
            checkout('other')

    def test_a_changed_checkout_is_refused_to_producers(self):
        self.assertEqual(0, self.fetch('lib').returncode)
        (self.top / 'third_party/lib/keep/a.h').write_text('edited\n')
        checkout = runpy.run_path(str(self.top / 'third_party/fetch'))['checkout']
        with self.assertRaisesRegex(SystemExit, 'local changes'):
            checkout('lib')

    def test_unknown_name_is_a_usage_error(self):
        self.assertEqual(2, self.fetch('nope').returncode)


if __name__ == '__main__':
    unittest.main()
