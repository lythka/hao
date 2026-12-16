"""metal-adapter: donors.py, the donor inventory (bundles' present and missing executables, located in a dyld cache).
python3.14 -B -m unittest discover -s metal/adapter/tests

Without Apple binaries: the .map parser, the cache-file count, the error split and the inventory of a bundle tree
written here. With the store (~/hao-store, or METAL_ADAPTER_STORE): Tahoe 25G342's extension donors and its x86_64h
cache map: the Kaby Lake and Ice Lake MTL and GL executables are missing from the bundles and are in the cache's .03
file. With METAL_ADAPTER_TAHOE_CACHE (25G342's System/Library/dyld, from its x86_64 system cryptex): their LC_UUIDs."""
import os
from pathlib import Path
import plistlib
import runpy
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
DONORS = runpy.run_path(str(HERE.parent / 'donors.py'))
STORE = Path(os.environ.get('METAL_ADAPTER_STORE') or Path.home() / 'hao-store')
EXT = STORE / 'mac27/artifacts/di-extensions-donors-25G342-20261110/payload/extensions/System/Library/Extensions'
MAP = STORE / 'mac27/inputs/25G342/os-cryptex-x86_64h/dyld_shared_cache_x86_64h.map'
CACHE = os.environ.get('METAL_ADAPTER_TAHOE_CACHE')

MAP_TEXT = """mapping  EX  620MB 0x7FF800000000 -> 0x7FF826C2C000
mapping  RW   53MB 0x7FF840000000 -> 0x7FF843520000
mapping  RO  153MB 0x7FF880000000 -> 0x7FF8899FC000
mapping  EX  513MB 0x7FF900000000 -> 0x7FF92012C000
mapping  RW   51MB 0x7FF940000000 -> 0x7FF94331C000


/usr/lib/libA.dylib
	          __TEXT 0x7FF800001000 -> 0x7FF800002000
	      __LINKEDIT 0x7FF880000000 -> 0x7FF8899FC000

/System/Library/Extensions/X.bundle/Contents/MacOS/X
	          __TEXT 0x7FF900010000 -> 0x7FF900020000
	          __DATA 0x7FF940000000 -> 0x7FF940001000
"""

# 25G342 x86_64h cache (UUID 5a3da575f02e33dc9b14f663050011e6): the images the bundles lack, with their LC_UUIDs
MISSING_25G342 = {
    'AppleIntelKBLGraphicsMTLDriver.bundle': 'C3E90EC8-4EA0-3D6F-A7AE-CB87D5AE2BFC',
    'AppleIntelKBLGraphicsGLDriver.bundle': '30694488-51F1-315E-9B6A-6187FDD7A98E',
    'AppleIntelICLGraphicsMTLDriver.bundle': '298157D9-63D0-37A4-8ED0-985F44C0B242',
    'AppleIntelICLGraphicsGLDriver.bundle': 'EF7D9282-A9F8-3EAB-834D-28A1E749187F',
}


