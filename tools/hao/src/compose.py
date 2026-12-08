"""hao detect --compose: a build target for a Mac, composed from OCLP's model data and the packs it detects.

A target (pipeline/targets/NAME.json) and its OCLP hardware profile (src/host-tools/oclp-hardware/profiles/NAME.json)
say what an image is built for. Instead of writing both by hand for every model, compose() makes them from:

  - OCLP's model table, src/host-tools/oclp-hardware/models.json (made by oclp-models from OCLP's own smbios_data and
    sys_patch hardware classes): the board id, stock GPUs and Wi-Fi, and the patch sets OCLP selects per hardware item;
  - the packs those patch sets detect (packs/*.json, pipeline/patches.py select_packs);
  - the Mac itself when a hao detect profile is given (CPU features, firmware vendor, PCI devices).

Rules, in order (docs/design/generalize.md):

  1. Golden: a model with a reviewed target (MacBookPro9,2: mbp92) gets that target and its OCLP profile byte for
     byte. Composition never changes what the proven Mac builds; a test keeps the composed view of the 9,2 equal to it.
  2. Not a Mac (firmware vendor other than Apple, e.g. a PC or a VM) or a model OCLP's table does not know: the generic
     target (software graphics, the image proven in QEMU).
  3. A Mac in OCLP's table: a composed target. Each OCLP hardware item is kept only when every patch set it needs
     belongs to a detected pack; an item that is not covered is deferred (its patch sets left out of the profile), so
     an image never carries half of a GPU or Wi-Fi stack: a GPU without its pack runs in software, a Wi-Fi card
     without its pack leaves the Mac on Ethernet (graceful degradation, design piece 6).
"""
import hashlib
import json
import os
from pathlib import Path
import re
import runpy

TOP = Path(__file__).resolve().parents[3]
TARGETS = TOP / 'pipeline' / 'targets'
PROFILES = TOP / 'src' / 'host-tools' / 'oclp-hardware' / 'profiles'
MODELS = TOP / 'src' / 'host-tools' / 'oclp-hardware' / 'models.json'
GENERIC = 'generic'

# OCLP's OpenCore build settings for a composed Mac: the reviewed MacBookPro9,2's (a test keeps them equal), none of
# them model-specific. OCLP's efi_builder reads the model's own data (smbios_data) for everything else.
EFI_SETTINGS = {'sip_status': False, 'secure_status': False, 'serial_settings': 'None', 'opencore_debug': False,
                'showpicker': False, 'oc_timeout': 0, 'disable_mediaanalysisd': True, 'boot_efi': False}
EFI_SOURCE = 'pinned OCLP source and payloads; no installed OCLP application'

# OCLP's stock GPU (models.json "VENDOR ARCH") -> the GPU family "requires" names (docs/requires.md)
GPU_FAMILY = {'Intel Sandy Bridge': 'intel-snb', 'Intel Ivy Bridge': 'intel-ivb', 'Intel Haswell': 'intel-hsw',
              'Intel Broadwell': 'intel-bdw', 'Intel Skylake': 'intel-skl', 'Intel Kaby Lake': 'intel-kbl',
              'NVIDIA Tesla': 'nvidia-tesla', 'NVIDIA Kepler': 'nvidia-kepler', 'AMD TeraScale 1': 'amd-terascale',
              'AMD TeraScale 2': 'amd-terascale', 'AMD Legacy GCN v1': 'amd-gcn', 'AMD Legacy GCN v2': 'amd-gcn',
              'AMD Legacy GCN v3': 'amd-gcn', 'AMD Polaris': 'amd-polaris', 'AMD Vega': 'amd-vega',
              'AMD Navi': 'amd-navi'}

# What a CPU generation (OCLP's CPUGen) guarantees, lower case as "requires" reads it; used when no Mac was probed.
# hao-runtime needs SSSE3, SSE4.1, SSE4.2 and POPCNT (patches/hao-runtime "requires"): Nehalem and newer.
_GEN = ['pentium_4', 'yonah', 'conroe', 'penryn', 'nehalem', 'sandy_bridge', 'ivy_bridge', 'haswell', 'broadwell',
        'skylake', 'kaby_lake', 'coffee_lake', 'comet_lake', 'ice_lake']
