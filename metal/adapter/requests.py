#!/usr/bin/env python3.14
"""requests.py: another build's compile requests, made on this host from recorded ones. A recorded request names
what a process asked 27's Metal for: a library function (its module, by content), its function constants and
specialized name (type 15), a pipeline's state (type 1: the pipeline script after the module). The same asks, made
through the other build's own Metal27 over its own libraries, give that build's requests; the stand-in records them
(HAO_STANDIN_CAPTURE_DIR) as capture records, which replyseed.py seeds.

  requests.py plan EXPECT --captures DIR --system SYSTEM --out PLAN [--only boot|all]
      PLAN (json): one unit per recorded request that names a System library function (type 15) or a pipeline whose
      stages it can name (type 1): its library by System path, its function by name, its constants by name, the
      pipeline's state as descriptor key paths; SYSTEM is the recording's own System (its libraries identify each
      module). Requests it cannot express are listed with the reason
  requests.py run PLAN --system SYSTEM --bundle BUNDLE --hostrt RT --out DIR [--jobs N]
      every unit through the requests driver (requests/driver.m) in a process of its own, under the host replay with
      BUNDLE's Metal27 and stand-in, the libraries read from SYSTEM: DIR/units/U/cap/*.cap and DIR/run.json
  requests.py check RUN --captures DIR
      the recording's own build: each unit's requests against the recorded request it was planned from (byte for
      byte, else the differing fields); DIR/proof.json
  requests.py collect RUN --proof PROOF --out SET
      another build's run: the counterpart of every proven request (same unit, same type, function and stage) as a
      capture set (PROG-PID-SEQ.cap, index.json) for replyseed.py build
  requests.py decode CAP...
      what a record asks for (json)
  requests.py make OUT --store STORE --pack PACK_TREE [--build 26C62] [--jobs N]
      all of it from requests/pins.json: the recording's and the target's System and Rosetta cryptex (cp -c copies,
      checked, attached read-only, detached and deleted at the end), both builds' adapter bundles (make.py bundle:
      this checkout's stand-in), the host runtime (make.py host-runtime --pack PACK_TREE, the target's
      gpu-hd4000-metal27 tree), plan, run and check on the recording's build (every WindowServer request must be
      remade byte for byte), run and collect on the target for every fill, replyseed.py build over the recorded and
      the remade requests (the host's 32023 as replay engine, recorded), replyseed.py hits for WindowServer's remade
      requests: OUT/artifacts/metal27-requests-BUILD-DATE-HASH and metal27-replies-BUILD-DATE-HASH, with SHA256SUMS

Fills (run --fill): a constant the target's library declares and the recording's did not (27.3's QuartzCore
fixed_frag_lpf_cpf has fc_color_match_skip_premultiply0 and 1) has no recorded value: unset (the recording's
values only), zero, one. The recordings set every constant of a function, so 27.3's QuartzCore likely sets these too;
the type-1 requests made with them unset and with them 0 are the same bytes.

Type 15 (MTLSpecializeFunctionToArchive) carries, besides the module and the specialized name, a 32-byte hash at
0x38: SHA-256 of the request type (u32 15), the module's SHA-256 (the HASH tag of the library's function), the
constant-values block, and the specialized name's -[NSString hash] (u64) when there is one (27's Metal
createSpecializedFunctionHashForArchive). spec15_hash computes it; it never needs a value from the recording.
"""
import argparse
import collections
import concurrent.futures
import hashlib
import json
import os
from pathlib import Path
import re
import runpy
import shutil
import struct
import subprocess
import sys

HERE = Path(__file__).resolve().parent
DRIVER_SRC = HERE / 'requests' / 'driver.m'

