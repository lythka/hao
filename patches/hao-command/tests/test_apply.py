"""hao-command: its declared files, materialised and installed as an image build installs them (pipeline/stages/
golden-overlays.py), then its target step apply.sh, into a scratch Data root: the launcher, the CPython and tools/hao
land where /usr/local/bin/hao expects, as the removed whole apply.sh laid them out. Owners and system flags are not
set here (no root)."""
import importlib.util
import json
import os
import shutil
import sys
from pathlib import Path
import runpy
import subprocess
import tarfile
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
RECIPE = HERE.parent
TOP = RECIPE.parents[1]
M = runpy.run_path(str(TOP / 'pipeline/materialize.py'))
L = runpy.run_path(str(TOP / 'pipeline/ledger.py'))
O = runpy.run_path(str(TOP / 'pipeline/overlays.py'))
_spec = importlib.util.spec_from_file_location('golden_overlays', TOP / 'pipeline/stages/golden-overlays.py')
G = importlib.util.module_from_spec(_spec); _spec.loader.exec_module(G)
LIVEPATCH = G.load_livepatch(TOP / 'tools/hao/src/livepatch.py')


class Apply(unittest.TestCase):
    def test_release_archive_stages_cache_download_consumer(self):
        with tempfile.TemporaryDirectory() as name:
            root = Path(name) / 'release'
            recipe = root / 'patches/hao-command'
            recipe.mkdir(parents=True)
            shutil.copy2(RECIPE / 'make.sh', recipe / 'make.sh')
            top = RECIPE.parents[1]
            shutil.copytree(top / 'tools/hao', root / 'tools/hao', ignore=shutil.ignore_patterns('__pycache__'))
            (root / 'tools/acquire').mkdir()
            shutil.copy2(top / 'tools/acquire/acquire', root / 'tools/acquire/acquire')
            shutil.copy2(top / 'NOTICE.md', root / 'NOTICE.md')
            out = Path(name) / 'staged'
            subprocess.run(['sh', str(recipe / 'make.sh'), str(out)], check=True)
            spec = json.loads((top / 'pipeline/cache-rebuild/26B131.json').read_text())
            release = out / 'release.json'
            release.write_text(json.dumps({'cache_rebuild':spec, 'assets':[
                {'row':row,'file':row+'.gz','url':'https://example.invalid/'+row+'.gz',
                 'size':1,'sha256':'0'*64} for row in spec['rows'].values()]}))
            script = """import sys, types
from pathlib import Path
sys.path.insert(0,sys.argv[1])
import cachebuild
cachebuild.preflight=lambda *a,**k:None
args=types.SimpleNamespace(work=sys.argv[3],dry_run=True,assets_from=None)
console=types.SimpleNamespace(item=print)
raise SystemExit(cachebuild.command(args,console,sys.argv[2]))
"""
            result = subprocess.run([sys.executable,'-I','-B','-c',script,
                str(out/'hao/tools/hao/src'),str(release),str(out/'no-write')],capture_output=True,text=True)
            self.assertEqual(result.returncode,0,result.stderr)
            self.assertIn('Dry run:',result.stdout)
            self.assertFalse((out/'no-write').exists())

    def install(self, d, prepare=None):
        """Materialise hao-command (a fixture CPython row, make.sh's real output), plan it, install it into D/data as
        the guest does, then run apply.sh; PREPARE(data) runs first. Returns apply.sh's result (an install refusal
        is raised)."""
        py = d / 'python' / 'bin'
        py.mkdir(parents=True)
        (py / 'python3.12').write_text('#!/bin/sh\n')
        (py / 'python3.12').chmod(0o775)
        (py / 'python3').symlink_to('python3.12')
        with tarfile.open(d / 'cpython.tar.gz', 'w:gz') as t:
            t.add(d / 'python', arcname='python')
        build = d / 'build'
        subprocess.run(['sh', str(RECIPE / 'make.sh'), str(build)], check=True)
        s = d / 'set.txt'; s.write_text('hao-command\n')
        ledger = L['build'](s, TOP / 'pipeline/targets/mbp92.json', '26B131/25G342', root=TOP / 'patches',
                            layer_data=([], []))
        sources = M['Sources']({'python_x86_64': str(d / 'cpython.tar.gz')}, builds=lambda r: build)
        out = d / 'overlays'
        report = M['materialize'](ledger, TOP / 'patches', sources, out, d / 'store', lambda r: 'base',
                                  lambda p: 'installer', repo=d)
        self.assertEqual({r['outcome'] for r in report}, {'made'}, report)
        golden = d / 'golden/usr/share'; golden.mkdir(parents=True)
        (golden / 'firmlinks').write_text('/usr/local\tusr/local\n/private\tprivate\n')
        plan = O['schedule']([('post', 'hao-command')], ledger, report, O['load_manifests'](out),
                             links=O['firmlinks'](d / 'golden'), split={'hao-command'})
        self.assertEqual(plan['steps'][0]['mode'], 'overlay')
        O['stage_files'](plan, out, d / 'files')
        data = d / 'data'
        (data / 'usr/local').mkdir(parents=True)
        if prepare:
            prepare(data)
        attrs = LIVEPATCH.Attributes(data, privileged=False)
        G.install(plan, d / 'files', 'hao-command', {'system': str(d / 'golden'), 'data': str(data)}, LIVEPATCH,
                  attrs)
        return subprocess.run(['sh', '-eu', '-c', (RECIPE / 'apply.sh').read_text()],
                              env=dict(os.environ, DATA=str(data)), capture_output=True, text=True)

    def test_lays_out_the_command(self):
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            data = d / 'data'
            # a symlink planted at the launcher's name is replaced, not written through
            victim = d / 'victim'
            victim.write_text('keep')
            r = self.install(d, prepare=lambda data: (data / 'usr/local/bin').mkdir() or
                             (data / 'usr/local/bin/hao').symlink_to(victim))
            self.assertEqual(r.returncode, 0, r.stderr)
            self.assertEqual(victim.read_text(), 'keep')
            self.assertFalse((data / 'usr/local/bin/hao').is_symlink())
            self.assertEqual(oct((data / 'usr/local/bin/hao').stat().st_mode & 0o777), '0o755')
            self.assertEqual([x.name for x in (data / 'usr/local/bin').iterdir()], ['hao'])
            launcher = (data / 'usr/local/bin/hao').read_text()
            self.assertEqual(launcher, '#!/bin/sh\nexec /usr/local/lib/hao/python/bin/python3.12 -I '
                                       '/usr/local/lib/hao/hao/tools/hao/hao "$@"\n')    # apply.sh's printf
            python = data / 'usr/local/lib/hao/python/bin'
            self.assertEqual(oct((python / 'python3.12').stat().st_mode & 0o777), '0o755')    # chmod -R go-w
            self.assertEqual(os.readlink(python / 'python3'), 'python3.12')
            tools = data / 'usr/local/lib/hao/hao/tools/hao'
            self.assertTrue((tools / 'hao').is_file())
            self.assertEqual(oct((tools / 'hao').stat().st_mode & 0o777), '0o755')           # the staged mode
            self.assertTrue((tools / 'vendor/rich/LICENSE').is_file())
            self.assertFalse((tools / 'tests').exists())
            # hao's log folder exists 755 before first boot, so launchd never creates it 744
            self.assertEqual(oct((data / 'private/var/log/hao').stat().st_mode & 0o777), '0o755')

    def test_an_existing_744_log_folder_is_opened(self):
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            def prepare(data):
                (data / 'private/var/log/hao').mkdir(parents=True)
                (data / 'private/var/log/hao').chmod(0o744)
            r = self.install(d, prepare=prepare)
            self.assertEqual(r.returncode, 0, r.stderr)
            self.assertEqual(oct((d / 'data/private/var/log/hao').stat().st_mode & 0o777), '0o755')

    def test_a_launcher_link_to_a_folder_is_replaced(self):
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            r = self.install(d, prepare=lambda data: (d / 'elsewhere').mkdir() or (data / 'usr/local/bin').mkdir()
                             or (data / 'usr/local/bin/hao').symlink_to(d / 'elsewhere'))
            self.assertEqual(r.returncode, 0, r.stderr)
            self.assertEqual(list((d / 'elsewhere').iterdir()), [])
            self.assertTrue((d / 'data/usr/local/bin/hao').is_file())

    def test_refuses_a_symlinked_folder(self):
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            (d / 'elsewhere').mkdir()
            with self.assertRaisesRegex(Exception, 'not a folder|is a link'):
                self.install(d, prepare=lambda data: (data / 'usr/local/lib').symlink_to(d / 'elsewhere'))
            self.assertEqual(list((d / 'elsewhere').iterdir()), [])
            data = d / 'data'                        # the step refuses it too, on its own
            r = subprocess.run(['sh', '-eu', '-c', (RECIPE / 'apply.sh').read_text()],
                               env=dict(os.environ, DATA=str(data)), capture_output=True, text=True)
            self.assertNotEqual(r.returncode, 0)
            self.assertIn('is not a folder', r.stderr)


if __name__ == '__main__':
    unittest.main()
