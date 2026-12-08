"""The one way down (INSTALL-PATH-BETA "One way down"): an image bundle onto the disk the user picks, written and
verified by ssdinstall + ssdpush-agent (src/installer/ssdpush), then the one finish. Every way in ends here: the image
built on the installer's own drive (hao install --build-on-drive), a bundle a build Mac made, a NetBoot server's
bundle; and today's direct install (hao install, which assembles straight onto the internal disk) runs the same finish.

The finish manifest
-------------------
A bundle carries what only the target can do after the disk is written as FINISH.json, beside IMAGE; its sha256 is
IMAGE's `sha256.FINISH.json` (src/installer/ssdimg/streamfile.py writes and bundle-check checks it; from a NetBoot
server the IMAGE, and so this file, is the one the handshake code covers). One JSON object, schema 1:

    {"schema": 1, "kind": "hao-finish",
     "model": "MacBookPro9,2",            the Mac the image is for (null: any; the generic image)
     "target": "mbp92",                   pipeline/targets name, for the record
     "startup": "opencore" | "firmware",  opencore: bless the disk's OpenCore Bootstrap (a Mac: its firmware starts
                                          what is blessed); firmware: nothing (a VM or PC starts EFI/BOOT/BOOTX64.EFI)
     "bootstrap": "System/Library/CoreServices/boot.efi",   on the disk's EFI partition, as OCLP installs OpenCore
     "fallback": "EFI/BOOT/BOOTX64.EFI",  blessed instead when the Bootstrap is not there
     "install_record": {...} | null,      written to Data's private/var/db/hao/install-record.json with "disk" set to
                                          the disk written (hao status, verify, update read it)
     "restart": true,                     restart after a 10 s countdown any key cancels (never when startup failed)
     "system": null | {"volume": UUID,    what a build on an everyday macOS (SIP and AMFI on) left to the target, from
        "firmlinks": [[SRC, TARGET]...],  golden-image.py build.json "finish": the System volume (APFS volume UUID),
        "snapshot": true}                 its firmlinks (fl set SYSTEM+SRC TARGET, as golden-pristine.sh sets them) and
                                          the boot snapshot that must hold them (bless --create-snapshot); optional

What the finish does not need to do (the bundle carries it, block for block): the EFI partition with OpenCore (the
image's own ESP, partition 1), the APFS volume group and its UUIDs, Preboot and the cryptexes keyed by them, the sealed
System snapshot. ssdinstall moves the backup GPT to the end of the new disk and grows the APFS container to fill it.
An unknown key or value is refused, so a bundle made by a newer hao stops here instead of half finishing.

The interface for the installer's screens (install-skin), stable
----------------------------------------------------------------
Run with the kit's CPython (KIT/py-x86_64/bin/python3.12 -I -B .../tools/hao/src/waydown.py), after the user chose
and clicked Install (pull: the erase is confirmed on this Mac):

    waydown.py sources [DIR...]          JSON list: {path, name, model, macos_version, macos_build, size, data_bytes,
                                         min_target_size, finish}; default every volume's top level and
                                         hao-install-*/bundle
    waydown.py disks BUNDLE [--need N]   JSON list: {disk, label, size, kind: internal|external, refused: why|null,
                                         names, media}: every physical whole disk, a refused one with disks.py's reason (the
                                         installer dims it); BUNDLE may be an image URL, with --need its minimum size
    waydown.py install SOURCE /dev/diskN --confirm ERASE [--restart]   SOURCE: a bundle folder, or a NetBoot
                                         server's http://HOST:PORT/v1/images/ID (ssdinstall's handshake; its CODE line
                                         comes as write.output {text: "CODE ddd ddd"})
    waydown.py finish BUNDLE /dev/diskN  the finish alone (after an ssdinstall run of the caller's own)

install and finish print one JSON object per line, {"ev": ..., ...}: write.step {step}, write.progress {phase:
write|verify, bytes, total, rate (bytes/s), chunks and chunks_total while verifying}, write.info {text},
write.error {text}, write.done {text}, startup-disk {disk, esp, ok}, install-record {path}, then done, or stopped
{what, cause, code}. Exit status 0 only when the disk was written, verified and finished; the codes are hao's (3 the
disk is refused, 4 the image is changed, 5 refused).
"""
import hashlib
import json
import os
from pathlib import Path
import plistlib
import subprocess
import sys

if __name__ == '__main__':      # run as a program (-I adds no script folder): its siblings are hao's modules
    sys.path.insert(0, str(Path(__file__).resolve().parent))
from console import Stopped  # noqa: E402
import disks as DISKS  # noqa: E402

