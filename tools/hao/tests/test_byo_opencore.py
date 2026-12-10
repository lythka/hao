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
# targets hao composes go to a temporary folder, never the checkout's pipeline/composed (as test_cli does)
_COMPOSED = tempfile.TemporaryDirectory(prefix='hao-composed-test-')
__import__('os').environ['HAO_COMPOSED'] = _COMPOSED.name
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


def efi_folder(d):
    oc = Path(d) / 'EFI' / 'OC'
    oc.mkdir(parents=True)
    (oc / 'config.plist').write_bytes(plistlib.dumps(hackintosh()))
    return Path(d) / 'EFI'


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
        spec = json.loads((TOP / 'patches/hao-opencore/changes/config.json').read_text())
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

    def test_create_installer_shows_the_merge_and_takes_the_folder(self):
        with tempfile.TemporaryDirectory() as d:
            efi = self.efi(d)
            out = io.StringIO()
            c = CON.Console('edits', out=out)
            a = argparse.Namespace(opencore=str(efi), dry_run=True)
            INST.own_opencore(a, c)
            text = out.getvalue()
            self.assertIn('Kept as yours: ACPI', text)
            self.assertIn('CryptexFixup.kext', text)
            self.assertIn('+++ merged/config.plist', text)
            # the folder is the image's ESP base from here on, never the stick's ESP file (--opencore ESP.tar)
            self.assertEqual((a.opencore_folder, a.opencore), (str(efi.resolve()), None))


class OwnTarget(unittest.TestCase):
    """A machine with its own OpenCore: blank plus that OpenCore (build-efi base user) and pack user-opencore."""

    def setUp(self):
        import runpy
        self.P = runpy.run_path(str(TOP / 'pipeline' / 'patches.py'))
        self.tmp = tempfile.TemporaryDirectory()
        self.efi = efi_folder(self.tmp.name)

    def tearDown(self):
        self.tmp.cleanup()

    def test_composed_from_its_smbios_on_blank(self):
        import compose as C
        r = C.compose_own(self.efi)
        self.assertEqual((r['name'], r['support'], r['base'], r['profile_packs']),
                         ('own-imac19-1', 'own', 'blank', ['user-opencore']))
        self.assertEqual(r['target']['efi_build'], {'base': 'user', 'folder': str(self.efi.resolve())})
        self.assertEqual(self.P['target_problems'](r['target']), [])
        with tempfile.TemporaryDirectory() as d:
            path = C.materialize(r, d)
            asm = json.loads(path.read_text())
            prof = path.parent / json.loads(path.read_text())['patch_set']
            blank = self.P['generate'](str(TOP / 'pipeline/profiles/blank.json'))
            got = self.P['generate'](str(prof.resolve()))
            self.assertEqual([n for n in got if n != 'opencore-user'], blank)
            self.assertEqual(got.index('opencore-user'), got.index('hao-opencore') + 1)
            self.assertNotIn('hardware', asm['inputs'])

    def test_a_cpu_without_the_minimum_is_refused(self):
        import compose as C
        r = C.compose_own(self.efi, detected={'model': 'iMac19,1', 'cpu_features': ['SSE3', 'SSSE3']})
        self.assertEqual(r['support'], 'unsupported')

    def test_the_installer_for_it_and_its_install(self):
        import builder as BUILD
        a = argparse.Namespace(model=None, profile=None, assembly=None, dry_run=True, unproven=True,
                               opencore_folder=str(self.efi))
        p = BUILD.mac(a)
        self.assertEqual((p['model'], p['target'], p['packs']), ('iMac19,1', 'own-imac19-1', ['base', 'user-opencore']))
        on = argparse.Namespace(model=None, profile=None, assembly=a.assembly, dry_run=True, unproven=True)
        on.profile_data = {'model': 'iMac19,1', 'target': None, 'notes': [], 'packs': [], 'firmware_vendor': 'AMI'}
        self.assertEqual(BUILD.mac(on)['target'], 'own-imac19-1')
        other = argparse.Namespace(model=None, profile=None, assembly=a.assembly, dry_run=True, unproven=True)
        other.profile_data = {'model': 'iMac20,1', 'target': None, 'notes': [], 'packs': [], 'firmware_vendor': 'AMI'}
        with self.assertRaises(Stopped) as x:
            BUILD.mac(other)
        self.assertIn('made for iMac19,1', x.exception.what)


class BuildEfiUser(unittest.TestCase):
    """pipeline/stages/build-efi.py base user on a fixture EFI folder, OCLP payloads and OpenCore release."""

    def test_their_folder_with_the_merge_and_the_kexts_they_lack(self):
        import runpy
        import zipfile
        B = runpy.run_path(str(TOP / 'pipeline/stages/build-efi.py'))
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            efi = efi_folder(d / 'user')
            (efi / 'BOOT').mkdir()
            (efi / 'BOOT' / 'BOOTx64.efi').write_bytes(b'old boot')
            (efi / 'OC' / 'OpenCore.efi').write_bytes(b'old core')
            (efi / 'OC' / 'Kexts' / 'Lilu.kext').mkdir(parents=True)          # theirs, kept
            (efi / 'OC' / 'Kexts' / 'Lilu.kext' / 'mine').write_bytes(b'their Lilu')
            source = d / 'oclp' / 'payloads/Kexts/Acidanthera'
            source.mkdir(parents=True)
            for name in ('Lilu', 'CryptexFixup', 'AMFIPass'):
                with zipfile.ZipFile(source / ('%s-v1.0.0-RELEASE.zip' % name), 'w') as z:
                    z.writestr('%s.kext/Contents/MacOS/%s' % (name, name), name.encode())
                    z.writestr('dSYM/%s.kext.dSYM/x' % name, b'debug')
            release = d / 'OpenCore-1.0.5-RELEASE.zip'
            with zipfile.ZipFile(release, 'w') as z:
                z.writestr('X64/EFI/BOOT/BOOTx64.efi', b'new boot')
                z.writestr('X64/EFI/OC/OpenCore.efi', b'new core')
            target = d / 'targets' / 'own-imac19-1.json'
            target.parent.mkdir()
            target.write_text(json.dumps({'model': 'iMac19,1', 'efi_build': {'base': 'user', 'folder': str(efi)},
                                          'facts': {'cpu': {'flags': ['avx2']}}}))
            out = d / 'esp'
            record = B['build'](str(d / 'oclp'), None, target, 'rev', release, out)
            self.assertEqual((out / 'EFI/OC/OpenCore.efi').read_bytes(), b'new core')
            self.assertEqual(sorted(record['kexts_added']), ['AMFIPass.kext', 'CryptexFixup.kext'])  # theirs: Lilu
            self.assertFalse((out / 'EFI/OC/Kexts/dSYM').exists())
            self.assertEqual((out / 'EFI/OC/Kexts/Lilu.kext/mine').read_bytes(), b'their Lilu')
            merged = plistlib.loads((out / 'EFI/OC/config.plist').read_bytes())
            mine = plistlib.loads((out / 'EFI/OC/config-yours.plist').read_bytes())
            self.assertEqual(mine, hackintosh())
            for k in ('ACPI', 'Booter', 'DeviceProperties', 'PlatformInfo', 'UEFI'):
                self.assertEqual(merged[k], hackintosh()[k], k)
            self.assertIn('-crypt_force_avx', merged['NVRAM']['Add'][GUID]['boot-args'])
            with self.assertRaises(ValueError):
                B['base_of']({'efi_build': {'base': 'user'}}, 'x')        # no folder


if __name__ == '__main__':
    unittest.main()
