"""metal-adapter: abi.py's layout logic, the private-struct translation table it generates (layouts.inc), the drivers'
Metal binds (ivars.inc, driver-abi) and, with a built bundle, the shim's translation of real 27 descriptors under
Rosetta.
python3.14 -I -B -m unittest discover -s src/metal/adapter/tests
METAL_ADAPTER_METALOLD=PATH/MetalOld.dylib METAL_ADAPTER_METAL27=OUT/work/Metal27.cut[:OTHER_BUILD/work/Metal27.cut] \
METAL_ADAPTER_PSP=PATCHER_SUPPORT_PKG METAL_ADAPTER_BUNDLE=OUT/metal27-adapter-test \
    python3.14 -I -B -m unittest discover -s src/metal/adapter/tests

Without Apple binaries: abi.py's parser, layout and field mapping on small encodings written here.
layouts.inc carries Apple's encodings, so it is never committed: with METAL_ADAPTER_METALOLD and
METAL_ADAPTER_METAL27 (the hash-checked inputs make.py uses) it is generated into a temporary folder, recomputed
from the two encodings it carries, and its bit positions are checked against what the getters of both binaries read
(read off their disassembly once, below). With METAL_ADAPTER_BUNDLE (needs Xcode and Rosetta): descriptors made through 27's public API are read through the
shim twice, as an ordinary caller (27's struct) and from a dylib in a folder named like the driver bundle (the
MetalOld-layout copy), and every value the driver reads is checked at MetalOld's offset; the copy is reused, made once
when eight threads read a new descriptor at once, never seen half written, and a write into it is reported.
METAL_ADAPTER_METAL27 may name several pinned cuts (':'): each gets the same checks, their tables must be equal, and
the in-process compiler flip's pattern must match once in each, at the offset inputs.json records.
With METAL_ADAPTER_PSP (OCLP's PatcherSupportPkg 2.0.5, mounted): src/ivars.inc is what make.py ivars makes from the
pinned importers, the 11.7.10 HD 4000 driver's private-struct readers are the ones listed below (no compute pipeline
descriptor among them) and take every struct const; with METAL_ADAPTER_METAL27 too, driver-abi finds no error."""
import json
import os
from pathlib import Path
import re
import runpy
import shutil
import subprocess
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
TOOL = HERE.parent
ABI = runpy.run_path(str(TOOL / 'abi.py'))
MAKE = runpy.run_path(str(TOOL / 'make.py'))
_INC = {}
PINNED_CUTS = {b['metal27']['cut_sha256']: name for name, b in MAKE['BUILDS'].items()}


def cuts():
    """{build: path} of the env-provided Metal cuts (METAL_ADAPTER_METAL27, ':'-separated), each a pinned build's."""
    res = {}
    for c in os.environ['METAL_ADAPTER_METAL27'].split(':'):
        build = PINNED_CUTS.get(MAKE['sha'](c))
        if not build:
            raise AssertionError(f'{c} is no pinned build\'s Metal cut (inputs.json)')
        res[build] = c
    return res


def inc(build=None):
    """layouts.inc generated as make.py does (layout_donors) from the env-provided MetalOld, with
    METAL_ADAPTER_PSP every donor, and a Metal cut (each checked against inputs.json)"""
    build = build or sorted(cuts())[0]
    if build not in _INC:
        old, new = os.environ['METAL_ADAPTER_METALOLD'], cuts()[build]
        if MAKE['sha'](old) != MAKE['INPUTS']['metalold']['sha256']:
            raise AssertionError(f'{old} is not the MetalOld in inputs.json')
        psp = os.environ.get('METAL_ADAPTER_PSP')
        if psp:
            MAKE['check_psp'](psp)
        with tempfile.TemporaryDirectory() as t:
            out = Path(t, 'layouts.inc')
            subprocess.run(['python3.14', '-I', str(TOOL / 'abi.py'), 'layouts', new,
                            *(f'{n}={p}' for n, p in MAKE['layout_donors'](old, psp)), '--out', str(out)],
                           check=True, capture_output=True)
            _INC[build] = out.read_text()
    return _INC[build]


def c_unquote(s):
    return s[1:-1].replace('\\"', '"').replace('\\\\', '\\')


def tables(text=None):
    """{donor: {struct: {'k', 'class', 'sel', 'osize', 'nsize', 'nenc', 'oenc', 'fields': {name: (oo, os, ob, ow, no, ns, nb,
    nw, cv)}}}}, every DONOR row a key (an empty dict: nothing of it moved)"""
    text = text if text is not None else inc()
    out = {c_unquote(d): {} for d in re.findall(r'^DONOR\(("(?:[^"\\]|\\.)*")\)$', text, re.M)}
    q = r'("(?:[^"\\]|\\.)*")'
    for m in re.finditer(r'LAYOUT_BEGIN\((\d+), (\w+), (\w+), (\w+), (\d+), (\d+), ' + q + r',\s*' + q + r', ' + q +
                         r'\)(.*?)LAYOUT_END\((\d+)\)', text, re.S):
        fields = {}
        for f in re.finditer(r'FIELD\(("(?:[^"\\]|\\.)*"), (-?\d+), (-?\d+), (-?\d+), (-?\d+), (-?\d+), (-?\d+), (-?\d+), (-?\d+), (-?\d+)\)', m.group(10)):
            fields[c_unquote(f.group(1))] = tuple(int(f.group(k)) for k in range(2, 11))
        assert m.group(1) == m.group(11)
        out[c_unquote(m.group(9))][m.group(4)] = {
            'k': int(m.group(1)), 'class': m.group(2), 'sel': m.group(3), 'osize': int(m.group(5)), 'nsize': int(m.group(6)),
            'nenc': c_unquote(m.group(7)), 'oenc': c_unquote(m.group(8)), 'fields': fields}
    return out


def table(text=None, donor='306.3.5'):
    """one donor's tables: {struct: ...} as tables() gives them"""
    return tables(text)[donor]


