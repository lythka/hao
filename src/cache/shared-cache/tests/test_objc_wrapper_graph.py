"""Objective-C class wrappers (KINDS.md): capture rows -> catalog -> relocated allocation -> installed readback,
the shared constructor-keyed table, the installer's redirect choice and the replay verdict. Fixtures only."""
import copy
import json
import os
from pathlib import Path
import struct
import subprocess
import sys
import tempfile
import unittest
from unittest.mock import patch

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT/'src'))
from dyld_rebuild.exports import Refusal
from dyld_rebuild.swift_graph import normalize_graph, materialize_dependencies
from dyld_rebuild.swift_kinds import constructor_keyed, kind_of
from dyld_rebuild.witness_graph import replay_kind, replay_summary
import test_swift_graph as fixtures

WRAPPER = dict(node=0x8000, status='captured', name='So8CKRecordC', owner='/swift', abi_family='objc-class-wrapper',
               metadata_kind=0x305, canonical=True, key=[0x6310, 0x6100], full_metadata=[0, 0x6200, 0x305, 0x6100])
METATYPE = dict(node=0x8200, status='captured', name='Sim', owner='/swift', abi_family='metatype',
                metadata_kind=0x304, canonical=True, key=[0x6300, 0x6100], full_metadata=[0, 0x6200, 0x304, 0x6100])


