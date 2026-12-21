"""Apply the explicit hardware donor map to already mounted offline System/Data roots."""
import datetime
import hashlib
import json
import os
from pathlib import Path
import plistlib
import re
import runpy
import shutil
import stat
import struct
import subprocess

NONMETAL_KEYS = ['Moraea_DarkMenuBar', 'Moraea_BlurBeta', 'Moraea.EnableSpinHack', 'Amy.MenuBar2Beta',
                 'Moraea_RimBetaDisabled', 'Moraea_ColorWidgetDisabled', 'Moraea_BacklightHack',
                 'ShowDate', 'InternalDebugUseGPUProcessForCanvasRenderingEnabled',
                 'WebKitExperimentalUseGPUProcessForCanvasRenderingEnabled',
                 'WebKitPreferences.acceleratedDrawingEnabled', 'NSEnableAppKitMenus', 'NSZoomButtonShowMenu']


def remove(path):
    if path.is_symlink() or path.is_file():
        path.unlink()
    elif path.exists():
        shutil.rmtree(path)


def edit_preferences(path, keys, boolean_only=False):
    if not path.exists():
        return []
    raw = path.read_bytes(); values = plistlib.loads(raw)
    changed = [key for key in keys if key in values and
               (not boolean_only or values[key] in (False, True, '0', '1', 'false', 'true'))]
    if changed:
        for key in changed:
            del values[key]
        path.write_bytes(plistlib.dumps(values, fmt=plistlib.FMT_BINARY if raw.startswith(b'bplist') else plistlib.FMT_XML,
                                       sort_keys=False))
    return changed


def cleanup(system, data):
    removed = []
    plugins = data/'Library/Application Support/SkyLightPlugins'
    if plugins.exists():
        remove(plugins); removed.append(str(plugins.relative_to(data)))
    preferences = {}
    for name, keys, limited in [('com.apple.CoreDisplay.plist', ['useMetal', 'useIOP'], True),
                                 ('.GlobalPreferences.plist', NONMETAL_KEYS, False)]:
        path = data/'Library/Preferences'/name
        changed = edit_preferences(path, keys, limited)
        if changed:
            preferences[name] = changed
    old_record = system/'System/Library/CoreServices/OpenCore-Legacy-Patcher.plist'
    if old_record.exists():
        for patch in plistlib.loads(old_record.read_bytes()).values():
            if not isinstance(patch, dict):
                continue
            for operation in ('Overwrite System Volume', 'Overwrite Data Volume', 'Merge System Volume', 'Merge Data Volume'):
                for folder, entries in patch.get(operation, {}).items():
                    if not folder.endswith('Extensions'):
                        continue
                    for name in entries:
                        path = data/'Library/Extensions'/name
                        if name.endswith('.kext') and path.exists():
                            remove(path); removed.append(str(path.relative_to(data)))
    relocated = data/'Library/Relocated Extensions'
    relocated.mkdir(parents=True, exist_ok=True, mode=0o755)
    for path in (data/'Library/Extensions').glob('*.kext'):
        if datetime.datetime.fromtimestamp(path.stat().st_mtime) < datetime.datetime(2021, 10, 1):
            destination = relocated/path.name
            remove(destination); shutil.move(str(path), destination)
            removed.append(str(path.relative_to(data))+' -> '+str(destination.relative_to(data)))
    return dict(removed=removed, preferences=preferences)


def target_identity(system):
    version = plistlib.loads((system/'System/Library/CoreServices/SystemVersion.plist').read_bytes())
    kernel = system/'System/Library/Kernels/kernel'
    match = re.search(rb'Darwin Kernel Version (\d+)\.(\d+)\.(\d+)', kernel.read_bytes())
    if match is None:
        raise ValueError('target kernel has no Darwin identity')
    return dict(product_version=version['ProductVersion'], product_build=version['ProductBuildVersion'],
                darwin_major=int(match[1]), darwin_minor=int(match[2]),
                kernel_sha256=hashlib.sha256(kernel.read_bytes()).hexdigest())



