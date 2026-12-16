"""metal-adapter: OCLP's 12.5 Skylake driver under 27's Metal on the host replay (fake IOAccelerator), as far as the
fake device goes; and why OCLP's impostor.dylib cannot ship with metal27.
python3.14 -I -B -m unittest discover -s metal/adapter/tests -k Replay125

METAL_ADAPTER_PSP (OCLP's PatcherSupportPkg 2.0.5, mounted): every 12.5 MTL driver binds only IOKit functions
(IOConnectCall*, AMD also IORegistryEntry*) from its impostor.dylib (OCLP pointed the driver's IOKit load command at it), and that impostor also swizzles the five
descriptor-private getters, -[_MTLDevice supportsFamily:] and texture validation for the OS it was built for: under
the shim it would translate the shim's donor-layout copy a second time. metal27 replaces it with a dylib that only
re-exports IOKit (built here).
With METAL_ADAPTER_HOSTRT (make.py host-runtime) and METAL_ADAPTER_BUNDLE (a bundle built with --psp) too: the SKL
driver (12.5-25) as the replay's driver, its impostor replaced, PCI ID 0x1916 (HD 520), the device-info fields it
tests set by tests/fake_devinfo.c, and this checkout's replay interposer (metal/shaders/src/interpose.c: resources
with memory). The driver loads against Metal27, the shim lets it through (its ivars, superclasses and Metal 263.8's
descriptor tables), the selector table attaches to its 13 Metal-subclassing classes, and 27's -[MTLIOAccelDevice
initWithAcceleratorPort:] hands over to the driver's -initializeDevice:sharedRef:, which reads the device info and
creates its resource pools and fixed allocators: device-info answers, and the device tears down. Without the
device-info fields the driver declines the device (nil). The SKL device answers llvmVersion 3902 and compiles through
the IGC plugin of 12.5's AppleIntelGraphicsShared (libMTLIGCCompilerPlugin), which links no GPUCompiler 3802: the
stand-in gives its service 27's own MTLCompiler (src/native.c). With METAL_ADAPTER_NATIVE (native.py build OUT, for
the bundle's build) that compiler and the impostor re-export are OUT's: a compute kernel, a render pipeline and a
dynamic library compile with the 12.5 IGC plugin from 27's AIR as it is; with OCLP's 3802 absent every request (the library from source too)
goes there. Without 27's own compiler the service's plugin is refused and nothing goes to OCLP's 3802. 27's own
MTLCompiler loaded by 27's Metal itself (no stand-in in the process) gives the same results as the stand-in."""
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
PSP = os.environ.get('METAL_ADAPTER_PSP')
EXT = '12.5-25/System/Library/Extensions'
DRIVERS = ('AppleIntelSKLGraphicsMTLDriver', 'AppleIntelBDWGraphicsMTLDriver', 'AMDMTLBronzeDriver',
           'AMDRadeonX5000MTLDriver', 'AMDRadeonX6000MTLDriver')
CC = ['xcrun', 'clang', '-arch', 'x86_64', '-mmacosx-version-min=12.0']
OS_COMPILER = 'System/Library/PrivateFrameworks/MTLCompiler.framework/Versions/32023/Libraries/MTLCompilerOS.dylib'


def reexport_impostor(name, out):
    """A dylib under the driver's impostor install name that only re-exports IOKit (what the driver binds from it)."""
    with tempfile.TemporaryDirectory() as t:
        Path(t, 'i.c').write_text('int hao_impostor_reexport_only;\n')
        subprocess.run(CC + ['-dynamiclib', '-install_name',
                             f'/System/Library/Extensions/{name}.bundle/Contents/MacOS/impostor.dylib',
                             '-Wl,-reexport_framework,IOKit', str(Path(t, 'i.c')), '-o', str(out)], check=True)
    subprocess.run(['codesign', '-f', '-s', '-', str(out)], check=True, capture_output=True)


