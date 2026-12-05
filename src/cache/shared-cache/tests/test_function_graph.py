"""Function types (KINDS.md): capture rows -> catalog -> relocated allocation -> installed readback, the key with
scalar words, the eight redirects and the extended entry's thrown-error normalization, and the replay verdict.
Fixtures only; compiled checks are gated."""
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
from dyld_rebuild.swift_kinds import constructor_keyed, function_layout
from dyld_rebuild.witness_graph import replay_kind, replay_summary
import test_swift_graph as fixtures

ESCAPING, PARAM_FLAGS, GLOBAL_ACTOR, EXTENDED = 0x04000000, 0x02000000, 0x10000000, 0x80000000
# (Wrapper) -> Int-like: one parameter that is another record, an image-backed result.
FUNCTION = dict(node=0x8000, status='captured', name='ySo8NSObjectCc', owner='/swift', abi_family='function',
                metadata_kind=0x302, canonical=True, key=[0x6300],
                full_metadata=[0, 0x6200, 0x302, ESCAPING | 1, 0x6110, 0x8200])
WRAPPER = dict(node=0x8200, status='captured', name='So8NSObjectC', owner='/swift', abi_family='objc-class-wrapper',
               metadata_kind=0x305, canonical=True, key=[0x6310, 0x6120], full_metadata=[0, 0x6200, 0x305, 0x6120])


def rich(ext=0):
    """One parameter with flags 0x80, a global actor and extended flags: every optional trailing field but two."""
    flags = 1 | PARAM_FLAGS | GLOBAL_ACTOR | EXTENDED
    node = copy.deepcopy(FUNCTION)
    node['full_metadata'] = [0, 0x6200, 0x302, flags, 0x6110, 0x6130, 0x80, 0x6140, ext]
    return node


class FunctionGraphTests(unittest.TestCase):
    def fixture(self, *nodes):
        f = fixtures.SwiftGraphTests(); f.setUp()
        f.refs.base = 0x1000          # scalar key words are cache offsets
        events = copy.deepcopy(f.capture)
        events[2:3] = [copy.deepcopy(n) for n in nodes or (WRAPPER, FUNCTION)]
        return f, events

    def normalize(self, f, events):
        with patch('dyld_rebuild.swift_metadata.References', return_value=f.refs), \
             patch('dyld_rebuild.swift_metadata.pointer_entries', return_value=({}, f.roots)):
            return normalize_graph(f.recipe, events, f.family, f.base, witness_closures=True)

    def allocate(self, f, catalog):
        with patch('dyld_rebuild.swift_metadata.References', return_value=f.refs), \
             patch('dyld_rebuild.swift_metadata.pointer_entries', return_value=({}, f.roots)):
            return materialize_dependencies(catalog, f.family, 0x3000)

    def test_layout_follows_trailing_objects(self):
        self.assertEqual(function_layout(2), dict(count=2, result=16, params=24, end=40))
        self.assertEqual(function_layout(1 | PARAM_FLAGS | GLOBAL_ACTOR | EXTENDED),
                         dict(count=1, result=16, params=24, param_flags=32, global_actor=40, extended=48, end=52))
        self.assertEqual(function_layout(3 | PARAM_FLAGS | 0x08000000)['differentiability'], 64)

    def test_function_exports_and_relocates_with_its_parameter_record(self):
        f, events = self.fixture()
        catalog, report = self.normalize(f, events)
        self.assertEqual(report['included'], 1)
        node = next(r for r in catalog['records'] if r.get('record_kind') == 'function')
        wrapper = next(r for r in catalog['records'] if r.get('record_kind') == 'objc-class-wrapper')
        self.assertTrue(node['key'][0]['executable'])
        self.assertEqual(node['key'][1], dict(scalar=ESCAPING | 1))
        self.assertEqual(node['key'][3], dict(owned=wrapper['id']))
        self.assertEqual([p['offset'] for p in node['pointers']], [8, 32, 40])
        result = self.allocate(f, catalog)
        rows = {r['abi_family']: r for r in result['records'] if 'abi_family' in r}
        fields = {r['address']: r['target'] for r in result['pointers']}
        function, objc = rows['function'], rows['objc-class-wrapper']
        self.assertEqual(fields[function['address']+24], objc['address'])
        self.assertEqual(fields[function['address']+16], 0x1110)
        self.assertIn((0x300, ESCAPING | 1, 0x110, objc['address']-0x1000), result['metatype_entries'])
        self.assertEqual(replay_kind(function), 5)

    def test_optional_fields_enter_the_key_in_order(self):
        f, events = self.fixture(rich())
        catalog, _ = self.normalize(f, events)
        node = next(r for r in catalog['records'] if r.get('record_kind') == 'function')
        flags = 1 | PARAM_FLAGS | GLOBAL_ACTOR | EXTENDED
        self.assertEqual(node['key'][1:2] + node['key'][4:5] + node['key'][6:], [dict(scalar=flags), dict(scalar=0x80), dict(scalar=0)])
        self.assertEqual([p['offset'] for p in node['pointers']], [8, 32, 40, 56])
        result = self.allocate(f, catalog)
        self.assertIn((0x300, flags, 0x110, 0x130, 0x80, 0x140, 0), result['metatype_entries'])
        function = next(r for r in result['records'] if r.get('abi_family') == 'function')
        self.assertEqual(struct.unpack_from('<I', result['data'], function['address']-0x3000+32)[0], 0x80)

    def test_typed_throws_bad_extent_and_unbacked_rows_are_refused(self):
        cases = [rich(ext=1)]                                                      # typed throws
        for field, value in (('canonical', False), ('metadata_kind', 0x303),
                             ('full_metadata', [0, 0x6200, 0x302, ESCAPING | 2, 0x6110, 0x8200]),   # extent
                             ('full_metadata', [0, 0xf000, 0x302, ESCAPING | 1, 0x6110, 0x8200]),   # heap witnesses
                             ('key', [0x6300, 0x6110])):
            node = copy.deepcopy(FUNCTION); node[field] = value; cases.append(node)
        for node in cases:
            with self.subTest(node=node['full_metadata'], key=node['key']):
                f, events = self.fixture(WRAPPER, node)
                _, report = self.normalize(f, events)
                self.assertEqual(report['included'], 0)

    def test_installed_function_checks_flags_and_edges(self):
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
            function = next(r for r in installed if r.get('abi_family') == 'function')
            fields[function['address']+16] += 8
            with self.assertRaisesRegex(Refusal, 'function type differs'):
                records(catalog, f.family)

    def test_installer_redirects_all_function_entries(self):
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
        self.assertEqual((kwargs['functions'], kwargs['objc_wrappers'], kwargs['existentials']), (True, True, False))
        self.assertEqual(len(installed['functions']), 1)
        self.assertFalse(any(constructor_keyed(r) for r in installed['records']))


