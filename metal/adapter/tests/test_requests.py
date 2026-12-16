"""requests.py: the request decoder (pipeline script, constants block, the type-15 hash), the plan's descriptor
settings, the driver's build. Without the store: synthetic requests. With REQUESTS_CAPTURES (a metal27_capture_set
folder): every recorded type-15 request's hash is recomputed from its own module, constants and name."""
import hashlib
import json
import os
from pathlib import Path
import runpy
import shutil
import struct
import subprocess
import unittest

HERE = Path(__file__).resolve().parent
R = runpy.run_path(str(HERE.parent / 'requests.py'))


def T(*fields):
    """A table: (id, kind, value); kind 'B', 'H', 'I', 'Q' (scalars) or 'ref' (a T, S or V)."""
    return ('table', fields)


def S(s):
    return ('string', s)


def V(*items):
    return ('vector', items)


def flatbuffer(root, ident=b'AIRP'):
    """ROOT laid out as a flatbuffer: each object after the one that refers to it (offsets point forward)."""
    b = bytearray(b'\0' * 4 + ident)
    pending = [(0, root)]                       # (position of the offset to patch, object)
    while pending:
        at, obj = pending.pop(0)
        kind, val = obj
        while len(b) % 8:
            b.append(0)
        if kind == 'string':
            pos = len(b)
            b += struct.pack('<I', len(val)) + val.encode() + b'\0'
        elif kind == 'vector':
            pos = len(b)
            b += struct.pack('<I', len(val))
            for item in val:
                pending.append((len(b), item))
                b += bytes(4)
        else:
            n = max((i for i, _, _ in val), default=-1) + 1
            vt = len(b)
            b += bytes(4 + 2 * n)
            while len(b) % 8:
                b.append(0)
            pos = len(b)
            b += bytes(4)
            offs = {}
            for i, k, v in val:
                size = {'B': 1, 'H': 2, 'I': 4, 'Q': 8, 'ref': 4}[k]
                while (len(b) - pos) % size:
                    b.append(0)
                offs[i] = len(b) - pos
                if k == 'ref':
                    pending.append((len(b), v))
                    b += bytes(4)
                else:
                    b += struct.pack('<' + k, v)
            struct.pack_into('<HH', b, vt, 4 + 2 * n, len(b) - pos)
            for i, o in offs.items():
                struct.pack_into('<H', b, vt + 4 + 2 * i, o)
            struct.pack_into('<i', b, pos, pos - vt)
        struct.pack_into('<I', b, at, pos - at if at else pos)
    return bytes(b)


def render_script():
    atts = V(T((0, 'H', 94), (2, 'B', 1), (5, 'B', 5), (6, 'B', 5)), *[T((1, 'B', 0)) for _ in range(7)])
    vd = T((0, 'ref', V(T((0, 'B', 29), (2, 'I', 1)))), (1, 'ref', V(T((0, 'B', 1)), T((2, 'Q', 16)))))
    vfd = T((1, 'ref', vd), (4, 'Q', 64))
    ffd = T((9, 'ref', atts), (4, 'Q', 4), (11, 'H', 253))
    rp = T((0, 'ref', S('ViewportToNDC')), (1, 'ref', S('GPUPass')), (2, 'ref', vfd), (3, 'ref', ffd))
    return flatbuffer(T((1, 'B', 2), (2, 'B', 1), (3, 'ref', rp)))


