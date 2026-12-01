"""metal-adapter: the stand-in binds OCLP's 31001 libLLVM_helper's imports to 32023's own LLVM (helper_binds).
The helper imports some of 32023 libLLVM's weak definitions by weak-definition coalescing, and OCLP's 3802 libLLVM,
loaded first, defines the same names: without the rebinding the helper runs 3802's code on 32023's module (laptop:
WindowServer's first pipeline). Native fakes stand in for 3802, its LLVM, 32023's LLVM, the helper and 31001; a
request goes through the stand-in's own routing (standin_harness send). Needs Xcode (clang).
python3.14 -I -B -m unittest discover -s src/metal/adapter/tests -k helper"""
import os
from pathlib import Path
import shutil
import struct
import subprocess
import tempfile
import unittest

HERE = Path(__file__).resolve().parent

SOURCES = {
    # OCLP 3802's LLVM: defines the shared weak name for its own layout; 3802 links it, so it loads with 3802
    'old/libLLVM.dylib': r'__attribute__((weak)) int coalesced(void) { return 3802; }',
    'old/MTLCompiler': r'''
int coalesced(void);
void *MTLCodeGenServiceCreate(void) { return (void *)(long)coalesced(); }''',
    # GPUCompiler 32023's LLVM: the definition the helper was linked against
    'new/libLLVM.dylib': r'__attribute__((weak)) int coalesced(void) { return 32023; }',
    # the helper: links 32023's LLVM, has weak definitions of its own (as the real one: inline LLVM functions)
    'helper/libLLVM_helper.dylib': r'''
int coalesced(void);
__attribute__((weak)) int helper_inline(void) { return 1; }
int fixIr(void *data) __asm__("__Z5fixIrP6NSData");
int fixIr(void *data) { (void)data; return coalesced() * helper_inline(); }''',
    # 31001: answers every request with what fixIr computed
    'c31001/MTLCompiler': r'''
#include <stddef.h>
int fixIr(void *data) __asm__("__Z5fixIrP6NSData");
void *MTLCodeGenServiceCreate(void) { return (void *)2; }
void MTLCodeGenServiceBuildRequest(void *s, unsigned p, unsigned t, const void *d, size_t n,
                                   void (^cb)(unsigned, const void *, size_t, const char *)) {
  int v = fixIr(0); cb(0, &v, sizeof v, 0); }''',
}
LINKS = {'old/MTLCompiler': ['old/libLLVM.dylib'], 'helper/libLLVM_helper.dylib': ['new/libLLVM.dylib'],
         'c31001/MTLCompiler': ['helper/libLLVM_helper.dylib']}


def have_clang():
    return shutil.which('xcrun') and subprocess.run(['xcrun', '--find', 'clang'], capture_output=True).returncode == 0


@unittest.skipUnless(have_clang(), 'needs Xcode')
class HelperBinds(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = Path(tempfile.mkdtemp()).resolve()   # /private/var: the path dyld reports
        for rel, src in SOURCES.items():   # in dependency order
            out = cls.tmp / rel
            out.parent.mkdir(parents=True, exist_ok=True)
            c = out.with_name(out.name + '.c')
            c.write_text(src)
            subprocess.run(['xcrun', 'clang', '-dynamiclib', '-install_name', str(out), str(c), '-o', str(out),
                            *(str(cls.tmp / l) for l in LINKS.get(rel, []))], check=True)
        cls.h = cls.tmp / 'standin_harness'
        subprocess.run(['xcrun', 'clang', '-O1', '-Wall', '-Wno-unused-function', str(HERE / 'standin_harness.c'),
                        '-o', str(cls.h)], check=True)
        subprocess.run(['codesign', '-f', '-s', '-', str(cls.h)], check=True, capture_output=True)
        (cls.tmp / 'req').write_bytes(bytes(16))

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def send(self, new_dir, first_3802=True):
        out = self.tmp / 'reply'
        out.unlink(missing_ok=True)
        env = {**os.environ, 'HAO_MTLCOMPILER_3802': str(self.tmp / 'old/MTLCompiler'),
               'HAO_MTLCOMPILER_31001': str(self.tmp / 'c31001/MTLCompiler'),
               'HAO_LLVM_HELPER_31001': str(self.tmp / 'helper/libLLVM_helper.dylib'),
               'HAO_GPUCOMPILER_32023': f'{new_dir}/', 'HAO_METAL_COMPAT': '0'}
        if first_3802:
            env['HARNESS_3802'] = '1'
        r = subprocess.run([str(self.h), 'send', '15', str(self.tmp / 'req'), str(out)], capture_output=True,
                           text=True, env=env)
        self.assertEqual(r.returncode, 0, r.stderr)
        return struct.unpack('<i', out.read_bytes())[0], r.stderr

    def test_coalesced_import_lands_in_3802_without_the_fix(self):
        # the fix looks for 32023's libraries in an empty folder: the helper keeps the coalesced binding
        (self.tmp / 'empty').mkdir(exist_ok=True)
        got, _ = self.send(self.tmp / 'empty')
        self.assertEqual(got, 3802)

    def test_helper_import_bound_to_32023(self):
        got, err = self.send(self.tmp / 'new')
        self.assertEqual(got, 32023)
        self.assertIn('helper binds: 1 import(s) moved', err)

    def test_nothing_to_move_when_3802_is_not_loaded(self):
        got, err = self.send(self.tmp / 'new', first_3802=False)
        self.assertEqual(got, 32023)
        self.assertIn('helper binds: 0 import(s) moved', err)


if __name__ == '__main__':
    unittest.main()
