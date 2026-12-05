"""Tuples (KINDS.md): a record is the whole 26B131 TupleCacheEntry (state, value witnesses, header) plus its own
label text; the key is elements plus the labels' length and hash. Capture rows -> catalog -> relocated allocation
-> installed readback, the redirect choice, the profiled entry size and the replay verdict. Fixtures only;
compiled checks are gated."""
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
from dyld_rebuild.swift_kinds import constructor_keyed, labels_key
from dyld_rebuild.witness_graph import replay_kind, replay_summary
import test_swift_graph as fixtures


def entry(node, elements, labels_pointer):
    """A complete entry: state 4, word, 8 witnesses + size, stride, flags, header word, then the metadata."""
    words = [4, 0] + [0x6300 + 16 * i for i in range(8)] + [0x10, 0x10, 0x7, node - 96]
    words += [0x301, len(elements), labels_pointer]
    for i, element in enumerate(elements):
        words += [element, 8 * i]
    return words


TUPLE = dict(node=0x8000, status='captured', name='Si1a_So8NSObjectC1bt', owner='/swift', abi_family='tuple',
             metadata_kind=0x301, canonical=True, key=[0x6320], entry_prefix=112, labels='a b ',
             full_metadata=entry(0x8000, [0x6110, 0x8200], 0xd000))
WRAPPER = dict(node=0x8200, status='captured', name='So8NSObjectC', owner='/swift', abi_family='objc-class-wrapper',
               metadata_kind=0x305, canonical=True, key=[0x6310, 0x6120], full_metadata=[0, 0x6200, 0x305, 0x6120])