_ADDS = {'conroe': ['ssse3'], 'penryn': ['sse4.1'], 'nehalem': ['sse4.2', 'popcnt'],
         'sandy_bridge': ['avx1.0', 'aes', 'pclmulqdq', 'xsave'], 'ivy_bridge': ['f16c', 'rdrand'],
         'haswell': ['avx2', 'bmi1', 'bmi2', 'fma'], 'broadwell': ['adx', 'rdseed']}
CPU_MINIMUM = ('ssse3', 'sse4.1', 'sse4.2', 'popcnt')


def cpu_lacking(detected=None, generation=None):
    """The instructions of CPU_MINIMUM this CPU lacks: from the probed features of a hao detect profile when it has
    them (the CPU as it is: an upgraded Mac Pro, a PC), else from what its OCLP CPU generation guarantees, else none
    known (an unprobed PC: not refused here)."""
    probed = {f.lower() for f in (detected or {}).get('cpu_features') or []}
    if probed:
        return [f for f in CPU_MINIMUM if f not in probed]
    if generation in _GEN:
        return [f for f in CPU_MINIMUM if f not in cpu_flags(generation)]
    return []


class ComposeError(RuntimeError):
    pass


def _patches():
    return runpy.run_path(str(TOP / 'pipeline' / 'patches.py'))


def table(path=MODELS):
    return json.loads(Path(path).read_text())


def cpu_flags(generation):
    """The CPU features a stock CPU of GENERATION has (lower case), from the table above."""
    if generation not in _GEN:
        return []
    out = []
    for g in _GEN[:_GEN.index(generation) + 1]:
        out += _ADDS.get(g, [])
    return out


def reviewed(model, targets=TARGETS):
    """(name, path) of the reviewed (hand-made, boot-proven) target for MODEL, or (None, None). The generic target is
    not a model's: it is the fallback of rule 2."""
    for p in sorted(Path(targets).glob('*.json')):
        d = json.loads(p.read_text())
        if d.get('model') == model and not d.get('generic') and not d.get('composed'):
            return p.stem, p
    return None, None


def name_for(model):
    """A composed target's name: the model in lower case, its punctuation as '-' (MacBookPro10,1 -> macbookpro10-1)."""
    return re.sub(r'[^a-z0-9]+', '-', model.lower()).strip('-')


def _verbatim(name, targets, profiles, support, notes, packs):
    """A committed target and its OCLP profile, byte for byte, with the packs they detect."""
    t = Path(targets) / (name + '.json')
    o = Path(profiles) / (name + '.json')
    target, profile = json.loads(t.read_text()), json.loads(o.read_text())
    chosen = _patches()['select_packs'](profile['patchset_order'], target.get('board_id'), packs)
    return {'name': name, 'support': support, 'target_bytes': t.read_bytes(), 'profile_bytes': o.read_bytes(),
            'target': target, 'oclp_profile': profile, 'notes': notes, 'deferred': [], 'packs': chosen}


def covered_sets(packs):
    """{patch set: pack} for every detectable (not opt-in) pack's declared OCLP patch sets."""
    out = {}
    for name, p in packs.items():
        if p.get('opt_in'):
            continue
        for s in p.get('oclp_patchsets', []):
            out.setdefault(s, name)
    return out


def split(hardware, packs):
    """(kept items, deferred items): an OCLP hardware item is kept when every patch set it needs belongs to a pack."""
    cover = covered_sets(packs)
    kept, deferred = [], []
    for item in hardware:
        (kept if all(s in cover for s in item['patchsets']) else deferred).append(item)
    return kept, deferred


def order(kept, oclp_order):
    """The kept items' patch sets in OCLP's own order (the table's per-model order)."""
    want = {s for i in kept for s in i['patchsets']}
    return [s for s in oclp_order if s in want]


def _key(text):
    return re.sub(r'[^a-z0-9]', '', text.lower())


def _gpu_kept(gpu, graphics):
    """Whether stock GPU (models.json "VENDOR ARCH", e.g. "AMD Legacy GCN v1") is one of the kept OCLP graphics items
    (their names after "Graphics:", e.g. " AMD Legacy GCN")."""
    return any(_key(gpu).startswith(_key(g)) for g in graphics)