def rebind_macho_symbol(raw, old_sym, new_sym):
    """Rebind an undefined LC_SYMTAB symbol in a 64-bit x86_64 MH_KEXT_BUNDLE Mach-O."""
    data = bytearray(raw)
    if len(data) < 32:
        raise ValueError('Mach-O kext binary is truncated')
    magic, _cpu, _sub, filetype, ncmds, sizeofcmds, _flags, _res = struct.unpack_from('<8I', data, 0)
    if magic != 0xFEEDFACF or filetype != 11:
        raise ValueError(f'expected 64-bit MH_KEXT_BUNDLE Mach-O, got magic={hex(magic)} filetype={filetype}')
    pos = 32
    linkedit_pos = symtab_pos = cs_pos = None
    cs_cmdsize = cs_dataoff = None
    for idx in range(ncmds):
        cmd, cmdsize = struct.unpack_from('<II', data, pos)
        if cmd == 0x19:
            if data[pos + 8 : pos + 24].split(b'\x00', 1)[0] == b'__LINKEDIT':
                linkedit_pos = pos
        elif cmd == 0x2:
            symtab_pos = pos
        elif cmd == 0x1D:
            if idx != ncmds - 1:
                raise ValueError('LC_CODE_SIGNATURE is not the final load command')
            cs_pos, cs_cmdsize = pos, cmdsize
            cs_dataoff, _ = struct.unpack_from('<II', data, pos + 8)
        pos += cmdsize
    if linkedit_pos is None or symtab_pos is None:
        raise ValueError('Mach-O kext missing __LINKEDIT or LC_SYMTAB')
    symoff, nsyms, stroff, strsize = struct.unpack_from('<4I', data, symtab_pos + 8)
    old_bytes = old_sym.encode('ascii')
    new_bytes = new_sym.encode('ascii')
    matches = []
    already = 0
    for i in range(nsyms):
        ent_off = symoff + i * 16
        n_strx, n_type, _n_sect, _n_desc, _n_value = struct.unpack_from('<IBBHQ', data, ent_off)
        if (n_type & 0x0E) == 0 and 0 < n_strx < strsize:
            end = data.index(b'\x00', stroff + n_strx)
            name = bytes(data[stroff + n_strx : end])
            if name == old_bytes:
                matches.append(ent_off)
            elif name == new_bytes:
                already += 1
    if not matches:
        if already:
            return bytes(data), 'already-rebound'
        raise ValueError(f'undefined symbol {old_sym!r} not found in Mach-O symbol table')
    if cs_pos is not None:
        if cs_dataoff < stroff + strsize:
            raise ValueError(f'LC_CODE_SIGNATURE ({cs_dataoff}) overlaps LC_SYMTAB string table ({stroff + strsize})')
        data[cs_pos : cs_pos + cs_cmdsize] = b'\x00' * cs_cmdsize
        ncmds -= 1
        sizeofcmds -= cs_cmdsize
        struct.pack_into('<II', data, 16, ncmds, sizeofcmds)
        del data[cs_dataoff:]
    elif stroff + strsize != len(data):
        raise ValueError(f'LC_SYMTAB string table ({stroff + strsize}) does not end at EOF ({len(data)})')
    new_strx = len(data) - stroff
    raw_new = new_bytes + b'\x00'
    pad = b'\x00' * ((16 - (len(data) + len(raw_new)) % 16) % 16)
    data.extend(raw_new + pad)
    for ent_off in matches:
        struct.pack_into('<I', data, ent_off, new_strx)
    struct.pack_into('<I', data, symtab_pos + 20, len(data) - stroff)
    le_fileoff = struct.unpack_from('<Q', data, linkedit_pos + 40)[0]
    new_le_filesize = len(data) - le_fileoff
    new_le_vmsize = (new_le_filesize + 0xFFF) & ~0xFFF
    struct.pack_into('<Q', data, linkedit_pos + 32, new_le_vmsize)
    struct.pack_into('<Q', data, linkedit_pos + 48, new_le_filesize)
    return bytes(data), 'rebound'