class TupleGraphTests(unittest.TestCase):
    def fixture(self, *nodes):
        f = fixtures.SwiftGraphTests(); f.setUp()
        f.refs.base = 0x1000
        events = copy.deepcopy(f.capture)
        events[2:3] = [copy.deepcopy(n) for n in nodes or (WRAPPER, TUPLE)]
        return f, events

    def normalize(self, f, events):
        with patch('dyld_rebuild.swift_metadata.References', return_value=f.refs), \
             patch('dyld_rebuild.swift_metadata.pointer_entries', return_value=({}, f.roots)):
            return normalize_graph(f.recipe, events, f.family, f.base, witness_closures=True)

    def allocate(self, f, catalog):
        with patch('dyld_rebuild.swift_metadata.References', return_value=f.refs), \
             patch('dyld_rebuild.swift_metadata.pointer_entries', return_value=({}, f.roots)):
            return materialize_dependencies(catalog, f.family, 0x3000)

    def test_labels_key_is_length_and_fnv1a(self):
        self.assertEqual(labels_key(None), labels_key(''))
        self.assertEqual(labels_key('a b '), [dict(scalar=4), dict(scalar=0x04224596)])

    def test_tuple_entry_exports_and_relocates(self):
        f, events = self.fixture()
        catalog, report = self.normalize(f, events)
        self.assertEqual(report['included'], 1)
        node = next(r for r in catalog['records'] if r.get('record_kind') == 'tuple')
        wrapper = next(r for r in catalog['records'] if r.get('record_kind') == 'objc-class-wrapper')
        self.assertEqual(node['metadata_offset'], 112)
        self.assertEqual(node['key'][1:3], [f.refs.encode(0x1110), dict(owned=wrapper['id'])])
        self.assertEqual(node['key'][3:], labels_key('a b '))
        data = bytes.fromhex(node['data'])
        self.assertEqual(len(data), 112 + 56 + 8)
        self.assertEqual(data[168:173], b'a b \0')
        self.assertEqual(struct.unpack_from('<2Q', data, 0), (4, 0))
        result = self.allocate(f, catalog)
        rows = {r['abi_family']: r for r in result['records'] if 'abi_family' in r}
        fields = {r['address']: r['target'] for r in result['pointers']}
        tuple_, objc = rows['tuple'], rows['objc-class-wrapper']
        self.assertEqual(fields[tuple_['address']-8], tuple_['address']-96)        # header -> embedded witnesses
        self.assertEqual(fields[tuple_['address']-96], 0x1300)                     # first witness function
        self.assertEqual(fields[tuple_['address']+16], tuple_['address']-112+168)  # own label text
        self.assertEqual(fields[tuple_['address']+24], 0x1110)
        self.assertEqual(fields[tuple_['address']+40], objc['address'])
        self.assertIn((0x320, 0x110, objc['address']-0x1000, 4, 0x04224596), result['metatype_entries'])
        self.assertEqual(replay_kind(tuple_), 6)

    def test_unlabeled_tuple_has_no_label_copy(self):
        node = copy.deepcopy(TUPLE)
        node.update(labels=None, full_metadata=entry(0x8000, [0x6110, 0x8200], 0))
        f, events = self.fixture(WRAPPER, node)
        catalog, _ = self.normalize(f, events)
        row = next(r for r in catalog['records'] if r.get('record_kind') == 'tuple')
        self.assertEqual(len(bytes.fromhex(row['data'])), 112 + 56)
        self.assertEqual(row['key'][3:], [dict(scalar=0), dict(scalar=0x811c9dc5)])
        self.assertNotIn(128, [p['offset'] for p in row['pointers']])

    def test_incomplete_or_foreign_layout_entries_are_refused(self):
        def changed(**fields):
            node = copy.deepcopy(TUPLE)
            words = node['full_metadata']
            for index, value in fields.pop('words', {}).items():
                words[index] = value
            node.update(fields)
            return node
        cases = [changed(words={0: 2}),                     # not Complete
                 changed(words={13: 0x8000 - 88}),          # witnesses not embedded where 26B131 puts them
                 changed(entry_prefix=104),
                 changed(labels=None),                      # labels pointer without text
                 changed(words={2: 0xf000}),                # witness function outside images
                 changed(canonical=False)]
        for node in cases:
            with self.subTest(node=node['full_metadata'][:3]):
                f, events = self.fixture(WRAPPER, node)
                _, report = self.normalize(f, events)
                self.assertEqual(report['included'], 0)

    def test_installed_tuple_checks_state_witnesses_and_elements(self):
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
            tuple_ = next(r for r in installed if r.get('abi_family') == 'tuple')
            fields[tuple_['address']+24] += 8
            with self.assertRaisesRegex(Refusal, 'installed tuple differs'):
                records(catalog, f.family)
            fields[tuple_['address']+24] -= 8
            struct.pack_into('<Q', data, tuple_['address']-112-0x3000, 2)
            with self.assertRaisesRegex(Refusal, 'installed tuple differs'):
                records(catalog, f.family)

    def test_installer_redirects_tuples(self):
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
        self.assertTrue(runtime.call_args.kwargs['tuples'])
        self.assertEqual(len(installed['tuples']), 1)
        self.assertFalse(any(constructor_keyed(r) for r in installed['records']))


class TupleReplayVerdictTests(unittest.TestCase):
    layout = dict(records=[dict(kind='metadata', abi_family='tuple', key=[1, 2], address=3)])
    footer = dict(complete=True, metadata_requests=1, metadata_names=1, witness_requests=0, ordinary_requests=0,
                  ordinary_adopted=0, failures=0, installed=False)

    def events(self, summary, **footer):
        return [dict(begin=0, kind=6), dict(record=0, direct=True, ordinary=None),
                dict(tuple_summary=True, **summary), dict(self.footer, **footer)]

    def test_tuple_summary_gates_completion(self):
        good = dict(requests=1, resolved=1, states=1, argument_aliases=0, policy_served=None)
        self.assertTrue(replay_summary(self.layout, self.events(good))['complete'])
        for field in ('requests', 'resolved', 'states'):
            with self.subTest(field=field):
                self.assertFalse(replay_summary(self.layout, self.events(dict(good, **{field: 0})))['complete'])
        runtime = dict(runtime_policy=True, policy_disabled_fallback=True)
        self.assertTrue(replay_summary(self.layout, self.events(dict(good, policy_served=True), **runtime))['complete'])
        self.assertFalse(replay_summary(self.layout, self.events(dict(good, policy_served=False), **runtime))['complete'])


