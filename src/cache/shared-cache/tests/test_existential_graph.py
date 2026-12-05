"""Existentials (KINDS.md): capture rows -> catalog -> relocated allocation -> installed readback, the key encoding
(constructor entry + constraint bits, superclass, protocols), heap value-witness copies, the installer's redirect
choice and the replay verdict. Fixtures only; compiled checks are gated."""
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

ANY = 0x80000000
SUPERCLASS = 0x40000000
# Any & one Swift protocol; one witness table; static value witnesses.
EXISTENTIAL = dict(node=0x8000, status='captured', name='s5Error_p', owner='/swift', abi_family='existential',
                   metadata_kind=0x303, canonical=True, key=[0x6301, 0x6110],
                   full_metadata=[0, 0x6200, 0x303, ANY | 1 | (1 << 32), 0x6110])
WRAPPER = dict(node=0x8200, status='captured', name='So8NSObjectC', owner='/swift', abi_family='objc-class-wrapper',
               metadata_kind=0x305, canonical=True, key=[0x6310, 0x6120], full_metadata=[0, 0x6200, 0x305, 0x6120])


class ExistentialGraphTests(unittest.TestCase):
    def fixture(self, *nodes):
        f = fixtures.SwiftGraphTests(); f.setUp()
        events = copy.deepcopy(f.capture)
        events[2:3] = [copy.deepcopy(n) for n in nodes or (EXISTENTIAL,)]
        return f, events

    def normalize(self, f, events):
        with patch('dyld_rebuild.swift_metadata.References', return_value=f.refs), \
             patch('dyld_rebuild.swift_metadata.pointer_entries', return_value=({}, f.roots)):
            return normalize_graph(f.recipe, events, f.family, f.base, witness_closures=True)

    def allocate(self, f, catalog):
        with patch('dyld_rebuild.swift_metadata.References', return_value=f.refs), \
             patch('dyld_rebuild.swift_metadata.pointer_entries', return_value=({}, f.roots)):
            return materialize_dependencies(catalog, f.family, 0x3000)

    def test_existential_exports_with_constraint_bits_and_relocates_with_its_parent(self):
        f, events = self.fixture()
        catalog, report = self.normalize(f, events)
        self.assertEqual((report['included'], report['added_metadata']), (1, 2))
        node = next(r for r in catalog['records'] if r.get('record_kind') == 'existential')
        self.assertTrue(node['key'][0]['executable'])
        self.assertEqual(node['key'][0]['offset'], 0x301)                 # constructor 0x1300 + Any
        self.assertEqual(struct.unpack('<5Q', bytes.fromhex(node['data'])), (0, 0, 0x303, ANY | 1 | (1 << 32), 0))
        self.assertEqual([p['offset'] for p in node['pointers']], [8, 32])
        result = self.allocate(f, catalog)
        existential = next(r for r in result['records'] if r.get('abi_family') == 'existential')
        parent = next(r for r in result['records'] if r['name'] == 'Parent')
        fields = {r['address']: r['target'] for r in result['pointers']}
        self.assertEqual(fields[parent['address']+16], existential['address'])
        self.assertEqual(fields[existential['address']-8], 0x1200)
        self.assertEqual(fields[existential['address']+16], 0x1110)
        self.assertEqual(result['metatype_entries'][(0x301, 0x110)], [existential['address']-0x1000])
        self.assertIn((0x500, existential['address']-0x1000), result['metadata_entries'])
        self.assertEqual(replay_kind(existential), 4)

    def test_objc_protocol_tag_and_class_constraint(self):
        node = copy.deepcopy(EXISTENTIAL)
        node.update(key=[0x6300, 0x6121], full_metadata=[0, 0x6200, 0x303, 0 | (1 << 32), 0x6121])
        f, events = self.fixture(node)
        catalog, _ = self.normalize(f, events)
        result = self.allocate(f, catalog)
        existential = next(r for r in result['records'] if r.get('abi_family') == 'existential')
        fields = {r['address']: r['target'] for r in result['pointers']}
        self.assertEqual(fields[existential['address']+16], 0x1121)       # the tag bit survives relocation
        self.assertIn((0x300, 0x121), result['metatype_entries'])

    def test_superclass_constraint_is_another_record(self):
        node = copy.deepcopy(EXISTENTIAL)
        node.update(key=[0x6302, 0x8200, 0x6110], full_metadata=[0, 0x6200, 0x303, SUPERCLASS | 1 | (1 << 32), 0x8200, 0x6110])
        f, events = self.fixture(WRAPPER, node)
        catalog, report = self.normalize(f, events)
        self.assertEqual(report['included'], 1)
        existential = next(r for r in catalog['records'] if r.get('record_kind') == 'existential')
        wrapper = next(r for r in catalog['records'] if r.get('record_kind') == 'objc-class-wrapper')
        self.assertEqual(existential['key'][1], dict(owned=wrapper['id']))
        result = self.allocate(f, catalog)
        rows = {r['abi_family']: r for r in result['records'] if 'abi_family' in r}
        fields = {r['address']: r['target'] for r in result['pointers']}
        self.assertEqual(fields[rows['existential']['address']+16], rows['objc-class-wrapper']['address'])
        self.assertEqual(fields[rows['existential']['address']+24], 0x1110)
        self.assertIn((0x302, rows['objc-class-wrapper']['address']-0x1000, 0x110), result['metatype_entries'])

    def test_heap_value_witnesses_are_copied_after_the_metadata(self):
        node = copy.deepcopy(EXISTENTIAL)
        witnesses = [0x6300 + 16*i for i in range(8)] + [0x28, 0x28, 0x00010007]
        node.update(full_metadata=[0, 0xf000, 0x303, ANY | 2 | (2 << 32), 0x6110, 0x6130], key=[0x6301, 0x6110, 0x6130],
                    value_witnesses=witnesses)
        f, events = self.fixture(node)
        catalog, _ = self.normalize(f, events)
        row = next(r for r in catalog['records'] if r.get('record_kind') == 'existential')
        data = bytes.fromhex(row['data'])
        self.assertEqual(len(data), 48 + 88)
        self.assertEqual(struct.unpack_from('<3Q', data, 48+64), (0x28, 0x28, 0x00010007))
        self.assertEqual(row['pointers'][0], dict(offset=8, ref=dict(local=48)))
        self.assertTrue(all(p['ref']['executable'] for p in row['pointers'][3:]))
        result = self.allocate(f, catalog)
        existential = next(r for r in result['records'] if r.get('abi_family') == 'existential')
        fields = {r['address']: r['target'] for r in result['pointers']}
        table = fields[existential['address']-8]
        self.assertEqual(table, existential['address']-16+48)
        self.assertEqual([fields[table+8*i] for i in range(8)], [0x1300 + 16*i for i in range(8)])

    def test_unbacked_noncanonical_and_inconsistent_rows_are_refused(self):
        cases = [('canonical', False), ('metadata_kind', 0x305),
                 ('key', [0x6301, 0x6111]),                                           # key differs from metadata
                 ('full_metadata', [0, 0x6200, 0x303, ANY | 1 | (2 << 32), 0x6110]),     # count differs from extent
                 ('full_metadata', [0, 0xf000, 0x303, ANY | 1 | (1 << 32), 0x6110]),     # heap table not exported
                 ('value_witnesses', [0xf000]*11)]                                     # heap witnesses outside images
        for field, value in cases:
            f, events = self.fixture(); events[2][field] = value
            if field == 'value_witnesses':
                events[2]['full_metadata'][1] = 0xf000
            with self.subTest(field=field, value=value):
                _, report = self.normalize(f, events)
                self.assertEqual((report['included'], report['added_metadata']), (0, 0))
        f, events = self.fixture()
        events[2]['key'][1] = events[2]['full_metadata'][4] = 0x9f00                    # a protocol the process made
        _, report = self.normalize(f, events)
        self.assertIn('outside image sections', report['entries'][0]['reason'])

    def test_installed_existential_checks_trailing_words(self):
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
            existential = next(r for r in installed if r.get('abi_family') == 'existential')
            fields[existential['address']+16] += 1
            with self.assertRaisesRegex(Refusal, 'existential differs'):
                records(catalog, f.family)

    def test_installer_redirects_existentials(self):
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
        kwargs = runtime.call_args.kwargs
        self.assertEqual((kwargs['metatypes'], kwargs['objc_wrappers'], kwargs['existentials']), (False, False, True))
        self.assertEqual(len(installed['existentials']), 1)
        self.assertFalse(any(constructor_keyed(r) for r in installed['records']))
        self.assertEqual(kind_of(installed['metatypes'][0]), 'existential')


