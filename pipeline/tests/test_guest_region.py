"""pipeline/guest-region --catalog: an exported guest catalog becomes a pinned row and joins the guest list once, in
order; --expect refuses a region with other bytes and leaves every row as it was."""
import hashlib
import json
from pathlib import Path
import runpy
import subprocess
import tempfile
import unittest

TOP = Path(__file__).resolve().parents[2]
G = runpy.run_path(str(TOP / 'pipeline/guest-region'))


def catalog(name, guest='aa' * 16, records=3):
    return dict(kind='hao-guest-metadata-catalog', schema=2, app=dict(guest=guest, cdhash='bb' * 20, hash_type=2),
                records=[dict(id=str(i)) for i in range(records)])


class PinCatalog(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.top = Path(self.tmp.name)
        (self.top / 'pipeline/inputs/common').mkdir(parents=True)
        (self.top / 'pipeline/cache-rebuild').mkdir(parents=True)
        (self.top / 'store').mkdir()
        self.guests = self.top / 'pipeline/cache-rebuild/T-guests.txt'
        self.guests.write_text('# guests\nswift_guest_catalog_controlcenter\n')
        self.classes = self.top / 'pipeline/release-classes.json'
        self.classes.write_text(json.dumps(dict(format=1, rows=dict(
            swift_guest_catalog_controlcenter={'class': 'private-input', 'reason': 'kept as written'})), indent=1) + '\n')
        G['pin_catalog'].__globals__['TOP'] = self.top
        self.addCleanup(G['pin_catalog'].__globals__.__setitem__, 'TOP', TOP)

    def export(self, name, value):
        path = self.top / 'export' / (name + '.json')
        path.parent.mkdir(exist_ok=True)
        path.write_text(json.dumps(value))
        path.with_suffix('.report.json').write_text(json.dumps(dict(records_with_unnamed=1)))
        return path

    def test_a_new_catalog_is_stored_pinned_and_listed_once(self):
        source = self.export('System Settings', catalog('System Settings'))
        name = G['pin_catalog']('T', 'settings', source, '20261207')
        self.assertEqual(name, 'swift_guest_catalog_settings')
        row = (self.top / 'pipeline/inputs/common' / name).read_text()
        digest, path = row.splitlines()[-1].split()
        self.assertEqual(path, 'store/artifacts/swift-guest-catalogs-T-20261207/SystemSettings.json')
        self.assertEqual(digest, hashlib.sha256(source.read_bytes()).hexdigest())
        self.assertEqual((self.top / path).read_bytes(), source.read_bytes())
        G['pin_catalog']('T', 'settings', source, '20261207')                         # again: no second line
        self.assertEqual(self.guests.read_text().splitlines()[1:],
                         ['swift_guest_catalog_controlcenter', 'swift_guest_catalog_settings'])

    def test_a_pinned_row_is_classed_a_private_input(self):
        """A capture catalog is never published: pinning one writes class private-input, an older entry included
        (no publish field), and one already private is left as written."""
        self.classes.write_text(json.dumps(dict(format=1, rows=dict(swift_guest_catalog_controlcenter={
            'class': 'ours', 'publish': 'file', 'reason': 'published, before 2026-12-07'})), indent=1) + '\n')
        G['pin_catalog']('T', 'settings', self.export('System Settings', catalog('System Settings')), '20261207')
        G['pin_catalog']('T', 'controlcenter', self.export('ControlCenter', catalog('ControlCenter')), '20261207')
        rows = json.loads(self.classes.read_text())['rows']
        for name in ('swift_guest_catalog_settings', 'swift_guest_catalog_controlcenter'):
            self.assertEqual(rows[name]['class'], 'private-input')
            self.assertNotIn('publish', rows[name])
        self.assertIn('Swift metadata System Settings built at run time on a T test Mac',
                      rows['swift_guest_catalog_settings']['reason'])
        written = self.classes.read_text()
        G['pin_catalog']('T', 'settings', self.export('System Settings', catalog('System Settings')), '20261207')
        self.assertEqual(self.classes.read_text(), written)
        self.assertEqual(G['unclassified']('T'), [])

    def test_classify_backfills_listed_rows_from_their_comment(self):
        """--classify: a listed row without a class gets one named by the app in its own comment; a row naming no
        app is refused rather than guessed."""
        common = self.top / 'pipeline/inputs/common'
        (common / 'swift_guest_catalog_maps').write_text(
            '# Guest Swift metadata catalog of Siri AI (guest BCB71D5E, cdhash 4777f9a8), T: what ...\n0 x\n')
        self.guests.write_text(self.guests.read_text() + 'swift_guest_catalog_maps\n')
        self.assertEqual(G['unclassified']('T'), ['swift_guest_catalog_maps'])
        G['main'](['--classify', '--build', 'T'])
        self.assertIn('Swift metadata Siri AI built', json.loads(self.classes.read_text())['rows']
                      ['swift_guest_catalog_maps']['reason'])
        self.assertEqual(G['unclassified']('T'), [])
        (common / 'swift_guest_catalog_odd').write_text('# something else\n')
        self.guests.write_text(self.guests.read_text() + 'swift_guest_catalog_odd\n')
        with self.assertRaisesRegex(SystemExit, 'names no app'):
            G['main'](['--classify', '--build', 'T'])

    def test_a_replaced_catalog_keeps_its_place_and_other_bytes_are_refused(self):
        G['pin_catalog']('T', 'controlcenter', self.export('ControlCenter', catalog('ControlCenter')), '20261207')
        self.assertEqual(self.guests.read_text().splitlines()[1:], ['swift_guest_catalog_controlcenter'])
        with self.assertRaises(SystemExit):
            G['pin_catalog']('T', 'controlcenter', self.export('ControlCenter', catalog('ControlCenter', records=4)),
                             '20261207')

    def test_only_exported_catalogs_and_plain_ids(self):
        with self.assertRaises(SystemExit):
            G['pin_catalog']('T', 'dock', self.export('Dock', dict(catalog('Dock'), schema=1)), '20261207')
        with self.assertRaises(SystemExit):
            G['pin_catalog']('T', 'Dock App', self.export('Dock', catalog('Dock')), '20261207')

    def test_expect_leaves_every_row_as_it_was(self):
        """A run against a stand-in producer: the region it makes is not the expected one, so the catalog row and
        the guest list it pinned first are put back and no region row is written."""
        import gzip
        top = self.top
        family = top / 'family'
        family.mkdir()
        (family / 'dyld_shared_cache_x86_64').write_bytes(b'cache')
        (top / 'store/catalog.json.gz').write_bytes(gzip.compress(b'{}'))
        (top / 'pipeline/inputs/common/catalog').write_text(
            '%s store/catalog.json.gz\n' % hashlib.sha256((top / 'store/catalog.json.gz').read_bytes()).hexdigest())
        (top / 'pipeline/cache-rebuild/T.json').write_text(json.dumps(dict(
            cache_uuid='4e5f74ce-6ea7-34a2-bbbc-a6e97fe78550', rows=dict(catalog='catalog'),
            files={'dyld_shared_cache_x86_64': hashlib.sha256(b'cache').hexdigest()})))
        cc = self.export('ControlCenter', catalog('ControlCenter'))
        (top / 'pipeline/inputs/common/swift_guest_catalog_controlcenter').write_text('# kept\n')
        G['pin_catalog']('T', 'controlcenter', cc, '20261201')
        before = {p: p.read_text() for p in (top / 'pipeline/inputs/common').iterdir()}
        before[self.guests] = self.guests.read_text()
        before[self.classes] = self.classes.read_text()
        make = top / 'src/cache/shared-cache/make'
        make.parent.mkdir(parents=True)
        make.write_text('import json, sys\nopen(sys.argv[4], "wb").write(b"region")\n'
                        'print(json.dumps(dict(catalogs=[], bytes=6)))\n')
        with self.assertRaisesRegex(SystemExit, 'no row changed'):
            G['main']([str(family), '--build', 'T', '--catalog', 'dock=%s' % self.export('Dock', catalog('Dock')),
                       '--expect', '0' * 64, '--date', '20261207'])
        after = {p: p.read_text() for p in (top / 'pipeline/inputs/common').iterdir()}
        after[self.guests] = self.guests.read_text()
        after[self.classes] = self.classes.read_text()
        self.assertEqual(after, before)


class ListedRowsAreClassified(unittest.TestCase):
    def test_every_row_a_guest_list_names_is_a_private_input(self):
        """release-cut refuses a row release-classes.json does not classify, and a release that names a private
        input: every guest catalog row a guest list names is classed private-input (pipeline/guest-region writes it
        when it pins the row; --classify for older rows)."""
        rows = json.loads((TOP / 'pipeline/release-classes.json').read_text())['rows']
        for guests in sorted((TOP / 'pipeline/cache-rebuild').glob('*-guests.txt')):
            listed = [l.split('#')[0].strip() for l in guests.read_text().splitlines() if l.split('#')[0].strip()]
            with self.subTest(guests=guests.name):
                self.assertEqual([g for g in listed if rows.get(g, {}).get('class') != 'private-input'], [],
                                 'run pipeline/guest-region --classify --build ' + guests.name[:-len('-guests.txt')])


if __name__ == '__main__':
    unittest.main()