class FunctionReplayVerdictTests(unittest.TestCase):
    layout = dict(records=[dict(kind='metadata', abi_family='function', key=[1, 2], address=3)])
    footer = dict(complete=True, metadata_requests=1, metadata_names=1, witness_requests=0, ordinary_requests=0,
                  ordinary_adopted=0, failures=0, installed=False)

    def events(self, summary, **footer):
        return [dict(begin=0, kind=5), dict(record=0, direct=True, ordinary=None),
                dict(function_summary=True, **summary), dict(self.footer, **footer)]

    def test_function_summary_gates_completion(self):
        good = dict(requests=1, resolved=1, entries=1, argument_aliases=0, policy_served=None)
        self.assertTrue(replay_summary(self.layout, self.events(good))['complete'])
        for field in ('requests', 'resolved', 'entries'):
            with self.subTest(field=field):
                self.assertFalse(replay_summary(self.layout, self.events(dict(good, **{field: 0})))['complete'])
        runtime = dict(runtime_policy=True, policy_disabled_fallback=True)
        self.assertTrue(replay_summary(self.layout, self.events(dict(good, policy_served=True), **runtime))['complete'])
        self.assertFalse(replay_summary(self.layout, self.events(dict(good, policy_served=False), **runtime))['complete'])


class FunctionRuntimeRecipeTests(unittest.TestCase):
    def test_eight_redirects_share_one_key_anchor(self):
        from dyld_rebuild import witness_runtime
        entries = {name: 0x2800 + 0x40 * i for i, (name, _) in enumerate(witness_runtime.FUNCTION_ENTRIES)}
        profile = dict(base=0x1000, cache_uuid='u', entry=0x2000, metatype_entry=0x2100, objc_wrapper_entry=0x2200,
                       existential_entry=0x2700, function_entries=entries, never_descriptor=0x4100,
                       error_protocol=0x4200, lookup=0x2300, once=0x5000, initialize=0x2400, mode=0x5008,
                       state=0x5010, metadata_lookup=0x2500, override_callback=0x2600)
        layout = dict(swift_runtime_code=dict(address=0x10000, reserve=8192), swift_runtime_data=dict(address=0x20000, reserve=4096),
                      swift_witness_table=dict(address=0x30000), swift_metatype_table=dict(address=0x31000))
        family = type('F', (), dict(read=lambda self, address, size: bytes([0x55, 0x48, 0x89, 0xe5, 0x41, 0x57]+[0x90]*(size-6))))()
        def relocate(command, **_):
            Path(command[5]).write_bytes(b'\xe9'+struct.pack('<i', int(command[3], 16)-int(command[2], 16)-5))
            Path(command[6]).write_bytes(b'\x55\x48\x89\xe5\x41\x57\xe9\0\0\0\0')
            return type('R', (), dict(stdout=json.dumps(dict(displaced=6))))()
        symbols = {'_hao_witness_lookup': 0x10000, '_hao_witness_runtime': 0x20000,
                   '_hao_swmd_extension': 0x20f00}
        for i, (name, _) in enumerate(witness_runtime.FUNCTION_ENTRIES):
            symbols['_hao_'+name+'_lookup'] = 0x10100 + 0x10 * i
            symbols['_hao_'+name+'_runtime'] = 0x20100 + 0x40 * i
        with tempfile.TemporaryDirectory() as temp, \
             patch.object(witness_runtime, 'profile', return_value=profile), \
             patch.object(witness_runtime, 'link', return_value=(b'\xc3'*64, symbols, ['link'])), \
             patch('dyld_rebuild.artifacts.helper', return_value=Path('/relocate')), \
             patch.object(witness_runtime.subprocess, 'run', side_effect=relocate):
            result = witness_runtime.recipe(family, Path('/toolchain'), layout, Path(temp)/'recipe', functions=True)
        self.assertEqual({e['address'] for e in result['byte_edits']} - {0x2000}, set(entries.values()))
        for i, (name, _) in enumerate(witness_runtime.FUNCTION_ENTRIES):
            config = 0x20100 + 0x40 * i
            fields = [r['target'] for r in result['new_pointer_fields'] if config <= r['address'] < config + 0x38]
            self.assertEqual(fields, [0x31000, 0x2300, entries['function'], 0x1000,
                                      result['families'][name]['trampoline'], 0x4100, 0x4200])


