#!/usr/bin/env python3
"""Reject unapproved paths in the runtime tree: a commit, every commit of a history, or the checkout as it is
(--worktree: tracked files and new ones git does not ignore, so it fails before the commit does)."""
import argparse
from pathlib import Path
import subprocess


ALLOWLIST = 'releases/runtime-files.txt'
LEGACY_ALLOWLIST = 'distribution/runtime-files.txt'   # before the layout move


MAX_BYTES = 1_000_000                                 # a file larger than this is an artifact, not source


def check_worktree(repo):
    """What the checkout would fail with once committed, one line per file."""
    repo = Path(repo)
    names = subprocess.check_output(['git', '-C', str(repo), 'ls-files', '-z', '--cached', '--others', '--exclude-standard'])
    names = sorted({n.decode() for n in names.split(b'\0') if n})
    allowed = set((repo / ALLOWLIST).read_text().splitlines()) - {''}
    present = [n for n in names if (repo / n).is_file() or (repo / n).is_symlink()]
    bad = ['%s: not in %s; add it there if it belongs in the repository' % (n, ALLOWLIST) for n in present if n not in allowed]
    bad += ['%s: listed in %s but not in the tree' % (n, ALLOWLIST) for n in sorted(allowed - set(present))]
    for n in present:
        path = repo / n
        if path.is_symlink():
            bad.append('%s: a symbolic link' % n)
        elif path.stat().st_size > MAX_BYTES:
            bad.append('%s: %d bytes, over %d' % (n, path.stat().st_size, MAX_BYTES))
    return bad


def check(repo, ref='HEAD', history=False):
    def git(*args):
        return subprocess.check_output(['git', '-C', str(repo), *args])

    def allowlist(commit):
        for path in (ALLOWLIST, LEGACY_ALLOWLIST):
            listed = git('ls-tree', '--name-only', commit, '--', path).decode().strip()
            if listed:
                return set(git('show', commit + ':' + path).decode().splitlines())
        raise ValueError('no allowlist in ' + commit)

    # With --history each commit is held to the allowlist it carried.
    refs = git('rev-list', ref).decode().splitlines() if history else [ref]
    failures = []
    for commit in refs:
        allowed = allowlist(commit)
        entries = git('ls-tree', '-rz', commit).split(b'\0')
        for entry in filter(None, entries):
            meta, raw_path = entry.split(b'\t', 1)
            path = raw_path.decode()
            mode, kind, oid = meta.decode().split()
            if path not in allowed or kind != 'blob' or mode not in ('100644', '100755'):
                failures.append((commit, path))
    if failures:
        raise ValueError('unapproved distribution paths: ' + repr(failures[:10]))
    return len(refs)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('--repo', type=Path, default=Path(__file__).resolve().parents[1])
    parser.add_argument('--ref', default='HEAD')
    parser.add_argument('--history', action='store_true')
    parser.add_argument('--worktree', action='store_true')
    args = parser.parse_args()
    if args.worktree:
        found = check_worktree(args.repo)
        print('\n'.join(found) or 'distribution check: the checkout passed')
        raise SystemExit(1 if found else 0)
    print('distribution check: %d commit(s) passed' % check(args.repo, args.ref, args.history))