class TupleRuntimeRecipeTests(unittest.TestCase):
    def run_recipe(self, prefix, region=0):
        from dyld_rebuild import witness_runtime
        profile = dict(base=0x1000, cache_uuid='u', entry=0x2000, tuple_entry=0x2900, tuple_entry_prefix=prefix,
                       lookup=0x2300, once=0x5000, initialize=0x2400, mode=0x5008, state=0x5010,
                       metadata_lookup=0x2500, override_callback=0x2600)
        layout = dict(swift_runtime_code=dict(address=0x10000, reserve=8192), swift_runtime_data=dict(address=0x20000, reserve=4096),
                      swift_witness_table=dict(address=0x30000), swift_metatype_table=dict(address=0x31000))
        if region:
            layout['swift_guest_records'] = dict(address=0x40000, reserve=4096)
        family = type('F', (), dict(read=lambda self, address, size: bytes([0x55, 0x48, 0x89, 0xe5, 0x41, 0x57]+[0x90]*(size-6))))()
        def relocate(command, **_):
            Path(command[5]).write_bytes(b'\xe9'+struct.pack('<i', int(command[3], 16)-int(command[2], 16)-5))
            Path(command[6]).write_bytes(b'\x55\x48\x89\xe5\x41\x57\xe9\0\0\0\0')
            return type('R', (), dict(stdout=json.dumps(dict(displaced=6))))()
        symbols = {'_hao_witness_lookup': 0x10000, '_hao_witness_runtime': 0x20000,
                   '_hao_tuple_lookup': 0x10040, '_hao_tuple_runtime': 0x20300,
                   '_hao_swmd_extension': 0x20f00}
        with tempfile.TemporaryDirectory() as temp, \
             patch.object(witness_runtime, 'profile', return_value=profile), \
             patch.object(witness_runtime, 'link', return_value=(b'\xc3'*64, symbols, ['link'])), \
             patch('dyld_rebuild.artifacts.helper', return_value=Path('/relocate')), \
             patch.object(witness_runtime.subprocess, 'run', side_effect=relocate):
            return witness_runtime.recipe(family, Path('/toolchain'), layout, Path(temp)/'recipe', tuples=True, guest_region_size=region)

    def test_tuple_family_fields(self):
        result = self.run_recipe(112)
        fields = [r['target'] for r in result['new_pointer_fields'] if 0x20300 <= r['address'] < 0x20328]
        self.assertEqual(fields, [0x31000, 0x2300, 0x2900, 0x1000, result['families']['tuple']['trampoline']])
        # The guest metadata provider header v2: magic, version 2, size 40, no map published, no region.
        self.assertEqual(result['guest_provider'], dict(version=2, address=0x20f00, offset=0x1ff00, size=40,
                                                        region_offset=0, region_size=0))
        data = bytes.fromhex(next(b['data'] for b in result['blobs'] if b['reservation'] == 'swift_runtime_data'))
        self.assertEqual(data[0xf00:0xf28], struct.pack('<QIIQQQ', 0x315056444d535748, 2, 40, 0, 0, 0))

    def test_provider_header_names_the_region(self):
        # A family with a guest-record region: offset from the cache base (0x1000), its size.
        result = self.run_recipe(112, region=64)
        self.assertEqual((result['guest_provider']['region_offset'], result['guest_provider']['region_size']),
                         (0x40000 - 0x1000, 64))
        data = bytes.fromhex(next(b['data'] for b in result['blobs'] if b['reservation'] == 'swift_runtime_data'))
        self.assertEqual(data[0xf00:0xf28], struct.pack('<QIIQQQ', 0x315056444d535748, 2, 40, 0, 0x3f000, 64))

    def test_another_entry_layout_is_refused(self):
        with self.assertRaisesRegex(Refusal, 'tuple cache entries differently'):
            self.run_recipe(104)


