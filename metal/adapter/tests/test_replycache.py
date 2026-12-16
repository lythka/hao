"""Host tests of the compile-reply cache (src/replycache.c through the stand-in, tests/standin_harness.c) and of the
seed builder's own parts (replyseed.py): key derivation, hit and miss, the order seed then cache, damaged entries,
the switches, the capture record, the stack identity (C and Python agree), and the manifest check that refuses a
seed made for another stack. A fake compiler (both 3802 and 31001) counts its compiles; no Apple binary is used.

  python3.14 -I -B -m unittest discover -s metal/adapter/tests -k replycache

REPLYSEED_BUILD=DIR (a `replyseed.py build` output whose capture set has WindowServer's request #30, with its
work/hostrt) also replays that request on the host's Rosetta runtime and checks it is served from the seed in
milliseconds."""
import hashlib
import json
import os
import re
from pathlib import Path
import runpy
import shutil
import struct
import subprocess
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
ADAPTER = HERE.parent
SEED = runpy.run_path(str(ADAPTER / 'replyseed.py'))
MAKE = runpy.run_path(str(ADAPTER / 'make.py'))
STANDIN = runpy.run_path(str(HERE / 'test_standin.py'))

FAKE = r'''
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>
typedef void (^reply_t)(unsigned, const void *, size_t, const char *);
static void count(const char *what) {
  const char *p = getenv("FAKE_LOG"); if (!p) return;
  FILE *f = fopen(p, "a"); if (f) { fprintf(f, "%s\n", what); fclose(f); }
}
void *MTLCodeGenServiceCreate(void) { return (void *)0x1000; }
void MTLCodeGenServiceDestroy(void *s) { (void)s; }
int MTLCodeGenServiceSetPluginPath(void *s, const char *p, const void *t, size_t n) { (void)s; (void)p; (void)t; (void)n; return 0; }
void MTLCodeGenServiceBuildRequest(void *s, unsigned plugin, unsigned type, const void *d, size_t n, reply_t cb) {
  (void)s; char what[32]; snprintf(what, sizeof what, "compile %u", type); count(what);
  if (type == 7 && memmem(d, n, "FAIL7", 5)) { cb(2, NULL, 0, "error: unresolved visible function reference: f"); return; }
  if (type == 7 && n >= 0xd8 && ((const unsigned *)d)[2] == 0xd8 && memmem(d, n, "DOWNGRADE", 9)) {
    // a downgrade reply as 31001 frames it: word 10 the offset of {u32 size, module}; the module says what the
    // request asked for: linked-function count (13.x word 32), kind (word 47), the flag byte with the loader bit
    const unsigned *w = d; unsigned bo = 48, bl = 16; unsigned char r[48 + 4 + 16] = {0};
    memcpy(r + 40, &bo, 4); memcpy(r + 48, &bl, 4); memcpy(r + 52, "DOWN", 4);
    r[56] = (unsigned char)w[32]; r[57] = (unsigned char)w[47]; r[58] = ((const unsigned char *)d)[3];
    cb(0, r, sizeof r, NULL); return;
  }
  if (n >= 4 && !memcmp(d, "FAIL", 4)) { cb(1, NULL, 0, "fake failure"); return; }
  if (n >= 4 && !memcmp(d, "SLOW", 4)) usleep(2000000);
  size_t rn = n + 16; unsigned char *r = malloc(rn);
  memcpy(r, "FAKEREPLY", 9); r[9] = (unsigned char)type; r[10] = plugin == 0xffffffffu ? 0 : 1;
  memset(r + 11, 0, 5); for (size_t k = 0; k < n; k++) r[16 + k] = ((const unsigned char *)d)[n - 1 - k];
  cb(0, r, rn, NULL); free(r);
}
'''
PLUGIN = '/System/Library/Extensions/AppleIntelHD4000GraphicsMTLDriver.bundle/Contents/MacOS/libMTLIntelCompilerPlugin.dylib'


def have_clang():
    return shutil.which('xcrun') and subprocess.run(['xcrun', '--find', 'clang'], capture_output=True).returncode == 0


def cap(path, request, type_=3, bound=True, plugin_path=PLUGIN, target_data=b'TD' * 16, process='Test'):
    SEED['write_cap'](path, {'type': type_, 'plugin': 0 if bound else 0xffffffff, 'seq': 1, 'pid': 1,
                             'process': process, 'plugin_path': plugin_path if bound else '',
                             'target_data': target_data if bound else b'', 'request': request})
    return path


def entry(key_hex, reply, err=b'', status=0):
    body = err + reply
    return (b'HAOREPL1' + bytes.fromhex(key_hex) + struct.pack('<IIQ', status, len(err), len(reply)) +
            hashlib.sha256(body).digest() + body)


