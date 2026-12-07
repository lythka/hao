"""Generic class records: export from a native capture, relocation, and readback (CLASSES.md).

The fixture is a small cache: two generic class descriptors (a base with one type parameter, a vtable
slot and one stored field; a subclass of it), their patterns, a static Objective-C superclass and root
metaclass, the empty cache, and the ivar strings. The captured words are what a realized instantiation
looks like after Objective-C used it (heap cache and data words, a lazily installed name).
"""
import copy
import os
from pathlib import Path
import struct
import sys
from types import SimpleNamespace
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'src'))
from dyld_rebuild.exports import Refusal
from dyld_rebuild.swift_class import check_record, class_layout, member_roles, class_members, field_offset_globals, field_offset_writes
from dyld_rebuild.swift_graph import materialize_graph, normalize_graph, record_id
from dyld_rebuild.swift_metadata import References

BASE, SLIDE = 0x1000, 0x5000
TEXT, CONST, DATA = (0x1000, 0x1800), (0x1800, 0x2000), (0x2000, 0x3000)
BASE_DESC, SUB_DESC = 0x1800, 0x1c00
STATIC_SUPER, STATIC_SUPER_META, ROOT_META, EMPTY, INT = 0x2100, 0x2180, 0x2300, 0x2400, 0x2200
NAME, TYPE = 0x1a00, 0x1a10
OUT = 0x4000
EXTRA_PATTERNS = {BASE_DESC: 0x2500, SUB_DESC: 0x2600}
PATTERN_IVARS, OFFSET_GLOBAL = 0x2700, 0x2800        # the base's one field: its global offset variable
CONST_GLOBAL = 0x1f00                                 # a global offset variable in read-only data


def class_descriptor(memory, at, pattern, *, positive, immediate, fields, field_offset, vtable=None, init=0):
    flags = 16 | 0x80 | ((1 << 15) if vtable else 0) << 16 | init << 16
    struct.pack_into('<I', memory, at - BASE, flags)
    struct.pack_into('<5I', memory, at + 24 - BASE, 3, positive, immediate, fields, field_offset)
    struct.pack_into('<i', memory, at + 48 - BASE, pattern - (at + 48))
    struct.pack_into('<4H', memory, at + 52 - BASE, 1, 0, 1, 0)
    memory[at + 60 - BASE] = 0x80
    if vtable:
        struct.pack_into('<II', memory, at + 64 - BASE, *vtable)
    # Pattern: flags (extra data), RO at word 5, metaclass at 0, metaclass RO at 14; 23 extra words.
    struct.pack_into('<I', memory, pattern + 8 - BASE, 1)
    struct.pack_into('<4H', memory, pattern + 24 - BASE, 5, 0, 14, 0)
    struct.pack_into('<2H', memory, pattern + 36 - BASE, 0, 23)
    # Its extra-data pattern (RO data at word 5) and, for a class with fields, the pattern RO's ivar list: the field
    # offset globals IRGen names there for fields whose offset does not depend on generic arguments.
    extra = EXTRA_PATTERNS[at]
    struct.pack_into('<i', memory, pattern + 32 - BASE, extra - (pattern + 32))
    struct.pack_into('<Q', memory, extra + 8 * 5 + 48 - BASE, PATTERN_IVARS if fields else 0)