class ObjCWrapperGraphTests(unittest.TestCase):
    def fixture(self, node=WRAPPER):
        f = fixtures.SwiftGraphTests(); f.setUp()
        events = copy.deepcopy(f.capture)
        events[2] = copy.deepcopy(node)
        return f, events

    def normalize(self, f, events, recipe=None):
        with patch('dyld_rebuild.swift_metadata.References', return_value=f.refs), \
             patch('dyld_rebuild.swift_metadata.pointer_entries', return_value=({}, f.roots)):
            return normalize_graph(recipe or f.recipe, events, f.family, f.base, witness_closures=True)

    def allocate(self, f, catalog):
        with patch('dyld_rebuild.swift_metadata.References', return_value=f.refs), \
             patch('dyld_rebuild.swift_metadata.pointer_entries', return_value=({}, f.roots)):
            return materialize_dependencies(catalog, f.family, 0x3000)

    def test_wrapper_dependency_exports_and_relocates_with_its_parent(self):
        f, events = self.fixture()
        catalog, report = self.normalize(f, events)
        self.assertEqual((report['included'], report['added_metadata']), (1, 2))
        node = next(r for r in catalog['records'] if r.get('record_kind') == 'objc-class-wrapper')
        self.assertTrue(node['key'][0]['executable'])
        self.assertFalse(node['key'][1]['executable'])
        self.assertEqual(struct.unpack('<4Q', bytes.fromhex(node['data'])), (0, 0, 0x305, 0))
        self.assertEqual([p['offset'] for p in node['pointers']], [8, 24])
        parent = next(r for r in catalog['records'] if r['name'] == 'Parent')
        self.assertEqual(parent['key'][1], dict(owned=node['id']))
        result = self.allocate(f, catalog)
        wrapper = next(r for r in result['records'] if r.get('abi_family') == 'objc-class-wrapper')
        allocated_parent = next(r for r in result['records'] if r['name'] == 'Parent')
        fields = {r['address']: r['target'] for r in result['pointers']}
        self.assertEqual(fields[allocated_parent['address']+16], wrapper['address'])
        self.assertEqual(fields[wrapper['address']-8], 0x1200)    # $sBOWV
        self.assertEqual(fields[wrapper['address']+8], 0x1100)    # the class
        self.assertEqual(result['metatype_entries'][(0x310, 0x100)], [wrapper['address']-0x1000])
        self.assertNotIn((0x310, 0x100), result['metadata_entries'])
        # The parent's exact key names the prebuilt wrapper: the redirect must return that same pointer.
        self.assertIn((0x500, wrapper['address']-0x1000), result['metadata_entries'])

    def test_unbacked_class_noncanonical_and_process_local_witnesses_are_refused(self):
        cases = [('canonical', False), ('metadata_kind', 0x304),
                 ('full_metadata', [0, 0x6200, 0x305, 0x6110]),       # class word differs from the key
                 ('full_metadata', [0, 0xf000, 0x305, 0x6100])]       # value witnesses outside images
        for field, value in cases:
            f, events = self.fixture(); events[2][field] = value
            with self.subTest(field=field, value=value):
                _, report = self.normalize(f, events)
                self.assertEqual((report['included'], report['added_metadata']), (0, 0))
        # A class the process made (outside every image section) has no shared identity.
        f, events = self.fixture()
        events[2]['key'][1] = events[2]['full_metadata'][3] = 0x9f00
        _, report = self.normalize(f, events)
        self.assertEqual(report['included'], 0)
        self.assertIn('outside image sections', report['entries'][0]['reason'])

    def test_metatypes_and_wrappers_share_one_table_with_disjoint_keys(self):
        f, events = self.fixture()
        second = copy.deepcopy(f.parent)
        second.update(node=0x8300, name='Parent2', key=[0x6510, 0x8200], full_metadata=[0, 0x9100, 0x200, 0x6510, 0x8200, 0])
        events = events[:1] + [dict(root=1, name='Parent', metadata=0x8100), dict(root=2, name='Parent2', metadata=0x8300),
                               events[2], copy.deepcopy(METATYPE), events[3], second, dict(complete=True)]
        recipe = dict(f.recipe, records=[dict(name='Parent', owner='/swift'), dict(name='Parent2', owner='/swift')])
        catalog, report = self.normalize(f, events, recipe)
        self.assertEqual(report['included'], 2)
        result = self.allocate(f, catalog)
        self.assertEqual(set(result['metatype_entries']), {(0x310, 0x100), (0x300, 0x100)})
        kinds = {r['abi_family'] for r in result['records'] if 'abi_family' in r}
        self.assertEqual(kinds, {'metatype', 'objc-class-wrapper'})
        self.assertEqual([replay_kind(r) for r in result['records'] if 'abi_family' in r and r['abi_family'] == 'objc-class-wrapper'], [3])
        self.assertEqual([replay_kind(r) for r in result['records'] if r.get('abi_family') == 'metatype'], [2])

    def test_installed_wrapper_resolves_from_the_constructor_table_and_checks_its_class(self):
        from dyld_rebuild.swift_installed import records
        f, events = self.fixture()
        catalog, _ = self.normalize(f, events)
        allocated = self.allocate(f, catalog)
        data = bytearray(allocated['data'])
        f.family.read = lambda address, size: bytes(data[address-0x3000:address-0x3000+size])
        fields = {p['address']: p['target'] for p in allocated['pointers']}
        with patch('dyld_rebuild.swift_installed.References', return_value=f.refs), \
             patch('dyld_rebuild.swift_installed.pointer_entries', return_value=(allocated['metadata_entries'], f.roots)), \
             patch('dyld_rebuild.swift_installed.auxiliary_entries', return_value=allocated['metatype_entries']), \
             patch('dyld_rebuild.swift_installed.FamilyReader') as reader:
            reader.return_value.ptr.side_effect = fields.__getitem__
            installed, _ = records(catalog, f.family)
            wrapper = next(r for r in installed if r.get('abi_family') == 'objc-class-wrapper')
            self.assertEqual(wrapper['kind'], 'metadata')
            fields[wrapper['address']+8] += 8
            with self.assertRaisesRegex(Refusal, 'wrapper class differs'):
                records(catalog, f.family)
            fields[wrapper['address']+8] -= 8
            struct.pack_into('<Q', data, wrapper['address']-0x3000, 0x304)
            with self.assertRaisesRegex(Refusal, 'wrapper class differs'):
                records(catalog, f.family)

    def test_installer_redirects_only_the_kinds_present(self):
        from dyld_rebuild.swift_dependency_install import prepare as install
        f, events = self.fixture()
        catalog, _ = self.normalize(f, events)
        f.family.main.data = bytearray(512)
        struct.pack_into('<Q', f.family.main.data, 376, 0x18000)
        f.family.read = lambda address, size: bytes(size)
        layout = {name: dict(address=address, reserve=4096) for name, address in (
            ('swift_metadata', 0x3000), ('swift_table', 0x5000), ('swift_witness_table', 0x6000), ('swift_metatype_table', 0x7000))}
        with patch('dyld_rebuild.swift_metadata.References', return_value=f.refs), \
             patch('dyld_rebuild.swift_metadata.pointer_entries', return_value=({}, f.roots)), \
             patch('dyld_rebuild.swift_dependency_install.swift_roots', return_value=(0x1000, dict(pointer_tables=(0x500,)))), \
             patch('dyld_rebuild.swift_dependency_install.emit_table', return_value=(b'table', {})), \
             patch('dyld_rebuild.swift_dependency_install.runtime_recipe',
                   return_value=dict(blobs=[], new_pointer_fields=[], byte_edits=[])) as runtime:
            installed = install(catalog, f.family, layout, Path('/unused'), Path('/toolchain'))
        self.assertEqual((runtime.call_args.kwargs['metatypes'], runtime.call_args.kwargs['objc_wrappers']), (False, True))
        self.assertEqual(len(installed['metatypes']), 1)                 # the whole constructor-keyed table
        self.assertEqual(len(installed['objc_class_wrappers']), 1)
        self.assertFalse(any(constructor_keyed(r) for r in installed['records']))

    def test_wrapper_catalogs_need_the_dependency_installer(self):
        from dyld_rebuild.swift_metadata import prepare
        catalog = dict(kind='swift-dependency-catalog', records=[dict(record_kind='objc-class-wrapper')], witnesses=[])
        with self.assertRaisesRegex(Refusal, 'source-built runtime toolchain'):
            prepare(catalog, None, {}, 'unused')

    def test_kind_registry(self):
        self.assertEqual(kind_of(dict(record_kind='objc-class-wrapper')), 'objc-class-wrapper')
        self.assertEqual(kind_of(dict(abi_family='metatype')), 'metatype')
        self.assertIsNone(kind_of(dict(record_kind='protocol-witness')))
        self.assertEqual(replay_kind(dict(kind='protocol-witness')), 1)
        self.assertEqual(replay_kind(dict(kind='metadata')), 0)