FINISH = 'FINISH.json'
KIND = 'hao-finish'
SCHEMA = 1
STARTUP = ('opencore', 'firmware')
KEYS = {'schema', 'kind', 'model', 'target', 'startup', 'bootstrap', 'fallback', 'install_record', 'restart'}
OPTIONAL = {'system'}
FL_PLACES = ('/usr/local/hao/bin/fl',)        # the firmlink tool: in the Recovery (rec-python), else HAO_FL
BOOTSTRAP = 'System/Library/CoreServices/boot.efi'     # OpenCore's Bootstrap on the EFI partition (as OCLP installs it)
FALLBACK = 'EFI/BOOT/BOOTX64.EFI'
RECORD = Path('private/var/db/hao/install-record.json')     # on the installed Data volume; hao status, verify, update
MANIFESTS = Path('private/var/db/hao/manifests')            # verify.py's INSTALLED: per-pack file manifests
RESTART_SECONDS = 10
# ssdinstall: in the installer's Recovery when it carries rec-reinstall's tools, else on the drive (HAO/ssdtools)
TOOL_PLACES = ('/usr/local/ssdtools/ssdinstall',)


# -- the manifest

def manifest(profile, record=None, firmware=False, system=None):
    """The finish manifest for an image made for PROFILE (hao detect's), with the install RECORD (builder.install_record)
    to write; FIRMWARE: the generic image (no bless); SYSTEM: what the build left to the target (system_of)."""
    m = dict(schema=SCHEMA, kind=KIND, model=None if firmware else profile.get('model'),
             target=profile.get('target'), startup='firmware' if firmware else 'opencore', bootstrap=BOOTSTRAP,
             fallback=FALLBACK, install_record=record, restart=True)
    if system:
        m['system'] = system
    return m


def system_of(build_finish):
    """The manifest's "system" from golden-image.py build.json's "finish" record ({kinds, system_volume, firmlinks}),
    or None when the build left nothing to the target."""
    if not build_finish:
        return None
    kinds = build_finish.get('kinds') or []
    return dict(volume=build_finish.get('system_volume'),
                firmlinks=[list(x) for x in build_finish.get('firmlinks') or []] if 'firmlinks' in kinds else [],
                snapshot='snapshot' in kinds)


def problems(m):
    """Why M is not a finish manifest this hao can carry out ([] when it is)."""
    if not isinstance(m, dict):
        return ['not a JSON object']
    out = ['unknown key %s' % k for k in sorted(set(m) - KEYS - OPTIONAL)]
    out += ['missing key %s' % k for k in sorted(KEYS - set(m))]
    if m.get('schema') != SCHEMA or m.get('kind') != KIND:
        out.append('schema %r kind %r: this hao reads schema %d %s' % (m.get('schema'), m.get('kind'), SCHEMA, KIND))
    if m.get('startup') not in STARTUP:
        out.append('startup %r: one of %s' % (m.get('startup'), ', '.join(STARTUP)))
    for key in ('bootstrap', 'fallback'):
        v = m.get(key)
        if not isinstance(v, str) or v.startswith('/') or '..' in v.split('/'):
            out.append('%s %r: a path inside the EFI partition' % (key, v))
    if m.get('install_record') is not None and not isinstance(m.get('install_record'), dict):
        out.append('install_record: an object or null')
    if not isinstance(m.get('restart'), bool):
        out.append('restart: true or false')
    for key in ('model', 'target'):
        if m.get(key) is not None and not isinstance(m.get(key), str):
            out.append('%s: a string or null' % key)
    out += system_problems(m.get('system'))
    return out


def system_problems(sysm):
    if sysm is None:
        return []
    if not isinstance(sysm, dict) or set(sysm) != {'volume', 'firmlinks', 'snapshot'}:
        return ['system: {"volume", "firmlinks", "snapshot"} or null']
    out = []
    if not isinstance(sysm['volume'], str) or len(sysm['volume']) != 36:
        out.append('system volume %r: an APFS volume UUID' % sysm['volume'])
    if not isinstance(sysm['snapshot'], bool):
        out.append('system snapshot: true or false')
    links = sysm['firmlinks']
    if not isinstance(links, list):
        return out + ['system firmlinks: a list']
    for row in links:
        ok = isinstance(row, list) and len(row) == 2 and all(isinstance(x, str) for x in row)
        src, dst = (row if ok else ('', ''))
        if not ok or not src.startswith('/') or src == '/' or '..' in src.split('/') or not dst or \
                dst.startswith('/') or '..' in dst.split('/'):
            out.append('system firmlink %r: ["/absolute/in/System", "relative/in/Data"]' % (row,))
    if links and sysm['snapshot'] is not True:
        out.append('system: firmlinks need the snapshot (the boot snapshot must hold them)')
    return out


def encode(m):
    why = problems(m)
    if why:
        raise ValueError('finish manifest: ' + '; '.join(why))
    return (json.dumps(m, indent=1, sort_keys=True) + '\n').encode()


