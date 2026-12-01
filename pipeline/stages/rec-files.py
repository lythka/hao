#!/usr/bin/env python3
"""rec-files.py PATCHES.txt REC_DIR: the file list each recovery recipe installs on the Recovery (BaseSystem), from
its patch.json "files", for pipeline/stages/recovery.sh. Writes REC_DIR/NN-NAME/files.tsv (tab-separated) for every
recipe staged there, in the recipe's order with every move first:

  move     DEST  FROM        the BaseSystem's own file FROM, moved to DEST unchanged (origin "moved_from")
  system   DEST              DEST (a file or a whole folder) replaced by the root-patched System's (origin "system")
  install  DEST  SRC  MODE   SRC of the staged recipe folder (origin "file": src/..., "build": a make.sh output in
                             build/) installed root:wheel with MODE (install "mode"); missing parents root:wheel 0755
  contents DEST  SRC         SRC written over the existing DEST, its owner and mode kept (install "keep": true)

An edits entry is the Recovery's kernel collection (kexts.txt, an edit spec with kc.link): recovery.sh rebuilds it
after the files; nothing is listed for it. Any other declaration stops: a recovery recipe has no script of its own.
Python 3.9+ (the host's)."""
import json
import os
import sys

TOP = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))


def entries(p):
    """[(action, dest, src, mode)] of patch.json P's declared files, moves first."""
    moves, rest = [], []
    for f in p.get('files') or []:
        path, origin, inst = f['path'], f.get('origin'), f.get('install') or {}
        if 'edits' in f:
            continue                                   # the kernel collection, rebuilt by recovery.sh
        if origin.get('moved_from'):
            moves.append(('move', path, origin['moved_from'], ''))
        elif origin.get('system'):
            rest.append(('system', path, '', ''))
        elif origin.get('file') or origin.get('build'):
            src = origin['file'] if origin.get('file') else 'build/' + origin['build']
            if inst.get('keep'):
                rest.append(('contents', path, src, ''))
            elif inst.get('mode'):
                rest.append(('install', path, src, inst['mode']))
            else:
                raise ValueError('%s: an installed file needs "install": {"mode"} or {"keep": true}' % path)
        else:
            raise ValueError('%s: a recovery file comes from "file", "build", "system" or "moved_from"' % path)
    return moves + rest


def main(argv):
    if len(argv) != 2:
        sys.exit(__doc__)
    patches_txt, rec = argv
    for i, line in enumerate(l for l in open(patches_txt).read().splitlines() if l.split()):
        name = line.split()[1]
        folder = os.path.join(rec, '%02d-%s' % (i + 1, name))
        p = json.load(open(os.path.join(TOP, 'patches', name, 'patch.json')))
        if 'target_step' in p:
            raise SystemExit('rec-files.py: %s declares a target step; recovery recipes install files only' % name)
        rows = entries(p)
        for action, dest, src, mode in rows:
            if any('|' in x or '\n' in x for x in (dest, src)):
                raise SystemExit('rec-files.py: %s: a path with | or a newline: %s' % (name, dest))
            if action in ('install', 'contents') and not os.path.isfile(os.path.join(folder, src)):   # a move's src is in the BaseSystem
                raise SystemExit('rec-files.py: %s: %s is not in the staged recipe (%s)' % (name, src, dest))
        with open(os.path.join(folder, 'files.txt'), 'w') as out:
            for row in rows:
                out.write('|'.join(row) + '\n')
        print('rec-files.py: %s: %d files' % (name, len(rows)))


if __name__ == '__main__':
    main(sys.argv[1:])
