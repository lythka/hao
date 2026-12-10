import copy
import json
from pathlib import Path
import sys
import types
import unittest

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT / 'src'))
from dyld_rebuild import guest_region, runtime_abi as ra


SNAP = json.loads((ROOT / 'tools/hao/runtime-abi.json').read_text())
HEADER = (ROOT / 'tools/hao/swmd_provider.h').read_text()
_PROVIDER = SNAP['abi']['include/hao/swmd_provider.h']
VERSION = int(_PROVIDER['macros']['HAO_SWMD_PROVIDER_VERSION'])      # the recorded runtime's, not a constant
PROVIDER_SIZE = sum({'uint32_t': 4}.get(t, 8) * n for t, _, n in _PROVIDER['structs']['hao_swmd_provider'])
SOURCE = (ROOT / 'tools/hao/swmd_provider.c').read_text()


def vendored(header=HEADER, source=SOURCE):
    return lambda p: header if p.endswith('.h') else source


def producer(**changes):
    """guest_region with some constants replaced."""
    gr = types.SimpleNamespace(**{k: getattr(guest_region, k) for k in dir(guest_region) if not k.startswith('__')})
    for k, v in changes.items():
        setattr(gr, k, v)
    return gr


class RuntimeAbiTests(unittest.TestCase):
    def test_tree_equals_recorded_runtime(self):
        snap, diffs = ra.check()
        self.assertEqual(diffs, [])
        self.assertEqual(len(snap['commit']), 40)

    def test_comment_and_whitespace_changes_are_not_drift(self):
        header = HEADER.replace('/* Vendored', '/* A different comment.\n * Vendored').replace(
            'uint32_t version, size;', 'uint32_t   version,  size;  // both 32 bits')
        self.assertEqual(ra.compare_vendored(SNAP, vendored(header)), [])

    def test_field_type_drift_is_named(self):
        header = HEADER.replace('uint32_t version, size;', 'uint64_t version; uint32_t size;')
        diffs = ra.compare_vendored(SNAP, vendored(header))
        self.assertIn('tools/hao/swmd_provider.h hao_swmd_provider.version: runtime uint32_t at 8, 4 bytes; '
                      'here uint64_t at 8, 8 bytes', diffs)
        self.assertTrue(any('hao_swmd_provider.head: runtime pointer at 16' in d for d in diffs), diffs)
        size = PROVIDER_SIZE
        self.assertIn(f'tools/hao/swmd_provider.h hao_swmd_provider: size runtime {size}, here {size + 8}', diffs)

    def test_new_field_macro_and_prototype_drift_are_named(self):
        header = (HEADER.replace('uint64_t region_offset, region_size;', 'uint64_t region_offset, region_size, x;')
                  .replace(f'#define HAO_SWMD_PROVIDER_VERSION {VERSION}u', f'#define HAO_SWMD_PROVIDER_VERSION {VERSION + 1}u')
                  .replace('size_t count,\n', 'uint32_t count,\n'))
        diffs = ra.compare_vendored(SNAP, vendored(header))
        self.assertIn(f"tools/hao/swmd_provider.h macro HAO_SWMD_PROVIDER_VERSION: runtime {VERSION}, here {VERSION + 1}",
                      diffs)
        self.assertTrue(any(d.startswith('tools/hao/swmd_provider.h hao_swmd_provider.x: not in the runtime')
                            for d in diffs), diffs)
        self.assertTrue(any(d.startswith('tools/hao/swmd_provider.h prototype hao_swmd_provider_find: runtime')
                            for d in diffs), diffs)

    def test_function_body_drift_is_named(self):
        source = SOURCE.replace('return', 'return  /* same */', 1)
        self.assertEqual(ra.compare_vendored(SNAP, vendored(source=source)), [])
        source = SOURCE.replace('HAO_SWMD_PROVIDER_ENTRY_MAX', 'HAO_SWMD_PROVIDER_MAP_MAX', 1)
        self.assertNotEqual(source, SOURCE)
        diffs = ra.compare_vendored(SNAP, vendored(source=source))
        self.assertEqual(len(diffs), 1, diffs)
        self.assertRegex(diffs[0], r'^tools/hao/swmd_provider.c function hao_swmd_provider_\w+: body differs$')

    def test_producer_constant_drift_is_named(self):
        self.assertEqual(ra.compare_producer(SNAP, producer()), [])
        diffs = ra.compare_producer(SNAP, producer(GUEST=24, REGION_VERSION=2, SIDECAR_NAME='x'))
        self.assertIn('guest_region GUEST (offsetof hao_swmd_graph_header.base.identity.guest): runtime 16, here 24',
                      diffs)
        self.assertIn('guest_region REGION_VERSION (HAO_SWMD_REGION_VERSION): runtime 1, here 2', diffs)
        self.assertIn("guest_region SIDECAR_NAME (sidecar reader): runtime 'hao-cache-provider', here 'x'", diffs)

    def test_producer_struct_drift_is_named_by_runtime_field(self):
        import struct
        diffs = ra.compare_producer(SNAP, producer(INDEX=struct.Struct('<16s20sIIQQQ')))
        self.assertTrue(any('guest_region INDEX field 4 (hao_swmd_region_index.reserved): runtime offset 44 size 4, '
                            'here offset 44 size 8' in d for d in diffs), diffs)
        self.assertIn('guest_region INDEX: size runtime 72 (sizeof hao_swmd_region_index), here 68', diffs)

    def test_runtime_drift_reaches_the_producer(self):
        """A runtime that widens a region header field: the recorded ABI changes and the producer check fails."""
        snap = copy.deepcopy(SNAP)
        fields = snap['abi']['include/hao/swmd_region.h']['structs']['hao_swmd_region_header']
        fields[fields.index(['uint32_t', 'entries', 1])] = ['uint64_t', 'entries', 1]
        diffs = ra.compare_producer(snap, producer())
        self.assertTrue(any('hao_swmd_region_header.entries' in d for d in diffs), diffs)
        self.assertTrue(ra.compare_snapshots(snap, SNAP))

    def test_snapshot_compare_names_struct_fields_across_headers(self):
        snap = copy.deepcopy(SNAP)
        fields = snap['abi']['include/hao/swmd.h']['structs']['hao_swmd_identity']
        fields[-1] = ['uint64_t', 'hash_type', 1]
        diffs = ra.compare_snapshots(snap, SNAP)
        self.assertTrue(any(d.startswith('include/hao/swmd_graph.h hao_swmd_graph_header.base.identity.hash_type')
                            for d in diffs), diffs)

    def test_command_exit_codes(self):
        import contextlib, io
        with contextlib.redirect_stdout(io.StringIO()) as out:
            self.assertEqual(ra.main([]), 0)
        self.assertIn('equal', out.getvalue())
        with self.assertRaises(SystemExit):
            with contextlib.redirect_stderr(io.StringIO()):
                ra.main(['--write'])

    def test_sidecar_reader_must_be_found(self):
        inc = 'struct { char magic[8]; uint32_t version, size; } side; "%shao-cache-provider" ' \
              'memcmp(side.magic,"HAOCACHE",8) side.version!=1'
        self.assertEqual(ra._sidecar(inc)['fields'][1], ['uint32_t', 'version', 1])
        with self.assertRaises(ra.AbiError):
            ra._sidecar(inc.replace('side;', 'other;'))

    def test_layout_and_struct_formats(self):
        structs = {'a': [('uint8_t', 'x', 1), ('uint64_t', 'y', 1), ('uint32_t', 'z', 1)]}
        self.assertEqual(ra.layout(structs, 'a'), (24, 8, [('x', 'uint8_t', 0, 1), ('y', 'uint64_t', 8, 8),
                                                           ('z', 'uint32_t', 16, 4)]))
        self.assertEqual(ra.py_rows('<8sIQ'), [(0, 8, 's'), (8, 4, 'I'), (12, 8, 'Q')])


if __name__ == '__main__':
    unittest.main()