def _pci(devices):
    """hao detect's devices as the PCI list of an OCLP hardware profile (ssd-target Computer.from_profile)."""
    return [{'name': d.get('name') or '%s:%s' % (d['vendor'], d['device']), 'vendor_id': '0x' + d['vendor'],
             'device_id': '0x' + d['device'], 'class_code': '0x%s00' % d['class']} for d in devices]


def compose(detected=None, model=None, packs=None, models=None, targets=TARGETS, profiles=PROFILES, golden=True):
    """The target for a Mac: DETECTED (a hao detect profile) or MODEL alone. GOLDEN False skips rule 1 (tests use it
    to compare the composed view of the proven Mac with its reviewed target). Returns {name, support, target,
    oclp_profile, packs, deferred, notes, target_bytes, profile_bytes}; support is 'proven', 'composed', 'partial'
    (some hardware deferred), 'generic' or 'unsupported' (a CPU without the hao runtime's instruction set)."""
    if detected is None and model is None:
        raise ComposeError('compose needs a hao detect profile or a model')
    model = model or detected.get('model')
    packs = packs if packs is not None else _patches()['load_packs']()
    models = models if models is not None else table()
    notes = []
    vendor = (detected or {}).get('firmware_vendor')
    if detected and detected.get('machine') not in (None, 'x86_64'):
        raise ComposeError('this Mac is %s, not an Intel Mac' % detected['machine'])
    name, _ = reviewed(model, targets)
    if golden and name and (vendor in (None, 'Apple')):
        board = (detected or {}).get('board_id')
        mine = json.loads((Path(targets) / (name + '.json')).read_text())
        if board and mine.get('board_id') and board != mine['board_id']:
            notes.append('board id %s differs from the reviewed %s target (%s): composed instead' % (board, name,
                                                                                                    mine['board_id']))
        else:
            return _verbatim(name, targets, profiles, 'proven',
                             ['%s: the reviewed, boot-proven target %s' % (model, name)], packs)
    row = models['models'].get(model)
    if vendor not in (None, 'Apple') or row is None:
        why = ('firmware vendor %s: not a Mac, so no Mac model data applies' % vendor if vendor not in (None, 'Apple')
               else '%s is not in OCLP\'s model table' % model)
        r = _verbatim(GENERIC, targets, profiles, 'generic',
                      [why + ': the generic target (software graphics; image profile generic adds its model pack; '
                             'a PC brings its own OpenCore: create-installer --opencore EFI)'], packs)
        lacking = cpu_lacking(detected)
        if lacking:
            r['support'] = 'unsupported'
            r['notes'].append('this CPU lacks %s, which the hao runtime needs: not supported' % ', '.join(lacking))
        return r
    kept, deferred = split(row['hardware'], packs)
    for item in deferred:
        role = item['name'].split(':', 1)[0]
        missing = [s for s in item['patchsets'] if s not in covered_sets(packs)]
        consequence = {'Graphics': 'graphics run in software',
                       'Networking': 'Wi-Fi stays off: use Ethernet, or a user pack (docs/design/generalize.md)',
                       }.get(role, 'that hardware gets no support')
        notes.append('%s: no pack for %s: %s' % (item['name'], ', '.join(missing), consequence))
    lacking = cpu_lacking(detected, row['cpu_generation'])
    if lacking:
        notes.append('%s CPU (%s) lacks %s, which the hao runtime needs: not supported' % (
            model, row['cpu_generation'], ', '.join(lacking)))
    patchsets = order(kept, row['patchsets'])
    gpus = list(row['stock_gpus'])
    graphics = [i['name'].split(':', 1)[1] for i in kept if i['name'].startswith('Graphics:')]
    families = sorted({GPU_FAMILY[g] for g in gpus if g in GPU_FAMILY and _gpu_kept(g, graphics)})
    if detected and detected.get('cpu_features'):
        flags = sorted({f.lower() for f in detected['cpu_features']})
        why = 'this Mac\'s CPU features (hao detect: machdep.cpu.features and leaf7_features)'
    else:
        flags = cpu_flags(row['cpu_generation'])
        why = 'what a stock %s CPU guarantees (compose.cpu_flags; the Mac was not probed)' % row['cpu_generation']
    tname = name_for(model)
    t = {'model': model, 'board_id': row['board_id'],
         'gpu': ', '.join(gpus) or 'none listed',
         'composed': {'by': 'hao detect --compose (tools/hao/src/compose.py)',
                      'from': 'src/host-tools/oclp-hardware/models.json (OCLP %s, %s)' % (
                          models.get('oclp_version'), (models.get('source_commit') or '')[:9]),
                      'models_sha256': hashlib.sha256(json.dumps(models, sort_keys=True).encode()).hexdigest(),
                      'kept': [i['name'] for i in kept], 'deferred': [i['name'] for i in deferred],
                      'marketing_name': row.get('marketing_name')},
         'facts': {'gpu': families, 'firmware': 'none', 'cpu': {'flags': flags, 'why': why}},
         'efi_build': {'source': EFI_SOURCE, 'settings': dict(EFI_SETTINGS)},
         'platform_data': {}}
    devices = (detected or {}).get('devices') or [d for k in ('gpu', 'wifi', 'audio') for d in (detected or {}).get(k, [])]
    if devices:
        t['facts']['devices'] = _pci(devices)
    darwin = models.get('darwin', {})
    o = {'schema': 1, 'name': '%s-composed-darwin%s' % (tname, darwin.get('major')), 'model': model, 'composed': True,
         'oclp_version': models.get('oclp_version'), 'source_commit': models.get('source_commit'),
         'donor_policy': {'darwin_major': darwin.get('major'), 'darwin_minor': darwin.get('minor'),
                          'build': darwin.get('build'), 'role': 'legacy Intel hardware ABI selection; never the '
                          'target OS identity'},
         'patchset_order': patchsets,
         'patches': {s: models['patchsets'][s] for s in patchsets},
         'entries': [],
         'comment': 'composed from OCLP\'s model table; entries (the support package paths) are resolved when the '
                    'hardware overlay is built for this model (src/host-tools/oclp-hardware)'}
    chosen = _patches()['select_packs'](patchsets, row['board_id'], packs)
    unproven = [p for p in chosen if model not in packs[p].get('proven_on', [])]
    if unproven:
        notes.append('packs not proven on %s: %s (try it and report: hao report)' % (model, ', '.join(unproven)))
    tb = (json.dumps(t, indent=1) + '\n').encode()
    ob = (json.dumps(o, indent=1) + '\n').encode()
    support = 'unsupported' if lacking else 'partial' if deferred else 'composed'
    return {'name': tname, 'support': support, 'target': t, 'oclp_profile': o,
            'packs': chosen, 'deferred': [i['name'] for i in deferred], 'notes': notes, 'target_bytes': tb,
            'profile_bytes': ob}