class ObjCWrapperReplayVerdictTests(unittest.TestCase):
    """The verdict for native replay output: every wrapper must be resolved by name and read back to its class;
    in a runtime replay it must still be served with the policy mode disabled."""
    layout = dict(records=[dict(kind='metadata', abi_family='objc-class-wrapper', key=[1, 2], address=3)])
    footer = dict(complete=True, metadata_requests=1, metadata_names=1, witness_requests=0, ordinary_requests=0,
                  ordinary_adopted=0, failures=0, installed=False)

    def events(self, summary, **footer):
        return [dict(begin=0, kind=3), dict(record=0, direct=True, ordinary=None),
                dict(metatype_summary=True, requests=0, resolved=0, value_operations=0),
                dict(objc_wrapper_summary=True, **summary), dict(self.footer, **footer)]

    def test_wrapper_summary_gates_completion(self):
        good = dict(requests=1, resolved=1, classes=1, policy_served=None)
        result = replay_summary(self.layout, self.events(good))
        self.assertTrue(result['complete'])
        self.assertEqual(result['objc_class_wrappers']['classes'], 1)
        for field in ('requests', 'resolved', 'classes'):
            with self.subTest(field=field):
                self.assertFalse(replay_summary(self.layout, self.events(dict(good, **{field: 0})))['complete'])
        self.assertFalse(replay_summary(self.layout, self.events(good)[:3]+self.events(good)[4:])['complete'])

    def test_runtime_replay_requires_wrappers_served_with_policy_disabled(self):
        served = dict(requests=1, resolved=1, classes=1, policy_served=True)
        runtime = dict(runtime_policy=True, policy_disabled_fallback=True)
        self.assertTrue(replay_summary(self.layout, self.events(served, **runtime))['complete'])
        self.assertFalse(replay_summary(self.layout, self.events(dict(served, policy_served=False), **runtime))['complete'])


