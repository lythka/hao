"""on-mac: the user's Mac makes Metal27 of the row metal27_installed with Python and codesign only.

Without inputs: the UUID reader, the cache check, the release split of the row (published files plus the files made
on the Mac are every file the row's sha256 covers) and the builder kit carrying the producer and what it imports.
With METAL27_ROSETTA_CACHE=DIR[:DIR...] (pinned builds' x86_64 cache folders): on-mac makes both files into a copy of
the asset and they have the build's pinned hashes."""
import json
import os
from pathlib import Path
import runpy
import struct
import subprocess
import sys
import tempfile
import unittest
import uuid

HERE = Path(__file__).resolve().parents[1]
TOP = HERE.parents[1]
ON_MAC = runpy.run_path(str(HERE / 'on-mac'))
MAKE = ON_MAC['MAKE']
INPUTS = json.loads((HERE / 'inputs.json').read_text())
CLASSES = json.loads((TOP / 'release/release-classes.json').read_text())['rows']
TARGET = json.loads((TOP / 'release/build/targets.json').read_text())['targets']['metal27-installed']


def macho(u):
    cmd = struct.pack('<II', 0x1b, 24) + u.bytes
    return struct.pack('<IiiIIIII', 0xfeedfacf, 0x01000007, 3, 6, 1, len(cmd), 0, 0) + cmd


class Offline(unittest.TestCase):
    def test_uuid_as_dwarfdump_prints_it(self):
        u = uuid.UUID('0a0f6749-e0a1-537b-0d25-5de38a00d8e1')
        with tempfile.NamedTemporaryFile() as f:
            f.write(macho(u))
            f.flush()
            self.assertEqual(MAKE['macho_uuid'](f.name), '0A0F6749-E0A1-537B-0D25-5DE38A00D8E1')

    def test_refuses_a_folder_that_is_not_the_cache(self):
        with tempfile.TemporaryDirectory() as d:
            Path(d, 'dyld_shared_cache_x86_64').write_bytes(b'dyld_v1  x86_64\0' + bytes(0x58))
            with self.assertRaises(SystemExit):
                ON_MAC['metal'](Path(d) / 'row', d)

    def test_the_release_split_covers_the_row(self):
        entry = CLASSES['metal27_installed']
        self.assertEqual(entry['class'], 'ours')
        made = [m['path'] for m in entry['made_on_mac_files']]
        self.assertEqual(sorted(made), sorted(INPUTS['metal27']['installed']))
        self.assertEqual(sorted(entry['include'] + made), sorted(TARGET['outputs']))
        self.assertFalse(set(entry['include']) & set(made))
        self.assertTrue(all(m['from_row'] == 'golden_gate_userspace' for m in entry['made_on_mac_files']))

    def test_the_builder_kit_carries_the_producer(self):
        kit = runpy.run_path(str(TOP / 'release/builder-kit.py'))
        for f in ('metal/adapter/on-mac', 'metal/adapter/make.py', 'metal/adapter/inputs.json',
                  'metal/adapter/src/add_reexport.py', 'metal/shaders/metallib/lib/adhoc_sign.py',
                  *('release/host-tools/cache-dylib/' + n for n in INPUTS['cache_dylib']['files'])):
            self.assertTrue(kit['selected'](f), f)
            self.assertTrue((TOP / f).is_file(), f)


@unittest.skipUnless(os.environ.get('METAL27_ROSETTA_CACHE'), 'set METAL27_ROSETTA_CACHE to pinned x86_64 cache folders')
class FromTheCache(unittest.TestCase):
    def test_makes_the_pinned_files_without_developer_tools(self):
        for cache in os.environ['METAL27_ROSETTA_CACHE'].split(':'):
            build = ON_MAC['build_of'](cache)
            with self.subTest(build=build), tempfile.TemporaryDirectory() as d:
                row = Path(d) / 'row'
                row.mkdir()
                env = dict(os.environ, PATH='/usr/bin:/bin:/usr/sbin:/sbin', DEVELOPER_DIR=str(Path(d) / 'no-xcode'))
                r = subprocess.run([sys.executable, '-I', str(HERE / 'on-mac'), 'metal', str(row), '--cache', cache],
                                   env=env, capture_output=True, text=True)
                self.assertEqual(r.returncode, 0, r.stderr[-2000:])
                for p, want in MAKE['BUILDS'][build]['metal27']['installed'].items():
                    self.assertEqual(MAKE['sha'](row / p), want, p)
                    self.assertEqual((row / p).stat().st_mode & 0o777, 0o644, p)


if __name__ == '__main__':
    unittest.main()