# What each binary's getter reads, from its disassembly (MetalOld: OCLP 13.2.1-25, 27: 26B131 Metal 383.1), as
# (struct offset, bit, bits) of the private struct; byte fields as (offset, None, None).
GETTERS_OLD = {
    'MTLRenderPipelineDescriptorPrivate': {'alphaToCoverageEnabled': (208, 0, 1), 'rasterizationEnabled': (208, 2, 1),
                                           'rasterSampleCount': (168, None, None), 'vertexDescriptor': (256, None, None)},
    'MTLRenderPipelineAttachmentDescriptorPrivate': {'pixelFormat': (0, 36, 28), 'writeMask': (0, 27, 4),
                                                     'destinationAlphaBlendFactor': (0, 22, 5)},
}
GETTERS_27 = {
    'MTLRenderPipelineDescriptorPrivate': {'alphaToCoverageEnabled': (224, 0, 2), 'alphaToOneEnabled': (224, 2, 2),
                                           'rasterizationEnabled': (224, 4, 1), 'alphaTestFunc': (224, 25, 3),
                                           'logicOp': (224, 32, 4), 'logicOpEnabled': (224, 36, 1),
                                           'forceSoftwareVertexFetch': (224, 38, 1),
                                           'meshThreadgroupSizeIsMultipleOfThreadExecutionWidth': (224, 40, 1)},
    'MTLRenderPipelineAttachmentDescriptorPrivate': {'blendingEnabled': (0, 0, 2), 'writeMask': (0, 32, 5),
                                                     'destinationAlphaBlendFactor': (0, 23, 5), 'pixelFormat': (0, 42, 22)},
}
# where the driver reads (11.7.10 MTLIGRenderPipelineState generate3DStateWM: byte 0xd0 bit 2; generate3DStateVF and
# vertexFunctionKey...: 0x100 = the vertex descriptor; 3DStateTE: 0x58 = tessellationPartitionMode)
DRIVER_READS = {'MTLRenderPipelineDescriptorPrivate': {'rasterizationEnabled': (0xd0, 2, 1),
                                                       'vertexDescriptor': (0x100, None, None),
                                                       'tessellationPartitionMode': (0x58, None, None)}}


# Metal 263.8 (OCLP's 12.5 drivers' donor) and 27 (26B131 and 26C62), the compute pipeline's getters, from their
# disassembly: 263.8 reads self + _private + N (the dylib's symbols), 27 reads self + 16 + N (_private at 16): the
# struct offset N of each field
GETTERS_263_COMPUTE = {'buffers': 40, 'supportIndirectCommandBuffers': 72, 'textureWriteRoundingMode': 80,
                       'linkedFunctions': 136, 'maxStackCallDepth': 144, 'supportAddingBinaryFunctions': 152}
GETTERS_27_COMPUTE = {'buffers': 48, 'supportIndirectCommandBuffers': 80, 'textureWriteRoundingMode': 104,
                      'linkedFunctions': 160, 'maxStackCallDepth': 168, 'supportAddingBinaryFunctions': 176}
# where 12.5 drivers read the compute pipeline's struct (SKL computeFunctionKeyWithComputePipelineDescriptor: 0x20, the
# driver compiler options; X5000 GFX9_MtlComputePipelineState init: 0x8 the compute function, 0x88 the linked
# functions, which 27 moved to 160: 27's 136 is pluginData)
DRIVER_READS_263 = {'MTLComputePipelineDescriptorPrivate': {'driverCompilerOptions': 0x20, 'computeFunction': 0x8,
                                                            'linkedFunctions': 0x88}}


HAVE_INPUTS = bool(os.environ.get('METAL_ADAPTER_METALOLD') and os.environ.get('METAL_ADAPTER_METAL27'))


class Synthetic(unittest.TestCase):
    """abi.py on encodings written here (the same shapes as Metal's: objects, unions, 32-bit bitfield runs)."""
    OLD = ('{S="obj"@"NSObject""count"Q"flag"c""(?="a"Q"b"Q)""(?="hash"[2I]""{?="on"b1"mode"b3"wide"b30"tail"b2})'
           '"ptr"^v"fn"^?"name"@"<Proto>""small"s"last"Q}')
    NEW = ('{S="obj"@"NSObject""count"Q"flag"c"inserted"q""(?="a"Q"b"Q)""(?="hash"[2I]""{?="on"b2"mode"b3"wide"b30"tail"b2})'
           '"ptr"^v"fn"^?"name"@"<Proto>""small"s"last"Q"added"Q}')

    def leaves(self, enc):
        name, size, leaves = ABI['struct_layout'](enc)
        return name, size, {p: (o, s, b, w) for p, o, s, b, w in leaves}

    def test_layout(self):
        name, size, f = self.leaves(self.OLD)
        self.assertEqual(name, 'S')
        self.assertEqual(f['obj'], (0, 8, 0, 0))
        self.assertEqual(f['flag'], (16, 1, 0, 0))
        self.assertEqual(f['a'], (24, 8, 0, 0))
        self.assertEqual(f['b'], (24, 8, 0, 0))          # union members share their offset
        self.assertEqual(f['hash'], (32, 8, 0, 0))
        self.assertEqual(f['on'], (32, 0, 0, 1))
        self.assertEqual(f['mode'], (32, 0, 1, 3))
        self.assertEqual(f['wide'], (32, 0, 32, 30))     # 4 + 30 would cross bit 32: starts the next 32-bit unit
        self.assertEqual(f['tail'], (32, 0, 62, 2))
        self.assertEqual(f['ptr'], (40, 8, 0, 0))
        self.assertEqual(f['fn'], (48, 8, 0, 0))
        self.assertEqual(f['name'], (56, 8, 0, 0))       # @"<Proto>" is a type, not the next field's name
        self.assertEqual(f['small'], (64, 2, 0, 0))
        self.assertEqual(f['last'], (72, 8, 0, 0))
        self.assertEqual(size, 80)

    def test_fieldmap(self):
        sname, osize, nsize, fields, moved = ABI['fieldmap'](self.OLD, self.NEW)
        self.assertTrue(moved)
        self.assertEqual((sname, osize, nsize), ('S', 80, 96))
        f = {p: (o, s, b, w, no, ns, nb, nw) for p, o, s, b, w, no, ns, nb, nw in fields}
        self.assertEqual(f['count'], (8, 8, 0, 0, 8, 8, 0, 0))
        self.assertEqual(f['a'], (24, 8, 0, 0, 32, 8, 0, 0))   # moved by the inserted field
        self.assertEqual(f['on'], (32, 0, 0, 1, 40, 0, 0, 2))  # widened
        self.assertEqual(f['mode'], (32, 0, 1, 3, 40, 0, 2, 3))
        self.assertNotIn('hash', f)                             # union alias over bitfields is not copied
        self.assertNotIn('added', f)                            # 27-only fields have no MetalOld place
        self.assertEqual(f['last'][4], 80)
        self.assertEqual(f['wide'][4:], (40, 0, 32, 30))

    def test_absent_and_unchanged(self):
        new = self.OLD.replace('"small"s', '')
        _, _, _, fields, moved = ABI['fieldmap'](self.OLD, new)
        self.assertTrue(moved)
        f = {x[0]: x for x in fields}
        self.assertIsNone(f['small'][5])
        _, _, _, _, moved = ABI['fieldmap'](self.OLD, self.OLD + '')
        self.assertFalse(moved)

    def test_size_change_is_refused(self):
        with self.assertRaises(ValueError):
            ABI['fieldmap']('{T="x"I"y"Q}', '{T="x"Q"y"Q}')

    def test_unnamed_fields_by_position(self):
        # the heap descriptor's struct has no field names: appended fields only is "not moved", a reordering refuses
        _, _, _, fields, moved = ABI['fieldmap']('{H=QQqc}', '{H=QQqcQq}')
        self.assertFalse(moved)
        self.assertEqual([f[0] for f in fields], ['#0', '#1', '#2', '#3'])
        with self.assertRaises(ValueError):
            ABI['fieldmap']('{H=QQqc}', '{H=QQcq}')

    def test_write_inc_round_trip(self):
        sname, osize, nsize, fields, _ = ABI['fieldmap'](self.OLD, self.NEW)
        t2 = ('{S="obj"@"NSObject""count"Q"flag"c""(?="a"Q"b"Q)""(?="hash"[2I]""{?="on"b1"mode"b3"wide"b30"tail"b2})'
              '"ptr"^v"fn"^?"name"@"<Proto>""last"Q}')
        sname2, osize2, nsize2, fields2, _ = ABI['fieldmap'](t2, self.NEW)
        with tempfile.TemporaryDirectory() as t:
            out = Path(t, 'l.inc')
            ABI['write_inc']([('306.3.5', [('SInternal', '_descriptorPrivate', sname, osize, nsize, self.NEW, fields, self.OLD)]),
                              ('263.8', [('SInternal', '_descriptorPrivate', sname2, osize2, nsize2, self.NEW, fields2, t2)]),
                              ('9.9', [])], out)
            text = out.read_text()
            got = tables(text)
        self.assertEqual(sorted(got), ['263.8', '306.3.5', '9.9'])
        self.assertEqual(got['9.9'], {})                         # a donor whose structs all kept their place
        self.assertEqual(got['306.3.5']['S']['oenc'], self.OLD)
        self.assertEqual(got['306.3.5']['S']['nenc'], self.NEW)
        self.assertEqual(got['306.3.5']['S']['fields']['mode'][:8], (32, 0, 1, 3, 40, 0, 2, 3))
        self.assertEqual(got['263.8']['S']['oenc'], t2)
        self.assertEqual(got['263.8']['S']['fields']['last'][:2], (64, 8))
        self.assertEqual((got['306.3.5']['S']['k'], got['263.8']['S']['k']), (0, 1))   # unique per table, in order
        self.assertEqual(text.count('LAYOUT_END'), 2)