class ObjCWrapperRuntimeRecipeTests(unittest.TestCase):
    """witness_runtime.recipe places the wrapper redirect without policy fields, on the constructor-keyed table."""
    def run_recipe(self, symbols):
        from dyld_rebuild import witness_runtime
        profile = dict(base=0x1000, cache_uuid='u', entry=0x2000, metatype_entry=0x2100, objc_wrapper_entry=0x2200,
                       lookup=0x2300, once=0x5000, initialize=0x2400, mode=0x5008, state=0x5010,
                       metadata_lookup=0x2500, override_callback=0x2600)
        layout = dict(swift_runtime_code=dict(address=0x10000, reserve=8192), swift_runtime_data=dict(address=0x20000, reserve=4096),
                      swift_witness_table=dict(address=0x30000), swift_metatype_table=dict(address=0x31000))
        family = type('F', (), dict(read=lambda self, address, size: bytes([0x55, 0x48, 0x89, 0xe5, 0x41, 0x57]+[0x90]*(size-6))))()
        def relocate(command, **_):
            Path(command[5]).write_bytes(b"\xe9"+struct.pack("<i", int(command[3], 16)-int(command[2], 16)-5))
            Path(command[6]).write_bytes(b'\x55\x48\x89\xe5\x41\x57\xe9\0\0\0\0')
            return type('R', (), dict(stdout=json.dumps(dict(displaced=6))))()
        with tempfile.TemporaryDirectory() as temp, \
             patch.object(witness_runtime, 'profile', return_value=profile), \
             patch.object(witness_runtime, 'link', return_value=(b'\xc3'*64, symbols, ['link'])), \
             patch('dyld_rebuild.artifacts.helper', return_value=Path('/relocate')), \
             patch.object(witness_runtime.subprocess, 'run', side_effect=relocate):
            return witness_runtime.recipe(family, Path('/toolchain'), layout, Path(temp)/'recipe', objc_wrappers=True)

    def test_wrapper_family_fields_and_entry_patch(self):
        symbols = {'_hao_witness_lookup': 0x10000, '_hao_witness_runtime': 0x20000,
                   '_hao_objc_wrapper_lookup': 0x10010, '_hao_objc_wrapper_runtime': 0x20100,
                   '_hao_swmd_extension': 0x20f00}
        result = self.run_recipe(symbols)
        self.assertEqual(set(result['families']), {'witness', 'objc_wrapper'})
        trampoline = result['families']['objc_wrapper']['trampoline']
        fields = [r['target'] for r in result['new_pointer_fields'] if 0x20100 <= r['address'] < 0x20120]
        self.assertEqual(fields, [0x31000, 0x2300, 0x2200, trampoline])
        self.assertIn(0x2200, {e['address'] for e in result['byte_edits']})

    def test_an_object_without_the_redirect_is_refused(self):
        with self.assertRaisesRegex(Refusal, 'no objc_wrapper redirect'):
            self.run_recipe({'_hao_witness_lookup': 0x10000, '_hao_witness_runtime': 0x20000})


