"""Native generic class records reach a family only through the installer whose runtime registers each before a
lookup returns it, and not before review accepts that (the metadata contract, section 4.3; CLASSES.md):
- the producer entry point (swift_metadata.prepare) refuses a class-carrying catalog of every form, never downgrading
  it to the legacy table path; with acceptance switched on in the test, only a dependency catalog with the
  source-built runtime reaches the dependency installer;
- the runtime recipe refuses class records for a runtime object without registration, and lays out a table that
  holds every hao class record (aliases once, Apple's prespecializations exempt) with the redirect installed;
- a record embedding a class record other than as a class record's superclass is left out (swift-filter, producer);
- a guest record naming a native class record is left out with its dependents."""
import copy
import json
from pathlib import Path
import struct
import subprocess
import sys
import tempfile
from types import SimpleNamespace
import unittest
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'src'))
from dyld_rebuild import swift_class, swift_dependency_install, swift_metadata, witness_runtime
from dyld_rebuild import guest_records as gq
from dyld_rebuild.exports import Refusal
from dyld_rebuild.swift_filter import filter_catalog

IMAGE = dict(image='/usr/lib/swift/libswiftCore.dylib', image_uuid='54f671ee-b22d-3f02-930c-2cc027116e14',
             segment='__TEXT', section='__const', offset=0x40)


def row(id, kind='generic-value', key=(IMAGE,), pointers=()):
    return dict(id=id, name=id, record_kind=kind, key=list(key), pointers=list(pointers), data='00' * 64,
                metadata_offset=24, type_arguments=len(key) - 1)


def isa(metaclass):
    """A class record's isa: its own metaclass, `metaclass` bytes into its data (address point 24)."""
    return dict(offset=24, ref=dict(local=metaclass))


def superclass_of(parent, metaclass=160, parent_metaclass=128):
    """A subclass's two superclass edges: its superclass slot (24 + 8) and its metaclass's superclass slot
    (metaclass + 8), the parent record plus the parent's metaclass offset from its address point."""
    return [isa(metaclass), dict(offset=32, ref=dict(owned=parent)),
            dict(offset=metaclass + 8, ref=dict(owned=parent, addend=parent_metaclass - 24))]


SUPER = row('super', 'generic-class', pointers=[isa(128)])
SUB = row('sub', 'generic-class', pointers=superclass_of('super'))
VALUE = row('value')


def catalog(kind, schema, records, witnesses=()):
    body = dict(kind=kind, schema=schema, source_cache_uuid='u', loads=[], records=copy.deepcopy(list(records)))
    if kind == 'swift-dependency-catalog':
        body['witnesses'] = list(witnesses)
    return body


FORMS = {
    'class-only dependency catalog, toolchain': (catalog('swift-dependency-catalog', 4, [SUPER, SUB]), True),
    'class-only dependency catalog, no toolchain': (catalog('swift-dependency-catalog', 4, [SUPER, SUB]), False),
    'schema 3 value catalog': (catalog('swift-value-catalog', 3, [SUPER, SUB, VALUE]), True),
    'schema 2 value catalog': (catalog('swift-value-catalog', 2, [SUPER, SUB, VALUE]), False),
}


class ProducerEntry(unittest.TestCase):
    def prepare(self, cat, toolchain):
        installer, legacy = [], []
        with patch('dyld_rebuild.witness_initializers.normalize', side_effect=lambda c, f: (c, {})), \
             patch('dyld_rebuild.swift_dependency_install.prepare',
                   side_effect=lambda *a, **k: installer.append(a) or {}), \
             patch.object(swift_metadata, 'materialize', side_effect=lambda *a: legacy.append(a) or 1 / 0):
            try:
                swift_metadata.prepare(cat, None, dict(swift_metadata=dict(address=0)), '/out',
                                       runtime_toolchain='/toolchain' if toolchain else None)
            except ZeroDivisionError:              # stopped at the legacy table path
                pass
        return installer, legacy

    @patch.object(swift_class, 'NATIVE_CLASS_RECORDS_ACCEPTED', False)
    def test_every_form_refused_until_accepted(self):
        for name, (cat, toolchain) in FORMS.items():
            with self.subTest(form=name), self.assertRaises(Refusal) as refused:
                self.prepare(cat, toolchain)
            self.assertIn('4.3', str(refused.exception))

    def test_accepted_only_the_dependency_installer_with_its_runtime(self):
        with patch.object(swift_class, 'NATIVE_CLASS_RECORDS_ACCEPTED', True):
            for name, (cat, toolchain) in FORMS.items():
                with self.subTest(form=name):
                    if name == 'class-only dependency catalog, toolchain':
                        installer, legacy = self.prepare(cat, toolchain)
                        self.assertEqual((len(installer), legacy), (1, []))     # never downgraded
                    else:
                        with self.assertRaises(Refusal):
                            self.prepare(cat, toolchain)
            edge = catalog('swift-dependency-catalog', 4, [SUPER, row('array', 'generic-class',
                                                                      key=[IMAGE, dict(owned='super')])])
            with self.assertRaises(Refusal):
                self.prepare(edge, True)                                       # a class as an argument

    def test_value_catalogs_without_classes_are_unchanged(self):
        installer, legacy = self.prepare(catalog('swift-dependency-catalog', 4, [VALUE]), True)
        self.assertEqual((installer, len(legacy)), ([], 1))                     # the downgrade as before


