"""The compiler, linker, binary tools and SDK a producer uses, without xcrun when they are given.

A producer asks this module for its commands instead of calling xcrun. What it gets, in order:

  HAO_LLVM_TOOLCHAIN=DIR   a release/build/build llvm-toolchain folder (or its row's): clang, clang++, ld64.lld and the llvm-*
                           binary tools, from the one multicall binary DIR/bin/llvm (made into a prefix, below)
  CC, CXX, LD              a C compiler, a C++ compiler and a linker given one by one (override the above)
  SDKROOT                  the SDK root: system headers and link stubs, a folder or a tar the sdk tool packed
                           (unpacked once per process). (HAO_BUILD_SDK is the older name.)
  with HAO_LLVM_TOOLCHAIN and no SDKROOT: the pinned SDK. The row macos_sdk holds only the SHA256 of the subset
                           the producers read, for one SDK version; it is packed on demand from this Mac's SDK
                           (HAO_SDK_SOURCE, else Xcode's or the Command Line Tools' of that version) into a
                           temporary folder and checked, so nothing Apple's is stored or shared.
  An SDK other than Xcode's is written /SDK in what the compiler writes, so the bytes do not depend on where it is.
  otherwise                Xcode's: xcrun --find clang, clang++ and the macOS SDK

The binary tools (lipo, strip, nm, libtool, install_name_tool) are the llvm-* ones beside CC when CC is an LLVM
prefix's clang, else xcrun's. Nothing here depends on the build Mac's architecture: the toolchain row is universal
and clang's output does not depend on the host it runs on.
"""
import atexit
import glob
import hashlib
import json
import os
import re
from pathlib import Path
import shutil
import subprocess
import tarfile
import tempfile

LLVM_VERSION = '21.1.8'
HERE = Path(__file__).resolve().parent
SDK_ROW = HERE.parents[1] / 'pipeline/inputs/common/macos_sdk'
RESOURCE = 'lib/clang/21'
# the names the multicall binary answers to (llvm-driver dispatches on argv[0])
ALIASES = {'clang': 'llvm', 'clang++': 'llvm', 'ld64.lld': 'llvm', 'lipo': 'llvm', 'llvm-ar': 'llvm', 'llvm-ranlib': 'llvm',
           'llvm-libtool-darwin': 'llvm', 'llvm-lipo': 'llvm', 'llvm-nm': 'llvm', 'llvm-objcopy': 'llvm',
           'llvm-strip': 'llvm', 'llvm-install-name-tool': 'llvm', 'llvm-objdump': 'llvm', 'llvm-otool': 'llvm',
           'llvm-readobj': 'llvm', 'llvm-size': 'llvm'}
# clang's default configuration in the prefix: link with ld64.lld; and two of Apple's clang defaults for Darwin:
# tentative C definitions are common symbols (-fcommon: the witness runtime object is then Xcode's bytes), and an
# undefined TARGET_OS_ macro is a warning, not an error (dyld's sources test TARGET_OS_EXCLAVEKIT before defining it)
CONFIG = '-fuse-ld=lld\n-fcommon\n-Wno-error=undef-prefix\n'
_prefix = None
_sdk = None


def materialize(row, destination):
    """Make the folder DESTINATION an LLVM prefix from the toolchain folder ROW: bin/llvm (a hard link, or a copy
    across volumes), the ALIASES as links to it, lib/clang/21/include from ROW/clang-resource-headers.tar and
    clang's default configuration files (bin/clang.cfg, bin/clang++.cfg: CONFIG). clang finds its resource
    headers, its configuration, ld64.lld and lipo (which it runs for a universal output) beside its own path, so
    any command, including CMake's compiler checks, uses this prefix's tools and no Xcode's."""
    row, destination = Path(row).resolve(), Path(destination)
    (destination / 'bin').mkdir(parents=True)
    binary = destination / 'bin/llvm'
    try:
        os.link(row / 'bin/llvm', binary)
    except OSError:
        shutil.copy2(row / 'bin/llvm', binary)
    for name in ALIASES:
        (destination / 'bin' / name).symlink_to('llvm')
    for name in ('clang.cfg', 'clang++.cfg'):
        (destination / 'bin' / name).write_text(CONFIG)
    with tarfile.open(row / 'clang-resource-headers.tar') as archive:
        archive.extractall(destination / RESOURCE, filter='data')
    return destination


def prefix():
    """The LLVM prefix of HAO_LLVM_TOOLCHAIN for this process (made once, removed at exit), or None."""
    global _prefix
    row = os.environ.get('HAO_LLVM_TOOLCHAIN')
    if not row:
        return None
    if _prefix is None or _prefix[0] != row:
        scratch = tempfile.mkdtemp(prefix='hao-llvm-')
        atexit.register(shutil.rmtree, scratch, True)
        _prefix = (row, materialize(row, Path(scratch) / 'llvm'))
    return _prefix[1]