def image_keys(bundle):
    """A bundle's IMAGE as {key: value} (streamfile.read_image, without importing ssdimg)."""
    try:
        text = (Path(bundle) / 'IMAGE').read_text()
    except OSError as x:
        raise Stopped('no macOS image in %s' % bundle, cause=str(x), untouched='nothing was written') from None
    kv = dict(line.split('=', 1) for line in text.splitlines() if '=' in line)
    if kv.get('format') != 'ssdstream1':
        raise Stopped('%s is not a macOS image this installer reads' % bundle, untouched='nothing was written')
    return kv


def read(bundle, kv=None):
    """The bundle's finish manifest, checked against IMAGE's sha256 and problems(); None for a bundle without one
    (made by ssdimg bundle from an image repository: the finish then blesses OpenCore and writes no record)."""
    kv = kv or image_keys(bundle)
    path = Path(bundle) / FINISH
    want = kv.get('sha256.' + FINISH)
    if not path.exists():
        if want:
            raise Stopped('the image is incomplete: its finishing instructions are missing', code=4,
                          untouched='nothing was written')
        return None
    data = path.read_bytes()
    if not want or hashlib.sha256(data).hexdigest() != want:
        raise Stopped('the image has been changed: its finishing instructions do not match it', code=4,
                      untouched='nothing was written')
    try:
        m = json.loads(data)
    except ValueError:
        m = None
    why = problems(m)
    if why:
        raise Stopped('this installer cannot finish this image', cause='; '.join(why), code=5,
                      untouched='nothing was written', options=['use the installer made with the same hao release'])
    return m


# -- the finish

def finish(c, host, disk, m):
    """What only the target does once DISK holds the system: the install record, then the startup disk. M is the
    finish manifest (None: bless OpenCore, no record). Returns True when the Mac will start DISK."""
    m = m or manifest({}, None)
    if m.get('system'):
        finish_system(c, host, m['system'])
    if m.get('install_record') is not None:
        write_install_record(c, host, disk, dict(m['install_record'], disk=disk))
    if m['startup'] == 'firmware':
        c.item('start-up disk  the firmware starts %s (no bless on a VM or PC)' % m['fallback'], 'files', ok=True)
        return True
    return set_startup_disk(c, host, disk, m['bootstrap'], m['fallback'])


def find_fl():
    """The firmlink tool for a finish that sets firmlinks: the Recovery's (rec-python), else HAO_FL."""
    return next((p for p in [developer('HAO_FL')] + list(FL_PLACES) if p and os.access(p, os.X_OK)), None)


def snapshot_command(system):
    """golden-image.py snapshot_command for x86_64 (the target's Recovery): bless's Intel form, which snapshots SYSTEM
    and makes the snapshot the boot root."""
    return ['bless', '--folder', '%s/System/Library/CoreServices' % system, '--bootefi', '--create-snapshot']


def finish_system(c, host, sysm, fl=None):
    """What the build left to the target: the System volume (by its UUID) mounted read-write, each firmlink set with
    fl as golden-pristine.sh sets it, then the boot snapshot; unmounted. Stops on any failure: the disk is written but
    would not start as built."""
    import tempfile
    try:
        dev = plistlib.loads(host.run(['diskutil', 'info', '-plist', sysm['volume']], check=False).stdout or b'{}'
                             ).get('DeviceIdentifier')
    except ValueError:
        dev = None
    if not dev:
        raise Stopped('the new System volume was not found', cause=sysm['volume'],
                      why='The disk is written but its last steps did not run.', options=[REPORT_WORDS])
    mount = tempfile.mkdtemp(prefix='hao-system-')
    if host.run(['mount', '-t', 'apfs', '-o', 'nobrowse', '/dev/' + dev, mount], check=False).returncode:
        raise Stopped('the new System volume could not be opened', why='The disk is written but its last steps did '
                      'not run.', options=[REPORT_WORDS])
    try:
        if sysm['firmlinks']:
            fl = fl or find_fl()
            if not fl:
                raise Stopped('this installer has no firmlink tool', options=[REPORT_WORDS])
            for src, dst in sysm['firmlinks']:
                if host.run([fl, 'set', mount + src, dst], check=False).returncode:
                    raise Stopped('a system link could not be set (%s)' % src, options=[REPORT_WORDS])
            c.item('system links  %d set' % len(sysm['firmlinks']), 'files', ok=True)
        if sysm['snapshot'] and host.run(snapshot_command(mount), check=False).returncode:
            raise Stopped('the start-up snapshot could not be made', options=[REPORT_WORDS])
        c.event('finish.system', volume=sysm['volume'], firmlinks=len(sysm['firmlinks']), snapshot=sysm['snapshot'])
    finally:
        host.run(['umount', mount], check=False)


REPORT_WORDS = 'Start the installer again; if it stops here again, save a report for developers.'