class DevelopmentSwitch(unittest.TestCase):
    def test_class_records_are_accepted(self):
        self.assertTrue(swift_class.NATIVE_CLASS_RECORDS_ACCEPTED and swift_class.class_records_allowed())

    @patch.object(swift_class, 'NATIVE_CLASS_RECORDS_ACCEPTED', False)
    def test_only_a_development_build_or_acceptance_allows_class_records(self):
        self.assertFalse(swift_class.class_records_allowed())
        with patch.object(swift_class, 'DEVELOPMENT', 'development'):
            self.assertTrue(swift_class.class_records_allowed())
            installer, legacy = ProducerEntry.prepare(self, FORMS['class-only dependency catalog, toolchain'][0], True)
            self.assertEqual(len(installer), 1)


class ClassEdges(unittest.TestCase):
    def test_only_superclass_edges_of_class_records(self):
        records = [SUPER, SUB, row('array', 'generic-class', key=[IMAGE, dict(owned='sub')]),
                   row('opt', key=[IMAGE, dict(owned='super')]),
                   row('box', pointers=[dict(offset=40, ref=dict(owned='sub'))])]
        witnesses = [row('w', 'protocol-witness', key=[IMAGE, dict(owned='sub')])]
        found = swift_class.class_edge_violations(dict(records=records, witnesses=witnesses))
        self.assertEqual(set(found), {'array', 'opt', 'box', 'w'})

    def test_exactly_the_two_superclass_edges(self):
        other = row('other', 'generic-class', pointers=[isa(128)])
        def violations(pointers, extra=()):
            sub = row('sub', 'generic-class', pointers=pointers)
            return set(swift_class.class_edge_violations(dict(records=[SUPER, other, sub, *extra], witnesses=[])))
        self.assertEqual(violations(superclass_of('super')), set())                          # the valid pair
        good = superclass_of('super')
        cases = {
            'addend on another slot': good + [dict(offset=80, ref=dict(owned='other', addend=0))],
            'wrong superclass slot': [good[0], dict(offset=40, ref=dict(owned='super')), good[2]],
            'metaclass edge to another class': [good[0], good[1], dict(offset=168, ref=dict(owned='other', addend=104))],
            'wrong addend': [good[0], good[1], dict(offset=168, ref=dict(owned='super', addend=112))],
            'addend 0 on the metaclass slot': [good[0], good[1], dict(offset=168, ref=dict(owned='super', addend=0))],
            'metaclass edge at the wrong slot': [good[0], good[1], dict(offset=176, ref=dict(owned='super', addend=104))],
            'superclass slot with an addend': [good[0], dict(offset=32, ref=dict(owned='super', addend=0)), good[2]],
            'no isa: no metaclass edge known': good[1:],
        }
        for name, pointers in cases.items():
            with self.subTest(case=name):
                self.assertIn('sub', violations(pointers))
        value = row('value', pointers=[dict(offset=8, ref=dict(owned='super', addend=0))])
        self.assertEqual(violations(good, [value]), {'value'})                    # explicit addend 0 elsewhere
        plain = row('plain', pointers=[dict(offset=8, ref=dict(owned='x', addend=0))])
        self.assertEqual(set(swift_class.class_edge_violations(dict(records=[plain], witnesses=[]))), {'plain'})

    def test_swift_filter_leaves_them_out_with_dependents(self):
        records = [SUPER, SUB, row('opt', key=[IMAGE, dict(owned='super')]), row('on-opt', key=[IMAGE, dict(owned='opt')])]
        cat = dict(kind='swift-dependency-catalog', records=records, witnesses=[])
        digest = 'x'
        layout = dict(catalog_sha256=digest, records=[dict(id=r['id'], kind='metadata', **(
            dict(abi_family='generic-class') if r['record_kind'] == 'generic-class' else {})) for r in records])
        lines = [json.dumps(dict(record=i, direct=True, ordinary=None)) for i in range(4)]
        lines += [json.dumps(dict(class_check=i, native=True, objc=True)) for i in (0, 1)]
        lines.append(json.dumps(dict(complete=True, failures=0, class_failures=0)))
        out, report = filter_catalog(cat, layout, lines, digest)
        self.assertEqual(report['rejected'], {'class_edge': ['opt']})
        self.assertEqual(report['dependents'], ['on-opt'])
        self.assertEqual([r['id'] for r in out['records']], ['super', 'sub'])


