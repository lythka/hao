"""Another release/build/build target's output folder, for a producer that compiles against it (--with KEY=OUT/NAME)."""
from pathlib import Path
import runpy

REPO = Path(__file__).resolve().parents[4]


def driver():
    """release/build/build's functions (table, read_lock, row, sha256)."""
    return runpy.run_path(str(REPO / 'release/build/build'))


def checked(name, folder):
    """FOLDER (a Path), refused unless it is a build of target NAME: each of NAME's outputs in it is its lock line's
    bytes."""
    build = driver()
    folder = Path(folder).resolve()
    lock = build['read_lock']()
    for o in build['table']()[name]['outputs']:
        want, f = lock.get('%s/%s' % (name, o)), folder / o
        if not f.is_file() or (build['sha256'](f), f.stat().st_size) != want:
            raise SystemExit('%s is not a build of %s: %s is not its lock line (release/build/build %s --check)'
                             % (folder, name, o, name))
    return folder


def row(name):
    """The file input row NAME pins (store/), hash-checked."""
    return Path(driver()['row'](name))