def write(result, out):
    """OUT/targets/NAME.json and OUT/oclp/NAME.json (new files); returns their paths."""
    out = Path(out)
    paths = []
    for sub, key in (('targets', 'target_bytes'), ('oclp', 'profile_bytes')):
        (out / sub).mkdir(parents=True, exist_ok=True)
        p = out / sub / (result['name'] + '.json')
        if p.exists() and p.read_bytes() != result[key]:
            raise ComposeError('%s exists with other content: remove it or choose another folder' % p)
        p.write_bytes(result[key])
        paths.append(p)
    return paths


# --- What this release can build for a composed target (docs/layout.md, Composed targets) ---------------------------
#
# A composed target is blank plus its platform. Its OCLP patch sets need OCLP's hardware overlay, an input row made
# for one patch-set list; this release has the rows its reviewed targets use. So fit() keeps a composed target's
# patch sets only when a reviewed target's OCLP profile has exactly the same ones with the same file operations (the
# other Ivy Bridge Macs share the MacBookPro9,2's); otherwise every OCLP item is deferred and the Mac gets blank with
# OCLP's OpenCore for its model: software graphics, Ethernet, no patched audio. Nothing is ever half installed.

ASSEMBLIES = TOP / 'pipeline' / 'assemblies'
BLANK_ASSEMBLY = 'blank'     # the base of a composed target without an overlay: blank-GOLDEN
COMPOSED = TOP / 'pipeline' / 'composed'     # where hao writes composed targets (git-ignored; copied with hao)
COMPOSED_ENV = 'HAO_COMPOSED'                 # another folder for them (tests: never the checkout's)


