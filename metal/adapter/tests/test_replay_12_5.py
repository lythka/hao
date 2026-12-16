"""metal-adapter: OCLP's 12.5 Skylake driver under 27's Metal on the host replay (fake IOAccelerator), as far as the
fake device goes; and why OCLP's impostor.dylib cannot ship with metal27.
python3.14 -I -B -m unittest discover -s metal/adapter/tests -k Replay125

METAL_ADAPTER_PSP (OCLP's PatcherSupportPkg 2.0.5, mounted): every 12.5 MTL driver binds only IOKit functions
(IOConnectCall*, AMD also IORegistryEntry*) from its impostor.dylib (OCLP pointed the driver's IOKit load command at it), and that impostor also swizzles the five
descriptor-private getters, -[_MTLDevice supportsFamily:] and texture validation for the OS it was built for: under
the shim it would translate the shim's donor-layout copy a second time. metal27 replaces it with a dylib that only
re-exports IOKit (built here).
With METAL_ADAPTER_HOSTRT (make.py host-runtime) and METAL_ADAPTER_BUNDLE (a bundle built with --psp) too: the
SKL driver (12.5-25) as the replay's driver, its impostor replaced, PCI ID 0x1916 (HD 520), the device-info fields it
tests set by tests/fake_devinfo.c. The driver loads against Metal27, the shim lets it through (its ivars, superclasses
and Metal 263.8's descriptor tables), the selector table attaches to its 13 Metal-subclassing classes, and 27's
-[MTLIOAccelDevice initWithAcceleratorPort:] hands over to the driver's -initializeDevice:sharedRef:, which reads the
device info and creates its hardware resource pools. It ends there on this host: the replay interposer answers every
IOAccelResourceCreate with NULL, and -initializeFixedAllocators writes into the CPU mapping of its first state heap
(address 0). Without the device-info fields the driver declines the device (nil). A compile is out of reach for a
second reason: the SKL device answers llvmVersion 3902 and compiles through the IGC plugin of 12.5's
AppleIntelGraphicsShared (libMTLIGCCompilerPlugin), which OCLP pairs with the OS's own MTLCompiler, not 3802."""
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
        for d in ('bin', 'fw'):
            (h / d).parent.mkdir(parents=True, exist_ok=True)
            (h / d).symlink_to(hostrt / d)
        (h / 'dl').mkdir()
        (h / 'root/System/Library/Extensions').mkdir(parents=True)
        (h / 'bundles').mkdir()
        name = 'AppleIntelSKLGraphicsMTLDriver'
        b = h / 'bundles' / f'{name}.bundle'
        shutil.copytree(Path(PSP, EXT, f'{name}.bundle'), b)
        shared = Path(PSP, '12.5/System/Library/Extensions/AppleIntelGraphicsShared.bundle')
        shutil.copytree(shared, h / 'root/System/Library/Extensions/AppleIntelGraphicsShared.bundle')
        subprocess.run(['chmod', '-R', 'u+w', str(h)], check=True)
        reexport_impostor(name, b / 'Contents/MacOS/impostor.dylib')
        for f in ('impostor.dylib', 'libigdmd.dylib'):               # absolute install paths: found by leaf name
            shutil.copy(b / 'Contents/MacOS' / f, h / 'dl' / f)
        for f in ('libMTLIGCCompilerPlugin.dylib', 'libigc.dylib'):
            shutil.copy(shared / 'Contents/MacOS' / f, h / 'dl' / f)
        cls.devinfo = cls.tmp / 'fake_devinfo.dylib'
        subprocess.run(['xcrun', 'clang', '-arch', 'x86_64', '-dynamiclib', '-framework', 'IOKit', str(HERE / 'fake_devinfo.c'),
                        '-o', str(cls.devinfo)], check=True)
        subprocess.run(['codesign', '-f', '-s', '-', str(cls.devinfo)], check=True, capture_output=True)
        cls.h, cls.drv = h, b
        cls.with_info = cls.run_case('skl', RP_DEVINFO='0x14=24,0x38=3')
        cls.without_info = cls.run_case('skl-noinfo')

    @classmethod
    def run_case(cls, label, **env):
        out = cls.tmp / 'runs'
        r = subprocess.run([str(TOOL / 'host-replay.sh'), str(cls.h), str(cls.bundle), str(out), label, 'device-info',
                            'kernels-27.metallib', f'HAO_DRIVER_BUNDLE={cls.drv}', 'RP_PCI_ID=0x19168086', 'RP_LOG=1',
                            f'DYLD_INSERT_LIBRARIES={cls.h}/bin/ip.dylib:{cls.devinfo}:{cls.bundle}/bin/q2log.dylib',
                            *(f'{k}={v}' for k, v in env.items())], capture_output=True, text=True, timeout=300)
        return r.stdout + (out / label / 'log.txt').read_text(errors='replace')

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def test_the_shim_lets_the_driver_through(self):
        log = self.with_info
        self.assertNotIn('[shim] REFUSE', log)
        self.assertIn('[shim] 72 ivar offsets filled, 31 superclasses checked, 0 missing', log)
        self.assertRegex(log, r'\[shim\] selectors: \d+ added to 13 classes of \S+/AppleIntelSKLGraphicsMTLDriver\n')
        self.assertIn('in 263.8 layout', log)

    def test_the_driver_initializes_its_device(self):
        log = self.with_info
        for step in ('IOAccelDeviceCreateWithAPIProperty(4d54,Metal)', 'IOConnectCallStructMethod(4d55,sel=11,in=0,out=92)',
                     'IOConnectCallMethod(4d55,sel=10,outS=187)', 'IOConnectCallMethod(4d56,sel=22,outS=16)',
                     'IOAccelResourceCreate'):
            self.assertIn(step, log)
        # the fake device's end: no resource memory for the driver's state heaps
        self.assertIn('-[MTLIGAccelDevice initializeDevice:sharedRef:]', log)
        self.assertIn('status=CRASH signal=11', log)

    def test_without_device_info_the_driver_declines(self):
        self.assertIn('initWithAcceleratorPort: returned nil', self.without_info)
        self.assertIn('status=NO-DEVICE', self.without_info)
        self.assertNotIn('IOAccelResourceCreate', self.without_info)


if __name__ == '__main__':
    unittest.main()
