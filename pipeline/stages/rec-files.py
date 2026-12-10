#!/usr/bin/env python3
"""rec-files.py: what each recovery recipe installs on the Recovery (BaseSystem), read from its patch.json "files"
(patches.py check and the recipes' tests read it; the installer's Recovery is made from the same declarations by
pipeline/materialize.py and src/installer/installer-boot/prepare). One line per file, in the recipe's order with every
move first:

  move     DEST  FROM        the BaseSystem's own file FROM, moved to DEST unchanged (origin "moved_from")
  system   DEST              DEST (a file or a whole folder) replaced by the root-patched System's (origin "system")
  install  DEST  SRC  MODE   SRC of the recipe folder (origin "file": src/..., "build": a make.sh output in build/)
                             installed root:wheel with MODE (install "mode"); missing parents root:wheel 0755
  contents DEST  SRC         SRC written over the existing DEST, its owner and mode kept (install "keep": true)

An edits entry is the Recovery's kernel collection (kexts.txt, an edit spec with kc.link); nothing is listed for it.
Any other declaration stops: a recovery recipe has no script of its own."""


def entries(p):
    """[(action, dest, src, mode)] of patch.json P's declared files, moves first."""
    moves, rest = [], []
    for f in p.get('files') or []:
        path, origin, inst = f['path'], f.get('origin'), f.get('install') or {}
        if 'edits' in f or 'changes' in f:
            continue                                   # the kernel collection, rebuilt by recovery.sh
        if f.get('layer') or path.startswith('EFI/'):
            continue                                   # the installer's EFI partition (OpenCore adds the kexts), not the BaseSystem
        if f.get('tree') and origin.get('row') and not f.get('unpack'):   # a folder of a row, merged (ditto) at DEST
            rest.append(('tree', path, 'inputs/%s/%s' % (origin['row'], f.get('source') or ''), ''))
            continue
        if f.get('unpack') and origin.get('row'):       # a tar row unpacked at DEST (rec-python), root:wheel
            rest.append(('untar', path, 'inputs/' + origin['row'] + (f.get('source') or '!'), ''))
            continue
        if origin.get('moved_from'):
            moves.append(('move', path, origin['moved_from'], ''))
        elif origin.get('system'):
            rest.append(('system', path, '', ''))
        elif origin.get('file') or origin.get('build') or origin.get('row'):
            # a row (a release asset), staged at inputs/ROW
            src = origin['file'] if origin.get('file') else 'build/' + origin['build'] if origin.get('build') else \
                'inputs/' + origin['row'] + (f['source'] if (f.get('source') or '').startswith('!') else '')
            if inst.get('keep'):
                rest.append(('contents', path, src, ''))
            elif inst.get('mode'):
                rest.append(('install', path, src, inst['mode']))
            else:
                raise ValueError('%s: an installed file needs "install": {"mode"} or {"keep": true}' % path)
        else:
            raise ValueError('%s: a recovery file comes from "file", "build", "row", "system" or "moved_from"' % path)
    return moves + rest