def data_volume(host, disk, role='Data'):
    """The device of the Data volume (APFS role ROLE) in the container on DISK, or None."""
    try:
        listing = plistlib.loads(host.run(['diskutil', 'apfs', 'list', '-plist'], check=False).stdout or b'')
    except ValueError:
        return None
    for row in listing.get('Containers', []):
        stores = [s.get('DeviceIdentifier', '') for s in row.get('PhysicalStores', [])]
        if any(s == disk or s.startswith(disk + 's') for s in stores):
            for v in row.get('Volumes', []):
                if role in (v.get('Roles') or []):
                    return v.get('DeviceIdentifier')
    return None


def system_volume(host, disk):
    """The device of the System volume (APFS role System) in the container on DISK, or None."""
    return data_volume(host, disk, 'System')


def write_install_record(c, host, disk, record):
    """RECORD on the installed Data volume (root:wheel 0644), mounted for it when it is not; a warning, not a stop,
    when that fails (the system is installed). Returns the path written, or None."""
    dev = data_volume(host, disk)
    mount, mounted_here = None, False
    if dev:
        info = lambda: plistlib.loads(host.run(['diskutil', 'info', '-plist', dev], check=False).stdout or b'{}')
        try:
            mount = info().get('MountPoint')
            if not mount:
                host.run(['diskutil', 'mount', dev], check=False)
                mount, mounted_here = info().get('MountPoint'), True
        except ValueError:
            mount = None
    if not mount:
        c.warning('the install record was not written (no Data volume found on /dev/%s): hao status will not know '
                  'this install' % disk)
        return None
    out = Path(mount) / RECORD
    try:
        out.parent.mkdir(parents=True, exist_ok=True)
        tmp = out.with_suffix('.tmp')
        tmp.write_text(json.dumps(record, indent=1, sort_keys=True) + '\n')
        tmp.chmod(0o644)
        if os.geteuid() == 0:
            os.chown(tmp, 0, 0)
        os.replace(tmp, out)
    except OSError as x:
        c.warning('the install record was not written (%s)' % x)
        return None
    finally:
        if mounted_here:
            host.run(['diskutil', 'unmount', dev], check=False)
    c.event('install-record', path=str(out), device=dev, release=record.get('release'))
    c.item('install record  %s' % c.paint('dim', '/' + str(RECORD)), 'files', ok=True)
    return out


def set_startup_disk(c, host, disk, bootstrap=BOOTSTRAP, fallback=FALLBACK):
    """Bless the OpenCore Bootstrap on DISK's EFI partition as the startup disk, so a Mac with another bootable disk
    starts hao's macOS. A Mac with only this disk finds the Bootstrap by itself (owner, laptop 1 after an NVRAM reset),
    so a failure here is a warning, not a stop. Returns True when blessed."""
    esp = None
    try:
        listing = plistlib.loads(host.run(['diskutil', 'list', '-plist', disk], check=False).stdout or b'')
        parts = (listing.get('AllDisksAndPartitions') or [{}])[0].get('Partitions', [])
        esp = next((p['DeviceIdentifier'] for p in parts if p.get('Content') == 'EFI'), None)
    except (ValueError, KeyError, IndexError):
        pass
    if esp is None:
        c.warning('the start-up disk was not set (no EFI partition found on /dev/%s): choose it in the Option picker' % disk)
        return False
    host.run(['diskutil', 'mount', esp], check=False)
    try:
        mount = plistlib.loads(host.run(['diskutil', 'info', '-plist', esp], check=False).stdout or b'').get('MountPoint')
    except ValueError:
        mount = None
    target = '%s/%s' % (mount, bootstrap)
    if mount and not os.path.exists(target) and os.path.exists('%s/%s' % (mount, fallback)):
        target = '%s/%s' % (mount, fallback)      # the generic layout (VMs, PCs): no Apple-style Bootstrap
    r = host.run(['bless', '--mount', mount, '--file', target, '--setBoot'], check=False) if mount else None
    c.event('startup-disk', disk=disk, esp=esp, mount=mount, ok=bool(r and r.returncode == 0))
    if not (r and r.returncode == 0):
        c.warning('the start-up disk was not set (bless on /dev/%s failed): choose it in the Option picker' % esp)
        return False
    c.item('start-up disk  OpenCore on /dev/%s' % esp, 'steps', ok=True)
    if os.path.exists('%s/%s' % (mount, YOURS)):
        opencore_default(c, host, disk, mount)
    return True


YOURS = 'EFI/OC/config-yours.plist'     # build-efi base user's copy of the user's config: an own OpenCore


