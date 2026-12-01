"""hao create-installer --netboot: the installer for a MacBook Pro served from this Mac over an Ethernet cable.

    hao create-installer --netboot [--bundle DIR]... [--lan [--allow-mac MAC]...] [--dry-run]

MacBookPro9,2 only (the generic image is never offered NetBoot). Each DIR is an image `hao build-image` made (an
`ssdimg bundle` folder, the one format every way in uses) or a folder of them; the MacBookPro9,2 ones are offered.
hao asks for the password once, makes the same installer create-installer writes to a drive, as a NetBoot image on
this Mac, and then serves one install:

  SRV/tftp/snponly.efi             the NetBoot booter (iPXE), input row netboot_booter (src/build netboot-booter):
                                   pinned and downloaded like every release file, never built on a user's Mac
  SRV/http/<model>/netrec.img      the Recovery, made by stick.write_netrec (the one writer pipeline/stages/netrec.sh
                                   uses too) from the USB installer's own pieces: the target's OpenCore (installer.
                                   stick_inputs) and the Recovery with the installer's startup (installer.
                                   installer_recovery)
  SRV/images/<id> -> DIR           each image, what the Recovery's installer lists and pulls, read-only, after the
                                   handshake
  SRV/files/                       with no --bundle (the MacBook Pro builds its image itself, hao build-image in the
                                   installer): hao.tar (hao's files, stick.hao_files, as the USB installer's HAO
                                   volume has them), release.json and its checksums and signatures, and mirror/sha256
                                   -> the download cache, every file the release pins downloaded first by
                                   installer.download (the step create-installer runs): the installer sets
                                   HAO_MIRROR=http://SERVER:PORT/files/mirror and checks each file by its sha256, so
                                   a direct cable, which has no internet, is enough. A row the release streams (read
                                   by range, never downloaded) still comes from the internet.

The server is src/installer/netboot/netboot-server.py, run in the foreground as root (DHCP, TFTP and BPF need it)
for this one install: --once stops it when the MacBook Pro reports a verified install; Ctrl-C stops it sooner. It is
never installed in launchd. The MacBook Pro pulls: its user picks the image and the disk and confirms the erase there;
this Mac only serves files, and only after its user typed yes to the code both screens show (the handshake in
src/installer/netboot/README.md).
"""
import datetime
import os
from pathlib import Path
import re
import runpy
import shutil
import subprocess
import sys

from console import Stopped, human_size
import builder as BUILD
import installer as INST
import stick as STICK

TOP = Path(__file__).resolve().parents[3]
SERVER = TOP / 'src' / 'installer' / 'netboot' / 'netboot-server.py'
BOOTER_ROW = 'netboot_booter'
# firmware behaviour (NetBoot, the booter, sanboot of the Recovery) is proven on this model only (netboot README)
MODELS = ('MacBookPro9,2',)
NAMES = {'MacBookPro9,2': 'the MacBook Pro'}
BUNDLE_ID = re.compile(r'^[A-Za-z0-9][A-Za-z0-9._,+-]{0,99}$')     # netboot-server.py's rule for a bundle's id
WORK = Path.home() / 'Library' / 'Caches' / 'hao' / 'netboot'
PASSWORD = 'Password to start the MacBook Pro from this Mac: '


def bundles(paths, model):
    """[(id, folder, IMAGE's key/values)] for MODEL from PATHS (bundle folders, or folders of them), ids unique;
    an image for another model is left out (said on the console by the caller)."""
    found, other, seen = [], [], set()
    for path in paths:
        p = Path(path).expanduser().resolve()
        items = [p] if (p / 'IMAGE').is_file() else sorted(q for q in p.iterdir() if (q / 'IMAGE').is_file()) \
            if p.is_dir() else []
        if not items:
            raise Stopped('%s holds no image (an IMAGE file, as hao build-image makes)' % p,
                          untouched='nothing was done', code=2)
        for q in items:
            ident, folder, kv = read_bundle(q)
            if kv.get('model') and kv['model'] != model:
                other.append((folder, kv['model']))
                continue
            base, n = ident, 2
            while ident in seen:
                ident, n = '%s-%d' % (base, n), n + 1
            seen.add(ident)
            found.append((ident, folder, kv))
    return found, other


