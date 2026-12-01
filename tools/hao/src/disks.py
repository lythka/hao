"""Which disk a hao command may erase: src/installer/ssdpush/ssdinstall.c's checks, as pipeline/stages/golden-image.py's
DiskTarget makes them, with the side of the machine the command writes to:

  external   hao build-disk (the user's SSD) and hao create-installer (the USB stick): an external, physical whole
             disk; USB, Thunderbolt and removable media are what we expect here
  internal   hao install (the Intel Mac's own disk, from the stick's Recovery): an internal, physical, non-removable
             whole disk, as DiskTarget requires

Both refuse anything that is not a whole disk name, a virtual disk (disk image, RAM disk), the disk holding the
running system (or an APFS container on it), a disk holding the command's own inputs, and a disk smaller than the
minimum. The user then has to type the disk's name (or pass it with --confirm). Only diskutil and df are read here.
"""
import plistlib
import re

import livepatch as LP

POLICIES = ('external', 'internal')


def _plist(host, *argv):
    r = host.run(list(argv))
    try:
        return plistlib.loads(r.stdout)
    except Exception:
        raise LP.PatchError('%s: output is not a plist' % ' '.join(argv)) from None


def on(device, names):
    """ssdinstall: a device is on NAME when it is NAME or one of its slices (NAMEsN...)."""
    device = device.removeprefix('/dev/')
    return any(device == name or device.startswith(name + 's') for name in names)


def normalize(disk):
    disk = str(disk)
    return disk[6:] if disk.startswith('/dev/r') else disk[5:] if disk.startswith('/dev/') else disk


def describe(host, disk):
    """(diskutil info of DISK, its APFS containers): what the confirmation names."""
    name = normalize(disk)
    info = _plist(host, 'diskutil', 'info', '-plist', name)
    containers = [row['ContainerReference'] for row in _plist(host, 'diskutil', 'apfs', 'list', '-plist')['Containers']
                  if any(s['DeviceIdentifier'].startswith(name + 's') for s in row.get('PhysicalStores', []))]
    return info, containers


def refusal(host, disk, policy, minimum_bytes, sources=()):
    """The first reason DISK may not be erased under POLICY, or None."""
    if policy not in POLICIES:
        raise ValueError(policy)
    name = normalize(disk)
    if not re.fullmatch(r'disk[0-9]+', name):
        return 'not a whole disk name (diskN)'
    try:
        info, containers = describe(host, name)
    except LP.PatchError:
        return 'the disk could not be read; reconnect it and try again'
    if not info.get('WholeDisk'):
        return 'not a whole disk'
    if info.get('VirtualOrPhysical') == 'Virtual':
        return 'virtual (disk image / RAM disk)'
    internal = bool(info.get('Internal'))
    removable = bool(info.get('Removable') or info.get('RemovableMedia') or info.get('Ejectable'))
    if policy == 'internal':
        if not internal:
            return 'not internal'
        if removable:
            return 'removable'
        if info.get('BusProtocol') == 'USB':
            return 'USB'
    elif internal and not removable:
        return 'internal: this command writes only to an external disk'
    names = [name] + containers
    if on(_plist(host, 'diskutil', 'info', '-plist', '/').get('DeviceIdentifier', ''), names):
        return 'holds the running system'
    size = info.get('TotalSize') or info.get('Size') or 0
    if size < minimum_bytes:
        return 'too small: %.1f GB available; %.1f GB required' % (size / 1e9, minimum_bytes / 1e9)
    if sources:
        lines = host.run(['df', '-P'] + [str(s) for s in sources]).stdout.decode(errors='replace').splitlines()[1:]
        if any(on(line.split()[0], names) for line in lines if line.startswith('/dev/')):
            return 'this is the drive the installer is running from'
    return None


def identity(host, disk):
    """What says this is the disk the user confirmed, not another one that took its number: its model, size, bus and
    IORegistry path, and the UUIDs of the partitions on it now. Compared right before anything is erased."""
    name = normalize(disk)
    info, _ = describe(host, name)
    parts = (_plist(host, 'diskutil', 'list', '-plist', name).get('AllDisksAndPartitions') or [{}])[0].get('Partitions', [])
    if not (info.get('DeviceTreePath') or info.get('IORegistryEntryName')):
        raise LP.PatchError('/dev/%s: diskutil names no device path for it: hao cannot tell it from another disk' % name)
    return {'media': (info.get('MediaName') or '').strip(), 'size': info.get('TotalSize') or info.get('Size'),
            'bus': info.get('BusProtocol'), 'path': info.get('DeviceTreePath') or info.get('IORegistryEntryName'),
            'partitions': sorted(p.get('DiskUUID') or p.get('VolumeUUID') or p.get('DeviceIdentifier', '')[len(name):]
                                 for p in parts)}


def recheck(host, disk, expected, policy, minimum_bytes, sources=()):
    """Why DISK may not be erased now although it was confirmed (another disk has its number, or it no longer passes
    POLICY's checks), or None."""
    why = refusal(host, disk, policy, minimum_bytes, sources)
    if why:
        return why
    try:
        now = identity(host, disk)
    except LP.PatchError:
        return 'the disk could not be read; reconnect it and try again'
    if now != expected:
        changed = ', '.join(k for k in expected if now.get(k) != expected.get(k))
        return 'it is not the disk that was confirmed (%s changed): was it unplugged or swapped?' % changed
    return None


def label(info):
    """'disk4  SanDisk Ultra 32.0 GB' for the confirmation line."""
    size = info.get('TotalSize') or info.get('Size') or 0
    return '%s  %s %.1f GB' % (info.get('DeviceIdentifier'), (info.get('MediaName') or info.get('IORegistryEntryName')
                                                              or 'disk').strip(), size / 1e9)