def opencore_default(c, host, disk, esp_mount):
    """An own OpenCore (a PC, Surface Book 1 12-03): make macOS its default entry, or its picker counts down to the
    first entry it lists (the USB installer while it is plugged in). bless --setBoot on the new System volume, as a Mac
    sets its startup disk; only when the config has RequestBootVarRouting, which keeps the value in OpenCore's own NVRAM
    space: without it bless would name the APFS volume to the firmware itself, and a Mac's firmware would then start it
    without OpenCore. A warning, not a stop: the picker still lists macOS. Returns True when set."""
    try:
        config = plistlib.loads(Path('%s/EFI/OC/config.plist' % esp_mount).read_bytes())
    except (OSError, ValueError):
        config = {}
    if not ((config.get('UEFI') or {}).get('Quirks') or {}).get('RequestBootVarRouting'):
        c.item('OpenCore default  yours (RequestBootVarRouting is off): choose macOS in its picker', 'steps', ok=True)
        return False
    dev = system_volume(host, disk)
    mount, mounted_here = None, False
    if dev:
        info = lambda: plistlib.loads(host.run(['diskutil', 'info', '-plist', dev], check=False).stdout or b'{}')
        try:
            mount = info().get('MountPoint')
            if not mount:
                host.run(['diskutil', 'mount', dev], check=False)
                mount, mounted_here = info().get('MountPoint'), True
        except ValueError:
            mount = None
    r = host.run(['bless', '--mount', mount, '--setBoot'], check=False) if mount else None
    if mounted_here:
        host.run(['diskutil', 'unmount', dev], check=False)
    ok = bool(r and r.returncode == 0)
    c.event('opencore-default', disk=disk, volume=dev, ok=ok)
    if not ok:
        c.warning('OpenCore\'s default entry was not set: choose macOS in its picker')
        return False
    c.item('OpenCore default  macOS (/dev/%s)' % dev, 'steps', ok=True)
    return True


def key_within(seconds):
    """True when a key is pressed on the terminal within SECONDS (read without Return; the terminal is restored)."""
    import select
    import termios
    import tty
    fd = sys.stdin.fileno()
    old = termios.tcgetattr(fd)
    try:
        tty.setcbreak(fd)
        if select.select([fd], [], [], seconds)[0]:
            os.read(fd, 64)
            return True
        return False
    finally:
        termios.tcsetattr(fd, termios.TCSADRAIN, old)


def restart(c, host, wait, seconds=RESTART_SECONDS):
    """Restart the Mac after a visible countdown that any key cancels (events restart.countdown, restart.tick,
    restart.cancelled or restart.now: cli renders them). WAIT(1) is True when a key was pressed in that second."""
    c.event('restart.countdown', seconds=seconds)
    c.print('Press any key to stay in Recovery.', 'quiet')
    for left in range(seconds, 0, -1):
        c.event('restart.tick', left=left)
        c.print('Restarting in %d s.' % left, 'quiet')
        if wait(1):
            c.event('restart.cancelled', left=left)
            c.print('Not restarting. Restart from the Apple menu when you are ready.', 'quiet')
            return False
    c.event('restart.now')
    if host.run(['/sbin/reboot'], check=False).returncode:
        c.warning('the Mac did not restart: restart it from the Apple menu')
        return False
    return True


def end(c, host, disk, blessed, m, no_restart=False):
    """The last lines of every install: done, then the restart countdown when the Mac will start DISK."""
    wait = None if no_restart or not blessed or not (m or {}).get('restart', True) else (
        key_within if sys.stdin.isatty() else None)
    if wait is None:
        c.done('Installed macOS 27 on /dev/%s; restart to use it' % disk)
        return 0
    c.done('Installed macOS 27 on /dev/%s' % disk)
    restart(c, host, wait)
    return 0


# -- writing the disk (ssdinstall)

def developer(name, env=None, euid=None):
    """A developer's tool path from the environment (HAO_SSDINSTALL, HAO_FL), never as root: there it would choose
    what root runs on the disk being erased (the installer screens run this module as root, not through hao)."""
    env = os.environ if env is None else env
    return None if (os.geteuid() if euid is None else euid) == 0 else env.get(name)


def find_tool(stick=None):
    """ssdinstall's path (its ssdpush-agent beside it), or None: the Recovery's rec-reinstall tools, then the drive's
    ssdtools folder (create-installer --with-image puts them there), HAO_SSDINSTALL first (tests, developers)."""
    places = [developer('HAO_SSDINSTALL')] + list(TOOL_PLACES)
    stick = stick or os.environ.get('HAO_STICK')
    if stick:
        places.append(str(Path(stick) / 'ssdtools' / 'ssdinstall'))
    return next((p for p in places if p and os.path.isfile(p) and os.access(p, os.X_OK)), None)


STEP_WORDS = {'prepare': 'Reading the macOS 27 image', 'write': 'Writing macOS 27', 'gpt': 'Writing macOS 27',
              'flush': 'Writing macOS 27', 'verify': 'Checking everything that was written',
              'grow': 'Making macOS 27 use the whole disk', 'done': None}