class Offline(unittest.TestCase):
    def test_map(self):
        mappings, images = DONORS['parse_map'](MAP_TEXT)
        self.assertEqual([m[3] for m in mappings], [0, 0, 0, 1, 1])
        self.assertEqual(images['/usr/lib/libA.dylib'][0], ('__TEXT', 0x7FF800001000, 0x7FF800002000))
        stem = 'dyld_shared_cache_x86_64h'
        self.assertEqual(DONORS['map_file'](mappings, 0x7FF800001000, stem), stem)
        self.assertEqual(DONORS['map_file'](mappings, 0x7FF900010000, stem), stem + '.01')
        self.assertIsNone(DONORS['map_file'](mappings, 0x1000, stem))

    def test_classify(self):
        got = DONORS['classify'](['instruction Ivy Bridge lacks: 7ffb08513cfc:  \tvpbroadcastq\t%xmm0, %ymm2',
                                  'instruction Ivy Bridge lacks: 7ffb08513d00:  \tshrxq\t%rax, %rbx, %rcx',
                                  'instruction Ivy Bridge lacks: 7ffb08513d10:  \tshrxq\t%rax, %rbx, %rcx',
                                  'GOT slot 0x1 used and not bound'])
        self.assertEqual(got['cpu'], 3)
        self.assertEqual(got['cpu_mnemonics'], {'shrxq': 2, 'vpbroadcastq': 1})
        self.assertEqual(got['other'], ['GOT slot 0x1 used and not bound'])

    def test_inventory_of_a_tree(self):
        with tempfile.TemporaryDirectory() as t:
            ext = Path(t, 'Extensions')
            for name, exe, present in (('X.bundle', 'X', False), ('Y.bundle', 'Y', True), ('Z.kext', None, False)):
                c = ext / name / 'Contents'
                (c / 'MacOS').mkdir(parents=True)
                (c / 'Info.plist').write_bytes(plistlib.dumps({'CFBundleExecutable': exe} if exe else {}))
                (c / 'MacOS' / 'libother.dylib').write_bytes(b'12345')
                if present:
                    (c / 'MacOS' / exe).write_bytes(b'1')
            (ext / 'unrelated.txt').write_text('')
            m = Path(t, 'dyld_shared_cache_x86_64h.map')
            m.write_text(MAP_TEXT)
            recs = {r['bundle']: r for r in DONORS['inventory'](ext, (), None, m)}
        self.assertEqual(sorted(recs), ['X.bundle', 'Y.bundle', 'Z.kext'])
        self.assertFalse(recs['X.bundle']['executable_present'])
        self.assertEqual(recs['X.bundle']['files']['Contents/MacOS/libother.dylib'], 5)
        self.assertEqual(recs['X.bundle']['in_map']['file'], 'dyld_shared_cache_x86_64h.01')
        self.assertTrue(recs['Y.bundle']['executable_present'])
        self.assertNotIn('in_map', recs['Y.bundle'])
        self.assertNotIn('executable_present', recs['Z.kext'])


@unittest.skipUnless(EXT.is_dir() and MAP.is_file(), f'no 25G342 extension donors or x86_64h map under {STORE}')
class Tahoe25G342(unittest.TestCase):
    def test_kbl_icl_executables_are_in_the_cache(self):
        recs = {r['bundle']: r for r in DONORS['inventory'](EXT, ('KBL', 'ICL'), None, MAP)}
        for b in MISSING_25G342:
            with self.subTest(bundle=b):
                self.assertFalse(recs[b]['executable_present'])
                self.assertIn('Contents/MacOS/libigdmd.dylib', recs[b]['files'])
                self.assertEqual(recs[b]['in_map']['file'], 'dyld_shared_cache_x86_64h.03')
        for b in ('AppleIntelKBLGraphicsVADriver.bundle', 'AppleIntelICLGraphicsVADriver.bundle',
                  'AppleIntelKBLGraphicsVAME.bundle', 'AppleIntelICLLPGraphicsVAME.bundle'):
            self.assertTrue(recs[b]['executable_present'], b)

    @unittest.skipUnless(CACHE, 'set METAL_ADAPTER_TAHOE_CACHE to 25G342\'s x86_64h System/Library/dyld')
    def test_uuids_in_the_cache(self):
        cache = DONORS['dsc']().Cache(CACHE, 'x86_64h')
        self.assertEqual(cache.uuid.hex(), '5a3da575f02e33dc9b14f663050011e6')
        recs = {r['bundle']: r for r in DONORS['inventory'](EXT, ('KBL', 'ICL'), cache, MAP)}
        for b, uuid in MISSING_25G342.items():
            self.assertEqual(recs[b]['in_cache']['uuid'], uuid, b)
            self.assertEqual(recs[b]['in_cache']['file'], recs[b]['in_map']['file'], b)


if __name__ == '__main__':
    unittest.main()