@unittest.skipUnless(PSP, 'set METAL_ADAPTER_PSP to OCLP\'s PatcherSupportPkg 2.0.5 (mounted)')
class Replay125Impostor(unittest.TestCase):
    def test_drivers_bind_only_iokit_from_impostor(self):
        for d in DRIVERS:
            drv = Path(PSP, EXT, f'{d}.bundle/Contents/MacOS/{d}')
            fx = subprocess.run(['dyld_info', '-fixups', str(drv)], capture_output=True, text=True, check=True).stdout
            got = sorted({m for m in re.findall(r'bind\s+impostor/(\S+)', fx)})
            with self.subTest(driver=d):
                self.assertTrue(got)
                self.assertTrue(all(s.startswith('_IO') for s in got), got)        # IOKit functions only

    def test_impostor_swizzles_what_the_shim_translates(self):
        for d in DRIVERS:
            ex = subprocess.run(['dyld_info', '-exports', str(Path(PSP, EXT, f'{d}.bundle/Contents/MacOS/impostor.dylib'))],
                                capture_output=True, text=True, check=True).stdout
            with self.subTest(driver=d):
                for f in ('_fake_MTLComputePipelineDescriptorInternal__descriptorPrivate',
                          '_fake_MTLRenderPipelineDescriptorInternal__descriptorPrivate',
                          '_fake_MTLTextureDescriptorInternal_descriptorPrivate', '_fake__MTLDevice_supportsFamily'):
                    self.assertIn(f, ex)

    def test_reexport_impostor_answers_the_binds(self):
        with tempfile.TemporaryDirectory() as t:
            out = Path(t, 'impostor.dylib')
            reexport_impostor('AppleIntelSKLGraphicsMTLDriver', out)
            ex = subprocess.run(['dyld_info', '-exports', str(out)], capture_output=True, text=True, check=True).stdout
            self.assertNotIn('descriptorPrivate', ex)
            lc = subprocess.run(['otool', '-l', str(out)], capture_output=True, text=True, check=True).stdout
            self.assertIn('LC_REEXPORT_DYLIB', lc)
            self.assertIn('IOKit.framework', lc)


@unittest.skipUnless(PSP and os.environ.get('METAL_ADAPTER_HOSTRT') and os.environ.get('METAL_ADAPTER_BUNDLE'),
                     'set METAL_ADAPTER_PSP, METAL_ADAPTER_HOSTRT and METAL_ADAPTER_BUNDLE')
