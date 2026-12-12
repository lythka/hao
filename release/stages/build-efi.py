#!/usr/bin/env python3
"""Build a target's base EFI (the ESP's EFI/ tree) from its "efi_build" and the pinned OpenCore release.

The target's "efi_build" says which base:
- "base": "oclp" (the default when "base" is absent; MacBookPro9,2): OCLP's OpenCore build for the target's model from
  the pinned OCLP source (--source, --site, --revision) and "settings" (OCLP build settings, SETTINGS), without OCLP's
  application; every *.efi it generated is replaced by the release's.
- "base": "qemu_reference" (generic): the qemu_reference_efi row's tree (--reference: the OpenCore tree tested on OVMF,
  EFI/BOOT/BOOTx64.efi and EFI/OC with OpenCore.efi, Drivers, Kexts and its config.plist), copied as
  src/kernel/foundation vm_esp.py copies it, its *.efi replaced by the release's, its apfs_aligned.efi loaded as
  vm_esp.py loads it. No OCLP configuration is generated; "settings" is refused.
- "base": "user" (a composed target for a machine with its own OpenCore, hao create-installer --opencore EFI): the
  user's EFI folder ("folder", the one holding OC/), its *.efi replaced by the release's, and only what macOS 27 needs
  merged into its config.plist (release/data/opencore-merge.json: Lilu, CryptexFixup and AMFIPass from the pinned OCLP
  source's payloads when the user has none, boot arguments, SIP, two settings); their ACPI, Booter, DeviceProperties,
  PlatformInfo and UEFI sections stay byte for byte. Their configuration as it was is kept beside it
  (EFI/OC/config-yours.plist) for opencore-user, which restores their boot arguments after hao-opencore.
The set's post recipes then complete the ESP (opencore-<model>, hao-opencore).
"""
import argparse
import copy
import hashlib
import json
import logging
from pathlib import Path
import plistlib
import re
import runpy
import zipfile
import shutil
import sys
import tempfile
import types

ROOT = Path(__file__).resolve().parents[2]
SETTINGS = {'sip_status', 'secure_status', 'serial_settings', 'opencore_debug',
            'showpicker', 'oc_timeout', 'disable_mediaanalysisd', 'boot_efi'}
BASES = ('oclp', 'qemu_reference', 'user')
REFERENCE_KEYS = {'base', 'comment'}
USER_KEYS = {'base', 'comment', 'folder'}
YOURS = 'EFI/OC/config-yours.plist'     # the user's configuration as it was, for opencore-user


def base_of(recipe, name):
    """The base of target NAME's "efi_build" (refused when it has none, or an unknown one)."""
    if 'efi_build' not in recipe:   # never another target's ESP (golden-run refuses such a target before staging)
        raise ValueError('target %s has no "efi_build": its base ESP is not defined' % name)
    base = recipe['efi_build'].get('base', 'oclp')
    if base not in BASES:
        raise ValueError('target %s: unknown "efi_build" base %r (known: %s)' % (name, base, ', '.join(BASES)))
    if base == 'user' and (set(recipe['efi_build']) - USER_KEYS or not recipe['efi_build'].get('folder')):
        raise ValueError('target %s: "efi_build" base user takes "folder" (the EFI folder) and nothing else' % name)
    if base == 'qemu_reference' and set(recipe['efi_build']) - REFERENCE_KEYS:
        raise ValueError('target %s: "efi_build" base qemu_reference takes no %s' % (
            name, ', '.join(sorted(set(recipe['efi_build']) - REFERENCE_KEYS))))
    return base


def release_binaries(tree, archive, rename=lambda relative: relative):
    """Replace each *.efi under TREE with the release ARCHIVE's X64/ copy of the same path (RENAME maps a path of TREE
    to the release's); return the replaced paths. Files the release does not have are kept."""
    replaced = []
    with zipfile.ZipFile(archive) as release:
        members = set(release.namelist())
        for path in sorted(tree.rglob('*.efi')):
            relative = str(path.relative_to(tree))
            name = 'X64/'+rename(relative)
            if name in members:
                path.write_bytes(release.read(name))
                replaced.append(relative)
    return replaced