def request(type_, name, module, tail=b'', constants=b'', spec=None):
    """A request laid out as 27's Metal lays out types 1 and 15 (the header pairs the decoder reads)."""
    hdr = bytearray(0x128)
    body = bytearray()
    at = 0x128
    def put(data, align=8):
        nonlocal at
        while (at + len(body) - 0x128 + 0x128) % align:
            body.append(0)
        o = 0x128 + len(body)
        body.extend(data)
        return o
    co = put(constants, 1)
    so = put(spec.encode() + b'\0', 1) if spec else 0
    no = put(name.encode() + b'\0', 8)
    mo = put(module, 8)
    if mo != ((no + len(name) + 1 + 7) & ~7):
        raise AssertionError('layout')
    put(tail, 1)
    struct.pack_into('<II', hdr, 8, co, len(constants))
    struct.pack_into('<II', hdr, 88, no, len(name) + 1)
    struct.pack_into('<II', hdr, 96, mo, len(module))
    if spec:
        struct.pack_into('<II', hdr, R['SPEC_NAME'], so, len(spec) + 1)
    return {'type': type_, 'plugin': 0 if type_ == 1 else 0xffffffff, 'request': bytes(hdr + body),
            'target_data': b'', 'plugin_path': '', 'process': 'test', 'pid': 1, 'seq': 1}


class Decode(unittest.TestCase):
    def test_pipeline_script(self):
        s = R['pipeline_script'](render_script())
        self.assertEqual(s['pipeline_type'], 1)
        p = s['pipeline']
        self.assertEqual((p['vertex_function'], p['fragment_function']), ('ViewportToNDC', 'GPUPass'))
        self.assertEqual(p['fragment_descriptor']['color_attachments'][0],
                         {'pixel_format': 94, 'blending_enabled': 1, 'destination_alpha_blend_factor': 5,
                          'destination_rgb_blend_factor': 5})
        self.assertEqual(p['fragment_descriptor']['color_attachments'][1], {'write_mask': 0})
        self.assertEqual(p['vertex_descriptor']['input_descriptor']['attributes'][0], {'format': 29, 'buffer_index': 1})

    def test_descriptor_settings(self):
        settings, left = R['descriptor_settings'](R['pipeline_script'](render_script()))
        d = dict((k, v) for k, v in settings)
        self.assertEqual(d['colorAttachments[0].pixelFormat'], 94)
        self.assertEqual(d['colorAttachments[0].blendingEnabled'], 1)
        self.assertEqual(d['colorAttachments[1].writeMask'], 0)
        self.assertEqual(d['vertexDescriptor.attributes[0].format'], 29)
        self.assertEqual(d['vertexDescriptor.attributes[0].bufferIndex'], 1)
        self.assertEqual(d['vertexDescriptor.layouts[0].stepFunction'], 1)
        self.assertEqual(d['vertexDescriptor.layouts[1].stride'], 16)
        self.assertEqual(d['maxTessellationFactor'], 64)
        self.assertEqual(d['rasterSampleCount'], 4)
        self.assertEqual(d['stencilAttachmentPixelFormat'], 253)
        self.assertEqual(left, [])

    def test_unknown_field_is_left(self):
        cp = T((0, 'ref', S('k')), (1, 'ref', T((8, 'B', 1))))   # needs_custom_border_color_samplers
        settings, left = R['descriptor_settings'](R['pipeline_script'](flatbuffer(T((2, 'B', 2), (3, 'ref', cp)))))
        self.assertEqual(settings, [])
        self.assertIn('compute.needs_custom_border_color_samplers', left)

    def test_not_a_script(self):
        with self.assertRaises(ValueError):
            R['pipeline_script'](b'\x14\0\0\0XXXX')

    def test_constants_block(self):
        blk = struct.pack('<I', 3) + struct.pack('<HB', 0, 53) + b'\1' + struct.pack('<HB', 4, 33) + \
            struct.pack('<I', 0xffffffff) + struct.pack('<HB', 9, 52) + b'\1\2\3\4'
        self.assertEqual(R['constants_block'](blk), [(0, 53, b'\1'), (4, 33, b'\xff\xff\xff\xff'), (9, 52, b'\1\2\3\4')])
        with self.assertRaises(ValueError):
            R['constants_block'](blk + b'\0')
        self.assertEqual(R['constant_size'](6), 16)     # float4
        self.assertEqual(R['constant_size'](85), 8)     # ulong
        self.assertIsNone(R['constant_size'](60))

    def test_type15(self):
        module = b'\xde\xc0\x17\x0b' + bytes(28)
        blk = struct.pack('<I', 1) + struct.pack('<HB', 0, 53) + b'\1'
        c = request(15, 'f', module, constants=blk, spec='Xc')
        d = R['decode'](c)
        self.assertEqual((d['name'], d['specialized_name'], d['constants']), ('f', 'Xc', [(0, 53, b'\1')]))
        self.assertEqual(d['module'], module)
        # the hash: SHA-256 of u32 15, the module's SHA-256, the constants block and the name's hash
        want = hashlib.sha256(struct.pack('<I', 15) + hashlib.sha256(module).digest() + blk + struct.pack('<Q', 7)).digest()
        self.assertEqual(R['spec15_hash'](module, blk, 7), want)
        self.assertNotEqual(R['spec15_hash'](module, blk), want)

    def test_type1_decodes_its_script(self):
        c = request(1, 'GPUPass', b'\xde\xc0\x17\x0b' + bytes(28), tail=render_script())
        d = R['decode'](c)
        self.assertEqual(d['script']['pipeline']['fragment_function'], 'GPUPass')


