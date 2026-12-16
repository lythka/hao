"""metal-adapter: the compiler stand-in's request rewriting, built natively against src/standin.c (no compiler loaded).
python3.14 -I -B -m unittest discover -s src/metal/adapter/tests

Synthetic requests only, unless METAL_ADAPTER_R2_RESULTS names a laptop results folder of r2 or later (its
adapter-*/dump/ requests): then the stand-in must rebuild the laptop's own type-7 and spliced type-1 requests byte
for byte from the laptop's type-1 request and 31001 reply, with the template built from inputs.json (the r2 bundle
carried the captured one). Optional METAL_ADAPTER_TEMPLATE: the captured template, which must give the same bytes.
Needs Xcode (clang)."""
import hashlib
import json
import re
import os
from pathlib import Path
import runpy
import shutil
import struct
import subprocess
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
MAKE = runpy.run_path(str(HERE.parent / 'make.py'))


def have_clang():
    return shutil.which('xcrun') and subprocess.run(['xcrun', '--find', 'clang'], capture_output=True).returncode == 0


def request(name, module, tail=b'', header_words=None):
    """A type-1 request in 27's framing: 0x128-byte header, name at 0x128, module 8-aligned after it, then TAIL."""
    no = 0x128
    mo = (no + len(name) + 7) & ~7
    size = mo + len(module) + len(tail)
    w = [0] * (0x128 // 4)
    w[0], w[1], w[2] = 0x86000000, 0x500844, 0x128
    w[22], w[23], w[24], w[25] = no, len(name), mo, len(module)
    w[26] = mo + len(module)                     # a word pointing at the module end
    w[30] = size                                 # a word holding the total size
    for k, v in (header_words or {}).items():
        w[k] = v
    b = bytearray(struct.pack('<%dI' % len(w), *w))
    b += name + bytes(mo - no - len(name)) + module + tail
    return bytes(b)


def words(b, n=31):
    return struct.unpack_from('<%dI' % n, b)


class Harness(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = Path(tempfile.mkdtemp())
        cls.h = cls.tmp / 'standin_harness'
        subprocess.run(['xcrun', 'clang', '-O1', '-Wall', '-Wno-unused-function', str(HERE / 'standin_harness.c'),
                        '-o', str(cls.h)], check=True)
        subprocess.run(['codesign', '-f', '-s', '-', str(cls.h)], check=True, capture_output=True)
        cls.template = cls.tmp / 'template.req7'
        cls.template.write_bytes(MAKE['template_bytes']())

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def run_h(self, *args, env=None):
        out = self.tmp / 'out'
        if out.exists():
            out.unlink()
        r = subprocess.run([str(self.h), *map(str, args), str(out)], capture_output=True, text=True,
                           env={**os.environ, **(env or {})})
        return r.returncode, out.read_bytes() if out.exists() else None, r.stderr

    def put(self, name, data):
        p = self.tmp / name
        p.write_bytes(data)
        return p


@unittest.skipUnless(have_clang(), 'needs Xcode')
class Standin(Harness):
    def test_req7_carries_name_and_module(self):
        mod = bytes(range(256)) * 13 + b'\x01\x02\x03'
        req1 = self.put('a.req1', request(b'tri_vertex\0', mod, tail=b'AIRP' + bytes(396)))
        rc, q, err = self.run_h('req7', self.template, req1)
        self.assertEqual(rc, 0, err)
        w = words(q, 62)
        no, nl, mo, ms = w[22:26]
        self.assertEqual(q[no:no + nl], b'tri_vertex\0')
        self.assertEqual(q[mo:mo + ms], mod)
        self.assertEqual(mo, (no + nl + 7) & ~7)
        self.assertEqual(len(q), mo + ms)
        # the five header words that pointed at the template's module end now point at the new end
        self.assertEqual([w[k] for k in (26, 29, 33, 41, 52)], [mo + ms] * 5)
        self.assertEqual(w[55], 0xeda)

    # ---- linked functions and a function compiled alone (type 10) in the downgrade request
    @staticmethod
    def linked_request(functions, flags=0x86000000, kind=1, group=40, name=b'kernel_fn\0', record=56):
        """27's request for a module with FUNCTIONS [(name, bitcode)] in the group at header words GROUP/GROUP+1: the
        table of 56-byte records after the module, then each function's bitcode and name, then 27's trailing script."""
        mod = b'\xde\xc0\x17\x0b' + bytes(range(200)) * 3 + b'\0' * 4
        no = 0x128
        mo = (no + len(name) + 7) & ~7
        table = mo + len(mod)
        pos = table + record * len(functions)
        recs, body = b'', b''
        for fname, bc in functions:
            recs += struct.pack('<6I', pos + len(bc), len(fname), pos, len(bc), pos + len(bc), 0) + bytes([0xaa]) * (record - 24)
            chunk = bc + fname
            chunk += bytes(-len(chunk) % 8)
            body += chunk
            pos += len(chunk)
        script = b'AIRF' + bytes(48)
        w = {0: flags, 37: table, group: len(functions), group + 1: table, 41: table, 49: pos, 50: len(script), 55: kind,
             68: 1, 69: pos + len(script)}
        w[group + 1] = table
        return request(name, mod, tail=recs + body + script, header_words=w)

    def test_req7_for_a_function_alone_has_its_kind_and_no_loader(self):
        """A type-10 request (one function, no entry point): 31001's loader answers "no entry point defined", so the
        downgrade request comes without the loader flag, as 27's own request does, and says what the module is for."""
        alone = self.put('alone.req10', self.linked_request([], flags=0x82000000, kind=10))
        stage = self.put('stage.req1', self.linked_request([], flags=0x86000000, kind=1))
        a, b = self.run_h('req7', self.template, alone)[1], self.run_h('req7', self.template, stage)[1]
        wa, wb = words(a, 54), words(b, 54)
        self.assertEqual((wa[0], wa[47]), (0x02000000, 10))
        self.assertEqual((wb[0], wb[47]), (0x06000000, 1))
        self.assertEqual([x for k, x in enumerate(wa) if k not in (0, 47)], [x for k, x in enumerate(wb) if k not in (0, 47)])

    def test_req7_linked_functions_only_when_asked(self):
        fns = [(b'custom_fn\0', b'\xde\xc0\x17\x0bFIRST' + bytes(91)), (b'postfixPrimary_f\0', b'\xde\xc0\x17\x0bSECOND' + bytes(34))]
        req = self.put('linked.req1', self.linked_request(fns))
        plain = self.put('plain.req1', self.linked_request([]))
        off = self.run_h('req7', self.template, req)[1]
        self.assertEqual(off, self.run_h('req7', self.template, plain)[1])          # default: the request as before
        rc, on, err = self.run_h('req7', self.template, req, env={'HAO_STANDIN_LINK': '1'})
        self.assertEqual(rc, 0, err)
        w, base = words(on, 54), words(off, 54)
        table = (len(off) + 7) & ~7
        self.assertEqual((w[32], w[33], w[52]), (2, table, len(on)))               # 31001's second function group
        self.assertEqual([x for k, x in enumerate(w) if k not in (32, 33, 52)], [x for k, x in enumerate(base) if k not in (32, 33, 52)])
        self.assertEqual(on[:len(off)], off[:32 * 4] + struct.pack('<2I', 2, table) + off[34 * 4:52 * 4] +
                         struct.pack('<I', len(on)) + off[53 * 4:])
        for k, (fname, bc) in enumerate(fns):                                       # 24-byte records, 27's without the hash
            no, nl, bo, bl, end, zero = struct.unpack_from('<6I', on, table + 24 * k)
            self.assertEqual((on[no:no + nl], on[bo:bo + bl], end, zero), (fname, bc, bo + bl, 0))
        self.assertNotIn(bytes([0xaa]) * 8, on)                                     # no hash bytes
        self.assertEqual(len(on) % 8, 0)

    def test_req7_refuses_a_function_table_that_does_not_check(self):
        fns = [(b'custom_fn\0', b'\xde\xc0\x17\x0b' + bytes(60))]
        good = bytearray(self.linked_request(fns))
        table = words(bytes(good), 74)[41]
        env = {'HAO_STANDIN_LINK': '1'}
        self.assertEqual(self.run_h('req7', self.template, self.put('ok.req1', bytes(good)), env=env)[0], 0)
        for what, at, value in (('count beyond the request', 40 * 4, 1 << 20), ('table beyond the request', 41 * 4, len(good) - 8),
                                ('name beyond the request', table, len(good) + 4), ('empty name', table + 4, 0),
                                ('bitcode beyond the request', table + 12, len(good))):
            with self.subTest(what):
                bad = bytearray(good)
                struct.pack_into('<I', bad, at, value)
                self.assertEqual(self.run_h('req7', self.template, self.put('bad.req1', bytes(bad)), env=env)[0], 3)
        bad = bytearray(good)                                                       # a name without its NUL
        no, nl = struct.unpack_from('<2I', bad, table)
        bad[no + nl - 1] = ord('x')
        self.assertEqual(self.run_h('req7', self.template, self.put('bad.req1', bytes(bad)), env=env)[0], 3)

    def test_template_framing_gives_what_a_full_template_gives(self):
        # a "captured" template: the framing with a real-sized module, as r2 shipped; the request must not depend on it
        full = self.put('full.req7', self.run_h('splice', self.template, self.put('m', bytes(3264)))[1])
        req1 = self.put('b.req1', request(b'add1\0', b'\xde\xc0\x17\x0b' + bytes(3436)))
        a = self.run_h('req7', self.template, req1)[1]
        b = self.run_h('req7', full, req1)[1]
        self.assertIsNotNone(a)
        self.assertEqual(a, b)

    def test_splice_shifts_end_and_size_words(self):
        mod, new = bytes(4000), bytes(2784)
        req1 = self.put('c.req1', request(b'solid_fragment\0', mod, tail=b'T' * 400))
        rc, s, err = self.run_h('splice', req1, self.put('new', new))
        self.assertEqual(rc, 0, err)
        w = words(s)
        self.assertEqual(w[25], len(new))
        self.assertEqual(w[26], w[24] + len(new))
        self.assertEqual(w[30], len(s))
        self.assertEqual(s[-400:], b'T' * 400)
        old = words(request(b'solid_fragment\0', mod, tail=b'T' * 400))
        self.assertEqual([x for k, x in enumerate(w) if k not in (25, 26, 30)],
                         [x for k, x in enumerate(old) if k not in (25, 26, 30)])

    def test_splice_refuses_an_unknown_layout(self):
        bad = bytearray(request(b'x\0', bytes(64)))
        struct.pack_into('<I', bad, 24 * 4, 0x200)  # module not right after the name
        rc, _, err = self.run_h('splice', self.put('bad', bytes(bad)), self.put('n2', bytes(8)))
        self.assertEqual(rc, 3)
        self.assertIn('unexpected layout', err)

    def req13(self, opts):
        src = b'#include <metal_stdlib>\nkernel void k() {}\n'
        o = opts.encode() + b'\0'
        pad = (16 + len(src) + 7) & ~7
        return struct.pack('<QQ', len(src), len(o)) + src + bytes(pad - 16 - len(src)) + o

    def test_req13_options_and_module_cache(self):
        opts = ('-fmetal-math-mode=fast -fmetal-math-fp32-functions=fast -std=metal4.1 '
                '-fmodules-cache-path="/var/folders/xx/C/com.apple.metalfe" -O2')
        r = self.put('d.req13', self.req13(opts))
        rc, s, err = self.run_h('req13', r, env={'HAO_FE_MODULE_CACHE': '/tmp/run/metalfe'})
        self.assertEqual(rc, 0, err)
        sl, ol = struct.unpack_from('<QQ', s)
        oo = (16 + sl + 7) & ~7
        o = s[oo:oo + ol]
        self.assertEqual(oo + ol, len(s))
        self.assertTrue(o.endswith(b'\0'))
        self.assertIn(b'-ffast-math', o)
        self.assertIn(b'-std=metal3.0', o)
        self.assertNotIn(b'fp32-functions', o)
        self.assertIn(b'-fmodules-cache-path="/tmp/run/metalfe"', o)
        self.assertNotIn(b'/var/folders', o)

    def test_req13_options_aligned_to_4(self):
        """Setup Assistant's AvatarUI requests (laptop): the options start at the source's end padded to 4, not 8."""
        src = b'#include <metal_stdlib>\nkernel void k() {}\n'
        while (16 + len(src)) % 8 not in (1, 2, 3, 4):
            src += b' '
        o = b'-fmodules-cache-path="/var/folders/xx/C/com.apple.AvatarUI//com.apple.metalfe" -O2\0'
        pad4 = (16 + len(src) + 3) & ~3
        self.assertNotEqual(pad4, (16 + len(src) + 7) & ~7)
        req = struct.pack('<QQ', len(src), len(o)) + src + bytes(pad4 - 16 - len(src)) + o
        rc, s, err = self.run_h('req13', self.put('d4.req13', req), env={'HAO_FE_MODULE_CACHE': '/tmp/run/metalfe'})
        self.assertEqual(rc, 0, err)
        self.assertIn(b'-fmodules-cache-path="/tmp/run/metalfe"', s)
        self.assertNotIn(b'/var/folders', s)
        self.assertEqual(s[:16 + len(src)], struct.pack('<QQ', len(src), struct.unpack_from('<Q', s, 8)[0]) + src)

    def test_req13_options_length_with_flags(self):
        """Photo Booth (laptop): the options-length word carries flags in its high 32 bits (2); they are kept."""
        src = b'#include <metal_stdlib>\nkernel void k() {}\n'
        o = b'-fmodules-cache-path="/var/folders/xx/C/com.apple.PhotoBooth//com.apple.metalfe" \0'
        pad = (16 + len(src) + 7) & ~7
        req = struct.pack('<QQ', len(src), len(o) | (2 << 32)) + src + bytes(pad - 16 - len(src)) + o
        rc, s, err = self.run_h('req13', self.put('pb.req13', req), env={'HAO_FE_MODULE_CACHE': '/tmp/run/metalfe'})
        self.assertEqual(rc, 0, err)
        self.assertIn(b'-fmodules-cache-path="/tmp/run/metalfe"', s)
        sl, ol = struct.unpack_from('<QQ', s)
        self.assertEqual(ol >> 32, 2)
        self.assertEqual(pad + (ol & 0xffffffff), len(s))

    def test_req13_language_versions_above_3_0_become_3_0(self):
        opts = ('-std=metal3.2 -x metal -std=metal4.0 -std=metal3.0 -std=macos-metal2.4 -std=metal2.4 -std=metal3.10 '
                '-x -std=metal4.1 -O2')
        r = self.put('f.req13', self.req13(opts))
        rc, s, err = self.run_h('req13', r, env={'HAO_FE_MODULE_CACHE': ''})
        self.assertEqual(rc, 0, err)
        self.assertEqual(len(s), r.stat().st_size)
        # -x's own argument is not an option (31001's driver reads it as the language)
        self.assertIn(b'-std=metal3.0 -x metal -std=metal3.0 -std=metal3.0 -std=macos-metal2.4 -std=metal2.4 '
                      b'-std=metal3.10 -x -std=metal4.1 -O2\0', s)

    # Routing (build), no compiler loaded: a request that reached a compiler would end the harness (no OCLP compiler
    # at the HAO_MTLCOMPILER_* paths), so a refused type's clean error reply shows it was never sent.
    NOT_SENT = {6: 'MTLSpecializeFunction request type is deprecated, use MTLSpecializeFunctionToArchive',
                11: 'MTLStitchFunctionDagRequest request type is deprecated, use MTLStitchFunctionDagToArchive',
                10: 'MTLStatelessBackendCompileRequest is served for reflection only', 16: 'MTLGenerateMachO is not supported',
                17: 'MTLGenerateBinaryArchiveID is not supported', 19: 'MTLBuildOpaqueRequestWithAIRNT is not supported'}

    def send(self, typ, req, **env):
        return self.run_h('send', typ, req, env={'HAO_REPLY_CACHE': '0', 'HAO_MTLCOMPILER_31001': '/nonexistent/31001',
                                                 'HAO_MTLCOMPILER_3802': '/nonexistent/3802', **env})

    def test_refused_types_fail_cleanly_without_a_compiler(self):
        r = self.put('any.req', self.req13('-std=metal3.0'))
        for typ, why in self.NOT_SENT.items():
            with self.subTest(type=typ):
                rc, out, err = self.send(typ, r)
                self.assertEqual(rc, 1, err)                       # a reply, status != 0
                self.assertEqual(out, b'')
                self.assertIn('reply error: ' + why, err)
                self.assertIn('not sent to the legacy compilers', err)
                self.assertIn('[harness] reply thread=same stack=caller', err)

    def test_refused_types_ab_switch_sends_them(self):
        rc, _, err = self.send(16, self.put('ab.req', self.req13('-std=metal3.0')), HAO_STANDIN_TYPES='1')
        self.assertNotEqual(rc, 1)                                 # went on to a compiler (none here: ends)
        self.assertNotIn('not sent to the legacy compilers', err)

    def test_type3_gets_type13s_rewrite(self):
        r = self.put('src.req3', self.req13('-fmetal-math-mode=fast -std=metal4.1 -O2'))
        rc, _, err = self.send(3, r, HAO_FE_MODULE_CACHE='')
        self.assertIn("option -std=metal4.1 -> '-std=metal3.0'", err)
        self.assertIn("option -fmetal-math-mode=fast -> '-ffast-math'", err)
        self.assertIn('type 3 to 31001', err)
        self.assertNotIn('not sent to the legacy compilers', err)

    def test_req13_without_module_cache_keeps_its_size(self):
        r = self.put('e.req13', self.req13('-std=metal4.1 -fmodules-cache-path="/x/com.apple.metalfe"'))
        rc, s, err = self.run_h('req13', r, env={'HAO_FE_MODULE_CACHE': ''})
        self.assertEqual(rc, 0, err)
        self.assertEqual(len(s), r.stat().st_size)
        self.assertIn(b'-std=metal3.0', s)
        self.assertIn(b'/x/com.apple.metalfe', s)

    def req15(self, name=b'', at=0xa8, slot13=(0, 0)):
        """A type-15 request in 27's framing: 0x128-byte header, constants, module, then the specialized name (NUL,
        padded to 16) with its (offset, size) pair at AT; 31001's pair at 0x88 holds SLOT13."""
        body = bytearray(0x128) + bytes(range(256)) * 4
        w = [0] * (0x128 // 4)
        w[0], w[1], w[2], w[3] = 0x6800000, 0x100840, 0x128, 0xf4
        w[0x88 // 4], w[0x8c // 4] = slot13
        if name:
            n = name + b'\0' + bytes(-(len(name) + 1) % 16)
            w[at // 4], w[at // 4 + 1] = len(body), len(n)
            body += n
        w[0x114 // 4] = len(body)
        struct.pack_into('<%dI' % len(w), body, 0, *w)
        return bytes(body)

    def test_req15_specialized_name_moves_to_31001s_slot(self):
        q = self.req15(b'fill_rect_spec')
        rc, s, err = self.run_h('req15', self.put('a.req15', q))
        self.assertEqual(rc, 0, err)
        self.assertEqual(len(s), len(q))
        o, n = struct.unpack_from('<II', s, 0x88)
        self.assertEqual((o, n), struct.unpack_from('<II', q, 0xa8))
        self.assertEqual(s[o:o + n].split(b'\0')[0], b'fill_rect_spec')
        self.assertEqual(s[:0x88] + s[0x90:], q[:0x88] + q[0x90:])   # nothing else changes

    def test_req15_left_alone(self):
        cases = {'no specialized name': self.req15(),
                 "31001's slot in use": self.req15(b'x_spec', slot13=(0x128, 4)),
                 'name past the end': self.req15(b'x_spec')[:-8],
                 'no NUL in the name': self.req15(b'abcdefghijklmno')[:-1] + b'p'}
        for why, q in cases.items():
            with self.subTest(why):
                rc, _, err = self.run_h('req15', self.put('b.req15', q))
                self.assertEqual(rc, 3, err)

    DAG = (b'DAGS {\nstitchedKernel {\nKERNEL;\nNODE(node_0) : FUNCTION(stop), BUILTIN(THREAD_POSITION_IN_GRID);\n'
           b'NODE(node_early_return) : EARLY_RETURN, NODE(node_0);\n'
           b'NODE(node_1) : FUNCTION(writePixel), TEXTURE(0), BUILTIN(THREAD_POSITION_IN_GRID), *NODE(node_0);\n}\n}\n')

    def req14(self, modules, count=None, hashes=True, airv=False, tail=b'smun\x01\x00\x00\x00mftp\x01\x00\x00\x00'):
        """A type-14 request in 27's framing: 'dag ' + graph text, 'fmun' + count (or 'airv' + 3 u32 + count),
        per module ['lprt' + name] ['sahb' + 32-byte hash] 'bitc' + size + bytes, then TAIL."""
        b = b' gad' + self.DAG + b'\0'
        n = len(modules) if count is None else count
        b += b'vria' + struct.pack('<III', 1, 2, 0) + struct.pack('<I', n) if airv else b'fmun' + struct.pack('<I', n)
        for k, m in enumerate(modules):
            b += b'lprt' + b'lib%d\0' % k
            if hashes:
                b += b'sahb' + bytes([k]) * 32
            b += b'ctib' + struct.pack('<I', len(m)) + m
        return b + tail

    def test_req14_hash_records_dropped(self):
        mods = [b'BC\xc0\xde' + bytes(range(40)), b'BC\xc0\xde' + b'x' * 13]
        for airv in (False, True):
            with self.subTest(airv=airv):
                q = self.req14(mods, airv=airv)
                rc, s, err = self.run_h('req14', self.put('a.req14', q))
                self.assertEqual(rc, 0, err)
                self.assertNotIn(b'sahb', s)
                self.assertEqual(s, self.req14(mods, airv=airv, hashes=False))   # everything else, byte for byte

    def test_req14_without_hashes_is_unchanged(self):
        q = self.req14([b'BC\xc0\xde' + b'm' * 9], hashes=False)
        rc, s, err = self.run_h('req14', self.put('b.req14', q))
        self.assertEqual(rc, 0, err)
        self.assertEqual(s, q)

    def test_req14_unknown_layouts_refused(self):
        m = [b'BC\xc0\xde' + b'm' * 9]
        good = self.req14(m)
        cases = {'not a graph request': b'xxxx' + good[4:],
                 'graph text without NUL': b' gad' + self.DAG,
                 'unknown module record': good.replace(b'lprt', b'zzzz', 1),
                 'bitcode past the end': self.req14([b'm' * 9], tail=b'')[:-4],
                 'more modules than present': self.req14(m, count=2, tail=b''),
                 'no count word': b' gad' + self.DAG + b'\0' + b'fmun'}
        for why, q in cases.items():
            with self.subTest(why):
                rc, _, err = self.run_h('req14', self.put('c.req14', q))
                self.assertEqual(rc, 3, err)


# A compiler service for the routing tests (both 3802 and 31001): every request is written to FAKE_DIR as
# NNN-TYPE.req; a type-7 request gets a downgrade reply carrying an 8-byte module, any other FAKE_STATUS (default 0)
# and "error: fake compile failure" when that is not 0.
FAKE_COMPILER = r"""
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <stdint.h>
typedef void (^reply_t)(unsigned, const void *, size_t, const char *);
static int n;
void *MTLCodeGenServiceCreate(void) { return (void *)0x5e; }
void MTLCodeGenServiceDestroy(void *s) { (void)s; }
int MTLCodeGenServiceSetPluginPath(void *s, const char *p, const void *t, size_t ts) { (void)s; (void)p; (void)t; (void)ts; return 0; }
void MTLCodeGenServiceBuildRequest(void *s, unsigned plugin, unsigned type, const void *d, size_t sz, reply_t cb) {
  (void)s; (void)plugin;
  char p[1024]; snprintf(p, sizeof p, "%s/%03d-%u.req", getenv("FAKE_DIR"), ++n, type);
  FILE *f = fopen(p, "wb"); if (f) { fwrite(d, 1, sz, f); fclose(f); }
  if (type == 7) {
    uint8_t r[64] = {0}; uint32_t bo = 48, ml = 8; memcpy(r + 40, &bo, 4); memcpy(r + 48, &ml, 4); memcpy(r + 52, "BC\xc0\xde" "mod7", 8);
    cb(0, r, sizeof r, NULL); return;
  }
  unsigned st = getenv("FAKE_STATUS") ? (unsigned)atoi(getenv("FAKE_STATUS")) : 0;
  cb(st, "ok", st ? 0 : 2, st ? "error: fake compile failure" : NULL);
}
"""


@unittest.skipUnless(have_clang(), 'needs Xcode')
class Routing(Harness):
    """Options (translate13) and request routing (served, air_module) against a fake compiler service."""

    @classmethod
    def setUpClass(cls):
        super().setUpClass()
        (cls.tmp / 'fake.c').write_text(FAKE_COMPILER)
        cls.fake = cls.tmp / 'fake.dylib'
        subprocess.run(['xcrun', 'clang', '-dynamiclib', '-O1', str(cls.tmp / 'fake.c'), '-o', str(cls.fake)], check=True)
        subprocess.run(['codesign', '-f', '-s', '-', str(cls.fake)], check=True, capture_output=True)

    def req13(self, opts):
        src = b'#include <metal_stdlib>\nkernel void k() {}\n'
        o = opts.encode() + b'\0'
        pad = (16 + len(src) + 7) & ~7
        return struct.pack('<QQ', len(src), len(o)) + src + bytes(pad - 16 - len(src)) + o

    def options(self, opts, **env):
        rc, s, err = self.run_h('req13', self.put('o.req13', self.req13(opts)), env={'HAO_FE_MODULE_CACHE': '', **env})
        self.assertEqual(rc, 0, err)
        sl, ol = struct.unpack_from('<QQ', s)
        oo = (16 + sl + 7) & ~7
        self.assertEqual(oo + (ol & 0xffffffff), len(s))
        self.assertEqual(s[-1:], b'\0')
        return s[oo:-1].decode(), err

    def via_fake(self, typ, req, plugin=False, **env):
        out = self.tmp / 'fake-out'
        shutil.rmtree(out, ignore_errors=True)
        out.mkdir()
        e = {'HAO_REPLY_CACHE': '0', 'HAO_MTLCOMPILER_31001': str(self.fake), 'HAO_MTLCOMPILER_3802': str(self.fake),
             'HAO_LLVM_HELPER_31001': '/nonexistent/helper', 'HAO_METAL_COMPAT': '0', 'HAO_FE_MODULE_CACHE': '',
             'HAO_DOWNGRADE_TEMPLATE': str(self.template), 'FAKE_DIR': str(out), **env}
        if plugin:
            e['HARNESS_PLUGIN'] = '/nonexistent/plugin.dylib'
        rc, rep, err = self.run_h('send', typ, self.put('r.req', req), env=e)
        return rc, err, sorted(p.name for p in out.iterdir())

    def test_27_options_translated_by_class(self):
        cases = {'-fmetal-math-mode=fast': '-ffast-math', '-fmetal-math-mode=relaxed': '-frelaxed-math',
                 '-fmetal-math-mode=safe': '-fno-fast-math', '-fmetal-math-fp32-functions=fast': '',
                 '-fmetal-math-fp32-functions=precise': '-fno-fast-math', '-fmetal-enable-logging': '',
                 '-fimplicit-invariant-position': '', '-fmetal-rtz-fp-conversion': ''}
        for o, want in cases.items():
            with self.subTest(o):
                got, _ = self.options(f'{o} -fpreserve-invariance -O2')
                self.assertEqual(got, (want + ' ' if want else '') + '-fpreserve-invariance -O2')

    def test_lossy_drops_are_named(self):
        """A dropped option whose request the compile no longer honours is named in the unified log (note()); the
        others are not."""
        for o in ('-fmetal-enable-logging', '-fmetal-rtz-fp-conversion'):
            with self.subTest(o):
                got, err = self.options(f'-fmetal-math-mode=fast {o} -O2')
                self.assertEqual(got, '-ffast-math -O2')
                self.assertIn(f'option {o} dropped: ', err)
        _, err = self.options('-fmetal-math-fp32-functions=fast -fimplicit-invariant-position -fpreserve-invariance')
        self.assertNotIn('dropped: ', err)

    def test_precise_fp32_functions_turn_fast_math_off(self):
        """Precise fp32 functions: 13.x has them only without fast math, so the whole compile goes with -fno-fast-math
        and the math mode is dropped, whichever comes first; the unified log says so."""
        p = '-fmetal-math-fp32-functions=precise'
        for mode in ('fast', 'relaxed', 'safe'):
            for opts, want in ((f'-fmetal-math-mode={mode} {p} -O2', '-fno-fast-math -O2'),
                               (f'{p} -fmetal-math-mode={mode} -O2', '-fno-fast-math -O2')):
                with self.subTest(opts):
                    got, err = self.options(opts)
                    self.assertEqual(got, want)
                    self.assertIn(f'option {p}: compiled with -fno-fast-math', err)
        got, err = self.options('-fmetal-math-mode=fast -fmetal-math-fp32-functions=fast -O2')
        self.assertEqual(got, '-ffast-math -O2')
        self.assertNotIn('-fno-fast-math', err)

    def test_options_31001_does_not_know_are_dropped(self):
        got, err = self.options('-gaming-tier -O2 -gv-emulation -fmetal-something-new=1 -Os')
        self.assertEqual(got, '-O2 -Os')
        for o in ('-gaming-tier', '-gv-emulation', '-fmetal-something-new=1'):
            self.assertIn(f'option {o} is not one of 31001\'s options: dropped', err)

    def test_options_27_sends_and_31001_knows_are_kept(self):
        """Every option 27.2.1's Metal sent in 94 captured source requests (apps, Mac Catalyst, CoreImage), as it was."""
        opts = ('-DDST_VERTEX_BUFFER_INDEX=5 -DLENGTH=2 -active-platform=maccatalyst -std=macos-metal2.0 -w '
                '--driver-mode=metal -x metal -working-directory "/Volumes/a b/c" -Os -fpreserve-invariance '
                '-fframebuffer-fetch -include "x y.h" -std=metal3.0')
        got, err = self.options(opts)
        self.assertEqual(got, opts)
        self.assertNotIn('dropped', err)

    def test_an_options_own_argument_is_not_checked(self):
        got, _ = self.options('-working-directory -not-an-option -x -also-not -O2')
        self.assertEqual(got, '-working-directory -not-an-option -x -also-not -O2')

    def test_quoted_and_escaped_arguments_stay_whole(self):
        got, _ = self.options('-DNAME="a -gaming-tier b" -DQ=x\\ -gv-emulation -gv-emulation -DR=\\"y -O2')
        self.assertEqual(got, '-DNAME="a -gaming-tier b" -DQ=x\\ -gv-emulation -DR=\\"y -O2')

    def test_module_cache_moved_with_the_other_options(self):
        got, _ = self.options('-fmetal-math-mode=safe -fmodules-cache-path="/var/x y/com.apple.metalfe" -gv-emulation',
                              HAO_FE_MODULE_CACHE='/tmp/run/fe')
        self.assertEqual(got, '-fno-fast-math -fmodules-cache-path="/tmp/run/fe" ')

    def test_lowered_language_version_named_in_a_failed_compile(self):
        rc, err, sent = self.via_fake(13, self.req13('-std=metal4.1 -O2'), FAKE_STATUS='2')
        self.assertEqual(rc, 1, err)
        self.assertEqual(sent, ['001-13.req'])
        self.assertIn('reply error: error: fake compile failure\nnote: the legacy Metal compiler of this GPU knows the '
                      'Metal language up to version 3.0; this source asked for metal4.1 and was compiled as metal3.0', err)
        rc, err, _ = self.via_fake(13, self.req13('-std=metal3.0 -O2'), FAKE_STATUS='2')
        self.assertNotIn('note: the legacy Metal compiler', err)
        rc, err, _ = self.via_fake(13, self.req13('-std=metal4.1 -O2'))
        self.assertEqual(rc, 0, err)
        self.assertNotIn('note:', err)

    def test_served_types_reach_the_compilers(self):
        for typ in (3, 13):
            with self.subTest(type=typ):
                rc, err, sent = self.via_fake(typ, self.req13('-O2'))
                self.assertEqual((rc, sent), (0, [f'001-{typ}.req']), err)
        rc, err, sent = self.via_fake(1, request(b'f\0', b'\xde\xc0\x17\x0b' + bytes(28)), plugin=True)
        self.assertEqual((rc, sent), (0, ['001-7.req', '002-1.req']), err)   # downgraded by 31001, then 3802

    def test_unrecognised_stitching_request_kept_in_the_temporary_folder(self):
        """keep14: without a dump trigger folder the request goes to the process's DARWIN_USER_TEMP_DIR, the folder
        27's compiler-service sandbox lets the service write (not /private/var/tmp)."""
        if Path('/private/var/db/hao/metal27-dump').is_dir():
            self.skipTest('a dump trigger folder exists on this host')
        rc, err, sent = self.via_fake(14, b'xxxx' + bytes(60))
        self.assertEqual((rc, sent), (1, []), err)                    # a failed compile, sent to no compiler
        temp = subprocess.run(['getconf', 'DARWIN_USER_TEMP_DIR'], capture_output=True, text=True, check=True).stdout.strip()
        m = re.search(r'not recognised, answered as a failed compile; request (\S+)', err)
        self.assertTrue(m and m.group(1).startswith(temp.rstrip('/') + '/hao-metal27-'), err)
        Path(m.group(1)).unlink()

    def test_unserved_types_fail_without_a_compiler(self):
        mod = request(b'f\0', b'\xde\xc0\x17\x0b' + bytes(28))
        for typ, plugin, why in ((0, False, 'MTLInvalidRequest is not supported'),
                                 (2, False, 'request type 2 is not supported'),
                                 (4, False, 'MTLBuildOpaqueRequest is not supported'),
                                 (5, True, 'MTLBuildCISPIRequestToArchive is not supported'),
                                 (7, False, 'MTLDowngradeModule is not supported'),
                                 (9, False, 'MTLCompilerPingRequest is not supported'),
                                 (1, False, 'MTLBuildFunctions without a compiler plugin is not supported by the legacy compiler adapter'),
                                 (13, True, 'MTLBuildLibraryFromSourceToArchive with a compiler plugin is not supported by the legacy compiler adapter'),
                                 (25, False, 'request type 25 is not supported')):
            with self.subTest(type=typ, plugin=plugin):
                rc, err, sent = self.via_fake(typ, mod, plugin=plugin)
                self.assertEqual((rc, sent), (1, []), err)
                self.assertIn('reply error: ' + why, err)

    def test_backend_request_without_an_air_module_is_not_sent(self):
        rc, err, sent = self.via_fake(1, request(b'f\0', b'not-bitcode' * 3), plugin=True)
        self.assertEqual((rc, sent), (1, []), err)
        self.assertIn('found no AIR module', err)

    def test_ab_switch_downgrades_any_request_with_an_air_module(self):
        rc, err, sent = self.via_fake(5, request(b'f\0', b'\xde\xc0\x17\x0b' + bytes(28)), plugin=True,
                                      HAO_STANDIN_TYPES='1')
        self.assertEqual((rc, sent), (0, ['001-7.req', '002-5.req']), err)
        rc, err, sent = self.via_fake(5, request(b'f\0', b'xx' * 16), plugin=True, HAO_STANDIN_TYPES='1')
        self.assertEqual((rc, sent), (0, ['001-5.req']), err)   # no module: as it is, as before


# 27's own MTLCompiler for the native-route tests: its Create takes the process name; every call is written to FAKE_DIR
# (native-create, native-plugin with the path, NNN-native-TYPE.req with the request's bytes).
FAKE_NATIVE = r"""
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
typedef void (^reply_t)(unsigned, const void *, size_t, const char *);
static int n;
static void put(const char *name, const void *d, size_t sz) {
  char p[1024]; snprintf(p, sizeof p, "%s/%s", getenv("FAKE_DIR"), name);
  FILE *f = fopen(p, "wb"); if (f) { fwrite(d, 1, sz, f); fclose(f); }
}
void *MTLCodeGenServiceCreate(void *name) { (void)name; put("native-create", "", 0); return (void *)0x4e; }
void MTLCodeGenServiceDestroy(void *s) { (void)s; put("native-destroy", "", 0); }
int MTLCodeGenServiceSetPluginPath(void *s, const char *p, const void *t, size_t ts) {
  (void)s; (void)t; (void)ts; put("native-plugin", p, strlen(p)); return 0; }
void MTLCodeGenServiceBuildRequest(void *s, unsigned plugin, unsigned type, const void *d, size_t sz, reply_t cb) {
  (void)s; (void)plugin;
  char p[64]; snprintf(p, sizeof p, "%03d-native-%u.req", ++n, type); put(p, d, sz);
  cb(0, "native", 6, NULL);
}
"""


@unittest.skipUnless(have_clang(), 'needs Xcode')
class Native(Harness):
    """src/native.c: a service whose plugin does not link GPUCompiler 3802 compiles with 27's own MTLCompiler (a fake
    here), its requests unchanged; a 3802 plugin keeps the 3802 route; without OCLP's 3802 every request is native.
    The service lifecycle (locking, destruction, one reply) is in test_native.py."""

    @classmethod
    def setUpClass(cls):
        super().setUpClass()
        cc = ['xcrun', 'clang', '-O1']
        (cls.tmp / 'fake.c').write_text(FAKE_COMPILER)
        (cls.tmp / 'native.c').write_text(FAKE_NATIVE)
        cls.fake, cls.native = cls.tmp / 'fake.dylib', cls.tmp / 'native.dylib'
        subprocess.run(cc + ['-dynamiclib', str(cls.tmp / 'fake.c'), '-o', str(cls.fake)], check=True)
        subprocess.run(cc + ['-dynamiclib', str(cls.tmp / 'native.c'), '-o', str(cls.native)], check=True)
        # plugins: one built against GPUCompiler 3802 (fat, x86_64 and arm64: the x86_64 slice is read), one not
        (cls.tmp / 'p.c').write_text('int plugin_entry(void) { return 0; }\n')
        (cls.tmp / 'llvm.c').write_text('int llvm_entry(void) { return 0; }\n')
        llvm = cls.tmp / 'libLLVM.dylib'
        fat = ['-arch', 'x86_64', '-arch', 'arm64']
        subprocess.run(cc + fat + ['-dynamiclib', '-install_name',
                                   '/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/3802/Libraries/libLLVM.dylib',
                                   str(cls.tmp / 'llvm.c'), '-o', str(llvm)], check=True)
        cls.p3802, cls.pigc = cls.tmp / 'libMTLIntelCompilerPlugin.dylib', cls.tmp / 'libMTLIGCCompilerPlugin.dylib'
        subprocess.run(cc + fat + ['-dynamiclib', str(cls.tmp / 'p.c'), str(llvm), '-o', str(cls.p3802)], check=True)
        subprocess.run(cc + ['-arch', 'x86_64', '-dynamiclib', str(cls.tmp / 'p.c'), '-o', str(cls.pigc)], check=True)
        for f in (cls.fake, cls.native):
            subprocess.run(['codesign', '-f', '-s', '-', str(f)], check=True, capture_output=True)

    def send(self, typ, req, plugin=None, **env):
        out = self.tmp / 'fake-out'
        shutil.rmtree(out, ignore_errors=True)
        out.mkdir()
        e = {'HAO_REPLY_CACHE': '0', 'HAO_MTLCOMPILER_31001': str(self.fake), 'HAO_MTLCOMPILER_3802': str(self.fake),
             'HAO_MTLCOMPILER_NATIVE': str(self.native), 'HAO_LLVM_HELPER_31001': '/nonexistent/helper',
             'HAO_METAL_COMPAT': '0', 'HAO_FE_MODULE_CACHE': '', 'HAO_DOWNGRADE_TEMPLATE': str(self.template),
             'FAKE_DIR': str(out), 'HARNESS_3802': '1', **env}
        if plugin:
            e['HARNESS_PLUGIN'] = str(plugin)
        rc, rep, err = self.run_h('send', typ, self.put('n.req', req), env=e)
        return rc, rep, err, sorted(p.name for p in out.iterdir())

    def module_request(self):
        return request(b'f\0', b'\xde\xc0\x17\x0b' + bytes(28))

    def test_a_3802_plugin_keeps_the_3802_route(self):
        rc, rep, err, sent = self.send(1, self.module_request(), plugin=self.p3802)
        self.assertEqual((rc, sent), (0, ['001-7.req', '002-1.req']), err)   # downgraded by 31001, then 3802
        self.assertNotIn('own compiler', err)

    def test_another_plugin_compiles_with_27s_own_compiler(self):
        req = self.module_request()
        rc, rep, err, sent = self.send(1, req, plugin=self.pigc)
        self.assertEqual((rc, rep), (0, b'native'), err)
        self.assertEqual(sent, ['001-native-1.req', 'native-create', 'native-plugin'], err)
        self.assertEqual((self.tmp / 'fake-out/001-native-1.req').read_bytes(), req)          # the request unchanged
        self.assertEqual((self.tmp / 'fake-out/native-plugin').read_text(), str(self.pigc))
        self.assertIn("(no GPUCompiler 3802 link): 27's own compiler", err)

    def test_an_unreadable_plugin_keeps_the_3802_route(self):
        rc, rep, err, sent = self.send(1, self.module_request(), plugin='/nonexistent/plugin.dylib')
        self.assertEqual((rc, sent), (0, ['001-7.req', '002-1.req']), err)

    def test_without_27s_own_compiler_the_request_fails_and_3802_gets_nothing(self):
        rc, rep, err, sent = self.send(1, self.module_request(), plugin=self.pigc, HAO_MTLCOMPILER_NATIVE='/nonexistent/os')
        self.assertEqual((rc, sent), (1, []), err)
        self.assertIn("27's own compiler not available; SetPluginPath fails", err)

    def test_ab_switch_keeps_every_service_on_the_3802_route(self):
        rc, rep, err, sent = self.send(1, self.module_request(), plugin=self.pigc, HAO_STANDIN_NATIVE='0')
        self.assertEqual((rc, sent), (0, ['001-7.req', '002-1.req']), err)

    def test_without_oclps_3802_every_request_is_native(self):
        src = struct.pack('<QQ', 8, 4) + b'kernel\0\0' + b'-O2\0'
        rc, rep, err, sent = self.send(13, src, HAO_MTLCOMPILER_3802='/nonexistent/3802')     # plugin-less
        self.assertEqual((rc, rep, sent), (0, b'native', ['001-native-13.req', 'native-create']), err)
        self.assertEqual((self.tmp / 'fake-out/001-native-13.req').read_bytes(), src)
        rc, rep, err, sent = self.send(1, self.module_request(), plugin=self.pigc, HAO_MTLCOMPILER_3802='/nonexistent/3802')
        self.assertEqual((rc, sent), (0, ['001-native-1.req', 'native-create', 'native-plugin']), err)
        rc, rep, err, sent = self.send(1, self.module_request(), plugin=self.p3802, HAO_MTLCOMPILER_3802='/nonexistent/3802')
        self.assertEqual((rc, sent), (0, ['001-native-1.req', 'native-create', 'native-plugin']), err)
        self.assertIn('built for MTLCompiler 3802, which is not installed', err)


@unittest.skipUnless(os.environ.get('METAL_ADAPTER_31001_LAZY'), 'set METAL_ADAPTER_31001_LAZY')
class OptionTable(unittest.TestCase):
    """src/options31001.inc is what options31001.py reads from the pinned 31001 libGPUCompilerImplLazy.dylib."""
    def test_generated_table_is_current(self):
        lib = Path(os.environ['METAL_ADAPTER_31001_LAZY'])
        inputs = json.loads((HERE.parent / 'inputs.json').read_text())['options_31001']
        self.assertEqual(hashlib.sha256(lib.read_bytes()).hexdigest(), inputs['sha256'])
        gen = runpy.run_path(str(HERE.parent / 'options31001.py'))
        self.assertEqual(gen['render'](lib), (HERE.parent / 'src' / 'options31001.inc').read_text())


class OptionTablePin(unittest.TestCase):
    def test_inc_matches_its_pin(self):
        inputs = json.loads((HERE.parent / 'inputs.json').read_text())['options_31001']
        inc = (HERE.parent / 'src' / 'options31001.inc').read_bytes()
        self.assertEqual(hashlib.sha256(inc).hexdigest(), inputs['inc_sha256'])
        self.assertIn(inputs['sha256'].encode(), inc)
        names = [l.split('"')[1] for l in inc.decode().splitlines() if l.startswith('  {"')]
        self.assertEqual(names, sorted(names, key=lambda n: n.encode()), 'sorted for the binary search')


def section(kind, data):
    return struct.pack('<QQ', kind, len(data)) + data + bytes(-len(data) % 8)


def reply(*sections):
    return struct.pack('<Q', len(sections)) + b''.join(sections)


def stage_blob(table_entries=1, version=0x10001, data=b''):
    """A synthetic input-stage reflection blob in 3802's layout: header, attribute bitset, an argument list (opaque
    bytes here, with unaligned strings as in a real one), u32, END1, the stage-input attributes, then at END1 the second
    table (END2, count, 36-byte entries), then u32, length, data. Returns (blob, END1, END2)."""
    head = b'MTLPSBIN' + struct.pack('<II', version, 0)
    args = struct.pack('<II', 1, 0x54) + b'pos\0' + bytes(range(1, 30))
    attrs = b'air.vertex_id\0' + struct.pack('<III', 0x21, 0, 0) + b'.uv\0'
    end1 = len(head) + len(args) + 12 + len(attrs)
    table = struct.pack('<II', end1 + 8 + 36 * table_entries, table_entries) + bytes(range(36)) * table_entries
    end2 = end1 + len(table)
    blob = (head + args + struct.pack('<III', 0x1e, end1, 1) + attrs + table +
            struct.pack('<II', 0xffffffff, len(data)) + data)
    return blob, end1, end2


@unittest.skipUnless(have_clang(), 'needs Xcode')
class Reflection(Harness):
    """3802's input-stage reflection, cut to the layout 27's reader takes (standin.c, reflection27)."""
    def test_vertex_table_cut(self):
        blob, end1, end2 = stage_blob(1)
        binary = b'GC' + bytes(range(256)) * 3
        r = self.put('v.reply', reply(section(2, blob), section(5, b''), section(0, binary)))
        rc, out, err = self.run_h('reply27', r)
        self.assertEqual(rc, 0, err)
        cut = blob[:end1] + blob[end2:]
        self.assertEqual(out, reply(section(2, cut), section(5, b''), section(0, binary)))
        self.assertIn('input-stage table', err)

    def test_compute_empty_table_cut(self):
        blob, end1, end2 = stage_blob(0, data=b'\x04')
        self.assertEqual(end2 - end1, 8)
        r = self.put('c.reply', reply(section(2, blob), section(5, b''), section(0, b'CTNI' * 9)))
        rc, out, err = self.run_h('reply27', r)
        self.assertEqual(rc, 0, err)
        self.assertEqual(out, reply(section(2, blob[:end1] + blob[end2:]), section(5, b''), section(0, b'CTNI' * 9)))

    def test_left_alone(self):
        blob, end1, _ = stage_blob(1)
        frag = b'MTLPSBIN' + struct.pack('<II', 0x10001, 1) + b'color\0' + bytes(20) + struct.pack('<III', 0, 0xffffffff, 0)
        bad_count = bytearray(blob)
        struct.pack_into('<I', bad_count, end1 + 4, 2)              # END2 no longer matches the entry count
        cases = {
            'fragment': reply(section(2, frag), section(1, b'\x01\x02\0\0'), section(5, b''), section(0, b'GC')),
            'newer version': reply(section(2, stage_blob(1, version=0x20000)[0]), section(0, b'GC')),
            'count mismatch': reply(section(2, bytes(bad_count)), section(0, b'GC')),
            'not a section list': reply(section(2, blob), section(0, b'GC')) + bytes(16),
            'no reflection': reply(section(5, b''), section(0, b'GC' * 40)),
        }
        for name, data in cases.items():
            with self.subTest(name):
                rc, out, err = self.run_h('reply27', self.put('x.reply', data))
                self.assertEqual(rc, 3, err)
                self.assertIsNone(out)


@unittest.skipUnless(have_clang() and os.environ.get('METAL_ADAPTER_R3_RESULTS'), 'set METAL_ADAPTER_R3_RESULTS')
class LaptopReplies(Harness):
    """The laptop's own 3802 replies (r3 run, 2026-11-12 17:55, every one 27's reader aborted on when asked for
    reflection): each vertex reply loses exactly its input-stage table, each fragment reply is left alone."""
    def test_laptop_replies(self):
        res = Path(os.environ['METAL_ADAPTER_R3_RESULTS'])
        seen = {'cut': 0, 'kept': 0}
        for rp in sorted(res.glob('adapter-*render*/dump/*.reply')):
            req = rp.with_suffix('.req1')
            if not req.exists():
                continue
            q = req.read_bytes()
            no, nl = words(q, 24)[22:24]
            name = q[no:no + nl].split(b'\0')[0]
            with self.subTest(run=rp.parent.parent.name, reply=rp.name, function=name):
                rc, out, err = self.run_h('reply27', rp)
                if name.endswith(b'_vertex'):
                    self.assertEqual(rc, 0, err)
                    orig = rp.read_bytes()
                    n0, n1 = struct.unpack_from('<Q', orig, 16)[0], struct.unpack_from('<Q', out, 16)[0]
                    self.assertTrue(0 < n0 - n1 <= 8 + 36 * 16)
                    self.assertEqual(out[24:24 + 12], orig[24:24 + 12])
                    self.assertEqual(orig[-1000:], out[-1000:])
                    seen['cut'] += 1
                else:
                    self.assertEqual(rc, 3, err)
                    seen['kept'] += 1
        self.assertGreater(seen['cut'], 0)
        self.assertGreater(seen['kept'], 0)


@unittest.skipUnless(have_clang() and os.environ.get('METAL_ADAPTER_R2_RESULTS'), 'set METAL_ADAPTER_R2_RESULTS')
class LaptopDumps(Harness):
    """The laptop's own requests (r2 run, 2026-11-12 16:42): the repo's stand-in rebuilds them byte for byte."""
    def test_laptop_requests(self):
        res = Path(os.environ['METAL_ADAPTER_R2_RESULTS'])
        templates = [self.template] + ([Path(os.environ['METAL_ADAPTER_TEMPLATE'])] if os.environ.get('METAL_ADAPTER_TEMPLATE') else [])
        seen = 0
        for d in sorted(res.glob('adapter-*/dump')):
            for req1 in sorted(d.glob('*.req1')):
                i = req1.name.split('.')[0]
                for t in templates:
                    with self.subTest(run=d.parent.name, req=i, template=t.name):
                        self.assertEqual(self.run_h('req7', t, req1)[1], (d / f'{i}.req7').read_bytes())
                reply7 = (d / f'{i}.reply7').read_bytes()
                bo = struct.unpack_from('<I', reply7, 40)[0]
                n = struct.unpack_from('<I', reply7, bo)[0]
                mod = self.put('mod', reply7[bo + 4:bo + 4 + n])
                with self.subTest(run=d.parent.name, req=i, what='sent'):
                    self.assertEqual(self.run_h('splice', req1, mod)[1], (d / f'{i}.sent').read_bytes())
                seen += 1
        self.assertGreater(seen, 0)


if __name__ == '__main__':
    unittest.main()
