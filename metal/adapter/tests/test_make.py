"""metal-adapter: the bundle builder's inputs, the downgrade template, add_reexport and run.sh, without Apple binaries.
python3.14 -I -B -m unittest discover -s src/metal/adapter/tests

Needs Xcode (clang, otool) for the add_reexport test; it skips otherwise."""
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
TOOL = HERE.parent
MAKE = runpy.run_path(str(TOOL / 'make.py'))
ADD_REEXPORT = runpy.run_path(str(TOOL / 'src' / 'add_reexport.py'))


def have(tool):
    return shutil.which('xcrun') and subprocess.run(['xcrun', '--find', tool], capture_output=True).returncode == 0


class Inputs(unittest.TestCase):
    def test_every_input_is_pinned(self):
        i = json.loads((TOOL / 'inputs.json').read_text())
        files = i['x86_64_cache']['files']
        self.assertEqual(sorted(files), ['dyld_shared_cache_x86_64'] + [f'dyld_shared_cache_x86_64.0{k}' for k in range(1, 7)]
                         + ['dyld_shared_cache_x86_64.map'])
        for d in list(files.values()) + list(i['cache_dylib']['files'].values()) + [i['metal27']['cut_sha256'],
                                                                                     i['downgrade_template']['captured_sha256']]:
            self.assertRegex(d, r'^[0-9a-f]{64}$')
        self.assertRegex(i['cache_dylib']['commit'], r'^[0-9a-f]{40}$')

    def test_every_build_is_pinned(self):
        builds = MAKE['BUILDS']
        self.assertEqual(sorted(builds), ['26B131', '26C62'])
        uuids = [b['x86_64_cache']['uuid'] for b in builds.values()]
        self.assertEqual(len(set(uuids)), len(uuids))
        for name, b in builds.items():
            with self.subTest(build=name):
                self.assertEqual(sorted(b['x86_64_cache']['files']), sorted(MAKE['INPUTS']['x86_64_cache']['files']))
                self.assertRegex(b['x86_64_cache']['uuid'], r'^[0-9a-f]{32}$')
                for d in list(b['x86_64_cache']['files'].values()) + [b['metal27']['cut_sha256'],
                                                                     *b['metal27']['installed'].values()]:
                    self.assertRegex(d, r'^[0-9a-f]{64}$')
                self.assertRegex(b['metal27']['cut_uuid'], r'^[0-9A-F]{8}(-[0-9A-F]{4}){3}-[0-9A-F]{12}$')
                self.assertEqual(sorted(b['metal27']['installed']), sorted(MAKE['INPUTS']['metal27']['installed']))
        self.assertEqual(MAKE['metal27_uuids'](), [b['metal27']['cut_uuid'] for b in builds.values()])

    def test_build_by_cache_uuid(self):
        with tempfile.TemporaryDirectory() as t:
            for name, b in MAKE['BUILDS'].items():
                Path(t, 'dyld_shared_cache_x86_64').write_bytes(b'dyld_v1  x86_64\0'.ljust(0x58, b'\0')
                                                               + bytes.fromhex(b['x86_64_cache']['uuid']))
                self.assertEqual(MAKE['build_of'](t), name)
            Path(t, 'dyld_shared_cache_x86_64').write_bytes(b'dyld_v1  x86_64\0'.ljust(0x68, b'\0'))
            with self.assertRaises(SystemExit) as e:
                MAKE['build_of'](t)
            self.assertIn('none of the pinned builds', str(e.exception))

    def test_driver_abi_pins(self):
        d = MAKE['INPUTS']['driver_abi']
        matches = [x['match'] for x in d['importers']]
        self.assertEqual(len(set(matches)), len(matches))
        self.assertIn('/AppleIntelHD4000GraphicsMTLDriver.bundle/', matches)
        for x in d['importers']:
            self.assertIn(x['donor'], d['donors'])
            self.assertTrue(x['files'])
            for f, digest in x['files'].items():
                self.assertRegex(digest, r'^[0-9a-f]{64}$')
                self.assertIn(x['match'].strip('/'), f)
        self.assertEqual(d['donors']['306.3.5']['sha256'], MAKE['INPUTS']['metalold']['sha256'])

    def test_ivars_inc_names_every_importer(self):
        text = (TOOL / 'src/ivars.inc').read_text()
        importers = re.findall(r'^IMPORTER\((\d+), "([^"]+)", "([^"]+)", "([^"]+)"\)$', text, re.M)
        self.assertEqual([m for _, m, _, _ in importers], [x['match'] for x in MAKE['INPUTS']['driver_abi']['importers']])
        self.assertEqual([d for *_, d in importers], [x['donor'] for x in MAKE['INPUTS']['driver_abi']['importers']])
        masks = [int(m, 16) for m in re.findall(r'^(?:IVAR\(.*|SUPER\(.*), (0x[0-9a-f]+)\)$', text, re.M)]
        self.assertTrue(masks)
        self.assertTrue(all(0 < m < 1 << len(importers) for m in masks))
        ivars = re.findall(r'^IVAR\((\d+), (\w+), (\w+), "_OBJC_IVAR_\$_(\w+)\.(\w+)", 0x[0-9a-f]+\)$', text, re.M)
        self.assertEqual([int(i) for i, *_ in ivars], list(range(len(ivars))))
        self.assertTrue(all(c == c2 and v == v2 for _, c, v, c2, v2 in ivars))

    def test_missing_cache_is_refused(self):
        with tempfile.TemporaryDirectory() as t, self.assertRaises(SystemExit) as e:
            MAKE['check_inputs'](t)
        self.assertIn('input missing', str(e.exception))

    def test_wrong_cache_file_is_refused(self):
        with tempfile.TemporaryDirectory() as t:
            for n in json.loads((TOOL / 'inputs.json').read_text())['x86_64_cache']['files']:
                Path(t, n).write_bytes(b'not a cache')
            Path(t, 'dyld_shared_cache_x86_64').write_bytes(b'dyld_v1  x86_64\0'.ljust(0x58, b'\0')
                                                           + bytes.fromhex(MAKE['INPUTS']['x86_64_cache']['uuid']))
            with self.assertRaises(SystemExit) as e:
                MAKE['check_inputs'](t)
            self.assertIn('expected', str(e.exception))


