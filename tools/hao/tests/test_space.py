"""The disk plan (space.py) and the drive-first stick writing (stick.adopt_drive_links): 1440."""
import os
from pathlib import Path
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'src'))
import space  # noqa: E402
import stick  # noqa: E402

GB = 10 ** 9
RELEASE = {'downloads': [
    {'row': 'kdk', 'size': int(1.2 * GB), 'sha256': 'a' * 64},
    {'row': 'ipsw_27_0', 'size': 25 * GB, 'sha256': 'b' * 64},
    {'row': 'installer', 'size': 18 * GB, 'sha256': 'c' * 64}],
    'made_on_mac': [{'row': 'golden_gate_userspace', 'size': int(23.4 * GB)}],
    'assets': [{'row': 'x', 'size': int(0.5 * GB), 'sha256': 'd' * 64}]}


class InstallDisk(unittest.TestCase):
    def test_assemblies_rebuilding_the_cache_on_the_target_accept_a_120_gb_ssd_and_hold_the_peak(self):
        # beta.2 asked for 128 GB, refusing the 120 GB SSDs these Macs often have (120,034,123,776 bytes)
        import json
        need = space.install_disk()
        self.assertEqual(need['minimum'], 110)
        self.assertGreaterEqual(need['minimum'] - need['peak'], need['margin'])
        top = Path(__file__).resolve().parents[3]
        found = 0
        for path in sorted((top / 'pipeline' / 'assemblies').glob('*.json')):
            a = json.loads(path.read_text())
            if not a.get('cache_rebuild_hook'):          # the shared cache is rebuilt on the target
                continue
            found += 1
            self.assertEqual(a['size_bytes'], need['minimum'] * GB, path.name)
            self.assertLessEqual(a['size_bytes'], 120_034_123_776, path.name)
        self.assertTrue(found)


    def test_apples_shared_cache_needs_less(self):
        # owner 2026-11-30: with Apple's shared cache nothing is rebuilt on the disk
        rebuilt, stock = space.install_disk(), space.install_disk(rebuild=False)
        self.assertEqual((rebuilt['minimum'], stock['minimum']), (110, 60))
        self.assertEqual(stock['peak'], stock['installed'])
        self.assertEqual(rebuilt['peak'], rebuilt['installed'] + rebuilt['rebuild'])


