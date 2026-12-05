"""Third-party source these tools compile against: the repository's third_party/ submodules at their pins
(third_party/fetch frida-gum swift)."""
import hashlib
from pathlib import Path
import runpy
import tarfile

REPO = Path(__file__).resolve().parents[5]


def checkout(name):
    return runpy.run_path(str(REPO / 'third_party/fetch'))['checkout'](name)


def frida_gum():
    """The folder holding frida-gum's unchanged gumx86relocator.h (and nothing else: the sparse checkout keeps its
    neighbours, which would shadow the devkit's declarations, out)."""
    return checkout('frida-gum') / 'gum/arch-x86'


def frida_gum_license():
    return checkout('frida-gum') / 'COPYING'


def swift_remote_mirror():
    """The folder holding Swift's unchanged SwiftRemoteMirror headers."""
    return checkout('swift') / 'include/swift/SwiftRemoteMirror'


def fetched(name):
    """Whether submodule NAME is fetched at its pin (tests that compile against it skip otherwise)."""
    try:
        checkout(name)
    except SystemExit:
        return False
    return True


GUM_VERSION = '17.25.0'
GUM_SHA256 = '9b5aa3fc08149a1bc972a25a81f87f170f7205e2f805498475ee012d7825c8f5'


def gum_devkit(devkit, output):
    """Unpack the pinned Frida Gum macos-x86_64 devkit (a source dependency, not a build output) into OUTPUT/gum."""
    if hashlib.sha256(devkit.read_bytes()).hexdigest() != GUM_SHA256:
        raise ValueError('expected Frida Gum 17.25.0 macos-x86_64 devkit')
    gum = output / 'gum'
    gum.mkdir()
    with tarfile.open(devkit) as archive:
        for name in ('frida-gum.h', 'libfrida-gum.a', 'frida-gum-example.c'):
            (gum / name).write_bytes(archive.extractfile('./' + name).read())
    return gum