class Template(unittest.TestCase):
    """The type-7 template the bundle gets: 13.2.1 framing, name add1, an 8-byte placeholder module."""
    def test_layout(self):
        t = MAKE['template_bytes']()
        w = struct.unpack_from('<62I', t)
        no, nl, mo, ms = w[22:26]
        self.assertEqual(w[2], 0xd8)                              # header size
        self.assertEqual(t[no:no + nl], b'add1\0')
        self.assertEqual(mo, (no + nl + 7) & ~7)                  # module right after the name, 8-aligned
        self.assertEqual((mo, ms, len(t)), (0xf0, 8, 0xf8))
        self.assertEqual(w[55], 0xeda)                            # target LLVM 3802
        # words that the stand-in shifts with the module end: none may equal anything else in the header
        ends = [k for k in range(w[2] // 4) if w[k] == mo + ms and not 22 <= k <= 25]
        self.assertEqual(ends, [26, 29, 33, 41, 52])


class AddReexport(unittest.TestCase):
    @unittest.skipUnless(have('clang') and have('otool'), 'needs Xcode')
    def test_appends_reexport(self):
        with tempfile.TemporaryDirectory() as t:
            src, lib, out = Path(t, 'a.c'), Path(t, 'liba.dylib'), Path(t, 'liba2.dylib')
            src.write_text('int a(void) { return 1; }\n')
            subprocess.run(['xcrun', 'clang', '-arch', 'x86_64', '-dynamiclib', '-Wl,-headerpad,0x200', str(src),
                            '-o', str(lib)], check=True, capture_output=True)
            if b'\x1d\x00\x00\x00' in lib.read_bytes()[:4096] and \
                    'LC_CODE_SIGNATURE' in subprocess.run(['xcrun', 'otool', '-l', str(lib)], capture_output=True, text=True).stdout:
                subprocess.run(['codesign', '--remove-signature', str(lib)], check=True)
            ADD_REEXPORT['main'](str(lib), str(out), '@loader_path/libHaoMetalShim.dylib')
            l = subprocess.run(['xcrun', 'otool', '-l', str(out)], capture_output=True, text=True, check=True).stdout
            self.assertIn('LC_REEXPORT_DYLIB', l)
            self.assertIn('@loader_path/libHaoMetalShim.dylib', l)
            # a signed input is refused
            subprocess.run(['codesign', '-f', '-s', '-', str(out)], check=True, capture_output=True)
            with self.assertRaises(SystemExit):
                ADD_REEXPORT['main'](str(out), str(Path(t, 'x')), '@loader_path/y.dylib')

    def test_installed_name_fits_the_cuts_header_room(self):
        # both pinned cuts have 112 bytes after their load commands (cache-dylib's report, header_room): the command
        # naming the installed shim and codesign's LC_CODE_SIGNATURE (16) must fit
        body = 24 + len(MAKE['SHIM_INSTALLED']) + 1
        self.assertLessEqual(body + -body % 8 + 16, 112)


class CheckRecord(unittest.TestCase):
    def test_disassembly_is_counted_not_kept(self):
        checked = json.dumps({'rip_operands': 3, 'decoding_artifacts': ['7ff8:  ljmpl *0x4(%rip)', '7ff9:  lcalll'],
                              'errors': []}, indent=2)
        record = json.loads(MAKE['check_record'](checked))
        self.assertEqual(record, {'rip_operands': 3, 'decoding_artifacts': 2, 'errors': []})
        self.assertNotIn('%rip', MAKE['check_record'](checked))


class Runner(unittest.TestCase):
    @unittest.skipUnless(Path('/bin/zsh').exists(), 'needs zsh')
    def test_run_sh_parses(self):
        subprocess.run(['/bin/zsh', '-n', str(TOOL / 'run.sh')], check=True)

    def test_manifest_covers_every_built_file(self):
        self.assertTrue(set(MAKE['SIGNED']) <= set(MAKE['MANIFEST']))
        self.assertIn('fw/Metal.framework/Versions/A/Metal', MAKE['MANIFEST'])
        self.assertIn('run.sh', MAKE['MANIFEST'])


if __name__ == '__main__':
    unittest.main()


def can_run_x86_64():
    return subprocess.run(['arch', '-x86_64', '/usr/bin/true'], capture_output=True).returncode == 0


OPENER = r'''
#include <dlfcn.h>
#include <stdio.h>
#include <sys/stat.h>
int main(int argc, char **argv) {
  struct stat st; char b[16] = {0};
  FILE *f = fopen(argv[1], "r"); if (f) { fread(b, 1, sizeof b - 1, f); fclose(f); }
  printf("stat=%d read=%s dlopen=%s\n", stat(argv[1], &st), b, dlopen(argv[2], RTLD_NOW) ? "ok" : "failed");
  return 0;
}
'''


class HostRuntime(unittest.TestCase):
    """make.py host-runtime: root/ holds the compilers' frameworks, and the replay interposer (metal/shaders/src/
    interpose.c) maps any /System path to root/'s copy: the files 3802's frontend and libGPUCompiler open by System
    path (precompiled headers, libGPUCompilerImplLazy.dylib)."""

    def setUp(self):
        if not have('clang'):
            self.skipTest('needs Xcode: host-runtime builds the interposer')
        self.tmp = Path(tempfile.mkdtemp())
        self.addCleanup(shutil.rmtree, self.tmp, True)
        rt = self.tmp / 'rt'
        self.pch = 'Versions/3802/Libraries/lib/clang/802.6/include/metal/metal_stdlib.1_2.fast-relaxed-math-64.pch'
        for d in ('fw/MTLCompiler.framework/Versions/3802', 'dl', 'bundles', 'bin',
                  'root/System/Library/Extensions/X.bundle/Contents/Resources'):
            (rt / d).mkdir(parents=True)
        (rt / 'fw/GPUCompiler.framework' / self.pch).parent.mkdir(parents=True)
        (rt / 'fw/GPUCompiler.framework' / self.pch).write_text('pch')
        self.out = MAKE['host_runtime'](self.tmp / 'hostrt', rt)

    def test_root_links_the_compiler_frameworks(self):
        pf = self.out / 'root/System/Library/PrivateFrameworks'
        for fw in ('GPUCompiler.framework', 'MTLCompiler.framework'):
            self.assertTrue((pf / fw).is_symlink())
            self.assertEqual((pf / fw).resolve(), (self.out / 'fw' / fw).resolve())
        self.assertEqual((pf / 'GPUCompiler.framework' / self.pch).read_text(), 'pch')

    def pack(self):
        tree = self.tmp / 'pk/gpu-hd4000-metal27'
        for src, _ in MAKE['PACK_COMPILE_FILES']:
            (tree / src).parent.mkdir(parents=True, exist_ok=True)
            (tree / src).write_text(Path(src).name)
        return tree

    def test_pack_puts_the_compile_path_files_where_the_runtime_reads_them(self):
        tree = self.pack()
        rt = self.tmp / 'rt'
        (rt / 'dl/iCBE.dylib').write_text('runtime own iCBE')
        out = MAKE['host_runtime'](self.tmp / 'hostrt-pack', rt, pack=tree.parent)
        dl, res = out / 'dl', out / 'root/System/Library/Extensions/AppleIntelGraphicsShared.bundle/Contents/Resources'
        self.assertEqual((dl / 'iCBE.dylib').read_text(), 'iCBE.dylib')            # argbuf's wrapper, from the pack
        self.assertEqual((dl / 'iCBE-real.dylib').read_text(), 'iCBE-real.dylib')  # the repaired iCBE beside it
        self.assertEqual((dl / 'libhaoMetalCompilerCompat.dylib').read_text(), 'libhaoMetalCompilerCompat.dylib')
        self.assertEqual((dl / 'libIGIL-Metal.dylib').read_text(), 'libIGIL-Metal.dylib')
        self.assertEqual((res / 'runtime.igil64.split').read_text(), 'runtime.igil64.split')
        record = (out / 'pack.txt').read_text().splitlines()
        self.assertEqual(record[0], f'pack {tree.resolve()}')
        self.assertEqual(len(record), 1 + len(MAKE['PACK_COMPILE_FILES']))

    def test_dylib_renamed_in_its_own_load_command(self):
        cc = ['xcrun', 'clang', '-arch', 'x86_64', '-mmacosx-version-min=13.0', '-dynamiclib']
        (self.tmp / 'a.c').write_text('int a(void) { return 1; }\n')
        (self.tmp / 'b.c').write_text('int a(void); int b(void) { return a(); }\n')
        old = '/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/3802/Libraries/libA.dylib'
        subprocess.run(cc + ['-install_name', old, str(self.tmp / 'a.c'), '-o', str(self.tmp / 'liba.dylib')], check=True)
        subprocess.run(cc + [str(self.tmp / 'b.c'), str(self.tmp / 'liba.dylib'), '-o', str(self.tmp / 'libb.dylib')],
                       check=True)
        new = '@loader_path/../fw/GPUCompiler.framework/Versions/3802/Libraries/libA.dylib'
        MAKE['change_dylib_in_place'](self.tmp / 'libb.dylib', old, new)
        deps = subprocess.run(['otool', '-L', str(self.tmp / 'libb.dylib')], capture_output=True, text=True).stdout
        self.assertIn(new + ' (', deps)
        self.assertNotIn(old, deps)
        with self.assertRaises(SystemExit):   # longer than the name it replaces
            MAKE['change_dylib_in_place'](self.tmp / 'libb.dylib', new, new + 'x' * 64)

    def test_pack_missing_a_file_is_refused(self):
        tree = self.pack()
        (tree / MAKE['PACK_COMPILE_FILES'][1][0]).unlink()
        with self.assertRaises(SystemExit):
            MAKE['host_runtime'](self.tmp / 'hostrt-bad', self.tmp / 'rt', pack=tree)
        self.assertFalse((self.tmp / 'hostrt-bad').exists())

    @unittest.skipUnless(have('clang') and can_run_x86_64(), 'needs Xcode and x86_64 (an Intel Mac or Rosetta)')
    def test_interposer_serves_system_paths_from_root(self):
        cc = ['xcrun', 'clang', '-arch', 'x86_64', '-mmacosx-version-min=13.0', '-O1']
        ip, opener, lib = self.out / 'bin/ip.dylib', self.tmp / 'opener', self.tmp / 'libLazy.dylib'   # host-runtime's
        (self.tmp / 'opener.c').write_text(OPENER)
        subprocess.run(cc + [str(self.tmp / 'opener.c'), '-o', str(opener)], check=True, capture_output=True)
        (self.tmp / 'lazy.c').write_text('int lazy(void) { return 1; }\n')
        subprocess.run(cc + ['-dynamiclib', str(self.tmp / 'lazy.c'), '-o', str(lib)], check=True, capture_output=True)
        libs = self.out / 'fw/GPUCompiler.framework/Versions/3802/Libraries'
        shutil.copy(lib, libs / 'libGPUCompilerImplLazy.dylib')
        for p in (opener, libs / 'libGPUCompilerImplLazy.dylib'):
            subprocess.run(['codesign', '-f', '-s', '-', str(p)], check=True, capture_output=True)
        gpu = '/System/Library/PrivateFrameworks/GPUCompiler.framework/'
        args = [str(opener), gpu + self.pch, gpu + 'Versions/3802/Libraries/libGPUCompilerImplLazy.dylib']
        bare = subprocess.run(args, capture_output=True, text=True)
        self.assertEqual(bare.stdout.strip(), 'stat=-1 read= dlopen=failed')
        mapped = subprocess.run(['/usr/bin/env', f'DYLD_INSERT_LIBRARIES={ip}', f'RP_ROOT={self.out / "root"}', *args],
                                capture_output=True, text=True)
        self.assertEqual(mapped.stdout.strip(), 'stat=0 read=pch dlopen=ok', mapped.stderr)