def rebind_kext_symbol(bundle, executable_rel, old_sym, new_sym, owner='root:wheel'):
    """Apply an in-place undefined-symbol rebind to an installed kext bundle and ad-hoc re-sign it."""
    bundle = Path(bundle)
    exe = bundle / executable_rel
    if not exe.is_file():
        raise FileNotFoundError(f'kext executable missing for symbol rebind: {exe}')
    updated, status = rebind_macho_symbol(exe.read_bytes(), old_sym, new_sym)
    if status == 'rebound':
        mode = stat.S_IMODE(exe.stat().st_mode)
        exe.write_bytes(updated)
        exe.chmod(mode)
        sig_dir = bundle / 'Contents/_CodeSignature'
        if sig_dir.exists():
            remove(sig_dir)
        info_plist = bundle / 'Contents/Info.plist'
        sign_cmd = ['/usr/bin/codesign', '-f', '-s', '-']
        if info_plist.is_file():
            bid = plistlib.loads(info_plist.read_bytes()).get('CFBundleIdentifier')
            if bid:
                sign_cmd.extend(['-i', bid])
            sign_cmd.append(str(bundle))
        else:
            sign_cmd.append(str(exe))
        subprocess.run(sign_cmd, check=True)
        subprocess.run(['/usr/sbin/chown', '-R', owner, str(bundle)], check=True)
    return status


def apply(artifact, system, data, owner='root:wheel'):
    artifact, system, data = (Path(path).resolve() for path in (artifact, system, data))
    if system == Path('/') or data == Path('/'):
        raise ValueError('offline System/Data roots are required; refusing the booted root')
    profile = json.loads((artifact/'install-map.json').read_text())
    build = json.loads((artifact/'build.json').read_text())
    identity = target_identity(system)
    if identity['darwin_major'] != profile['target_darwin_major']:
        raise ValueError('hardware map applies to Darwin '+str(profile['target_darwin_major']))
    helpers = runpy.run_path(str(Path(__file__).with_name('files.py')))
    helpers['subprocess_wrapper'].owner = owner
    clean = cleanup(system, data)
    installed = []
    removed = []
    for entry in profile['entries']:
        destination = system/entry['destination'].lstrip('/')
        if entry['operation'] == 'Remove System Volume':
            if destination.exists() or destination.is_symlink():
                helpers['remove_file'](str(destination.parent), destination.name)
                removed.append(entry['destination'])
            continue
        # Unlike OCLP's silent skip, a missing GG parent is an unapplied map entry.
        if not destination.parent.is_dir():
            raise FileNotFoundError('hardware destination parent missing: '+str(destination.parent))
        source = artifact/'payload'/entry['support_package_relative_path']
        helpers['install_new_file'](str(source.parent), str(destination.parent), source.name, entry['operation'])
        installed.append(entry['destination'])
    rebound = []
    for spec in profile.get('symbol_rebinds', ()):
        bundle = system/spec['bundle'].lstrip('/')
        status = rebind_kext_symbol(bundle, spec['executable'], spec['from'], spec['to'], owner=owner)
        rebound.append(dict(bundle=spec['bundle'], executable=spec['executable'],
                            old=spec['from'], new=spec['to'], status=status))
    repair = data/'private/etc/rc.server'
    repair.parent.mkdir(parents=True, exist_ok=True, mode=0o755)
    subprocess.run(['ditto', str(artifact/'payload/RSRRepair'), str(repair)], check=True)
    subprocess.run(['/bin/chmod', '755', str(repair)], check=True)
    subprocess.run(['/usr/sbin/chown', owner, str(repair)], check=True)
    record = {'OpenCore Legacy Patcher': 'v'+profile['oclp_version'], 'PatcherSupportPkg': 'v'+profile['psp_version'],
              'Time Patched': datetime.datetime.now().isoformat(), 'OCLP Source Commit': profile['source_commit'],
              'OS Version': '%s.%s (%s)' % (identity['darwin_major'], identity['darwin_minor'], identity['product_build']),
              'Hardware Donor Policy': profile['donor_policy'], 'Custom Signature': build['psp_custom_signature'],
              'Kernel Debug Kit Used': 'Explicit external donor stage; see image build record',
              'Metal Library Used': 'Explicit static PSP hardware map', **profile['patches']}
    path = system/'System/Library/CoreServices/OpenCore-Legacy-Patcher.plist'
    path.write_bytes(plistlib.dumps(record, sort_keys=False))
    path.chmod(0o644)
    subprocess.run(['/usr/sbin/chown', owner, str(path)], check=True)
    return dict(operation='apply-oclp-hardware', actual_target=identity, donor_policy=profile['donor_policy'],
                installed=installed, **({'removed': removed} if removed else {}), **({'rebound': rebound} if rebound else {}), cleanup=clean, rsrrepair_sha256=hashlib.sha256(repair.read_bytes()).hexdigest(),
                finalization='REQUIRED: declared donor KDK, final Boot/System KC, Preboot and snapshot stages')