def files_of(out):
    return {str(p.relative_to(out)): hashlib.sha256(p.read_bytes()).hexdigest()
            for p in sorted(out.rglob('*')) if p.is_file()}


def build_reference(recipe, target, opencore, selected, reference, out):
    """Base qemu_reference: the reference tree with the selected release's binaries (see the module docstring)."""
    if reference is None:
        raise ValueError('target %s: "efi_build" base qemu_reference needs --reference (row qemu_reference_efi)'
                         % target.stem)
    reference = Path(reference).resolve()
    vm_esp = runpy.run_path(str(ROOT/'intel/kernel/foundation/vm_esp.py'))
    lock = runpy.run_path(str(ROOT/'release/lock.py'))
    for name in ('EFI/BOOT/BOOTx64.efi', 'EFI/OC/OpenCore.efi', 'EFI/OC/config.plist'):
        if not (reference/name).is_file():
            raise ValueError('reference %s has no %s' % (reference, name))
    out.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix='efi-build-', dir=out.parent) as temporary:
        work = Path(temporary)/'esp'
        config = vm_esp['reference_tree'](reference, work)
        replaced = release_binaries(work, opencore)
        apfs = work/'EFI/OC/Drivers/apfs_aligned.efi'
        if apfs.is_file():
            vm_esp['add_apfs_driver'](config, work, apfs)
        (work/'EFI/OC/config.plist').write_bytes(plistlib.dumps(config))
        shutil.copytree(work, out)
    shared = ROOT/'intel/kernel/foundation/vm_esp.py'
    return dict(schema=1, operation='qemu-reference-base-efi', base='qemu_reference', model=recipe['model'],
                builder_sha256=hashlib.sha256(Path(__file__).read_bytes()).hexdigest(),
                shared_sha256={str(shared.relative_to(ROOT)): hashlib.sha256(shared.read_bytes()).hexdigest()},
                opencore_version=selected[1], opencore_variant=selected[2],
                opencore_archive_sha256=hashlib.sha256(opencore.read_bytes()).hexdigest(), opencore_replaced=replaced,
                reference_sha256=lock['content_sha256'](str(reference)),
                target_sha256=hashlib.sha256(target.read_bytes()).hexdigest(), files=files_of(out),
                scope='base EFI; image-specific hao additions are applied during image assembly')


def payload_kext(source, bundle):
    """The pinned OCLP source's RELEASE zip of BUNDLE (payloads/Kexts/Acidanthera/NAME-vX-RELEASE.zip), the same file
    OCLP's own builds take."""
    name = bundle[:-len('.kext')]
    found = sorted((Path(source)/'payloads/Kexts/Acidanthera').glob(name + '-v*-RELEASE.zip'))
    if len(found) != 1:
        raise ValueError('the OCLP source has %d RELEASE zips of %s' % (len(found), bundle))
    return found[0]


BOOT_GUID = '7C436110-AB2A-4BBB-A880-FE41995C9F82'
SIP_BITS = 0x803


class MergeError(RuntimeError):
    pass


def hao_boot_args(r):
    """hao's boot arguments, from the patch declaration that sets them in hao's own image (one source for both)."""
    spec = json.loads((ROOT / r['boot_args_from']).read_text())
    ops = list(spec.get('edits', []))
    for target in spec.get('edit', []):
        ops.extend(target.get('ops', []))
    for e in ops:
        if e.get('id') == 'boot-args':
            return e['args']['value'].split(), e.get('arg_reasons', {})
    raise MergeError('%s has no boot-args edit' % r['boot_args_from'])


def _get(d, dotted):
    for k in dotted.split('.'):
        if not isinstance(d, dict) or k not in d:
            return None
        d = d[k]
    return d


def _frozen(config, protected):
    return {k: plistlib.dumps({'v': _get(config, k)}) if _get(config, k) is not None else None for k in protected}


