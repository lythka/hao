"""Exercise captured converter behavior and the component artifact recipe."""
import json
import runpy
from pathlib import Path
import subprocess
import tempfile
import unittest

HERE = Path(__file__).resolve().parents[1]
DRIVER = runpy.run_path(str(HERE.parents[2] / 'release' / 'build' / 'build'))


class module:
    digest = staticmethod(DRIVER['sha256'])

    @staticmethod
    def build(artifact):
        if artifact.exists():
            raise FileExistsError(artifact)
        DRIVER['build']('display-state', DRIVER['table']()['display-state'], artifact, {})


class PackageTests(unittest.TestCase):
    def test_converter_and_signed_package(self):
        with tempfile.TemporaryDirectory() as scratch:
            root = Path(scratch)
            converter = root / 'test_convert'
            subprocess.run(['xcrun', 'clang', '-arch', 'x86_64',
                            '-mmacosx-version-min=26.0', '-O1', '-Wall',
                            '-o', str(converter), 'tests/test_convert.c', 'src/dss_convert.c'],
                           cwd=HERE, check=True)
            subprocess.run(['codesign', '-s', '-', '-f', str(converter)], check=True)
            result = subprocess.check_output([str(converter)], text=True)
            self.assertIn('PASS: 0 failures', result)
            self.assertEqual(result.count('ok   '), 14)
            gate = root / 'test_gate'
            subprocess.run(['xcrun', 'clang', '-arch', 'x86_64', '-mmacosx-version-min=26.0', '-O1',
                            '-Wall', '-Wextra', '-Werror', '-o', str(gate), 'tests/test_gate.c',
                            'src/dss_convert.c'], cwd=HERE, check=True)
            subprocess.run(['codesign', '-s', '-', '-f', str(gate)], check=True)
            self.assertIn('PASS: build table and gate', subprocess.check_output([str(gate)], text=True))
            artifact = root / 'artifact'
            module.build(artifact)
            record = json.loads((artifact / 'build.json').read_text())
            dylib = artifact / 'dss_shim.dylib'
            self.assertEqual(record['outputs']['dss_shim.dylib'], module.digest(dylib))
            subprocess.run(['codesign', '--verify', str(dylib)], check=True)
            self.assertEqual(subprocess.check_output(['lipo', '-archs', str(dylib)],
                                                    text=True).strip(), 'x86_64')
            self.assertTrue(all((HERE.parents[2] / p).is_file() for p in record['sources']))
            loader = root / 'test_load'
            subprocess.run(['xcrun', 'clang', '-arch', 'x86_64',
                            '-mmacosx-version-min=26.0', '-o', str(loader),
                            'tests/test_load.c'], cwd=HERE, check=True)
            subprocess.run(['codesign', '-s', '-', '-f', str(loader)], check=True)
            self.assertIn('PASS: dlopen ok', subprocess.check_output(
                [str(loader), str(dylib)], text=True))
            # An existing destination is a distinct artifact, never updated in place.
            with self.assertRaises(FileExistsError):
                module.build(artifact)


if __name__ == '__main__':
    unittest.main()
