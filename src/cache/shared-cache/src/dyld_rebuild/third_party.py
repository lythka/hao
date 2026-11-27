"""Third-party source these tools compile against: the repository's third_party/ submodules at their pins
(third_party/fetch frida-gum swift)."""
from pathlib import Path
import runpy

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
