"""Builders shared by test_admission.py and test_selectors.py (runpy): the installed shim built for this host's Metal
(or a `make.py installed` OUT's Metal27) with a table of fake importers, and fake driver images
(tests/selectors_fake_driver.m) in bundle folders named like importers. No Apple file of the target is needed for the
host form; METAL_ADAPTER_INSTALLED_<BUILD> runs the same against that build's cut Metal27."""
import json
import os
from pathlib import Path
import re
import runpy
import shutil
import subprocess

HERE = Path(__file__).resolve().parent
TOOL = HERE.parent
MAKE = runpy.run_path(str(TOOL / 'make.py'))
ABI = runpy.run_path(str(TOOL / 'abi.py'))
CC = ['xcrun', 'clang', '-arch', 'x86_64', '-mmacosx-version-min=27.0', '-O1', '-Wall']
METAL = '/Metal.framework/Versions/A/Metal'
HD4000 = 'AppleIntelHD4000GraphicsMTLDriver'

UUID_PROBE = r'''
#include <dlfcn.h>
#include <mach-o/dyld.h>
#include <mach-o/loader.h>
#include <stdio.h>
#include <string.h>
int main(void) {
  dlopen("/System/Library/Frameworks/Metal.framework/Versions/A/Metal", RTLD_NOW);
  for (uint32_t i = 0; i < _dyld_image_count(); i++) {
    const char *n = _dyld_get_image_name(i); size_t l = strlen(n), k = strlen("/Metal.framework/Versions/A/Metal");
    if (l < k || strcmp(n + l - k, "/Metal.framework/Versions/A/Metal")) continue;
    const struct mach_header_64 *h = (const void *)_dyld_get_image_header(i);
    const uint8_t *p = (const uint8_t *)(h + 1);
    for (uint32_t c = 0; c < h->ncmds; c++, p += ((const struct load_command *)p)->cmdsize)
      if (((const struct load_command *)p)->cmd == LC_UUID) {
        const uint8_t *u = ((const struct uuid_command *)p)->uuid;
        printf("%02X%02X%02X%02X-%02X%02X-%02X%02X-%02X%02X-%02X%02X%02X%02X%02X%02X\n", u[0], u[1], u[2], u[3], u[4], u[5],
               u[6], u[7], u[8], u[9], u[10], u[11], u[12], u[13], u[14], u[15]);
        return 0;
      }
  }
  return 1;
}
'''


def sign(*files):
    for f in files:
        subprocess.run(['codesign', '-f', '-s', '-', str(f)], check=True, capture_output=True)


def host_metal_uuid(tmp):
    """The LC_UUID of this host's x86_64 Metal (Rosetta), as the shim reads it."""
    (tmp / 'uuid.c').write_text(UUID_PROBE)
    subprocess.run(CC + [str(tmp / 'uuid.c'), '-o', str(tmp / 'uuid')], check=True)
    sign(tmp / 'uuid')
    return subprocess.run([str(tmp / 'uuid')], capture_output=True, text=True, check=True).stdout.strip()


def build_driver(tmp, bundle, weak=None):
    """The fake driver image in TMP/BUNDLE.bundle/Contents/MacOS/, weakly loading WEAK (a path) if given."""
    d = tmp / f'{bundle}.bundle/Contents/MacOS'
    d.mkdir(parents=True, exist_ok=True)
    out = d / bundle
    subprocess.run(CC + ['-dynamiclib', '-install_name', f'@loader_path/{bundle}', str(HERE / 'selectors_fake_driver.m'),
                         '-framework', 'Foundation', '-framework', 'Metal', *(['-Wl,-weak_library,' + str(weak)] if weak else []),
                         '-o', str(out)], check=True)
    sign(out)
    return out


def copy_driver(tmp, driver, bundle):
    d = tmp / f'{bundle}.bundle/Contents/MacOS'
    d.mkdir(parents=True, exist_ok=True)
    shutil.copy2(driver, d / bundle)
    return d / bundle


