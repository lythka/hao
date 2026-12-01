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


G = runpy.run_path(str(TOP / 'pipeline' / 'golden-run'))


def blank_set():
    return P['generate'](str(TOP / 'pipeline/profiles/blank.json'))


class Fit(unittest.TestCase):
    """What this release builds for a composed Mac: blank plus an overlay it has a row for, or blank alone."""

    def test_the_9_2_is_unchanged(self):
        r = C.fit(C.compose(model='MacBookPro9,2'))
        self.assertEqual((r['support'], r['overlay'], r['base']), ('proven', 'mbp92', 'mbp92'))
        self.assertEqual(r['target_bytes'], TARGET.read_bytes())
        with tempfile.TemporaryDirectory() as d, self.assertRaises(C.ComposeError):
            C.materialize(r, d)                      # a reviewed target is never written as a composed one

    def test_an_ivy_bridge_mac_shares_the_9_2s_overlay(self):
        r = C.fit(C.compose(model='Macmini6,2'))
        self.assertEqual((r['support'], r['overlay'], r['base']), ('composed', 'mbp92', 'mbp92'))
        self.assertEqual(r['oclp_profile']['entries'], json.loads(OCLP.read_text())['entries'])
        with tempfile.TemporaryDirectory() as d:
            path = C.materialize(r, d)
            recipe = G['composed_paths'](json.loads(path.read_text()), path)
            self.assertEqual(recipe['inputs']['hardware'], 'oclp_hardware')
            self.assertTrue(G['hardware_overlay'](recipe))
            self.assertEqual(G['efi_build_of'](recipe)['settings'], C.EFI_SETTINGS)       # OCLP's build for its model
            nine = P['generate'](str(TOP / 'pipeline/profiles/golden-gate-26B131.json'))
            mbp92 = P['load_packs']()['mbp92']['recipes']
            self.assertEqual(P['generate'](recipe['patch_set']), [n for n in nine if n not in mbp92])
            self.assertTrue(C.same_platform(r, recipe))
            self.assertFalse(C.same_platform(C.fit(C.compose(model='MacBookAir5,2')), recipe))
            self.assertEqual(recipe['composed']['release_profile'], 'golden-gate-26B131')

    def test_patch_sets_without_an_overlay_row_are_left_out(self):
        r = C.fit(C.compose(model='MacBookPro11,3'))       # Wi-Fi and audio packs exist, their overlay row does not
        self.assertEqual((r['support'], r['overlay'], r['base']), ('partial', None, 'blank'))
        self.assertEqual((r['oclp_profile']['patchset_order'], r['packs']), ([], ['base']))
        self.assertIn('Networking: Modern Wireless', r['deferred'])
        self.assertTrue(any('no OCLP hardware overlay' in n and 'use Ethernet' in n for n in r['notes']))
        with tempfile.TemporaryDirectory() as d:
            path = C.materialize(r, d)
            recipe = G['composed_paths'](json.loads(path.read_text()), path)
            self.assertNotIn('hardware', recipe['inputs'])
            self.assertFalse(G['hardware_overlay'](recipe))
            self.assertEqual(P['generate'](recipe['patch_set']), blank_set())
            self.assertEqual(recipe['composed']['release_profile'], 'generic')
        v = C.verdict(r)
        self.assertIn('graphics acceleration: software rendering', v['missing'])

    def test_a_tahoe_native_mac_is_blank_with_its_opencore(self):
        r = C.fit(C.compose(model='MacBookPro15,1'))
        self.assertEqual((r['support'], r['overlay'], r['base'], r['packs']), ('composed', None, 'blank', ['base']))
        self.assertTrue(any('not yet checked' in m for m in C.verdict(r)['missing']))

    def test_every_model_fits_a_row_or_blank(self):
        rows = C.overlays()
        self.assertEqual(sorted(rows), ['mbp92'])
        for model in C.table()['models']:
            r = C.fit(C.compose(model=model))
            order = r['oclp_profile'].get('patchset_order')
            if r['support'] in ('composed', 'partial'):
                self.assertTrue(order == [] or any(order == o['patchset_order'] for o in rows.values()), model)
                self.assertEqual(P['target_problems'](r['target']), [], model)

    def test_materialize_refuses_a_different_mac_in_the_same_place(self):
        with tempfile.TemporaryDirectory() as d:
            C.materialize(C.fit(C.compose(model='Macmini6,2')), d)
            C.materialize(C.fit(C.compose(model='Macmini6,2')), d)        # the same again: kept
            other = C.fit(C.compose(model='Macmini6,2', detected=None))
            other['target_bytes'] += b' '
            with self.assertRaises(C.ComposeError):
                C.materialize(other, d)