class SwiftClassTests(unittest.TestCase):
    def setUp(self):
        memory = bytearray(0x2000)
        class_descriptor(memory, BASE_DESC, 0x1900, positive=13, immediate=3, fields=1, field_offset=12,
                         vtable=(11, 1))
        class_descriptor(memory, SUB_DESC, 0x1d00, positive=14, immediate=1, fields=0, field_offset=0)
        memory[NAME - BASE:NAME - BASE + 6] = b'value\0'
        memory[TYPE - BASE:TYPE - BASE + 2] = b'q\0'
        struct.pack_into('<II4Q', memory, PATTERN_IVARS - BASE, 32, 1, OFFSET_GLOBAL, NAME, TYPE, 3 | 8 << 32)
        struct.pack_into('<Q', memory, OFFSET_GLOBAL - BASE, 0x10)    # already the record's offset (a constant)
        struct.pack_into('<Q', memory, STATIC_SUPER - BASE, STATIC_SUPER_META)
        struct.pack_into('<Q', memory, STATIC_SUPER_META - BASE, ROOT_META)
        self.memory = memory
        self.refs = References.__new__(References)
        rows = [(lo, hi, ('/lib', seg, sect), 'uuid', prot)
                for (lo, hi), seg, sect, prot in ((TEXT, '__TEXT', '__text', 5), (CONST, '__TEXT', '__const', 5),
                                                  (DATA, '__DATA', '__data', 3))]
        self.refs.ranges, self.refs.starts = rows, [r[0] for r in rows]
        self.refs.sections = {r[2]: r for r in rows}
        self.refs.read = self.read_cache
        self.refs.ptr = lambda address: struct.unpack('<Q', self.read_cache(address, 8))[0]
        self.family = SimpleNamespace(main=SimpleNamespace(data=bytes(104), mappings=[SimpleNamespace(address=BASE)]))
        self.roots = dict(base=BASE, table=0x1500, swift_pointer=0x1400, dyld_offset=0x1480)
        self.header = dict(schema=2, cache_uuid='00000000-0000-0000-0000-000000000000', base=0x6000, end=0xa000)
        self.base_node = self.node(0x8018, BASE_DESC, positive=13, superclass=STATIC_SUPER + SLIDE,
                                   meta_super=STATIC_SUPER_META + SLIDE, name='Base')
        m = 0x8018
        self.base_node['words'][3 + 10] = INT + SLIDE                  # type argument
        self.base_node['words'][3 + 11] = 0x1030 + SLIDE               # vtable entry (code)
        self.base_node['words'][3 + 12] = 0x10                         # field offset
        self.base_node['ivar_list'] = 0x9a00
        self.base_node['ivars'] = [32 | 1 << 32, m + 12 * 8, NAME + SLIDE, TYPE + SLIDE, 3 | 8 << 32]
        self.base_node['words'][3 + 13 + 5 + 6] = 0x9a00               # RO ivar list (heap clone)
        self.sub_node = self.node(0x8818, SUB_DESC, positive=14, superclass=m, meta_super=m + 13 * 8, name='Sub')
        self.sub_node['ancestors'] = [[m, BASE_DESC + SLIDE]]
        for i, w in ((10, INT + SLIDE), (11, 0x1040 + SLIDE), (12, 0x10), (13, INT + SLIDE)):
            self.sub_node['words'][3 + i] = w
        self.recipe = dict(schema=1, kind='generic-values', records=[dict(name='Sub', owner='/lib')])
        self.capture = [self.header, dict(root=1, name='Sub', metadata=0x8818), self.base_node, self.sub_node,
                        dict(complete=True)]

    def read_cache(self, address, size):
        require_inside = BASE <= address and address + size <= BASE + len(self.memory)
        if not require_inside:
            raise ValueError('unmapped fixture address')
        return bytes(self.memory[address - BASE:address - BASE + size])

    def node(self, m, descriptor, *, positive, superclass, meta_super, name):
        words = [0] * (3 + positive + 23)
        point, extra = 3, 3 + positive
        words[point - 2], words[point - 1] = 0x1010 + SLIDE, 0x2010 + SLIDE      # destroyer, value witnesses
        meta = m + 8 * positive
        words[point:point + 10] = [meta, superclass, 0x9500, 0x7_00000003, 0x9602, 2, 0x7_00000020,
                                   8 * (3 + positive) | 24 << 32, descriptor + SLIDE, 0x1020 + SLIDE]
        words[extra:extra + 5] = [ROOT_META + SLIDE, meta_super, 0x9700, 0x3_00000001, 0x9800]
        ro, meta_ro = extra + 5, extra + 14
        words[ro:ro + 9] = [0x80 | 16 << 32, 32, 0, 0x9900, 0, 0, 0, 0, 0]          # name from the lazy namer
        words[meta_ro:meta_ro + 9] = [0x81 | 40 << 32, 40, m, 0x9900, 0, 0, 0, 0, 0]
        return dict(node=m, status='captured', abi_family='generic-class', name=name, owner='/lib',
                    key=[descriptor + SLIDE, INT + SLIDE], type_arguments=1, canonical=True, address_point=24,
                    superclass=superclass, empty_cache=EMPTY + SLIDE, words=words, ancestors=[])

    def normalize(self, raw=None):
        with patch('dyld_rebuild.swift_metadata.References', return_value=self.refs), \
             patch('dyld_rebuild.swift_metadata.pointer_entries', return_value=({}, self.roots)):
            return normalize_graph(self.recipe, raw or self.capture, self.family,
                                   dict(schema=3, kind='swift-value-catalog', records=[]))

    def emit(self, catalog):
        with patch('dyld_rebuild.swift_metadata.References', return_value=self.refs), \
             patch('dyld_rebuild.swift_metadata.pointer_entries', return_value=({}, self.roots)):
            return materialize_graph(catalog, self.family, OUT)

    def installed(self, data, pointers):
        fixed = {p['address']: p['target'] for p in pointers}
        def read(address, size):
            if OUT <= address < OUT + len(data):
                return bytes(data[address - OUT:address - OUT + size])
            return self.read_cache(address, size)
        def ptr(address):
            if OUT <= address < OUT + len(data):
                return fixed.get(address, struct.unpack_from('<Q', data, address - OUT)[0])
            return struct.unpack('<Q', self.read_cache(address, 8))[0]
        return read, ptr

    def test_layout_reads_bounds_members_and_pattern(self):
        layout = class_layout(self.read_cache, BASE_DESC)
        self.assertEqual((layout['negative'], layout['positive'], layout['arguments'], layout['extra']), (3, 13, 10, 23))
        self.assertEqual((layout['ro'], layout['metaclass'], layout['meta_ro']), (5, 0, 14))
        roles = member_roles([layout, class_members(self.read_cache, SUB_DESC)])
        self.assertEqual(roles, {10: 'argument', 11: 'function', 12: 'offset', 13: 'argument'})

    def test_capture_becomes_unrealized_records_with_owned_superclass(self):
        catalog, report = self.normalize()
        self.assertEqual((report['added'], report['included']), (2, 1))
        records = {r['name']: r for r in catalog['records']}
        self.assertEqual({r['record_kind'] for r in records.values()}, {'generic-class'})
        sub = records['Sub']
        super_ref = next(p['ref'] for p in sub['pointers'] if p['offset'] == 24 + 8)
        self.assertEqual(super_ref, dict(owned=record_id(records['Base'])))
        meta_super = next(p['ref'] for p in sub['pointers'] if p['offset'] == 8 * (3 + 14) + 8)
        self.assertEqual(meta_super, dict(owned=record_id(records['Base']), addend=13 * 8))
        data, pointers, entries, _, out, _ = self.emit(catalog)
        address = {r['name']: r['address'] for r in out}
        self.assertIn((SUB_DESC - BASE, INT - BASE), entries)
        targets = {p['address']: p['target'] for p in pointers}
        self.assertEqual(targets[address['Sub'] + 8], address['Base'])
        self.assertEqual(targets[address['Sub'] + 14 * 8 + 8], address['Base'] + 13 * 8)
        read, ptr = self.installed(data, pointers)
        for name in ('Base', 'Sub'):
            self.assertEqual(check_record(read, ptr, address[name], empty_cache=EMPTY), [], name)

    def test_objc_written_words_are_reset_and_strings_copied(self):
        catalog, _ = self.normalize()
        data, pointers, _, _, out, _ = self.emit(catalog)
        base = next(r['address'] for r in out if r['name'] == 'Base')
        read, ptr = self.installed(data, pointers)
        ro = ptr(base + 32)
        self.assertEqual(ro & 7, 2)
        self.assertEqual((ptr(base + 16), ptr(base + 24)), (EMPTY, 0))
        self.assertEqual(ptr((ro & ~7) + 24), 0)                         # lazy name restored
        ivars = ptr((ro & ~7) + 48)
        self.assertEqual(ptr(ivars + 8), base + 12 * 8)                  # offset slot in the vector
        name = ptr(ivars + 16)
        self.assertTrue(OUT <= name < OUT + len(data))                   # copied, not referenced
        self.assertEqual(read(name, 6), b'value\0')
        self.assertEqual(read(ptr(ivars + 24), 2), b'q\0')

    def test_unwritten_layout_string_slot_is_zero_in_the_record(self):
        # Swift never writes a class's layout-string slot unless its descriptor has a layout string; whatever the
        # allocator left there is not part of the metadata, so the record holds 0 (as Apple's entries do).
        raw = copy.deepcopy(self.capture)
        raw[2]['words'][0] = raw[3]['words'][0] = 0x0dc8f6ae6de8e645
        catalog, report = self.normalize(raw)
        self.assertEqual(report['entries'][0]['status'], 'included')
        for record in catalog['records']:
            self.assertEqual(bytes.fromhex(record['data'])[:8], bytes(8), record['name'])
            self.assertNotIn(0, [p['offset'] for p in record['pointers']])
        data, pointers, _, _, out, _ = self.emit(catalog)
        self.assertEqual({r['name']: r.get('abi_family') for r in out}, {'Base': 'generic-class', 'Sub': 'generic-class'})
        read, ptr = self.installed(data, pointers)
        for r in out:
            self.assertEqual(check_record(read, ptr, r['address'], empty_cache=EMPTY), [], r['name'])

    def test_a_layout_string_is_refused(self):
        for desc in (BASE_DESC, SUB_DESC):                                # HasLayoutString (kind flag bit 4)
            struct.pack_into('<I', self.memory, desc - BASE,
                             struct.unpack_from('<I', self.memory, desc - BASE)[0] | 1 << 20)
        raw = copy.deepcopy(self.capture)
        raw[2]['words'][0] = 0x1a00 + SLIDE
        _, report = self.normalize(raw)
        self.assertEqual(report['entries'][0]['status'], 'unsupported')
        self.assertIn('layout string', report['entries'][0]['reason'])

    def test_unknown_member_word_refuses_the_closure(self):
        struct.pack_into('<H', self.memory, 0x1900 + 38 - BASE, 24)      # one extra-data word past the RO data
        raw = copy.deepcopy(self.capture)
        raw[2]['words'].append(0x1234)
        _, report = self.normalize(raw)
        self.assertEqual(report['entries'][0]['status'], 'unsupported')
        self.assertIn('no ABI role', report['entries'][0]['reason'])

    def test_ivar_offset_outside_the_vector_is_refused(self):
        raw = copy.deepcopy(self.capture)
        raw[2]['ivars'][1] += 8
        _, report = self.normalize(raw)
        self.assertIn('field offset slot', report['entries'][0]['reason'])

    def test_field_offset_globals_are_set_by_the_registration_or_refused(self):
        # Code reaches a field whose offset does not depend on generic arguments through a global that only Swift's
        # completion writes (Metadata.cpp initGenericObjCClass; IRGen NonConstantDirect access). A record skips
        # completion: a global in writable data that holds another value (0: the type is laid out at run time) is
        # set by the registration (the installed readback requires the table to set it); one outside writable data
        # refuses the class and its subclass.
        self.assertEqual(field_offset_globals(self.read_cache, self.refs.ptr, class_layout(self.read_cache, BASE_DESC)),
                         [(0, OFFSET_GLOBAL)])
        struct.pack_into('<Q', self.memory, OFFSET_GLOBAL - BASE, 0)
        catalog, report = self.normalize()
        self.assertEqual(report['entries'][0]['status'], 'included')
        data, pointers, _, _, out, _ = self.emit(catalog)
        base = next(r['address'] for r in out if r['name'] == 'Base')
        read, ptr = self.installed(data, pointers)
        segment = lambda address: self.refs.encode(address)['segment']
        self.assertTrue(any('does not set it' in p for p in check_record(read, ptr, base, empty_cache=EMPTY,
                                                                          segment=segment, written={})))
        self.assertEqual(check_record(read, ptr, base, empty_cache=EMPTY, segment=segment,
                                      written={OFFSET_GLOBAL: 0x10}), [])
        layout = class_layout(self.read_cache, BASE_DESC)
        self.assertEqual(field_offset_writes(self.read_cache, self.refs.ptr, layout, [0x10], segment),
                         ([(OFFSET_GLOBAL, 0x10)], []))
        # The same global in read-only data: nothing may write it, so the class is refused with its subclass.
        struct.pack_into('<Q', self.memory, PATTERN_IVARS + 8 - BASE, CONST_GLOBAL)
        _, report = self.normalize()
        self.assertEqual(report['entries'][0]['status'], 'unsupported')
        self.assertIn('lies in __TEXT', report['entries'][0]['reason'])

    def test_ancestor_with_singleton_initialization_is_refused(self):
        struct.pack_into('<I', self.memory, BASE_DESC - BASE,
                         struct.unpack_from('<I', self.memory, BASE_DESC - BASE)[0] | 1 << 16)
        _, report = self.normalize()
        self.assertEqual(report['entries'][0]['status'], 'unsupported')

    def test_canonical_prespecializations_need_the_in_process_comparison(self):
        struct.pack_into('<I', self.memory, SUB_DESC - BASE,
                         struct.unpack_from('<I', self.memory, SUB_DESC - BASE)[0] | 1 << 19)
        catalog, report = self.normalize()
        self.assertIn('canonical prespecializations', report['entries'][0]['reason'])
        self.assertEqual(catalog['records'], [])
        raw = copy.deepcopy(self.capture)
        raw[3]['canonical_list'] = 'checked'                             # the capture compared the key in-process
        catalog, report = self.normalize(raw)
        self.assertEqual(report['entries'][0]['status'], 'included')

    def test_resilient_superclass_bounds_are_refused(self):
        struct.pack_into('<I', self.memory, SUB_DESC - BASE,
                         struct.unpack_from('<I', self.memory, SUB_DESC - BASE)[0] | 1 << 29)
        with self.assertRaises(Refusal):
            class_members(self.read_cache, SUB_DESC)

    def test_readback_reports_a_realized_record(self):
        catalog, _ = self.normalize()
        data, pointers, _, _, out, _ = self.emit(catalog)
        base = next(r['address'] for r in out if r['name'] == 'Base')
        pointers = [p for p in pointers if p['address'] != base + 32]
        data = bytearray(data)
        struct.pack_into('<Q', data, base + 32 - OUT, 0x9602)
        read, ptr = self.installed(data, pointers)
        self.assertTrue(any('realized' in p for p in check_record(read, ptr, base, empty_cache=EMPTY)))

    def test_no_family_with_hao_class_records_unless_accepted(self):
        # The metadata contract, section 4.3: with the acceptance switch off the producer refuses hao-added class records.
        from dyld_rebuild import swift_class, swift_dependency_install
        result = dict(roots=dict(base=0), records=[dict(kind='metadata', abi_family='generic-class', existing=False,
                                                        address=0x5018)])
        with patch.object(swift_dependency_install, 'materialize_dependencies', return_value=result), \
             patch.object(swift_class, 'NATIVE_CLASS_RECORDS_ACCEPTED', False):
            with self.assertRaises(Refusal) as refused:
                swift_dependency_install.prepare(dict(), None, dict(swift_metadata=dict(address=0x5000)), None, None)
        self.assertIn('4.3', str(refused.exception))

    @unittest.skipUnless(os.environ.get('SWIFT_CLASS_CACHE'), 'set SWIFT_CLASS_CACHE to an x86_64 26B131 cache')
    def test_apple_prespecialized_classes_read_back(self):
        from dyld_rebuild.loader_generation import LoaderFamily
        from dyld_rebuild.objc_emit import FamilyReader
        from dyld_rebuild.swift_metadata import pointer_entries
        family = LoaderFamily(os.environ['SWIFT_CLASS_CACHE'])
        try:
            entries, roots = pointer_entries(family)
            ptr, base = FamilyReader(family).ptr, roots['base']
            checked = refused = 0
            for key, values in entries.items():
                if struct.unpack('<I', family.read(base + key[0], 4))[0] & 31 != 16:
                    continue
                for value in values:
                    try:
                        class_layout(family.read, base + key[0])
                    except Refusal:
                        refused += 1
                        continue
                    empty = ptr(base + value + 16)
                    self.assertEqual(check_record(family.read, ptr, base + value, empty_cache=empty,
                                                  descriptor=base + key[0]), [])
                    checked += 1
            self.assertGreater(checked, 0)
        finally:
            family.close()