@unittest.skipUnless(os.environ.get('SWIFT_WITNESS_RUNTIME_TOOLCHAIN'), 'set SWIFT_WITNESS_RUNTIME_TOOLCHAIN for the compiled redirect')
class TupleCompiledRuntimeTests(unittest.TestCase):
    def test_compiled_tuple_redirect(self):
        toolchain = Path(os.environ['SWIFT_WITNESS_RUNTIME_TOOLCHAIN']).resolve()
        with tempfile.TemporaryDirectory() as temp:
            out = Path(temp); source = out/'test.c'; binary = out/'test'
            source.write_text(r'''
#include "swift-witness-runtime.h"
#include <assert.h>
#include <string.h>
static char base[1<<20], key[8];
static int table,heap,e0,e1;
static uintptr_t record[7]={0x301,2,0};
static unsigned lookups,originals;
static const void *lookup(const void *t,const void *k,size_t count,const void **rest) {
  lookups++; assert(t==&table && k==key && count==4);
  if (rest[0]==&e0 && rest[1]==&e1 && rest[2]==base+4 && rest[3]==base+0x04224596u) return record;
  return 0;
}
static __attribute__((swiftcall)) struct TupleResponse original(uintptr_t r,size_t f,const void *const *e,const char *l,const void *p) {
  (void)r;(void)f;(void)e;(void)l;(void)p; originals++; return (struct TupleResponse){&heap,0};
}
int main(void) {
  record[2]=(uintptr_t)"a b ";
  hao_tuple_runtime=(struct TupleRuntime){&table,lookup,key,base,(const void *)original};
  const void *elements[]={&e0,&e1};
  char temporary[8]; strcpy(temporary,"a b ");
  struct TupleResponse r=hao_tuple_lookup(0,2,elements,"a b ",0);
  assert(r.value==record && r.state==0 && originals==0);
  r=hao_tuple_lookup(0,2|0x10000,elements,temporary,0);                 // NonConstantLabels, another pointer
  assert(r.value==record && originals==0);
  r=hao_tuple_lookup(0,2,elements,"a c ",0);                            // other labels: another key
  assert(r.value==&heap && originals==1);
  r=hao_tuple_lookup(0,0,0,0,0);                                        // the empty tuple is static
  assert(r.value==&heap && originals==2 && lookups==3);
  return 0;
}
''')
            subprocess.run(['xcrun', 'clang', '-arch', 'x86_64', '-Wall', '-Wextra', '-Werror', '-I', str(ROOT/'tools'),
                            str(source), str(toolchain/'runtime.o'), '-o', str(binary)], check=True, capture_output=True)
            subprocess.run(['codesign', '-s', '-', str(binary)], check=True, capture_output=True)
            subprocess.run([str(binary)], check=True, timeout=15)

    @unittest.skipUnless(os.environ.get('SWIFT_RUNTIME_TEST_CACHE'), 'set SWIFT_RUNTIME_TEST_CACHE to a 26B131 x86_64 family')
    def test_target_tuple_entry_profile_and_relocation(self):
        from dyld_rebuild.loader_generation import LoaderFamily
        from dyld_rebuild.witness_runtime import profile, recipe
        family = LoaderFamily(Path(os.environ['SWIFT_RUNTIME_TEST_CACHE']))
        try:
            p = profile(family)
            self.assertEqual(p['tuple_entry_prefix'], 112)
            address = (p['entry']+0x100000+4095) & ~4095
            layout = {name: dict(address=address+offset, reserve=16384 if name == 'swift_runtime_code' else 4096)
                      for name, offset in (('swift_runtime_code', 0), ('swift_runtime_data', 0x4000),
                                           ('swift_witness_table', 0x5000), ('swift_metatype_table', 0x6000))}
            with tempfile.TemporaryDirectory() as temp, patch('dyld_rebuild.artifacts.helper', return_value=None):
                result = recipe(family, Path(os.environ['SWIFT_WITNESS_RUNTIME_TOOLCHAIN']), layout, Path(temp)/'recipe',
                                metatypes=True, objc_wrappers=True, existentials=True, functions=True, tuples=True)
            edit = next(e for e in result['byte_edits'] if e['address'] == p['tuple_entry'])
            self.assertEqual(family.read(edit['address'], len(bytes.fromhex(edit['before']))), bytes.fromhex(edit['before']))
            self.assertEqual(len(result['families']), 13)
        finally:
            family.close()


if __name__ == '__main__':
    unittest.main()
