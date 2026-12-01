"""src/compose.py: targets composed from OCLP's model table and the packs it detects.

The MacBookPro9,2 is the golden target ("2012 remains our golden", owner 2026-12-01): composing it must give today's
mbp92 target and OCLP profile byte for byte, and the composed view of it (golden rule skipped) must select the same
OCLP patch sets, packs and image sets. Any drift fails here.
"""
import hashlib
import json
from pathlib import Path
import runpy
import sys
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
TOP = HERE.parents[2]
sys.path.insert(0, str(HERE.parent / 'src'))
sys.path.insert(0, str(HERE))
import compose as C  # noqa: E402
import detect as DETECT  # noqa: E402
from test_cli import FakeMac, LAPTOP_PCI, pci  # noqa: E402

P = runpy.run_path(str(TOP / 'pipeline' / 'patches.py'))
TARGET = TOP / 'pipeline' / 'targets' / 'mbp92.json'
OCLP = TOP / 'src' / 'host-tools' / 'oclp-hardware' / 'profiles' / 'mbp92.json'


def golden_profiles():
    """The profiles whose target is mbp92 (every release profile but generic)."""
    out = []
    for f in sorted((TOP / 'pipeline' / 'profiles').glob('*.json')):
        if json.loads(f.read_text()).get('target') == 'mbp92':
            out.append(f)
    return out


class Golden(unittest.TestCase):
    """The proven Mac never changes through composition."""

    def test_model_gives_reviewed_bytes(self):
        r = C.compose(model='MacBookPro9,2')
        self.assertEqual(r['support'], 'proven')
        self.assertEqual(r['name'], 'mbp92')
        self.assertEqual(r['target_bytes'], TARGET.read_bytes())
        self.assertEqual(r['profile_bytes'], OCLP.read_bytes())

    def test_laptop_detect_gives_reviewed_bytes(self):
        r = C.compose(detected=DETECT.profile(DETECT.facts(FakeMac())))
        self.assertEqual(r['support'], 'proven')
        self.assertEqual(r['target_bytes'], TARGET.read_bytes())
        self.assertEqual(sorted(r['packs']), sorted(P['detect_packs'](str(TARGET))))

    def test_written_files_are_the_reviewed_files(self):
        with tempfile.TemporaryDirectory() as d:
            t, o = C.write(C.compose(model='MacBookPro9,2'), d)
            self.assertEqual(hashlib.sha256(t.read_bytes()).digest(), hashlib.sha256(TARGET.read_bytes()).digest())
            self.assertEqual(o.read_bytes(), OCLP.read_bytes())

    def test_composed_view_agrees_with_golden(self):
        """Without the golden rule the 9,2 composes from OCLP's table alone; it must select exactly what the reviewed
        target does: OCLP's patch sets in order (with their file operations), board id, GPU family, EFI settings,
        packs, and every mbp92 profile's generated set."""
        r = C.compose(model='MacBookPro9,2', golden=False)
        golden_t, golden_o = json.loads(TARGET.read_text()), json.loads(OCLP.read_text())
        self.assertEqual(r['support'], 'composed')
        self.assertEqual(r['deferred'], [])
        self.assertEqual(r['oclp_profile']['patchset_order'], golden_o['patchset_order'])
        self.assertEqual(r['oclp_profile']['patches'], golden_o['patches'])
        self.assertEqual(r['target']['board_id'], golden_t['board_id'])
        self.assertEqual(r['target']['facts']['gpu'], golden_t['facts']['gpu'])
        self.assertEqual(r['target']['efi_build']['settings'], golden_t['efi_build']['settings'])
        self.assertEqual(r['target']['efi_build']['source'], golden_t['efi_build']['source'])
        self.assertEqual(sorted(r['packs']), sorted(P['detect_packs'](str(TARGET))))
        self.assertEqual(P['target_problems'](r['target']), [])
        profiles = golden_profiles()
        self.assertTrue(profiles)
        with tempfile.TemporaryDirectory() as d:
            C.write(dict(r, name='mbp92'), d)       # the composed view under the golden name
            g = P['oclp_patchsets'].__globals__
            saved = g['OCLP_PROFILES']
            try:
                for f in profiles:
                    want = P['generate'](str(f))
                    g['OCLP_PROFILES'] = str(Path(d) / 'oclp')
                    got = P['generate'](str(f), targets=str(Path(d) / 'targets'))
                    g['OCLP_PROFILES'] = saved
                    self.assertEqual(got, want, f.name)
            finally:
                g['OCLP_PROFILES'] = saved

    def test_table_matches_recorded_profile(self):
        """models.json (OCLP's detection on the stock 9,2) holds the recorded profile's patch sets and operations."""
        t = C.table()
        golden = json.loads(OCLP.read_text())
        self.assertEqual(t['models']['MacBookPro9,2']['patchsets'], golden['patchset_order'])
        for s in golden['patchset_order']:
            self.assertEqual(t['patchsets'][s], golden['patches'][s], s)
        self.assertEqual(t['source_commit'], golden['source_commit'])
        self.assertEqual(t['darwin']['build'], golden['donor_policy']['build'])

    def test_efi_settings_are_the_golden_ones(self):
        self.assertEqual(C.EFI_SETTINGS, json.loads(TARGET.read_text())['efi_build']['settings'])