def overlays(targets=TARGETS, profiles=PROFILES):
    """{reviewed target: its OCLP profile} for every reviewed target whose profile selects patch sets: the hardware
    overlays this release has a row for."""
    out = {}
    for p in sorted(Path(targets).glob('*.json')):
        t = json.loads(p.read_text())
        o = Path(profiles) / p.name
        if t.get('generic') or t.get('composed') or not o.is_file():
            continue
        prof = json.loads(o.read_text())
        if prof.get('patchset_order'):
            out[p.stem] = prof
    return out


def default_assembly(target, golden=None, assemblies=ASSEMBLIES):
    """(path, assembly) of TARGET-GOLDEN, the assembly hao builds for a reviewed target by default (builder.assembly)."""
    for p in sorted(Path(assemblies).glob('*.json')):
        a = json.loads(p.read_text())
        if (a.get('target') == target or target == BLANK_ASSEMBLY) and \
                p.stem == '%s-%s' % (target, golden or a['golden_build']):
            return p, a
    raise ComposeError('no assembly %s-%s for target %s' % (target, golden or 'GOLDEN', target))


def fit(result, packs=None, targets=TARGETS, profiles=PROFILES):
    """RESULT (compose()) cut to what this release can build: "overlay" (the reviewed target whose hardware overlay it
    reuses, or None) and "base" (the reviewed target or blank, whose assembly it is derived from). A composed target
    whose patch sets no overlay row matches has them deferred, with a note saying what that leaves out."""
    r = dict(result)
    if r['support'] in ('proven', 'generic', 'unsupported'):
        r['overlay'] = r['name'] if r['support'] == 'proven' and r['oclp_profile'].get('patchset_order') else None
        r['base'] = r['name'] if r['support'] in ('proven', 'generic') else None
        return r
    packs = packs if packs is not None else _patches()['load_packs']()
    o = r['oclp_profile']
    order = o.get('patchset_order') or []
    if not order:
        return dict(r, overlay=None, base=BLANK_ASSEMBLY)
    for name, prof in overlays(targets, profiles).items():
        if prof['patchset_order'] == order and prof.get('patches') == o.get('patches'):
            o = dict(o, entries=prof.get('entries', []),
                     comment='composed from OCLP\'s model table; the hardware overlay and its entries are the reviewed '
                             'target %s\'s: the same patch sets with the same file operations' % name)
            return _rebytes(dict(r, oclp_profile=o, overlay=name, base=name))
    kept = r['target']['composed']['kept']
    notes = list(r['notes']) + ['%s: this release has no OCLP hardware overlay for %s: left out (%s)' % (
        item, ', '.join(order), 'graphics run in software' if item.startswith('Graphics') else
        'use Ethernet' if item.startswith('Networking') else 'not patched') for item in kept]
    t = json.loads(json.dumps(r['target']))
    t['composed']['kept'], t['composed']['deferred'] = [], t['composed']['deferred'] + kept
    t['facts']['gpu'] = []
    o = dict(o, patchset_order=[], patches={})
    chosen = _patches()['select_packs']([], t.get('board_id'), packs)
    return _rebytes(dict(r, target=t, oclp_profile=o, packs=chosen, deferred=r['deferred'] + kept, notes=notes,
                         support='partial', overlay=None, base=BLANK_ASSEMBLY))


def _rebytes(r):
    r['target_bytes'] = (json.dumps(r['target'], indent=1) + '\n').encode()
    r['profile_bytes'] = (json.dumps(r['oclp_profile'], indent=1) + '\n').encode()
    return r


def composed_root():
    """Where materialize writes: $HAO_COMPOSED, else pipeline/composed."""
    return Path(os.environ[COMPOSED_ENV]) if os.environ.get(COMPOSED_ENV) else COMPOSED


