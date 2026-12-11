"""release/build/build's seeds and user-template targets: run src/cache/seeds/seeds or template on a harvest with the pinned
interpreter and put each artifact folder at a fixed name in OUT.

The font registry and the User Template's chrono.sql are SQLite files that the interpreter's SQLite library
rewrites (WAL fold, VACUUM), and its version is in each file's header: the rows were made with SQLite 3.53.4
(Homebrew's python3.14). Another SQLite (python.org's 3.14 has 3.50.4) makes other bytes, so any other interpreter
is refused.
"""
from pathlib import Path
import shutil
import subprocess

PYTHON = '/opt/homebrew/bin/python3.14'
SQLITE = '3.53.4'
HERE = Path(__file__).resolve().parent


def interpreter():
    if not Path(PYTHON).is_file():
        raise SystemExit('seeds: no %s (the rows were made with its SQLite %s)' % (PYTHON, SQLITE))
    got = subprocess.run([PYTHON, '-I', '-c', 'import sqlite3; print(sqlite3.sqlite_version)'],
                         capture_output=True, text=True, check=True).stdout.strip()
    if got != SQLITE:
        raise SystemExit('seeds: %s has SQLite %s, not %s: its SQLite files would differ' % (PYTHON, got, SQLITE))
    return PYTHON


def run(out, program, harvest, kinds):
    if not harvest:
        raise SystemExit('seeds: give the harvest (--with harvest=PATH, or template-harvest=PATH)')
    work = out / '.make'
    work.mkdir()
    subprocess.run([interpreter(), '-I', str(HERE / program), str(Path(harvest).resolve()), '--out', str(work)],
                   check=True, stdout=subprocess.DEVNULL)
    for kind, name in kinds:
        made = sorted(work.glob(kind + '-*'))
        if len(made) != 1:
            raise SystemExit('seeds: %s made %d %s folders' % (program, len(made), kind))
        made[0].rename(out / name)
    shutil.rmtree(work)


def seeds(out, harvest=None):
    """OUT/shader-caches, OUT/icon-caches and OUT/font-registry from a collect.sh harvest."""
    run(out, 'seeds', harvest, [(k, k) for k in ('shader-caches', 'icon-caches', 'font-registry')])


def user_template(out, template_harvest=None):
    """OUT/payload (user-template.cpio, build.json, SHA256SUMS) from a collect-template.sh harvest."""
    run(out, 'template', template_harvest, [('user-template', 'payload')])
