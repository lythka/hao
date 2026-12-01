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
        return _verbatim(GENERIC, targets, profiles, 'generic',
                         [why + ': the generic target (software graphics; image profile generic adds its model pack; '
                                'a PC brings its own OpenCore: create-installer --opencore EFI)'], packs)
    kept, deferred = split(row['hardware'], packs)
    for item in deferred:
        role = item['name'].split(':', 1)[0]
        missing = [s for s in item['patchsets'] if s not in covered_sets(packs)]
        consequence = {'Graphics': 'graphics run in software',
                       'Networking': 'Wi-Fi stays off: use Ethernet, or a user pack (docs/design/generalize.md)',
                       }.get(role, 'that hardware gets no support')
        notes.append('%s: no pack for %s: %s' % (item['name'], ', '.join(missing), consequence))
    if _GEN.index(row['cpu_generation']) < _GEN.index('nehalem'):
        notes.append('%s CPU (%s) lacks %s, which the hao runtime needs: not supported' % (
            model, row['cpu_generation'], ', '.join(f for f in CPU_MINIMUM if f not in cpu_flags(row['cpu_generation']))))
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
        notes.append('packs not proven on %s: %s (try it and report: hao report --compat)' % (model, ', '.join(unproven)))
    tb = (json.dumps(t, indent=1) + '\n').encode()
    ob = (json.dumps(o, indent=1) + '\n').encode()
    support = 'unsupported' if _GEN.index(row['cpu_generation']) < _GEN.index('nehalem') else \
        'partial' if deferred else 'composed'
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