def materialize(result, root=None, golden=None, assemblies=ASSEMBLIES, top=TOP, replace=False):
    """Write a fitted composed target where the pipeline reads it (patches.py target_file, oclp_profile):
    ROOT/NAME/{targets,oclp,profiles,assemblies}/... The assembly is the base's (blank-GOLDEN, or the reviewed
    target's TARGET-GOLDEN whose overlay it shares) with this target, its own profile as the set, and no "hardware"
    input unless it keeps the overlay. Returns the assembly's path. Files already there must say the same, unless
    REPLACE (hao composes again: what it writes now is the current composition)."""
    if result['support'] not in ('composed', 'partial', 'own') or 'base' not in result:
        raise ComposeError('only a fitted composed target is written (support %s)' % result['support'])
    name = result['name']
    base_path, base = default_assembly(result['base'], golden, assemblies)
    base_profile = json.loads(Path(_patches()['set_path'](base['patch_set'])).read_text()) \
        if str(_patches()['set_path'](base['patch_set'])).endswith('.json') else {}
    folder = Path(root or composed_root()) / name
    profile = {'comment': 'composed by hao for %s: %s plus the packs its OCLP patch sets and board id detect (%s)' % (
                   result['target']['model'], 'blank' if result['base'] == BLANK_ASSEMBLY else
                   'the %s image\'s overlay' % result['base'], ', '.join(result['packs'])),
               'target': name, 'target_file': '../targets/%s.json' % name, 'recipes': [],
               'variants': list(base_profile.get('variants', []))}
    if result.get('profile_packs'):
        profile['packs'] = list(result['profile_packs'])
    asm = dict(base, target=name, target_file='../targets/%s.json' % name, patch_set='../profiles/%s.json' % name,
               repo='store/images/%s-%s' % (name, base['golden_build']),
               composed={'base': base_path.stem, 'overlay': result.get('overlay'), 'support': result['support'],
                         'deferred': result['deferred'], 'release_profile': _release_profile(base_path, base)})
    asm['inputs'] = {k: v for k, v in base['inputs'].items() if k != 'hardware' or result.get('overlay')}
    for key in ('cache_rebuild', 'cache_rebuild_hook'):
        asm.pop(key, None)
    files = {folder / 'targets' / (name + '.json'): result['target_bytes'],
             folder / 'oclp' / (name + '.json'): result['profile_bytes'],
             folder / 'profiles' / (name + '.json'): (json.dumps(profile, indent=1) + '\n').encode(),
             folder / 'assemblies' / ('%s-%s.json' % (name, base['golden_build'])): (json.dumps(asm, indent=2) +
                                                                                      '\n').encode()}
    for path, data in files.items():
        if path.exists() and path.read_bytes() != data and not replace:
            raise ComposeError('%s exists with other content: this Mac composes differently from when it was written'
                               % path)
    for path, data in files.items():
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_bytes(data)
    return folder / 'assemblies' / ('%s-%s.json' % (name, base['golden_build']))


def _release_profile(path, asm):
    """The release profile whose rows a composed build takes (installer.profile_release): generic for blank (blank
    never boots alone, and is at most listed as experimental; generic's rows are blank's and more), else the image
    profile the base assembly builds when it ships."""
    name = Path(str(asm['patch_set'])).stem
    if name == 'blank':
        return GENERIC
    prof = TOP / 'pipeline' / 'profiles' / (name + '.json')
    if prof.is_file() and json.loads(prof.read_text()).get('release'):
        return name
    return None


def same_platform(result, assembly):
    """Whether the fitted RESULT (this Mac, composed now) is the platform ASSEMBLY (a composed assembly, its paths
    made absolute) was written for: model, board id, OCLP patch sets and packs. hao install checks the Mac it runs on
    against the installer's kit with it."""
    t = json.loads(Path(assembly['target_file']).read_text())
    if t.get('efi_build', {}).get('base') == 'user':     # own OpenCore: its SMBIOS model is what the machine reports
        return result['target'].get('model') == t.get('model')
    o = json.loads((Path(assembly['target_file']).parents[1] / 'oclp' / Path(assembly['target_file']).name).read_text())
    mine = (result['target'].get('model'), result['target'].get('board_id'), result['oclp_profile'].get('patchset_order'))
    return mine == (t.get('model'), t.get('board_id'), o.get('patchset_order'))


# --- The compatibility verdict (design piece 3): one line before anything is erased ---------------------------------

VERDICT = {'own': 'your own OpenCore: hao merges what macOS 27 needs into it (not proven, try it and report)',
           'proven': 'supported: proven on this model',
           'composed': 'not proven on this model: hao can build it (try it and report)',
           'partial': 'not proven on this model, with hardware left out: hao can build it (try it and report)',
           'generic': 'not a Mac hao has data for: the generic image (software graphics) or your own OpenCore',
           'unsupported': 'not supported: this CPU cannot run macOS 27 programs through hao'}