def _kext_entry(k):
    e = {'Arch': 'x86_64', 'BundlePath': k['bundle'], 'Comment': 'hao: ' + k['reason'], 'Enabled': True,
         'ExecutablePath': k['executable'], 'MaxKernel': k.get('max_kernel', ''), 'MinKernel': k.get('min_kernel', ''),
         'PlistPath': 'Contents/Info.plist'}
    return e


def merge_user(user, cpu_avx2, r):
    """(merged config, [change lines], [at-install lines]) for USER (a parsed config.plist). CPU_AVX2: the machine's
    CPU has AVX2 (adds -crypt_force_avx)."""
    if not isinstance(user, dict) or not all(isinstance(user.get(k), dict) for k in ('Kernel', 'Misc', 'NVRAM')):
        raise MergeError('not an OpenCore config.plist: it needs Kernel, Misc and NVRAM sections')
    before = _frozen(user, r['protected'])
    c = copy.deepcopy(user)
    changes, later = [], []
    add = c['Kernel'].setdefault('Add', [])
    have = {e.get('BundlePath') for e in add if isinstance(e, dict)}
    for k in r['kexts']:
        if k.get('at_install'):
            later.append('Kernel.Add %s: %s' % (k['bundle'], k['reason']))
            continue
        if k['bundle'] in have and k.get('keep_user'):
            changes.append('= Kernel.Add %s: yours is kept' % k['bundle'])
            continue
        at = len(add)
        if k.get('after'):
            idx = [i for i, e in enumerate(add) if isinstance(e, dict) and e.get('BundlePath') == k['after']]
            at = idx[-1] + 1 if idx else len(add)
        add.insert(at, _kext_entry(k))
        have.add(k['bundle'])
        changes.append('+ Kernel.Add %s (file from the release): %s' % (k['bundle'], k['reason']))
    for name in r['kernel_patches_at_install']:
        later.append('Kernel.Patch "%s": bound to the linked kernel collection' % name)
    quirks = c['Kernel'].setdefault('Quirks', {})
    for q, v in r['kernel_quirks'].items():
        if quirks.get(q) != v['value']:
            changes.append('~ Kernel.Quirks %s: %s -> %s: %s' % (q, quirks.get(q), v['value'], v['reason']))
            quirks[q] = v['value']
    sec = c['Misc'].setdefault('Security', {})
    for q, v in r['security'].items():
        if sec.get(q) != v['value']:
            changes.append('~ Misc.Security %s: %s -> %s: %s' % (q, sec.get(q), v['value'], v['reason']))
            sec[q] = v['value']
    nv = c['NVRAM'].setdefault('Add', {}).setdefault(BOOT_GUID, {})
    mine, reasons = hao_boot_args(r)
    if cpu_avx2:
        mine = mine + [r['boot_args_avx2']['arg']]
        reasons = dict(reasons, **{r['boot_args_avx2']['arg']: r['boot_args_avx2']['reason']})
    theirs = str(nv.get('boot-args', '')).split()
    names = {a.split('=', 1)[0] for a in theirs}
    added = [a for a in mine if a.split('=', 1)[0] not in names]
    for a in mine:
        if a not in theirs and a.split('=', 1)[0] in names:
            changes.append('= boot-args %s: yours (%s) is kept' % (a.split('=', 1)[0],
                                                                    next(t for t in theirs if t.split('=', 1)[0] ==
                                                                         a.split('=', 1)[0])))
    if added:
        nv['boot-args'] = ' '.join(theirs + added)
        for a in added:
            changes.append('+ boot-args %s: %s' % (a, reasons.get(a, 'hao-opencore')))
    csr = nv.get('csr-active-config')
    value = int.from_bytes(bytes(csr), 'little') if isinstance(csr, (bytes, bytearray)) else 0
    if value & SIP_BITS != SIP_BITS:
        new = value | SIP_BITS
        nv['csr-active-config'] = new.to_bytes(4, 'little')
        changes.append('~ csr-active-config: 0x%x -> 0x%x: %s' % (value, new, r['csr_active_config']['reason']))
    delete = c['NVRAM'].setdefault('Delete', {}).setdefault(BOOT_GUID, [])
    for key in r['nvram_delete']:
        if key not in delete:
            delete.append(key)
            changes.append('+ NVRAM.Delete %s: OpenCore writes the value above at every boot' % key)
    after = _frozen(c, r['protected'])
    touched = [k for k in r['protected'] if before[k] != after[k]]
    if touched:   # cannot happen through the rules above; a guard for any later rule
        raise MergeError('the merge would change %s: refused' % ', '.join(touched))
    return c, changes, later