@unittest.skipUnless(os.environ.get('SWIFT_WITNESS_RUNTIME_TOOLCHAIN'), 'set SWIFT_WITNESS_RUNTIME_TOOLCHAIN for the compiled redirect')
class FunctionCompiledRuntimeTests(unittest.TestCase):
    def test_compiled_function_redirects(self):
        toolchain = Path(os.environ['SWIFT_WITNESS_RUNTIME_TOOLCHAIN']).resolve()
        with tempfile.TemporaryDirectory() as temp:
            out = Path(temp); source = out/'test.c'; binary = out/'test'
            source.write_text(r'''
#include "swift-witness-runtime.h"
#include <assert.h>
static char base[1<<20], key[8];
static int table,prebuilt,heap,result,param,actor;
static uintptr_t never[2]={0x201,0}, error_existential[3]={0x303,0x81000001ull|(1ull<<32),0};
static int error_protocol, never_descriptor;
static unsigned lookups,originals;
static const void *expect[64]; static size_t expected;
static const void *lookup(const void *t,const void *k,size_t count,const void **rest) {
  lookups++; assert(t==&table && k==key);
  if (count!=expected) return 0;
  for (size_t i=0;i<count;i++) if (rest[i]!=expect[i]) return 0;
  return &prebuilt;
}
static const void *o4(uintptr_t f,const void *const *p,const uint32_t *pf,const void *r) { (void)f;(void)p;(void)pf;(void)r; originals++; return &heap; }
static const void *o1(uintptr_t f,const void *a,const void *r) { (void)f;(void)a;(void)r; originals++; return &heap; }
static const void *o8(uintptr_t f,uintptr_t d,const void *const *p,const uint32_t *pf,const void *r,const void *a,uint32_t e,const void *t) {
  (void)f;(void)d;(void)p;(void)pf;(void)r;(void)a;(void)e;(void)t; originals++; return &heap; }
int main(void) {
  never[1]=(uintptr_t)&never_descriptor; error_existential[2]=(uintptr_t)&error_protocol;
  struct FunctionRuntime c={&table,lookup,key,base,0,&never_descriptor,&error_protocol};
  hao_function_runtime=c; hao_function_runtime.original=(const void *)o4;
  hao_function1_runtime=c; hao_function1_runtime.original=(const void *)o1;
  hao_function_extended_runtime=c; hao_function_extended_runtime.original=(const void *)o8;
  // (param) -> result, escaping: base + flags, result, param.
  uintptr_t flags=0x04000001; const void *params[]={&param};
  expected=3; expect[0]=base+flags; expect[1]=&result; expect[2]=&param;
  assert(hao_function_lookup(flags,params,0,&result)==&prebuilt);
  assert(hao_function1_lookup(flags,&param,&result)==&prebuilt);           // another entry, the same key
  assert(hao_function_extended_lookup(flags,0,params,0,&result,0,0,0)==&prebuilt);
  assert(originals==0);
  assert(hao_function1_lookup(flags|0x02000000,&param,&result)==&heap);    // flags it cannot read: original
  // throws(Never) is the non-throwing type; throws(any Error) is untyped throws.
  assert(hao_function_extended_lookup(flags|0x01000000|0x80000000,0,params,0,&result,0,1,never)==&prebuilt);
  expected=3; expect[0]=base+(flags|0x01000000);
  assert(hao_function_extended_lookup(flags|0x01000000|0x80000000,0,params,0,&result,0,1,error_existential)==&prebuilt);
  unsigned before=lookups;
  assert(hao_function_extended_lookup(flags|0x01000000|0x80000000,0,params,0,&result,0,1,&actor)==&heap);  // typed
  assert(lookups==before);
  // global actor and parameter flags join the key in order.
  uintptr_t rich=0x04000001|0x02000000|0x10000000; uint32_t pf[]={0x80};
  expected=5; expect[0]=base+rich; expect[1]=&result; expect[2]=&param; expect[3]=base+0x80; expect[4]=&actor;
  assert(hao_function_extended_lookup(rich,0,params,pf,&result,&actor,0,0)==&prebuilt);
  return 0;
}
''')
            subprocess.run(['xcrun', 'clang', '-arch', 'x86_64', '-Wall', '-Wextra', '-Werror', '-I', str(ROOT/'tools'),
                            str(source), str(toolchain/'runtime.o'), '-o', str(binary)], check=True, capture_output=True)
            subprocess.run(['codesign', '-s', '-', str(binary)], check=True, capture_output=True)
            subprocess.run([str(binary)], check=True, timeout=15)

    @unittest.skipUnless(os.environ.get('SWIFT_RUNTIME_TEST_CACHE'), 'set SWIFT_RUNTIME_TEST_CACHE to a 26B131 x86_64 family')
    def test_target_function_entries_are_relocated_without_mutating_cache(self):
        from dyld_rebuild.loader_generation import LoaderFamily
        from dyld_rebuild.witness_runtime import profile, recipe
        family = LoaderFamily(Path(os.environ['SWIFT_RUNTIME_TEST_CACHE']))
        try:
            p = profile(family)
            address = (p['entry']+0x100000+4095) & ~4095
            layout = {name: dict(address=address+offset, reserve=16384 if name == 'swift_runtime_code' else 4096)
                      for name, offset in (('swift_runtime_code', 0), ('swift_runtime_data', 0x4000),
                                           ('swift_witness_table', 0x5000), ('swift_metatype_table', 0x6000))}
            with tempfile.TemporaryDirectory() as temp, patch('dyld_rebuild.artifacts.helper', return_value=None):
                result = recipe(family, Path(os.environ['SWIFT_WITNESS_RUNTIME_TOOLCHAIN']), layout, Path(temp)/'recipe',
                                metatypes=True, objc_wrappers=True, existentials=True, functions=True)
            addresses = {e['address'] for e in result['byte_edits']}
            self.assertTrue(set(p['function_entries'].values()) <= addresses)
            for edit in result['byte_edits']:
                before = bytes.fromhex(edit['before'])
                self.assertEqual(family.read(edit['address'], len(before)), before)
            self.assertLessEqual(len(bytes.fromhex(result['blobs'][0]['data'])), 16384)
        finally:
            family.close()


if __name__ == '__main__':
    unittest.main()