def read_bundle(path):
    """(id, folder, IMAGE's key/values) of the ssdimg bundle at PATH; Stopped when it is none."""
    folder = Path(path).expanduser().resolve()
    image = folder / 'IMAGE'
    if not image.is_file():
        raise Stopped('%s is not an image bundle (it has no IMAGE file)' % folder,
                      options=['name the folder the build made (ssdimg bundle)'], untouched='nothing was done', code=2)
    kv = dict(l.split('=', 1) for l in image.read_text(errors='replace').splitlines() if '=' in l)
    if kv.get('format') != 'ssdstream1':
        raise Stopped('%s is not an image bundle (format %s)' % (folder, kv.get('format') or 'unknown'),
                      untouched='nothing was done', code=2)
    ident = folder.name if BUNDLE_ID.match(folder.name) else 'macos27'
    return ident, folder, kv


def bundle_bytes(folder):
    return sum(p.stat().st_size for p in Path(folder).iterdir() if p.is_file())


def instructions(model, lan=False, images=True):
    """What the user does, in plain words, once the server runs (IMAGES: this Mac offers built images; else the
    MacBook Pro builds its own)."""
    name = NAMES.get(model, 'the ' + model)
    return [
        ('Connect both Macs to the same router with Ethernet cables.' if lan else
         'Connect an Ethernet cable from this Mac to %s (an Ethernet adapter on this Mac works).' % name),
        'Restart %s and hold the N key until the Apple logo appears.' % name,
    ] + ([
        'On %s, choose Install macOS Golden Gate, then the image and the disk, and click Install.' % name,
        'When %s shows a code, check that this Mac shows the same code, then type yes here.' % name,
        'This Mac stops serving when %s reports the install is done. Press Ctrl-C to stop sooner.' % name,
    ] if images else [
        'On %s, the installer builds macOS 27 and installs it, with the files this Mac downloaded.' % name,
        'Keep this Mac on until %s has finished. Then press Ctrl-C here to stop serving.' % name,
    ])


def server_argv(python, srv, images, log, lan=False, allow_mac=(), files=None):
    """The server's command line, run as root through sudo -n (the password asked once before). With FILES (no
    images: the MacBook Pro builds its own) it serves until Ctrl-C: no install reports to it."""
    argv = ['sudo', '-n', python, '-I', str(SERVER), '--srv', str(srv), '--images', str(images)] + (
        ['--files', str(files)] if files else ['--once']) + ['--plain', '--log', str(log)]
    if lan:
        argv.append('--lan')
    for m in allow_mac:
        argv += ['--allow-mac', m]
    return argv


def need_bytes(basesystem, opencore):
    """Free space the preparation takes on this Mac: the prepared Recovery, and netrec.img made as a disk image then
    converted (two copies at once)."""
    boot = STICK.boot_mb(Path(basesystem).stat().st_size, Path(opencore).stat().st_size) * STICK.MB
    return Path(basesystem).stat().st_size + 2 * boot


def inputs(a):
    """(BaseSystem.dmg, the target's OpenCore ESP tar, the booter): the USB installer's own inputs
    (installer.stick_inputs) and the booter row, each hash-checked."""
    profile = BUILD.mac(a)
    _, asm = BUILD.assembly(getattr(a, 'assembly', None), profile)
    basesystem, opencore = INST.stick_inputs(a, asm)
    return basesystem, opencore, INST.lock_path(TOP / 'pipeline' / 'inputs' / 'common', BOOTER_ROW)