class Plan(unittest.TestCase):
    def test_target_rebuild_is_shown_without_adding_host_scratch(self):
        stock=space.plan(RELEASE); rebuilt=space.plan(dict(RELEASE,install_cache_rebuild=True))
        self.assertEqual(stock['mac_peak'],rebuilt['mac_peak'])
        self.assertEqual(stock['drive_need'],rebuilt['drive_need'])
        self.assertTrue(any('On the target' in line for line in space.lines(rebuilt)))
        self.assertFalse(any('On the target' in line for line in space.lines(stock)))

    def test_apples_files_are_stored_whole_and_the_images_go_to_the_drive(self):
        p = space.plan(RELEASE)
        self.assertAlmostEqual(p['download'], 44.7, places=1)         # the IPSW and the installer too
        self.assertAlmostEqual(p['stages'][2][2], 23.4, places=1)       # images on the drive, not on this Mac
        m = space.load()['measured']
        self.assertAlmostEqual(p['mac_peak'], 44.7 + m['place_unpack_gb'] + m['made_small_gb'] + m['donor_tree_gb'] +
                               m['donor_rows_gb'] + m['donor_scratch_gb'] + m['scratch_gb'], places=6)
        older = dict(RELEASE, made_on_mac=[{'row': 'golden_gate_userspace'}])     # no size: the 26B131 images
        self.assertAlmostEqual(space.plan(older)['stages'][2][2], space.load()['images_gb'])
        self.assertEqual(space.drive_size_gb(p), 64)          # never below what create-installer accepts
        self.assertIn('(a 64 GB drive or larger)', space.lines(p)[-1])

    def test_refusals(self):
        p = space.plan(RELEASE)
        self.assertEqual(space.problems(p, 100 * GB, 64 * GB), [])
        self.assertIn('this Mac has', space.problems(p, 60 * GB)[0])
        self.assertIn('USB drive holds', space.problems(p, 100 * GB, 16 * GB)[0])

    def test_already_downloaded_files_are_not_fetched_again(self):
        with tempfile.TemporaryDirectory() as d:
            (Path(d) / 'sha256').mkdir()
            size = next(x['size'] for x in RELEASE['downloads'] + RELEASE.get('assets', []) if x['sha256'] == 'a' * 64)
            with open(Path(d) / 'sha256' / ('a' * 64), 'wb') as f:
                f.truncate(size)                                   # held at its pinned size
            self.assertAlmostEqual(space.plan(RELEASE, d)['download'], 43.5, places=1)
            (Path(d) / 'sha256' / ('a' * 64)).write_bytes(b'')     # a wrong size is not held
            self.assertGreater(space.plan(RELEASE, d)['download'], 43.5)

    def test_a_missing_bundle_member_needs_the_bundle_once(self):
        # 12-03: the plan said "nothing" with one small member missing; the run then needed the 150 MB bundle
        rel = {'downloads': [],
               'bundle': {'file': 'hao-v1.tar', 'sha256': 'b' * 64, 'size': 150 * 10 ** 6},
               'assets': [{'file': 'm1', 'sha256': '1' * 64, 'size': 5, 'bundle': 'hao-v1.tar'},
                          {'file': 'm2', 'sha256': '2' * 64, 'size': 5, 'bundle': 'hao-v1.tar'},
                          {'file': 'hao', 'sha256': '9' * 64, 'size': 7, 'role': 'bootstrap'}]}
        with tempfile.TemporaryDirectory() as d:
            (Path(d) / 'sha256').mkdir()
            self.assertEqual(space.to_fetch(rel, d), (1, 150 * 10 ** 6))      # the bundle, not its members
            for sha, size in (('1' * 64, 5), ('2' * 64, 5)):
                (Path(d) / 'sha256' / sha).write_bytes(b'x' * size)
            self.assertEqual(space.to_fetch(rel, d), (0, 0))                  # the bootstrap is never counted
            self.assertEqual(space.plan(rel, d)['download_files'], 0)


class DriveFirst(unittest.TestCase):
    def test_payload_on_the_drive_is_moved_once_and_linked_for_the_second_hook(self):
        with tempfile.TemporaryDirectory() as d:
            mount = Path(d)
            made = mount / stick.BUILD_DIR / 'golden-gate-userspace' / 'payload'
            made.mkdir(parents=True)
            (made / 'filesystem.dmg').write_bytes(b'images')
            kit = mount / 'kit'
            for hook in ('02-golden-gate-userspace', '03-hao-runtime'):
                (kit / 'hooks' / hook / 'inputs').mkdir(parents=True)
                os.symlink(made, kit / 'hooks' / hook / 'inputs' / 'golden_gate_userspace')
            done = stick.adopt_drive_links(kit, mount)
            self.assertEqual(len(done), 2)
            a = kit / 'hooks/02-golden-gate-userspace/inputs/golden_gate_userspace/filesystem.dmg'
            b = kit / 'hooks/03-hao-runtime/inputs/golden_gate_userspace/filesystem.dmg'
            self.assertFalse(a.parent.is_symlink())
            self.assertEqual(a.read_bytes(), b'images')
            self.assertEqual(a.stat().st_ino, b.stat().st_ino)            # one copy of the bytes on the drive
            self.assertFalse(made.exists())

    def test_links_elsewhere_are_kept(self):
        with tempfile.TemporaryDirectory() as d:
            mount = Path(d)
            (mount / stick.BUILD_DIR).mkdir()
            (mount / 'kit').mkdir()
            os.symlink('/usr/bin', mount / 'kit' / 'bin')
            self.assertEqual(stick.adopt_drive_links(mount / 'kit', mount), [])
            self.assertTrue((mount / 'kit' / 'bin').is_symlink())


if __name__ == '__main__':
    unittest.main()