class Recipe(unittest.TestCase):
    """The runtime recipe with its linker, relocator and family stubbed: the class table it lays out."""
    def run_recipe(self, classes, symbols_extra=('_hao_class_registration',), class_globals=None):
        symbols = {'_hao_witness_lookup': 0x10, '_hao_witness_runtime': 0x20100, '_hao_metadata_lookup': 0x40,
                   '_hao_metadata_runtime': 0x20200, '_hao_swmd_extension': 0x20400, **{s: 0x80 for s in symbols_extra}}
        profile = dict(entry=0x7000, metadata_lookup=0x7100, once=0x7200, initialize=0x7300, mode=0x7400, lookup=0x7500,
                       base=0x1000)
        layout = dict(swift_runtime_code=dict(address=0x10000, reserve=0x10000),
                      swift_runtime_data=dict(address=0x20000, reserve=0x10000),
                      swift_witness_table=dict(address=0x30000, reserve=0x1000))
        family = SimpleNamespace(read=lambda a, n: b'\x90' * n)

        def relocator(command, **kw):
            Path(command[5]).write_bytes(b'\xe9' + bytes(4)); Path(command[6]).write_bytes(b'\x90' * 16)
            return SimpleNamespace(stdout='{}')
        with tempfile.TemporaryDirectory() as tmp, \
             patch.object(witness_runtime, 'profile', return_value=profile), \
             patch.object(witness_runtime, 'link', return_value=(b'\x90' * 64, symbols, [])), \
             patch.object(witness_runtime, 'class_functions', return_value=[0xa000, 0xa100, 0xa200, 0xa300]), \
             patch('dyld_rebuild.artifacts.helper', return_value=Path('/relocate')), \
             patch.object(witness_runtime.subprocess, 'run', side_effect=relocator):
            return witness_runtime.recipe(family, Path(tmp), layout, Path(tmp) / 'out', classes=classes,
                                          class_globals=class_globals)

    def test_runtime_without_registration_refuses_class_records(self):
        with self.assertRaises(Refusal):
            self.run_recipe([0x50018], symbols_extra=())

    def test_table_holds_every_class_and_the_redirect_is_installed(self):
        classes = [0x50318, 0x50018, 0x50618]
        result = self.run_recipe(classes)
        table = result['class_registration']
        self.assertEqual((table['records'], table['config'], table['entry']), (3, 0x20200, 0x7100))
        pointers = {p['address']: p['target'] for p in result['new_pointer_fields']}
        self.assertEqual([pointers[table['classes'] + 8 * i] for i in range(3)], sorted(classes))
        config = 0x20200                                             # struct MetadataRuntime
        self.assertEqual(pointers[config + 48], table['classes'])
        self.assertEqual(pointers[config + 64], table['states'])
        self.assertEqual(pointers[config + 72], table['owners'])
        self.assertEqual([pointers[config + 80 + 8 * i] for i in range(4)], [0xa000, 0xa100, 0xa200, 0xa300])
        self.assertEqual(pointers[config + 112], table['image_info'])
        data = bytes.fromhex(next(b['data'] for b in result['blobs'] if b['reservation'] == 'swift_runtime_data'))
        self.assertEqual(struct.unpack_from('<Q', data, config + 56 - 0x20000)[0], 3)                # count
        self.assertEqual(data[table['states'] - 0x20000:table['owners'] - 0x20000], bytes(table['owners'] - table['states']))
        self.assertEqual(struct.unpack_from('<II', data, table['image_info'] - 0x20000), (0, 0))      # {0, 0}
        self.assertIn(0x7100, [e['address'] for e in result['byte_edits']])     # the metadata redirect, no shapes


    def test_field_offset_globals_follow_the_table(self):
        # swift-class-registration.h: COUNT + 1 starts (table order), then (global, offset) pairs; the config names both
        classes = [0x50318, 0x50018, 0x50618]
        result = self.run_recipe(classes, class_globals={0x50318: [(0x90010, 0x10), (0x90018, 0x20)], 0x50618: [(0x90020, 0x18)]})
        table = result['class_registration']
        self.assertEqual(table['globals'], 3)
        pointers = {p['address']: p['target'] for p in result['new_pointer_fields']}
        data = bytes.fromhex(next(b['data'] for b in result['blobs'] if b['reservation'] == 'swift_runtime_data'))
        self.assertEqual(struct.unpack_from('<4I', data, table['global_starts'] - 0x20000), (0, 0, 2, 3))
        pairs = [(pointers[table['global_pairs'] + 16 * g], struct.unpack_from('<Q', data, table['global_pairs'] + 16 * g + 8 - 0x20000)[0])
                 for g in range(3)]
        self.assertEqual(pairs, [(0x90010, 0x10), (0x90018, 0x20), (0x90020, 0x18)])
        self.assertEqual((pointers[0x20200 + 120], pointers[0x20200 + 128]), (table['global_starts'], table['global_pairs']))
        with self.assertRaises(Refusal):                                   # globals for a record that is not listed
            self.run_recipe(classes, class_globals={0x50999: [(0x90010, 0x10)]})


