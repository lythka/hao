"""The replay interposer's resource memory (src/interpose.c, src/resources.h): the host's own x86_64 IOAccelerator
(Rosetta) makes resources on the fake shared object, and the fake kernel answers with CPU memory, a GPU address and
the client-shared block. No GPU driver, Metal or Apple binary of the store is used.
python3.14 -I -B -m unittest discover -s metal/shaders/tests -k Resources"""
from pathlib import Path
import platform
import shutil
import subprocess
import tempfile
import unittest

SRC = Path(__file__).resolve().parents[1] / 'src'
CC = ['xcrun', 'clang', '-arch', 'x86_64', '-mmacosx-version-min=13.0', '-O1']

PROBE = r'''
#include <dlfcn.h>
#include <stdint.h>
#include <stdio.h>
#include <string.h>
#define F(r, n, ...) r (*n)(__VA_ARGS__) = (r (*)(__VA_ARGS__))dlsym(h, #n)
int main(void) {
  void *h = dlopen("/System/Library/PrivateFrameworks/IOAccelerator.framework/IOAccelerator", RTLD_NOW);
  F(void *, IOAccelDeviceCreateWithAPIProperty, unsigned, const char *);
  F(void *, IOAccelSharedCreate, void *);
  F(void *, IOAccelResourceCreate, void *, const void *, size_t);
  F(void *, IOAccelResourceGetDataBytes, void *);
  F(uint64_t, IOAccelResourceGetDataSize, void *);
  F(uint64_t, IOAccelResourceGetGPUVirtualAddress, void *);
  F(void *, IOAccelResourceGetClientShared, void *, void **);
  F(void *, IOAccelResourceGetClientSharedPrivate, void *, void **);
  F(void, IOAccelResourceRelease, void *);
  void *dev = IOAccelDeviceCreateWithAPIProperty(0x4d54, "Metal"), *sh = IOAccelSharedCreate(dev);
  uint8_t args[0x100] = {0}; uint64_t size = 0x10000; memcpy(args + 0x58, &size, 8);
  void *r = IOAccelResourceCreate(sh, args, sizeof args);
  if (!r) { printf("resource=NULL\n"); return 0; }
  uint8_t *p = IOAccelResourceGetDataBytes(r); void *blk = 0;
  uint8_t *cs = IOAccelResourceGetClientShared(r, &blk); void *side = 0;
  void *priv = IOAccelResourceGetClientSharedPrivate(r, &side);
  p[0] = 1; p[size - 1] = 2;
  uint32_t id; memcpy(&id, cs + 0x100, 4);
  printf("resource=1 bytes=%d size=%#llx gpu=%#llx id=%u private=%d sideband=%d written=%d\n", p != 0,
         (unsigned long long)IOAccelResourceGetDataSize(r), (unsigned long long)IOAccelResourceGetGPUVirtualAddress(r),
         id, priv == cs + 0x108, side == (uint8_t *)blk + 0x20, p[0] + p[size - 1]);
  args[0] = 1;                                         /* a texture: no size in its arguments */
  void *t = IOAccelResourceCreate(sh, args, sizeof args);
  printf("texture=%d bytes=%d size=%#llx\n", t != 0, t && IOAccelResourceGetDataBytes(t) != 0,
         t ? (unsigned long long)IOAccelResourceGetDataSize(t) : 0ull);
  IOAccelResourceRelease(r);
  if (t) IOAccelResourceRelease(t);
  printf("released\n");
  return 0;
}
'''


def can_run_x86_64():
    return platform.machine() == 'x86_64' or subprocess.run(['/usr/bin/arch', '-x86_64', '/usr/bin/true'],
                                                            capture_output=True).returncode == 0


@unittest.skipUnless(shutil.which('xcrun') and can_run_x86_64(), 'needs Xcode and x86_64 (an Intel Mac or Rosetta)')
class Resources(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = Path(tempfile.mkdtemp())
        cls.ip, cls.probe = cls.tmp / 'ip.dylib', cls.tmp / 'probe'
        subprocess.run(CC + ['-dynamiclib', str(SRC / 'interpose.c'), str(SRC / 'IOAccelerator.tbd'), '-framework', 'IOKit',
                             '-o', str(cls.ip)], check=True, capture_output=True)
        (cls.tmp / 'probe.c').write_text(PROBE)
        subprocess.run(CC + [str(cls.tmp / 'probe.c'), '-o', str(cls.probe)], check=True, capture_output=True)
        for p in (cls.ip, cls.probe):
            subprocess.run(['codesign', '-f', '-s', '-', str(p)], check=True, capture_output=True)

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def run_probe(self, *env):
        return subprocess.run(['/usr/bin/env', '-i', f'DYLD_INSERT_LIBRARIES={self.ip}', 'RP_LOG=1', *env, str(self.probe)],
                              capture_output=True, text=True, timeout=60)

    def test_resources_have_memory(self):
        r = self.run_probe()
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertIn('resource=1 bytes=1 size=0x10000 gpu=0x100000000 id=1 private=1 sideband=1 written=3', r.stdout)
        self.assertIn('texture=1 bytes=1 size=0', r.stdout)      # IOAccelerator reports no data size for a texture
        self.assertIn('released', r.stdout)
        self.assertIn('[ip] resources: shared object', r.stderr)
        self.assertIn('[ip] resources: create #2 type 1 size 0x10000 map 0x4000000 -> cpu', r.stderr)   # 64 MB
        self.assertIn('[ip] resources: delete #1', r.stderr)
        self.assertIn('[ip] resources: delete #2', r.stderr)

    def test_texture_mapping_size(self):
        r = self.run_probe('RP_RESOURCE_SIZE=0x200000')
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertRegex(r.stderr, r'create #2 type 1 size 0x10000 map 0x200000 -> cpu 0x[0-9a-f]+ gpu 0x100010000')

    def test_without_resources_every_resource_is_null(self):
        r = self.run_probe('RP_RESOURCES=0')
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(r.stdout.strip(), 'resource=NULL')
        self.assertNotIn('resources:', r.stderr)


if __name__ == '__main__':
    unittest.main()
