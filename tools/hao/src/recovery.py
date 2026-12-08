"""The files the installer's Recovery gets on top of Apple's BaseSystem: the recovery set's overlays, made as this user.
`hao create-installer`, `--netboot`, the release's cut and the hao app all use this; installing them into the image, as
root, is src/installer/installer-boot/prepare.

  recovery.py ASSEMBLY.json BASESYSTEM.dmg WORK

(the hao app) makes them in the new folder WORK and writes WORK/recovery.json: {"overlays": [folder...], "kexts": the
overlay for the installer's EFI partition or null, "order": [bundle identifier...], "grow": how much the image grows}.
"""
import contextlib
import io
import json
import os
from pathlib import Path
import plistlib
import runpy
import shutil
import subprocess
import sys

if __name__ == '__main__':
    sys.path.insert(0, str(Path(__file__).resolve().parent))        # -I leaves it out

import builder as BUILD  # noqa: E402
from console import Stopped  # noqa: E402

TOP = Path(__file__).resolve().parents[3]
NOT_TOUCHED = 'the USB drive was not touched'     # steps shared with --netboot
RECOVERY_SET = 'recovery'          # pipeline/sets/recovery.txt: the installer's own patch set (the rec-* recipes)
RECOVERY_PACKS = 'recovery,recovery-mbp92'   # opt-in packs; each is used for a target its detect rule selects
RECOVERY_GROW = '3200m'            # the BaseSystem grown to hold the overlay (the Python)


def expand_kdk(asm, dest):
    """The donor build's KDK (row kdk, hash-checked) expanded as stages/inputs.sh expands it: the dmg attached read
    only, its KernelDebugKit.pkg expanded (pkgutil, no administrator access), the payload's System/Library/Extensions
    kept at DEST/System/Library/Extensions: the Tahoe kexts with their executables, which the Recovery's OpenCore adds.
    Returns DEST; with KDK_EXPANDED in the environment, that folder (lock.py expanded-kdk) and nothing is expanded."""
    dmg = lock_path(TOP / 'pipeline' / 'inputs' / asm['donor_build'], 'kdk')
    given = os.environ.get('KDK_EXPANDED')
    if given:
        # the hao app expanded this kit already (a Recovery has no pkgutil): the folder is checked, then read in place
        r = subprocess.run([sys.executable, '-I', str(TOP / 'pipeline' / 'lock.py'), 'expanded-kdk', given, str(dmg)],
                           capture_output=True)
        if r.returncode:
            raise Stopped('the Kernel Debug Kit could not be read', cause=r.stderr.decode(errors='replace').strip()[:300],
                          untouched=NOT_TOUCHED)
        return Path(r.stdout.decode().strip())
    mount, expanded = Path(dest).parent / 'kdk-mount', Path(dest).parent / 'kdk-expanded'
    mount.mkdir(parents=True)
    if subprocess.run(['hdiutil', 'attach', '-readonly', '-nobrowse', '-noverify', '-mountpoint', str(mount), str(dmg)],
                      capture_output=True).returncode:
        raise Stopped('the Kernel Debug Kit could not be read', untouched=NOT_TOUCHED)
    try:
        r = subprocess.run(['pkgutil', '--expand-full', str(mount / 'KernelDebugKit.pkg'), str(expanded)],
                           capture_output=True)
    finally:
        subprocess.run(['hdiutil', 'detach', str(mount)], capture_output=True)
    ext = expanded / 'KDK.pkg' / 'Payload' / 'System' / 'Library' / 'Extensions'
    if r.returncode or not ext.is_dir():
        raise Stopped('the Kernel Debug Kit could not be expanded', untouched=NOT_TOUCHED)
    (Path(dest) / 'System' / 'Library').mkdir(parents=True)
    ext.rename(Path(dest) / 'System' / 'Library' / 'Extensions')
    shutil.rmtree(expanded, ignore_errors=True)
    return Path(dest)


def recovery_packs(target):
    """The RECOVERY_PACKS TARGET (pipeline/targets/NAME.json) takes, by each pack's detect rule (any Intel Mac, its
    board id): the generic target gets the common Recovery recipes, not the MacBookPro9,2's drivers."""
    board = json.loads(Path(target).read_text()).get('board_id')
    out = []
    for name in RECOVERY_PACKS.split(','):
        d = json.loads((TOP / 'packs' / (name + '.json')).read_text()).get('detect', {})
        if d.get('any_intel') or board in d.get('board_ids', []):
            out.append(name)
    return ','.join(out)


def recovery_set(packs, out):
    """The recovery set's recipes in its order, only those of PACKS (recovery_packs), written to OUT: the recipes of
    a pack the target does not take are left out before their requirements (an Ivy Bridge GPU) are checked."""
    patches = runpy.run_path(str(TOP / 'pipeline' / 'patches.py'))
    keep = [n for n in patches['names'](str(TOP / 'pipeline' / 'sets' / (RECOVERY_SET + '.txt')))
            if json.loads((TOP / 'patches' / n / 'patch.json').read_text()).get('pack') in packs.split(',')]
    Path(out).write_text(''.join(n + '\n' for n in keep))
    return out