class InstallerTable(unittest.TestCase):
    """class_registration: hao records in the allocation (aliases once) listed, Apple's entries exempt, a superclass
    that is neither listed, Apple's nor image-backed refused."""
    def result(self, records, pointers, original):
        return dict(records=records, pointers=pointers, original=original, data=bytes(0x1000),
                    roots=dict(base=0x1000))

    def install(self, result):
        refs = SimpleNamespace(encode=lambda a: (_ for _ in ()).throw(Refusal('no image')) if a >= 0x9000 else {})
        with patch.object(swift_class, 'NATIVE_CLASS_RECORDS_ACCEPTED', True), \
             patch('dyld_rebuild.swift_metadata.References', return_value=refs):
            return swift_dependency_install.class_registration(result, None, 0x5000)

    def test_listed_exempt_and_refused(self):
        hao = dict(id='h', abi_family='generic-class', address=0x5018, existing=False, key=[1])
        alias = dict(id='a', abi_family='generic-class', address=0x5018, existing=True, canonical_alias=True, key=[2])
        sub = dict(id='s', abi_family='generic-class', address=0x5318, existing=False, key=[3])
        apple = dict(id='p', abi_family='generic-class', address=0x3018, existing=True, key=[4])
        pointers = [dict(address=0x5018 + 8, target=0x2000), dict(address=0x5318 + 8, target=0x5018)]
        result = self.result([hao, alias, sub, apple], pointers, {(4,): [0x2018]})
        self.assertEqual(self.install(result), [0x5018, 0x5318])
        with self.assertRaises(Refusal):                                       # outside, but not Apple's
            self.install(self.result([dict(apple, key=[9])], [], {(4,): [0x2018]}))
        with self.assertRaises(Refusal):                                       # superclass in no image, not listed
            self.install(self.result([hao], [dict(address=0x5018 + 8, target=0x9100)], {}))
        with self.assertRaises(Refusal), \
             patch.object(swift_class, 'NATIVE_CLASS_RECORDS_ACCEPTED', False):  # not accepted
            swift_dependency_install.class_registration(result, None, 0x5000)


class GuestExclusion(unittest.TestCase):
    def test_guest_records_naming_a_native_class_are_left_out_with_dependents(self):
        app = dict(guest='885273cf-c396-3570-834a-4a4048452fd9', cdhash='e6' * 20, hash_type=2)
        guest = dict(guest=app['guest'], cdhash=app['cdhash'], hash_type=2, segment='__TEXT', section='__const',
                     offset=0x100)
        good = row('good', key=[IMAGE, guest])
        pair = row('pair', key=[IMAGE, guest, dict(catalog_record='native-class')])
        inner = row('inner', pointers=[dict(offset=8, ref=dict(catalog_record='native-class'))], key=[IMAGE, guest])
        on_pair = row('on-pair', 'protocol-witness', key=[dict(owned='pair'), IMAGE])
        cat = dict(kind='hao-guest-metadata-catalog', schema=2, app=app, records=[good, pair, inner, on_pair])
        installed = {'native-class': 0x7ff800002000, 'native-value': 0x7ff800003000}
        blob, _, report = gq.entry(cat, lambda ref: 0x7ff800001000 + ref['offset'], 0x7ff800000000, installed,
                                   native_classes=frozenset({'native-class'}))
        self.assertEqual((report['selected'], report['native_class']), (1, 2))   # good only; pair, inner named it
        blob, _, report = gq.entry(cat, lambda ref: 0x7ff800001000 + ref['offset'], 0x7ff800000000, installed)
        self.assertEqual(report['selected'], 4)                                   # without the exclusion: all


if __name__ == '__main__':
    unittest.main()