def verdict(result):
    """{support, line, works, missing}: what the Mac gets, in a user's words. works and missing are short phrases."""
    t = result.get('target') or {}
    kept = (t.get('composed') or {}).get('kept')
    works, missing = [], []
    if result['support'] == 'proven':
        works.append('everything the MacBookPro9,2 image does')
    elif result['support'] in ('composed', 'partial'):
        works += ['macOS 27 with hao'] + ['%s (OCLP)' % k for k in kept or []]
        deferred = result.get('deferred') or []
        missing += ['%s: left out' % d for d in deferred]
        if any(d.startswith('Graphics') for d in deferred):
            missing.append('graphics acceleration: software rendering')
        elif not any(k.startswith('Graphics') for k in kept or []):
            missing.append('graphics: Tahoe\'s own driver for this GPU, not yet checked on macOS 27')
    elif result['support'] == 'generic':
        works.append('macOS 27 with software graphics')
    elif result['support'] == 'own':
        works.append('macOS 27 with hao, started by your own OpenCore')
        missing.append('graphics: whatever your OpenCore and Tahoe\'s drivers give, not yet checked on macOS 27')
    return {'support': result['support'], 'line': VERDICT[result['support']], 'works': works, 'missing': missing}


# --- A machine with its own OpenCore (design piece 2; create-installer --opencore EFI) --------------------------------

OWN_PACK = 'user-opencore'


def compose_own(folder, detected=None, model=None):
    """A composed target for a machine that brings its own OpenCore (EFI FOLDER, the one holding OC/): blank with that
    OpenCore as its ESP base (build-efi base user) and pack user-opencore. Its model is what their SMBIOS says
    (PlatformInfo Generic SystemProductName; the machine reports it as hw.model once their OpenCore starts it), else
    MODEL or the detected one. CPU facts: the probed ones, else the hao runtime's minimum, assumed (a note says so)."""
    import plistlib
    efi = Path(folder).expanduser().resolve()
    config = efi / 'OC' / 'config.plist' if (efi / 'OC' / 'config.plist').is_file() else efi / 'EFI' / 'OC' / 'config.plist'
    if not config.is_file():
        raise ComposeError('%s holds no OC/config.plist: name your EFI folder (the one with OC inside)' % efi)
    try:
        c = plistlib.loads(config.read_bytes())
    except Exception as x:
        raise ComposeError('%s is not a readable plist: %s' % (config, x)) from None
    smbios = ((c.get('PlatformInfo') or {}).get('Generic') or {}).get('SystemProductName')
    model = smbios or model or (detected or {}).get('model')
    if not model:
        raise ComposeError('your OpenCore names no SMBIOS model (PlatformInfo Generic SystemProductName): give --model')
    notes = ['your own OpenCore (%s): kept as it is, with only what macOS 27 needs merged in' % config]
    lacking = cpu_lacking(detected)
    if detected and detected.get('cpu_features'):
        flags = sorted({f.lower() for f in detected['cpu_features']})
        why = 'this machine\'s CPU features (hao detect)'
    else:
        flags = list(CPU_MINIMUM)
        why = 'assumed: the hao runtime\'s minimum (run hao detect on the machine to check it)'
        notes.append('CPU not probed: assumed to have %s (hao detect on the machine checks it)' % ', '.join(CPU_MINIMUM))
    name = 'own-' + name_for(model)
    t = {'model': model,
         'composed': {'by': 'hao create-installer --opencore (tools/hao/src/compose.py compose_own)',
                      'from': 'the machine\'s own OpenCore', 'kept': [], 'deferred': [], 'own_opencore': str(efi)},
         'facts': {'gpu': [], 'firmware': 'none', 'cpu': {'flags': flags, 'why': why}},
         'efi_build': {'base': 'user', 'folder': str(efi)},
         'platform_data': {}}
    o = {'schema': 1, 'name': name, 'model': model, 'composed': True, 'patchset_order': [], 'patches': {},
         'entries': [], 'comment': 'a machine with its own OpenCore: no OCLP root patches'}
    r = {'name': name, 'support': 'unsupported' if lacking else 'own', 'target': t, 'oclp_profile': o,
         'packs': _patches()['select_packs']([], None, None), 'profile_packs': [OWN_PACK], 'deferred': [],
         'notes': notes + (['this CPU lacks %s, which the hao runtime needs: not supported' % ', '.join(lacking)]
                           if lacking else []), 'overlay': None, 'base': BLANK_ASSEMBLY}
    return _rebytes(r)
