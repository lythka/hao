"""The compiler, linker, binary tools and SDK of a developer build (release/host-tools/llvm-toolchain/compilers.py:
HAO_LLVM_TOOLCHAIN, CC, CXX, LD, SDKROOT, else Xcode's). Consumers of pinned helpers never load it."""
from pathlib import Path
import sys

_FOLDER = str(Path(__file__).resolve().parents[4] / 'third_party/llvm-toolchain')
if _FOLDER not in sys.path:
    sys.path.insert(0, _FOLDER)
from compilers import c, cplusplus, sdk, tool, describe  # noqa: E402  (one module for the whole process)