if __name__ == '__main__':
    unittest.main()


class ZeroFillSegmentTests(unittest.TestCase):
    """A field offset global that starts at 0 lives in a zero-fill section (__bss, __common) of writable data:
    References.segment names its segment, where encode() (portable references) refuses it as process-local."""
    STOCK = os.environ.get('SWIFT_RUNTIME_TEST_CACHE')

    @unittest.skipUnless(STOCK, 'set SWIFT_RUNTIME_TEST_CACHE to a 26B131 x86_64 family')
    def test_zero_fill_globals_are_in_writable_data(self):
        import struct as _struct
        from dyld_rebuild.cache import commands
        from dyld_rebuild.exports import Refusal
        from dyld_rebuild.loader_generation import LoaderFamily
        from dyld_rebuild.swift_metadata import References
        family = LoaderFamily(self.STOCK)
        try:
            refs = References(family)
            seen = 0
            for path, header in family.images:
                if not path.endswith('/libswiftCore.dylib'):
                    continue
                for _, cmd, raw in commands(family, header):
                    if cmd != 0x19:
                        continue
                    for i in range(_struct.unpack_from('<I', raw, 64)[0]):
                        name, segment, address, size = _struct.unpack_from('<16s16sQQ', raw, 72 + 80 * i)
                        if name.rstrip(b'\0') in (b'__bss', b'__common') and size:
                            self.assertEqual(refs.segment(address), segment.rstrip(b'\0').decode())
                            with self.assertRaises(Refusal):
                                refs.encode(address)
                            seen += 1
            self.assertGreater(seen, 0)
            self.assertIsNone(refs.segment(8))
        finally:
            family.close()