@unittest.skipUnless(os.environ.get('SWIFT_WITNESS_RUNTIME_TOOLCHAIN'), 'set SWIFT_WITNESS_RUNTIME_TOOLCHAIN for the compiled redirect')
class ObjCWrapperCompiledRuntimeTests(unittest.TestCase):
    """The compiled hao_objc_wrapper_lookup: hit, miss, null class, and no dependence on the policy mode."""
    def test_compiled_wrapper_redirect(self):
        toolchain = Path(os.environ['SWIFT_WITNESS_RUNTIME_TOOLCHAIN']).resolve()
        with tempfile.TemporaryDirectory() as temp:
            out = Path(temp); source = out/'test.c'; binary = out/'test'
            source.write_text(r'''
#include "swift-witness-runtime.h"
#include <assert.h>
static int table,key,prebuilt,heap,known,other;
static unsigned lookups,originals;
static const void *lookup(const void *t,const void *k,size_t count,const void **rest) {
  lookups++; assert(t==&table && k==&key && count==1 && rest[0]);
  return rest[0]==&known ? &prebuilt : 0;
}
static const void *original(const void *cls) { originals++; return cls ? &heap : 0; }
int main(void) {
  hao_objc_wrapper_runtime=(struct ObjCWrapperRuntime){&table,lookup,&key,original};
  assert(hao_objc_wrapper_lookup(&known)==&prebuilt && lookups==1 && originals==0);
  assert(hao_objc_wrapper_lookup(&other)==&heap && lookups==2 && originals==1);
  assert(hao_objc_wrapper_lookup(0)==0 && lookups==2 && originals==2);
  return 0;
}
''')
            subprocess.run(['xcrun', 'clang', '-arch', 'x86_64', '-Wall', '-Wextra', '-Werror', '-I', str(ROOT/'tools'),
                            str(source), str(toolchain/'runtime.o'), '-o', str(binary)], check=True, capture_output=True)
            subprocess.run(['codesign', '-s', '-', str(binary)], check=True, capture_output=True)
            subprocess.run([str(binary)], check=True, timeout=15)

    @unittest.skipUnless(os.environ.get('SWIFT_RUNTIME_TEST_CACHE'), 'set SWIFT_RUNTIME_TEST_CACHE to a 26B131 x86_64 family')
    def test_target_wrapper_entry_is_relocated_without_mutating_cache(self):
        from dyld_rebuild.loader_generation import LoaderFamily
        from dyld_rebuild.witness_runtime import profile, recipe
        from dyld_rebuild.x86 import Disassembler
        family = LoaderFamily(Path(os.environ['SWIFT_RUNTIME_TEST_CACHE']))
        try:
            p = profile(family)
            address = (p['entry']+0x100000+4095) & ~4095
            layout = {name: dict(address=address+offset, reserve=16384 if name == 'swift_runtime_code' else 4096)
                      for name, offset in (('swift_runtime_code', 0), ('swift_runtime_data', 0x4000),
                                           ('swift_witness_table', 0x5000), ('swift_metatype_table', 0x6000))}
            # The pinned template and relocator predate this redirect: link the toolchain's own object
            # (the platform linker) and use its relocator until the runtime-helpers rows are rebuilt.
            with tempfile.TemporaryDirectory() as temp, patch('dyld_rebuild.artifacts.helper', return_value=None):
                result = recipe(family, Path(os.environ['SWIFT_WITNESS_RUNTIME_TOOLCHAIN']), layout,
                                Path(temp)/'recipe', objc_wrappers=True)
            family_info = result['families']['objc_wrapper']
            edit = next(e for e in result['byte_edits'] if e['address'] == p['objc_wrapper_entry'])
            self.assertEqual(family.read(edit['address'], len(bytes.fromhex(edit['before']))), bytes.fromhex(edit['before']))
            dis = Disassembler()
            try:
                self.assertEqual(dis.decode(bytes.fromhex(edit['after']), edit['address']).direct_target, family_info['wrapper'])
            finally:
                dis.close()
            targets = [r['target'] for r in result['new_pointer_fields']]
            self.assertEqual(targets[-4:], [layout['swift_metatype_table']['address'], p['lookup'], p['objc_wrapper_entry'],
                                            family_info['trampoline']])
        finally:
            family.close()


if __name__ == '__main__':
    unittest.main()