def make_inputs(a, c, inputs_of=None, download=None, make_rows=None):
    """inputs(A), made first when this hao folder has not made them yet (a fresh release download: the Recovery's
    BaseSystem is a row made on this Mac from Apple's Tahoe installer). The steps are create-installer's own: every file
    the release pins downloaded and checked (installer.download), then the rows made on this Mac (installer.make_rows).
    Returns inputs(A), or None in a dry run that would have to make them."""
    inputs_of = inputs_of or inputs
    try:
        return inputs_of(a)
    except Stopped:
        release_path = Path(getattr(a, 'release', None) or TOP / 'tools' / 'hao' / 'release.json')
        release = INST.load_release(release_path)
        if release is None:
            raise
    cache = Path(getattr(a, 'cache', None) or BUILD.BUILDS.parent)
    if not getattr(a, 'assembly', None):
        a.assembly = INST.release_assembly(release, BUILD.image_profile(a))
    release_path, release = INST.profile_release(a, release_path, release, cache)
    c.item('the installer\'s files are made first, from the release and Apple\'s downloads', 'quiet')
    if not a.dry_run:
        cache.mkdir(parents=True, exist_ok=True)
    (download or INST.download)(c, release_path, cache, runpy.run_path(str(INST.ACQUIRE)), a.dry_run,
                                label='Download', untouched='nothing was served')
    if a.dry_run:
        return None
    c.build_task = c.task('Preparing the installer\'s files', 'quiet')
    try:
        (make_rows or INST.make_rows)(a, c, release_path, cache, None, untouched='nothing was served')
    finally:
        c.build_task.end(True)
    return inputs_of(a)


RELEASE_FILES = ('release.json', 'release.json.sig', 'SHA256SUMS', 'SHA256SUMS.sig')


def prepare_files(a, c, srv, run_download=None):
    """SRV/files for a MacBook Pro that builds its image itself: hao, the release and its downloads (module doc).
    Returns whether a release (and so the downloads) is offered."""
    import tarfile
    files = srv / 'files'
    files.mkdir()
    with tarfile.open(files / 'hao.tar', 'w') as tar:
        for rel in STICK.hao_files(TOP):
            if rel.split('/', 1)[0] not in STICK.SKIP:
                tar.add(TOP / rel, arcname='hao/' + rel, recursive=False)
    release = Path(a.release) if getattr(a, 'release', None) else TOP / 'tools' / 'hao' / 'release.json'
    if not release.is_file():
        c.item('no release.json beside hao: the MacBook Pro downloads what it needs from the internet', 'quiet')
        return False
    for name in RELEASE_FILES:
        if (release.parent / name).is_file():
            shutil.copyfile(release.parent / name, files / name)
    cache = Path(getattr(a, 'cache', None) or INST.BUILD.BUILDS.parent)
    if run_download is None:
        import runpy
        run_download = lambda: INST.download(c, release, cache, runpy.run_path(str(INST.ACQUIRE)), False)
    run_download()
    (files / 'mirror').mkdir()
    (files / 'mirror' / 'sha256').symlink_to(cache / 'sha256')
    return True


def prepare_srv(a, c, host, work, model, images):
    """SRV with the booter, the Recovery and the images; returns its path."""
    basesystem, opencore, booter = inputs(a)
    srv = work / 'srv'
    free = shutil.disk_usage(work).free
    need = need_bytes(basesystem, opencore)
    if free < need:
        raise Stopped('this Mac needs %s free to prepare the installer, and has %s' % (human_size(need),
                                                                                     human_size(free)),
                      options=['free some space and run the same command again'], untouched='nothing was served',
                      code=3)
    (srv / 'tftp').mkdir(parents=True)
    shutil.copyfile(booter, srv / 'tftp' / 'snponly.efi')
    (srv / 'images').mkdir()
    for ident, folder, _ in images:
        (srv / 'images' / ident).symlink_to(folder)
    c.build_task = c.task('Preparing the installer for %s' % NAMES.get(model, model), 'quiet')
    try:
        _, asm = BUILD.assembly(getattr(a, 'assembly', None), BUILD.mac(a))   # the recovery set's target and donor
        with INST.installer_recovery(c, host, basesystem, asm=asm) as (recovery, _assets, kexts):
            c.build_task.update(tail='making the startup disk image')
            made = STICK.write_netrec(host, srv / 'http' / model, recovery, opencore, work=work, kexts=kexts)
    except (STICK.StickError, OSError) as x:
        c.build_task.end(False)
        raise Stopped('the installer for the MacBook Pro could not be prepared', cause=str(x).splitlines()[0],
                      options=[INST.REPORT], untouched='nothing was served')
    c.build_task.end(True)
    c.event('netboot.netrec', **made)
    return srv


