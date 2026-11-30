"""Census classes, blockers and attribution on a synthetic family, process map and trace (no Apple bytes)."""
from pathlib import Path
import struct
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'src'))
from dyld_rebuild.swift_census import ANCHOR, CacheView, report, run  # noqa: E402

BASE, SLIDE = 0x7ff800000000, 0x10000000
STRUCT, CLASS, GUEST_STRUCT = BASE + 0x100, BASE + 0x200, 0x104000100
INT, STRING = BASE + 0x1000, BASE + 0x1010       # static metadata in the cache
APPLE, CATALOG = BASE + 0x2000, BASE + 0x2100     # table results
HEAP = 0x600000000000


def view(table, stock=None):
    flags = {STRUCT: 0x80 | 17, CLASS: 0x80 | 16}

    def read(address, size):
        return struct.pack('<I', flags[address])
    return CacheView('11111111-2222-3333-4444-555555555555', BASE, BASE, BASE + 0x100000,
                     {ANCHOR: BASE + 0x5000}, read, table)


def vmmap():
    s = lambda x: f'{x:x}'
    return '\n'.join([
        f'__TEXT                   {s(BASE + 0x5000 + SLIDE)}-{s(BASE + 0x6000 + SLIDE)} [  4K] r-x/r-x SM=COW  {ANCHOR}',
        '__TEXT                   104000000-104010000 [  64K] r-x/r-x SM=COW  /System/Library/CoreServices/Guest.app/Guest',
        'MALLOC                   600000000000-600000100000 [ 1M] rw-/rwx SM=PRV  ',
    ]) + '\n'


def g(desc, args, result, entry='generic', **extra):
    return dict(entry=entry, descriptor=desc, arguments=list(args), metadata=result, count=len(args), **extra)


class CensusTests(unittest.TestCase):
    def setUp(self):
        s = lambda x: x + SLIDE
        self.tuple_heap, self.unknown, self.named = HEAP + 0x10, HEAP + 0x20, HEAP + 0x30
        requests = [
            g(s(STRUCT), [s(INT)], s(APPLE)),                       # served by an Apple table entry
            g(s(STRUCT), [s(STRING)], s(CATALOG)),                  # served by a catalog entry
            g(s(STRUCT), [s(INT), s(INT)], s(INT)),                 # served: static (not a table key)
            g(s(STRUCT), [s(STRING), s(STRING)], HEAP + 0x100),     # built, whole closure in the cache
            g(s(CLASS), [s(INT)], HEAP + 0x200),                    # built, generic class
            g(s(STRUCT), [self.tuple_heap], HEAP + 0x300),          # built, argument made by a tuple
            g(s(STRUCT), [self.unknown], HEAP + 0x400),             # built, argument of unknown origin
            g(s(STRUCT), [self.named], HEAP + 0x500),               # built, argument seen only by name lookup
            g(GUEST_STRUCT, [s(INT)], HEAP + 0x600),                # built, guest descriptor
            g(s(STRUCT), [HEAP + 0x100], HEAP + 0x700),             # built, chained through a built all-cache key
            g(s(STRUCT), [HEAP + 0x600], HEAP + 0x800),             # built, chained through a guest key
            g(s(CLASS), [self.unknown], HEAP + 0x900),              # built, class with an unknown argument
            g(0, [s(INT), s(STRING)], self.tuple_heap, entry='tuple'),
            dict(entry='mangled-name', descriptor=s(STRUCT), name=0x104000200, arguments=[], metadata=self.named),
        ]
        table = {(STRUCT - BASE, INT - BASE), (STRUCT - BASE, STRING - BASE)}
        self.trace = dict(schema=2, cache_uuid='11111111-2222-3333-4444-555555555555', complete=True,
                          requests=requests)
        self.view = view(table)
        self.stock = {(STRUCT - BASE, INT - BASE)}

    def test_classes_follow_section_nine(self):
        r = run(self.view, self.trace, vmmap(), stock_keys=self.stock)
        self.assertEqual(r['slide'], hex(SLIDE))
        c = r['classes']
        self.assertEqual((c['served: table, Apple entry'], c['served: table, catalog entry'], c['served: static']),
                         (1, 1, 1))
        self.assertEqual(c['built: all-cache struct or enum'], 2)     # the key and the one chained through it
        self.assertEqual(c['built: all-cache class'], 1)
        self.assertEqual(c['built: other entry points'], 1)
        self.assertEqual(c['built: unknown heap'], 2)
        self.assertEqual(c['built: unknown heap, class'], 1)
        self.assertEqual(c['built: guest'], 2)
        self.assertEqual(r['generic_results'], 12)
        self.assertEqual(r['built_keys_in_table'], 0)

    def test_blockers_name_the_entry_point_and_lookups_stay_unknown(self):
        r = run(self.view, self.trace, vmmap(), stock_keys=self.stock)
        by_result = {k['result']: k for k in r['keys']}
        self.assertEqual(by_result[hex(HEAP + 0x300)]['blockers'], ['made:tuple'])
        self.assertEqual(by_result[hex(HEAP + 0x300)]['arguments'], [dict(where='heap', made_by='tuple')])
        self.assertEqual(by_result[hex(HEAP + 0x500)]['blockers'], ['heap-unknown'])
        self.assertEqual(by_result[hex(HEAP + 0x800)]['blockers'], ['guest'])
        self.assertEqual(by_result[hex(HEAP + 0x900)]['blockers'], ['class-descriptor', 'heap-unknown'])
        self.assertEqual(by_result[hex(HEAP + 0x600)]['descriptor'], 'guest:/System/Library/CoreServices/Guest.app/Guest')
        self.assertEqual(r['heap_arguments_by_origin'], {'unknown': 3, 'generic': 2, 'tuple': 1})
        self.assertEqual(r['unknown_heap_arguments'], 2)
        self.assertEqual(r['unknown_seen_only_through'], {'mangled-name': 1})
        self.assertEqual(r['entry_points']['tuple'], dict(results=1, where={'heap': 1}, built={'all-cache': 1}))
        self.assertIn('built: guest', report(r))

    def test_without_stock_every_table_hit_is_catalog_and_schema_one_is_generic(self):
        trace = dict(self.trace, schema=None)
        trace['requests'] = [{k: v for k, v in q.items() if k != 'entry'} for q in self.trace['requests'][:3]]
        r = run(self.view, trace, vmmap())
        self.assertEqual(r['classes']['served: table, catalog entry'], 2)
        self.assertEqual(r['classes']['served: table, Apple entry'], 0)
        self.assertFalse(r['stock_compared'])

    def test_image_list_gives_the_slide_and_a_missing_anchor_is_refused(self):
        images = f'__TEXT {BASE + 0x5000 + SLIDE:x}-{BASE + 0x6000 + SLIDE:x} {ANCHOR}\n'
        self.assertEqual(run(self.view, self.trace, vmmap(), images)['slide'], hex(SLIDE))
        with self.assertRaisesRegex(ValueError, 'no __TEXT'):
            run(self.view, self.trace, vmmap().replace(ANCHOR, '/usr/lib/other.dylib'))


if __name__ == '__main__':
    unittest.main()
