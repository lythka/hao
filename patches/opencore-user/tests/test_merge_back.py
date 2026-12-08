"""src/merge_back.py: a user's own OpenCore keeps its boot arguments and protected sections after hao-opencore.
python3.14 -I -B -m unittest discover -s patches/opencore-user/tests"""
import copy
import json
from pathlib import Path
import plistlib
import runpy
import subprocess
import sys
import tempfile
import unittest

PATCH = Path(__file__).resolve().parents[1]
TOP = PATCH.parents[1]
M = runpy.run_path(str(PATCH / 'src/merge_back.py'))
GUID = M['GUID']


def yours():
    return {'ACPI': {'Add': [{'Path': 'SSDT-PLUG.aml', 'Enabled': True}]}, 'Booter': {'Quirks': {'SetupVirtualMap': True}},
            'DeviceProperties': {'Add': {'PciRoot(0x0)/Pci(0x2,0x0)': {'AAPL,ig-platform-id': b'\x00\x00\x9b\x3e'}}},
            'PlatformInfo': {'Generic': {'SystemProductName': 'iMac20,1'}}, 'UEFI': {'Quirks': {}},
            'Kernel': {'Add': [], 'Block': [], 'Emulate': {}, 'Force': [], 'Quirks': {}},
            'Misc': {'Security': {}},
            'NVRAM': {'Add': {GUID: {'boot-args': 'alcid=1 agdpmod=pikera keepsyms=0'}},
                      'Delete': {GUID: ['prev-lang:kbd']}}}


def after_hao(c):
    """What hao-opencore leaves: its own boot-args and Delete list, set whole."""
    c = copy.deepcopy(c)
    c['NVRAM']['Add'][GUID]['boot-args'] = 'keepsyms=1 -lilubetaall amfi_get_out_of_my_way=1'
    c['NVRAM']['Delete'][GUID] = ['boot-args', 'csr-active-config']
    return c


class MergeBack(unittest.TestCase):
    def test_their_arguments_first_and_theirs_win(self):
        out = M['merge_back'](after_hao(yours()), yours())
        self.assertEqual(out['NVRAM']['Add'][GUID]['boot-args'],
                         'alcid=1 agdpmod=pikera keepsyms=0 -lilubetaall amfi_get_out_of_my_way=1 -crypt_force_avx')
        self.assertEqual(out['NVRAM']['Delete'][GUID], ['boot-args', 'csr-active-config', 'prev-lang:kbd'])

    def test_cryptexfixup_forced_once(self):
        """Surface Book 1 (Skylake, 12-03): without -crypt_force_avx every boot restarted on the root hash."""
        mine = yours()
        mine['NVRAM']['Add'][GUID]['boot-args'] += ' -crypt_force_avx'
        out = M['merge_back'](after_hao(mine), mine)
        self.assertEqual(out['NVRAM']['Add'][GUID]['boot-args'].split().count('-crypt_force_avx'), 1)

    def test_the_avx2_argument_is_the_merge_rules(self):
        rules = json.loads((TOP / 'tools/hao/data/opencore-merge.json').read_text())
        self.assertEqual(M['AVX2_ARG'], rules['boot_args_avx2']['arg'])

    def test_a_changed_protected_section_is_refused(self):
        c = after_hao(yours())
        c['PlatformInfo']['Generic']['SystemProductName'] = 'MacBookPro9,2'
        with self.assertRaises(ValueError) as x:
            M['merge_back'](c, yours())
        self.assertIn('PlatformInfo', str(x.exception))

    def test_the_protected_list_is_the_merge_rules(self):
        rules = json.loads((TOP / 'tools/hao/data/opencore-merge.json').read_text())
        self.assertEqual(list(M['PROTECTED']), rules['protected'])

    def test_the_script_writes_the_config(self):
        with tempfile.TemporaryDirectory() as d:
            config, mine = Path(d) / 'config.plist', Path(d) / 'config-yours.plist'
            config.write_bytes(plistlib.dumps(after_hao(yours())))
            mine.write_bytes(plistlib.dumps(yours()))
            r = subprocess.run([sys.executable, '-I', str(PATCH / 'src/merge_back.py'), str(config), str(mine)],
                               capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stderr)
            self.assertTrue(plistlib.loads(config.read_bytes())['NVRAM']['Add'][GUID]['boot-args'].startswith('alcid=1'))


if __name__ == '__main__':
    unittest.main()
