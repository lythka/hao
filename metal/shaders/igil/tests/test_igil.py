"""metal/shaders/igil: the generator's Mach-O helpers on fixtures; with IGIL_SOURCE (OCLP's libIGIL-Metal.dylib) a build
and its checks; with IGIL_REPLAY_RUNTIME (a replay runtime folder holding the relinked original in dl/) the
semantic cases against the original, the filter build and the differential build.

  python3.14 -I -B -m unittest discover -s metal/shaders/igil/tests
"""
import json
import os
from pathlib import Path
import runpy
import subprocess
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
UNIT = HERE.parent
G = runpy.run_path(str(UNIT / 'igil'))


class Helpers(unittest.TestCase):
    def test_uleb(self):
        self.assertEqual(bytes(G['uleb'](0)), b'\0')
        self.assertEqual(bytes(G['uleb'](127)), b'\x7f')
        self.assertEqual(bytes(G['uleb'](128)), b'\x80\x01')
        self.assertEqual(bytes(G['uleb'](624485)), b'\xe5\x8e\x26')

    def test_rebase_program_reads_pointers_and_stops_at_done(self):
        # type pointer; segment 2 offset 0x10; 3 pointers; add 8; one pointer; done; padding after
        program = bytes([0x11, 0x22, 0x10, 0x53, 0x41, 0x51, 0x00, 0x00, 0x00])
        locations, end = G['rebase_program'](program)
        self.assertEqual(locations, [(2, 0x10), (2, 0x18), (2, 0x20), (2, 0x30)])
        self.assertEqual(end, 6)

    def test_rebase_program_refuses_other_kinds(self):
        with self.assertRaises(ValueError):
            G['rebase_program'](bytes([0x12, 0x00]))

    def test_profile(self):
        p = json.loads((UNIT / 'profiles' / 'ivybridge-bigsur.json').read_text())
        self.assertEqual(p['uuid'], 'D5CE0008-8103-3F3D-BB7C-32D0F8F049BD')
        self.assertEqual(p['calls'], [124, 332])
        self.assertEqual(p['prologue'], '554889e54157')


@unittest.skipUnless(os.environ.get('IGIL_SOURCE'), 'IGIL_SOURCE: OCLP libIGIL-Metal.dylib')
class Build(unittest.TestCase):
    def test_build_is_deterministic_and_checked(self):
        profile = json.loads((UNIT / 'profiles' / 'ivybridge-bigsur.json').read_text())
        with tempfile.TemporaryDirectory() as a, tempfile.TemporaryDirectory() as b:
            one = G['build'](Path(os.environ['IGIL_SOURCE']), Path(a) / 'x', profile, False)
            two = G['build'](Path(os.environ['IGIL_SOURCE']), Path(b) / 'y', profile, False)
            self.assertEqual(one.read_bytes(), two.read_bytes())
            out = subprocess.run(['codesign', '-dvvv', one], capture_output=True, text=True).stderr
            self.assertIn('Identifier=libIGIL-Metal\n', out)
            record = json.loads((one.parent / 'igil.json').read_text())
            self.assertEqual(record['uuid'], profile['uuid'])
            self.assertFalse(record['differential'])


@unittest.skipUnless(os.environ.get('IGIL_REPLAY_RUNTIME'), 'IGIL_REPLAY_RUNTIME: a replay runtime folder')
class Semantic(unittest.TestCase):
    def test_semantic_cases_agree(self):
        rt = Path(os.environ['IGIL_REPLAY_RUNTIME'])
        llvm = rt / 'fw/GPUCompiler.framework/Versions/3802/Libraries/libLLVM.dylib'
        profile = json.loads((UNIT / 'profiles' / 'ivybridge-bigsur.json').read_text())
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            exe = d / 'semantic'
            subprocess.run(['xcrun', 'clang', '-arch', 'x86_64', '-Wall', '-Wextra', '-Werror', '-O2',
                            UNIT / 'tests' / 'semantic.c', '-o', exe], check=True)
            subprocess.run(['codesign', '-s', '-', exe], check=True, capture_output=True)
            # the patched builds sit in rt/dl's place: their 3802 libLLVM is @loader_path/../fw/...
            libs = [rt / 'dl' / 'libIGIL-Metal.dylib']
            for verify in (False, True):
                out = d / ('dl-%d' % verify)
                libs.append(G['build'](libs[0], out, profile, verify))
                (d / 'fw').exists() or (d / 'fw').symlink_to(rt / 'fw')
            for lib in libs:
                with self.subTest(lib=lib.parent.name):
                    p = subprocess.run([exe, llvm, lib], capture_output=True, text=True)
                    self.assertEqual(p.returncode, 0, p.stdout + p.stderr)
                    self.assertIn(' 0 failures', p.stdout + p.stderr)


class Recipe(unittest.TestCase):
    def test_installs_the_build_over_oclps_file(self):
        # patches/metal/golden-gate-igil-filter.patch.json: the row's libIGIL-Metal at the path OCLP's Ivy Bridge set
        # installs it (G's ROW_FILE under its release folder), after oclp-intel-hd4000
        r = json.loads((UNIT.parents[2] / 'patches/metal/golden-gate-igil-filter.patch.json').read_text())
        self.assertEqual(r['inputs'], ['igil_compiler'])
        self.assertEqual([a['patch'] for a in r['after']], ['oclp-intel-hd4000'])
        [i] = r['install']
        self.assertEqual(i['to'], G['ROW_FILE'].split('/', 2)[2])
        self.assertEqual(i['from'], 'artifact:igil_compiler/' + G['NAME'])
        self.assertEqual((i['mode'], i['owner'], i['flags']), ('0755', 'root:wheel', ['restricted']))


if __name__ == '__main__':
    unittest.main()