def command(a, c, host, run=subprocess.call):
    """create-installer --netboot: prepare, then serve one install in the foreground."""
    model = getattr(a, 'model', None) or MODELS[0]
    if getattr(a, 'profile', None) or model not in MODELS:
        raise Stopped('starting a Mac over the network is offered for %s only' % ', '.join(MODELS),
                      options=['make the installer on a USB drive instead: hao create-installer'],
                      untouched='nothing was done', code=5)
    if getattr(a, 'disk', None) or getattr(a, 'image', None) or getattr(a, 'folder', None):
        raise Stopped('--netboot writes no drive', options=['leave out the disk, --image and --folder'],
                      untouched='nothing was done', code=2)
    a.model = model
    images, other = bundles(a.bundle or (), model)
    for folder, its in other:
        c.item('not offered: %s is for %s' % (folder.name, its), 'quiet')
    if a.bundle and not images:
        raise Stopped('none of the images is for %s' % model, untouched='nothing was done', code=5)
    for ident, folder, kv in images:
        c.item('Image  %s (%s, macOS %s %s)' % (kv.get('name') or ident, human_size(bundle_bytes(folder)),
                                                kv.get('macos_version', '27'), kv.get('macos_build', '')), 'quiet')
    if a.dry_run:
        for what, path in zip(('Recovery', 'OpenCore', 'booter'), make_inputs(a, c) or ()):
            c.item('%-9s %s' % (what, path), 'files', ok=True)
        c.item('would prepare the installer for %s as a NetBoot image and serve it %s' % (
            model, 'for one install' if images else 'with hao and the release\'s downloads'), 'quiet')
        for line in instructions(model, a.lan, bool(images)):
            c.item(line, 'quiet')
        c.done('dry run: nothing was prepared or served')
        return 0
    from admin import Authorization
    work = Path(a.work).expanduser().resolve() if a.work else WORK / datetime.datetime.now().strftime('%Y%m%d-%H%M%S')
    work.mkdir(parents=True, exist_ok=False)
    log = work / 'server.log'
    with Authorization() as authorization:
        c.authorization = authorization
        try:
            if host.euid() != 0:
                authorization.authorize(PASSWORD)
            make_inputs(a, c)          # a fresh release download: the Recovery's files are made here first
            srv = prepare_srv(a, c, host, work, model, images)
            files = None if images else (prepare_files(a, c, srv), srv / 'files')[1]
            c.close()
            c.print('')
            c.print('%s is ready to start from this Mac:' % NAMES.get(model, model).capitalize(), 'quiet')
            for n, line in enumerate(instructions(model, a.lan, bool(images)), 1):
                c.print('  %d. %s' % (n, line), 'quiet')
            c.print('', 'quiet')
            authorization.check()
            argv = server_argv(sys.executable, srv, srv / 'images', log, a.lan, a.allow_mac or (), files)
            c.event('netboot.serve', argv=argv)
            rc = run(argv)
        finally:
            del c.authorization
            shutil.rmtree(work / 'srv', ignore_errors=True)    # the Recovery image (about 3 GB); the log stays
    done = 'INSTALL' in log.read_text(errors='replace') and ' verified' in log.read_text(errors='replace') \
        if log.is_file() else False
    if not images:
        c.done('stopped serving the installer', more=['Server log: %s' % log])
        return 0
    if rc and not done:
        raise Stopped('serving stopped before the install finished', cause='server exit %d' % rc,
                      options=['run the same command again; the log is %s' % log], untouched='this Mac serves nothing now')
    c.done('macOS 27 is installed on %s.' % NAMES.get(model, model) if done else
           'stopped serving; nothing was installed', more=['Server log: %s' % log])
    return 0