def recovery_overlay(c, asm, source, work, options=()):
    """The Recovery's overlays (pipeline/materialize.py over the recovery set, through the edit engine and signing, as
    for every image recipe), made as this user: SOURCE (the stock BaseSystem) is attached read only for the files a
    recipe moves aside. Returns the overlay folders. A path that is deferred (the kexts and IO80211 the root-patched
    System gives, the Recovery kernel collection: not made on this Mac) is reported and left out; an unresolved one
    stops, with OPTIONS for what to do."""
    mat = runpy.run_path(str(TOP / 'pipeline' / 'materialize.py'))
    base = Path(work) / 'base'
    base.mkdir()
    out = Path(work) / 'overlay'
    attached = subprocess.run(['hdiutil', 'attach', '-readonly', '-nomount', '-noverify', '-plist', str(source)],
                              capture_output=True)
    if attached.returncode:
        raise Stopped('the Recovery could not be read', cause=attached.stderr.decode(errors='replace')[:300],
                      untouched=NOT_TOUCHED)
    entities = plistlib.loads(attached.stdout).get('system-entities', [])
    whole = next((e['dev-entry'] for e in entities if e.get('dev-entry', '')[9:].isdigit()), None)
    try:
        volume = None
        for e in entities:
            dev = e.get('dev-entry')
            info = subprocess.run(['diskutil', 'info', '-plist', dev], capture_output=True).stdout if dev else b''
            if info and plistlib.loads(info).get('VolumeName') == 'macOS Base System':
                volume = dev
        if not volume or subprocess.run(['diskutil', 'mount', 'readOnly', '-mountPoint', str(base), volume],
                                        capture_output=True).returncode:
            raise Stopped('the Recovery could not be read (no macOS Base System volume)',
                          untouched=NOT_TOUCHED)
        kdk = expand_kdk(asm, Path(work) / 'kdk')
        with contextlib.redirect_stdout(io.StringIO()):
            target = BUILD.target_file(asm)
            packs = recovery_packs(target)
            report, _ = mat['run'](str(recovery_set(packs, Path(work) / 'recovery-set.txt')), str(target),
                                   asm['donor_build'], str(out), packs=packs, base_root=str(base),
                                   expanded={'kdk': str(kdk)})
    finally:
        subprocess.run(['diskutil', 'unmount', str(base)], capture_output=True)
        if whole:
            subprocess.run(['hdiutil', 'detach', whole], capture_output=True)
    for r in report:
        if r['outcome'] != 'made':
            c.event('recovery.path', path=r['path'], outcome=r['outcome'], reason=r.get('reason'))
    bad = [r for r in report if r['outcome'] not in ('made', 'deferred')]
    if bad:
        raise Stopped('the installer\'s Recovery files could not be made', cause='%s: %s' % (bad[0]['path'],
                      bad[0].get('reason')), options=options, untouched=NOT_TOUCHED)
    return split_efi(out)


def split_efi(out):
    """(BaseSystem overlays, the EFI overlay or None, kext order) of materialize's OUT: the recipes' EFI/ files (the
    Recovery's kexts, which OpenCore adds) move to their own overlay OUT/recovery-esp, written onto the installer's EFI
    partition, never into the BaseSystem. The order is the recipes' kexts.txt in the recovery set's order."""
    esp = Path(out) / 'recovery-esp'
    moved = {}
    for manifest in sorted(Path(out).glob('*/manifest.json')):
        m = json.loads(manifest.read_text())
        efi = {k: v for k, v in m['files'].items() if k.startswith('EFI/')}
        if not efi:
            continue
        for rel, meta in efi.items():
            dest = esp / 'files' / rel
            dest.parent.mkdir(parents=True, exist_ok=True)
            (manifest.parent / 'files' / rel).rename(dest)
            moved[rel] = meta
        m['files'] = {k: v for k, v in m['files'].items() if k not in efi}
        m['dirs'] = {k: v for k, v in (m.get('dirs') or {}).items() if not k.startswith('EFI')}
        manifest.write_text(json.dumps(m, indent=1, sort_keys=True) + '\n')
    if moved:
        (esp / 'manifest.json').write_text(json.dumps(dict(format=1, pack='recovery-esp', phase='installer',
                                                           files=moved), indent=1, sort_keys=True) + '\n')
    order = []
    for line in (TOP / 'pipeline' / 'sets' / (RECOVERY_SET + '.txt')).read_text().splitlines():
        name = line.split('#')[0].strip()
        k = TOP / 'patches' / name / 'kexts.txt' if name else None
        if k and k.is_file():
            order += [l.strip() for l in k.read_text().splitlines() if l.strip() and not l.startswith('#')]
    overlays = sorted(str(m.parent) for m in Path(out).glob('*/manifest.json') if m.parent != esp)
    return overlays, (str(esp) if moved else None), order


def lock_path(*argv):
    """pipeline/lock.py path ...: an input row's file, hash-checked."""
    r = subprocess.run([sys.executable, '-I', str(TOP / 'pipeline' / 'lock.py'), 'path'] + [str(x) for x in argv],
                       stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if r.returncode:
        raise Stopped('a file the installer needs is missing or damaged', cause=r.stderr.decode(errors='replace').strip()[:300],
                      untouched=NOT_TOUCHED)
    return Path(r.stdout.decode().strip())


def main(argv):
    if len(argv) != 4:
        raise SystemExit(__doc__)
    assembly, source, work = (Path(x).resolve() for x in argv[1:])
    import types
    events = []
    c = types.SimpleNamespace(event=lambda name, **kw: events.append(dict(kw, ev=name)))
    work.mkdir(mode=0o700)
    try:
        overlays, kexts, order = recovery_overlay(c, json.loads(assembly.read_text()), source, work)
    except Stopped as x:
        print('@hao ' + json.dumps(dict(ev='stop', what=x.what, why=x.why, cause=x.cause, untouched=x.untouched,
                                        options=x.options)), flush=True)
        return 1
    for e in events:
        print('%s: %s (%s)' % (e.get('path'), e.get('outcome'), e.get('reason')), flush=True)
    (work / 'recovery.json').write_text(json.dumps(dict(overlays=overlays, kexts=kexts, order=order, grow=RECOVERY_GROW),
                                                   indent=1) + '\n')
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