# --- the pipeline script (AIRP flatbuffer, 27's Metal: the bytes after a type-1 request's module) -------------------
# Air.PipelineScript and the tables a render or compute pipeline uses: field name, type (scalar, String, a table, a
# Vector of either), default; in field-id order, as the schema 27's Metal toolchain carries (BFBS, file id AIRP).
SCHEMA = {
    'PipelineScript': [('version', 'Version', 0), ('generator', 'UByte', 0), ('pipeline_type', 'UType', 0),
                       ('pipeline', 'Union', 0)],
    'Version': 'struct',
    'RenderPipelineDescriptor': [('vertex_function', 'String', 0), ('fragment_function', 'String', 0),
                                 ('vertex_descriptor', 'VertexFunctionDescriptor', 0),
                                 ('fragment_descriptor', 'FragmentFunctionDescriptor', 0)],
    'ComputePipelineDescriptor': [('compute_function', 'String', 0),
                                  ('compute_descriptor', 'ComputeFunctionDescriptor', 0)],
    'VertexFunctionDescriptor': [
        ('max_call_stack_depth', 'ULong', 1), ('input_descriptor', 'VertexDescriptor', 0),
        ('rasterization_enabled', 'Bool', 1), ('input_primitive_topology', 'UByte', 0),
        ('max_tessellation_factor', 'ULong', 16), ('tessellation_factor_scale_enabled', 'Bool', 0),
        ('tessellation_factor_format', 'UByte', 0), ('tessellation_control_point_index_type', 'UByte', 0),
        ('tessellation_factor_step_function', 'UByte', 0), ('tessellation_output_winding_order', 'UByte', 0),
        ('tessellation_partition_mode', 'UByte', 0), ('max_vertex_amplification_count', 'ULong', 1),
        ('vertex_amplification_mode', 'UByte', 0), ('buffers', 'Vector:PipelineBufferDescriptor', 0),
        ('support_indirect_command_buffers', 'UByte', 0), ('support_external_binary_functions', 'Bool', 0),
        ('texture_write_rounding_mode', 'UByte', 0), ('clip_distance_enable_mask', 'UByte', 255),
        ('depth_compare_clamp_mask', 'UInt', 0), ('needs_custom_border_color_samplers', 'Bool', 0),
        ('linked_functions', 'LinkedFunctions', 0), ('function_options', 'FunctionOptions', 0)],
    'FragmentFunctionDescriptor': [
        ('max_call_stack_depth', 'ULong', 1), ('rasterization_enabled', 'Bool', 1),
        ('alpha_to_coverage_enabled', 'UByte', 0), ('alpha_to_one_enabled', 'UByte', 0),
        ('raster_sample_count', 'ULong', 1), ('color_sample_count', 'ULong', 0), ('sample_mask', 'ULong', 0),
        ('sample_coverage', 'Float', 0), ('sample_coverage_invert', 'Bool', 0),
        ('color_attachments', 'Vector:FragmentColorAttachmentDescriptor', 0),
        ('depth_attachment_pixel_format', 'UShort', 0), ('stencil_attachment_pixel_format', 'UShort', 0),
        ('buffers', 'Vector:PipelineBufferDescriptor', 0), ('support_indirect_command_buffers', 'UByte', 0),
        ('support_external_binary_functions', 'Bool', 0), ('texture_write_rounding_mode', 'UByte', 0),
        ('logic_operation_enabled', 'Bool', 0), ('logic_operation', 'UByte', 0), ('alpha_test_enabled', 'Bool', 0),
        ('alpha_test_function', 'UByte', 0), ('point_smooth_enabled', 'Bool', 0),
        ('depth_stencil_write_disabled', 'Bool', 0), ('opengl_mode', 'Bool', 0),
        ('needs_custom_border_color_samplers', 'Bool', 0), ('depth_compare_clamp_mask', 'UInt', 0),
        ('linked_functions', 'LinkedFunctions', 0), ('color_attachment_mapping_state', 'UByte', 0),
        ('function_options', 'FunctionOptions', 0)],
    'ComputeFunctionDescriptor': [
        ('threadgroup_size_is_multiple_of_thread_execution_width', 'Bool', 0),
        ('max_total_threads_per_threadgroup', 'ULong', 0), ('max_call_stack_depth', 'ULong', 1),
        ('stage_input_descriptor', 'StageInputOutputDescriptor', 0), ('buffers', 'Vector:PipelineBufferDescriptor', 0),
        ('support_indirect_command_buffers', 'UByte', 0), ('support_external_binary_functions', 'Bool', 0),
        ('texture_write_rounding_mode', 'UByte', 0), ('needs_custom_border_color_samplers', 'Bool', 0),
        ('linked_functions', 'LinkedFunctions', 0), ('required_threads_per_threadgroup', 'Vector:ULong', 0),
        ('function_options', 'FunctionOptions', 0), ('optimize_for_persistent_kernel', 'Bool', 0),
        ('forward_progress_usage', 'UByte', 0), ('contention_relief', 'UByte', 0)],
    'VertexDescriptor': [('attributes', 'Vector:AttributeDescriptor', 0), ('layouts', 'Vector:BufferLayoutDescriptor', 0)],
    'StageInputOutputDescriptor': [('attributes', 'Vector:AttributeDescriptor', 0),
                                   ('layouts', 'Vector:BufferLayoutDescriptor', 0), ('index_buffer_index', 'UInt', 0),
                                   ('index_type', 'UByte', 0)],
    'AttributeDescriptor': [('format', 'UByte', 0), ('offset', 'ULong', 0), ('buffer_index', 'UInt', 0)],
    'BufferLayoutDescriptor': [('step_function', 'UByte', 1), ('step_rate', 'ULong', 1), ('stride', 'ULong', 0)],
    'PipelineBufferDescriptor': [('mutability', 'UByte', 0)],
    'FragmentColorAttachmentDescriptor': [
        ('pixel_format', 'UShort', 0), ('write_mask', 'UByte', 15), ('blending_enabled', 'UByte', 0),
        ('alpha_blend_operation', 'UByte', 0), ('rgb_blend_operation', 'UByte', 0),
        ('destination_alpha_blend_factor', 'UByte', 0), ('destination_rgb_blend_factor', 'UByte', 0),
        ('source_alpha_blend_factor', 'UByte', 1), ('source_rgb_blend_factor', 'UByte', 1)],
    'LinkedFunctions': [('functions', 'Vector:String', 0), ('private_functions', 'Vector:String', 0),
                        ('groups', 'Vector:FunctionGroup', 0)],
    'FunctionGroup': [('name', 'String', 0), ('functions', 'Vector:String', 0)],
    'FunctionOptions': [('shader_validation', 'UByte', 0), ('shader_reflection', 'ULong', 0),
                        ('shader_validation_configuration', 'Opaque', 0), ('enable_performance_statistics', 'Bool', 0),
                        ('enable_post_vertex_dump', 'Bool', 0), ('enable_post_mesh_dump', 'Bool', 0),
                        ('enable_acceleration_structure_viewer_instrumentation', 'Bool', 0),
                        ('enable_resource_usage_instrumentation', 'Bool', 0), ('max_num_registers', 'ULong', 0),
                        ('post_vertex_dump_buffer_index', 'UInt', 0)],
}
UNION = {1: 'RenderPipelineDescriptor', 2: 'ComputePipelineDescriptor', 3: 'TileRenderPipelineDescriptor',
         4: 'MeshRenderPipelineDescriptor'}
SCALAR = {'Bool': '<B', 'UByte': '<B', 'UType': '<B', 'UShort': '<H', 'UInt': '<I', 'ULong': '<Q', 'Float': '<f'}


class FB:
    """A flatbuffer table at POS of B (checked reads)."""
    def __init__(self, b, pos):
        if pos < 0 or pos + 4 > len(b):
            raise ValueError('table outside the buffer')
        self.b, self.pos = b, pos
        self.vt = pos - struct.unpack_from('<i', b, pos)[0]
        if self.vt < 0 or self.vt + 4 > len(b):
            raise ValueError('vtable outside the buffer')
        self.vs = struct.unpack_from('<H', b, self.vt)[0]

    def off(self, i):
        o = 4 + 2 * i
        return struct.unpack_from('<H', self.b, self.vt + o)[0] if o < self.vs else 0

    def ref(self, i):
        p = self.pos + self.off(i)
        return p + struct.unpack_from('<I', self.b, p)[0]


def fb_string(b, p):
    n = struct.unpack_from('<I', b, p)[0]
    if p + 4 + n >= len(b) or b[p + 4 + n] != 0:
        raise ValueError('bad string')
    return b[p + 4:p + 4 + n].decode()