def weak_lib(tmp, name):
    out = tmp / 'libs' / name
    out.parent.mkdir(exist_ok=True)
    (tmp / 'empty.c').write_text('int hao_test_weak;\n')
    subprocess.run(CC + ['-dynamiclib', '-install_name', str(out), str(tmp / 'empty.c'), '-o', str(out)], check=True)
    sign(out)
    return out


def ivars_inc(path, plugins=None, extra=''):
    """The shim's real table (src/ivars.inc) with PLUGIN rows replaced per PLUGINS {bit: uuid} and EXTRA rows added."""
    text = (TOOL / 'src/ivars.inc').read_text()
    for bit, uuid in (plugins or {}).items():
        text, n = re.subn(rf'^PLUGIN\({bit}, "[^"]*"\)$', f'PLUGIN({bit}, "{uuid}")', text, flags=re.M)
        if not n:
            text += f'PLUGIN({bit}, "{uuid}")\n'
    Path(path).write_text(text + extra)
    return path


def build_shim(tmp, name, uuids, ivars, layouts=None):
    """The installed shim (HAO_METAL27_INSTALLED) accepting Metal UUIDS, with the table IVARS and LAYOUTS (a layouts.inc;
    default: the donor rows only, no tables)."""
    inc = tmp / f'inc-{name}'
    inc.mkdir(exist_ok=True)
    if layouts:
        shutil.copy2(layouts, inc / 'layouts.inc')
    else:
        (inc / 'layouts.inc').write_text('DONOR("306.3.5")\nDONOR("263.8")\n')
    out = tmp / f'{name}.dylib'
    subprocess.run(CC + ['-Wno-gnu-empty-initializer', '-Wno-zero-length-array', '-dynamiclib',
                         '-install_name', '/System/Library/Frameworks/Metal.framework/Versions/A/libHaoMetal.dylib',
                         f'-DMETAL27_UUIDS="{uuids}"', '-DHAO_METAL27_INSTALLED', f'-DHAO_IVARS_INC="{ivars}"',
                         f'-I{inc}', f'-I{TOOL / "src"}', *(str(TOOL / 'src' / n) for n in MAKE['SHIM_SOURCES']),
                         '-o', str(out), '-lobjc', '-framework', 'CoreFoundation'], check=True)
    sign(out)
    return out


def installed_outs():
    """{build: OUT} of `make.py installed` results named by METAL_ADAPTER_INSTALLED_<BUILD> (26C62 first)."""
    outs = {}
    for b in ('26C62', '26B131'):
        v = os.environ.get(f'METAL_ADAPTER_INSTALLED_{b}')
        if v:
            outs[b] = Path(v).resolve()
    return outs


class Target:
    """Where a probe runs: this host's own Metal (BUILD None), or OUT's Metal27 through DYLD_FRAMEWORK_PATH with the
    shim under test as its re-exported libHaoMetal.dylib (DYLD_LIBRARY_PATH: found by its leaf name)."""

    def __init__(self, tmp, build=None, out=None):
        self.tmp, self.build, self.out = tmp, build, out
        if out:
            rec = json.loads((out / 'build.json').read_text())
            self.uuid = rec['metal27_uuid']
            self.layouts = out / 'work/layouts.inc'
        else:
            self.uuid = host_metal_uuid(tmp)
            self.layouts = None

    def env(self, shim):
        if not self.out:
            return {}, shim
        fw = self.tmp / f'fw-{shim.stem}/Metal.framework/Versions/A'
        fw.mkdir(parents=True, exist_ok=True)
        shutil.copy2(self.out / 'root/System/Library/Frameworks/Metal.framework/Versions/A/Metal', fw / 'Metal')
        shutil.copy2(shim, fw / 'libHaoMetal.dylib')
        return {'DYLD_FRAMEWORK_PATH': str(fw.parents[2]), 'DYLD_LIBRARY_PATH': str(fw)}, fw / 'libHaoMetal.dylib'
