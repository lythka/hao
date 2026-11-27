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

    def test_cut_pins_infrastructure_and_survives_development(self):
        import copy
        import json
        with tempfile.TemporaryDirectory() as folder:
            top = Path(folder)/'repo'
            top.mkdir()
            def git(*args):
                return subprocess.check_output(['git','-C',str(top),*args],stderr=subprocess.DEVNULL).decode().strip()
            git('init')
            original = Path(__file__).resolve().parents[2]
            for name in ('pipeline/bootstrap.sh','tools/hao/data/release-keys.pub'):
                p = top/name
                p.parent.mkdir(parents=True,exist_ok=True)
                p.write_bytes((original/name).read_bytes())
            downloads = []
            for arch in ('arm64','x86_64'):
                p = top/'store'/('python-'+arch+'.tar.gz')
                p.parent.mkdir(exist_ok=True)
                p.write_bytes(arch.encode())
                digest = hashlib.sha256(p.read_bytes()).hexdigest()
                row = top/'pipeline/inputs/common'/('python_'+arch)
                row.parent.mkdir(parents=True,exist_ok=True)
                row.write_text(digest+' '+str(p.relative_to(top))+'\n')
                downloads.append(dict(row=row.name,name=p.name,url='https://example.org/'+p.name,
                                      size=p.stat().st_size,sha256=digest))
            git('add','.')
            git('-c','user.name=Fixture','-c','user.email=fixture@example.org','commit','-m','release')
            commit = git('rev-parse','HEAD')
            release = dict(release='27.2.1-26B131.0',version='v0.0.1',candidate=True,
                           golden_build='26B131',donor_build='25G342',hao_patcher=commit,
                           downloads=downloads,assets=[])
            cuts = []
            for n in (1,2):
                stage = Path(folder)/str(n)
                stage.mkdir()
                rel = copy.deepcopy(release)
                KIT['release_assets'](top,rel,stage)
                bundle = rel['bundle']
                # the release page: the bootstrap and one archive; a candidate keeps its Pythons beside them
                self.assertEqual({p.name for p in stage.iterdir()},{'hao',bundle['file'],'external'})
                self.assertEqual(bundle['file'],'hao-27.2.1-26B131.0.tar')
                self.assertEqual(hashlib.sha256((stage/bundle['file']).read_bytes()).hexdigest(),bundle['sha256'])
                with tarfile.open(stage/bundle['file']) as archive:
                    self.assertEqual(archive.getnames(),bundle['members'])
                    for member in archive:
                        self.assertEqual((member.uid,member.gid,member.mtime,member.mode),(0,0,0,0o644))
                    for entry in rel['assets']:
                        self.assertEqual(entry['commit'],commit)
                        if entry['role'] == 'bootstrap':
                            data = (stage/entry['file']).read_bytes()
                            self.assertNotIn('bundle',entry)
                        else:
                            data = archive.extractfile(entry['file']).read()
                            self.assertEqual((entry['bundle'],entry['url']),(bundle['file'],bundle['url']))
                        self.assertEqual(hashlib.sha256(data).hexdigest(),entry['sha256'])
                self.assertEqual({x['role'] for x in rel['assets']},{'bootstrap','builder-kit'})
                # third-party Pythons come from their publisher; the bootstrap pins say which file each is
                self.assertTrue(all(x['url'].startswith('https://example.org/') for x in rel['downloads']))
                self.assertEqual(rel['bootstrap']['kit']['url'],bundle['url'])
                self.assertEqual(rel['bootstrap']['python_arm64'],
                                 dict(url='https://example.org/python-arm64.tar.gz',file='python-arm64.tar.gz',
                                      size=downloads[0]['size'],sha256=downloads[0]['sha256']))
                self.assertEqual({p.name for p in (stage/'external').iterdir()},
                                 {'python-arm64.tar.gz','python-x86_64.tar.gz'})
                cuts.append({p.name:p.read_bytes() for p in stage.iterdir() if p.is_file()})
                if n == 1:
                    (top/'pipeline/bootstrap.sh').write_text('new development bootstrap\n')
                    git('add','pipeline/bootstrap.sh')
                    git('-c','user.name=Fixture','-c','user.email=fixture@example.org','commit','-m','development')
            self.assertEqual(cuts[0],cuts[1])
