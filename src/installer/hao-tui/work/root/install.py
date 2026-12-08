# Run as root by hao's helper, from its own memory (python3 -c): hao's one overlay installer, over the mounted Recovery.
# FOLDER holds livepatch.py, checked by the helper. What installer-boot/prepare's install_overlays does.
import sys
folder, mount, state, *overlays = sys.argv[1:]
sys.path.insert(0, folder)
import livepatch as LP
try:
    loaded = [LP.load_overlay(o) for o in overlays]
    for m in loaded:
        for kind in ('files', 'dirs', 'links'):     # livepatch checks no link's path: it could lead out of the image
            for path in m.get(kind) or ():
                if any(part in ('', '.', '..') for part in path.split('/')):
                    sys.exit('an overlay names a path outside the Recovery: %r' % path)
    record = LP.apply(loaded, mount, state, mode='installer')
except LP.PatchError as x:
    sys.exit(str(x))
files = (record or {}).get('files', [])
bad = [f['path'] for f in files if f.get('not_set')]
if bad:
    sys.exit('owners or flags were not set on %d Recovery files' % len(bad))
print('%d files' % len(files))