class ExistentialReplayVerdictTests(unittest.TestCase):
    layout = dict(records=[dict(kind='metadata', abi_family='existential', key=[1, 2], address=3)])
    footer = dict(complete=True, metadata_requests=1, metadata_names=1, witness_requests=0, ordinary_requests=0,
                  ordinary_adopted=0, failures=0, installed=False)

    def events(self, summary, **footer):
        return [dict(begin=0, kind=4), dict(record=0, direct=True, ordinary=None),
                dict(existential_summary=True, **summary), dict(self.footer, **footer)]

    def test_existential_summary_gates_completion(self):
        good = dict(requests=1, resolved=1, layouts=1, policy_served=None)
        self.assertTrue(replay_summary(self.layout, self.events(good))['complete'])
        for field in ('requests', 'resolved', 'layouts'):
            with self.subTest(field=field):
                self.assertFalse(replay_summary(self.layout, self.events(dict(good, **{field: 0})))['complete'])
        runtime = dict(runtime_policy=True, policy_disabled_fallback=True)
        self.assertTrue(replay_summary(self.layout, self.events(dict(good, policy_served=True), **runtime))['complete'])
        self.assertFalse(replay_summary(self.layout, self.events(dict(good, policy_served=False), **runtime))['complete'])


class ExistentialRuntimeRecipeTests(unittest.TestCase):
    def test_existential_family_fields(self):
        from dyld_rebuild import witness_runtime
        profile = dict(base=0x1000, cache_uuid='u', entry=0x2000, metatype_entry=0x2100, objc_wrapper_entry=0x2200,
                       existential_entry=0x2700, lookup=0x2300, once=0x5000, initialize=0x2400, mode=0x5008,
                       state=0x5010, metadata_lookup=0x2500, override_callback=0x2600)
        layout = dict(swift_runtime_code=dict(address=0x10000, reserve=8192), swift_runtime_data=dict(address=0x20000, reserve=4096),
                      swift_witness_table=dict(address=0x30000), swift_metatype_table=dict(address=0x31000))
        family = type('F', (), dict(read=lambda self, address, size: bytes([0x55, 0x48, 0x89, 0xe5, 0x41, 0x57]+[0x90]*(size-6))))()
        def relocate(command, **_):
            Path(command[5]).write_bytes(b'\xe9'+struct.pack('<i', int(command[3], 16)-int(command[2], 16)-5))
            Path(command[6]).write_bytes(b'\x55\x48\x89\xe5\x41\x57\xe9\0\0\0\0')
            return type('R', (), dict(stdout=json.dumps(dict(displaced=6))))()
        symbols = {'_hao_witness_lookup': 0x10000, '_hao_witness_runtime': 0x20000,
                   '_hao_existential_lookup': 0x10020, '_hao_existential_runtime': 0x20200,
                   '_hao_swmd_extension': 0x20f00}
        with tempfile.TemporaryDirectory() as temp, \
             patch.object(witness_runtime, 'profile', return_value=profile), \
             patch.object(witness_runtime, 'link', return_value=(b'\xc3'*64, symbols, ['link'])), \
             patch('dyld_rebuild.artifacts.helper', return_value=Path('/relocate')), \
             patch.object(witness_runtime.subprocess, 'run', side_effect=relocate):
            result = witness_runtime.recipe(family, Path('/toolchain'), layout, Path(temp)/'recipe', existentials=True)
        trampoline = result['families']['existential']['trampoline']
        fields = [r['target'] for r in result['new_pointer_fields'] if 0x20200 <= r['address'] < 0x20220]
        self.assertEqual(fields, [0x31000, 0x2300, 0x2700, trampoline])
        self.assertIn(0x2700, {e['address'] for e in result['byte_edits']})


