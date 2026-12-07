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
    def build(self, cat, classes=False):
        decode = lambda ref: BASE + 0x1000 + ref['offset']
        return gq.entry(cat, decode, BASE, {'native-1': BASE + 0x2000}, classes)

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

    def test_catalog_must_name_its_app(self):
        for bad in (dict(catalog(), app={}), dict(catalog(), schema=1), dict(catalog(), app=dict(APP, cdhash='e6'))):
            with self.subTest(bad=bad.get('schema')), self.assertRaises(Refusal):
                self.build(bad)


if __name__ == '__main__':
    unittest.main()