def build_user(recipe, target, opencore, selected, source, out):
    """Base user: the user's EFI folder with only what macOS 27 needs merged in (see the module docstring)."""
    folder = Path(recipe['efi_build']['folder']).expanduser().resolve()
    efi = folder if (folder/'OC/config.plist').is_file() else folder/'EFI'
    if not (efi/'OC/config.plist').is_file():
        raise ValueError('target %s: %s holds no OC/config.plist' % (target.stem, folder))
    rules = json.loads((ROOT/'release/data/opencore-merge.json').read_text())
    # -crypt_force_avx always: a composed target's CPU flags are often assumed, not probed (a Skylake read as
    # lacking AVX2 restarted on every boot), and a CPU without AVX2 never reads it
    avx2 = True
    out.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix='efi-build-', dir=out.parent) as temporary:
        tree = Path(temporary)/'esp'
        shutil.copytree(efi, tree/'EFI', ignore=shutil.ignore_patterns('.DS_Store', '._*'))
        replaced = release_binaries(tree, opencore)
        user = plistlib.loads((tree/'EFI/OC/config.plist').read_bytes())
        merged, changes, later = merge_user(user, avx2, rules)
        added = []
        for k in rules['kexts']:
            if k.get('at_install') or (tree/'EFI/OC/Kexts'/k['bundle']).exists():
                continue
            with zipfile.ZipFile(payload_kext(source, k['bundle'])) as z:
                members = [m for m in z.namelist() if m.startswith(k['bundle'] + '/')]
                if not members:
                    raise ValueError('%s holds no %s' % (payload_kext(source, k['bundle']).name, k['bundle']))
                z.extractall(tree/'EFI/OC/Kexts', members)
            added.append(k['bundle'])
        (tree/YOURS).write_bytes(plistlib.dumps(user))
        (tree/'EFI/OC/config.plist').write_bytes(plistlib.dumps(merged))
        shutil.copytree(tree, out)
    return dict(schema=1, operation='user-base-efi', model=recipe.get('model'), folder=str(folder),
                opencore_version=selected[1], opencore_variant=selected[2],
                opencore_archive_sha256=hashlib.sha256(opencore.read_bytes()).hexdigest(), replaced=replaced,
                kexts_added=added, changes=changes, at_install=later,
                builder_sha256=hashlib.sha256(Path(__file__).read_bytes()).hexdigest(),
                target_sha256=hashlib.sha256(target.read_bytes()).hexdigest(), files=files_of(out),
                scope='base EFI: the user\'s own OpenCore with what macOS 27 needs; hao-opencore binds the rest')


