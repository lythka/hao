"""release/build/build cache-rebuild --with llvm=LLVM_BUILD: the worker, universal and ad-hoc signed, with its licence notices.

LLVM_BUILD is the LLVM 15.0.7 build tree release/build/build metal-llvm leaves in its work folder (work/build): the worker
links its Support library (JSON, formatting). dyld is the pinned third_party checkout; compiler and SDK are
compilers.py's (Xcode's unless HAO_LLVM_TOOLCHAIN or SDKROOT say otherwise)."""
from pathlib import Path
import runpy
import shutil
import subprocess
import tempfile

TOP = Path(__file__).resolve().parents[3]
FILES = ('cache-rebuild', 'LLVM-LICENSE.TXT', 'dyld-APPLE_LICENSE', 'dyld-APSL-NOTICE.txt')


def target(out, llvm):
    config = Path(llvm) / 'lib/cmake/llvm/LLVMConfig.cmake'
    if not config.is_file() or 'set(LLVM_PACKAGE_VERSION 15.0.7)' not in config.read_text():
        raise SystemExit('cache-rebuild: --with llvm= needs the LLVM 15.0.7 build tree of release/build/build metal-llvm')
    dyld = runpy.run_path(str(TOP / 'third_party/fetch'))['checkout']('dyld')
    compilers = runpy.run_path(str(TOP / 'third_party/llvm-toolchain/compilers.py'))
    with tempfile.TemporaryDirectory(prefix='cache-rebuild-') as scratch:
        build = Path(scratch) / 'build'
        subprocess.run(['cmake', '-S', str(TOP / 'cryptex/rebuild/native'), '-B', str(build),
                        '-DCMAKE_BUILD_TYPE=Release', '-DBUILD_TESTING=OFF', '-DDYLD_SOURCE=' + str(dyld),
                        '-DLLVM_DIR=' + str(config.parent), *compilers['cmake_options']()],
                       check=True, capture_output=True)
        subprocess.run(['cmake', '--build', str(build), '--parallel', '8', '--target', 'cache-rebuild'],
                       check=True, capture_output=True)
        for name in FILES:
            shutil.copy2(build / name, Path(out) / name)
