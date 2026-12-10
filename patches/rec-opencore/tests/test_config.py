"""edits/config.json declares what tools/hao/src/stick.py changes in the installer's OpenCore config, no more, no less.
python3.14 -I -B -m unittest discover -s patches/rec-opencore/tests"""
import copy
import io
import json
from pathlib import Path
import plistlib
import sys
import tarfile
import tempfile
import unittest

PATCH = Path(__file__).resolve().parents[1]
TOP = PATCH.parents[1]
sys.path.insert(0, str(TOP / 'tools/hao/src'))
import stick   # noqa: E402

NV, REV, IAS = ('7C436110-AB2A-4BBB-A880-FE41995C9F82', '4D1FDA02-38C7-4A6A-9CC6-4BCCA8B30102',
                '4D1EDE05-38C7-4A6A-9CC6-4BCCA8B38C14')
EDITS = json.loads((PATCH / 'changes/config.json').read_text())['edits']
KERNEL = {'opencore.kernel-add': 'Kernel.Add', 'opencore.kernel-patch': 'Kernel.Patch'}


def config(generic=False):
    c = {'Misc': {'Security': {'DmgLoading': 'Signed', 'ScanPolicy': 0x10F0103, 'Vault': 'Optional'},
                  'Boot': {'LauncherOption': 'Full', 'HideAuxiliary': True, 'ShowPicker': False, 'Timeout': 0, 'PickerMode': 'External'},
                  'BlessOverride': [], 'Debug': {'Target': 3, 'AppleDebug': True}, 'Tools': [{'Path': 'OpenShell.efi', 'Enabled': True}]},
         'UEFI': {'Quirks': {'RequestBootVarRouting': True}, 'Output': {'InitialMode': 'Auto'},
                  'Drivers': [{'Path': 'OpenCanopy.efi', 'Enabled': True}, {'Path': 'ResetNvramEntry.efi', 'Enabled': True}]},
         'Kernel': {'Add': [{'BundlePath': 'Lilu.kext', 'Enabled': True}, {'BundlePath': 'AutoPkgInstaller.kext', 'Enabled': True}],
                    'Patch': [], 'Quirks': {'DisableLinkeditJettison': True}},
         'PlatformInfo': {'Generic': {'SystemProductName': 'X', 'SystemSerialNumber': '', 'MLB': '', 'SystemUUID': '', 'ROM': bytes(6)}},
         'NVRAM': {'Add': {NV: {'boot-args': 'keepsyms=1'}, REV: {'revpatch': 'sbvmm,f16c'},
                           IAS: {'IASInstallPhaseList': b'x', 'DefaultBackgroundColor': bytes(4)}},
                   'Delete': {IAS: ['IASInstallPhaseList', 'DefaultBackgroundColor']}}}
    if generic:
        c['Kernel']['Add'].insert(1, {'BundlePath': 'VirtualSMC.kext', 'Enabled': True})
    return c


def changed(a, b, at=''):
    """The dotted keys whose values differ (dictionaries followed, lists compared whole)."""
    if isinstance(a, dict) and isinstance(b, dict):
        return {k for key in set(a) | set(b) for k in changed(a.get(key), b.get(key), at + '.' + key if at else key)}
    return set() if a == b else {at}


def tar(path, members):
    with tarfile.open(path, 'w') as t:
        for name, data in members.items():
            info = tarfile.TarInfo(name)
            info.size = len(data)
            t.addfile(info, io.BytesIO(data))
    return path


class Declared(unittest.TestCase):
    def stick(self, c, assets=True):
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            esp = tar(d / 'esp.tar', {'EFI/OC/OpenCore.efi': b'MZ', 'EFI/OC/config.plist': plistlib.dumps(c),
                                      'System/Library/CoreServices/boot.efi': b'boot'})
            boot = tar(d / 'boot.tar', {'HaoLoading.efi': b'MZ', 'hao.icns': b'icns'}) if assets else None
            (d / 'kexts/files/EFI/OC/Kexts').mkdir(parents=True)
            entry = dict(id='x', BundlePath='X.kext', ExecutablePath='', PlistPath='Contents/Info.plist')
            return stick.opencore_files(esp, d / 'out', boot_assets=boot, kexts=(d / 'kexts', [entry]))

    def test_every_change_is_declared_and_every_declaration_happens(self):
        declared = {k for e in EDITS for k in e['args'].get('keys', [KERNEL.get(e['op'])])}
        under = lambda key, keys: any(key == k or key.startswith(k + '.') for k in keys)
        seen = set()
        for generic in (False, True):
            for assets in (False, True):
                before = config(generic)
                seen |= changed(before, self.stick(copy.deepcopy(before), assets))
        self.assertEqual({k for k in seen if not under(k, declared)}, set())
        self.assertEqual({d for d in declared if not any(under(k, [d]) for k in seen)}, set())

    def test_the_declared_values_are_the_ones_written(self):
        out = self.stick(config())
        for e in EDITS:
            for key in e['args'].get('keys', []) if 'value' in e['args'] else []:
                node = out
                for part in key.split('.'):
                    node = node[part]
                self.assertEqual(node, e['args']['value'], e['id'])
        (patch,) = [e['args'] for e in EDITS if e['op'] == 'opencore.kernel-patch']
        self.assertEqual([(p['Comment'], p['Identifier']) for p in out['Kernel']['Patch']], [(patch['comment'], patch['identifier'])])
        self.assertFalse(next(k for k in out['Kernel']['Add'] if k['BundlePath'] == 'AutoPkgInstaller.kext')['Enabled'])

    def test_no_kernel_patch_outside_the_recoverys_kernel(self):
        self.assertEqual([(p['MinKernel'], p['MaxKernel']) for p in self.stick(config())['Kernel']['Patch']], [('25.0.0', '25.99.99')])


if __name__ == '__main__':
    unittest.main()