def _xcrun(name):
    return subprocess.check_output(['xcrun', '--find', name], text=True).strip()


def cc():
    """The C compiler (a path)."""
    p = prefix()
    return os.environ.get('CC') or (str(p / 'bin/clang') if p else _xcrun('clang'))


def cxx():
    """The C++ compiler (a path)."""
    p = prefix()
    return os.environ.get('CXX') or (str(p / 'bin/clang++') if p else _xcrun('clang++'))


def ld():
    """The linker the compilers drive: LD, the prefix's ld64.lld, or None (the compiler's default, Xcode's ld)."""
    p = prefix()
    return os.environ.get('LD') or (str(p / 'bin/ld64.lld') if p else None)


def uses_lld():
    """Whether the linker is lld (which has no equivalent for some ld64 options)."""
    return bool(ld()) and 'lld' in Path(ld()).name


def _sdk_version(folder):
    try:
        return json.loads((Path(folder) / 'SDKSettings.json').read_text()).get('Version')
    except (OSError, ValueError):
        return None


def local_sdks():
    """{folder: version} of the macOS SDKs on this Mac: HAO_SDK_SOURCE, Xcode's and the Command Line Tools'."""
    found = {}
    for p in [os.environ.get('HAO_SDK_SOURCE'),
              *sorted(glob.glob('/Applications/Xcode*.app/Contents/Developer/Platforms/MacOSX.platform/Developer/'
                                'SDKs/MacOSX*.sdk')),
              *sorted(glob.glob('/Library/Developer/CommandLineTools/SDKs/MacOSX*.sdk'))]:
        if p and os.path.isdir(p):
            found.setdefault(os.path.realpath(p), _sdk_version(p))
    return found


def pinned_sdk(keep=True):
    """The SDK the row macos_sdk pins, packed from this Mac's SDK into a temporary folder (removed at exit) and
    checked against the row's sha256; with keep=False, only checked (returns a line saying so). Stops with what is
    expected and how to get it when no SDK here packs to those bytes."""
    lines = [l.split() for l in SDK_ROW.read_text().splitlines() if l.strip() and not l.startswith('#')]
    want, name = lines[0]
    version = re.search(r'MacOSX([0-9.]+)-min\.tar$', name).group(1)
    files = HERE / ('sdk-files-%s.txt' % version)
    import importlib.machinery
    import importlib.util
    loader = importlib.machinery.SourceFileLoader('hao_sdk', str(HERE / 'sdk'))
    spec = importlib.util.spec_from_loader('hao_sdk', loader)
    tool = importlib.util.module_from_spec(spec)
    loader.exec_module(tool)
    seen = []
    for folder, v in local_sdks().items():
        if v != version:
            seen.append('%s (macOS %s SDK)' % (folder, v))
            continue
        scratch = tempfile.mkdtemp(prefix='hao-sdk-')
        atexit.register(shutil.rmtree, scratch, True)
        tool.pack_tree(folder, scratch, files)
        got = hashlib.sha256(tool.tar_bytes(scratch)).hexdigest()
        if got == want:
            if not keep:
                return 'macos_sdk: %s packs to %s, as pinned' % (folder, want[:12])
            return str(Path(scratch) / 'SDK')
        seen.append('%s (macOS %s SDK, packs to %s)' % (folder, v, got[:12]))
    raise SystemExit(
        'The producers compile against the macOS %s SDK: the row macos_sdk expects its subset to pack to %s.\n'
        'Found: %s.\nInstall Xcode %s or the Command Line Tools for Xcode %s (developer.apple.com/download), or set '
        'HAO_SDK_SOURCE to a MacOSX%s.sdk folder. Another SDK version gives other bytes; to build with it anyway '
        '(the helpers will not match their rows) set SDKROOT to it.'
        % (version, want[:12], '; '.join(seen) or 'no macOS SDK', version, version, version))


def _given():
    return bool(os.environ.get('SDKROOT') or os.environ.get('HAO_BUILD_SDK') or os.environ.get('HAO_LLVM_TOOLCHAIN'))


def sdk():
    """The SDK root (a folder)."""
    global _sdk
    given = os.environ.get('SDKROOT') or os.environ.get('HAO_BUILD_SDK')
    if not given and os.environ.get('HAO_LLVM_TOOLCHAIN'):
        if _sdk is None or _sdk[0] != 'pinned':
            _sdk = ('pinned', pinned_sdk())
        return _sdk[1]
    if not given:
        return subprocess.check_output(['xcrun', '--sdk', 'macosx', '--show-sdk-path'], text=True).strip()
    if not given.endswith('.tar'):
        return given
    if _sdk is None or _sdk[0] != given:
        scratch = tempfile.mkdtemp(prefix='hao-sdk-')
        atexit.register(shutil.rmtree, scratch, True)
        with tarfile.open(given) as archive:
            archive.extractall(scratch, filter='data')
        _sdk = (given, str(Path(scratch) / 'SDK'))
    return _sdk[1]


