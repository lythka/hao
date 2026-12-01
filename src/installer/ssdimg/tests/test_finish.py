"""finish.py (the finish manifest a bundle carries) and bundles made straight from an image file.

Synthetic GPT images (test_push_s25.gpt_image), regular files only: no device, no hdiutil, no APFS tool.

    python3.14 -I -B -m unittest discover -s src/installer/ssdimg/tests
"""
import hashlib
import importlib.util
import io
import json
import os
import subprocess
import sys
import tempfile
import unittest
from contextlib import redirect_stderr, redirect_stdout
from pathlib import Path

TOOLS = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
sys.path.insert(0, TOOLS)
sys.path.insert(0, os.path.dirname(os.path.abspath(__file__)))

from ssdimg import cli, finish, streamfile  # noqa: E402
from ssdimg.store import StoreError  # noqa: E402
from test_push_s25 import CS, IMAGE, gpt_image, make_repo  # noqa: E402

TOP = Path(TOOLS).parents[1]
GROUP, SYSU = '0A1B2C3D-0000-4000-8000-00000000000A', '0A1B2C3D-0000-4000-8000-00000000000B'
BUILD = dict(group_uuid=GROUP, finish=dict(kinds=['firmlinks', 'snapshot'], system_volume=SYSU, label='Macintosh HD',
                                           firmlinks=[['/Applications', 'Applications'], ['/Users', 'Users']]))


def quiet(fn, *args, **kw):
    with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
        return fn(*args, **kw)


class Manifest(unittest.TestCase):
    def test_from_build_keeps_the_order_and_the_links(self):
        m = finish.from_build(BUILD)
        self.assertEqual(['firmlinks', 'snapshot'], [s['kind'] for s in m['steps']])
        self.assertEqual([GROUP, SYSU, 'Macintosh HD'], [m['volume_group'], m['system_volume'], m['label']])
        self.assertEqual(['amfi-relaxed', 'root', 'sip-filesystem-off'], finish.needs(m))
        self.assertIsNone(finish.from_build(dict(group_uuid=GROUP, finish=None)))     # a builder-VM build

    def test_commands_are_fl_then_the_intel_snapshot(self):
        argv = finish.commands(finish.from_build(BUILD), '/Volumes/S', '/R/fl')
        self.assertEqual([('firmlinks', ('/R/fl', 'set', '/Volumes/S/Applications', 'Applications')),
                          ('firmlinks', ('/R/fl', 'set', '/Volumes/S/Users', 'Users')),
                          ('snapshot', ('bless', '--folder', '/Volumes/S/System/Library/CoreServices', '--bootefi',
                                        '--create-snapshot'))], argv)
        flags = dict(finish.from_build(BUILD), steps=[dict(kind='flags', entries=[['usr/bin/true', ['restricted']]]),
                                                      dict(kind='snapshot')])
        self.assertEqual(('chflags', '-h', 'restricted', '/S/usr/bin/true'), finish.commands(flags, '/S', 'fl')[0][1])

    def test_the_snapshot_is_golden_images_intel_form(self):
        spec = importlib.util.spec_from_file_location('golden_image', TOP / 'pipeline/stages/golden-image.py')
        golden = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(golden)
        self.assertEqual(tuple(map(str, golden.snapshot_command(Path('/S'), 'x86_64'))), finish.snapshot_command('/S'))
        self.assertEqual(golden.FINISH_KINDS, tuple(k for k in finish.KINDS if k in golden.FINISH_KINDS))
        self.assertLessEqual(set(golden.FINISH_KINDS), set(finish.KINDS))

    def test_refuses_what_the_runner_must_not_run(self):
        good = finish.from_build(BUILD)
        bad = [dict(good, format='hao-finish2'),
               dict(good, volume_group='not-a-uuid'),
               dict(good, steps=[]),
               dict(good, steps=[dict(kind='shell', argv=['rm', '-rf', '/'])]),
               dict(good, steps=[dict(kind='snapshot'), dict(kind='firmlinks', links=[['/Users', 'Users']])]),
               dict(good, steps=[dict(kind='firmlinks', links=[['/Users', 'Users']])]),       # no snapshot after it
               dict(good, steps=[dict(kind='firmlinks', links=[['/Users', '../etc']]), dict(kind='snapshot')]),
               dict(good, steps=[dict(kind='firmlinks', links=[['Users', 'Users']]), dict(kind='snapshot')]),
               dict(good, steps=[dict(kind='flags', entries=[['/abs', ['restricted']]]), dict(kind='snapshot')]),
               dict(good, steps=[dict(kind='flags', entries=[['a', ['opaque']]]), dict(kind='snapshot')]),
               dict(good, steps=[dict(kind='snapshot', argv=['sh'])]),
               dict(good, steps=[dict(kind='snapshot'), dict(kind='snapshot')])]
        for manifest in bad:
            with self.subTest(manifest=manifest), self.assertRaises(finish.FinishError):
                finish.validate(manifest)


