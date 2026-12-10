"""dev-capture: apply.sh makes only the ESP edit, patch.json declares the rest for the overlays, and the logging
profile persists com.hao's Info lines.
python3.14 -I -B -m unittest discover -s patches/dev-capture/tests"""
import json
import os
import plistlib
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

PATCH = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(PATCH.parents[1] / 'pipeline'))
import patches   # noqa: E402

PJ = json.loads((PATCH / 'patch.json').read_text())


APPLE = '7C436110-AB2A-4BBB-A880-FE41995C9F82'
SPEC = json.loads((PATCH / 'changes/config.json').read_text())
OPENCORE_ARGS = 'keepsyms=1 -lilubetaall ipc_control_port_options=0 amfi_get_out_of_my_way=1 amfi_force_policy=8 auxKCAtBoot=false'


def opencore_config():
    """The NVRAM keys hao-opencore leaves: its boot-args and SIP 0x803."""
    return {'NVRAM': {'Add': {APPLE: {'boot-args': OPENCORE_ARGS, 'csr-active-config': (0x803).to_bytes(4, 'little')}}}}


class Recipe(unittest.TestCase):
    def test_declared_boot_args_are_hao_opencores(self):
        opencore = json.loads((PATCH.parent / 'hao-opencore/changes/config.json').read_text())
        declared = [e['args']['value'] for e in opencore['edits'] if e.get('args', {}).get('key', [None])[-1:] == ['boot-args']]
        self.assertEqual(declared, [OPENCORE_ARGS])
        self.assertEqual(SPEC['edits'][0]['args']['value'], OPENCORE_ARGS)   # r5: no hao_crash=1

    def test_profile_persists_info_only(self):
        opts = plistlib.loads((PATCH / 'src/com.hao.plist').read_bytes())['DEFAULT-OPTIONS']
        self.assertEqual(opts, {'Level': {'Enable': 'Info', 'Persist': 'Info'}})   # 27 ignores Enable-Private-Data

    def test_dev_pack_only(self):
        self.assertEqual((PJ['pack'], PJ['status']), ('dev', 'dev'))

    def test_apply_sets_sip_0x4_only(self):
        # the target step: the ESP's OpenCore config.plist gets SIP bit 0x4; nothing on the Data volume
        with tempfile.TemporaryDirectory() as d:
            esp = Path(d) / 'esp/EFI/OC'
            esp.mkdir(parents=True)
            (esp / 'config.plist').write_bytes(plistlib.dumps(opencore_config()))
            env = dict(os.environ, DATA=str(Path(d) / 'data'), ESP=str(Path(d) / 'esp'), OCLP_PYTHON=sys.executable)
            subprocess.run(['/bin/sh', '-eu', str(PATCH / 'apply.sh')], env=env, check=True, capture_output=True)
            nvram = plistlib.loads((esp / 'config.plist').read_bytes())['NVRAM']['Add'][APPLE]
            self.assertEqual(nvram['boot-args'], SPEC['edits'][0]['args']['value'])   # script and declaration agree
            self.assertEqual(int.from_bytes(nvram['csr-active-config'], 'little'), 0x807)
            self.assertEqual(sorted(os.listdir(d)), ['esp'])

    def test_target_step_is_the_esp_edit(self):
        step = PJ['target_step']
        self.assertNotIn('whole', step)
        self.assertEqual((step['script'], step['reads'], step['writes']), ('apply.sh', [], ['EFI/OC/config.plist']))
        self.assertEqual(patches.target_step_problems(str(PATCH), PJ), [])

    def test_the_rest_is_declared_for_the_overlays(self):
        self.assertEqual(patches.file_problems(str(PATCH), PJ), [])
        want = {'Library/Preferences/Logging/Subsystems/com.hao.plist': ('src/com.hao.plist', '0644'),
                'private/var/db/hao-capture': (None, '0755'),
                'usr/local/libexec/hao-capture/hao-capture': ('row:hao_capture_job', '0755'),
                'usr/local/libexec/hao-capture/inventory.sh': ('row:hao_capture_inventory', '0755'),
                'Library/LaunchDaemons/local.hao.capture.plist': ('row:hao_capture_plist', '0644')}
        declared = {f['path']: f for f in PJ['files'] if 'changes' not in f and 'edits' not in f}
        self.assertEqual(set(declared), set(want))
        for path, (source, mode) in want.items():
            o = declared[path]['origin']
            self.assertEqual(o['kind'], 'hao', path)
            self.assertEqual(declared[path]['install'], {'mode': mode, 'owner': 'root:wheel'}, path)
            if source is None:
                self.assertIs(o.get('folder'), True, path)
            elif source.startswith('row:'):
                self.assertEqual(o['row'], source[4:], path)
            else:
                self.assertEqual(o['file'], source, path)
                self.assertTrue((PATCH / source).is_file(), source)
        self.assertEqual({o['origin']['row'] for o in declared.values() if 'row' in o['origin']}, set(PJ['inputs']))
        self.assertEqual([f['changes'] for f in PJ['files'] if 'changes' in f], ['changes/config.json'])

if __name__ == '__main__':
    unittest.main()