class Plan(unittest.TestCase):
    def test_function_step_and_key(self):
        d = {'name': 'f', 'specialized_name': None, 'constants': [(3, 49, b'\1')]}
        s = R['function_step'](d, '/System/Library/X/default.metallib')
        self.assertEqual(s['constants'], [{'name': None, 'index': 3, 'type': 49, 'value': '01'}])
        self.assertEqual(R['step_key'](s), R['step_key'](dict(s, id='other', options=1)))

    def test_driver_builds(self):
        if not shutil.which('xcrun'):
            self.skipTest('no Xcode')
        work = Path(os.environ.get('TMPDIR', '/tmp')) / f'test-requests-{os.getpid()}'
        work.mkdir(parents=True, exist_ok=True)
        try:
            d = R['build_driver'](work)
            self.assertTrue(d.is_file())
            info = subprocess.run(['lipo', '-archs', str(d)], capture_output=True, text=True).stdout.split()
            self.assertEqual(info, ['x86_64'])
        finally:
            shutil.rmtree(work, ignore_errors=True)


@unittest.skipUnless(os.environ.get('REQUESTS_CAPTURES'), 'REQUESTS_CAPTURES (a capture set) not given')
class Recorded(unittest.TestCase):
    def test_every_type15_hash(self):
        S = runpy.run_path(str(HERE.parent / 'replyseed.py'))
        work = Path(os.environ.get('TMPDIR', '/tmp')) / f'test-requests-hash-{os.getpid()}'
        work.mkdir(parents=True, exist_ok=True)
        try:
            tool = work / 'nshash'
            (work / 'nshash.m').write_text('#import <Foundation/Foundation.h>\nint main(int c, char **v) { for (int i = 1; '
                                           'i < c; i++) printf("%016llx\\n", (unsigned long long)[@(v[i]) hash]); }\n')
            subprocess.run(['xcrun', 'clang', '-arch', 'x86_64', '-framework', 'Foundation', str(work / 'nshash.m'),
                            '-o', str(tool)], check=True)
            subprocess.run(['codesign', '-f', '-s', '-', str(tool)], check=True, capture_output=True)
            n = 0
            for c in S['load_captures']([os.environ['REQUESTS_CAPTURES']]):
                if c['type'] != 15:
                    continue
                d = R['decode'](c)
                h = R['ns_hash'](d['specialized_name'], tool) if d['specialized_name'] else None
                self.assertEqual(R['spec15_hash'](d['module'], d['constants_block'], h), d['hash'], c['file'])
                n += 1
            self.assertGreater(n, 0)
        finally:
            shutil.rmtree(work, ignore_errors=True)


if __name__ == '__main__':
    unittest.main()
