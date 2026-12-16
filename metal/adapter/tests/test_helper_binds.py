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

# Fixtures (the review's): the helper reaches `coalesced` through a stored function pointer in __DATA,__data (a chained
# fixup, or a bind opcode with -no_fixup_chains), and helper_inline through __got.
# paths as installed: the stand-in tells OCLP's images by Versions/3802/ and Versions/31001/ in their path
OLD_LLVM, OLD_MTL = 'GPUCompiler.framework/Versions/3802/Libraries/libLLVM.dylib', 'MTLCompiler.framework/Versions/3802/MTLCompiler'
HELPER = 'GPUCompiler.framework/Versions/31001/Libraries/libLLVM_helper.dylib'
MTL31001, NEW_LLVM = 'MTLCompiler.framework/Versions/31001/MTLCompiler', 'new/libLLVM.dylib'
SOURCES = {
    # OCLP 3802's LLVM: defines both shared weak names for its own layout; 3802 links it, so it loads with 3802
    OLD_LLVM: r"""__attribute__((weak)) int coalesced(void) { return 3802; }
__attribute__((weak)) int helper_inline(void) { return 7; }""",
    OLD_MTL: r"""
int coalesced(void);
void *MTLCodeGenServiceCreate(void) { return (void *)(long)coalesced(); }""",
    # GPUCompiler 32023's LLVM: the definition the helper was linked against (as addNodeToList)
    NEW_LLVM: r'__attribute__((weak)) int coalesced(void) { return 32023; }',
    # the helper: links 32023's LLVM and has a weak definition of its own (as Function::getFunctionType)
    HELPER: r"""
int coalesced(void);
__attribute__((weak)) int helper_inline(void) { return 1; }
int (*volatile stored_function)(void) = coalesced;
int fixIr(void *data) __asm__("__Z5fixIrP6NSData");
int fixIr(void *data) { (void)data; return stored_function() * 10 + helper_inline(); }""",
    # 31001: answers every request with what fixIr computed
    # 31001: answers every request with what fixIr computed, from a thread and stack of its own (as its
    # split_stack_call runs the reply on an mmap'd stack) and before it returns
    MTL31001: r"""
#include <pthread.h>
#include <stddef.h>
int fixIr(void *data) __asm__("__Z5fixIrP6NSData");
void *MTLCodeGenServiceCreate(void) { return (void *)2; }
static void *work(void *cb) {
  int v = fixIr(0); ((void (^)(unsigned, const void *, size_t, const char *))cb)(0, &v, sizeof v, 0); return 0; }
void MTLCodeGenServiceBuildRequest(void *s, unsigned p, unsigned t, const void *d, size_t n,
                                   void (^cb)(unsigned, const void *, size_t, const char *)) {
  pthread_t th; pthread_create(&th, 0, work, (void *)cb); pthread_join(th, 0); }""",
}
LINKS = {OLD_MTL: [OLD_LLVM], HELPER: [NEW_LLVM], MTL31001: [HELPER]}
RIGHT, WRONG = 32023 * 10 + 1, 3802 * 10 + 7


def have_clang():
    return shutil.which('xcrun') and subprocess.run(['xcrun', '--find', 'clang'], capture_output=True).returncode == 0


def can_run_x86_64():
    return subprocess.run(['arch', '-x86_64', '/usr/bin/true'], capture_output=True).returncode == 0


