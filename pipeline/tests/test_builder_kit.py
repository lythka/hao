"""The builder snapshot is deterministic and independent of working-tree edits."""
import hashlib
import os
from pathlib import Path
import runpy
import shutil
import subprocess
import sys
import tarfile
import tempfile
import unittest

KIT = runpy.run_path(str(Path(__file__).resolve().parents[1] / 'builder-kit.py'))


class BuilderKitTests(unittest.TestCase):
    def test_beta_recipe_staging_without_checkout(self):
        original = Path(__file__).resolve().parents[2]
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder)
            kit = root/'kit'
            for prefix in (*KIT['ROOTS'], *KIT['FILES']):
                source = original/prefix
                paths = source.rglob('*') if source.is_dir() else [source]
                for path in paths:
                    relative = str(path.relative_to(original))
                    if path.is_file() and KIT['selected'](relative):
                        destination = kit/relative
                        destination.parent.mkdir(parents=True, exist_ok=True)
                        shutil.copy2(path, destination)
            (kit/'pipeline/SOURCE_COMMIT').write_text('fixture\n')
            binary = root/'bin'
            binary.mkdir()
            (binary/'python3').symlink_to(sys.executable)
            env = dict(os.environ, PATH=str(binary)+':/usr/bin:/bin:/usr/sbin:/sbin',
                       DEVELOPER_DIR=str(root/'no-xcode'))
            for recipe in ('golden-gate-userspace', 'golden-gate-shared-cache-install',
                           'hao-opencore', 'hao-command'):
                result = subprocess.run(['sh', str(kit/'patches'/recipe/'make.sh'), str(root/recipe)],
                                        env=env, capture_output=True, text=True)
                self.assertEqual(result.returncode, 0, recipe+': '+result.stderr)

    def test_frozen_commit_and_archive_metadata(self):
        with tempfile.TemporaryDirectory() as folder:
            top = Path(folder)
            def git(*args):
                return subprocess.check_output(['git', '-C', str(top), *args], stderr=subprocess.DEVNULL).decode().strip()
            git('init')
            (top / 'pipeline').mkdir()
            (top / 'pipeline/tool').write_text('frozen\n')
            (top / 'secret').write_text('not a builder dependency')
            git('add', '.')
            git('-c', 'user.name=Fixture', '-c', 'user.email=fixture@example.org', 'commit', '-m', 'fixture')
            commit = git('rev-parse', 'HEAD')
            first, second = top / 'one.tar.gz', top / 'two.tar.gz'
            KIT['build'](top, commit, first)
            (top / 'pipeline/tool').write_text('changed after release\n')
            git('add', 'pipeline/tool')
            git('-c', 'user.name=Fixture', '-c', 'user.email=fixture@example.org', 'commit', '-m', 'development')
            KIT['build'](top, commit, second)
            self.assertEqual(first.read_bytes(), second.read_bytes())
            with tarfile.open(first) as archive:
                self.assertNotIn('secret', archive.getnames())
                self.assertEqual(archive.extractfile('pipeline/tool').read(), b'frozen\n')
                self.assertEqual(archive.extractfile('pipeline/SOURCE_COMMIT').read().decode().strip(), commit)
                for member in archive:
                    self.assertEqual((member.uid, member.gid, member.mtime), (0, 0, 0))

    def test_a_documents_only_commit_gives_the_same_kit(self):
        with tempfile.TemporaryDirectory() as folder:
            top = Path(folder)
            def git(*args):
                return subprocess.check_output(['git', '-C', str(top), *args], stderr=subprocess.DEVNULL).decode().strip()
            def commit(message):
                git('add', '-A')
                git('-c', 'user.name=Fixture', '-c', 'user.email=fixture@example.org', 'commit', '-m', message)
                return git('rev-parse', 'HEAD')
            git('init')
            for name, text in (('pipeline/tool', 'v1\n'), ('patches/r/README.md', '# r\n'), ('NOTICE.md', 'notice\n'),
                               ('tools/hao/LICENSE.md', 'licence\n'), ('docs/x.md', 'doc\n')):
                (top / name).parent.mkdir(parents=True, exist_ok=True)
                (top / name).write_text(text)
            first = commit('first')
            (top / 'patches/r/README.md').write_text('# r, said otherwise\n')
            (top / 'docs/x.md').write_text('another doc\n')
            docs = commit('documents only')
            (top / 'pipeline/tool').write_text('v2\n')
            code = commit('code')
            kits = {}
            for name, c in (('first', first), ('docs', docs), ('code', code)):
                kits[name] = top / (name + '.tar.gz')
                KIT['build'](top, c, kits[name])
            self.assertEqual(kits['first'].read_bytes(), kits['docs'].read_bytes())
            self.assertNotEqual(kits['docs'].read_bytes(), kits['code'].read_bytes())
            with tarfile.open(kits['docs']) as archive:
                names = archive.getnames()
                self.assertNotIn('patches/r/README.md', names)
                self.assertIn('NOTICE.md', names)                       # licence and notice files stay
                self.assertIn('tools/hao/LICENSE.md', names)
                self.assertEqual(archive.extractfile('pipeline/SOURCE_COMMIT').read().decode().strip(), first)
            with tarfile.open(kits['code']) as archive:
                self.assertEqual(archive.extractfile('pipeline/SOURCE_COMMIT').read().decode().strip(), code)

