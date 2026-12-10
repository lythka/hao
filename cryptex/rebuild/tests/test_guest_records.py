from pathlib import Path
import struct
import sys
import unittest
import uuid
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'src'))
from dyld_rebuild import guest_records as gq, guest_region as gr
from dyld_rebuild.exports import Refusal

APP = dict(guest='885273cf-c396-3570-834a-4a4048452fd9', cdhash='e6' * 20, hash_type=2)
OTHER = dict(APP, cdhash='aa' * 20)
IMAGE = dict(image='/usr/lib/swift/libswiftCore.dylib', image_uuid='54f671ee-b22d-3f02-930c-2cc027116e14',
             segment='__TEXT', section='__const', offset=0x40)
BASE = 0x7ff800000000


def record(id, kind, key, pointers=(), data=b'\0' * 32):
    return dict(id=id, name=id, record_kind=kind, key=list(key), pointers=list(pointers), data=data.hex(),
                metadata_offset=8, type_arguments=len(key) - 1)


def catalog(*records, app=APP):
    return dict(kind='hao-guest-metadata-catalog', schema=2, app=app, records=list(records))


GUEST = dict(guest=APP['guest'], cdhash=APP['cdhash'], hash_type=2, segment='__TEXT', section='__const', offset=0x100)


class GuestRecordTests(unittest.TestCase):
    def build(self, cat, packs=True, classes=False, witness_packs=False):
        decode = lambda ref: BASE + 0x1000 + ref['offset']
        return gq.entry(cat, decode, BASE, {'native-1': BASE + 0x2000}, packs, classes, witness_packs=witness_packs)

    def test_entry_resolves_for_this_family_and_binds_the_app_only(self):
        a = record('a', 'generic-value', [IMAGE, GUEST], [dict(offset=8, ref=dict(catalog_record='native-1'))])
        b = record('b', 'protocol-witness', [dict(owned='a'), IMAGE])
        blob, images, report = self.build(catalog(a, b))
        self.assertEqual(gr._entry_identity(blob), (uuid.UUID(APP['guest']).bytes, bytes.fromhex(APP['cdhash']), 2))
        self.assertEqual(blob[32:80], bytes(48))                          # no runtime, cache or Swift binding
        self.assertEqual(struct.unpack_from('<Q', blob, 144)[0], 0)        # provider from the family
        self.assertEqual(struct.unpack_from('<I', blob, 140)[0], 0)        # no entry features
        self.assertEqual(images, [uuid.UUID(IMAGE['image_uuid']).bytes])
        self.assertEqual(report['selected'], 2)
        keys_offset, relocations_offset = struct.unpack_from('<QQ', blob, 168)
        keys = [struct.unpack_from('<IIQQ', blob, keys_offset + 24 * i) for i in range(4)]
        self.assertEqual(keys[0], (gq.CACHE, 0, 0x1040, 0))                 # image reference, resolved here
        self.assertEqual(keys[1], (gq.GUEST, 0, 0x100, 0))
        self.assertEqual(keys[2], (gq.OWNED, 0, 0, 0))
        relocation = struct.unpack_from('<QIIQQ', blob, relocations_offset)
        self.assertEqual(relocation, (8, gq.CACHE, 0, 0x2000, 0))          # catalog record, at this build's address
        gr.read_region(gr.build_region([blob], images))                    # the entry fits a region as is

    def test_unportable_or_foreign_records_left_out_with_dependents(self):
        good = record('good', 'generic-value', [IMAGE, GUEST])
        stale = record('stale', 'generic-value', [IMAGE, GUEST], [dict(offset=8, ref=dict(cache_object=0x5000, cache_uuid='x'))])
        on_stale = record('on-stale', 'protocol-witness', [dict(owned='stale'), IMAGE])
        unknown = record('unknown', 'generic-value', [IMAGE, GUEST], [dict(offset=8, ref=dict(catalog_record='missing'))])
        native = record('native', 'generic-value', [IMAGE, IMAGE])          # no key depends on the app
        foreign = record('foreign', 'generic-value', [IMAGE, dict(GUEST, cdhash=OTHER['cdhash'])])
        blob, _, report = self.build(catalog(good, stale, on_stale, unknown, native, foreign))
        self.assertEqual((report['selected'], report['left_out']), (1, 5))
        self.assertEqual(struct.unpack_from('<I', blob, 104)[0], 1)
        none, images, report = self.build(catalog(stale))
        self.assertEqual((none, images, report['selected']), (None, [], 0))

    def test_report_names_why_and_what_is_missing(self):
        """Report version 2: each left-out record's reason and the missing dependencies behind it, by portable
        identity; dependents are counted apart (blocks / only), the root itself is not its own dependent."""
        good = record('good', 'generic-value', [IMAGE, GUEST])
        stale = record('stale', 'generic-value', [IMAGE, GUEST], [dict(offset=8, ref=dict(cache_object=0x5000, cache_uuid='x'))])
        on_stale = record('on-stale', 'protocol-witness', [dict(owned='stale'), IMAGE])
        unknown = record('unknown', 'generic-value', [IMAGE, GUEST], [dict(offset=8, ref=dict(catalog_record='missing'))])
        arg = record('arg', 'generic-value', [IMAGE, IMAGE])                # Array<Int>: native-only
        nat = record('nat', 'generic-value', [IMAGE, dict(owned='arg')])    # Optional<Array<Int>>: native-only
        on_nat = record('on-nat', 'generic-value', [IMAGE, GUEST, dict(owned='nat')])
        on_both = record('on-both', 'protocol-witness', [dict(owned='on-nat'), dict(owned='stale')])
        foreign = record('foreign', 'generic-value', [IMAGE, dict(GUEST, cdhash=OTHER['cdhash'])])
        _, _, report = self.build(catalog(good, stale, on_stale, unknown, arg, nat, on_nat, on_both, foreign))
        self.assertEqual(report['report_version'], 2)
        self.assertEqual((report['selected'], report['left_out']), (1, 8))         # the version 1 counts, unchanged
        self.assertEqual(report['left_out_by_reason'], {'unnamed cache object': 1, 'dependent': 3,
                                                        'catalog record not installed': 1, 'native-only': 2,
                                                        'another app': 1})
        rows = {r[0]: (r[1], [report['missing'][i] for i in r[2]]) for r in report['left_out_records']}
        missing = {m.get('record') or m.get('catalog_record') or m.get('cache_object'): m for m in report['missing']}
        self.assertEqual(missing[0x5000]['reason'], 'unnamed cache object')
        self.assertEqual(missing[0x5000]['named_by'], [dict(record='stale', name='stale', where='pointer 0x8')])
        self.assertEqual((missing[0x5000]['blocks'], missing[0x5000]['only']), (3, 2))   # stale, on-stale; on-both too
        self.assertEqual(missing['missing']['reason'], 'catalog record not installed')
        self.assertEqual(missing['nat']['key'], [{k: IMAGE[k] for k in ('image', 'image_uuid', 'segment', 'section',
                                                                        'offset')}, dict(record='arg')])
        self.assertEqual((missing['nat']['blocks'], missing['nat']['blocks_app'], missing['nat']['only']), (2, 2, 1))
        self.assertNotIn('arg', missing)          # asked for with nat's closure, blocks nothing itself: counted only
        self.assertNotIn('arg', rows)
        self.assertEqual(rows['on-both'][0], 'dependent')
        self.assertEqual({m.get('record', m.get('cache_object')) for m in rows['on-both'][1]}, {'nat', 0x5000})
        self.assertEqual(rows['foreign'][1][0]['reason'], 'another app')
        self.assertEqual(report['missing_by_reason'], {'unnamed cache object': 1, 'catalog record not installed': 1,
                                                       'native-only': 1, 'another app': 1})
        # the reasons a region made without classes or packs gives
        cls = record('cls', 'generic-class', [IMAGE, GUEST])
        pack = record('p', 'metadata-pack', [IMAGE, GUEST])
        holder = record('h', 'generic-value', [IMAGE, dict(count=1), dict(owned='p')])
        _, _, report = self.build(catalog(cls, pack, holder), packs=False)
        self.assertEqual(report['left_out_by_reason'], {'classes off': 1, 'packs off': 1, 'dependent': 1})

    def test_generic_class_is_a_generic_record(self):
        # _DictionaryStorage<Item, Point>: descriptor, two type arguments (one the app's), Item's Hashable witness.
        cls = record('storage', 'generic-class', [IMAGE, GUEST, IMAGE, dict(IMAGE, offset=0x80)],
                     [dict(offset=0, ref=dict(local=0x60)), dict(offset=8, ref=IMAGE)], data=b'\0' * 0x80)
        cls.update(type_arguments=2, metadata_offset=0x18)
        # Only for a runtime that admits class records: otherwise left out, and the entry declares no feature.
        self.assertEqual(self.build(catalog(cls))[2]['selected'], 0)
        blob, _, report = self.build(catalog(cls), classes=True)
        self.assertEqual((report['selected'], report['classes']), (1, 1))
        self.assertEqual(struct.unpack_from('<I', blob, 140)[0], 1)            # entry feature: class records
        objects_offset = struct.unpack_from('<Q', blob, 160)[0]
        family, _, key_count, types, _, relocations, _, size, point = struct.unpack_from('<6I3Q', blob, objects_offset)
        self.assertEqual((family, key_count, types, relocations, size, point), (1, 4, 2, 2, 0x80, 0x18))
        # A class whose superclass is another record (its metaclass pointer carries an addend): left out.
        base = record('base', 'generic-class', [IMAGE, GUEST])
        sub = record('sub', 'generic-class', [IMAGE, GUEST], [dict(offset=8, ref=dict(owned='base')),
                                                            dict(offset=0x68, ref=dict(owned='base', addend=0x68))])
        self.assertEqual(self.build(catalog(base, sub), classes=True)[2]['selected'], 1)
        native = record('native-class', 'generic-class', [IMAGE, IMAGE])     # standard-library arguments only
        self.assertEqual(self.build(catalog(native), classes=True)[2]['selected'], 0)   # the native catalog's

    def test_class_records_compose_with_packs(self):
        # A class row and a pack-generic row in one entry: graph version 3 with feature bit 0.
        pack = record('p', 'metadata-pack', [dict(IMAGE, offset=0x90, executable=True), GUEST])
        holder = record('h', 'generic-value', [IMAGE, dict(count=1), dict(owned='p')])
        cls = record('c', 'generic-class', [IMAGE, GUEST])
        blob, _, report = self.build(catalog(pack, holder, cls), packs=True, classes=True)
        self.assertEqual((report['selected'], report['classes']), (3, 1))
        self.assertEqual(struct.unpack_from('<I', blob, 8)[0], gr.RECORD_VERSION_PACKS)
        self.assertEqual(struct.unpack_from('<I', blob, 140)[0], gq.FEATURE_CLASSES)

    def test_native_rows_bind_to_installed_objects_by_key(self):
        # A guest capture names a native constructor with its own record id: the family's object is found by the row's
        # key (installed_by_key), and the app's record then references that object as it does a native catalog record.
        native = record('n', 'generic-value', [IMAGE, IMAGE])
        klass = record('c', 'generic-class', [IMAGE, IMAGE])
        unresolvable = record('u', 'generic-value', [IMAGE, dict(catalog_record='elsewhere')])
        app = record('a', 'generic-value', [GUEST, dict(owned='n')], pointers=[dict(offset=8, ref=dict(owned='c'))])
        asked = []
        def by_key(rows, known):
            asked.extend(r['id'] for r in rows)
            return {r['id']: BASE + 0x3000 for r in rows}
        bound_catalog, bound = gq.bind_installed_dependencies(catalog(native, klass, unresolvable, app), by_key)
        self.assertEqual(asked, ['n'])                       # never a class row (contract 4.3), never an unresolvable key
        self.assertEqual(bound, {'guest-native#n': BASE + 0x3000})
        rows = {r['id']: r for r in bound_catalog['records']}
        self.assertEqual(rows['a']['key'][1], dict(catalog_record='guest-native#n'))
        self.assertEqual(rows['a']['pointers'][0]['ref'], dict(owned='c'))
        unbound, none = gq.bind_installed_dependencies(catalog(native, app), lambda rows, known: {})
        self.assertEqual((none, unbound['records'][1]['key'][1]), ({}, dict(owned='n')))

    def test_native_rows_bind_over_installed_catalog_records(self):
        # A native-only row whose key names an object the capture already found in the family (catalog_record) binds
        # through that object's address; one naming a native class record does not (contract 4.3).
        over = record('o', 'generic-value', [IMAGE, dict(catalog_record='metadata#installed')])
        over_class = record('k', 'generic-value', [IMAGE, dict(catalog_record='metadata#class')])
        app = record('a', 'generic-value', [GUEST, dict(owned='o')])
        seen = {}
        def by_key(rows, known):
            seen.update(known)
            seen['rows'] = [(r['id'], r['key'][1]) for r in rows]
            return {r['id']: BASE + 0x4000 for r in rows}
        bound_catalog, bound = gq.bind_installed_dependencies(
            catalog(over, over_class, app), by_key,
            {'metadata#installed': BASE + 0x100, 'metadata#class': BASE + 0x200}, frozenset({'metadata#class'}))
        self.assertEqual(seen['rows'], [('o', dict(owned='native-catalog#metadata#installed'))])
        self.assertEqual(seen['native-catalog#metadata#installed'], BASE + 0x100)
        self.assertNotIn('native-catalog#metadata#class', seen)
        self.assertEqual(bound, {'guest-native#o': BASE + 0x4000})
        rows = {r['id']: r for r in bound_catalog['records']}
        self.assertEqual(rows['a']['key'][1], dict(catalog_record='guest-native#o'))
        self.assertEqual(rows['o']['key'][1], dict(catalog_record='metadata#installed'))   # the catalog keeps its own keys

    def test_catalog_must_name_its_app(self):
        for bad in (dict(catalog(), app={}), dict(catalog(), schema=1), dict(catalog(), app=dict(APP, cdhash='e6'))):
            with self.subTest(bad=bad.get('schema')), self.assertRaises(Refusal):
                self.build(bad)


    def test_pack_records_make_a_version_3_entry(self):
        # Parameter packs: Tup<each T> over one element; the pack is keyed by its allocator and elements.
        allocator = dict(IMAGE, executable=True)
        pack = record('p', 'metadata-pack', [allocator, GUEST], [dict(offset=8, ref=GUEST)],
                      data=struct.pack('<2Q', 1, 0))
        pack.update(metadata_offset=0, type_arguments=0)
        tup = record('t', 'generic-value', [dict(GUEST, offset=0x200), dict(count=1), dict(owned='p')],
                     [dict(offset=40, ref=dict(owned='p'))], data=b'\0' * 64)
        tup.update(type_arguments=2)
        unused = record('u', 'metadata-pack', [allocator, IMAGE], [dict(offset=8, ref=IMAGE)],
                        data=struct.pack('<2Q', 1, 0))
        unused.update(metadata_offset=0, type_arguments=0)
        blob, images, report = self.build(catalog(pack, tup, unused))
        self.assertEqual(report['selected'], 2)                            # a pack nothing names is not carried
        self.assertEqual(struct.unpack_from('<I', blob, 8)[0], gr.RECORD_VERSION_PACKS)
        objects_offset, keys_offset = struct.unpack_from('<QQ', blob, 160)
        objects = [struct.unpack_from('<6I3Q', blob, objects_offset + 48 * i) for i in range(2)]
        self.assertEqual([o[0] for o in objects], [4, 1])                  # PACK, GENERIC
        self.assertEqual((objects[0][3], objects[0][8]), (0, 0))           # no type split, address point 0
        self.assertEqual(objects[1][3], 2)                                 # types: shapes + parameters
        keys = [struct.unpack_from('<IIQQ', blob, keys_offset + 24 * i) for i in range(5)]
        self.assertEqual(keys[0], (gq.CACHE, 0, 0x1040, 1))                # the allocator, executable
        self.assertEqual(keys[3], (gq.COUNT, 0, 1, 0))                     # the shape-class length, literal
        self.assertEqual(keys[4], (gq.OWNED, 0, 0, 0))
        region = gr.build_region([blob], images)
        self.assertEqual(struct.unpack_from('<I', region, 12)[0], gr.RECORD_VERSION_PACKS)
        gr.read_region(region)
        # Without a pack the entry and region stay version 2.
        plain, images, _ = self.build(catalog(record('a', 'generic-value', [IMAGE, GUEST])))
        self.assertEqual(struct.unpack_from('<I', plain, 8)[0], gr.RECORD_VERSION)
        self.assertEqual(struct.unpack_from('<I', gr.build_region([plain], images), 12)[0], gr.RECORD_VERSION)
        other, _, _ = self.build(catalog(record('o', 'generic-value', [IMAGE, dict(GUEST, cdhash=OTHER['cdhash'])]),
                                         app=OTHER))
        mixed = gr.read_region(gr.build_region([other, blob], images))   # a v3 region holds v2 entries too
        self.assertEqual(len(mixed['entries']), 2)
        # Without --pack-records the packs and what names them are left out: the entry stays version 2.
        none, _, report = self.build(catalog(pack, tup, unused), packs=False)
        self.assertEqual((none, report['selected']), (None, 0))

    def test_a_witness_table_holds_packs_before_its_address_point_only(self):
        # With a runtime that admits them (entry feature bit 1): a witness-table pack in a private slot.
        allocator = dict(IMAGE, executable=True)
        pack = record('p', 'witness-pack', [allocator, GUEST], [dict(offset=8, ref=GUEST)], data=struct.pack('<2Q', 1, 0))
        pack.update(metadata_offset=0, type_arguments=0)
        types = record('t', 'metadata-pack', [allocator, GUEST], [dict(offset=8, ref=GUEST)], data=struct.pack('<2Q', 1, 0))
        types.update(metadata_offset=0, type_arguments=0)
        def table(name, owned, offset, key=GUEST):
            row = record(name, 'protocol-witness', [dict(GUEST, offset=0x300), key], [dict(offset=offset, ref=dict(owned=owned))])
            row['metadata_offset'] = 8
            return row
        owner = record('o', 'generic-value', [dict(GUEST, offset=0x400), GUEST], [dict(offset=8, ref=dict(owned='w'))])
        good = catalog(pack, types, table('w', 'p', 0), owner)
        blob, _, report = self.build(good, witness_packs=True)
        self.assertEqual(report['selected'], 3)                              # the pack, the table and its owner
        self.assertEqual(struct.unpack_from('<I', blob, 140)[0], gq.FEATURE_WITNESS_PACKS)
        self.assertIsNone(self.build(good)[0])                               # an older runtime's region: none of them
        for bad in (table('w', 'p', 8), table('w', 't', 0), table('w', 'p', 0, dict(owned='p'))):
            self.assertEqual(self.build(catalog(pack, types, bad), witness_packs=True)[2]['selected'], 0)

    def test_a_witness_table_naming_a_pack_is_left_out_with_what_owns_it(self):
        # The runtime admits pack arguments only in a generic record's key (hao-runtime swmd_pack.c
        # hao_swmd_pack_free): a witness table keyed by a witness-table pack (a conditional conformance over a
        # parameter pack) would make the whole entry invalid. It and what owns it are left out; the rest is carried.
        allocator = dict(IMAGE, executable=True)
        pack = record('p', 'witness-pack', [allocator, GUEST], [dict(offset=8, ref=GUEST)],
                      data=struct.pack('<2Q', 1, 0))
        pack.update(metadata_offset=0, type_arguments=0)
        table = record('w', 'protocol-witness', [dict(GUEST, offset=0x300), dict(owned='p')],
                       [dict(offset=8, ref=dict(owned='p'))])
        owner = record('o', 'generic-value', [dict(GUEST, offset=0x400), GUEST], [dict(offset=8, ref=dict(owned='w'))])
        counted = record('c', 'protocol-witness', [dict(GUEST, offset=0x500), dict(count=1)])
        fine = record('f', 'generic-value', [IMAGE, GUEST])
        blob, _, report = self.build(catalog(pack, table, owner, counted, fine))
        self.assertEqual(report['selected'], 1)                             # only the plain generic record
        self.assertEqual(report['left_out_by_reason'].get('pack outside generic metadata'), 2)
        self.assertEqual(report['left_out_by_reason'].get('dependent'), 1)
        self.assertIsNotNone(blob)

    def test_pack_exporters_follow_the_argument_layout(self):
        from dyld_rebuild.swift_abi import export
        reference = lambda p, executable=False: dict(owned=p) if p & 1 else dict(at=p, executable=executable)
        packptr, desc, vwt = 0x6001, 0x5000, 0x7000
        row = dict(name='Tup', owner='app', key=[desc, 2, packptr], type_arguments=2, shape_classes=1,
                   packs=[dict(kind=0, index=1, shape=0, pointer=packptr)],
                   full_metadata=[0, vwt, 0x200, desc, 2, packptr, 0], witness=[1] * 8 + [16, 16, 0x10007],
                   descriptor_words=[0xd1, 1, 4], pattern_flags=0)
        out = export('generic-value', row, 0x9000, reference, None, 0)
        self.assertEqual(out['key'], [dict(at=desc, executable=False), dict(count=2), dict(owned=packptr)])
        relocated = {p['offset']: p['ref'] for p in out['pointers']}
        self.assertEqual(relocated[40], dict(owned=packptr))               # the pack word
        self.assertNotIn(32, relocated)                                    # the length stays a literal word
        self.assertEqual(struct.unpack_from('<Q', bytes.fromhex(out['data']), 32)[0], 2)
        with self.assertRaises(Refusal):                                   # a pack word elsewhere than described
            export('generic-value', dict(row, packs=[dict(kind=0, index=1, shape=0, pointer=0x8001)]), 0x9000,
                   reference, None, 0)
        pack = dict(abi_family='metadata-pack', canonical=True, key=[0x4000, 0x3000, 0x3100],
                    full_metadata=[2, 0x3000, 0x3100])
        out = export('metadata-pack', pack, packptr, reference, None, 0)
        self.assertEqual(out['key'][0], dict(at=0x4000, executable=True))
        self.assertEqual((out['metadata_offset'], out['type_arguments'], out['record_kind']), (0, 0, 'metadata-pack'))
        self.assertEqual(bytes.fromhex(out['data']), struct.pack('<3Q', 2, 0, 0))
        self.assertEqual([p['offset'] for p in out['pointers']], [8, 16])
        for bad in (dict(pack, full_metadata=[3, 0x3000, 0x3100]), dict(pack, canonical=False)):
            with self.subTest(bad=bad), self.assertRaises(Refusal):
                export('metadata-pack', bad, packptr, reference, None, 0)
        with self.assertRaises(Refusal):                                   # not a heap (tagged) pack pointer
            export('metadata-pack', pack, 0x6000, reference, None, 0)

if __name__ == '__main__':
    unittest.main()