class HelperBinds:
    ARCH, HELPER_LDFLAGS = [], []   # the variant: compiler arch flags, the helper's link flags

    @classmethod
    def setUpClass(cls):
        cls.tmp = Path(tempfile.mkdtemp()).resolve()   # /private/var: the path dyld reports
        for rel, src in SOURCES.items():   # in dependency order
            out = cls.tmp / rel
            out.parent.mkdir(parents=True, exist_ok=True)
            c = out.with_name(out.name + '.c')
            c.write_text(src)
            subprocess.run(['xcrun', 'clang', *cls.ARCH, '-dynamiclib', '-install_name', str(out), str(c), '-o', str(out),
                            *(str(cls.tmp / l) for l in LINKS.get(rel, [])),
                            *(cls.HELPER_LDFLAGS if rel == HELPER else [])], check=True)
            subprocess.run(['codesign', '-f', '-s', '-', str(out)], check=True, capture_output=True)
        cls.h = cls.tmp / 'standin_harness'
        subprocess.run(['xcrun', 'clang', *cls.ARCH, '-O1', '-Wall', '-Wno-unused-function', str(HERE / 'standin_harness.c'),
                        '-o', str(cls.h)], check=True)
        subprocess.run(['codesign', '-f', '-s', '-', str(cls.h)], check=True, capture_output=True)
        (cls.tmp / 'req').write_bytes(bytes(16))

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def send(self, first_3802=True, binds=True):
        out = self.tmp / 'reply'
        out.unlink(missing_ok=True)
        env = {**os.environ, 'HAO_MTLCOMPILER_3802': str(self.tmp / OLD_MTL),
               'HAO_MTLCOMPILER_31001': str(self.tmp / MTL31001), 'HAO_LLVM_HELPER_31001': str(self.tmp / HELPER),
               'HAO_GPUCOMPILER_32023': f'{self.tmp / "new"}/', 'HAO_METAL_COMPAT': '0'}
        if first_3802:
            env['HARNESS_3802'] = '1'
        if not binds:
            env['HAO_STANDIN_HELPER_BINDS'] = '0'
        r = subprocess.run([str(self.h), 'send', '15', str(self.tmp / 'req'), str(out)], capture_output=True,
                           text=True, env=env)
        self.assertEqual(r.returncode, 0, r.stderr)
        return struct.unpack('<i', out.read_bytes())[0], r.stderr

    def test_coalesced_imports_land_in_3802_without_the_fix(self):
        got, _ = self.send(binds=False)
        self.assertEqual(got, WRONG)

    def test_helper_pointers_bound_to_32023_and_its_own(self):
        got, err = self.send()
        self.assertEqual(got, RIGHT)        # coalesced from 32023's LLVM, helper_inline the helper's own
        self.assertIn('2 pointer(s) moved', err)
        self.assertIn('re-walk: 0 value(s) still in OCLP images', err)

    def test_rewalk_counts_what_is_left(self):
        # without 32023's LLVM in reach nothing can move coalesced: the re-walk must say so, not 0
        out = self.tmp / 'reply'
        env = {**os.environ, 'HAO_MTLCOMPILER_3802': str(self.tmp / OLD_MTL),
               'HAO_MTLCOMPILER_31001': str(self.tmp / MTL31001), 'HAO_LLVM_HELPER_31001': str(self.tmp / HELPER),
               'HAO_GPUCOMPILER_32023': f'{self.tmp / "nowhere"}/', 'HAO_METAL_COMPAT': '0', 'HARNESS_3802': '1'}
        r = subprocess.run([str(self.h), 'send', '15', str(self.tmp / 'req'), str(out)], capture_output=True,
                           text=True, env=env)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn('re-walk: 1 value(s) still in OCLP images', r.stderr)

    def test_nothing_to_move_when_3802_is_not_loaded(self):
        got, err = self.send(first_3802=False)
        self.assertEqual(got, RIGHT)
        self.assertIn('0 pointer(s) moved', err)

    def test_trigger_folder_dump(self):
        """The installed build's dump without an environment variable: a folder owned by TRIGGER_UID (root on the
        system; this user here), not writable by others unless sticky."""
        trig = self.tmp / 'trigger'
        h = self.tmp / 'harness-trigger'
        subprocess.run(['xcrun', 'clang', *self.ARCH, '-O1', '-Wall', '-Wno-unused-function', '-DHAO_STANDIN_INSTALLED',
                        f'-DTRIGGER="{trig}"', f'-DTRIGGER_UID={os.getuid()}', str(HERE / 'standin_harness.c'),
                        '-o', str(h)], check=True)
        subprocess.run(['codesign', '-f', '-s', '-', str(h)], check=True, capture_output=True)
        env = {**os.environ, 'HAO_MTLCOMPILER_3802': str(self.tmp / OLD_MTL),
               'HAO_MTLCOMPILER_31001': str(self.tmp / MTL31001), 'HAO_LLVM_HELPER_31001': str(self.tmp / HELPER),
               'HAO_GPUCOMPILER_32023': f'{self.tmp / "new"}/', 'HAO_METAL_COMPAT': '0', 'HARNESS_3802': '1'}
        env.pop('HAO_STANDIN_DUMP', None)
        def run(mode):
            shutil.rmtree(trig, ignore_errors=True)
            if mode is not None:
                trig.mkdir()
                os.chmod(trig, mode)
            r = subprocess.run([str(h), 'send', '15', str(self.tmp / 'req'), str(self.tmp / 'reply')],
                               capture_output=True, text=True, env=env)
            self.assertEqual(r.returncode, 0, r.stderr)
            self.assertEqual(r.stderr.count('[standin]'), 0)            # the installed build stays silent
            return sorted(p.name for p in trig.iterdir()) if trig.exists() else None
        names = run(0o755)
        self.assertTrue(any(n.endswith('-001.req15') for n in names), names)
        self.assertTrue(any(n.endswith('-001.reply') for n in names), names)
        log = next(trig.glob('harness-trigger-*.log')).read_text()
        self.assertIn('#1 start type=15', log)
        self.assertRegex(log, r'#1 31001 type=15 .* reply_on_caller_stack=0 status=0 .*call_ms=')
        self.assertIn('#1 delivered to 27', log)
        self.assertTrue(run(0o1777))                                   # sticky: allowed
        self.assertEqual(run(0o777), [])                               # writable by others, not sticky: off
        self.assertIsNone(run(None))                                   # no folder: off
        # present but closed to the process (a sandbox): the process's temporary folder gets the files (the one
        # MTLCompilerService may write), else the fallback folder
        fb = self.tmp / 'fallback'
        user_temp = Path(subprocess.run(['getconf', 'DARWIN_USER_TEMP_DIR'], capture_output=True, text=True,
                                        check=True).stdout.strip())
        for temp_first in (0, 1):
            shutil.rmtree(fb, ignore_errors=True); fb.mkdir()
            h2 = self.tmp / f'harness-fallback{temp_first}'
            subprocess.run(['xcrun', 'clang', *self.ARCH, '-O1', '-Wall', '-Wno-unused-function', '-DHAO_STANDIN_INSTALLED',
                            f'-DTRIGGER="{trig}"', f'-DTRIGGER_UID={os.getuid()}', f'-DDUMP_FALLBACK="{fb}"',
                            f'-DDUMP_USER_TEMP={temp_first}', str(HERE / 'standin_harness.c'), '-o', str(h2)], check=True)
            subprocess.run(['codesign', '-f', '-s', '-', str(h2)], check=True, capture_output=True)
            shutil.rmtree(trig, ignore_errors=True); trig.mkdir(); os.chmod(trig, 0o555)
            before = set(user_temp.glob(f'hao-metal27-{h2.name}-*'))
            try:
                r = subprocess.run([str(h2), 'send', '15', str(self.tmp / 'req'), str(self.tmp / 'reply')],
                                   capture_output=True, text=True, env=env)
                self.assertEqual(r.returncode, 0, r.stderr)
                self.assertEqual(list(trig.iterdir()), [])
                made = set(user_temp.glob(f'hao-metal27-{h2.name}-*')) - before
                names = sorted(p.name for p in (made if temp_first else fb.iterdir()))
                self.assertTrue(any(n.startswith(f'hao-metal27-{h2.name}-') and n.endswith('-001.req15') for n in names), names)
                self.assertTrue(any(n.endswith('.log') for n in names), names)
                if temp_first:
                    self.assertEqual(list(fb.iterdir()), [])
            finally:
                os.chmod(trig, 0o755)
                for p in set(user_temp.glob(f'hao-metal27-{h2.name}-*')) - before:
                    p.unlink()

    def test_reply_on_the_callers_thread_and_stack(self):
        _, err = self.send()
        self.assertIn('31001 replied on another thread', err)       # the fake compiler's own thread
        self.assertIn('[harness] reply thread=same stack=caller', err)