def build(source, site, target, revision, opencore, out, reference=None):
    target, out = Path(target), Path(out).resolve()
    opencore=Path(opencore)
    selected=re.fullmatch(r'OpenCore-([0-9.]+)-(DEBUG|RELEASE)\.zip',opencore.name)
    if not selected:raise ValueError('expected a versioned OpenCore release archive')
    recipe = json.loads(target.read_text())
    base = base_of(recipe, target.stem)
    if out.exists():
        raise ValueError('EFI output must be new')
    if base == 'qemu_reference':
        return build_reference(recipe, target, opencore, selected, reference, out)
    if base == 'user':
        return build_user(recipe, target, opencore, selected, source, out)
    if reference is not None:
        raise ValueError('target %s: --reference is for "efi_build" base qemu_reference only' % target.stem)
    source = Path(source).resolve()
    settings = recipe['efi_build']['settings']
    if set(settings) - SETTINGS:
        raise ValueError('unsupported EFI setting: '+str(sorted(set(settings)-SETTINGS)))
    if site:
        sys.path.insert(0, str(Path(site).resolve()))
    # Upstream __init__ imports the application entry point. Import only the
    # source package namespace: configuration generation needs no GUI or updater.
    package = types.ModuleType('opencore_legacy_patcher')
    package.__path__ = [str(source/'opencore_legacy_patcher')]
    sys.modules[package.__name__] = package
    from opencore_legacy_patcher import constants
    from opencore_legacy_patcher.detections import device_probe
    from opencore_legacy_patcher.efi_builder.build import BuildOpenCore
    out.parent.mkdir(parents=True, exist_ok=True)
    with tempfile.TemporaryDirectory(prefix='efi-build-', dir=out.parent) as temporary:
        configuration = constants.Constants()
        configuration.current_path = Path(temporary)
        configuration.payload_path = source/'payloads'
        configuration.custom_model = recipe['model']
        # External-model generation uses OCLP's model dataset. Never probe the
        # build host, read its preferences, or generate replacement serials.
        configuration.computer = device_probe.Computer()
        for name, value in settings.items():
            if type(value) is not type(getattr(configuration,name)):
                raise ValueError('wrong type for EFI setting: '+name)
            setattr(configuration,name,value)
        BuildOpenCore(recipe['model'], configuration)
        generated = configuration.opencore_release_folder
        config_path = generated/'EFI/OC/config.plist'
        config = plistlib.loads(config_path.read_bytes())
        config['#Revision']['Build-Version'] = configuration.patcher_version+' source '+revision
        config['#Revision']['OpenCore-Version'] = selected[1]+' - '+selected[2]
        # The model builder's bundled core can differ from our selected release.
        # Replace the complete selected OpenCore binary family, not just its core.
        release_binaries(generated, opencore, lambda relative: 'EFI/BOOT/BOOTx64.efi'
                         if relative=='System/Library/CoreServices/boot.efi' else relative)
        # OpenCore discovers this standard Windows path without BlessOverride.
        # Both pinned validators reject the redundant upstream entry.
        config['Misc']['BlessOverride']=[p for p in config['Misc']['BlessOverride']
                                         if p!='\\EFI\\Microsoft\\Boot\\bootmgfw.efi']
        config_path.write_bytes(plistlib.dumps(config))
        shutil.copytree(generated,out)
        record = dict(schema=1, operation='oclp-base-efi', model=recipe['model'],
                      source='https://github.com/dortania/OpenCore-Legacy-Patcher',
                      source_revision=revision, builder_sha256=hashlib.sha256(Path(__file__).read_bytes()).hexdigest(),
                      oclp_version=configuration.patcher_version,
                      opencore_version=selected[1], opencore_variant=selected[2],
                      opencore_archive_sha256=hashlib.sha256(opencore.read_bytes()).hexdigest(), settings=settings,
                      target_sha256=hashlib.sha256(target.read_bytes()).hexdigest(),
                      files=files_of(out),
                      scope='base EFI; image-specific hao additions are applied during image assembly')
    return record


def main():
    parser=argparse.ArgumentParser(description=__doc__,formatter_class=argparse.RawDescriptionHelpFormatter)
    for name in ('source','target','opencore','out','record'):
        parser.add_argument('--'+name,type=Path,required=True)
    parser.add_argument('--site',type=Path)
    parser.add_argument('--reference',type=Path,help='the qemu_reference_efi row (base qemu_reference only)')
    parser.add_argument('--revision',required=True)
    args=parser.parse_args()
    logging.basicConfig(level=logging.INFO)
    # OCLP's terminal helper parses process arguments even through its build API.
    # Our CLI has already been parsed; do not expose it to upstream's parser.
    arguments=sys.argv
    try:
        sys.argv=sys.argv[:1]
        result=build(args.source,args.site,args.target,args.revision,args.opencore,args.out,args.reference)
    finally:
        sys.argv=arguments
    args.record.write_text(json.dumps(result,indent=2)+'\n')


if __name__=='__main__':main()
