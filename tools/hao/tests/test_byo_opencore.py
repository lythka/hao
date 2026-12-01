"""src/byo_opencore.py: a user's own OpenCore with only what macOS 27 needs merged in (create-installer --opencore)."""
import argparse
import io
import json
from pathlib import Path
import plistlib
import sys
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
TOP = HERE.parents[2]
sys.path.insert(0, str(HERE.parent / 'src'))
import byo_opencore as BYO  # noqa: E402
import console_ui as CON  # noqa: E402
from console import Stopped  # noqa: E402
import installer as INST  # noqa: E402

GUID = BYO.BOOT_GUID


def kext(name):
    return {'Arch': 'Any', 'BundlePath': name, 'Comment': '', 'Enabled': True,
            'ExecutablePath': 'Contents/MacOS/' + name[:-5], 'MaxKernel': '', 'MinKernel': '',
            'PlistPath': 'Contents/Info.plist'}


def hackintosh():
    """A PC's OpenCore config, as a Dortania guide would make it: SSDTs, device properties, SMBIOS iMac19,1."""
    return {
        'ACPI': {'Add': [{'Path': 'SSDT-PLUG.aml', 'Enabled': True}, {'Path': 'SSDT-EC-USBX.aml', 'Enabled': True}],
                 'Patch': [{'Comment': 'GPRW to XPRW', 'Find': b'GPRW', 'Replace': b'XPRW'}],
                 'Quirks': {'ResetLogoStatus': True}},
        'Booter': {'Quirks': {'DevirtualiseMmio': True, 'RebuildAppleMemoryMap': True, 'SyncRuntimePermissions': True}},
        'DeviceProperties': {'Add': {'PciRoot(0x0)/Pci(0x2,0x0)': {'AAPL,ig-platform-id': b'\x07\x00\x9b\x3e'}}},
        'Kernel': {'Add': [kext('Lilu.kext'), kext('VirtualSMC.kext'), kext('WhateverGreen.kext'),
                           kext('AppleALC.kext'), kext('IntelMausi.kext')],
                   'Block': [], 'Emulate': {'Cpuid1Data': b'', 'Cpuid1Mask': b''}, 'Force': [], 'Patch': [],
                   'Quirks': {'AppleXcpmCfgLock': True, 'DisableLinkeditJettison': False, 'PanicNoKextDump': True}},
        'Misc': {'Security': {'SecureBootModel': 'Default', 'Vault': 'Optional'}, 'Debug': {'Target': 3}},
        'NVRAM': {'Add': {GUID: {'boot-args': '-v keepsyms=1 alcid=1', 'csr-active-config': b'\x00\x00\x00\x00',
                                 'prev-lang:kbd': b'en-US:0'}},
                  'Delete': {GUID: ['boot-args']}},
        'PlatformInfo': {'Generic': {'SystemProductName': 'iMac19,1', 'SystemSerialNumber': 'W00000000001',
                                     'MLB': 'M0000000000000001', 'ROM': b'\x11\x22\x33\x44\x55\x66'}},
        'UEFI': {'Drivers': [{'Path': 'OpenRuntime.efi'}, {'Path': 'HfsPlus.efi'}], 'Quirks': {'ReleaseUsbOwnership': True}},
    }