@unittest.skipUnless(have_clang(), 'needs Xcode')
class HelperBindsNative(HelperBinds, unittest.TestCase):
    pass


@unittest.skipUnless(have_clang() and can_run_x86_64(), 'needs Xcode and x86_64 (an Intel Mac or Rosetta)')
class HelperBindsChainedX86(HelperBinds, unittest.TestCase):
    ARCH, HELPER_LDFLAGS = ['-arch', 'x86_64'], ['-Wl,-fixup_chains']


@unittest.skipUnless(have_clang() and can_run_x86_64(), 'needs Xcode and x86_64 (an Intel Mac or Rosetta)')
class HelperBindsOpcodesX86(HelperBinds, unittest.TestCase):
    ARCH, HELPER_LDFLAGS = ['-arch', 'x86_64'], ['-Wl,-no_fixup_chains']


@unittest.skipUnless(os.environ.get('METAL_ADAPTER_HOSTRT') and os.environ.get('METAL_ADAPTER_BUNDLE'),
                     'set METAL_ADAPTER_HOSTRT (make.py host-runtime) and METAL_ADAPTER_BUNDLE')
class HostReplayCoreDisplay(unittest.TestCase):
    """The real compilers under Rosetta (host-replay.sh): WindowServer's first pipeline, CoreDisplay's GPUPass
    specialized; no pointer of the helper or of 32023's libraries may be left in an OCLP image."""
    def replay(self, name, *env):
        out = Path(tempfile.mkdtemp())
        try:
            r = subprocess.run([str(HERE.parent / 'host-replay.sh'), os.environ['METAL_ADAPTER_HOSTRT'],
                                os.environ['METAL_ADAPTER_BUNDLE'], str(out), name, 'fc-coredisplay',
                                'coredisplay.metallib', 'HAO_REFLECTION=1', *env], capture_output=True, text=True)
            return r.stdout, (out / name / 'log.txt').read_text(errors='replace')
        finally:
            shutil.rmtree(out, ignore_errors=True)

    def test_gpupass_compiles_with_every_pointer_in_32023(self):
        line, log = self.replay('fc-coredisplay')
        self.assertIn('status=COMPILE-OK', line)
        self.assertRegex(log, r'helper binds: 3 image\(s\) scanned .*, [1-9][0-9]* pointer\(s\) moved .*'
                              r're-walk: 0 value\(s\) still in OCLP images')
        self.assertNotRegex(log, r'LLVM pointer .*no 32023 definition')

    def test_reply_on_the_callers_stack(self):
        """31001's real split_stack_call: the request through the stand-in from the harness, reply checked."""
        hr = Path(os.environ['METAL_ADAPTER_HOSTRT'])
        b = Path(os.environ['METAL_ADAPTER_BUNDLE'])
        tmp = Path(tempfile.mkdtemp())
        try:
            h = tmp / 'harness'
            subprocess.run(['xcrun', 'clang', '-arch', 'x86_64', '-O1', '-Wno-unused-function',
                            str(HERE / 'standin_harness.c'), '-o', str(h)], check=True)
            subprocess.run(['codesign', '-f', '-s', '-', str(h)], check=True, capture_output=True)
            # a real type-15 request: the replay's own dump of fc-compute
            line, _ = self.replay_case('fc-compute', 'constants-27.metallib', tmp / 'dump')
            req = next((tmp / 'dump').rglob('*.req15'))
            env = {'HOME': os.environ['HOME'], 'PATH': '/usr/bin:/bin', 'DYLD_FRAMEWORK_PATH': str(b / 'fw'),
                   'DYLD_LIBRARY_PATH': str(hr / 'dl'), 'HARNESS_3802': '1',
                   'HAO_MTLCOMPILER_3802': str(hr / 'fw/MTLCompiler.framework/Versions/3802/MTLCompiler'),
                   'HAO_MTLCOMPILER_31001': str(hr / 'fw/MTLCompiler.framework/Versions/31001/MTLCompiler'),
                   'HAO_LLVM_HELPER_31001': str(hr / 'fw/GPUCompiler.framework/Versions/31001/Libraries/libLLVM_helper.dylib')}
            r = subprocess.run([str(h), 'send', '15', str(req), str(tmp / 'reply')], capture_output=True, text=True,
                               env=env, cwd=str(b))
            self.assertEqual(r.returncode, 0, r.stderr[-2000:])
            self.assertIn('[harness] reply thread=same stack=caller', r.stderr)
        finally:
            shutil.rmtree(tmp, ignore_errors=True)

    def replay_case(self, kernel, lib, keep):
        out = Path(tempfile.mkdtemp())
        try:
            r = subprocess.run([str(HERE.parent / 'host-replay.sh'), os.environ['METAL_ADAPTER_HOSTRT'],
                                os.environ['METAL_ADAPTER_BUNDLE'], str(out), 'case', kernel, lib],
                               capture_output=True, text=True)
            shutil.copytree(out / 'case' / 'dump', keep)
            return r.stdout, None
        finally:
            shutil.rmtree(out, ignore_errors=True)

    def test_gpupass_faults_without_the_binds(self):
        line, _ = self.replay('fc-coredisplay-off', 'HAO_STANDIN_HELPER_BINDS=0')
        self.assertIn('status=CRASH', line)

    def test_quartzcore_specialized_names(self):
        """QuartzCore's load_shader_function: every QuartzCore function with constants, specialized through a
        descriptor with a specializedName; 27's reply handler aborted on each before translate15."""
        out = Path(tempfile.mkdtemp())
        try:
            r = subprocess.run([str(HERE.parent / 'host-replay.sh'), os.environ['METAL_ADAPTER_HOSTRT'],
                                os.environ['METAL_ADAPTER_BUNDLE'], str(out), 'qc', 'fc-all', 'quartzcore.metallib',
                                'HAO_FC_SPECIALIZED=1'], capture_output=True, text=True)
            log = (out / 'qc' / 'log.txt').read_text(errors='replace')
        finally:
            shutil.rmtree(out, ignore_errors=True)
        self.assertRegex(r.stdout, r'status=COMPILE-OK .*specialized=[1-9][0-9]* failed=0')
        self.assertIn('type 15: specialized name ', log)

    def replay_line(self, kernel, lib, *env):
        out = Path(tempfile.mkdtemp())
        try:
            r = subprocess.run([str(HERE.parent / 'host-replay.sh'), os.environ['METAL_ADAPTER_HOSTRT'],
                                os.environ['METAL_ADAPTER_BUNDLE'], str(out), 'case', kernel, lib, *env],
                               capture_output=True, text=True)
            log = (out / 'case' / 'log.txt').read_text(errors='replace')
            req = next((out / 'case' / 'dump').glob('*.req14'), None)
            return r.stdout, log, req.read_bytes() if req else None
        finally:
            shutil.rmtree(out, ignore_errors=True)

    def test_a_stitchable_functions_reflection_is_answered(self):
        """-[_MTLFunctionInternal returnType] (CoreImage's kernel reflection): a type-10 request, which 27's Metal
        does not survive failing (Photo Booth); it is downgraded and answered by 3802."""
        line, log, _ = self.replay_line('stitch-reflect', 'stitch-27.metallib')
        self.assertIn('status=PASS', line)
        self.assertRegex(log, r'type=10 ')
        self.assertRegex(log, r'3802 reply status=0 ')

    def test_linked_functions(self):
        """A kernel whose pipeline links a function by name (MTLLinkedFunctions.privateFunctions, MPS): the stand-in
        links it into the stage's module (src/fnptr.c) and 3802 compiles it; without that (HAO_STANDIN_FNPTR=0) a failed
        pipeline, or 31001's own loader with HAO_STANDIN_LINK=1."""
        line, log, _ = self.replay_line('linked', 'linked-27.metallib')
        self.assertIn('status=COMPILE-OK', line)
        self.assertIn('fnptr: 1 linked function(s) (0 visible, 1 private)', log)
        line, log, _ = self.replay_line('linked', 'linked-27.metallib', 'HAO_STANDIN_FNPTR=0')
        self.assertIn('status=NO-PIPELINE', line)
        self.assertIn('unresolved visible function reference: custom_fn', line)
        self.assertNotIn('3802 reply', log)
        line, log, _ = self.replay_line('linked', 'linked-27.metallib', 'HAO_STANDIN_FNPTR=0', 'HAO_STANDIN_LINK=1')
        self.assertIn('status=COMPILE-OK', line)
        self.assertIn('1 linked function(s)', log)

    def test_function_pointers(self):
        """Function pointers (src/fnptr.c, src/fnptr.m): a kernel calling through a visible function table and one
        through taken addresses, and a fragment stage with a table; handles carry the request's indices, a table is a
        buffer of the driver's class holding them, the device answers function pointers YES (compiler 3802)."""
        line, log, _ = self.replay_line('fnptr', 'fnptr-27.metallib')
        self.assertIn('status=COMPILE-OK', line)
        self.assertIn('functionPointers=1 add_one=1 twice=2 neg=3 table=4,2,1,3,2', line)
        self.assertRegex(log, r'fnptr: 3 linked function\(s\) \(3 visible, 0 private\), 1 table call\(s\)')
        self.assertIn('3 visible function name(s) carried in the reply', log)
        line, log, _ = self.replay_line('fnptr-render', 'fnptr-27.metallib')
        self.assertIn('status=COMPILE-OK', line)
        self.assertIn('pipeline=MTLIGRenderPipelineState handle=1', line)

    def test_stitching_through_31001(self):
        """Function stitching (type 14): 27's per-module hash records dropped for 31001 (translate14); a stitched
        function, and CoreImage's form (a kernel graph with an early return) through to its compute pipeline."""
        for kernel in ('stitch', 'stitch-kernel'):
            with self.subTest(kernel):
                line, log, req = self.replay_line(kernel, 'stitch-27.metallib')
                self.assertIn('status=COMPILE-OK', line)
                self.assertRegex(log, r'type 14: [1-9] module\(s\), [1-9] hash record\(s\) dropped')
                self.assertIn(b'sahb', req)   # 27's own request carries them

    def test_stitching_aborts_without_the_translation(self):
        line, _, _ = self.replay_line('stitch', 'stitch-27.metallib', 'HAO_STANDIN_STITCH=1')
        self.assertIn('status=CRASH', line)


if __name__ == '__main__':
    unittest.main()