class Progress:
    """ssdinstall's output lines as events: write.step {step}, write.progress {phase, bytes, total, rate (bytes/s
    since the phase began), chunks (verify: chunks re-read and hash-checked so far)}, write.info, write.error and
    write.done. The installer's screens (install-skin) read these from `waydown.py install --log json`."""

    def __init__(self, chunk_size=0, clock=None):
        import time
        self.cs, self.clock = chunk_size, clock or time.monotonic
        self.phase, self.since, self.error, self.done = None, None, None, None

    def parse(self, line):
        word, _, rest = line.rstrip('\n').partition(' ')
        if word == 'STEP':
            return 'write.step', dict(step=rest)
        if word == 'PROGRESS':
            parts = rest.split()
            if len(parts) != 3 or not (parts[1].isdigit() and parts[2].isdigit()):
                return 'write.output', dict(text=line.rstrip('\n'))
            phase, done, total = parts[0], int(parts[1]), int(parts[2])
            if phase != self.phase:
                self.phase, self.since = phase, (self.clock(), done)
            t0, d0 = self.since
            dt = self.clock() - t0
            fields = dict(phase=phase, bytes=done, total=total, rate=int((done - d0) / dt) if dt > 0 else None)
            if phase == 'verify' and self.cs:
                fields.update(chunks=done // self.cs, chunks_total=-(-total // self.cs))
            return 'write.progress', fields
        if word == 'ERROR':
            self.error = rest
            return 'write.error', dict(text=rest)
        if word == 'DONE':
            self.done = rest
            return 'write.done', dict(text=rest)
        if word == 'INFO':
            return 'write.info', dict(text=rest)
        return 'write.output', dict(text=line.rstrip('\n'))


def write(c, tool, bundle, disk, popen=subprocess.Popen, chunk_size=0, clock=None, external=False, meta_out=None,
          target=None, extra=()):
    """ssdinstall install BUNDLE /dev/DISK --yes: hao asked for the confirmation before; ssdinstall checks the disk
    again (internal, fixed, not holding the bundle), writes every chunk with its hash checked, reads every chunk back,
    moves the backup GPT, grows the container. Its lines become Progress events and the console's tasks. Stops with
    its last ERROR when it fails. BUNDLE is a folder or a NetBoot server's image URL (http://HOST:PORT/v1/images/ID):
    ssdinstall then makes the handshake (its CODE line is passed on as write.output, the code both screens show). With
    META_OUT ssdinstall saves the image's IMAGE and checked FINISH.json there for the finish (read())."""
    argv = [tool, 'install', str(bundle), target or '/dev/' + disk, '--yes'] + (['--external'] if external else []) + (
        ['--meta-out', str(meta_out)] if meta_out else []) + list(extra)
    c.event('command', argv=argv)
    p = popen(argv, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, stdin=subprocess.DEVNULL, text=True, bufsize=1)
    progress = Progress(chunk_size, clock)
    task, title = None, None
    try:
        for line in p.stdout:
            ev, fields = progress.parse(line)
            c.event(ev, **fields)
            if ev == 'write.step':
                new = STEP_WORDS.get(fields['step'], title)
                if new != title:
                    if task:
                        task.end(True)
                    task, title = (c.task(new, 'quiet') if new else None), new
            elif ev == 'write.progress' and task:
                task.update(done=fields['bytes'], total=fields['total'])
        rc = p.wait()
    finally:
        if p.poll() is None:
            p.kill()
    if task:
        task.end(rc == 0)
    if rc:
        raise Stopped('writing macOS 27 to /dev/%s failed' % disk, cause=progress.error,
                      why='The disk is incomplete and cannot start macOS yet.',
                      options=['Start the installer again: the image on the drive is kept and is written again.'])
    return progress.done


# -- the way down

def policy_of(host, disk):
    """disks.py's policy for DISK: internal for the Mac's own fixed disk, else external (USB, Thunderbolt)."""
    info, _ = DISKS.describe(host, disk)
    removable = info.get('Removable') or info.get('RemovableMedia') or info.get('Ejectable')
    return 'internal' if info.get('Internal') and not removable else 'external'


def candidates(host, need, sources):
    """[(disk, diskutil info, policy, refusal or None)] of the physical whole disks: internal first, then external.
    A disk image, the running system's disk and the drive holding the image are refused by disks.py."""
    out = []
    for kind in ('internal', 'external'):
        r = host.run(['diskutil', 'list', '-plist', kind, 'physical'], check=False)
        try:
            whole = plistlib.loads(r.stdout).get('WholeDisks', []) if r.returncode == 0 else []
        except ValueError:
            whole = []
        for disk in whole:
            try:
                info, _ = DISKS.describe(host, disk)
            except Exception:
                continue
            out.append((disk, info, kind, DISKS.refusal(host, disk, kind, need, sources=sources)))
    return out


def ask_disk(a, c, host, need, sources):
    """Which disk to install on: the Mac's internal disk or an external one; a refused disk is listed with its reason
    and cannot be chosen. Returns the disk name."""
    import installer
    found = candidates(host, need, sources)
    choices = [('%s  %s%s' % (DISKS.label(info), kind, '  (%s)' % why if why else ''), None if why else disk)
               for disk, info, kind, why in found]
    if not any(v for _, v in choices):
        for label, _ in choices:
            c.print('  ' + label, 'quiet')
        raise Stopped('no disk macOS 27 can be installed on', untouched='nothing was written',
                      why='it needs a disk of at least %.0f GB that does not hold the image' % (need / 1e9))
    return installer.choose(c, 'disk', 'Which disk should macOS 27 be installed on? Everything on it will be erased.',
                            choices, default=None)


def check_image(c, bundle, profile=None):
    """IMAGE and FINISH.json of BUNDLE, checked; the image is for this Mac (its model) unless it is for any."""
    kv = image_keys(bundle)
    m = read(bundle, kv)
    model = (m or {}).get('model') or kv.get('model')
    mine = (profile or {}).get('model')
    if model and mine and model != mine:
        raise Stopped('this macOS 27 image is for a %s, and this Mac is a %s' % (model, mine), code=5,
                      untouched='nothing was written', options=['use the installer made for this Mac'])
    return kv, m


def install_bundle(a, c, host, bundle, profile=None, sources=(), tool=None, popen=subprocess.Popen, ask=None,
                   restart_after=True):
    """The way down: BUNDLE (a folder: IMAGE, index.bin, stream.NNN, FINISH.json; or a NetBoot server's image URL,
    http://HOST:PORT/v1/images/ID, pulled after the handshake) onto the disk the user picks, on
    this Mac (pull: the erase is confirmed here, never by another Mac).

    a.disk names it ahead, else ASK (ask_disk) offers the internal and external disks big enough for the image
    (IMAGE min_target_size), never one holding SOURCES (the drive the bundle is on); an external one is written
    with ssdinstall --external. disks.py checks it as for every
    erase, then the typed confirmation (a.confirm gives it ahead: the installer window's Install button). Then
    ssdinstall, the finish, the restart countdown (RESTART_AFTER). Returns 0."""
    import builder as BUILD
    import tempfile
    remote = str(bundle).startswith('http://')
    if remote:      # a NetBoot server's image: IMAGE and FINISH.json come with the handshake (ssdinstall --meta-out)
        kv, m = {}, None
    else:
        kv, m = check_image(c, bundle, profile)
    tool = tool or find_tool()
    if not tool:
        raise Stopped('this installer has no disk writer', why='macOS 27 is written to the disk by ssdinstall, which '
                      'this installer does not carry', untouched='nothing was written',
                      options=['make the installer again with the same hao release'])
    if (m or {}).get('system') and m['system']['firmlinks'] and not find_fl():
        raise Stopped('this installer has no firmlink tool, which this image needs', untouched='nothing was written',
                      options=['make the installer again with the same hao release'])
    need = int(kv.get('min_target_size') or 0)
    sources = [str(s) for s in ([] if remote else [bundle]) + list(sources) if s]
    a.sources = sources
    if not a.disk:
        a.disk = (ask or ask_disk)(a, c, host, need, sources)
    disk = DISKS.normalize(a.disk)
    try:
        policy = policy_of(host, disk)
    except Exception:
        policy = 'internal'             # disks.refusal says why it cannot be read
    why = DISKS.refusal(host, disk, policy, need, sources=sources)
    if why:
        raise Stopped('/dev/%s may not be erased: %s' % (disk, why), why='hao erases only a disk it can tell is the one '
                      'you mean', untouched='nothing was written to any disk')
    info, _ = DISKS.describe(host, disk)
    identity = DISKS.identity(host, disk)
    c.print('Disk   %s  will be erased' % DISKS.label(info))
    BUILD.show_statement(c)
    if not c.confirm('Install macOS 27 on %s? Everything on it will be erased.' % DISKS.label(info), 'ERASE',
                     getattr(a, 'confirm', None), then='erase it'):
        raise Stopped('not confirmed', untouched='nothing was written')
    why = DISKS.recheck(host, disk, identity, policy, need, sources)
    if why:
        raise Stopped('/dev/%s was not erased: %s' % (disk, why), untouched='nothing was written to any disk',
                      options=['check the disks (diskutil list) and run the installer again'])
    meta = Path(tempfile.mkdtemp(prefix='hao-image-'))
    model = (profile or {}).get('model')
    write(c, tool, bundle, disk, popen, int(kv.get('chunk_size') or 0), external=policy == 'external', meta_out=meta,
          extra=['--model', model] if remote and model else [])
    if remote:      # the image the code was computed from, and its finish manifest checked against it
        kv, m = check_image(c, meta, profile) if (meta / 'IMAGE').is_file() else ({}, None)
    blessed = finish(c, host, disk, m)
    return end(c, host, disk, blessed, m, getattr(a, 'no_restart', False) or not restart_after)


# -- the interface for the installer's screens (install-skin): run with the kit's CPython, --log json for events

def sources(dirs=None):
    """[{path, name, model, macos_version, macos_build, size, data_bytes, min_target_size, finish}] of the bundles in
    DIRS (each a bundle, or a folder holding bundles), default: every volume's top level and its hao-install-*/bundle
    (where hao install --build-on-drive leaves the one it built)."""
    import glob
    found = []
    if dirs:
        for d in dirs:
            found += [d] if os.path.isfile(os.path.join(d, 'IMAGE')) else glob.glob(os.path.join(d, '*', 'IMAGE'))
    else:
        found = glob.glob('/Volumes/*/*/IMAGE') + glob.glob('/Volumes/*/hao-install-*/bundle/IMAGE')
    out = []
    for f in sorted(set(found)):
        bundle = f[:-len('/IMAGE')] if f.endswith('/IMAGE') else f
        try:
            kv = image_keys(bundle)
        except Stopped:
            continue
        row = {k: kv.get(k) for k in ('name', 'model', 'macos_version', 'macos_build')}
        row.update({k: int(kv[k]) for k in ('size', 'data_bytes', 'min_target_size') if (kv.get(k) or '').isdigit()})
        row.update(path=os.path.realpath(bundle), finish=os.path.isfile(os.path.join(bundle, FINISH)))
        out.append(row)
    return out


def volume_names(host, disk):
    """The names of DISK's volumes as diskutil lists its partitions (HAO, HAOBOOT, EFI left out), for the user."""
    r = host.run(['diskutil', 'list', '-plist', disk], check=False)
    try:
        parts = (plistlib.loads(r.stdout).get('AllDisksAndPartitions') or [{}])[0].get('Partitions', []) \
            if r.returncode == 0 else []
    except (ValueError, AttributeError, IndexError):
        parts = []
    return [p['VolumeName'] for p in parts if p.get('VolumeName') and p.get('Content') != 'EFI']


def disks(host, bundle, need=None):
    """[{disk, label, size, kind, refused, names, media}] of this Mac's physical whole disks for BUNDLE (kind internal or
    external): refused says why one may not be erased (too small for the image, holds the image, ...), or null; names
    are its volumes' names. BUNDLE is a bundle folder, or a NetBoot server's image URL with NEED its minimum disk size
    (the source list's min_target_size)."""
    remote = str(bundle).startswith('http://')
    if need is None:
        need = 0 if remote else int(image_keys(bundle).get('min_target_size') or 0)
    return [dict(disk=disk, label=DISKS.label(info), size=info.get('TotalSize') or info.get('Size'), kind=kind,
                 refused=why, names=volume_names(host, disk), media=(info.get('MediaName') or '').strip())
            for disk, info, kind, why in candidates(host, int(need), [] if remote else [str(bundle)])]


def main(argv=None):
    """waydown.py sources [DIR...] | disks BUNDLE | install BUNDLE /dev/diskN --confirm ERASE [--restart] |
    finish BUNDLE /dev/diskN. sources and disks print JSON; install and finish print one JSON event per line
    (write.step, write.progress, write.info, write.done, startup-disk, install-record, done, or stopped)."""
    import argparse
    import console_ui as CON
    import macos as MAC
    ap = argparse.ArgumentParser(prog='waydown.py', description=main.__doc__)
    sub = ap.add_subparsers(dest='op', required=True)
    q = sub.add_parser('sources'); q.add_argument('dirs', nargs='*')
    q = sub.add_parser('disks'); q.add_argument('bundle')
    q.add_argument('--need', type=int, help='the image\'s minimum disk size in bytes (an image URL has no IMAGE here)')
    for name in ('install', 'finish'):
        q = sub.add_parser(name); q.add_argument('bundle'); q.add_argument('disk')
        if name == 'install':
            q.add_argument('--confirm', required=True, help='ERASE: the user confirmed the erase in the installer')
            q.add_argument('--restart', action='store_true', help='restart after a 10 s countdown (default: the '
                           'installer offers Restart)')
    a = ap.parse_args(argv)
    if a.op == 'sources':
        print(json.dumps(sources(a.dirs), indent=1))
        return 0
    host = MAC.SystemHost()
    if a.op == 'disks':
        print(json.dumps(disks(host, a.bundle, a.need), indent=1))
        return 0
    c = CON.Console('json')
    try:
        if a.op == 'finish':
            disk = DISKS.normalize(a.disk)
            finish(c, host, disk, read(a.bundle))
            c.done('finished /dev/%s' % disk)
            return 0
        ns = argparse.Namespace(disk=a.disk, confirm=a.confirm, no_restart=not a.restart, sources=[])
        return install_bundle(ns, c, host, a.bundle, restart_after=a.restart)
    except Stopped as x:
        c.event('stopped', what=x.what, cause=getattr(x, 'cause', None), code=getattr(x, 'code', None))
        return getattr(x, 'code', None) or 1


if __name__ == '__main__':
    sys.exit(main())