class Generic(unittest.TestCase):
    def test_vm_gets_generic(self):
        mac = FakeMac(model='iMac20,1', board=b'Mac-CFF7D910A743CAAF\0', devices=[])
        mac.firmware = 'EDK II'
        r = C.compose(detected=DETECT.profile(DETECT.facts(mac)))
        self.assertEqual(r['support'], 'generic')
        self.assertEqual(r['target_bytes'], (TOP / 'pipeline/targets/generic.json').read_bytes())
        self.assertEqual(r['packs'], ['base'])          # model pack generic comes from the generic profile

    def test_pc_with_mac_smbios_gets_generic(self):
        mac = FakeMac(model='MacBookPro9,2', devices=LAPTOP_PCI)
        mac.firmware = 'American Megatrends'
        r = C.compose(detected=DETECT.profile(DETECT.facts(mac)))
        self.assertEqual(r['support'], 'generic')
        self.assertIn('not a Mac', r['notes'][0])

    def test_unknown_model(self):
        self.assertEqual(C.compose(model='MacPro99,1')['support'], 'generic')

    def test_not_intel(self):
        with self.assertRaises(C.ComposeError):
            C.compose(detected={'model': 'Mac16,6', 'machine': 'arm64'})


class Composed(unittest.TestCase):
    def test_other_ivy_bridge_mac(self):
        r = C.compose(model='Macmini6,2')
        self.assertEqual(r['support'], 'composed')
        self.assertEqual(r['name'], 'macmini6-2')
        self.assertEqual(sorted(r['packs']), ['audio-modern', 'base', 'intel-hd4000', 'metal-3802',
                                              'wifi-broadcom-modern'])          # no mbp92 model pack
        self.assertEqual(r['target']['facts']['gpu'], ['intel-ivb'])
        self.assertEqual(r['target']['efi_build']['settings'], C.EFI_SETTINGS)
        self.assertEqual(P['target_problems'](r['target']), [])
        self.assertTrue(any('try it and report' in n for n in r['notes']))

    def test_uncovered_gpu_degrades_to_software(self):
        r = C.compose(model='MacBookPro11,3')               # Haswell + Kepler: no pack for either yet
        self.assertEqual(r['support'], 'partial')
        self.assertEqual(r['target']['facts']['gpu'], [])
        self.assertNotIn('metal-3802', r['packs'])
        self.assertEqual(r['oclp_profile']['patchset_order'], ['Modern Wireless Common', 'Modern Audio'])
        self.assertTrue(any('graphics run in software' in n for n in r['notes']))

    def test_uncovered_wifi_points_to_ethernet(self):
        r = C.compose(model='iMac11,2')
        self.assertTrue(any('use Ethernet' in n for n in r['notes']))
        self.assertNotIn('Legacy Wireless', r['oclp_profile']['patchset_order'])

    def test_old_cpu_is_unsupported(self):
        r = C.compose(model='MacBook5,1')                   # Penryn: no SSE4.2 or POPCNT
        self.assertEqual(r['support'], 'unsupported')
        self.assertTrue(any('popcnt' in n for n in r['notes']))

    def test_probed_cpu_wins(self):
        mac = FakeMac(model='Macmini6,2', board=b'Mac-F65AE981FFA204ED\0', devices=LAPTOP_PCI[:1])
        r = C.compose(detected=DETECT.profile(DETECT.facts(mac)))
        self.assertIn('popcnt', r['target']['facts']['cpu']['flags'])
        self.assertIn('hao detect', r['target']['facts']['cpu']['why'])
        self.assertEqual(r['target']['facts']['devices'][0]['class_code'], '0x030000')

    def test_every_table_model_composes(self):
        seen = set()
        for model in C.table()['models']:
            r = C.compose(model=model)
            self.assertIn(r['support'], ('proven', 'composed', 'partial', 'unsupported'), model)
            self.assertEqual(P['target_problems'](r['target']), [], model)
            covered = C.covered_sets(P['load_packs']())
            self.assertTrue(all(s in covered for s in r['oclp_profile']['patchset_order']), model)
            seen.add(r['support'])
        self.assertEqual(sum(1 for m in C.table()['models'] if C.reviewed(m)[0]), 1)   # only the 9,2 is golden

    def test_write_refuses_other_content(self):
        with tempfile.TemporaryDirectory() as d:
            C.write(C.compose(model='Macmini6,2'), d)
            (Path(d) / 'targets' / 'macmini6-2.json').write_text('{}')
            with self.assertRaises(C.ComposeError):
                C.write(C.compose(model='Macmini6,2'), d)


if __name__ == '__main__':
    unittest.main()