class Replay125SKL(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        hostrt = Path(os.environ['METAL_ADAPTER_HOSTRT']).resolve()
        cls.bundle = Path(os.environ['METAL_ADAPTER_BUNDLE']).resolve()
        if '"263.8")' not in (cls.bundle / 'src/layouts.inc').read_text():
            raise unittest.SkipTest('the bundle was built without --psp (no Metal 263.8 tables)')
        cls.tmp = Path(tempfile.mkdtemp())
        h = cls.tmp / 'hostrt'
        (h / 'fw').parent.mkdir(parents=True, exist_ok=True)
        (h / 'fw').symlink_to(hostrt / 'fw')
        for d in ('bin', 'dl', 'root/System/Library/Extensions', 'bundles'):
            (h / d).mkdir(parents=True)
        shaders = TOOL.parent / 'shaders' / 'src'                    # this checkout's replay interposer
        subprocess.run(CC[:4] + ['-mmacosx-version-min=13.0', '-O1', '-dynamiclib', str(shaders / 'interpose.c'),
                                 str(shaders / 'IOAccelerator.tbd'), '-framework', 'IOKit', '-o', str(h / 'bin/ip.dylib')],
                       check=True)
        name = 'AppleIntelSKLGraphicsMTLDriver'
        b = h / 'bundles' / f'{name}.bundle'
        shutil.copytree(Path(PSP, EXT, f'{name}.bundle'), b)
        shared = Path(PSP, '12.5/System/Library/Extensions/AppleIntelGraphicsShared.bundle')
        shutil.copytree(shared, h / 'root/System/Library/Extensions/AppleIntelGraphicsShared.bundle')
        subprocess.run(['chmod', '-R', 'u+w', str(h)], check=True)
        native = os.environ.get('METAL_ADAPTER_NATIVE')
        cls.native = Path(native, 'root') if native else None
        if cls.native:
            shutil.copy(cls.native / f'System/Library/Extensions/{name}.bundle/Contents/MacOS/impostor.dylib',
                        b / 'Contents/MacOS/impostor.dylib')
            (h / 'root' / OS_COMPILER).parent.mkdir(parents=True)
            shutil.copy(cls.native / OS_COMPILER, h / 'root' / OS_COMPILER)
        else:
            reexport_impostor(name, b / 'Contents/MacOS/impostor.dylib')
        for f in ('impostor.dylib', 'libigdmd.dylib'):               # absolute install paths: found by leaf name
            shutil.copy(b / 'Contents/MacOS' / f, h / 'dl' / f)
        for f in ('libMTLIGCCompilerPlugin.dylib', 'libigc.dylib'):
            shutil.copy(shared / 'Contents/MacOS' / f, h / 'dl' / f)
        for f in [h / 'bin/ip.dylib', *(h / 'dl').iterdir()]:     # Apple's signatures do not hold outside /System
            subprocess.run(['codesign', '-f', '-s', '-', str(f)], check=True, capture_output=True)
        cls.devinfo = cls.tmp / 'fake_devinfo.dylib'
        subprocess.run(['xcrun', 'clang', '-arch', 'x86_64', '-dynamiclib', '-framework', 'IOKit', str(HERE / 'fake_devinfo.c'),
                        '-o', str(cls.devinfo)], check=True)
        subprocess.run(['codesign', '-f', '-s', '-', str(cls.devinfo)], check=True, capture_output=True)
        cls.h, cls.drv = h, b
        cls.with_info = cls.run_case('skl', RP_DEVINFO='0x14=24,0x38=3')
        cls.without_info = cls.run_case('skl-noinfo')

    @classmethod
    def run_case(cls, label, kernel='device-info', lib='kernels-27.metallib', _bundle=None, **env):
        out, bundle = cls.tmp / 'runs', _bundle or cls.bundle
        r = subprocess.run([str(TOOL / 'host-replay.sh'), str(cls.h), str(bundle), str(out), label, kernel, lib,
                            f'HAO_DRIVER_BUNDLE={cls.drv}', 'RP_PCI_ID=0x19168086', 'RP_LOG=1',
                            f'DYLD_INSERT_LIBRARIES={cls.h}/bin/ip.dylib:{cls.devinfo}:{bundle}/bin/q2log.dylib',
                            *(f'{k}={v}' for k, v in env.items())], capture_output=True, text=True, timeout=300)
        return r.stdout + (out / label / 'log.txt').read_text(errors='replace')

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def compiles(self, label, kernel, lib='kernels-27.metallib', _bundle=None, **env):
        return self.run_case(label, kernel, lib, _bundle, RP_DEVINFO='0x14=24,0x38=3', **env)

    def test_the_shim_lets_the_driver_through(self):
        log = self.with_info
        self.assertNotIn('[shim] REFUSE', log)
        self.assertIn('[shim] 72 ivar offsets filled, 31 superclasses checked, 0 missing', log)
        self.assertRegex(log, r'\[shim\] selectors: \d+ added to 14 classes of \S+/AppleIntelSKLGraphicsMTLDriver\n')
        self.assertIn('in 263.8 layout', log)

    def test_the_driver_initializes_its_device(self):
        log = self.with_info
        for step in ('IOAccelDeviceCreateWithAPIProperty(4d54,Metal)', 'IOConnectCallStructMethod(4d55,sel=11,in=0,out=92)',
                     'IOConnectCallMethod(4d55,sel=10,outS=187)', 'IOConnectCallMethod(4d56,sel=22,outS=16)',
                     '[ip] resources: create #1 type 0 size 0x200000'):
            self.assertIn(step, log)
        self.assertIn('[test] device llvmVersion 3902', log)
        self.assertRegex(log, r'RESULT kernel=device-info status=PASS device="Intel\(R\) Iris\(TM\) Graphics 550" '
                              r'via=manual families=Mac1,Mac2,Common1,Common2,Common3')
        self.assertIn('TEARDOWN kernel=device-info status=OK', log)

    def test_without_device_info_the_driver_declines(self):
        self.assertIn('initWithAcceleratorPort: returned nil', self.without_info)
        self.assertIn('status=NO-DEVICE', self.without_info)
        self.assertNotIn('IOAccelResourceCreate', self.without_info)

    def test_compiles_with_27s_own_compiler(self):
        if not self.native:
            self.skipTest('set METAL_ADAPTER_NATIVE (native.py build OUT)')
        add1 = self.compiles('skl-add1', 'add1')
        self.assertIn("libMTLIGCCompilerPlugin.dylib (no GPUCompiler 3802 link): 27's own compiler", add1)
        self.assertIn('[standin] native #1 type 1 plugin 0', add1)
        self.assertIn('RESULT kernel=add1 status=COMPILE-OK device="Intel(R) Iris(TM) Graphics 550" via=manual '
                      'threadExecutionWidth=32 maxTotalThreadsPerThreadgroup=1024', add1)
        self.assertIn('TEARDOWN kernel=add1 status=OK', add1)
        render = self.compiles('skl-render', 'render-color', 'render-27.metallib', HAO_REFLECTION='1')
        self.assertEqual(len(re.findall(r'native #\d+ reply status 0', render)), 2)          # vertex, fragment
        self.assertIn('RESULT kernel=render-color status=COMPILE-OK device="Intel(R) Iris(TM) Graphics 550" via=manual '
                      'pipeline=MTLIGRenderPipelineState', render)
        dylib = self.compiles('skl-dylib', 'dynamic-library')                  # a type-10 request, not refused
        self.assertRegex(dylib, r'native #\d+ type 10 plugin 0')
        self.assertIn('RESULT kernel=dynamic-library status=COMPILE-OK device="Intel(R) Iris(TM) Graphics 550" via=manual '
                      'supportsDynamicLibraries=1 dylib=@executable_path/hao-dylib.metallib', dylib)

    def test_function_pointers_are_the_drivers_own(self):
        """27's own compiler and the IGC plugin compile a pipeline's function pointers (27's AIR, no lowering); the
        driver makes its own function handles and tables (no stand-in trailer: the shim's are not used), answers
        function pointers YES for compute and NO from render stages; its handles get the shim's gpuResourceID (0) in
        place of 27's abstract stub, which ended the process."""
        if not self.native:
            self.skipTest('set METAL_ADAPTER_NATIVE (native.py build OUT)')
        log = self.compiles('skl-fnptr', 'fnptr', 'fnptr-27.metallib')
        self.assertEqual(len(re.findall(r'native #\d+ reply status 0', log)), 2)
        self.assertNotIn('fnptr:', log)                                           # the stand-in's lowering: not here
        self.assertEqual(log.count('MTLIGFunctionHandle id=0'), 3)
        self.assertIn('RESULT kernel=fnptr status=COMPILE-OK device="Intel(R) Iris(TM) Graphics 550" via=manual '
                      'functionPointers=1 add_one=0 twice=0 neg=0', log)
        render = self.compiles('skl-fnptr-render', 'fnptr-render', 'fnptr-27.metallib')
        self.assertIn('table=MTLIGAccelVisibleFunctionTable', render)
        self.assertIn('status=UNSUPPORTED', render)
        self.assertIn('supportsFunctionPointersFromRender=0', render)

    def test_without_oclps_3802_every_request_is_native(self):
        if not self.native:
            self.skipTest('set METAL_ADAPTER_NATIVE (native.py build OUT)')
        log = self.compiles('skl-source', 'source', HAO_MTLCOMPILER_3802='/nonexistent/3802')
        self.assertIn("no 3802 compiler: 27's own service", log)
        self.assertIn('native #1 type 13', log)
        self.assertIn('native #2 type 1', log)
        self.assertNotIn('to 31001', log)
        self.assertIn('RESULT kernel=source status=COMPILE-OK', log)

    def test_without_27s_own_compiler_nothing_goes_to_3802(self):
        """The IGC plugin is for 27's own compiler: when that cannot be loaded, SetPluginPath fails and so does the
        request; OCLP's 3802 is never asked (it would compile a downgraded module for a plugin not built for it)."""
        log = self.compiles('skl-nonative', 'add1', HAO_MTLCOMPILER_NATIVE='/nonexistent/MTLCompilerOS.dylib')
        self.assertIn("27's own compiler not available; SetPluginPath fails", log)
        self.assertNotIn('to 31001', log)
        self.assertNotIn('3802 reply', log)
        self.assertNotIn('status=COMPILE-OK', log)
        self.assertRegex(log, r'RESULT kernel=add1 status=(NO-PIPELINE|NO-LIBRARY|SETUP-ERROR)')

    def test_27s_own_compiler_without_the_standin_gives_the_same_results(self):
        """27's own MTLCompiler (OUT's cut) at both Versions/3202x/MTLCompiler paths of a copy of the bundle: 27's Metal
        loads Apple's compiler itself, no stand-in in the process, and every case answers as through the stand-in
        (gpu-skl-metal27's two variants; neither has OCLP's 3802 or 31001)."""
        if not self.native:
            self.skipTest('set METAL_ADAPTER_NATIVE (native.py build OUT)')
        stock = self.tmp / 'stock'
        if not stock.exists():
            shutil.copytree(self.bundle, stock, symlinks=True)
            for v in ('32023', '32024'):
                dst = stock / f'fw/MTLCompiler.framework/Versions/{v}/MTLCompiler'
                dst.unlink()
                shutil.copy(self.native / OS_COMPILER.replace('32023', v), dst)
        def result(log):
            return [re.sub(r' ms=\d+', '', l) for l in log.splitlines() if l.startswith(('RESULT', 'TEARDOWN', '[test] reflection'))]
        for label, kernel, lib in (('add1', 'add1', 'kernels-27.metallib'), ('render', 'render-color', 'render-27.metallib'),
                                   ('fnptr', 'fnptr', 'fnptr-27.metallib'), ('async', 'async', 'render-27.metallib')):
            with self.subTest(kernel):
                a = self.compiles(f'skl-ab-{label}', kernel, lib, HAO_REFLECTION='1',     # as the pack: no OCLP 3802
                                  HAO_MTLCOMPILER_3802='/nonexistent/3802')
                b = self.compiles(f'skl-stock-{label}', kernel, lib, HAO_REFLECTION='1', _bundle=stock)
                self.assertRegex(a, r'native #\d+ reply status 0')
                self.assertNotIn('[standin]', b)
                self.assertEqual(result(a), result(b))
                self.assertRegex(b, r'status=(COMPILE-OK|PASS)')

if __name__ == '__main__':
    unittest.main()
