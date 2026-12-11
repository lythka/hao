"""Bring your own OpenCore: merge only what macOS 27 needs into a user's existing OpenCore configuration.

A PC (or a Mac with a hand-made OpenCore) already boots with its own ACPI tables, SSDTs, device properties, SMBIOS and
firmware quirks; hao must not replace them. `hao create-installer --opencore EFI` reads the user's EFI folder and
shows, as a dry run, the configuration hao would install: data/opencore-merge.json names everything it adds, each with
its reason, and nothing else changes:

  - kexts: Lilu, CryptexFixup and AMFIPass when the user has none (a user's own copy is kept); IntelCommpage and
    HaoExec, whose entries and the kernel repairs are bound to the kernel collection `hao install` links (shown, not
    written, at this point);
  - boot-args: hao's arguments (patches/hao-opencore edits/config.json) added to the user's, never removing one; with
    an AVX2 CPU also -crypt_force_avx;
  - csr-active-config 0x803 unless the user's value already allows those bits; NVRAM Delete of boot-args and
    csr-active-config so the values apply;
  - Kernel.Quirks DisableLinkeditJettison and Misc.Security SecureBootModel Disabled.

merge() refuses (MergeError) a configuration that is not an OpenCore one, and checks after merging that every
protected section (ACPI, Booter, DeviceProperties, PlatformInfo, UEFI, Kernel.Block/Emulate/Force) is byte for byte
the user's: the merge itself can never touch them.
"""
import copy
import difflib
import json
from pathlib import Path
import plistlib

HERE = Path(__file__).resolve().parents[1]
TOP = HERE.parents[1]
RULES = HERE / 'data' / 'opencore-merge.json'
BOOT_GUID = '7C436110-AB2A-4BBB-A880-FE41995C9F82'
SIP_BITS = 0x803


class MergeError(RuntimeError):
    pass


def rules(path=RULES):
    return json.loads(Path(path).read_text())


def hao_boot_args(r=None, top=TOP):
    """hao's boot arguments, from the patch declaration that sets them in hao's own image (one source for both)."""
    r = r or rules()
    spec = json.loads((Path(top) / r['boot_args_from']).read_text())
    ops = list(spec.get('edits', []))
    for target in spec.get('edit', []):
        ops.extend(target.get('ops', []))
    for e in ops:
        if e.get('id') == 'boot-args':
            return e['args']['value'].split(), e.get('arg_reasons', {})
    raise MergeError('%s has no boot-args edit' % r['boot_args_from'])


def find_config(path):
    """The config.plist of the EFI folder PATH (PATH/OC/config.plist; an ESP root PATH/EFI/OC/config.plist works too)."""
    p = Path(path).expanduser()
    for c in (p / 'OC' / 'config.plist', p / 'EFI' / 'OC' / 'config.plist', p):
        if c.is_file() and c.name == 'config.plist':
            return c
    raise MergeError('%s holds no OC/config.plist: name your EFI folder (the one with OC inside)' % p)


def load(path):
    c = find_config(path)
    try:
        return c, plistlib.loads(c.read_bytes())
    except Exception as x:
        raise MergeError('%s is not a readable plist: %s' % (c, x)) from None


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


def merge(user, cpu_avx2=False, r=None, top=TOP):
    """(merged config, [change lines], [at-install lines]) for USER (a parsed config.plist). CPU_AVX2: the machine's
    CPU has AVX2 (adds -crypt_force_avx)."""
    r = r or rules()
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
    mine, reasons = hao_boot_args(r, top)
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


def diff(user, merged, name='config.plist'):
    """A unified diff of the two configurations' XML."""
    a = plistlib.dumps(user).decode().splitlines()
    b = plistlib.dumps(merged).decode().splitlines()
    return list(difflib.unified_diff(a, b, 'yours/' + name, 'merged/' + name, lineterm='', n=2))


def plan(path, cpu_avx2=True):
    """What create-installer --opencore PATH shows: {config, merged, changes, at_install, diff, protected}.
    CPU_AVX2 defaults to True: the build Mac is not the machine, and a CPU without AVX2 never reads -crypt_force_avx."""
    config_path, user = load(path)
    merged, changes, later = merge(user, cpu_avx2)
    return {'config': str(config_path), 'merged': merged, 'changes': changes, 'at_install': later,
            'diff': diff(user, merged), 'protected': rules()['protected']}


def show(c, p):
    """Print a plan on console C: by default one line (owner 12-03: the full list was a wall of text on every run);
    --show lists each change with its reason and what install binds later, --show-edits adds the XML diff."""
    added = [l.lstrip()[1:].strip() for l in p['changes'] if l.lstrip().startswith('+')]
    kexts = sum(1 for l in added if l.startswith('Kernel.Add'))
    args = sum(1 for l in added if l.startswith('boot-args'))
    other = len(added) - kexts - args
    parts = (['%d %s' % (kexts, 'kext' if kexts == 1 else 'kexts')] if kexts else []) + \
            (['%d boot %s' % (args, 'argument' if args == 1 else 'arguments')] if args else []) + \
            (['%d other %s' % (other, 'setting' if other == 1 else 'settings')] if other else [])
    folder = Path(p['config']).parent.parent if Path(p['config']).parent.name == 'OC' else Path(p['config'])
    home = str(Path.home())
    shown = '~' + str(folder)[len(home):] if str(folder).startswith(home + '/') else str(folder)
    c.print('  OpenCore   yours, from %s · hao adds %s%s (--show lists them)' % (
        shown, ' and '.join(parts) or 'nothing',
        ', and %d kernel %s when it installs' % (len(p['at_install']), 'fix' if len(p['at_install']) == 1 else 'fixes')
        if p['at_install'] else ''), 'steps')
    c.print('  Kept as yours: %s' % ', '.join(p['protected']), 'files')
    c.print('  hao adds:', 'files')
    for line in p['changes']:
        c.print('    ' + line, 'files')
    c.print('  Added by hao install, bound to the kernel it links:', 'files')
    for line in p['at_install']:
        c.print('    + ' + line, 'files')
    for line in p['diff']:
        c.print(line, 'edits')