def fb_table(b, pos, name):
    """{field: value} of the table NAME at POS: only fields present in the buffer (a default value written out is
    kept, so the writer's choice is preserved); vectors of tables as lists of dicts."""
    t, out = FB(b, pos), {}
    fields = SCHEMA[name]
    for i in range((t.vs - 4) // 2):
        if not t.off(i):
            continue
        if i >= len(fields):
            raise ValueError(f'{name}: field {i} not in the schema')
        f, typ, _ = fields[i]
        p = t.pos + t.off(i)
        if typ in SCALAR:
            out[f] = struct.unpack_from(SCALAR[typ], b, p)[0]
        elif typ == 'String':
            out[f] = fb_string(b, t.ref(i))
        elif typ == 'Version':
            out[f] = list(struct.unpack_from('<3I', b, p))
        elif typ == 'Union':
            out[f] = ('union', t.ref(i))
        elif typ.startswith('Vector:'):
            el, v = typ[7:], t.ref(i)
            n = struct.unpack_from('<I', b, v)[0]
            items = []
            for k in range(n):
                e = v + 4 + 4 * k
                if el == 'String':
                    items.append(fb_string(b, e + struct.unpack_from('<I', b, e)[0]))
                elif el == 'ULong':
                    items.append(struct.unpack_from('<Q', b, v + 4 + 8 * k)[0])
                else:
                    items.append(fb_table(b, e + struct.unpack_from('<I', b, e)[0], el))
            out[f] = items
        elif typ == 'Opaque':
            out[f] = 'opaque'
        else:
            out[f] = fb_table(b, t.ref(i), typ)
    if name == 'PipelineScript' and 'pipeline' in out:
        kind = UNION.get(out.get('pipeline_type'))
        if kind not in SCHEMA:
            raise ValueError(f'pipeline type {out.get("pipeline_type")} not read here')
        out['pipeline'] = fb_table(b, out['pipeline'][1], kind)
    return out


def pipeline_script(b):
    if len(b) < 8 or b[4:8] != b'AIRP':
        raise ValueError('no pipeline script (AIRP)')
    return fb_table(b, struct.unpack_from('<I', b, 0)[0], 'PipelineScript')


# --- requests ---------------------------------------------------------------------------------------------------------
def words(r, n=64):
    return struct.unpack_from(f'<{n}I', r)


def pair(r, at):
    o, n = struct.unpack_from('<II', r, at)
    return o, n


def constant_size(t):
    """Bytes of one value of MTLDataType T in a constant-values block, or None."""
    for lo, hi, size in ((3, 6, 4), (16, 19, 2), (29, 36, 4), (37, 44, 2), (45, 56, 1), (81, 88, 8), (121, 124, 2)):
        if lo <= t <= hi:
            return size * ((t - lo) % 4 + 1)
    return None


def constants_block(blk):
    """[(index, MTLDataType, value bytes)] of a type-15 constant-values block: u32 count, then per value u16 index,
    u8 type, the value."""
    if len(blk) < 4:
        raise ValueError('short constants block')
    n, at, out = struct.unpack_from('<I', blk)[0], 4, []
    for _ in range(n):
        idx, typ = struct.unpack_from('<HB', blk, at)
        size = constant_size(typ)
        if size is None:
            raise ValueError(f'constant type {typ}')
        out.append((idx, typ, blk[at + 3:at + 3 + size]))
        at += 3 + size
    if at != len(blk):
        raise ValueError(f'constants block: {len(blk) - at} bytes left')
    return out


def ns_hash(s, tool):
    """-[NSString hash] of S, from the x86_64 helper TOOL (CFString's hash)."""
    out = subprocess.run([str(tool), s], capture_output=True, text=True, check=True, timeout=120).stdout.split()
    return int(out[-1], 16)


def spec15_hash(module, block, name_hash=None):
    """The 32-byte hash 27's Metal puts at 0x38 of a type-15 request."""
    m = struct.pack('<I', 15) + hashlib.sha256(module).digest() + block
    if name_hash is not None:
        m += struct.pack('<Q', name_hash)
    return hashlib.sha256(m).digest()


SPEC_NAME = 0xa8   # the specialized name's (offset, size) pair in a type-15 request (standin.c SPEC27)


def decode(cap):
    """What the capture record CAP (replyseed.read_cap) asks for: type, function name, module, and for type 15 the
    constants and specialized name, for type 1 the pipeline script."""
    r, t = cap['request'], cap['type']
    d = {'type': t, 'bound': cap['plugin'] != 0xffffffff}
    if t not in (1, 15) or len(r) < 0x100:
        return d
    w = words(r)
    no, nl, mo, ms = w[22], w[23], w[24], w[25]
    if no + nl > len(r) or mo + ms > len(r):
        return d
    d['name'] = r[no:no + nl].rstrip(b'\0').decode(errors='replace')
    d['module'] = r[mo:mo + ms]
    d['module_sha256'] = hashlib.sha256(d['module']).hexdigest()
    if t == 15:
        co, cn = pair(r, 8)
        d['constants'] = constants_block(r[co:co + cn]) if cn else None
        d['constants_block'] = r[co:co + cn]
        so, sn = pair(r, SPEC_NAME)
        d['specialized_name'] = r[so:so + sn].rstrip(b'\0').decode() if sn else None
        d['hash'] = r[56:88]
    else:
        tail = r[mo + ms:]
        try:
            d['script'] = pipeline_script(tail)
        except (ValueError, struct.error, KeyError) as e:
            d['script_error'] = str(e)
    return d


# --- the recording's System libraries ----------------------------------------------------------------------------------
def seed_tools():
    return runpy.run_path(str(HERE / 'replyseed.py'))


def library_index(system):
    """{module SHA-256: [(System path, function name)]} of every function of every *.metallib under SYSTEM (the
    library's HASH tag, the SHA-256 of the function's module), AIR slices of fat containers included."""
    sys.path.insert(0, str(HERE.parent / 'shaders' / 'metallib' / 'lib'))
    import fat_container   # noqa: E402
    import mtlb            # noqa: E402
    root, out = Path(system), {}
    for dp, _, fns in os.walk(root):
        for f in sorted(fns):
            p = Path(dp) / f
            if not f.endswith('.metallib') or p.is_symlink():
                continue
            data = p.read_bytes()
            blobs = [data] if data[:4] == b'MTLB' else []
            if data[:4] == b'\xca\xfe\xba\xbe':
                try:
                    blobs = [fat_container.split(data)[i][3] for i in fat_container.air_slices(data)]
                except ValueError:
                    blobs = []
            for b in blobs:
                try:
                    lib = mtlb.parse(b)
                except ValueError:
                    continue
                for fn in lib['fns']:
                    out.setdefault(fn['hash'].hex(), []).append(('/' + str(p.relative_to(root)), fn['name']))
    return out


# --- plan ---------------------------------------------------------------------------------------------------------------
VERTEX = {'max_call_stack_depth': 'maxVertexCallStackDepth', 'rasterization_enabled': 'rasterizationEnabled',
          'input_primitive_topology': 'inputPrimitiveTopology', 'max_tessellation_factor': 'maxTessellationFactor',
          'tessellation_factor_scale_enabled': 'tessellationFactorScaleEnabled',
          'tessellation_factor_format': 'tessellationFactorFormat',
          'tessellation_control_point_index_type': 'tessellationControlPointIndexType',
          'tessellation_factor_step_function': 'tessellationFactorStepFunction',
          'tessellation_output_winding_order': 'tessellationOutputWindingOrder',
          'tessellation_partition_mode': 'tessellationPartitionMode',
          'max_vertex_amplification_count': 'maxVertexAmplificationCount',
          'support_indirect_command_buffers': 'supportIndirectCommandBuffers'}
FRAGMENT = {'max_call_stack_depth': 'maxFragmentCallStackDepth', 'rasterization_enabled': 'rasterizationEnabled',
            'alpha_to_coverage_enabled': 'alphaToCoverageEnabled', 'alpha_to_one_enabled': 'alphaToOneEnabled',
            'raster_sample_count': 'rasterSampleCount', 'depth_attachment_pixel_format': 'depthAttachmentPixelFormat',
            'stencil_attachment_pixel_format': 'stencilAttachmentPixelFormat',
            'support_indirect_command_buffers': 'supportIndirectCommandBuffers'}
COMPUTE = {'threadgroup_size_is_multiple_of_thread_execution_width': 'threadGroupSizeIsMultipleOfThreadExecutionWidth',
           'forward_progress_usage': 'forwardProgressUsage',
           'max_total_threads_per_threadgroup': 'maxTotalThreadsPerThreadgroup', 'max_call_stack_depth': 'maxCallStackDepth',
           'support_indirect_command_buffers': 'supportIndirectCommandBuffers'}
ATTACHMENT = {'pixel_format': 'pixelFormat', 'write_mask': 'writeMask', 'blending_enabled': 'blendingEnabled',
              'alpha_blend_operation': 'alphaBlendOperation', 'rgb_blend_operation': 'rgbBlendOperation',
              'destination_alpha_blend_factor': 'destinationAlphaBlendFactor',
              'destination_rgb_blend_factor': 'destinationRGBBlendFactor',
              'source_alpha_blend_factor': 'sourceAlphaBlendFactor', 'source_rgb_blend_factor': 'sourceRGBBlendFactor'}
ATTRIBUTE = {'format': 'format', 'offset': 'offset', 'buffer_index': 'bufferIndex'}
LAYOUT = {'step_function': 'stepFunction', 'step_rate': 'stepRate', 'stride': 'stride'}
STAGE_IN = {'index_buffer_index': 'indexBufferIndex', 'index_type': 'indexType'}


def descriptor_settings(script):
    """([key path, value]...) of the pipeline descriptor that gives SCRIPT's state, and the fields it does not set
    (Metal writes them itself, or this tool does not know them: the byte comparison decides)."""
    p, out, left = script['pipeline'], [], []

    def table(t, keys, prefix, where):
        for k, v in t.items():
            if k in keys:
                out.append([prefix + keys[k], v])
            else:
                left.append(f'{where}.{k}')

    def items(lst, keys, prefix, where):
        for i, t in enumerate(lst):
            table(t, keys, f'{prefix}[{i}].', f'{where}[{i}]')

    def buffers(lst, prefix):
        for i, t in enumerate(lst):
            if t.get('mutability'):
                out.append([f'{prefix}[{i}].mutability', t['mutability']])

    def stage_in(sd, prefix, where):
        items(sd.get('attributes', []), ATTRIBUTE, prefix + 'attributes', where + '.attributes')
        items(sd.get('layouts', []), LAYOUT, prefix + 'layouts', where + '.layouts')
        table({k: v for k, v in sd.items() if k not in ('attributes', 'layouts')}, STAGE_IN, prefix, where)

    if script['pipeline_type'] == 1:
        v = dict(p.get('vertex_descriptor', {}))
        if 'input_descriptor' in v:
            stage_in(v.pop('input_descriptor'), 'vertexDescriptor.', 'vertex.input_descriptor')
        buffers(v.pop('buffers', []), 'vertexBuffers')
        table(v, VERTEX, '', 'vertex')
        f = dict(p.get('fragment_descriptor', {}))
        items(f.pop('color_attachments', []), ATTACHMENT, 'colorAttachments', 'fragment.color_attachments')
        buffers(f.pop('buffers', []), 'fragmentBuffers')
        if 'rasterization_enabled' in f and any(k == 'rasterizationEnabled' for k, _ in out):
            f.pop('rasterization_enabled')
        table(f, FRAGMENT, '', 'fragment')
    elif script['pipeline_type'] == 2:
        c = dict(p.get('compute_descriptor', {}))
        if 'stage_input_descriptor' in c:
            stage_in(c.pop('stage_input_descriptor'), 'stageInputDescriptor.', 'compute.stage_input_descriptor')
        buffers(c.pop('buffers', []), 'buffers')
        if c.get('required_threads_per_threadgroup') == [0, 0, 0]:
            c.pop('required_threads_per_threadgroup')
        table(c, COMPUTE, '', 'compute')
    return out, left


def function_step(d, path):
    """A function step for the decoded type-15 request D (its function in the library at PATH)."""
    return {'op': 'function', 'lib': path, 'name': d['name'], 'specializedName': d['specialized_name'],
            'constants': [{'name': None, 'index': i, 'type': t, 'value': v.hex()} for i, t, v in d['constants']]
            if d['constants'] is not None else [], 'options': 0}


def step_key(s):
    return json.dumps({k: s[k] for k in ('lib', 'name', 'specializedName', 'constants')}, sort_keys=True)


def plan(expect, captures, system, out, only='boot', index=None):
    """The plan (see the module doc): {'units', 'unplanned', 'libraries'}; constants still by index (name_constants
    adds names)."""
    S = seed_tools()
    want = json.loads(Path(expect).read_text())['requests']
    groups = {}
    for c in S['load_captures'](captures):
        groups.setdefault(S['group_id'](c), []).append(c)
    idx = index if index is not None else library_index(system)
    decoded = {g: decode(cs[0]) for g, cs in groups.items()}
    lib_of = lambda d: [p for p, n in idx.get(d.get('module_sha256', ''), []) if n == d.get('name')]
    by_name = collections.defaultdict(set)
    for entries in idx.values():
        for p, n in entries:
            by_name[n].add(p)
    # every type-15 request whose module is a System library function: the specializations type-1 stages can name
    # (a module can be in several libraries, e.g. a framework's and its iOSSupport twin: each is a candidate; the
    # library's platform is part of the request)
    specs = {}
    for g, d in decoded.items():
        if d['type'] == 15 and 'module' in d and lib_of(d):
            specs[g] = [function_step(d, lib) for lib in lib_of(d)[:3]]
    units, unplanned = [], []

    def selected(g):
        e = want.get(g, {})
        return only == 'all' or e.get('windowserver')

    for g in sorted(groups):
        d = decoded[g]
        if not selected(g) or d['type'] not in (1, 15):
            continue
        name = Path(groups[g][0]['file']).name
        if d['type'] == 15:
            if g not in specs:
                unplanned.append({'request': g, 'record': name, 'type': 15, 'why': 'its module is no System library function'
                                  if 'module' in d else 'not a function request'})
                continue
            for k, st in enumerate(specs[g]):
                units.append({'id': f'f-{g[:16]}-{k}', 'for': g, 'record': name, 'type': 15, 'steps': [dict(st, id='f')]})
            continue
        if 'script' not in d:
            unplanned.append({'request': g, 'record': name, 'type': 1, 'why': d.get('script_error', 'no module')})
            continue
        sc = d['script']
        if sc['pipeline_type'] == 1:
            stages = [('vertex', sc['pipeline'].get('vertex_function')), ('fragment', sc['pipeline'].get('fragment_function'))]
        elif sc['pipeline_type'] == 2:
            stages = [('function', sc['pipeline'].get('compute_function'))]
        else:
            unplanned.append({'request': g, 'record': name, 'type': 1, 'why': f'pipeline type {sc["pipeline_type"]}'})
            continue
        own_libs = lib_of(d)
        choices = []
        for role, n in stages:
            if n is None:
                choices.append([(role, None)])
                continue
            cands = []
            if n == d['name'] and own_libs:
                cands += [(role, {'lib': lib, 'name': n}) for lib in own_libs[:3]]
            else:
                seen = set()
                for sg in sorted(specs):
                    for s in specs[sg]:
                        if s['specializedName'] == n or (s['name'] == n and not s['specializedName']):
                            k = step_key(s)
                            if k not in seen:
                                seen.add(k); cands.append((role, s))
                if n != d['name']:
                    near = [p for p in sorted(by_name.get(n, ())) if own_libs and p == own_libs[0]] or sorted(by_name.get(n, ()))
                    cands += [(role, {'lib': p, 'name': n}) for p in near[:3]]
            if not cands:
                break
            choices.append(cands)
        if len(choices) != len(stages):
            unplanned.append({'request': g, 'record': name, 'type': 1,
                              'why': f'no System function or recorded specialization named {n}'})
            continue
        settings, left = descriptor_settings(sc)
        options = 1 if words(groups[g][0]['request'])[1] & 1 else 0
        combos = [[]]
        for cs in choices:
            combos = [c + [x] for c in combos for x in cs]
        for k, combo in enumerate(combos[:16]):
            steps, refs = [], {}
            for role, f in combo:
                if f is None:
                    refs[role] = None
                elif f.get('op') == 'function':
                    steps.append(dict(f, id=role)); refs[role] = role
                else:
                    refs[role] = f
            op = 'render' if sc['pipeline_type'] == 1 else 'compute'
            ps = {'op': op, 'options': options, 'set': settings}
            ps.update({'vertex': refs['vertex'], 'fragment': refs['fragment']} if op == 'render' else {'function': refs['function']})
            units.append({'id': f'p-{g[:16]}-{k}', 'for': g, 'record': name, 'type': 1, 'stage': d['name'],
                          'unset': left, 'steps': steps + [ps]})
    libs = sorted({s['lib'] for u in units for s in u['steps'] if s.get('lib')} |
                  {r['lib'] for u in units for s in u['steps'] for r in (s.get('vertex'), s.get('fragment'), s.get('function'))
                   if isinstance(r, dict)})
    return {'format': 1, 'what': 'requests.py plan', 'captures': [Path(c).name for c in captures], 'only': only,
            'libraries': libs, 'units': units, 'unplanned': unplanned}


# --- run ----------------------------------------------------------------------------------------------------------------
def build_driver(work):
    """requests/driver.m for x86_64, signed ad hoc (a linker-signed x86_64 binary built here can hang at launch under
    Rosetta; the ad hoc signature does not)."""
    d = Path(work) / 'requests-driver'
    subprocess.run(['xcrun', 'clang', '-arch', 'x86_64', '-mmacosx-version-min=27.0', '-O1', '-Wall', '-fobjc-arc',
                    '-framework', 'Foundation', '-framework', 'Metal', str(DRIVER_SRC), '-o', str(d)], check=True)
    subprocess.run(['codesign', '-f', '-s', '-', str(d)], check=True, capture_output=True)
    return d


def driver_env(rt, bundle, out, replies):
    """The host replay's environment (host-replay.sh) with the stand-in recording every request into OUT/cap and
    answering repeats from the shared folder REPLIES."""
    rt, b = Path(rt).resolve(), Path(bundle).resolve()
    return {'HOME': os.environ.get('HOME', '/'), 'PATH': '/usr/bin:/bin', 'TMPDIR': f'{out}/tmp/',
            'DYLD_INSERT_LIBRARIES': str(rt / 'bin/ip.dylib'), 'DYLD_FRAMEWORK_PATH': str(b / 'fw'),
            'DYLD_LIBRARY_PATH': str(rt / 'dl'), 'RP_ROOT': str(rt / 'root'), 'RP_DEVICE_CLASS': 'MTLIGAccelDevice',
            'RP_STEP0': '9', 'RP_SLEEP': '0', 'RP_OUT': f'{out}/tmp', 'RP_CACHE_DIR': f'{out}/cache/',
            'RP_PCI_ID': '0x01668086', 'RP_REGISTRY_ID': '0x100000a1f', 'RP_MAX_RESOURCE': '1610612736',
            'RP_SHARED_MEMORY': '1610612736', 'HAO_ACCEL_PORT': '0x4d54', 'HAO_DEVICE_CLASS': 'MTLIGAccelDevice',
            'HAO_DRIVER_BUNDLE': str(rt / 'bundles/AppleIntelHD4000GraphicsMTLDriver.bundle'),
            'HAO_MTLCOMPILER_3802': str(rt / 'fw/MTLCompiler.framework/Versions/3802/MTLCompiler'),
            'HAO_MTLCOMPILER_31001': str(rt / 'fw/MTLCompiler.framework/Versions/31001/MTLCompiler'),
            'HAO_LLVM_HELPER_31001': str(rt / 'fw/GPUCompiler.framework/Versions/31001/Libraries/libLLVM_helper.dylib'),
            'HAO_METAL_COMPAT': str(rt / 'dl/libhaoMetalCompilerCompat.dylib'), 'HAO_METAL27_INTERNAL': '1',
            'MTL_MONOLITHIC_COMPILER': '1', 'HAO_FE_MODULE_CACHE': f'{out}/tmp/metalfe',
            'HAO_DOWNGRADE_TEMPLATE': str(b / 'lib/downgrade-template.req7'), 'HAO_STANDIN_CAPTURE_DIR': f'{out}/cap',
            'HAO_REPLY_CACHE': 'cache', 'HAO_REPLY_CACHE_DIR': str(replies), 'HAO_REPLY_CACHE_MB': '100000'}


def run_driver(driver, unit_plan, system, rt, bundle, out, replies, timeout=1800):
    """One driver process over UNIT_PLAN (libraries by System path, read under SYSTEM); OUT/cap, OUT/stdout.txt."""
    out = Path(out).resolve()
    if out.exists():
        shutil.rmtree(out)
    for d in ('cap', 'tmp', 'cache'):
        (out / d).mkdir(parents=True)
    p = dict(unit_plan, libraries={lib: str(Path(system).resolve() / lib.lstrip('/')) for lib in unit_plan['libraries']})
    (out / 'plan.json').write_text(json.dumps(p, indent=1))
    try:
        r = subprocess.run([str(driver), str(out / 'plan.json')], env=driver_env(rt, bundle, out, replies),
                           cwd=str(Path(bundle).resolve()), capture_output=True, text=True, timeout=timeout,
                           errors='replace')
        rc, so, se = r.returncode, r.stdout, r.stderr
    except subprocess.TimeoutExpired as e:
        rc, so, se = 'timeout', e.stdout or '', e.stderr or ''
        so, se = (x.decode(errors='replace') if isinstance(x, bytes) else x for x in (so, se))
    (out / 'stdout.txt').write_text(so)
    (out / 'stderr.txt').write_text(se[-200000:])
    shutil.rmtree(out / 'tmp', ignore_errors=True)
    shutil.rmtree(out / 'cache', ignore_errors=True)
    return {'rc': rc, 'steps': [l for l in so.splitlines() if l.startswith('[requests] STEP')],
            'caps': sorted(x.name for x in (out / 'cap').glob('*.cap'))}


def unit_plan(u):
    libs = {s['lib'] for s in u['steps'] if s.get('lib')}
    libs |= {r['lib'] for s in u['steps'] for r in (s.get('vertex'), s.get('fragment'), s.get('function'))
             if isinstance(r, dict)}
    return {'libraries': sorted(libs), 'units': [u]}


def name_constants(p, driver, system, rt, bundle, work):
    """Give every constant of P's function steps its name, from the recording's own library (Metal's reflection, the
    driver's describe): a value is then set by name on any build."""
    libs = sorted({s['lib'] for u in p['units'] for s in u['steps'] if s.get('op') == 'function'})
    up = {'libraries': libs, 'units': [{'id': 'describe', 'steps': [{'op': 'describe', 'lib': l} for l in libs]}]}
    r = run_driver(driver, up, system, rt, bundle, Path(work) / 'describe', Path(work) / 'replies-describe')
    names, at = {}, 0
    lines = (Path(work) / 'describe' / 'stdout.txt').read_text().splitlines()
    for line in lines:
        if line.startswith('[requests] UNIT describe begin'):
            at = 0
        if line.startswith('[requests] DESCRIBE '):
            d = json.loads(line.split(' ', 2)[2])
            names[(libs[at], d['name'])] = {c['index']: (c['name'], c['type']) for c in d['constants']}
        elif line.startswith('[requests] STEP describe'):
            at += 1
    if r['rc'] != 0 or at != len(libs):
        raise SystemExit(f'describe failed (rc {r["rc"]}): {Path(work) / "describe"}')
    for u in p['units']:
        for s in u['steps']:
            if s.get('op') != 'function':
                continue
            have = names.get((s['lib'], s['name']), {})
            s['known'] = sorted(n for n, _ in have.values())
            for c in s['constants']:
                n = have.get(c['index'])
                if n and n[1] == c['type']:
                    c['name'] = n[0]
                else:
                    u.setdefault('notes', []).append(f'constant {c["index"]} of {s["name"]}: no name of that type')
    return p


def run(plan_path, system, bundle, rt, out, jobs=None, only_units=None, fill='unset'):
    """FILL: what a function step sets the constants the recording's library did not have to (unset, zero, one)."""
    out = Path(out).resolve()
    out.mkdir(parents=True, exist_ok=True)
    p = json.loads(Path(plan_path).read_text())
    for u in p['units']:
        for s in u['steps']:
            if s.get('op') == 'function' and 'known' in s:
                s['fill'] = {'known': s['known'], 'value': fill}
    driver = build_driver(out)
    units = [u for u in p['units'] if not only_units or u['id'] in only_units]
    results = {}
    with concurrent.futures.ThreadPoolExecutor(max_workers=jobs or os.cpu_count()) as ex:
        futs = {ex.submit(run_driver, driver, unit_plan(u), system, rt, bundle, out / 'units' / u['id'],
                          out / 'replies'): u['id'] for u in units}
        for f in concurrent.futures.as_completed(futs):
            results[futs[f]] = f.result()
            r = results[futs[f]]
            print(f'requests: {futs[f]} rc={r["rc"]} {len(r["caps"])} requests '
                  + ' '.join(s.split(' ', 4)[-1][:80] for s in r['steps'] if 'FAIL' in s), file=sys.stderr)
    (out / 'run.json').write_text(json.dumps({'plan': str(Path(plan_path).resolve()), 'system': str(system), 'fill': fill,
                                              'bundle': str(bundle), 'hostrt': str(rt), 'units': results},
                                             indent=1, sort_keys=True) + '\n')
    return results


# --- check and collect --------------------------------------------------------------------------------------------------
def unit_caps(run_dir, unit):
    S = seed_tools()
    return [S['read_cap'](p) for p in sorted((Path(run_dir) / 'units' / unit / 'cap').glob('*.cap'),
                                             key=lambda q: int(q.stem.rsplit('-', 1)[1]))]


def describe_diff(a, b):
    """Where request B (made here) differs from A (recorded): a short text."""
    ra, rb = a['request'], b['request']
    out = []
    if a['target_data'] != b['target_data']:
        out.append('target data')
    if len(ra) != len(rb):
        out.append(f'size {len(ra)} vs {len(rb)}')
    da, db = decode(a), decode(b)
    if da.get('module_sha256') != db.get('module_sha256'):
        out.append('module')
    if da.get('script') != db.get('script'):
        out.append('pipeline script')
    if a['type'] == 15 and da.get('constants') != db.get('constants'):
        out.append('constants')
    n = min(len(ra), len(rb))
    diff = [i for i in range(min(n, 0x128)) if ra[i] != rb[i]]
    if diff:
        out.append('header bytes ' + ','.join(hex(i) for i in diff[:8]))
    return '; '.join(out) or 'other bytes'


def check(run_dir, captures, out=None):
    """The recording's build: every request a unit made that is byte for byte a recorded one proves its unit for that
    request (the unit and the request's place in it). {'proven': {group: ...}, 'failed': {group: why}}."""
    S = seed_tools()
    run_dir = Path(run_dir)
    p = json.loads(Path(json.loads((run_dir / 'run.json').read_text())['plan']).read_text())
    groups = {}
    for c in S['load_captures'](captures):
        groups.setdefault(S['group_id'](c), []).append(c)
    proven, near = {}, {}
    for u in p['units']:
        if not (run_dir / 'units' / u['id'] / 'cap').is_dir():
            continue
        caps = unit_caps(run_dir, u['id'])
        for k, c in enumerate(caps):
            g = S['group_id'](c)
            if g in groups and g not in proven:
                proven[g] = {'unit': u['id'], 'index': k, 'type': c['type'], 'name': decode(c).get('name'),
                             'record': Path(groups[g][0]['file']).name, 'planned': g == u['for']}
        if u['for'] not in proven:
            want = groups[u['for']][0]
            same = [c for c in caps if c['type'] == want['type'] and decode(c).get('name') == decode(want).get('name')]
            fails = [l.split(' ', 4)[-1] for l in (run_dir / 'units' / u['id'] / 'stdout.txt').read_text().splitlines()
                     if l.startswith('[requests] STEP') and 'FAIL' in l]
            near.setdefault(u['for'], []).append(
                f'{u["id"]}: ' + (describe_diff(want, same[0]) if same else 'no such request made') +
                (f' ({"; ".join(fails)[:200]})' if fails else ''))
    targets = {u['for'] for u in p['units']}
    failed = {g: near.get(g, ['not run']) for g in sorted(targets - set(proven))}
    res = {'proven': dict(sorted(proven.items())), 'failed': failed,
           'unplanned': {x['request']: x['why'] for x in p['unplanned']}}
    if out:
        Path(out).write_text(json.dumps(res, indent=1, sort_keys=True) + '\n')
    return res


def collect(run_dir, proof, captures, out):
    """Another build's run: the counterpart of every proven request (its unit, its place in it, the same type and
    function) into OUT/FILL/ (the run's fill), each named after the recorded record (process, pid, sequence) it
    stands for; OUT/index.json lists every record of every fill collected so far."""
    S = seed_tools()
    run_dir, out = Path(run_dir), Path(out)
    proof = json.loads(Path(proof).read_text())
    fill = json.loads((run_dir / 'run.json').read_text()).get('fill', 'unset')
    groups = {}
    for c in S['load_captures'](captures):
        groups.setdefault(S['group_id'](c), []).append(c)
    if (out / fill).exists():
        raise SystemExit(f'{out / fill} exists')
    (out / fill).mkdir(parents=True)
    index, missing, caches = [], {}, {}
    for g, pr in sorted(proof['proven'].items()):
        caps = caches.get(pr['unit'])
        if caps is None:
            caps = caches[pr['unit']] = unit_caps(run_dir, pr['unit']) if (run_dir / 'units' / pr['unit']).is_dir() else []
        c = caps[pr['index']] if pr['index'] < len(caps) else None
        if c is None or c['type'] != pr['type'] or decode(c).get('name') != pr['name']:
            missing[g] = f'{pr["unit"]}: no counterpart at {pr["index"]}' + (
                f' ({len(caps)} requests)' if caps else ' (unit not run)')
            continue
        r = groups[g][0]
        rec = dict(c, process=r['process'], pid=r['pid'], seq=r['seq'], key='00' * 32, stack='00' * 32)
        S['write_cap'](out / fill / Path(r['file']).name, rec)
        index.append({'file': f'{fill}/{Path(r["file"]).name}', 'fill': fill, 'type': c['type'], 'bound': c['plugin'] != 0xffffffff,
                      'size': len(c['request']), 'request_sha256': hashlib.sha256(c['request']).hexdigest(),
                      'stands_for': g, 'unit': pr['unit'], 'records': [Path(x['file']).name for x in groups[g]]})
    old = json.loads((out / 'index.json').read_text()) if (out / 'index.json').is_file() else []
    (out / 'index.json').write_text(json.dumps(sorted(old + index, key=lambda e: e['file']), indent=1) + '\n')
    return index, missing


# --- make: everything from the pins ----------------------------------------------------------------------------------
PINS = HERE / 'requests' / 'pins.json'


def sh(*cmd, log=None, **kw):
    cmd = [str(c) for c in cmd]
    print('requests: ' + ' '.join(cmd), file=sys.stderr)
    with open(log, 'w') if log else open(os.devnull, 'w') as f:
        r = subprocess.run(cmd, stdout=f if log else None, stderr=subprocess.STDOUT if log else None, **kw)
    if r.returncode:
        raise SystemExit(f'{cmd[0]} {cmd[1] if len(cmd) > 1 else ""} failed (rc {r.returncode})' + (f': {log}' if log else ''))


class Images:
    """Copies (cp -c) of the pinned disk images, each checked against its pin and attached read-only under WORK;
    detached and deleted on exit."""
    def __init__(self, work, store):
        self.work, self.store, self.mounts = Path(work), Path(store), []

    def attach(self, name, pin, verify=True):
        src = self.store / pin['path']
        img, mnt = self.work / 'img' / f'{name}.dmg', self.work / 'mnt' / name
        img.parent.mkdir(parents=True, exist_ok=True)
        mnt.mkdir(parents=True, exist_ok=True)
        if not img.exists():
            sh('cp', '-c', src, img)
        if verify:
            h = subprocess.run(['shasum', '-a', '256', str(img)], capture_output=True, text=True, check=True).stdout.split()[0]
            if h != pin['sha256']:
                raise SystemExit(f'{src}: sha256 {h}, pinned {pin["sha256"]}')
        sh('hdiutil', 'attach', '-readonly', '-nobrowse', '-noautoopen', '-owners', 'on', '-mountpoint', mnt, img)
        self.mounts.append((mnt, img))
        return mnt

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        for mnt, img in reversed(self.mounts):
            subprocess.run(['hdiutil', 'detach', str(mnt)], capture_output=True)
            if subprocess.run(['mount'], capture_output=True, text=True).stdout.count(f' on {mnt} '):
                subprocess.run(['hdiutil', 'detach', '-force', str(mnt)], capture_output=True)
            img.unlink(missing_ok=True)


def artifact(src_files, out, prefix, build, key_file):
    """OUT/artifacts/PREFIX-BUILD-DATE-<first 12 digits of KEY_FILE's SHA-256>/ holding SRC_FILES ({name: path}),
    with SHA256SUMS."""
    import datetime
    name = f'{prefix}-{build}-{datetime.date.today():%Y%m%d}-{hashlib.sha256(Path(key_file).read_bytes()).hexdigest()[:12]}'
    d = Path(out) / 'artifacts' / name
    d.mkdir(parents=True)
    sums = []
    for n, f in sorted(src_files.items()):
        dst = d / n
        dst.parent.mkdir(parents=True, exist_ok=True)
        if Path(f).is_dir():
            shutil.copytree(f, dst)
        else:
            shutil.copyfile(f, dst)
    for f in sorted(x for x in d.rglob('*') if x.is_file()):
        sums.append(f'{hashlib.sha256(f.read_bytes()).hexdigest()}  {f.relative_to(d)}')
    (d / 'SHA256SUMS').write_text('\n'.join(sums) + '\n')
    return d


def make(out, store, pack, target='26C62', jobs=None, verify=True):
    """From the pins: the recording's and TARGET's System and Rosetta cryptex (copies, attached read-only), each
    build's adapter bundle (this checkout's stand-in), the host runtime (PACK: a gpu-hd4000-metal27 tree for TARGET);
    the plan, its proof on the recording's build, TARGET's requests (every fill), TARGET's reply seed over the
    recorded and the remade requests (replyseed.py build, the host's 32023 as replay engine), WindowServer's hits.
    OUT/artifacts: metal27-requests-TARGET-… and metal27-replies-TARGET-…, each with SHA256SUMS."""
    pins = json.loads(PINS.read_text())
    rec, tgt = pins['recording'], pins['targets'][target]
    out, store, pack = Path(out).resolve(), Path(store).resolve(), Path(pack).resolve()
    expect = HERE.parents[1] / rec['expect']
    captures = store / json.loads(expect.read_text())['capture_set']['store']
    if out.exists():
        raise SystemExit(f'{out} exists; give a new folder')
    out.mkdir(parents=True)
    mo = store / pins['metalold']['path']
    if verify and sha256_file(mo) != pins['metalold']['sha256']:
        raise SystemExit(f'{mo}: not the pinned MetalOld')
    py = [sys.executable, '-I']
    with Images(out / 'work', store) as im:
        A, B = rec['build'], target
        sysA, rosA = im.attach('sys-' + A, rec['system'], verify), im.attach('ros-' + A, rec['rosetta'], verify)
        sysB, rosB = im.attach('sys-' + B, tgt['system'], verify), im.attach('ros-' + B, tgt['rosetta'], verify)
        b = out / 'work' / 'b'
        for build, ros in ((A, rosA), (B, rosB)):
            sh(*py, HERE / 'make.py', 'bundle', b / f'bun-{build}', '--cache', ros / 'System/Library/dyld', '--metalold', mo,
               log=out / 'work' / f'bundle-{build}.log')
        rt = b / 'hostrt'
        sh(*py, HERE / 'make.py', 'host-runtime', rt, '--from', store / pins['runtime']['path'], '--pack', pack,
           log=out / 'work' / 'hostrt.log')
        bunA, bunB = b / f'bun-{A}/metal27-adapter-test', b / f'bun-{B}/metal27-adapter-test'
        r = out / 'work' / 'requests'
        r.mkdir()
        pl = plan(expect, [captures], sysA, r / 'plan.json', 'all')
        name_constants(pl, build_driver(r), sysA, rt, bunA, r)
        (r / 'plan.json').write_text(json.dumps(pl, indent=1) + '\n')
        run(r / 'plan.json', sysA, bunA, rt, r / f'run-{A}', jobs)
        proof = check(r / f'run-{A}', [captures], r / 'proof.json')
        want = json.loads(expect.read_text())['requests']
        boot = [g for g, e in want.items() if e.get('windowserver')]
        lost = [g for g in boot if g not in proof['proven']]
        if lost:
            raise SystemExit(f'{len(lost)} WindowServer requests not remade on {A} (first {lost[0][:16]}): {r / "proof.json"}')
        reqset = r / 'set'
        for fill in tgt['fills']:
            run(r / 'plan.json', sysB, bunB, rt, r / f'run-{B}-{fill}', jobs, fill=fill)
            index, missing = collect(r / f'run-{B}-{fill}', r / 'proof.json', [captures], reqset)
            if missing:
                raise SystemExit(f'{B} ({fill}): {len(missing)} proven requests without a counterpart')
        for f in ('plan.json', 'proof.json'):
            shutil.copyfile(r / f, reqset / f)
        seed = out / 'work' / 'seed'
        sh(*py, HERE / 'replyseed.py', 'build', seed, '--view', pack, '--captures', captures, reqset, '--build', B,
           '--cache', rosB / 'System/Library/dyld', '--other-engine', '--expect', expect,
           *(['--jobs', jobs] if jobs else []), log=out / 'work' / 'seed.log')
        hits_json = out / 'work' / 'hits-windowserver.json'
        cmd = [*py, HERE / 'replyseed.py', 'hits', seed, '--view', pack, '--captures', reqset, '--process',
               'WindowServer', '--build', B, '--cache', rosB / 'System/Library/dyld', '--other-engine', '--hostrt',
               seed / 'work/hostrt', *(['--jobs', jobs] if jobs else [])]
        with open(hits_json, 'w') as so, open(out / 'work' / 'hits.log', 'w') as se:
            if subprocess.run([str(c) for c in cmd], stdout=so, stderr=se).returncode:
                raise SystemExit(f'WindowServer\'s {B} requests are not all served from the seed: {out / "work" / "hits.log"}')
    ra = artifact({p.name: p for p in sorted(reqset.iterdir())}, out, 'metal27-requests', B, reqset / 'index.json')
    sa = artifact({n: seed / n for n in ('manifest.json', 'metal27-replies.tar', 'keys.json', 'timings.json',
                                         'outcomes.json', 'replyseed.json')} | {'hits-windowserver.json': hits_json},
                  out, 'metal27-replies', B, seed / 'metal27-replies.tar')
    print(json.dumps({'requests': str(ra), 'replies': str(sa)}, indent=1))
    return ra, sa


def sha256_file(p):
    h = hashlib.sha256()
    with open(p, 'rb') as f:
        for blk in iter(lambda: f.read(1 << 20), b''):
            h.update(blk)
    return h.hexdigest()


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = ap.add_subparsers(dest='cmd', required=True)
    p = sub.add_parser('plan'); p.add_argument('expect'); p.add_argument('--captures', nargs='+', required=True)
    p.add_argument('--system', required=True); p.add_argument('--out', required=True)
    p.add_argument('--only', choices=('boot', 'all'), default='boot')
    p.add_argument('--bundle', required=True); p.add_argument('--hostrt', required=True)
    r = sub.add_parser('run'); r.add_argument('plan'); r.add_argument('--system', required=True)
    r.add_argument('--bundle', required=True); r.add_argument('--hostrt', required=True)
    r.add_argument('--out', required=True); r.add_argument('--jobs', type=int); r.add_argument('--units', nargs='*')
    r.add_argument('--fill', choices=('unset', 'zero', 'one'), default='unset',
                   help='constants the recording\'s library did not have: left unset, or every one 0 / 1')
    c = sub.add_parser('check'); c.add_argument('run'); c.add_argument('--captures', nargs='+', required=True)
    k = sub.add_parser('collect'); k.add_argument('run'); k.add_argument('--proof', required=True)
    k.add_argument('--captures', nargs='+', required=True); k.add_argument('--out', required=True)
    d = sub.add_parser('decode'); d.add_argument('caps', nargs='+')
    m = sub.add_parser('make'); m.add_argument('out'); m.add_argument('--store', required=True)
    m.add_argument('--pack', required=True, help='a gpu-hd4000-metal27 pack tree for the target build')
    m.add_argument('--build', default='26C62'); m.add_argument('--jobs', type=int)
    m.add_argument('--no-verify', action='store_true', help='skip the SHA-256 of the pinned images')
    a = ap.parse_args(argv)
    if a.cmd == 'plan':
        work = Path(a.out).resolve().parent / (Path(a.out).stem + '-work')
        work.mkdir(parents=True, exist_ok=True)
        pl = plan(a.expect, a.captures, a.system, a.out, a.only)
        name_constants(pl, build_driver(work), a.system, a.hostrt, a.bundle, work)
        Path(a.out).write_text(json.dumps(pl, indent=1) + '\n')
        print(f'plan: {len(pl["units"])} units for {len({u["for"] for u in pl["units"]})} requests, '
              f'{len(pl["unplanned"])} not planned', file=sys.stderr)
    elif a.cmd == 'run':
        run(a.plan, a.system, a.bundle, a.hostrt, a.out, a.jobs, a.units, a.fill)
    elif a.cmd == 'check':
        res = check(a.run, a.captures, Path(a.run) / 'proof.json')
        for g, why in res['failed'].items():
            print(f'{g[:16]}: ' + ' | '.join(why))
        print(f'check: {len(res["proven"])} recorded requests made byte for byte '
              f'({sum(1 for x in res["proven"].values() if x["planned"])} by their own unit), '
              f'{len(res["failed"])} planned not made, {len(res["unplanned"])} not planned')
        return 1 if res['failed'] else 0
    elif a.cmd == 'collect':
        index, missing = collect(a.run, a.proof, a.captures, a.out)
        for g, why in missing.items():
            print(f'{g[:16]}: {why}')
        print(f'collect: {len(index)} requests, {len(missing)} without a counterpart')
        return 1 if missing else 0
    elif a.cmd == 'make':
        make(a.out, a.store, a.pack, a.build, a.jobs, not a.no_verify)
    elif a.cmd == 'decode':
        S = seed_tools()
        for f in a.caps:
            d = decode(S['read_cap'](f))
            d.pop('module', None)
            if d.get('constants'):
                d['constants'] = [[i, t, v.hex()] for i, t, v in d['constants']]
            d = {k: (v.hex() if isinstance(v, bytes) else v) for k, v in d.items()}
            print(json.dumps({'record': Path(f).name, **d}))
    return 0


if __name__ == '__main__':
    sys.exit(main())