@unittest.skipUnless(os.environ.get('SWIFT_WITNESS_RUNTIME_TOOLCHAIN'), 'set SWIFT_WITNESS_RUNTIME_TOOLCHAIN for the compiled redirect')
class ExistentialCompiledRuntimeTests(unittest.TestCase):
    def test_compiled_existential_redirect(self):
        toolchain = Path(os.environ['SWIFT_WITNESS_RUNTIME_TOOLCHAIN']).resolve()
        with tempfile.TemporaryDirectory() as temp:
            out = Path(temp); source = out/'test.c'; binary = out/'test'
            source.write_text(r'''
#include "swift-witness-runtime.h"
#include <assert.h>
static int table,prebuilt,heap,super,p1,p2;
static char key[4];
static unsigned lookups,originals;
static const void *lookup(const void *t,const void *k,size_t count,const void **rest) {
  lookups++; assert(t==&table);
  if(k==key+1 && count==2 && rest[0]==&p1 && rest[1]==(const char *)&p2+1) return &prebuilt;
  if(k==key+2 && count==2 && rest[0]==&super && rest[1]==&p1) return &prebuilt;
  return 0;
}
static const void *original(bool any,const void *s,size_t count,const void *const *protocols) {
  (void)any;(void)s;(void)count;(void)protocols; originals++; return &heap;
}
int main(void) {
  hao_existential_runtime=(struct ExistentialRuntime){&table,lookup,key,original};
  const void *any2[]={&p1,(const char *)&p2+1}, *one[]={&p1};
  assert(hao_existential_lookup(1,0,2,any2)==&prebuilt && lookups==1 && originals==0);
  assert(hao_existential_lookup(0,0,2,any2)==&heap && lookups==2 && originals==1);   // other constraint bits
  assert(hao_existential_lookup(0,&super,1,one)==&prebuilt && lookups==3);
  assert(hao_existential_lookup(1,0,0,0)==&heap && lookups==3 && originals==2);      // Any: static, no lookup
  const void *many[64]; for(int i=0;i<64;i++) many[i]=&p1;
  assert(hao_existential_lookup(1,0,64,many)==&heap && lookups==3 && originals==3); // past dyld's key limit
  return 0;
}
''')
            subprocess.run(['xcrun', 'clang', '-arch', 'x86_64', '-Wall', '-Wextra', '-Werror', '-I', str(ROOT/'tools'),
                            str(source), str(toolchain/'runtime.o'), '-o', str(binary)], check=True, capture_output=True)
            subprocess.run(['codesign', '-s', '-', str(binary)], check=True, capture_output=True)
            subprocess.run([str(binary)], check=True, timeout=15)

    @unittest.skipUnless(os.environ.get('SWIFT_RUNTIME_TEST_CACHE'), 'set SWIFT_RUNTIME_TEST_CACHE to a 26B131 x86_64 family')
    def test_target_existential_entry_is_relocated_without_mutating_cache(self):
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
            with tempfile.TemporaryDirectory() as temp, patch('dyld_rebuild.artifacts.helper', return_value=None):
                result = recipe(family, Path(os.environ['SWIFT_WITNESS_RUNTIME_TOOLCHAIN']), layout,
                                Path(temp)/'recipe', metatypes=True, objc_wrappers=True, existentials=True)
            info = result['families']['existential']
            edit = next(e for e in result['byte_edits'] if e['address'] == p['existential_entry'])
            self.assertEqual(family.read(edit['address'], len(bytes.fromhex(edit['before']))), bytes.fromhex(edit['before']))
            dis = Disassembler()
            try:
                self.assertEqual(dis.decode(bytes.fromhex(edit['after']), edit['address']).direct_target, info['wrapper'])
            finally:
                dis.close()
            self.assertEqual(len({e['address'] for e in result['byte_edits']}), 4)
        finally:
            family.close()


if __name__ == '__main__':
    unittest.main()