def portable_flags():
    """What a compile adds so that an SDK given by SDKROOT and the prefix made from HAO_LLVM_TOOLCHAIN (clang's
    resource headers), which can be anywhere, are /SDK and /llvm in what it writes (debug information, __FILE__);
    none for Xcode's."""
    def both(path, to):          # the path as given and as clang resolves it (/var is /private/var)
        return ['-ffile-prefix-map=%s=%s' % (q, to) for q in dict.fromkeys((str(path), os.path.realpath(path)))]
    flags = both(sdk(), '/SDK') if _given() else []
    p = prefix()
    return flags + (both(p, '/llvm') if p else [])


def _llvm_dir():
    """The folder of llvm-* tools beside CC, or None (Xcode's clang)."""
    here = Path(cc()).parent
    return here if (here / 'llvm-lipo').exists() else None


def tool(name):
    """A binary tool by its Xcode name: lipo, strip, nm, libtool, install_name_tool, ar, ranlib, otool."""
    llvm = _llvm_dir()
    if llvm is None:
        return _xcrun(name)
    return str(llvm / {'libtool': 'llvm-libtool-darwin', 'install_name_tool': 'llvm-install-name-tool',
                       'otool': 'llvm-otool'}.get(name, 'llvm-' + name))


def link_flags():
    """What a compiler command adds to link with an LD given by the environment (the prefix's clang links with its
    own ld64.lld already). The flag is unused when the command only compiles, which is not a warning."""
    linker = os.environ.get('LD')
    return ['--ld-path=' + linker, '-Wno-unused-command-line-argument'] if linker else []


def c(*args):
    """A C (or Objective-C) compiler command: CC against the SDK, linking with LD."""
    return [cc(), '-isysroot', sdk(), *portable_flags(), *link_flags(), *args]


def cplusplus(*args):
    """A C++ compiler command."""
    return [cxx(), '-isysroot', sdk(), *portable_flags(), *link_flags(), *args]


def cmake_options():
    """The -D options that make a CMake build use these tools (CMake would otherwise find Xcode's)."""
    options = ['-DCMAKE_C_COMPILER=' + cc(), '-DCMAKE_CXX_COMPILER=' + cxx(), '-DCMAKE_OSX_SYSROOT=' + sdk()]
    if _llvm_dir() is not None:
        options += ['-DCMAKE_LIBTOOL=' + tool('libtool'), '-DCMAKE_AR=' + tool('ar'),
                    '-DCMAKE_RANLIB=' + tool('ranlib'), '-DCMAKE_NM=' + tool('nm'),
                    '-DCMAKE_STRIP=' + tool('strip'), '-DCMAKE_INSTALL_NAME_TOOL=' + tool('install_name_tool'),
                    '-DCMAKE_LIPO=' + tool('lipo'), '-DCMAKE_OTOOL=' + tool('otool'),
                    '-DCMAKE_OBJDUMP=' + tool('objdump'), '-DCMAKE_OBJCOPY=' + tool('objcopy')]
    if ld():
        # LLVM's own CMake asks xcrun for ld64 (LD64_EXECUTABLE, which no build here uses) unless it is given
        options += ['-DCMAKE_LINKER=' + ld(), '-DLD64_EXECUTABLE=' + ld()]
    if os.environ.get('LD'):
        options += ['-DCMAKE_%s_LINKER_FLAGS_INIT=--ld-path=%s' % (k, ld()) for k in ('EXE', 'SHARED', 'MODULE')]
    return options


def describe():
    """What made the bytes, for a build record: the compiler's version line, the linker and the SDK."""
    def first(*command):
        p = subprocess.run(command, capture_output=True, text=True)
        return (p.stdout or p.stderr).strip().splitlines()[0] if p.returncode == 0 else None
    root = sdk()
    version = None
    settings = Path(root) / 'SDKSettings.json'
    if settings.is_file():
        import json
        version = json.loads(settings.read_text()).get('Version')
    return dict(cc=first(cc(), '--version'), ld=('ld64.lld ' + LLVM_VERSION) if ld() else 'the compiler\'s default',
                sdk_version=version, toolchain='HAO_LLVM_TOOLCHAIN' if prefix() else ('CC' if 'CC' in os.environ
                                                                                     else 'xcrun'))