class Compat(unittest.TestCase):
    def test_a_probed_cpu_without_popcnt_is_refused(self):
        mac = FakeMac(model='Macmini6,2', board=b'Mac-F65AE981FFA204ED\0', devices=LAPTOP_PCI[:1])
        p = DETECT.profile(DETECT.facts(mac))
        p['cpu_features'] = [f for f in p['cpu_features'] if f != 'POPCNT']
        r = C.compose(detected=p)
        self.assertEqual(r['support'], 'unsupported')
        self.assertTrue(any('popcnt' in n for n in r['notes']))

    def test_a_pc_without_sse42_is_refused_and_with_it_is_generic(self):
        mac = FakeMac(model='iMac20,1', board=b'Mac-CFF7D910A743CAAF\0', devices=[])
        mac.firmware = 'American Megatrends'
        p = DETECT.profile(DETECT.facts(mac))
        self.assertEqual(C.compose(detected=p)['support'], 'generic')
        p['cpu_features'] = ['SSE3', 'SSSE3']
        self.assertEqual(C.compose(detected=p)['support'], 'unsupported')

    def test_verdicts(self):
        self.assertEqual(C.verdict(C.fit(C.compose(model='MacBookPro9,2')))['support'], 'proven')
        self.assertIn('cannot run', C.verdict(C.fit(C.compose(model='MacBook5,1')))['line'])
        self.assertEqual(C.verdict(C.fit(C.compose(model='Macmini6,2')))['missing'], [])


class UserPath(unittest.TestCase):
    """Detection wired into the commands: hao detect's verdict, and hao install checking the Mac it runs on against
    the composed platform its USB installer was made for."""

    def setUp(self):
        import argparse
        import builder as BUILD
        import console_ui as CON
        self.BUILD, self.CON = BUILD, CON
        self.ns = lambda **kw: argparse.Namespace(**dict(dict(model=None, profile=None, assembly=None, dry_run=True,
                                                               unproven=True, out='REPO'), **kw))   # REPO: no question
        self.c = CON.Console('steps', out=__import__('io').StringIO(), env={})

    def detected(self, model, board):
        return DETECT.profile(DETECT.facts(FakeMac(model=model, board=board, devices=LAPTOP_PCI[:1])))

    def test_install_on_the_mac_the_installer_was_made_for(self):
        a = self.ns(model='Macmini6,2')
        made = self.BUILD.mac(a)                         # the making Mac: composed from the model alone
        self.assertEqual(made['target'], 'macmini6-2')
        on = self.ns(assembly=a.assembly)                # the target: its launcher passes the composed assembly
        on.profile_data = dict(self.detected('Macmini6,2', b'Mac-F65AE981FFA204ED\0'), target=None)
        profile, path, asm, _ = self.BUILD.resolve(on, self.c, 'install')
        self.assertEqual((profile['target'], asm['target'], asm['composed']['overlay']), ('macmini6-2', 'macmini6-2',
                                                                                          'mbp92'))
        other = self.ns(assembly=a.assembly)
        other.profile_data = dict(self.detected('MacBookAir5,2', b'Mac-2E6FAB96566FE58C\0'), target=None)
        with self.assertRaises(self.CON.Stopped) as x:
            self.BUILD.resolve(other, self.c, 'install')
        self.assertIn('this installer was made for Macmini6,2', x.exception.what)
        self.assertEqual(x.exception.code, 5)

    def test_the_9_2_still_uses_its_reviewed_assembly(self):
        a = self.ns(model='MacBookPro9,2')
        profile, path, asm, _ = self.BUILD.resolve(a, self.c, 'build-image')
        self.assertEqual((profile['target'], path.stem), ('mbp92', 'mbp92-26B131'))
        self.assertIsNone(a.assembly)
        self.assertNotIn('composed', profile)

    def test_a_vm_or_pc_is_offered_generic_or_its_opencore(self):
        a = self.ns(model='MacPro99,1')
        with self.assertRaises(self.CON.Stopped) as x:
            self.BUILD.mac(a)
        self.assertIn('--profile generic', ' '.join(x.exception.options))
        self.assertIn('--opencore EFI', ' '.join(x.exception.options))

    def test_blank_is_built_not_installed(self):
        a = self.ns(profile='blank')
        profile, path, asm, groups = self.BUILD.resolve(a, self.c, 'build-image')
        self.assertEqual((path.stem, profile['packs']), ('blank-26B131', ['base']))
        for command in self.BUILD.GATED:
            with self.assertRaises(self.CON.Stopped) as x:
                self.BUILD.resolve(self.ns(profile='blank'), self.c, command)
            self.assertEqual(x.exception.code, 5)

    def test_detect_prints_the_verdict(self):
        import importlib.machinery
        import importlib.util
        loader = importlib.machinery.SourceFileLoader('hao_entry', str(HERE.parent / 'hao'))
        spec = importlib.util.spec_from_loader('hao_entry', loader)
        hao = importlib.util.module_from_spec(spec)
        loader.exec_module(hao)
        for model, board, want in (('MacBookPro9,2', b'Mac-6F01561E16C75D06\0', 'supported: proven'),
                                   ('MacBookPro11,3', b'Mac-2BD1B31983FE1663\0', 'with hardware left out'),
                                   ('MacBook5,1', b'Mac-F42D89C8\0', 'not supported')):
            out = __import__('io').StringIO()
            c = self.CON.Console('steps', out=out, env={})
            p = self.detected(model, board)
            if model == 'MacBook5,1':
                p['cpu_features'] = ['SSE3', 'SSSE3', 'SSE4.1']
            v = hao.show_verdict(c, p)
            self.assertIn(want, out.getvalue(), model)
            self.assertEqual(v['line'] in out.getvalue(), True)


if __name__ == '__main__':
    unittest.main()