class Merge(unittest.TestCase):
    def test_protected_sections_are_untouched(self):
        user = hackintosh()
        merged, _, _ = BYO.merge(user, cpu_avx2=True)
        for key in ('ACPI', 'Booter', 'DeviceProperties', 'PlatformInfo', 'UEFI'):
            self.assertEqual(plistlib.dumps(merged[key]), plistlib.dumps(user[key]), key)
        for key in ('Block', 'Emulate', 'Force'):
            self.assertEqual(merged['Kernel'][key], user['Kernel'][key], key)
        self.assertEqual(user, hackintosh())                # the user's parsed config is not changed in place

    def test_kexts(self):
        merged, changes, later = BYO.merge(hackintosh())
        names = [e['BundlePath'] for e in merged['Kernel']['Add']]
        self.assertEqual(names, ['Lilu.kext', 'AMFIPass.kext', 'CryptexFixup.kext', 'VirtualSMC.kext',
                                 'WhateverGreen.kext', 'AppleALC.kext', 'IntelMausi.kext'])
        self.assertIn('= Kernel.Add Lilu.kext: yours is kept', changes)
        self.assertTrue(any(x.startswith('Kernel.Add IntelCommpage.kext') for x in later))
        self.assertTrue(any(x.startswith('Kernel.Add HaoExec.kext') for x in later))
        self.assertEqual(sum(x.startswith('Kernel.Patch') for x in later), 5)
        self.assertNotIn('IntelCommpage.kext', names)       # bound at install, not written now

    def test_no_lilu_gets_lilu_first(self):
        user = hackintosh()
        user['Kernel']['Add'] = [kext('VirtualSMC.kext')]
        names = [e['BundlePath'] for e in BYO.merge(user)[0]['Kernel']['Add']]
        self.assertEqual(names[:1], ['VirtualSMC.kext'])
        self.assertEqual(names.index('CryptexFixup.kext'), names.index('Lilu.kext') + 2)

    def test_boot_args_are_added_never_removed(self):
        merged, changes, _ = BYO.merge(hackintosh(), cpu_avx2=True)
        args = merged['NVRAM']['Add'][GUID]['boot-args'].split()
        self.assertEqual(args[:3], ['-v', 'keepsyms=1', 'alcid=1'])
        hao, _ = BYO.hao_boot_args()
        for a in hao:
            if a != 'keepsyms=1':
                self.assertIn(a, args)
        self.assertIn('-crypt_force_avx', args)
        self.assertEqual(args.count('keepsyms=1'), 1)
        self.assertIn('-lilubetaall', args)

    def test_hao_boot_args_are_hao_opencores(self):
        spec = json.loads((TOP / 'patches/hao-opencore/edits/config.json').read_text())
        value = next(e['args']['value'] for e in spec['edits'] if e['id'] == 'boot-args')
        self.assertEqual(BYO.hao_boot_args()[0], value.split())

    def test_user_value_of_a_hao_argument_is_kept(self):
        user = hackintosh()
        user['NVRAM']['Add'][GUID]['boot-args'] = 'amfi_get_out_of_my_way=0x1'
        merged, changes, _ = BYO.merge(user)
        args = merged['NVRAM']['Add'][GUID]['boot-args'].split()
        self.assertIn('amfi_get_out_of_my_way=0x1', args)
        self.assertNotIn('amfi_get_out_of_my_way=1', args)
        self.assertTrue(any(c.startswith('= boot-args amfi_get_out_of_my_way') for c in changes))

    def test_sip_security_quirk(self):
        merged, changes, _ = BYO.merge(hackintosh())
        nv = merged['NVRAM']['Add'][GUID]
        self.assertEqual(nv['csr-active-config'], (0x803).to_bytes(4, 'little'))
        self.assertEqual(merged['Misc']['Security']['SecureBootModel'], 'Disabled')
        self.assertTrue(merged['Kernel']['Quirks']['DisableLinkeditJettison'])
        self.assertTrue(merged['Kernel']['Quirks']['AppleXcpmCfgLock'])      # theirs, untouched
        self.assertEqual(merged['NVRAM']['Delete'][GUID], ['boot-args', 'csr-active-config'])
        self.assertEqual(nv['prev-lang:kbd'], b'en-US:0')

    def test_wider_sip_is_kept(self):
        user = hackintosh()
        user['NVRAM']['Add'][GUID]['csr-active-config'] = (0xFEF).to_bytes(4, 'little')
        merged, changes, _ = BYO.merge(user)
        self.assertEqual(merged['NVRAM']['Add'][GUID]['csr-active-config'], (0xFEF).to_bytes(4, 'little'))
        self.assertFalse(any(c.startswith('~ csr-active-config') for c in changes))

    def test_merging_twice_changes_nothing(self):
        once, _, _ = BYO.merge(hackintosh(), cpu_avx2=True)
        twice, changes, _ = BYO.merge(once, cpu_avx2=True)
        self.assertEqual(plistlib.dumps(twice), plistlib.dumps(once))
        self.assertFalse([c for c in changes if c[0] in '+~'])

    def test_not_opencore(self):
        with self.assertRaises(BYO.MergeError):
            BYO.merge({'Foo': 1})

    def test_guard_refuses_a_rule_that_touches_a_protected_section(self):
        r = BYO.rules()
        r['protected'] = r['protected'] + ['Kernel.Quirks']
        with self.assertRaises(BYO.MergeError):
            BYO.merge(hackintosh(), r=r)


class Plan(unittest.TestCase):
    def efi(self, d):
        oc = Path(d) / 'EFI' / 'OC'
        oc.mkdir(parents=True)
        (oc / 'config.plist').write_bytes(plistlib.dumps(hackintosh()))
        return Path(d) / 'EFI'

    def test_plan_and_diff(self):
        with tempfile.TemporaryDirectory() as d:
            efi = self.efi(d)
            before = (efi / 'OC' / 'config.plist').read_bytes()
            p = BYO.plan(efi)
            self.assertEqual((efi / 'OC' / 'config.plist').read_bytes(), before)     # read only
            self.assertTrue(any(line.startswith('+') and 'CryptexFixup' in line for line in p['diff']))
            self.assertFalse(any(line.startswith(('+', '-')) and 'iMac19,1' in line for line in p['diff']))
            self.assertEqual(BYO.plan(Path(d))['config'], p['config'])               # the ESP root works too

    def test_no_config(self):
        with tempfile.TemporaryDirectory() as d, self.assertRaises(BYO.MergeError):
            BYO.plan(d)

    def test_create_installer_dry_run_and_refusal(self):
        with tempfile.TemporaryDirectory() as d:
            efi = self.efi(d)
            out = io.StringIO()
            c = CON.Console('edits', out=out)
            self.assertEqual(INST.own_opencore(argparse.Namespace(opencore=str(efi), dry_run=True), c), 0)
            text = out.getvalue()
            self.assertIn('Kept as yours: ACPI', text)
            self.assertIn('CryptexFixup.kext', text)
            self.assertIn('+++ merged/config.plist', text)
            with self.assertRaises(Stopped) as x:
                INST.own_opencore(argparse.Namespace(opencore=str(efi), dry_run=False), CON.Console('quiet', out=io.StringIO()))
            self.assertEqual(x.exception.code, 5)


if __name__ == '__main__':
    unittest.main()