class BundleFromImage(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix='ssdimg-finish-')
        self.addCleanup(self.tmp.cleanup)
        self.d = Path(self.tmp.name)

    def test_an_image_file_gives_the_frames_of_its_commit(self):
        repo = make_repo(str(self.d / 'repo'), seed=7)
        quiet(streamfile.export, repo, None, str(self.d / 'from-repo'), name='x')
        quiet(streamfile.export_image, repo.work, str(self.d / 'from-file'), 'x', chunk_size=CS)
        for name in ('index.bin', 'head.bin', 'tail.bin'):
            self.assertEqual((self.d / 'from-repo' / name).read_bytes(), (self.d / 'from-file' / name).read_bytes(), name)
        streams = sorted(p.name for p in (self.d / 'from-repo').glob('stream.*'))
        self.assertEqual(streams, sorted(p.name for p in (self.d / 'from-file').glob('stream.*')))
        for name in streams:
            self.assertEqual((self.d / 'from-repo' / name).read_bytes(), (self.d / 'from-file' / name).read_bytes())
        a, b = (streamfile.read_image(str(self.d / n)) for n in ('from-repo', 'from-file'))
        differ = sorted(k for k in set(a) | set(b) if a.get(k) != b.get(k))
        self.assertLessEqual({'commit', 'rev'}, set(differ))
        self.assertLessEqual(set(differ), {'commit', 'created', 'rev'})
        self.assertEqual('image', b['rev'])
        quiet(streamfile.check, str(self.d / 'from-file'))
        self.assertIsNone(finish.load(str(self.d / 'from-file')))

    def test_the_finish_travels_in_the_bundle_and_is_checked(self):
        image = gpt_image(str(self.d / 'target.img'), IMAGE, seed=3)
        build = self.d / 'build.json'
        build.write_text(json.dumps(BUILD))
        out = self.d / 'macOS-27'
        r = subprocess.run([sys.executable, '-I', '-c', 'import sys; sys.path.insert(0, sys.argv[1]); '
                            'from ssdimg.cli import main; main(sys.argv[2:])', TOOLS, 'bundle', str(out),
                            '--from-image', image, '--finish-from', str(build), '--chunk-size', str(CS),
                            '--model', 'MacBookPro9,2'], capture_output=True, text=True)
        self.assertEqual(0, r.returncode, r.stdout + r.stderr)
        kv = streamfile.read_image(str(out))
        self.assertEqual(kv['sha256.FINISH.json'], hashlib.sha256((out / 'FINISH.json').read_bytes()).hexdigest())
        self.assertEqual(['macOS-27', 'MacBookPro9,2'], [kv['name'], kv['model']])
        self.assertEqual(finish.from_build(BUILD), finish.load(str(out)))
        self.assertIn('and its finish', quiet_out(streamfile.check, str(out)))
        (out / 'FINISH.json').write_bytes((out / 'FINISH.json').read_bytes().replace(b'Users', b'Userz'))
        with self.assertRaises(finish.FinishError):
            finish.load(str(out))
        with self.assertRaises(StoreError):
            quiet(streamfile.check, str(out))

    def test_a_finish_the_image_does_not_name_is_refused(self):
        image = gpt_image(str(self.d / 'target.img'), IMAGE, seed=4)
        quiet(streamfile.export_image, image, str(self.d / 'b'), 'b', chunk_size=CS)
        (self.d / 'b' / 'FINISH.json').write_bytes(finish.dumps(finish.from_build(BUILD)))
        with self.assertRaises(finish.FinishError):
            finish.load(str(self.d / 'b'))


def quiet_out(fn, *args):
    out = io.StringIO()
    with redirect_stdout(out), redirect_stderr(io.StringIO()):
        fn(*args)
    return out.getvalue()


if __name__ == '__main__':
    unittest.main()
