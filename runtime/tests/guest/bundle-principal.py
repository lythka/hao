#!/usr/bin/env python3
"""Headless principal-class queries through guest and native Foundation callers."""
import os
from pathlib import Path
import plistlib
import subprocess
import tempfile

ROOT = Path(__file__).resolve().parents[2]
OUT = Path(os.environ.get('OUT', tempfile.mkdtemp(prefix='hao-principal-'))).resolve()
HAO = Path(os.environ.get('HAO', ROOT / 'build/hao')).resolve()
OUT.mkdir(parents=True, exist_ok=True)


def run(args, **kwargs):
    return subprocess.run(list(map(str, args)), check=True, timeout=90, **kwargs)


def sign(path):
    run(['codesign', '-f', '-s', '-', path], capture_output=True)


(OUT / 'classes.swift').write_text('''import Foundation
class First: NSObject {}
class Second: NSObject {}
''')
(OUT / 'empty.c').write_text('int principal_fixture_empty;\n')
(OUT / 'probe.m').write_text(r'''
#import <Foundation/Foundation.h>
#import <objc/runtime.h>
#include <stdio.h>
#include <string.h>

#ifdef HELPER
@interface NativeOverrideBundle : NSBundle @end
@implementation NativeOverrideBundle
- (Class)principalClass { return NSString.class; }
@end
#define OverrideBundle NativeOverrideBundle
#else
@interface GuestOverrideBundle : NSBundle @end
@implementation GuestOverrideBundle
- (Class)principalClass { return NSString.class; }
@end
#define OverrideBundle GuestOverrideBundle
#endif

static int probe(const char *path) {
 @autoreleasepool {
  NSBundle *bundle = [NSBundle bundleWithPath:@(path)];
  NSError *error = nil;
  BOOL loaded = [bundle loadAndReturnError:&error];
  Class first[32] = {Nil};
  Class *answers = first;
  dispatch_apply(32, dispatch_get_global_queue(0, 0), ^(size_t i) {
   @autoreleasepool { answers[i] = bundle.principalClass; }
  });
  Class principal = bundle.principalClass;
  Class repeated = bundle.principalClass;
  __block int mismatch = 0;
  for (int i = 0; i < 32; i++) if (first[i] != principal) mismatch++;
  dispatch_apply(32, dispatch_get_global_queue(0, 0), ^(size_t i) {
   @autoreleasepool {
    if (bundle.principalClass != principal) __atomic_fetch_add(&mismatch, 1, __ATOMIC_RELAXED);
   }
  });
  Class original = object_setClass(bundle, OverrideBundle.class);
  BOOL override = bundle.principalClass == NSString.class;
  object_setClass(bundle, original);
  printf("loaded=%d principal=%s repeat=%d concurrent=%d override=%d\n",
    loaded, principal ? class_getName(principal) : "nil", repeated == principal,
    mismatch == 0, override);
  return 0;
 }
}
#ifdef HELPER
int native_principal(const char *path) { return probe(path); }
#else
extern int native_principal(const char *);
int main(int argc, char **argv) {
 if (argc != 3) return 2;
 return !strcmp(argv[2], "native") ? native_principal(argv[1]) : probe(argv[1]);
}
#endif
''')
for arch in ['arm64', 'arm64e']:
    run(['xcrun', 'swiftc', '-target', arch + '-apple-macos27.0', '-emit-library',
         '-module-name', 'PrincipalFixture', '-Xlinker', '-bundle', OUT / 'classes.swift',
         '-o', OUT / ('classes.' + arch)])
    run(['clang', '-arch', arch, '-bundle', OUT / 'empty.c', '-o', OUT / ('empty.' + arch)])
lib = OUT / 'libPrincipalCaller.dylib'
run(['clang', '-arch', 'arm64', '-arch', 'arm64e', '-arch', 'x86_64', '-fobjc-arc',
     '-framework', 'Foundation', '-dynamiclib', '-DHELPER', OUT / 'probe.m', '-install_name', lib, '-o', lib])
sign(lib)
for arch in ['arm64', 'arm64e']:
    exe = OUT / ('probe.' + arch)
    run(['clang', '-arch', arch, '-fobjc-arc', '-framework', 'Foundation', OUT / 'probe.m', lib, '-o', exe])
    sign(exe)

variants = [('missing', None), ('wrong', 'Absent'), ('short', 'Second'),
            ('qualified', 'PrincipalFixture.Second'), ('empty', None), ('rejected', None)]
env = {**os.environ, 'HAO_NATIVE_APP_LIBS': '1', 'HAO_NO_AOT': '1'}
for variant, name in variants:
    bundle = OUT / (variant + '.bundle')
    executable = bundle / 'Contents/MacOS/PrincipalFixture'
    executable.parent.mkdir(parents=True, exist_ok=True)
    info = dict(CFBundleIdentifier='org.hao.principal.' + variant,
                CFBundleExecutable=executable.name, CFBundlePackageType='BNDL')
    if name is not None:
        info['NSPrincipalClass'] = name
    (bundle / 'Contents/Info.plist').write_bytes(plistlib.dumps(info))
    if variant == 'rejected':
        executable.write_text('not a Mach-O image\n')
    else:
        source = 'empty' if variant == 'empty' else 'classes'
        run(['lipo', '-create', OUT / (source + '.arm64'), OUT / (source + '.arm64e'), '-output', executable])
        sign(bundle)
    for caller in ['guest', 'native']:
        reference = run([OUT / 'probe.arm64', bundle, caller], capture_output=True, text=True)
        (OUT / (variant + '-' + caller + '-reference.txt')).write_text(reference.stdout + reference.stderr)
        for mode in ['jit', 'interp']:
            result = run([HAO, *(['--interp'] if mode == 'interp' else []), OUT / 'probe.arm64e', bundle, caller],
                         capture_output=True, text=True, env=env)
            (OUT / (variant + '-' + caller + '-' + mode + '.txt')).write_text(result.stdout + result.stderr)
            assert result.stdout == reference.stdout, (variant, caller, mode, reference.stdout, result.stdout)
            assert 'repeat=1 concurrent=1 override=1' in result.stdout, result.stdout
            print(variant, caller, mode, 'PASS')
