"""metal-adapter: the installed builds of the shim and the stand-in (make.py installed; patches/golden-gate-metal27).
python3.14 -I -B -m unittest discover -s src/metal/adapter/tests

On the installed system every process that loads Metal loads the shim, and every Metal compile goes through the
stand-in, WindowServer included. So the installed builds must print nothing unless asked, must never end a process
the shim does not recognize, and the stand-in must carry its own template.

Without Apple binaries (Xcode needed): the installed stand-in built natively (silent, template built in and equal to
make.py's), and the installed shim built against an empty layout table and loaded into an x86_64 process under
Rosetta whose Metal is the host's own (not Metal27): the installed build refuses quietly and the process goes on;
the test-bundle build ends it with 70, as before.

With METAL_ADAPTER_INSTALLED=OUT (a `make.py installed OUT` result; needs Rosetta): the build record matches the
files; a probe that loads OUT's Metal27 (DYLD_FRAMEWORK_PATH) keeps 27's XPC compiler (no switch) with nothing on
stderr, gets the in-process switch only with HAO_METAL27_INTERNAL=1, and the shim's log with HAO_SHIM_LOG=1. With METAL_ADAPTER_BUNDLE too,
OUT's Metal is the bundle's file byte for byte."""
import json
import os
from pathlib import Path
import platform
import runpy
import shutil
import subprocess
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
TOOL = HERE.parent
MAKE = runpy.run_path(str(TOOL / 'make.py'))
CC = ['xcrun', 'clang', '-arch', 'x86_64', '-mmacosx-version-min=27.0', '-O1', '-Wall']


def have_clang():
    return shutil.which('xcrun') and subprocess.run(['xcrun', '--find', 'clang'], capture_output=True).returncode == 0


def rosetta():
    return platform.machine() == 'x86_64' or subprocess.run(['/usr/bin/arch', '-x86_64', '/usr/bin/true'],
                                                             capture_output=True).returncode == 0


def sign(*files):
    for f in files:
        subprocess.run(['codesign', '-f', '-s', '-', str(f)], check=True, capture_output=True)


PROBE = r'''
#include <stdio.h>
#include <stdlib.h>
#include <dlfcn.h>
int main(void) {
  void *m = dlopen("/System/Library/Frameworks/Metal.framework/Versions/A/Metal", RTLD_NOW);
  const char *e = getenv("MTL_MONOLITHIC_COMPILER");
  printf("{\"metal\": %s, \"monolithic\": %s%s%s}\n", m ? "true" : "false", e ? "\"" : "", e ? e : "null", e ? "\"" : "");
  return 0;
}
'''