@unittest.skipUnless(shutil.which('xcrun') and shutil.which('otool'), 'needs Xcode')
class Refusal(unittest.TestCase):
    """abi-struct-2: an image whose descriptor classes otool cannot read must not pass as "nothing moved"."""
    def test_no_classes_is_refused(self):
        with tempfile.TemporaryDirectory() as t:
            Path(t, 'e.c').write_text('int e(void) { return 0; }\n')
            subprocess.run(['xcrun', 'clang', '-arch', 'x86_64', '-dynamiclib', str(Path(t, 'e.c')), '-o',
                            str(Path(t, 'e.dylib'))], check=True, capture_output=True)
            with self.assertRaises(ValueError) as e:
                ABI['compare'](str(Path(t, 'e.dylib')), str(Path(t, 'e.dylib')))
            self.assertIn('MTLRenderPipelineDescriptorPrivate', str(e.exception))


@unittest.skipUnless(HAVE_INPUTS, 'set METAL_ADAPTER_METALOLD and METAL_ADAPTER_METAL27 (layouts.inc is generated)')
class Table(unittest.TestCase):
    def test_three_structs(self):
        self.assertEqual(sorted(table()), ['MTLRenderPipelineAttachmentDescriptorPrivate',
                                           'MTLRenderPipelineDescriptorPrivate', 'MTLTextureDescriptorPrivate'])

    def test_every_build_gets_the_same_table(self):
        # one shim serves every pinned build: its table is checked at load against 27's encodings, so they must agree
        tables = {b: table(inc(b)) for b in cuts()}
        first = next(iter(tables.values()))
        for b, t in tables.items():
            self.assertEqual(t, first, b)

    def test_driver_reads_are_found(self):
        # abi-struct-2: every struct the driver reads is carried by a class in both binaries (else compare refuses)
        names = {ABI['struct_name'](v['private']) for v in ABI['classes'](next(iter(cuts().values()))).values()}
        self.assertLessEqual(ABI['DRIVER_READS'], names)

    def test_flip_pattern_once_at_the_recorded_offset(self):
        head = bytes([0x55, 0x48, 0x89, 0xe5, 0x53, 0x50, 0xb0, 0x01, 0x85, 0xff, 0x75, 0x10, 0x8a, 0x05])
        for build, c in cuts().items():
            m = ABI['MachO'](c)
            addr, size = m.sects[('__TEXT', '__text')]
            text = m.d[m.off(addr):m.off(addr) + size]
            base = min(vm for vm, _, fo in m.segs if fo == 0)
            hits, i = [], text.find(head)
            while i >= 0:
                f = text[i:i + 0x1c]
                if f[0x12:0x15] == b'\x84\xc0\x74' and f[0x16:0x18] == b'\x8a\x05':
                    hits.append(addr + i - base)
                i = text.find(head, i + 1)
            with self.subTest(build=build):
                self.assertEqual([hex(h) for h in hits], [MAKE['BUILDS'][build]['metal27']['is_internal_build_offset']])

    def test_table_is_what_abi_computes(self):
        for name, t in table().items():
            sname, osize, nsize, fields, _ = ABI['fieldmap'](t['oenc'], t['nenc'])
            self.assertEqual((sname, osize, nsize), (name, t['osize'], t['nsize']))
            got = {p: (o, s, b, w, -1 if no is None else no, ns, nb, nw) for p, o, s, b, w, no, ns, nb, nw in fields}
            self.assertEqual(got, {p: v[:8] for p, v in t['fields'].items()})

    def test_bit_positions_match_the_getters(self):
        t = table()
        for which, getters, col in (('MetalOld', GETTERS_OLD, 0), ('27', GETTERS_27, 4)):
            for sname, fields in getters.items():
                for f, (off, bit, bits) in fields.items():
                    v = t[sname]['fields'][f]
                    o, s, b, w = v[col:col + 4]
                    with self.subTest(which=which, field=f):
                        self.assertEqual(o, off)
                        if bit is not None:
                            self.assertEqual((s, b, w), (0, bit, bits))

    def test_driver_reads_land_on_the_right_fields(self):
        t = table()
        for sname, fields in DRIVER_READS.items():
            for f, (off, bit, bits) in fields.items():
                o, s, b, w = t[sname]['fields'][f][:4]
                self.assertEqual(o + (b // 8 if bit is not None else 0), off + (bit // 8 if bit is not None else 0))
                if bit is not None:
                    self.assertEqual((b % 8, w), (bit, bits))

    def test_union_aliases_are_not_copied_over_bitfields(self):
        t = table()
        self.assertNotIn('miscHash', t['MTLRenderPipelineDescriptorPrivate']['fields'])
        self.assertNotIn('bits', t['MTLRenderPipelineAttachmentDescriptorPrivate']['fields'])

    def test_widened_flags_keep_their_meaning(self):
        f = table()['MTLRenderPipelineAttachmentDescriptorPrivate']['fields']
        self.assertEqual(f['blendingEnabled'][8], 2)        # 27's isBlendingEnabled: (bits & 3) == 1
        f = table()['MTLRenderPipelineDescriptorPrivate']['fields']
        self.assertEqual(f['alphaToCoverageEnabled'][8], 1)  # 27's isAlphaToCoverageEnabled: nonzero


HAVE_263 = HAVE_INPUTS and bool(os.environ.get('METAL_ADAPTER_PSP'))


@unittest.skipUnless(HAVE_263, 'set METAL_ADAPTER_METALOLD, METAL_ADAPTER_METAL27 and METAL_ADAPTER_PSP')
class Table263(unittest.TestCase):
    """The tables for OCLP's 12.5 drivers (donor Metal 263.8), next to MetalOld's in the same layouts.inc."""
    def test_donors(self):
        self.assertEqual(sorted(tables()), ['263.8', '306.3.5'])

    def test_five_structs(self):
        self.assertEqual(sorted(table(donor='263.8')), [
            'MTLComputePipelineDescriptorPrivate', 'MTLRenderPassDescriptorPrivate',
            'MTLRenderPipelineAttachmentDescriptorPrivate', 'MTLRenderPipelineDescriptorPrivate',
            'MTLTextureDescriptorPrivate'])
        # MetalOld's set is unchanged: the HD 4000 driver reads no compute pipeline struct
        self.assertEqual(sorted(table()), ['MTLRenderPipelineAttachmentDescriptorPrivate',
                                           'MTLRenderPipelineDescriptorPrivate', 'MTLTextureDescriptorPrivate'])

    def test_every_build_gets_the_same_tables(self):
        sets = {b: tables(inc(b)) for b in cuts()}
        first = next(iter(sets.values()))
        for b, t in sets.items():
            self.assertEqual(t, first, b)

    def test_compute_pipeline_getters(self):
        f = table(donor='263.8')['MTLComputePipelineDescriptorPrivate']['fields']
        for name, off in GETTERS_263_COMPUTE.items():
            with self.subTest(field=name):
                self.assertEqual(f[name][0], off)
                self.assertEqual(f[name][4], GETTERS_27_COMPUTE[name])
        self.assertEqual(f['functionPointerGroups'][4], -1)          # gone in 27: left zero
        self.assertEqual(table(donor='263.8')['MTLComputePipelineDescriptorPrivate']['osize'], 168)

    def test_driver_reads_land_on_the_right_fields(self):
        t = table(donor='263.8')
        for sname, fields in DRIVER_READS_263.items():
            for name, off in fields.items():
                self.assertEqual(t[sname]['fields'][name][0], off, name)

    def test_texture_and_render_pass(self):
        t = table(donor='263.8')
        tex = t['MTLTextureDescriptorPrivate']['fields']
        self.assertEqual({k: (tex[k][0], tex[k][4]) for k in ('resolvedUsage', 'cpuCacheMode', 'storageMode')},
                         {'resolvedUsage': (152, 192), 'cpuCacheMode': (160, 200), 'storageMode': (168, 208)})
        rp = t['MTLRenderPassDescriptorPrivate']['fields']
        self.assertEqual((rp['ditherEnabled'][0], rp['ditherEnabled'][4]), (41, 42))

    def test_reads_are_found(self):
        names = {ABI['struct_name'](v['private']) for v in ABI['classes'](next(iter(cuts().values()))).values()}
        self.assertLessEqual(ABI['READS']['263.8'], names)


# 27.3 (26C62) dropped _recompiledBinaryArchiveMap and _binaryArchiveUsage from _MTLDevice: every ivar after them sits
# 16 bytes earlier. The offsets of each build (objc metadata of the pinned cuts) and how many of _MTLDevice's methods
# read each moved ivar (the same ivar in both builds, each at its own build's offset).
MTLDEVICE = {'26B131': {'size': 712, '_isFirstParty': 608, '_architecture': 616, '_initConnectionOnceToken': 624,
                        '_supportedGPUFamilies': 648, '_featureQueries': 680, '_commandBufferErrorOptions': 704},
             '26C62': {'size': 696, '_isFirstParty': 592, '_architecture': 600, '_initConnectionOnceToken': 608,
                       '_supportedGPUFamilies': 632, '_featureQueries': 664, '_commandBufferErrorOptions': 688}}
MOVED_READERS = {'_featureQueries': 242, '_internalLogBufferResidencySet': 4, '_requiresLegacyCompilerProcessesCount': 4,
                 '_initConnectionOnceToken': 3, '_supportedGPUFamilies': 3, '_commandBufferErrorOptions': 2,
                 '_workaroundNewLibraryWithSourceImplicitInvariantPosition': 2, '_isFirstParty': 2,
                 '_shouldMaximizeConcurrentCompilation': 2, '_architecture': 1, '_defaultLogState': 1,
                 '_initDefaultLogState': 1, '_workaroundNewLibraryWithSourceReplaceFastMathWithRelaxedMath': 1}
GETTERS_MOVED = {'supportsFamily:': '_supportedGPUFamilies', 'supportsFunctionPointers': '_featureQueries',
                 'supportsDynamicAttributeStride': '_featureQueries', 'supportsMeshShaders': '_featureQueries',
                 'supportsDynamicLibraries': '_featureQueries', 'commandBufferErrorOptions': '_commandBufferErrorOptions',
                 'lookupRecompiledBinaryArchive:': '_isFirstParty', 'recordBinaryArchiveUsage:': '_isFirstParty'}


@unittest.skipUnless(HAVE_INPUTS and len(os.environ.get('METAL_ADAPTER_METAL27', '').split(':')) > 1,
                     'set METAL_ADAPTER_METAL27 to both pinned cuts (26B131:26C62)')
class DeviceGetters(unittest.TestCase):
    """_MTLDevice's feature getters on 26B131 and 26C62: every method that reads an ivar 27.3 moved reads the same ivar
    at its own build's offset, and nothing outside 27's Metal reads those ivars by offset."""
    @classmethod
    def setUpClass(cls):
        c = cuts()
        if set(c) != {'26B131', '26C62'}:
            raise unittest.SkipTest('needs the 26B131 and 26C62 cuts')
        cls.cuts = c
        cls.readers = ABI['moved_ivar_readers'](c['26B131'], c['26C62'])

    def test_offsets(self):
        for build, want in MTLDEVICE.items():
            d = ABI['objc_classes'](self.cuts[build])['_MTLDevice']
            with self.subTest(build=build):
                self.assertEqual(d['size'], want['size'])
                self.assertEqual({k: d['ivars'][k][0] for k in want if k != 'size'}, {k: v for k, v in want.items() if k != 'size'})
                self.assertEqual('_binaryArchiveUsage' in d['ivars'], build == '26B131')
                self.assertEqual('_recompiledBinaryArchiveMap' in d['ivars'], build == '26B131')

    def test_every_moved_reader_reads_the_same_ivar_at_its_builds_offset(self):
        self.assertEqual({k: v for k, v in self.readers.items() if not isinstance(v[0], str)}, {})
        counts = {}
        for sel, (ivar, a, b) in self.readers.items():
            counts[ivar] = counts.get(ivar, 0) + 1
            if ivar in MTLDEVICE['26B131']:
                self.assertEqual((a, b), (MTLDEVICE['26B131'][ivar], MTLDEVICE['26C62'][ivar]), sel)
        self.assertEqual(counts, MOVED_READERS)

    def test_pinned_getters(self):
        for sel, ivar in GETTERS_MOVED.items():
            self.assertEqual(self.readers[sel], (ivar, MTLDEVICE['26B131'][ivar], MTLDEVICE['26C62'][ivar]), sel)

    def test_nothing_else_reads_them_by_offset(self):
        # no importer binds a _MTLDevice ivar (the drivers subclass MTLIOAccelDevice; the runtime slides their ivars);
        # the two 27 methods whose ivars 26C62 dropped are the shim's on both builds (selectors.m)
        self.assertNotRegex((TOOL / 'src/ivars.inc').read_text(), r'IVAR\(\d+, _MTLDevice,')
        sel = (TOOL / 'src/selectors.m').read_text()
        for m in ('lookupRecompiledBinaryArchive:', 'recordBinaryArchiveUsage:'):
            self.assertIn(m.rstrip(':'), sel)


def bits(hexs, off, bit, w):
    b = bytes.fromhex(hexs)
    v = int.from_bytes(b[off:off + 8].ljust(8, b'\0'), 'little')
    return (v >> bit) & ((1 << w) - 1)


def u64(hexs, off):
    return int.from_bytes(bytes.fromhex(hexs)[off:off + 8], 'little')


@unittest.skipUnless(os.environ.get('METAL_ADAPTER_BUNDLE'), 'set METAL_ADAPTER_BUNDLE to a built bundle')
class Probe(unittest.TestCase):
    """27's own descriptors, read through the shim from a stand-in driver image."""
    @classmethod
    def setUpClass(cls):
        b = Path(os.environ['METAL_ADAPTER_BUNDLE']).resolve()
        cls.tmp = tempfile.mkdtemp()
        # each probe dylib sits in a folder named like an importer's bundle (ivars.inc IMPORTER): the HD 4000 driver
        # (donor MetalOld 306) and, when the bundle's shim has Metal 263.8's tables, OCLP's 12.5 SKL driver
        d = Path(cls.tmp, 'AppleIntelHD4000GraphicsMTLDriver.bundle')
        d2 = Path(cls.tmp, 'AppleIntelSKLGraphicsMTLDriver.bundle')
        d.mkdir()
        d2.mkdir()
        cc = ['xcrun', 'clang', '-arch', 'x86_64', '-mmacosx-version-min=27.0', '-O1', '-fobjc-arc', '-Wno-deprecated-declarations']
        src = str(HERE / 'abi_probe.m')
        for x in (d, d2):
            subprocess.run(cc + ['-DPROBE_DYLIB', '-dynamiclib', src, '-o', str(x / 'probe.dylib')], check=True)
        subprocess.run(cc + [src, '-framework', 'Foundation', '-framework', 'Metal', '-o', str(Path(cls.tmp, 'abi_probe'))],
                       check=True)
        for f in (d / 'probe.dylib', d2 / 'probe.dylib', Path(cls.tmp, 'abi_probe')):
            subprocess.run(['codesign', '-f', '-s', '-', str(f)], check=True, capture_output=True)
        cls.has263 = '"263.8")' in (b / 'src' / 'layouts.inc').read_text()
        r = subprocess.run(['/usr/bin/env', f'DYLD_FRAMEWORK_PATH={b}/fw', str(Path(cls.tmp, 'abi_probe')), str(d / 'probe.dylib'),
                            *([str(d2 / 'probe.dylib')] if cls.has263 else [])],
                           capture_output=True, text=True, timeout=120)
        cls.log = r.stderr
        cls.out = json.loads(r.stdout) if r.returncode == 0 else None

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def setUp(self):
        self.assertIsNotNone(self.out, self.log)
        self.assertIn('[shim] layouts: -[MTLTextureDescriptorInternal descriptorPrivate]', self.log)

    def test_texture(self):
        d, o = self.out['texture']['direct'], self.out['texture']['driver']
        self.assertEqual(len(bytes.fromhex(d)), 216)
        for name, off in (('pixelFormat', 8), ('width', 16), ('height', 24)):
            self.assertEqual(u64(o, off), u64(d, off), name)
        self.assertEqual((u64(o, 8), u64(o, 16), u64(o, 24)), (70, 64, 32))
        self.assertEqual(u64(o, 104), 5)                                    # usage: RenderTarget | ShaderRead
        self.assertEqual((u64(o, 112) >> 4) & 0xf, 1)                       # storageMode (resourceOptions): Managed
        for name, oo, no in (('resolvedUsage', 168, 192), ('cpuCacheMode', 176, 200), ('storageMode', 184, 208)):
            self.assertEqual(u64(o, oo), u64(d, no), name)                  # the three fields 27 moved

    def test_pipeline(self):
        d, o = self.out['pipeline']['direct'], self.out['pipeline']['driver']
        self.assertEqual(bits(o, 0xd0, 2, 1), 0)                            # rasterizationEnabled = NO, as the driver reads it
        self.assertEqual(bits(o, 0xd0, 0, 1), 1)                            # alphaToCoverageEnabled
        self.assertEqual(u64(o, 168), 4)                                    # rasterSampleCount
        self.assertEqual(u64(o, 72), 252)                                   # depthAttachmentPixelFormat Depth32Float
        self.assertEqual(u64(o, 0x100), u64(d, 272))                        # vertexDescriptor: 27's object, at 0x100
        self.assertNotEqual(u64(o, 0x100), 0)
        self.assertEqual(u64(o, 232), int(self.out['pipeline']['label'], 16))
        self.assertEqual(bits(d, 224, 4, 1), 0)                             # 27's own struct is untouched
        self.assertEqual(u64(d, 0), u64(o, 0))                              # attachments array

    def test_colour_attachment(self):
        o = self.out['attachment']['driver']
        self.assertEqual(bits(o, 0, 36, 28), 80)                            # pixelFormat BGRA8Unorm
        self.assertEqual(bits(o, 0, 0, 1), 1)                               # blendingEnabled
        self.assertEqual(bits(o, 0, 27, 4), 0x9)                            # writeMask Red | Alpha
        self.assertEqual(bits(o, 0, 22, 5), 5)                              # destinationAlphaBlendFactor OneMinusSourceAlpha
        self.assertEqual(bits(o, 0, 1, 3), 1)                               # rgbBlendOperation Subtract
        self.assertEqual(bits(o, 0, 7, 5), 4)                               # sourceRGBBlendFactor SourceAlpha
        d = self.out['attachment']['direct']
        self.assertEqual(bits(d, 0, 42, 22), 80)                            # 27's own: pixelFormat at bit 42

    def test_copy_is_reused_and_follows_27s_struct(self):
        r = self.out['reuse']
        self.assertTrue(r['same'])                                          # one copy per descriptor
        self.assertEqual(r['after'], 2)                                     # translated again after the change

    def test_threads(self):
        t = self.out['threads']
        self.assertEqual(t['reads'], 200 * 8 * 50)
        self.assertEqual(t['distinct'], 0)                                  # eight first reads: one copy
        self.assertEqual(t['torn'], 0)                                      # never seen half written

    def test_a_write_into_the_copy_is_reported(self):
        self.assertEqual(self.log.count('[shim] layouts: the driver wrote into its copy of MTLRenderPipelineDescriptorPrivate'), 1)
        self.assertEqual(self.out['write']['direct'], 2)                    # not carried into 27's struct


@unittest.skipUnless(os.environ.get('METAL_ADAPTER_BUNDLE'), 'set METAL_ADAPTER_BUNDLE to a bundle built with --psp')
class Probe263(unittest.TestCase):
    """The same descriptors read from a folder named like OCLP's 12.5 SKL driver: Metal 263.8's offsets, while the HD
    4000 probe in the same process keeps MetalOld's (Probe)."""
    @classmethod
    def setUpClass(cls):
        cls.p = Probe
        if not hasattr(Probe, 'out'):
            Probe.setUpClass()

    def setUp(self):
        if not self.p.has263:
            self.skipTest('the bundle\'s shim has no Metal 263.8 tables (built without --psp)')
        self.assertIsNotNone(self.p.out, self.p.log)
        self.o = self.p.out['263']

    def test_tables_installed_per_donor(self):
        for c in ('MTLComputePipelineDescriptorInternal _descriptorPrivate', 'MTLRenderPassDescriptorInternal _descriptorPrivate'):
            self.assertIn(f'[shim] layouts: -[{c}] -> ', self.p.log)
        self.assertIn('in 263.8 layout', self.p.log)
        self.assertIn('in 306.3.5 layout', self.p.log)

    def test_compute_pipeline(self):
        o, d = self.o['compute'], self.o['computeDirect']
        self.assertTrue(self.o['computeIsCopy'])
        self.assertTrue(self.o['computeHD4000IsDirect'])                    # MetalOld's set has no compute table
        self.assertEqual(u64(o, 0), u64(d, 0))                              # label, unmoved
        self.assertEqual(int.from_bytes(bytes.fromhex(o)[18:20], 'little'), 256)   # maxTotalThreadsPerThreadgroup
        self.assertEqual(bytes.fromhex(o)[16], 1)                           # threadGroupSizeIsMultipleOf...
        self.assertEqual(bytes.fromhex(o)[72], 1)                           # supportIndirectCommandBuffers: 27's 80
        self.assertEqual(bytes.fromhex(d)[80], 1)
        self.assertEqual(u64(o, 136), int(self.o['linkedFunctions'], 16))   # linkedFunctions: 27's 160 (27's 136: pluginData)
        self.assertEqual(u64(d, 160), u64(o, 136))
        self.assertEqual(u64(o, 144), 7)                                    # maxCallStackDepth: 27's 168
        self.assertEqual(u64(d, 168), 7)
        self.assertEqual(bytes.fromhex(o)[152], 1)                          # supportAddingBinaryFunctions: 27's 176
        self.assertEqual(u64(o, 128), 0)                                    # functionPointerGroups: not in 27, zero

    def test_texture(self):
        o, d = self.o['texture'], self.o['textureDirect']
        self.assertEqual((u64(o, 8), u64(o, 16), u64(o, 24)), (70, 64, 32))
        for name, oo, no in (('resolvedUsage', 152, 192), ('cpuCacheMode', 160, 200), ('storageMode', 168, 208)):
            self.assertEqual(u64(o, oo), u64(d, no), name)
        self.assertEqual(u64(o, 160), 1)                                    # WriteCombined
        # the HD 4000 probe's copy has them 16 bytes further (MetalOld 306: 168, 176, 184)
        self.assertEqual(u64(self.p.out['texture']['driver'], 176), 1)

    def test_render_pipeline(self):
        o, d = self.o['pipeline'], self.o['pipelineDirect']
        self.assertTrue(self.o['pipelineCopies'])                           # one copy per donor
        self.assertEqual(bits(o, 208, 2, 1), 0)                             # rasterizationEnabled = NO
        self.assertEqual(bits(o, 208, 0, 1), 1)                             # alphaToCoverageEnabled
        self.assertEqual(u64(o, 168), u64(d, 184))                          # rasterSampleCount (2 after the probe's change)
        self.assertEqual(u64(o, 256), u64(d, 272))                          # vertexDescriptor
        self.assertEqual(u64(o, 72), 252)
        a = self.o['attachment']
        self.assertEqual(bits(a, 0, 36, 28), 80)
        self.assertEqual(bits(a, 0, 27, 4), 0x9)

    def test_render_pass(self):
        o, d = self.o['pass'], self.o['passDirect']
        self.assertEqual((u64(o, 16), u64(o, 24)), (640, 480))
        self.assertEqual(u64(o, 0), u64(d, 0))                              # attachments
        if self.o['dither']:
            self.assertEqual((bytes.fromhex(o)[41], bytes.fromhex(d)[42]), (1, 1))   # ditherEnabled: 27's 42


@unittest.skipUnless(os.environ.get('METAL_ADAPTER_BUNDLE'), 'set METAL_ADAPTER_BUNDLE to a bundle built with --psp')
class DonorRefusal(unittest.TestCase):
    """A 12.5 driver's first device: let through by a shim with Metal 263.8's tables, refused (exit 70, test build) by
    the same shim built with MetalOld's alone; the HD 4000 driver passes both."""
    SKL = '/S/L/E/AppleIntelSKLGraphicsMTLDriver.bundle/Contents/MacOS/AppleIntelSKLGraphicsMTLDriver'
    HD4000 = '/S/L/E/AppleIntelHD4000GraphicsMTLDriver.bundle/Contents/MacOS/AppleIntelHD4000GraphicsMTLDriver'

    @classmethod
    def setUpClass(cls):
        cls.b = Path(os.environ['METAL_ADAPTER_BUNDLE']).resolve()
        cls.tmp = Path(tempfile.mkdtemp())
        cc = ['xcrun', 'clang', '-arch', 'x86_64', '-mmacosx-version-min=27.0', '-O1', '-Wno-deprecated-declarations']
        subprocess.run(cc + ['-fobjc-arc', str(HERE / 'abi_probe.m'), '-framework', 'Foundation', '-framework', 'Metal',
                             '-o', str(cls.tmp / 'abi_probe')], check=True)
        # the bundle's framework folder with a shim whose layouts.inc keeps only MetalOld's donor
        shutil.copytree(cls.b / 'fw', cls.tmp / 'fw', symlinks=True)
        text = (cls.b / 'src' / 'layouts.inc').read_text()
        cls.has263 = '"263.8")' in text
        keep = [t for t in re.split(r'(?=^LAYOUT_BEGIN\()', text, flags=re.M)
                if not (t.startswith('LAYOUT_BEGIN(') and t.split('\n  FIELD(')[0].endswith('"263.8")'))]
        only306 = ''.join(keep).replace('DONOR("263.8")\n', '')
        (cls.tmp / 'inc').mkdir()
        (cls.tmp / 'inc' / 'layouts.inc').write_text(only306)
        shim = cls.tmp / 'fw/Metal.framework/Versions/A/libHaoMetalShim.dylib'
        subprocess.run(cc + ['-dynamiclib', '-install_name', '@loader_path/libHaoMetalShim.dylib',
                             f'-DMETAL27_UUIDS="{",".join(MAKE["metal27_uuids"]())}"', f'-I{cls.tmp / "inc"}',
                             f'-I{TOOL / "src"}', *(str(TOOL / 'src' / n) for n in MAKE['SHIM_SOURCES']), '-o', str(shim),
                             '-lobjc', '-framework', 'CoreFoundation'], check=True)
        for f in (shim, cls.tmp / 'abi_probe'):
            subprocess.run(['codesign', '-f', '-s', '-', str(f)], check=True, capture_output=True)
        cls.only306 = only306

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def verdict(self, fw, path):
        r = subprocess.run(['/usr/bin/env', f'DYLD_FRAMEWORK_PATH={fw}', f'HAO_PROBE_ABI_OK={path}', str(self.tmp / 'abi_probe')],
                           capture_output=True, text=True, timeout=120)
        return r.returncode, r.stdout, r.stderr

    def test_with_263_tables(self):
        if not self.has263:
            self.skipTest('the bundle was built without --psp')
        for path in (self.SKL, self.HD4000):
            rc, out, err = self.verdict(self.b / 'fw', path)
            self.assertEqual((rc, out), (0, '{"ok": 1}'), err)

    def test_without_263_tables(self):
        self.assertFalse('"263.8"' in self.only306)
        self.assertTrue('DONOR("306.3.5")' in self.only306)
        self.assertEqual(len(tables(self.only306)['306.3.5']), 3)
        rc, out, err = self.verdict(self.tmp / 'fw', self.HD4000)
        self.assertEqual((rc, out), (0, '{"ok": 1}'), err)
        rc, out, err = self.verdict(self.tmp / 'fw', self.SKL)
        self.assertEqual(rc, 70, err)
        self.assertIn('[shim] REFUSE: AppleIntelSKLGraphicsMTLDriver 12.5-25 is built against a Metal whose descriptor '
                      'tables this shim lacks', err)

PSP = os.environ.get('METAL_ADAPTER_PSP')
HD4000 = 'System/Library/Extensions/AppleIntelHD4000GraphicsMTLDriver.bundle/Contents/MacOS/AppleIntelHD4000GraphicsMTLDriver'
# The 11.7.10 HD 4000 driver's functions that send -_descriptorPrivate / -descriptorPrivate (selrefs resolved in its
# own file): render pipeline state, sampler, texture inits and fillTextureData, the vertex function key, heap, render
# pass. No compute pipeline function: -computeFunctionKeyWithComputePipelineDescriptor:options:keySize: only
# allocates and zeroes its key, and MTLIGComputePipelineState asks the descriptor's public getters.
PRIVATE_READERS = {
    '_descriptorPrivate': {
        '-[MTLIGRenderPipelineState initWithDevice:pipelineStateDescriptor:]', '-[MTLIGRenderPipelineState generateBlendState:]',
        '-[MTLIGRenderPipelineState generate3DStatePS:]', '-[MTLIGRenderPipelineState generate3DStateWM:]',
        '-[MTLIGRenderPipelineState generate3DStateTE:]', '-[MTLIGRenderPipelineState generate3DStateVF:]',
        '-[MTLIGAccelDevice vertexFunctionKeyWithRenderPipelineDescriptor:options:nextStageVariant:vertexKeySize:]',
        '-[MTLIGAccelRenderCommandEncoder setColorStoreAction:atIndex:]', '-[MTLIGAccelRenderCommandEncoder setDepthStoreAction:]',
        '-[MTLIGAccelRenderCommandEncoder setStencilStoreAction:]',
        '__ZN12IGRenderPass18initWithDescriptorEP23MTLRenderPassDescriptorR18IntelCommandBufferP16MTLIGAccelDevicePy',
        '__ZN12IGRenderPass20generateSurfaceStateEPK30MTLRenderPassDescriptorPrivateR18IntelCommandBuffer',
        '__ZN12IGRenderPass25generateDepthStencilStateEPK30MTLRenderPassDescriptorPrivateR18IntelCommandBuffer',
        '-[MTLIGAccelParallelRenderCommandEncoder generateRenderPassDescriptors:]',
        '__ZN22IGRenderStateConstants16patchPSConstantsEPh'},
    'descriptorPrivate': {
        '-[MTLIGSampler initializeSamplerState:]',
        '-[MTLIGAccelTexture initWithDevice:descriptor:sysMemSize:sysMemRowBytes:vidMemSize:vidMemRowBytes:args:argsSize:]',
        '-[MTLIGAccelTexture initWithDevice:descriptor:iosurface:plane:field:args:argsSize:]',
        '-[MTLIGAccelTexture initWithBuffer:descriptor:sysMemOffset:sysMemRowBytes:vidMemSize:vidMemRowBytes:args:argsSize:isStrideTexture:]',
        '-[MTLIGAccelTexture initWithHeap:resource:offset:length:device:descriptor:args:argsSize:]',
        '__ZL15fillTextureDataPK20MTLTextureDescriptorPU19objcproto9MTLDevice11objc_object12_eTILE_INFO_bbbbR25VendorNewTextureDataStrucRyS7_S7_S7_',
        '-[MTLIGAccelDevice newHeapWithDescriptor:]'},
}

# OCLP's 12.5 drivers (donor Metal 263.8): how many call sites send each selector (abi.py callers), and which struct each
# calling function reads (by what the function is: its name says which descriptor it was handed)
READERS_263 = {
    '12.5/System/Library/Extensions/AppleIntelHD5000GraphicsMTLDriver.bundle/Contents/MacOS/AppleIntelHD5000GraphicsMTLDriver':
        {'_descriptorPrivate': 18, 'descriptorPrivate': 7},
    '12.5-25/System/Library/Extensions/AppleIntelBDWGraphicsMTLDriver.bundle/Contents/MacOS/AppleIntelBDWGraphicsMTLDriver':
        {'_descriptorPrivate': 19, 'descriptorPrivate': 7},
    '12.5-25/System/Library/Extensions/AppleIntelSKLGraphicsMTLDriver.bundle/Contents/MacOS/AppleIntelSKLGraphicsMTLDriver':
        {'_descriptorPrivate': 22, 'descriptorPrivate': 7},
    '12.5-25/System/Library/Extensions/AMDMTLBronzeDriver.bundle/Contents/MacOS/AMDMTLBronzeDriver':
        {'_descriptorPrivate': 9, 'descriptorPrivate': 12},
    '12.5-25/System/Library/Extensions/AMDRadeonX5000MTLDriver.bundle/Contents/MacOS/AMDRadeonX5000MTLDriver':
        {'_descriptorPrivate': 7, 'descriptorPrivate': 11},
    '12.5-25/System/Library/Extensions/AMDRadeonX6000MTLDriver.bundle/Contents/MacOS/AMDRadeonX6000MTLDriver':
        {'_descriptorPrivate': 7, 'descriptorPrivate': 12},
}


def struct_read_by(fn):
    """the private struct a driver function reads, by the function's name"""
    rules = (('MotionEstimat', 'MTLMotionEstimatorCapabilitiesPrivate'), ('omputePipeline', 'MTLComputePipelineDescriptorPrivate'),
             ('computeFunctionKey', 'MTLComputePipelineDescriptorPrivate'), ('Sampler', 'MTLSamplerDescriptorPrivate'),
             ('Texture', 'MTLTextureDescriptorPrivate'), ('TexSize', 'MTLTextureDescriptorPrivate'),
             ('Heap', 'MTLHeapDescriptorPrivate'), ('RenderPass', 'MTLRenderPassDescriptorPrivate'),
             ('StoreAction', 'MTLRenderPassDescriptorPrivate'), ('RenderCmdEncoder initWithCommandBuffer', 'MTLRenderPassDescriptorPrivate'),
             ('RenderPipeline', 'MTLRenderPipelineDescriptorPrivate'), ('FunctionKeyWithRenderPipeline', 'MTLRenderPipelineDescriptorPrivate'),
             ('generate3DState', 'MTLRenderPipelineDescriptorPrivate'), ('generateBlendState', 'MTLRenderPipelineAttachmentDescriptorPrivate'),
             ('patchPSConstants', 'MTLRenderPipelineDescriptorPrivate'))
    for k, v in rules:
        if k in fn:
            return v
    return None


@unittest.skipUnless(PSP, 'set METAL_ADAPTER_PSP to OCLP\'s PatcherSupportPkg 2.0.5 (mounted)')
class DriverABI(unittest.TestCase):
    def test_ivars_inc_is_generated_from_the_pinned_importers(self):
        with tempfile.TemporaryDirectory() as t:
            out = Path(t, 'ivars.inc')
            MAKE['write_ivars'](PSP, out)
            self.assertEqual(out.read_text(), (TOOL / 'src/ivars.inc').read_text())

    def test_hd4000_private_struct_readers(self):
        got = ABI['callers'](str(Path(PSP, '11.7.10', HD4000)), set(PRIVATE_READERS))
        self.assertEqual({k: set(v) for k, v in got.items()}, PRIVATE_READERS)
        self.assertFalse([f for v in got.values() for f in v if 'Compute' in f])

    def test_hd4000_takes_private_structs_const(self):
        # spec-8: what the driver could write through: every method or function of it typed with a *DescriptorPrivate
        # takes it const (ObjC r^{...}, C++ PK / RK)
        drv = str(Path(PSP, '11.7.10', HD4000))
        ov = subprocess.run(['otool', '-ov', drv], capture_output=True, text=True, errors='replace').stdout
        types = re.findall(r'types .*?((?:r?\^)\{MTL\w+DescriptorPrivate=)', ov)
        self.assertTrue(types)
        self.assertTrue(all(t.startswith('r^') for t in types), types)
        syms = subprocess.run(['nm', drv], capture_output=True, text=True, check=True).stdout
        cxx = re.findall(r'(\w)(\d+)MTL\w*DescriptorPrivate', syms)
        self.assertTrue(cxx)
        self.assertTrue(all(k == 'K' for k, _ in cxx), cxx)

    def test_12_5_drivers_private_struct_readers(self):
        # what the 263.8 tables must cover: every call site's struct is in READS['263.8']; four of them read the compute
        # pipeline's (MetalOld's set has none)
        compute = set()
        for f, counts in READERS_263.items():
            got = ABI['callers'](str(Path(PSP, f)), set(counts))
            with self.subTest(driver=f.rsplit('/', 1)[-1]):
                self.assertEqual({k: len(v) for k, v in got.items()}, counts)
                structs = {fn: struct_read_by(fn) for v in got.values() for fn in v}
                self.assertEqual([fn for fn, st in structs.items() if st is None], [])
                self.assertLessEqual(set(structs.values()), ABI['READS']['263.8'])
                if 'MTLComputePipelineDescriptorPrivate' in structs.values():
                    compute.add(f.rsplit('/', 1)[-1])
        self.assertEqual(compute, {'AppleIntelSKLGraphicsMTLDriver', 'AMDMTLBronzeDriver', 'AMDRadeonX5000MTLDriver',
                                   'AMDRadeonX6000MTLDriver'})
        self.assertNotIn('MTLComputePipelineDescriptorPrivate', ABI['READS']['306.3.5'])

    @unittest.skipUnless(os.environ.get('METAL_ADAPTER_METAL27'), 'set METAL_ADAPTER_METAL27 too')
    def test_no_driver_abi_error(self):
        for build, c in cuts().items():
            with self.subTest(build=build):
                record = MAKE['driver_abi'](PSP, c)
                self.assertEqual({k: v['errors'] for k, v in record['drivers'].items() if v['errors']}, {})
                hd = record['drivers']['AppleIntelHD4000GraphicsMTLDriver 11.7.10']['deltas']
                self.assertIn(['super', 'MTLIOAccelDevice', 'instance size 54200 -> %d; the runtime moves the ivars '
                               'of MTLIGAccelDevice' % {'26B131': 54424, '26C62': 54408}[build]], hd)


if __name__ == '__main__':
    unittest.main()