@unittest.skipUnless(have_clang(), 'needs Xcode')
class ReplyCache(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = Path(tempfile.mkdtemp())
        (cls.tmp / 'fake.c').write_text(FAKE)
        cls.fake = cls.tmp / 'fake.dylib'
        subprocess.run(['xcrun', 'clang', '-dynamiclib', '-O1', str(cls.tmp / 'fake.c'), '-o', str(cls.fake)], check=True)
        cls.h = cls.build_harness('h', 'stamp-a')
        cls.h2 = cls.build_harness('h2', 'stamp-b')
        cls.template = cls.tmp / 'template.req7'
        cls.template.write_bytes(MAKE['template_bytes']())
        cls.stack = 'ab' * 32

    @classmethod
    def build_harness(cls, name, stamp, *flags):
        h = cls.tmp / name
        subprocess.run(['xcrun', 'clang', '-O1', '-Wall', '-Wno-unused-function', f'-DHAO_STANDIN_SOURCE_SHA256="{stamp}"',
                        *flags, str(HERE / 'standin_harness.c'), '-o', str(h)], check=True)
        subprocess.run(['codesign', '-f', '-s', '-', str(h)], check=True, capture_output=True)
        return h

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def setUp(self):
        self.d = Path(tempfile.mkdtemp(dir=self.tmp))
        self.log = self.d / 'compiles.log'

    def env(self, **kw):
        e = {'PATH': '/usr/bin:/bin', 'HOME': str(self.d), 'HAO_MTLCOMPILER_3802': str(self.fake),
             'HAO_MTLCOMPILER_31001': str(self.fake), 'HAO_LLVM_HELPER_31001': str(self.d / 'none.dylib'),
             'HAO_METAL_COMPAT': '0', 'HAO_DOWNGRADE_TEMPLATE': str(self.template), 'HAO_REPLY_STACK': self.stack,
             'FAKE_LOG': str(self.log),
             # synthetic requests (a plugin-bound type 3 by default): the A/B switch sends a type the stand-in does
             # not serve as before, so these tests see the cache alone (routing: test_standin.Routing)
             'HAO_STANDIN_TYPES': '1'}
        e.update({k: str(v) for k, v in kw.items() if v is not None})
        for k in [k for k, v in kw.items() if v is None]:
            e.pop(k, None)
        return e

    def key(self, c, h=None, **kw):
        out = self.d / 'key.txt'
        r = subprocess.run([str(h or self.h), 'key', str(c), str(out)], env=self.env(**kw), capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stderr)
        return out.read_text()

    def replay(self, c, **kw):
        out = self.d / 'reply.bin'
        if out.exists():
            out.unlink()
        r = subprocess.run([str(self.h), 'replay', str(c), str(out)], env=self.env(**kw), capture_output=True, text=True)
        return r.returncode, out.read_bytes() if out.exists() else None, r.stderr

    def compiles(self):
        return len(self.log.read_text().splitlines()) if self.log.exists() else 0

    # key derivation
    def test_key_is_stable_and_covers_every_part(self):
        c = cap(self.d / 'a.cap', b'REQUEST-1' * 20)
        k = self.key(c)
        self.assertEqual(len(k), 64)
        self.assertEqual(k, self.key(c), 'the same request gives the same key')
        tdir = self.d / 't2.req7'
        tdir.write_bytes(MAKE['template_bytes']() + b'\0')
        variants = {
            'request byte': self.key(cap(self.d / 'b.cap', b'REQUEST-2' * 20)),
            'type': self.key(cap(self.d / 'c.cap', b'REQUEST-1' * 20, type_=4)),
            'plugin-less': self.key(cap(self.d / 'd.cap', b'REQUEST-1' * 20, bound=False)),
            'plugin path': self.key(cap(self.d / 'e.cap', b'REQUEST-1' * 20, plugin_path='/other/plugin.dylib')),
            'target data': self.key(cap(self.d / 'f.cap', b'REQUEST-1' * 20, target_data=b'XX' * 16)),
            'template': self.key(c, HAO_DOWNGRADE_TEMPLATE=tdir),
            'switch': self.key(c, HAO_STANDIN_REFLECTION='0'),
            'compat': self.key(c, HAO_METAL_COMPAT=self.d / 'compat.dylib'),
            'stack': self.key(c, HAO_REPLY_STACK='cd' * 32),
            'translator': self.key(c, h=self.h2),
            'os build': self.key(c, HAO_REPLY_OS='26C62'),
            'metal': self.key(c, HAO_REPLY_APPLE='metal=' + '0c' * 16),
            'plugin file': self.key(c, HAO_REPLY_STACK_ROOT=self.plugin_root()),
        }
        # every switch that changes what the stand-in sends or answers (standin.c key_switches) is a miss
        for name, value in (('HAO_STANDIN_STITCH', '1'), ('HAO_STANDIN_HELPER_BINDS', '0'), ('HAO_STANDIN_LAYOUTS', '0'), ('HAO_STANDIN_FNPTR', '0'), ('HAO_STANDIN_AIR', '0'),
                            ('HAO_STANDIN_TYPES', None), ('HAO_STANDIN_LINK', '1'), ('HAO_STANDIN_NATIVE', '0'),
                            ('HAO_STANDIN_FRONTEND27', '1'), ('HAO_STANDIN_FRONTEND27_BINDS', '0')):
            variants[f'switch {name}'] = self.key(c, **{name: value})
        for what, v in variants.items():
            self.assertNotEqual(v, k, what)
        self.assertEqual(len(set(variants.values())), len(variants))
        self.assertEqual(self.key(cap(self.d / 'g.cap', b'REQUEST-1' * 20, process='Other')), k,
                         'the process is not part of the key')

    def plugin_root(self):
        """An image root whose plugin file (at PLUGIN) is another file than the host's (none)."""
        root = self.tmp / 'plugin-root'
        f = root / PLUGIN.lstrip('/')
        if not f.exists():
            f.parent.mkdir(parents=True)
            f.write_bytes(b'another plugin')
        return root

    def describe(self, **kw):
        out = self.d / 'desc'
        r = subprocess.run([str(self.h), 'describe', 'x', str(out)], env=self.env(**kw), capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stderr)
        return out.read_text()

    def test_key_names_golden_gates_own_metal_and_32023_llvm(self):
        """Metal and GPUCompiler 32023's LLVM and Impl count with their LC_UUIDs (loaded image, else the Mach-O on
        disk at the path, else the shared cache's record): a reply is never served to another build of either."""
        text = self.describe()
        apple = {l.split()[1]: l.split()[2:] for l in text.splitlines() if l.startswith('apple ')}
        self.assertEqual(list(apple), list(SEED['APPLE']))
        self.assertRegex(apple['metal'][0], '^[0-9a-f]{32}$')
        self.assertIn(apple['metal'][1], ('loaded', 'disk', 'cache'))
        self.assertIn('format 3\n', text)

    def test_an_images_metal_on_disk_is_its_identity(self):
        """The image's Metal27 on disk at Metal's path (the installed pack's file) is the identity its compiler
        service keys with, as dyld loads it in place of the shared cache's; the other two come from the image's own
        build (HAO_REPLY_APPLE, the build record's pins)."""
        root = self.tmp / 'metal-root'
        m = root / SEED['METAL']
        if not m.exists():
            m.parent.mkdir(parents=True)
            src = self.tmp / 'm.c'
            src.write_text('int metal(void) { return 27; }\n')
            subprocess.run(['xcrun', 'clang', '-arch', 'x86_64', '-dynamiclib', str(src), '-o', str(m)], check=True)
        given = {'gpucompiler-32023-llvm': '11' * 16, 'gpucompiler-32023-impl': '22' * 16}
        parts = SEED['describe_parts'](self.describe(HAO_REPLY_STACK_ROOT=root, HAO_REPLY_OS='26C62',
                                                     HAO_REPLY_APPLE=','.join(f'{k}={v}' for k, v in given.items())))
        self.assertEqual(parts['apple'], {'metal': SEED['macho_uuid'](m), **given})
        self.assertEqual(parts['apple_how'], {'metal': 'disk', 'gpucompiler-32023-llvm': 'given',
                                              'gpucompiler-32023-impl': 'given'})
        self.assertEqual(parts['os'], '26C62')

    def test_replyseed_derives_the_stand_ins_profile_and_keys(self):
        """replyseed.py's key model (profile_digest, request_key) is the stand-in's: the generator checks every key
        it seeds against it, and the pack checks a seed's profile with it."""
        root = self.plugin_root()
        apple = {'metal': '0c' * 16, 'gpucompiler-32023-llvm': '11' * 16, 'gpucompiler-32023-impl': '22' * 16}
        kw = dict(HAO_REPLY_STACK_ROOT=root, HAO_REPLY_OS='26C62',
                  HAO_REPLY_APPLE=','.join(f'{k}={v}' for k, v in apple.items()))
        parts = SEED['describe_parts'](self.describe(**kw))
        model = {'format': 3, 'translator': 'stamp-a', 'template_sha256': hashlib.sha256(self.template.read_bytes()).hexdigest(),
                 'os': '26C62', 'apple': apple, 'switches': SEED['SWITCHES'].replace('types=0', 'types=1').replace('compat=1', 'compat=0'),
                 'stack': self.stack}   # (the fake compiler: HAO_STANDIN_TYPES=1, HAO_METAL_COMPAT=0)
        self.assertEqual(parts['switches'], model['switches'])
        self.assertEqual(SEED['profile_digest'](model), parts['profile'])
        for name, c in (('bound', cap(self.d / 'b.cap', b'REQ' * 40)), ('plugin-less', cap(self.d / 'p.cap', b'R2' * 9, bound=False)),
                        ('no plugin file', cap(self.d / 'n.cap', b'R3' * 9, plugin_path='/no/such/plugin.dylib'))):
            self.assertEqual(SEED['request_key'](parts['profile'], SEED['read_cap'](c), root), self.key(c, **kw), name)
        c = cap(self.d / 'f.cap', self.stage(fmt=70), type_=1)
        rec = SEED['read_cap'](c)
        self.assertEqual(SEED['request_key'](parts['profile'], rec, root, 1 | SEED['FAMILY_TYPE'],
                                             SEED['family_request'](rec['request'])), self.family(c, **kw))

    def test_seed_builder_reads_a_macho_uuid(self):
        src = self.d / 'u.c'
        src.write_text('int u(void) { return 1; }\n')
        lib = self.d / 'u.dylib'
        subprocess.run(['xcrun', 'clang', '-arch', 'x86_64', '-dynamiclib', str(src), '-o', str(lib)], check=True)
        want = subprocess.run(['otool', '-l', str(lib)], capture_output=True, text=True, check=True).stdout
        want = want.split('cmd LC_UUID')[1].split('uuid ')[1].split()[0].replace('-', '').lower()
        self.assertEqual(SEED['macho_uuid'](lib), want)
        self.assertIsNone(SEED['macho_uuid'](src))

    def test_no_key_without_template_or_with_a_bad_stack(self):
        c = cap(self.d / 'a.cap', b'R' * 64)
        for kw in ({'HAO_DOWNGRADE_TEMPLATE': None}, {'HAO_REPLY_STACK': 'xyz'}):
            r = subprocess.run([str(self.h), 'key', str(c), str(self.d / 'k')], env=self.env(**kw), capture_output=True)
            self.assertEqual(r.returncode, 4, kw)

    # hit and miss
    def test_miss_compiles_and_keeps_then_hits_without_compiling(self):
        c = cap(self.d / 'a.cap', b'SHADER' * 30)
        cache = self.d / 'cache'
        rc, r1, err = self.replay(c, HAO_REPLY_CACHE_DIR=cache)
        self.assertEqual(rc, 0, err)
        self.assertEqual(self.compiles(), 1)
        k = self.key(c)
        self.assertTrue((cache / k).is_file())
        self.assertEqual((cache / k).read_bytes(), entry(k, r1))
        rc, r2, err = self.replay(c, HAO_REPLY_CACHE_DIR=cache)
        self.assertEqual((rc, r2), (0, r1), err)
        self.assertEqual(self.compiles(), 1, 'the second request is answered from the cache')
        self.assertIn('from the cache', err + subprocess.run([str(self.h), 'replay', str(c), str(self.d / 'x')],
                                                              env=self.env(HAO_REPLY_CACHE_DIR=cache, HAO_STANDIN_LOG=1),
                                                              capture_output=True, text=True).stderr)
        self.assertEqual(sorted(p.name for p in cache.iterdir()), [k], 'no temporary file left')

    def test_reply_handler_runs_outside_the_stand_in_lock(self):
        """27's MTLCompilerService: its reply handler waits for a service lock another thread holds while it enters
        the stand-in (MTLCodeGenServiceCreate); the handler must not run under the stand-in's lock."""
        c = cap(self.d / 'a.cap', b'REENTER' * 30)
        seed = self.d / 'seed'; seed.mkdir()
        for kw in ({}, {'HAO_REPLY_CACHE': '0'}):   # compiled, and (below) from the seed
            rc, _, err = self.replay(c, HARNESS_REENTER=1, **kw)
            self.assertEqual(rc, 0, err)
            self.assertIn('[harness] reenter ok', err, kw)
        k = self.key(c)
        (seed / k).write_bytes(entry(k, b'from-seed'))
        rc, r, err = self.replay(c, HARNESS_REENTER=1, HAO_REPLY_SEED=seed)
        self.assertEqual(r, b'from-seed')
        self.assertIn('[harness] reenter ok', err)

    def test_a_long_compile_does_not_hold_a_new_service(self):
        """27's MTLCompilerService creates a service per connection while another compiles: MTLCodeGenServiceCreate
        must not wait for the compile."""
        c = cap(self.d / 'a.cap', b'SLOW' + b'x' * 60)
        rc, _, err = self.replay(c, HARNESS_CREATE_DURING=1, HAO_REPLY_CACHE='0')
        self.assertEqual(rc, 0, err)
        ms = float(err.split('[harness] create during compile ')[1].split()[0])
        self.assertLess(ms, 1000, err[-500:])

    # family keys (render-stage variants: descriptor hash and color pixel format)
    @staticmethod
    def stage(fmt=80, hash_byte=0x11, flags=0x500844, tag=True, twice=False):
        b = bytearray(0x300)
        w = {1: flags, 4: 0xe0, 7: 18, 22: 0x100, 23: 4, 24: 0x108, 25: 0x80}
        for k, v in w.items():
            b[4 * k:4 * k + 4] = v.to_bytes(4, 'little')
        b[56:88] = bytes([hash_byte]) * 32
        b[0xe0 + 16:0xe0 + 18] = (fmt << 4).to_bytes(2, 'little')
        b[0x100:0x104] = b'Xgc\0'
        b[0x108:0x188] = b'\xde\xc0\x17\x0b' + bytes(range(4, 0x80))   # an AIR module: a bitcode wrapper
        for at in ((0x200, 0x240) if twice else (0x200,)):
            if tag:
                b[at - 12:at] = SEED['FMT_TAG']
            b[at] = fmt
        return bytes(b)

    def family(self, c, h=None, **kw):
        out = self.d / 'fam.txt'
        r = subprocess.run([str(h or self.h), 'family', str(c), str(out)], env=self.env(**kw), capture_output=True, text=True)
        return out.read_text() if r.returncode == 0 else None

    def test_family_key_ignores_hash_and_format_only(self):
        base = self.family(cap(self.d / 'a.cap', self.stage(), type_=1))
        self.assertIsNotNone(base)
        for i, kw in enumerate(({'fmt': 70}, {'fmt': 115}, {'hash_byte': 0x5a})):
            self.assertEqual(self.family(cap(self.d / f'v{i}.cap', self.stage(**kw), type_=1)), base, kw)
        self.assertNotEqual(self.family(cap(self.d / 'f.cap', self.stage(flags=0x500845), type_=1)), base)
        self.assertNotEqual(self.key(cap(self.d / 'k.cap', self.stage(), type_=1)), base, 'not the exact key')
        for i, kw in enumerate(({'tag': False}, {'twice': True})):
            self.assertIsNone(self.family(cap(self.d / f'n{i}.cap', self.stage(**kw), type_=1)), kw)
        self.assertIsNone(self.family(cap(self.d / 'p.cap', self.stage(), type_=1, bound=False)), 'plugin-less')
        # replyseed.py's view of the same fields
        req = self.stage(fmt=70)
        u, at, fmt = SEED['format_fields'](req)
        self.assertEqual((u, at, fmt), (0xe0 + 16, 0x200, 70))
        self.assertEqual(self.family(cap(self.d / 'w.cap', SEED['with_format'](req, fmt=94, hash_byte=1), type_=1)), base)

    def test_family_entries_come_from_the_seed_only_after_the_exact_key(self):
        a = cap(self.d / 'a.cap', self.stage(fmt=80), type_=1)
        b = cap(self.d / 'b.cap', self.stage(fmt=115, hash_byte=0x22), type_=1)
        fk = self.family(a)
        seed, cache = self.d / 'seed', self.d / 'cache'
        seed.mkdir(); cache.mkdir()
        (cache / fk).write_bytes(entry(fk, b'family-in-cache'))
        rc, r, err = self.replay(b, HAO_REPLY_SEED=seed, HAO_REPLY_CACHE_DIR=cache, HAO_STANDIN_LOG=1)
        self.assertNotEqual(r, b'family-in-cache', 'a family entry counts only in the seed')
        n = self.compiles()
        (seed / fk).write_bytes(entry(fk, b'family-reply'))
        rc, r, err = self.replay(b, HAO_REPLY_SEED=seed, HAO_REPLY_CACHE='seed', HAO_STANDIN_LOG=1)
        self.assertEqual((rc, r), (0, b'family-reply'), err)
        self.assertIn('from the family', err)
        self.assertEqual(self.compiles(), n)
        kb = self.key(b)
        (seed / kb).write_bytes(entry(kb, b'exact-reply'))
        self.assertEqual(self.replay(b, HAO_REPLY_SEED=seed, HAO_REPLY_CACHE='seed')[1], b'exact-reply', 'exact first')
        other = cap(self.d / 'c.cap', self.stage(flags=0x500845), type_=1)
        self.assertNotEqual(self.replay(other, HAO_REPLY_SEED=seed, HAO_REPLY_CACHE='seed')[1], b'family-reply')

    def test_type_1_is_never_sent_undowngraded(self):
        """3802's old LLVM aborts its process on 27's AIR (app sweep: MPSNDArray kernels calling visible functions,
        whose downgrade fails); such a request gets a failed compile and never reaches 3802."""
        req = bytearray(self.stage())
        req[0x110:0x115] = b'FAIL7'
        c = cap(self.d / 'a.cap', bytes(req), type_=1)
        rc, r, err = self.replay(c, HAO_REPLY_CACHE='0', HAO_STANDIN_TYPES=None)
        self.assertEqual(rc, 1, err)
        self.assertIn('reply error: the legacy compiler cannot read this function: error: unresolved visible function', err)
        log = self.log.read_text().split()
        self.assertIn('7', log)
        self.assertNotIn('1', [x for x in log if x != 'compile'], 'nothing sent to 3802')

    @staticmethod
    def sent(reply):
        """The request the fake 3802 got (its reply carries it reversed), its type and whether it was plugin-bound."""
        assert reply[:9] == b'FAKEREPLY', reply[:16]
        return reply[:15:-1], reply[9], reply[10]

    def test_type_10_reflection_goes_to_3802_downgraded(self):
        """-[_MTLFunctionInternal returnType] of a stitchable function (CoreImage's kernel reflection, Photo Booth):
        27's Metal ends the client when this request fails. It is served like type 1, its module downgraded without
        the loader; the other forms of type 10, and a plugin-less one, stay a failed compile."""
        make = STANDIN['Standin'].linked_request
        req = bytearray(make([], flags=0x82000000, kind=10, name=b'DOWNGRADE\0'))
        struct.pack_into('<I', req, 4, 0x100843)                       # bit 1: reflection only
        rc, r, err = self.replay(cap(self.d / 'r.cap', bytes(req), type_=10), HAO_REPLY_CACHE='0', HAO_STANDIN_TYPES=None)
        self.assertEqual(rc, 0, err)
        got, typ, bound = self.sent(r)
        self.assertEqual((typ, bound), (10, 1))
        w = struct.unpack_from('<74I', got)
        self.assertEqual(got[w[24]:w[24] + w[25]], b'DOWN' + bytes([0, 10, 0x02]) + bytes(9))   # no function, kind 10, no loader
        self.assertEqual(self.log.read_text().split(), ['compile', '7', 'compile', '10'])
        self.log.unlink()
        struct.pack_into('<I', req, 4, 0x100841)                       # a binary function: not reflection only
        rc, r, err = self.replay(cap(self.d / 'b.cap', bytes(req), type_=10), HAO_REPLY_CACHE='0', HAO_STANDIN_TYPES=None)
        self.assertEqual((rc, r), (1, b''), err)
        self.assertIn('served for reflection only', err)
        struct.pack_into('<I', req, 4, 0x100843)
        rc, r, err = self.replay(cap(self.d / 'p.cap', bytes(req), type_=10, bound=False), HAO_REPLY_CACHE='0', HAO_STANDIN_TYPES=None)
        self.assertEqual((rc, r), (1, b''), err)
        self.assertFalse(self.log.exists(), 'nothing sent to a compiler')

    def test_linked_functions_are_linked_by_the_downgrade_when_asked(self):
        """A kernel whose pipeline links functions by name (MPSNDArray's convolution kernels): with HAO_STANDIN_LINK=1
        they go into the downgrade request, 31001 links them, and 3802 gets a request that names none."""
        make = STANDIN['Standin'].linked_request
        req = make([(b'custom_fn\0', b'\xde\xc0\x17\x0b' + bytes(60))], name=b'DOWNGRADE\0')
        c = cap(self.d / 'l.cap', req, type_=1)
        for link, count in ((None, 1), ('1', 0)):
            with self.subTest(link=link):
                rc, r, err = self.replay(c, HAO_REPLY_CACHE='0', HAO_STANDIN_LINK=link)
                self.assertEqual(rc, 0, err)
                got, typ, _ = self.sent(r)
                w = struct.unpack_from('<74I', got)
                self.assertEqual(typ, 1)
                self.assertEqual(got[w[24]:w[24] + 7], b'DOWN' + bytes([1 - count, 1, 0x06]))   # functions in the downgrade
                self.assertEqual(w[40], count)                                                  # and left for 3802

    def test_capture_log_names_where_each_reply_came_from(self):
        c = cap(self.d / 'a.cap', b'WHERE' * 40)
        capdir, cache = self.d / 'captures', self.d / 'cache'
        capdir.mkdir()
        self.replay(c, HAO_STANDIN_CAPTURE_DIR=capdir, HAO_REPLY_CACHE_DIR=cache)
        self.replay(c, HAO_STANDIN_CAPTURE_DIR=capdir, HAO_REPLY_CACHE_DIR=cache)
        lines = ''.join(p.read_text() for p in capdir.glob('*.caplog'))
        self.assertIn(' from=compiled status=0 ', lines)
        self.assertIn(' from=cache status=0 ', lines)

    def test_device_entries_are_checked(self):
        k = 'ab' * 32
        good = self.d / k
        good.write_bytes(entry(k, b'reply'))
        self.assertTrue(SEED['verify_entry'](good, k))
        self.assertFalse(SEED['verify_entry'](good, 'cd' * 32))
        for name, data in (('ab' * 32 + 'x', entry(k, b'reply')), (k, entry(k, b'reply')[:-1]), (k, entry(k, b'r', status=1))):
            f = self.d / 'bad' / name
            f.parent.mkdir(exist_ok=True)
            f.write_bytes(data)
            self.assertFalse(SEED['verify_entry'](f), name)
        renamed = self.d / ('cd' * 32)
        renamed.write_bytes(entry(k, b'reply'))
        self.assertFalse(SEED['verify_entry'](renamed), 'an entry under another key')

    def test_volatile_equal(self):
        a = bytes(range(256)) * 4
        b = bytearray(a); b[10:14] = b'\xff' * 4; b[500] ^= 1
        self.assertTrue(SEED['volatile_equal'](a, bytes(b)))
        p = bytearray(a); p[19:24] = b'\1' * 5; p[27:32] = b'\1' * 5   # two heap pointers side by side (laptop)
        self.assertTrue(SEED['volatile_equal'](a, bytes(p)))
        self.assertFalse(SEED['volatile_equal'](a, a[:-1]))
        c = bytearray(a); c[100:120] = b'\0' * 20
        self.assertFalse(SEED['volatile_equal'](a, bytes(c)), 'a 20-byte change is code')
        d = bytearray(a)
        for i in range(0, 1000, 100): d[i] ^= 0x80
        self.assertFalse(SEED['volatile_equal'](a, bytes(d)), 'ten scattered changes')

    def test_plugin_less_requests_are_kept_too(self):
        c = cap(self.d / 'a.cap', b'SPECIALIZE' * 30, type_=15, bound=False)
        cache = self.d / 'cache'
        self.assertEqual(self.replay(c, HAO_REPLY_CACHE_DIR=cache)[0], 0)
        self.assertEqual(self.replay(c, HAO_REPLY_CACHE_DIR=cache)[0], 0)
        self.assertEqual(self.compiles(), 1)

    def test_failed_compiles_are_not_kept(self):
        c = cap(self.d / 'a.cap', b'FAIL' + b'x' * 60)
        cache = self.d / 'cache'
        self.assertEqual(self.replay(c, HAO_REPLY_CACHE_DIR=cache)[0], 1)
        self.assertEqual(self.replay(c, HAO_REPLY_CACHE_DIR=cache)[0], 1)
        self.assertEqual(self.compiles(), 2)
        self.assertFalse(cache.exists() and any(cache.iterdir()))

    # order: the read-only seed, then the process's cache
    def test_seed_first_then_cache(self):
        c = cap(self.d / 'a.cap', b'ORDER' * 40)
        k = self.key(c)
        seed, cache = self.d / 'seed', self.d / 'cache'
        seed.mkdir(); cache.mkdir()
        (seed / k).write_bytes(entry(k, b'from-seed'))
        (cache / k).write_bytes(entry(k, b'from-cache'))
        self.assertEqual(self.replay(c, HAO_REPLY_SEED=seed, HAO_REPLY_CACHE_DIR=cache)[1], b'from-seed')
        self.assertEqual(self.replay(c, HAO_REPLY_CACHE_DIR=cache)[1], b'from-cache')
        self.assertEqual(self.replay(c, HAO_REPLY_SEED=seed, HAO_REPLY_CACHE_DIR=cache, HAO_REPLY_CACHE='cache')[1],
                         b'from-cache')
        self.assertEqual(self.compiles(), 0)
        # a seed hit writes nothing
        os.chmod(seed, 0o555)
        try:
            self.assertEqual(self.replay(c, HAO_REPLY_SEED=seed, HAO_REPLY_CACHE='seed')[1], b'from-seed')
        finally:
            os.chmod(seed, 0o755)

    def test_entries_with_an_error_text_keep_it(self):
        c = cap(self.d / 'a.cap', b'WARN' * 40)
        k = self.key(c)
        seed = self.d / 'seed'; seed.mkdir()
        (seed / k).write_bytes(entry(k, b'payload', err=b'a warning'))
        rc, r, err = self.replay(c, HAO_REPLY_SEED=seed)
        self.assertEqual((rc, r), (0, b'payload'))
        self.assertIn('reply error: a warning', err)

    # damaged entries are ignored: the request compiles as before
    def test_damaged_entries_compile_instead(self):
        c = cap(self.d / 'a.cap', b'DAMAGE' * 40)
        k = self.key(c)
        good = entry(k, b'stored reply')
        other = 'ee' * 32
        bad = {
            'payload byte': good[:-1] + bytes([good[-1] ^ 1]),
            'truncated': good[:-3],
            'longer': good + b'\0',
            'magic': b'HAOREPL2' + good[8:],
            'key in header': entry(other, b'stored reply'),
            'status': entry(k, b'stored reply', status=1),
            'header only': good[:40],
            'empty': b'',
        }
        expect = self.replay(c, HAO_REPLY_CACHE='0')[1]
        n = self.compiles()
        for what, data in bad.items():
            seed = self.d / f'seed-{len(data)}-{hashlib.sha256(data).hexdigest()[:8]}'
            seed.mkdir()
            (seed / k).write_bytes(data)
            rc, r, err = self.replay(c, HAO_REPLY_SEED=seed, HAO_REPLY_CACHE='seed')
            self.assertEqual((rc, r), (0, expect), what)
            n += 1
            self.assertEqual(self.compiles(), n, what)
        seed = self.d / 'seed-link'; seed.mkdir()
        (self.d / 'target').write_bytes(good)
        (seed / k).symlink_to(self.d / 'target')
        self.replay(c, HAO_REPLY_SEED=seed, HAO_REPLY_CACHE='seed')
        self.assertEqual(self.compiles(), n + 1, 'a symbolic link is not followed')

    def test_an_entry_is_only_served_for_its_own_key(self):
        a = cap(self.d / 'a.cap', b'AAAA' * 40)
        b = cap(self.d / 'b.cap', b'BBBB' * 40)
        ka, kb = self.key(a), self.key(b)
        seed = self.d / 'seed'; seed.mkdir()
        (seed / kb).write_bytes(entry(ka, b'stored for a'))   # a's entry under b's name
        rc, r, _ = self.replay(b, HAO_REPLY_SEED=seed, HAO_REPLY_CACHE='seed')
        self.assertNotEqual(r, b'stored for a')
        self.assertEqual(self.compiles(), 1)

    # switches
    def test_disable_switch(self):
        c = cap(self.d / 'a.cap', b'OFF' * 40)
        k = self.key(c)
        seed, cache = self.d / 'seed', self.d / 'cache'
        seed.mkdir()
        (seed / k).write_bytes(entry(k, b'from-seed'))
        rc, r, _ = self.replay(c, HAO_REPLY_SEED=seed, HAO_REPLY_CACHE_DIR=cache, HAO_REPLY_CACHE='0')
        self.assertNotEqual(r, b'from-seed')
        self.assertEqual(self.compiles(), 1)
        self.assertFalse(cache.exists())

    def test_switch_files(self):
        c = cap(self.d / 'a.cap', b'FLAGS' * 40)
        k = self.key(c)
        seed, flags = self.d / 'seed', self.d / 'flags'
        seed.mkdir(); flags.mkdir()
        (seed / k).write_bytes(entry(k, b'from-seed'))
        root = self.d / 'root'
        self.assertEqual(self.replay(c, HAO_REPLY_SEED=seed, HAO_REPLY_FLAGS=flags)[1], b'from-seed')
        (flags / 'metal27-replies-off').write_text('')
        self.assertNotEqual(self.replay(c, HAO_REPLY_SEED=seed, HAO_REPLY_FLAGS=flags, HAO_REPLY_ROOT=root)[1], b'from-seed')
        self.assertFalse(root.exists(), 'off: nothing written')
        (flags / 'metal27-replies-off').unlink()
        (flags / 'metal27-replies-cache-only').write_text('')
        self.assertNotEqual(self.replay(c, HAO_REPLY_SEED=seed, HAO_REPLY_FLAGS=flags, HAO_REPLY_ROOT=root)[1], b'from-seed')
        self.assertTrue((root / 'replies' / k).is_file(), 'the writable root\'s replies/')
        (flags / 'metal27-replies-cache-only').unlink()
        (self.d / 'elsewhere').write_text('')
        (flags / 'metal27-replies-off').symlink_to(self.d / 'elsewhere')
        self.assertEqual(self.replay(c, HAO_REPLY_SEED=seed, HAO_REPLY_FLAGS=flags)[1], b'from-seed', 'a link is no switch')

    def test_seed_only_writes_nothing_and_size_cap(self):
        c = cap(self.d / 'a.cap', b'CAP' * 40)
        cache = self.d / 'cache'
        self.replay(c, HAO_REPLY_CACHE_DIR=cache, HAO_REPLY_CACHE='seed')
        self.assertFalse(cache.exists() and any(cache.iterdir()))
        self.replay(c, HAO_REPLY_CACHE_DIR=cache, HAO_REPLY_CACHE_MB='0')
        self.assertFalse(any(cache.iterdir()), 'a full cache takes no new entry')
        self.assertEqual(self.compiles(), 2)

    # capture
    def test_capture_record_round_trip(self):
        c = cap(self.d / 'a.cap', b'CAPTURE' * 40, target_data=b'T' * 48)
        capdir = self.d / 'captures'
        capdir.mkdir()
        rc, _, err = self.replay(c, HAO_STANDIN_CAPTURE_DIR=capdir, HAO_REPLY_CACHE='0')
        self.assertEqual(rc, 0, err)
        recs = sorted(capdir.glob('*.cap'))
        self.assertEqual(len(recs), 1)
        got, want = SEED['read_cap'](recs[0]), SEED['read_cap'](c)
        for f in ('type', 'plugin', 'plugin_path', 'target_data', 'request'):
            self.assertEqual(got[f], want[f], f)
        self.assertEqual(got['key'], self.key(c))
        self.assertEqual(got['stack'], self.stack)
        self.assertTrue(list(capdir.glob('*.caplog')) and list(capdir.glob('*.stack')))
        self.assertIn(' status=0 ', next(capdir.glob('*.caplog')).read_text())

    def test_installed_build_refuses_moved_inputs(self):
        inc = self.d / 'template.inc'
        MAKE['template_inc'](inc)
        h = self.build_harness('hi', 'stamp-a', '-DHAO_STANDIN_INSTALLED', f'-DHAO_TEMPLATE_INC="{inc}"')
        c = cap(self.d / 'a.cap', b'INST' * 40)
        env = {'PATH': '/usr/bin:/bin'}
        self.assertEqual(subprocess.run([str(h), 'key', str(c), str(self.d / 'k')], env=env, capture_output=True).returncode, 0)
        for k in ('HAO_MTLCOMPILER_3802', 'HAO_DOWNGRADE_TEMPLATE', 'HAO_METAL_COMPAT'):
            r = subprocess.run([str(h), 'key', str(c), str(self.d / 'k')], env={**env, k: '/elsewhere'}, capture_output=True)
            self.assertEqual(r.returncode, 4, k)
        r = subprocess.run([str(h), 'describe', 'x', str(self.d / 'desc')], env={**env, 'HAO_REPLY_STACK': self.stack},
                           capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertNotIn('(given)', (self.d / 'desc').read_text(), 'the installed build always measures the stack')
        self.assertIn('component igil ', (self.d / 'desc').read_text())


@unittest.skipUnless(have_clang(), 'needs Xcode')
class StackIdentity(unittest.TestCase):
    """The stack digest of a System-rooted folder: the stand-in's (C) and replyseed.py's agree; the code identity
    ignores the signature's size, nothing else."""

    @classmethod
    def setUpClass(cls):
        cls.tmp = Path(tempfile.mkdtemp())
        src = cls.tmp / 'lib.c'
        src.write_text('int value(void) { return 42; }\nconst char text[] = "hao";\n')
        cls.x86 = cls.tmp / 'x86.dylib'
        subprocess.run(['xcrun', 'clang', '-arch', 'x86_64', '-dynamiclib', str(src), '-o', str(cls.x86)], check=True)
        subprocess.run(['codesign', '-f', '-s', '-', str(cls.x86)], check=True, capture_output=True)
        cls.arm = cls.tmp / 'arm.dylib'
        subprocess.run(['xcrun', 'clang', '-arch', 'arm64', '-dynamiclib', str(src), '-o', str(cls.arm)], check=True)
        cls.fat = cls.tmp / 'fat.dylib'
        subprocess.run(['lipo', '-create', str(cls.x86), str(cls.arm), '-output', str(cls.fat)], check=True)
        subprocess.run(['codesign', '-f', '-s', '-', str(cls.fat)], check=True, capture_output=True)
        cls.unsigned = cls.tmp / 'unsigned.dylib'
        subprocess.run(['xcrun', 'clang', '-arch', 'x86_64', '-dynamiclib', '-Wl,-no_adhoc_codesign', str(src), '-o',
                        str(cls.unsigned)], check=True)
        cls.h = cls.tmp / 'h'
        subprocess.run(['xcrun', 'clang', '-O1', '-Wno-unused-function', str(HERE / 'standin_harness.c'), '-o', str(cls.h)],
                       check=True)
        subprocess.run(['codesign', '-f', '-s', '-', str(cls.h)], check=True, capture_output=True)
        cls.template = cls.tmp / 't.req7'
        cls.template.write_bytes(MAKE['template_bytes']())

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def root(self, name, files):
        r = self.tmp / name
        table = dict(SEED['stack_table']())
        for label, src in files.items():
            dest = r / table[label].lstrip('/')
            dest.parent.mkdir(parents=True, exist_ok=True)
            if isinstance(src, bytes):
                dest.write_bytes(src)
            else:
                shutil.copyfile(src, dest)
        return r

    def c_digest(self, root):
        out = self.tmp / 'desc.txt'
        r = subprocess.run([str(self.h), 'describe', 'x', str(out)], capture_output=True, text=True,
                           env={'PATH': '/usr/bin:/bin', 'HAO_REPLY_STACK_ROOT': str(root),
                                'HAO_DOWNGRADE_TEMPLATE': str(self.template)})
        self.assertEqual(r.returncode, 0, r.stderr)
        text = out.read_text()
        comps = {l.split()[1]: (l.split()[2], l.split()[3]) for l in text.splitlines() if l.startswith('component ')}
        return text.split('\nstack ')[1].split()[0], comps

    def test_c_and_python_agree(self):
        root = self.root('r1', {'mtlcompiler-3802': self.x86, 'plugin': self.fat, 'igil': self.unsigned,
                                'igil-runtime-split': b'bitcode' * 1000})
        py = SEED['stack'](root)
        digest, comps = self.c_digest(root)
        self.assertEqual(digest, py['digest'])
        for c in py['components']:
            self.assertEqual(comps[c['label']], (c['kind'], c['identity']), c['label'])
        kinds = {c['label']: c['kind'] for c in py['components']}
        self.assertEqual((kinds['mtlcompiler-3802'], kinds['plugin'], kinds['igil'], kinds['igil-runtime-split'],
                          kinds['icbe']), ('code', 'code', 'sha256', 'sha256', 'absent'))

    def test_code_identity_ignores_the_signature_size_only(self):
        a = SEED['code_ident'](self.x86.read_bytes())
        roomy = self.tmp / 'roomy.dylib'
        shutil.copyfile(self.x86, roomy)
        subprocess.run(['codesign', '-f', '-s', '-', '--signature-size', '30000', str(roomy)], check=True, capture_output=True)
        self.assertNotEqual(hashlib.sha256(roomy.read_bytes()).digest(), hashlib.sha256(self.x86.read_bytes()).digest())
        self.assertEqual(SEED['code_ident'](roomy.read_bytes()), a, 'a larger signature keeps the identity')
        data = bytearray(self.x86.read_bytes())
        i = data.index(b'hao\0')
        data[i] = ord('H')
        changed = self.tmp / 'changed.dylib'
        changed.write_bytes(bytes(data))
        subprocess.run(['codesign', '-f', '-s', '-', str(changed)], check=True, capture_output=True)
        self.assertNotEqual(SEED['code_ident'](changed.read_bytes()), a, 'a changed byte changes it')
        relinked = self.tmp / 'relinked.dylib'
        shutil.copyfile(self.x86, relinked)
        subprocess.run(['install_name_tool', '-id', '/other/name.dylib', str(relinked)], check=True, capture_output=True)
        subprocess.run(['codesign', '-f', '-s', '-', str(relinked)], check=True, capture_output=True)
        self.assertNotEqual(SEED['code_ident'](relinked.read_bytes()), a, 'a changed load command changes it')
        self.assertEqual(SEED['section_identity'](relinked), SEED['section_identity'](self.x86),
                         'relinking keeps the sections (the host runtime check)')

    def test_check_refuses_another_stack(self):
        root = self.root('r2', {'mtlcompiler-3802': self.x86, 'igil': self.fat})
        st = SEED['stack'](root)
        manifest = {'key': {'stack': st['digest']}, 'stack': st['components']}
        self.assertEqual(SEED['check'](manifest, root), [])
        other = self.root('r3', {'mtlcompiler-3802': self.x86, 'igil': self.unsigned})
        bad = SEED['check'](manifest, other)
        self.assertEqual(len(bad), 1)
        self.assertIn('igil', bad[0])
        gone = self.root('r4', {'mtlcompiler-3802': self.x86})
        self.assertIn('igil', SEED['check'](manifest, gone)[0])


class Manifest(unittest.TestCase):
    def test_stand_in_stamp_covers_every_source(self):
        srcs = MAKE['STANDIN_SOURCES']
        self.assertEqual(set(srcs), {'standin.c', 'replycache.c', 'replycache.h', 'options31001.inc', 'airpass.c', 'native.c',
                                     'fnptr.c', 'frontend27.c'})
        h = hashlib.sha256()
        for s in srcs:
            h.update((ADAPTER / 'src' / s).read_bytes())
        self.assertEqual(MAKE['standin_source_sha'](), h.hexdigest())
        self.assertIn('#include "replycache.c"', (ADAPTER / 'src' / 'standin.c').read_text())
        self.assertIn('#include "options31001.inc"', (ADAPTER / 'src' / 'standin.c').read_text())

    def test_stack_table_names_every_compiler_piece(self):
        labels = [l for l, _ in SEED['stack_table']()]
        self.assertEqual(len(labels), len(set(labels)))
        for want in ('mtlcompiler-3802', 'mtlcompiler-31001', 'gpucompiler-31001-llvm', 'gpucompiler-31001-llvm-helper',
                     'compat', 'plugin', 'igil', 'icbe', 'icbe-real', 'igil-runtime-split'):
            self.assertIn(want, labels)

    def test_switches_match_the_stand_in(self):
        src = (ADAPTER / 'src' / 'standin.c').read_text()
        self.assertIn('"reflection=%d stitch=%d binds=%d compat=%d layouts=%d fnptr=%d air=%d types=%d link=%d native=%d"', src)
        self.assertEqual(SEED['SWITCHES'], 'reflection=1 stitch=1 binds=1 compat=1 layouts=1 fnptr=1 air=1 types=0 link=0 '
                                           'native=1')
        # every getenv of a stand-in source that is not in the key is one that changes no reply
        names = set()
        for f in MAKE['STANDIN_SOURCES']:
            names |= set(re.findall(r'(?:getenv|env|env_is|set_env)\("(HAO_[A-Z0-9_]+)"', (ADAPTER / 'src' / f).read_text()))
        keyed = {'HAO_STANDIN_REFLECTION', 'HAO_STANDIN_STITCH', 'HAO_STANDIN_HELPER_BINDS', 'HAO_METAL_COMPAT',
                 'HAO_STANDIN_LAYOUTS', 'HAO_STANDIN_FNPTR', 'HAO_STANDIN_AIR', 'HAO_STANDIN_TYPES', 'HAO_STANDIN_LINK',
                 'HAO_STANDIN_NATIVE', 'HAO_STANDIN_FRONTEND27', 'HAO_STANDIN_FRONTEND27_BINDS'}
        paths = {'HAO_MTLCOMPILER_3802', 'HAO_MTLCOMPILER_31001', 'HAO_LLVM_HELPER_31001', 'HAO_GPUCOMPILER_32023',
                 'HAO_DOWNGRADE_TEMPLATE', 'HAO_STANDIN_ROUTE', 'HAO_STANDIN_RUNTIME', 'HAO_MTLCOMPILER_NATIVE'}
        neutral = {'HAO_STANDIN_LOG', 'HAO_STANDIN_DUMP', 'HAO_STANDIN_CAPTURE_DIR', 'HAO_FE_MODULE_CACHE',
                   'HAO_31001_CWD', 'HAO_STANDIN_IGIL'}
        test_build = {'HAO_REPLY_STACK', 'HAO_REPLY_STACK_ROOT', 'HAO_REPLY_OS', 'HAO_REPLY_APPLE', 'HAO_REPLY_CACHE',
                      'HAO_REPLY_SEED', 'HAO_REPLY_CACHE_DIR', 'HAO_REPLY_ROOT', 'HAO_REPLY_CACHE_MB', 'HAO_REPLY_FLAGS'}
        self.assertEqual(names - keyed - paths - neutral - test_build, set(), 'a switch the key does not name')
        moved = src.split('static int moved_inputs(void)', 1)[1].split('\n}', 1)[0]
        for name in paths - {'HAO_DOWNGRADE_TEMPLATE'}:
            self.assertIn(f'"{name}"', moved, f'{name} moves a compiler input: the installed build must turn the cache off')


class BuildIdentity(unittest.TestCase):
    """Each build's identities (inputs.json) are one record: the image's Metal27 (the cut's LC_UUID, the installed
    file's SHA-256), Apple's Metal and GPUCompiler 32023 in that build's cache. The seed's key names the record's, never
    the host's; any other combination is refused."""

    def test_every_build_record_is_its_own(self):
        recs = {b: SEED['build_record'](b) for b in MAKE['BUILDS']}
        self.assertEqual(set(recs), {'26B131', '26C62'})
        self.assertEqual((recs['26B131']['metal_uuid'][:8], recs['26B131']['cut_uuid'][:8]), ('48f171cd', '0a0f6749'))
        self.assertEqual((recs['26C62']['metal_uuid'][:8], recs['26C62']['cut_uuid'][:8]), ('12ad39ce', '0c728e18'))
        for b, r in recs.items():
            self.assertNotEqual(r['metal_uuid'], r['cut_uuid'], b)
            self.assertEqual(r['cache_images']['metal'], r['metal_uuid'], b)
            self.assertEqual(set(r['cache_images']), set(SEED['APPLE']), b)
        a, c = recs['26B131'], recs['26C62']
        for k in ('cache_uuid', 'metal_uuid', 'cut_uuid', 'installed_sha256', 'cut_sha256'):
            self.assertNotEqual(a[k], c[k], k)
        for n in SEED['APPLE']:
            self.assertNotEqual(a['cache_images'][n], c['cache_images'][n], n)
        self.assertEqual(tuple(SEED['apple_paths']()), SEED['APPLE'])

    def test_identity_refuses_an_image_that_is_not_the_builds(self):
        with tempfile.TemporaryDirectory() as t:
            with self.assertRaises(SystemExit) as e:
                SEED['identity']('26C62', t)
            self.assertIn('no Metal27', str(e.exception))
            m = Path(t) / SEED['METAL']
            m.parent.mkdir(parents=True)
            m.write_bytes(b'not the installed Metal27')
            with self.assertRaises(SystemExit) as e:
                SEED['identity']('26C62', t)
            self.assertIn("26C62's installed Metal27", str(e.exception))
            with self.assertRaises(SystemExit) as e:
                SEED['identity']('25A1', t)
            self.assertIn('no build 25A1', str(e.exception))

    def test_identity_refuses_another_builds_replay_engine(self):
        rec = SEED['build_record']('26B131')
        with tempfile.TemporaryDirectory() as t, self.assertRaises(SystemExit) as e:
            SEED['identity']('26C62', t, engine={'cache': rec['cache_uuid'], 'images': {}})
        self.assertIn('replay engine', str(e.exception))


SERVICE_PROFILE = Path('/System/Library/Sandbox/Profiles/com.apple.mtlcompilerservice.sb')


@unittest.skipUnless(have_clang() and SERVICE_PROFILE.exists(), "needs Xcode and macOS 27's MTLCompilerService profile")
class ServiceSandbox(unittest.TestCase):
    """The installed reply cache inside 27's own MTLCompilerService sandbox, entered as the service enters it (its
    user-dir suffix, _TMPDIR, the named profile): its folder is the service's temporary one, an entry is kept and read
    back; DARWIN_USER_CACHE_DIR is closed to the service."""

    def test_cache_lives_in_the_services_temporary_folder(self):
        with tempfile.TemporaryDirectory() as t:
            probe = Path(t) / 'sandbox_probe'
            subprocess.run(['xcrun', 'clang', '-O1', '-Wall', '-Wno-unused-function', '-DHAO_RC_SYSTEM',
                            str(HERE / 'sandbox_probe.c'), str(ADAPTER / 'src' / 'replycache.c'), '-o', str(probe)],
                           check=True)
            subprocess.run(['codesign', '-f', '-s', '-', str(probe)], check=True, capture_output=True)
            r = subprocess.run([str(probe), f'replycache-test-{os.getpid()}'], capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        lines = dict(l.split(' ', 1) for l in r.stdout.splitlines())
        self.assertEqual(lines['cache-dir-write'], 'denied')
        self.assertTrue(lines['root'].endswith('/com.apple.MTLCompilerService/org.hao.metal27/'), lines['root'])
        self.assertEqual((lines['store'], lines['lookup'], lines['remove']), ('ok', 'hit', 'ok'))


@unittest.skipUnless(os.environ.get('REPLYSEED_BUILD') and os.environ.get('REPLYSEED_VIEW'),
                     'REPLYSEED_BUILD names a replyseed.py build output, REPLYSEED_VIEW its image (pack tree)')
class HostReplay(unittest.TestCase):
    """WindowServer's request #30 (QuartzCore's generic fragment shader: 81.5 s on the HD 4000, 17-24 s on the host)
    served from the seed through the stand-in and the image's compiler stack under Rosetta."""

    def test_request_30_from_the_seed(self):
        out = Path(os.environ['REPLYSEED_BUILD'])
        m = json.loads((out / 'manifest.json').read_text())
        e = [e for e in m['entries'] if any(s['process'] == 'WindowServer' and s['seq'] == 30 for s in e['sources'])][0]
        caps = [p for p in (out / 'work/requests').glob('*.cap')
                if hashlib.sha256(SEED['read_cap'](p)['request']).hexdigest() == e['request_sha256']]
        seed = out / 'work/seed' / SEED['SEED_PATH']
        rt = Path(os.environ.get('REPLYSEED_HOSTRT') or out / 'work/hostrt')
        env = SEED['run_env'](rt, out / 'work/downgrade-template.req7', out / 'work/none', out / 'work/module-cache',
                              image=os.environ['REPLYSEED_VIEW'], os_build=m['key']['os'],
                              apple={n: u for n, u in m['key']['apple'].items() if m['key']['apple_how'][n] == 'given'})
        env.update(HAO_REPLY_CACHE='seed', HAO_REPLY_SEED=str(seed))
        r = subprocess.run([str(out / 'work/standin_harness'), 'replay', str(caps[0]), str(out / 'work/r30')], env=env,
                           capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stderr[-2000:])
        ms = float(r.stderr.split('[harness] compile ')[1].split()[0])
        self.assertLess(ms, 200)
        self.assertEqual((out / 'work/r30').read_bytes(), (seed / e['key']).read_bytes()[88:])


if __name__ == '__main__':
    unittest.main()