@unittest.skipUnless(have_clang(), 'needs Xcode')
class InstalledStandin(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = Path(tempfile.mkdtemp())
        MAKE['template_inc'](cls.tmp / 'template.inc')
        cls.h = cls.tmp / 'harness-installed'
        subprocess.run(['xcrun', 'clang', '-O1', '-Wall', '-Wno-unused-function', '-DHAO_STANDIN_INSTALLED',
                        f'-DHAO_TEMPLATE_INC="{cls.tmp / "template.inc"}"', str(HERE / 'standin_harness.c'),
                        '-o', str(cls.h)], check=True)
        sign(cls.h)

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

    def test_template_is_built_in(self):
        rc, t, err = self.run_h('template', self.tmp / 'template.inc')
        self.assertEqual(rc, 0, err)
        self.assertEqual(t, MAKE['template_bytes']())

    def test_silent_unless_asked(self):
        o = b'-std=metal4.1 -fmetal-math-mode=fast\0'
        req = self.tmp / 'r.req13'
        req.write_bytes(len(b'x').to_bytes(8, 'little') + len(o).to_bytes(8, 'little') + b'x' + bytes(7) + o)
        rc, s, err = self.run_h('req13', req, env={'HAO_STANDIN_LOG': ''})
        self.assertEqual((rc, err), (0, ''))
        self.assertIn(b'-std=metal3.0', s)
        rc, s, err = self.run_h('req13', req, env={'HAO_STANDIN_LOG': '1'})
        self.assertEqual(rc, 0)
        self.assertIn("[standin] #0 option -std=metal4.1 -> '-std=metal3.0'", err)

    def test_module_cache_stays_the_clients(self):
        """27's Metal hands MTLCompilerService a sandbox token for the client's module cache folder; the installed
        stand-in leaves -fmodules-cache-path as 27 sent it (its own folders are closed to the service but one)."""
        o = b'-fmodules-cache-path="/var/folders/xx/C/com.apple.AvatarUI//com.apple.metalfe" -O2\0'
        req = self.tmp / 'm.req13'
        req.write_bytes(len(b'x').to_bytes(8, 'little') + len(o).to_bytes(8, 'little') + b'x' + bytes(7) + o)
        rc, s, err = self.run_h('req13', req, env={'HAO_STANDIN_LOG': '', 'HAO_FE_MODULE_CACHE': ''})
        self.assertEqual((rc, err), (0, ''))
        self.assertEqual(s, req.read_bytes())


@unittest.skipUnless(have_clang() and rosetta(), 'needs Xcode and Rosetta')
class InstalledShimForeignMetal(unittest.TestCase):
    """The shim in a process whose Metal is not Metal27 (the host's own): installed build quiet, test build exit 70."""
    @classmethod
    def setUpClass(cls):
        cls.tmp = Path(tempfile.mkdtemp())
        (cls.tmp / 'layouts.inc').write_text('')     # no layouts: nothing of Apple's needed to build
        for name, flags in (('installed', ['-DHAO_METAL27_INSTALLED']), ('bundle', [])):
            subprocess.run(CC + ['-Wno-gnu-empty-initializer', '-Wno-zero-length-array', '-dynamiclib',
                                 '-install_name', f'@loader_path/shim-{name}.dylib',
                                 '-DMETAL27_UUID="00000000-0000-0000-0000-000000000000"', *flags,
                                 f'-I{cls.tmp}', f'-I{TOOL / "src"}', *(str(TOOL / 'src' / n) for n in MAKE['SHIM_SOURCES']),
                                 '-o', str(cls.tmp / f'shim-{name}.dylib'), '-lobjc', '-framework', 'CoreFoundation'],
                           check=True, capture_output=True)
        (cls.tmp / 'probe.c').write_text(PROBE)
        subprocess.run(CC + [str(cls.tmp / 'probe.c'), '-o', str(cls.tmp / 'probe')], check=True)
        sign(cls.tmp / 'shim-installed.dylib', cls.tmp / 'shim-bundle.dylib', cls.tmp / 'probe')

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def probe(self, name, **env):
        return subprocess.run(['/usr/bin/env', f'DYLD_INSERT_LIBRARIES={self.tmp / f"shim-{name}.dylib"}',
                               *[f'{k}={v}' for k, v in env.items()], str(self.tmp / 'probe')],
                              capture_output=True, text=True, timeout=120)

    def test_installed_build_refuses_quietly(self):
        r = self.probe('installed')
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(r.stderr, '')
        self.assertEqual(json.loads(r.stdout), {'metal': True, 'monolithic': None})

    def test_installed_build_says_why_when_asked(self):
        r = self.probe('installed', HAO_SHIM_LOG='1')
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn("[shim] REFUSE: the loaded Metal is not a pinned build's Metal27", r.stderr)

    def test_bundle_build_still_ends_the_process(self):
        r = self.probe('bundle')
        self.assertEqual(r.returncode, 70)
        self.assertIn('[shim] REFUSE', r.stderr)


SERVICE_PROFILE = Path('/System/Library/Sandbox/Profiles/com.apple.mtlcompilerservice.sb')


def disk_dylibs(pattern, limit=4):
    """Up to LIMIT Mach-O files on disk matching the glob PATTERN (from /), sorted: on macOS 27 an image of the dyld
    shared cache has no file, so these are files dyld opens and maps."""
    magics = (b'\xca\xfe\xba\xbe', b'\xcf\xfa\xed\xfe')
    found = []
    for f in sorted(Path('/').glob(pattern)):
        if f.is_file() and not f.is_symlink():
            with f.open('rb') as h:
                if h.read(4) in magics:
                    found.append(str(f))
    return found[:limit]


@unittest.skipUnless(have_clang() and SERVICE_PROFILE.exists(), "needs Xcode and macOS 27's MTLCompilerService profile")
class ShimInTheCompilerService(unittest.TestCase):
    """Every Metal client loads the installed shim, 27's own MTLCompilerService too (both legacy compilers link Metal,
    which re-exports it). Its folder is Metal27's own, Metal.framework/Versions/A: the service's profile reads all of
    /System and maps /System/Library, and has no rule for /usr/lib. Measured inside the real profile, entered as the
    service enters it (tests/sandbox_probe.c): a dylib on disk at the same place in another framework
    (Versions/A/<name>) loads; a dylib on disk in /usr/lib is blocked."""

    @classmethod
    def setUpClass(cls):
        cls.tmp = Path(tempfile.mkdtemp())
        cls.probe = cls.tmp / 'sandbox_probe'
        subprocess.run(['xcrun', 'clang', '-O1', '-Wall', '-Wno-unused-function', '-DHAO_RC_SYSTEM',
                        str(HERE / 'sandbox_probe.c'), str(TOOL / 'src' / 'replycache.c'), '-o', str(cls.probe)],
                       check=True)
        sign(cls.probe)

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def loads(self, paths):
        r = subprocess.run([str(self.probe), f'shim-path-test-{os.getpid()}', *paths], capture_output=True, text=True,
                           timeout=120)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        return dict(l[len('load '):].split(': ', 1) for l in r.stdout.splitlines() if l.startswith('load '))

    def test_the_shim_lives_beside_metal27(self):
        self.assertEqual(str(Path(MAKE['SHIM_INSTALLED']).parent), MAKE['METAL'])
        self.assertEqual(MAKE['INSTALLED'][2], MAKE['SHIM_INSTALLED'].lstrip('/'))

    def test_the_profile_reads_system_and_maps_system_library_only(self):
        text = SERVICE_PROFILE.read_text()
        self.assertIn('(allow file-read*\n    (subpath "/Library/Preferences/Logging")\n    (subpath "/System")', text)
        self.assertIn('(allow file-map-executable\n    (subpath "/System/Library")', text)
        self.assertNotIn('"/usr/lib', text)
        self.assertNotIn('(deny file-read', text)
        self.assertNotIn('(deny file-map', text)

    def test_a_dylib_beside_a_frameworks_binary_loads(self):
        names = disk_dylibs('System/Library/Frameworks/CreateML.framework/Versions/A/CreateML') or \
            disk_dylibs('System/Library/Frameworks/*.framework/Versions/A/*.dylib')
        if not names:
            self.skipTest('no dylib on disk directly in a framework folder')
        got = self.loads(names[:1])
        self.assertEqual(got[names[0]], 'open ok, cache no, dlopen loaded')

    def test_metal27s_folder_is_readable(self):
        f = '/System/Library/Frameworks/Metal.framework/Versions/A/_CodeSignature/CodeResources'
        if not Path(f).is_file():
            self.skipTest(f + ' absent')
        self.assertTrue(self.loads([f])[f].startswith('open ok, cache no, dlopen '))

    def test_a_dylib_in_usr_lib_is_blocked(self):
        names = disk_dylibs('usr/lib/*.dylib', 2)
        self.assertTrue(names)
        got = self.loads(names)
        for n in names:
            self.assertTrue(got[n].startswith('open Operation not permitted, cache no, dlopen '), got[n])
            self.assertIn(f"'{n}' (file system sandbox blocked open())", got[n])


@unittest.skipUnless(os.environ.get('METAL_ADAPTER_INSTALLED'), 'set METAL_ADAPTER_INSTALLED to a make.py installed OUT')
class InstalledPayload(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.out = Path(os.environ['METAL_ADAPTER_INSTALLED']).resolve()
        cls.root = cls.out / 'root'
        cls.record = json.loads((cls.out / 'build.json').read_text())
        cls.tmp = Path(tempfile.mkdtemp())
        fw = cls.tmp / 'fw/Metal.framework/Versions/A'
        fw.mkdir(parents=True)
        shutil.copyfile(cls.root / 'System/Library/Frameworks/Metal.framework/Versions/A/Metal', fw / 'Metal')
        shim = MAKE['SHIM_INSTALLED']
        shutil.copyfile(cls.root / shim.lstrip('/'), fw / Path(shim).name)
        (cls.tmp / 'probe.c').write_text(PROBE)
        subprocess.run(CC + [str(cls.tmp / 'probe.c'), '-o', str(cls.tmp / 'probe')], check=True)
        sign(cls.tmp / 'probe')

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def probe(self, **env):
        # the installed Metal re-exports the shim by its absolute path: DYLD_LIBRARY_PATH finds the copy by leaf name
        return subprocess.run(['/usr/bin/env', f'DYLD_FRAMEWORK_PATH={self.tmp / "fw"}',
                               f'DYLD_LIBRARY_PATH={self.tmp / "fw/Metal.framework/Versions/A"}',
                               *[f'{k}={v}' for k, v in env.items()], str(self.tmp / 'probe')],
                              capture_output=True, text=True, timeout=120)

    def test_record_matches_files(self):
        self.assertEqual(sorted(self.record['files']), sorted(MAKE['INSTALLED']))
        for p, digest in self.record['files'].items():
            self.assertEqual(MAKE['sha'](self.root / p), digest, p)
        build = self.record['inputs']['build']
        self.assertEqual(self.record['inputs']['metal27_cut_sha256'], MAKE['BUILDS'][build]['metal27']['cut_sha256'])
        self.assertEqual(self.record['metal27_uuid'], MAKE['BUILDS'][build]['metal27']['cut_uuid'])
        found = sorted(str(p.relative_to(self.root)) for p in self.root.rglob('*') if p.is_file())
        self.assertEqual(found, sorted(MAKE['INSTALLED']))

    def test_shim_by_absolute_path(self):
        # the shared-cache fold takes Metal and the shim in: install names and dependencies are absolute paths
        metal = self.root / 'System/Library/Frameworks/Metal.framework/Versions/A/Metal'
        shim = self.root / MAKE['SHIM_INSTALLED'].lstrip('/')
        lm = subprocess.run(['xcrun', 'otool', '-l', str(metal)], capture_output=True, text=True, check=True).stdout
        self.assertIn(MAKE['SHIM_INSTALLED'], lm.split('LC_REEXPORT_DYLIB', 1)[1].split('Load command', 1)[0])
        ls = subprocess.run(['xcrun', 'otool', '-D', str(shim)], capture_output=True, text=True, check=True).stdout
        self.assertEqual(ls.splitlines()[-1], MAKE['SHIM_INSTALLED'])

    @unittest.skipUnless(rosetta(), 'needs Rosetta')
    def test_xpc_compiler_by_default_and_silent(self):
        # out of process, as Apple ships it: no flip, no MTL_MONOLITHIC_COMPILER (HAO_METAL27_INTERNAL=0 is the same)
        for env in ({}, {'HAO_METAL27_INTERNAL': '0'}):
            r = self.probe(**env)
            self.assertEqual(r.returncode, 0, r.stderr)
            self.assertEqual(r.stderr, '')
            self.assertEqual(json.loads(r.stdout), {'metal': True, 'monolithic': None})

    @unittest.skipUnless(rosetta(), 'needs Rosetta')
    def test_switch_on_when_asked(self):
        r = self.probe(HAO_METAL27_INTERNAL='1')
        self.assertEqual((r.returncode, r.stderr), (0, ''))
        self.assertEqual(json.loads(r.stdout)['monolithic'], '1')

    @unittest.skipUnless(rosetta(), 'needs Rosetta')
    def test_log_when_asked(self):
        r = self.probe(HAO_SHIM_LOG='1')
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn('[shim] isInternalBuild left alone (HAO_METAL27_INTERNAL): XPC compiler path', r.stderr)
        r = self.probe(HAO_SHIM_LOG='1', HAO_METAL27_INTERNAL='1')
        self.assertIn('[shim] isInternalBuild forced to true; MTL_MONOLITHIC_COMPILER=1', r.stderr)
        self.assertIn('[shim] layouts: -[MTLRenderPipelineDescriptorInternal _descriptorPrivate]', r.stderr)

    def test_standins_carry_the_template(self):
        t = MAKE['template_bytes']()
        for v in (32023, 32024):
            data = (self.root / f'System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/{v}/MTLCompiler').read_bytes()
            self.assertIn(t, data)


if __name__ == '__main__':
    unittest.main()
