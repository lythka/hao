"""hao build-image, build-disk, create-installer, install: one plan, four places it runs (workflow plan, "One assembler,
three contexts").

Each command resolves the same things first: the Mac (a hao detect profile, or --model and its recorded profile), its
packs, the assembly (pipeline/assemblies: target, Golden Gate and donor builds, set) and the recipes each pack brings
(pipeline/patches.py plan --packs). Then it shows its steps at the console's level and, without --dry-run, runs them:

  build-image       materialise the overlays and assemble an image in the builder VM (pipeline/golden-run),
                    committed to an image repository. Development and CI.
  build-disk        output (b): the same assembly onto an external SSD (disks.py "external" gate)
  create-installer  output (a): the USB stick, partition 1 OpenCore + Recovery with the launcher, partition 2 the kit
  install           on the target, from the stick: the assembly onto the internal disk (disks.py "internal" gate)

build-disk and install assemble from the relocatable kit (pipeline/kit.py, workflow plan step 16) on the Mac they
run on: build-disk stages the kit first (golden-run --stage-kit), install takes the one on the stick (--kit). Both
run pipeline/stages/golden-assemble.sh onto the confirmed disk, which golden-image.py's DiskTarget checks again
(policy external for build-disk, internal for install). They need what the builder VM gives the assembly: root,
System Integrity Protection's filesystem protection off and AMFI relaxed (the build makes firmlinks with an ad hoc
entitled tool). The installer's Recovery starts that way; a Mac's everyday macOS does not, and hao never changes
it: the command stops before writing. create-installer writes the stick (installer.py, stick.py).
"""
import json
import os
import plistlib
from pathlib import Path
import runpy
import subprocess
import sys
import contextlib
import datetime
import io
import re

from console import Stopped
import compose as COMPOSE
import detect as DETECT
import disks as DISKS
import macos as MAC
import assets as ASSETS
import safety as SAFE
import waydown as WD
from waydown import (RECORD, MANIFESTS, BOOTSTRAP, RESTART_SECONDS, data_volume, write_install_record,  # noqa: F401
                     set_startup_disk, key_within, restart)

TOP = Path(__file__).resolve().parents[3]
ASSEMBLIES = TOP / 'pipeline' / 'assemblies'
PROFILES = TOP / 'pipeline' / 'profiles'      # image profiles: what an image is (target, packs, recipes)
TARGETS = TOP / 'pipeline' / 'targets'

# The step lists of the console mockups (Hao Console Variations), per command.
HOST_STEPS = ('Download', 'Unpack', 'Prepare packs')
from progress import INSTALL
DISK_STEPS = tuple(phase.title for phase in INSTALL)
STEPS = ('Lay out the disk', 'Copy macOS', 'Add Intel support from Tahoe', 'Apply packs', 'Link the kernel', 'Seal',
              'Make it bootable')
STEPS = {
    'build-image': ('Prepare packs', 'Assemble in the builder VM', 'Commit the image'),
    'build-image-here': ('Prepare the kit', 'Assemble the image on this Mac', 'Keep the reusable parts'),
    'build-image-bundle': ('Prepare the kit', 'Assemble the image on this Mac', 'Keep the reusable parts',
                           'Make the image bundle'),
    'build-disk': HOST_STEPS + DISK_STEPS,
    'create-installer': HOST_STEPS + ('Write the USB installer',),
    'install': DISK_STEPS,
}
# What each disk step is, in golden-image.py's terms (LAYERS, then the set, then snapshot/posts/EFI).
DISK_DETAIL = {phase.title: phase.note for phase in INSTALL}
HERE_STEPS = ('Prepare the kit', 'Assemble the image on this Mac', 'Keep the reusable parts')
BUILDS = Path.home() / 'Library' / 'Caches' / 'hao' / 'builds'
AMFI_RELAXED = re.compile(r'(^|\s)(amfi_get_out_of_my_way=(1|0x1)|amfi=0x80)(\s|$)')


# What a build Mac leaves to the target's finish (golden-image.py FINISH_KINDS; FINISH.json's "system", waydown.py):
# the firmlinks, which need AMFI relaxed, and the boot snapshot that must hold them.
FINISH = ('firmlinks', 'snapshot')
# A bundle folder's name as the NetBoot server offers it (src/installer/netboot: letters, digits and . _ , + -)
BUNDLE_NAME = re.compile(r'^[A-Za-z0-9._,+-]+$')


def environment_refusal(host, finish=False, elevated=False):
    """Why this Mac cannot assemble onto a disk, or None. The assembly formats APFS, makes firmlinks with an ad hoc
    entitled tool and sets restricted flags, as it does in the builder VM: root, SIP's filesystem protection off
    (CSR_ALLOW_UNRESTRICTED_FS) and AMFI relaxed (amfi_get_out_of_my_way=1, or the NetBoot Recovery's amfi=0x80).
    FINISH: an image the target finishes (FINISH): root only. What else an everyday macOS refuses is the Phase 0
    spike's question (pipeline/buildmac-split.json); the assembly stops at the first refusal and names its step.
    ELEVATED: hao runs as the user and its root steps run through sudo -n, with the password asked once (admin.py)."""
    if host.euid() != 0 and not elevated:
        return 'not running as root'
    if finish:
        return None
    csr = host.csr_config()
    if csr is None or not csr & MAC.CSR_ALLOW_UNRESTRICTED_FS:
        return 'System Integrity Protection\'s filesystem protection is on'
    r = host.run(['nvram', 'boot-args'], check=False)
    args = r.stdout.decode(errors='replace').partition('\t')[2].strip() if r.returncode == 0 else ''
    if not AMFI_RELAXED.search(args):
        return 'AMFI is not relaxed (no amfi_get_out_of_my_way=1 boot argument)'
    return None


def assemble_onto(a, c, host, path, info, policy, run=subprocess.call):
    """Stage the kit (unless --kit names one), assemble it onto the confirmed disk with golden-assemble.sh, keep the
    sealed cryptex images it made. Returns the build folder."""
    why = environment_refusal(host)
    if why and policy == 'internal':          # hao install: the user's words
        raise Stopped('macOS 27 can be installed only from the USB installer', cause=why, code=5,
                      why='the USB installer starts this Mac in the way installing needs',
                      options=['Start this Mac from the USB installer: hold Option while it starts and choose EFI Boot. '
                               'The installer opens on its own.'],
                      untouched='nothing was written to any disk')
    if why:
        raise Stopped('this Mac cannot build onto a disk: %s' % why,
                      why='the build formats APFS and makes firmlinks, which macOS allows only with System Integrity '
                          'Protection and AMFI relaxed, as in the installer\'s Recovery',
                      options=['start the Mac from the hao installer and run hao install there',
                               'or build an image file instead: hao build-image REPO --model MODEL'],
                      untouched='nothing was written to any disk')
    name = DISKS.normalize(a.disk) if policy != 'image' else None
    work = Path(getattr(a, 'work', None) or BUILDS / datetime.datetime.now().strftime('%Y%m%d-%H%M%S')).resolve()
    record = None
    kit = Path(a.kit).resolve() if getattr(a, 'kit', None) else None
    # what root reads and writes from here on (the kit, the work folder, this checkout's store) is no one else's to
    # change: checked before anything is staged, and again for the folders staging made
    on_stick = bool(os.environ.get('HAO_STICK'))

    def no_one_else(*places, tree=()):
        for where in places:
            check = SAFE.others_can_change_tree if where in tree else SAFE.others_can_change
            why = check(where, owners=not on_stick)
            if why:
                c.event('folder.refused', detail=why)
                raise Stopped('the work folder can be changed by another user', untouched='nothing was written to any disk',
                              options=['Use a private work folder that other users cannot change.'])
    with c.task('Checking installation files'):
        no_one_else(work, TOP / 'store', *([kit] if kit else []), tree=[kit] if kit else [])
    if kit is None:
        record = work / 'record'
        cmd = [sys.executable, '-I', str(TOP / 'pipeline' / 'golden-run'), str(path), '--stage-kit',
               '--work', str(work / 'stage'), '--record', str(record)]
        c.event('command', argv=cmd)
        c.item('prepare the kit  ' + c.paint('dim', str(work / 'stage' / 'share')), 'files')
        if run(cmd):
            raise Stopped('preparing the kit failed', untouched='nothing was written to the disk',
                          options=['the record is in %s' % record])
        kit = work / 'stage' / 'share'
    if not (kit / 'kit.json').is_file():
        raise Stopped('%s holds no installation files (no kit.json)' % kit, untouched='nothing was written to the disk')
    local = assembly_local(a, work)
    prior = resumed_work(a)
    # A kit staged here is collected afterwards (golden-run --collect-kit keeps its sealed cryptex images); a kit
    # named with --kit (hao install from the stick) is not, so storing them would only fill the stick.
    # policy image (hao install --build-on-drive): no disk; golden-image.py's ImageTarget, the raw image
    # LOCAL/target.img, on the drive the kit is on (kit.py render without --disk)
    cmd = ['sh', str(kit / 'assembly-source' / 'golden-assemble.sh'), str(kit), str(local)] + (
           [] if record is not None else ['--no-cryptex-cache']) + (['--disk', name,
           '--confirm-disk', name] if name else []) + (['--external'] if policy == 'external' else []) + (
           ['--resume', str(prior)] if prior else [])
    if record is None:
        # a kit named with --kit had its whole tree checked above (minutes over USB): only the assembler's folder is new
        no_one_else(local)
    else:
        with c.task('Checking the prepared files'):
            no_one_else(kit, local, tree=[kit])
    if local.exists() and (not local.is_dir() or local.is_symlink() or any(local.iterdir())):
        # the assembler's own folder is new (its configuration and copies are made there as root, never over old files)
        raise Stopped('nothing was erased: %s is not a new, empty folder' % local, untouched='nothing was written to any disk',
                      options=['remove it or name another work folder'])
    expect = getattr(a, 'disk_expect', None)
    if expect:                      # the assembler checks it again right before it erases (golden-image.py DiskTarget)
        import atexit
        import shutil
        import tempfile
        private = tempfile.mkdtemp(prefix='hao-disk-')     # this user's, 0700: no one else can replace the file
        atexit.register(shutil.rmtree, private, True)
        ident = Path(private) / 'disk-identity.json'
        fd = os.open(ident, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW, 0o600)
        with os.fdopen(fd, 'w') as f:
            f.write(json.dumps(expect['identity'], indent=1) + '\n')
        cmd[cmd.index('--confirm-disk') + 2:cmd.index('--confirm-disk') + 2] = ['--disk-identity', str(ident)]
    if expect:                      # staging can take long: the confirmed disk must still be the one at this number
        why = DISKS.recheck(host, name, expect['identity'], expect['policy'], expect['minimum'], expect['sources'])
        if why:
            raise Stopped('/dev/%s was not erased: %s' % (name, why), untouched='nothing was written to any disk',
                          options=['check the disks (diskutil list) and run the command again'])
    c.event('command', argv=cmd)
    c.item('Installing on %s' % (DISKS.label(info) if info else local / 'target.img'), 'files')
    rc = run(cmd)
    if rc:
        step = failed_step(local / 'work')
        c.event('install.failed', disk=name, returncode=rc, step=step, work=str(work))
        options = ['Start the installer again to retry from the beginning.' if not name else
                   'Start the installer again to retry from an empty disk.']
        if step in RESUMABLE:
            options.append('You can also continue this attempt using the saved work folder; see the install guide.')
        raise Stopped('installation could not finish' if name else 'building macOS 27 could not finish',
                      why='The destination disk is incomplete and cannot start macOS yet.' if name else
                          'Nothing on this Mac\'s disks was changed.', options=options)
    if record is not None and run([sys.executable, '-I', str(TOP / 'pipeline' / 'golden-run'), '--collect-kit',
                                   str(record)]):
        c.warning('the sealed cryptex images were not kept for reuse; the next build makes them again')
    return work


# golden-image.py's RESUMABLE: the steps a failed install can continue at (the steps before them completed)
RESUMABLE = ('boot-and-esp', 'hardware', 'cache-build', 'posts')


def step_title(step):
    """The install screen's name for an assembly step (progress.INSTALL), e.g. 'hardware' -> 'Adding support for this
    Mac'; the step itself when no phase lists it."""
    for name in (step, (step or '').split(' ')[0], (step or '').rstrip('s')):   # 'recipe NAME', 'recipes'
        for phase in INSTALL:
            if name in phase.steps:
                return phase.title
    return step


def failed_step(work):
    """The step a failed assembly (its work folder) stopped in, or None."""
    try:
        steps = json.loads((Path(work) / 'build.json').read_text()).get('steps', [])
    except (OSError, ValueError):
        return None
    left = [row['name'] for row in steps if not row.get('complete')]
    return left[0] if left else None


def assembly_local(a, work=None):
    """The assembler's LOCAL folder (--local, else WORK/local), resolved as assemble_onto uses it."""
    if getattr(a, 'local', None):
        return Path(a.local).resolve()
    return (Path(work if work is not None else a.work).resolve() / 'local').resolve()


def resumed_work(a):
    """--resume WORK: the failed run's assembler work folder (WORK/local/work, or WORK itself), or None."""
    if not getattr(a, 'resume', None):
        return None
    for folder in (Path(a.resume) / 'local' / 'work', Path(a.resume)):
        if (folder / 'build.json').is_file():
            return folder.resolve()
    raise Stopped('%s is not the folder of a stopped install' % a.resume, untouched='nothing was written',
                  options=['name the folder the failure panel or its log gives, or start without --resume'])


def _quiet(fn, *args, **kw):
    """Call FN with its stderr chatter (patches.py prints skipped recipes) kept out of the console."""
    with contextlib.redirect_stderr(io.StringIO()):
        return fn(*args, **kw)


def target_data(name):
    """pipeline/targets/NAME.json, or {} when there is none."""
    try:
        return json.loads((TARGETS / (name + '.json')).read_text()) if name else {}
    except (OSError, ValueError):
        return {}


def composed_paths(asm, path):
    """ASM (an assembly read from PATH) with a composed target's "target_file" and a profile-file "patch_set", both
    relative to the assembly's folder (compose.materialize writes them so), made absolute: golden-run does the same."""
    out = dict(asm)
    if out.get('target_file'):
        out['target_file'] = str((Path(path).parent / out['target_file']).resolve())
    if str(out.get('patch_set', '')).endswith('.json'):
        out['patch_set'] = str((Path(path).parent / out['patch_set']).resolve())
    return out


def target_file(asm):
    """The target file of assembly ASM: pipeline/targets/TARGET.json, or a composed target's ("target_file")."""
    return Path(asm['target_file']) if asm.get('target_file') else TARGETS / (asm['target'] + '.json')


def is_generic_target(target):
    """Whether TARGET is the generic one (software graphics, "generic": true): the image for Macs without their own."""
    return bool(target_data(target).get('generic'))


GENERIC_FOR = 'virtual machines and non-Apple PCs'


def generic_stand_in(profile):
    """Whether PROFILE's model is only the generic target's SMBIOS (the generic image chosen by name, no Mac): then it
    names no machine the user has, and hao says who the image is for instead (GENERIC_FOR)."""
    return profile.get('from') == 'model' and is_generic_target(profile.get('target'))


def names():
    try:
        return json.loads((Path(__file__).resolve().parents[1] / 'data' / 'names.json').read_text())
    except (OSError, ValueError):
        return {}


def model_name(model):
    """Apple's name for MODEL ("MacBook Pro (13-inch, Mid 2012)"), or MODEL itself (tools/hao/data/names.json)."""
    return names().get('models', {}).get(model or '', model)


def macos_name(build):
    """"macOS 27.2.1 (26B131)" for a golden BUILD, or "macOS 27 (BUILD)"."""
    return 'macOS %s (%s)' % (names().get('macos', {}).get(build or '', '27'), build) if build else 'macOS 27'


def shown_model(profile):
    """The model as the user reads it: GENERIC_FOR for the generic image's stand-in, else the model."""
    return GENERIC_FOR if generic_stand_in(profile) else profile.get('model')


def image_profiles():
    """{name: profile} of pipeline/profiles."""
    return {p.stem: json.loads(p.read_text()) for p in sorted(PROFILES.glob('*.json'))}


BLANK = 'blank'         # the OS layer alone (pipeline/profiles/blank.json): composed with a platform, never booted alone


def generic_profiles(release=None):
    """The image profiles whose target is generic: those RELEASE carries ("profiles"), or with no release this
    checkout's that are marked "release" (a dev profile such as dev-generic is chosen by name, never offered). A
    release without "profiles" carries none. The blank profile (the OS layer alone, on the generic target because it
    selects no platform) is not one: it has no platform to boot with."""
    if release is not None:
        return [n for n, p in sorted((release.get('profiles') or {}).items())
                if is_generic_target(p.get('target')) and n != BLANK]
    return [n for n, p in image_profiles().items()
            if is_generic_target(p.get('target')) and n != BLANK and p.get('release') is True]


def image_profile(a):
    """--profile NAME when NAME is an image profile (pipeline/profiles/NAME.json, e.g. generic), kept in a.image_profile;
    None when --profile is a hao detect profile file (a path to an existing file, or a name ending in .json)."""
    if getattr(a, 'image_profile', None):
        return a.image_profile
    value = getattr(a, 'profile', None)
    if not value or value.endswith('.json') or '/' in value or Path(value).expanduser().is_file():
        return None
    if not (PROFILES / (value + '.json')).is_file():
        raise Stopped('no image profile %s' % value,
                      why='--profile takes an image profile by name or a profile file from hao detect',
                      options=['one of: ' + (', '.join(image_profiles()) or 'none in this checkout'),
                               'or a file: --profile mac.json (hao detect --out mac.json on that Mac)'],
                      untouched='nothing was downloaded or written')
    a.image_profile = value
    return value


def model_profile(model):
    """A profile for MODEL named alone (--model) when no reviewed target has it: what compose needs, nothing probed."""
    return {'format': 1, 'model': model, 'board_id': None, 'cpu': None, 'memory_bytes': None, 'machine': 'x86_64',
            'gpu': [], 'wifi': [], 'audio': [], 'matched': [], 'oclp_patchsets': [],
            'patchsets_source': 'OCLP\'s model table (src/host-tools/oclp-hardware/models.json)', 'packs': [],
            'proven': {}, 'proven_model': False, 'notes': [], 'firmware_vendor': None, 'cpu_features': [],
            'unknown': [], 'target': None, 'from': 'model'}


def assembly_file(name):
    """The assembly file NAME names: a file, a path under hao's folder (a composed one, as the USB installer's launcher
    passes it), or pipeline/assemblies/NAME.json."""
    for p in (Path(name), TOP / name):
        if str(name).endswith('.json') and p.is_file():
            return p
    return Path(name) if Path(name).is_file() else ASSEMBLIES / (name + '.json')


def assembly_ref(path):
    """How a record and the USB installer's launcher name assembly PATH: its name, or for a composed one its path
    under hao's folder (copied with hao onto the drive)."""
    path = Path(path)
    if path.parent == ASSEMBLIES:
        return path.stem
    try:
        return str(path.resolve().relative_to(TOP.resolve()))
    except ValueError:
        return str(path)


def composed(a, p):
    """A Mac without a reviewed target (docs/layout.md, Composed targets): its target composed from OCLP's model data,
    fitted to this release, written into pipeline/composed and named in a.assembly (and a.release_profile, the release
    profile whose rows it builds from). Stops (exit 5) for a CPU hao cannot run on, and for a machine hao has no
    model data for (the generic image or the user's own OpenCore instead). With a composed --assembly (hao install
    from the USB installer), this Mac must compose to the platform it was made for."""
    model = p.get('model')
    given = getattr(a, 'assembly', None)
    path = assembly_file(given) if isinstance(given, str) else None
    asm = composed_paths(json.loads(path.read_text()), path) if path and path.is_file() else {}
    target = json.loads(Path(asm['target_file']).read_text()) if asm.get('target_file') else {}
    folder = getattr(a, 'opencore_folder', None)
    try:
        if folder or target.get('efi_build', {}).get('base') == 'user':
            # a machine with its own OpenCore: its SMBIOS model names it; on the machine (hao install) it is the one
            # the installer was made for when that model is what it reports
            r = COMPOSE.compose_own(folder, None if p.get('from') == 'model' else p, model) if folder else \
                COMPOSE._rebytes(dict(name=asm['target'], support='own', target=target, deferred=[], notes=[],
                                      oclp_profile={'patchset_order': []}, overlay=None, base=COMPOSE.BLANK_ASSEMBLY,
                                      profile_packs=[COMPOSE.OWN_PACK],
                                      packs=_quiet(runpy.run_path(str(TOP / 'pipeline' / 'patches.py'))
                                                   ['select_packs'], [], None)))
        else:
            r = COMPOSE.fit(COMPOSE.compose(detected=None if p.get('from') == 'model' else p, model=model))
    except COMPOSE.ComposeError as x:
        raise Stopped('hao cannot make an image for %s' % (model or 'this machine'), cause=str(x), code=5,
                      untouched='nothing was downloaded or written')
    model = model or r['target'].get('model')
    v = COMPOSE.verdict(r)
    if r['support'] == 'unsupported':
        raise Stopped('%s is not supported: %s' % (model, v['line'].split(': ', 1)[-1]), code=5,
                      why='; '.join(n for n in r['notes'] if 'hao runtime needs' in n) or v['line'],
                      options=['hao report writes what this Mac has, for a GitHub issue'],
                      untouched='nothing was downloaded or written')
    if r['support'] == 'generic':
        raise Stopped('hao has no model data for this machine (%s)' % model, code=5, why=r['notes'][0],
                      options=['a virtual machine, or a PC without its own OpenCore: the generic image, software '
                               'graphics (--profile generic)',
                               'a PC with its own OpenCore: see what hao would merge into it '
                               '(create-installer --opencore EFI --dry-run)'],
                      untouched='nothing was downloaded or written')
    if asm.get('target_file'):          # the composed assembly an installer was made with (hao install)
        if not COMPOSE.same_platform(r if r['support'] != 'own' or folder else dict(r, target=dict(target, model=model)),
                                     asm):
            raise Stopped('this installer was made for %s, not for this Mac (%s)' % (
                              json.loads(Path(asm['target_file']).read_text()).get('model'), model), code=5,
                          why='its startup files and drivers are chosen for the Mac it was made for',
                          options=['make the installer again for this Mac: hao create-installer --model %s' % model],
                          untouched='nothing was written')
    else:
        try:
            path = COMPOSE.materialize(r, replace=True)
        except COMPOSE.ComposeError as x:
            raise Stopped('the composed target for %s could not be written' % model, cause=str(x),
                          options=['move pipeline/composed/%s away and run the command again' % r['name']],
                          untouched='nothing was downloaded or written')
        a.assembly = assembly_ref(path)
        a.release_profile = json.loads(path.read_text())['composed']['release_profile']
    packs = _quiet(runpy.run_path(str(TOP / 'pipeline' / 'patches.py'))['load_packs'])
    chosen = list(r['packs']) + [n for n in r.get('profile_packs') or [] if n not in r['packs']]
    proven = {n: model in packs[n].get('proven_on', []) for n in chosen}
    deferred = ['%s: %s' % (n, 'left out') for n in r['deferred']]
    out = dict(p, target=r['name'], packs=chosen, proven=proven, proven_model=False,
               composed=dict(support=r['support'], overlay=r.get('overlay'), base=r.get('base'),
                             deferred=r['deferred'], verdict=v),
               notes=[n for n in p.get('notes') or [] if not n.startswith(('no recorded OCLP profile', 'packs not proven'))] +
                     ['%s: %s' % (model, v['line'])] +
                     [n for n in r['notes'] if n not in deferred] +
                     ['without: %s' % m for m in v['missing']])
    if not out.get('board_id'):
        out['board_id'] = r['target'].get('board_id')
    out['model'] = out.get('model') or r['target'].get('model')      # its own OpenCore's SMBIOS names it
    if not out.get('gpu') and not out.get('gpu_name') and r['target'].get('gpu'):
        out['gpu_name'] = r['target']['gpu']                            # OCLP's stock GPUs of the model
    return out


def mac(a):
    """The profile a command works for: --profile FILE (hao detect), --model MODEL, or this Mac (install); with
    --profile NAME (an image profile) and no Mac, the model of that profile's target. A Mac without a reviewed target
    is composed (composed()); the result is kept in a.profile_data."""
    if getattr(a, 'profile_data', None) is not None:
        if (not a.profile_data.get('target') or getattr(a, 'opencore_folder', None)) and not image_profile(a):
            a.profile_data = composed(a, a.profile_data)
        return a.profile_data
    name = image_profile(a)
    if name:
        target = image_profiles()[name].get('target')
        model = target_data(target).get('model')
        try:
            p = DETECT.for_model(model)
        except DETECT.DetectError as x:
            raise Stopped('image profile %s: its target %s has no recorded profile' % (name, target), cause=str(x))
        p['target'] = target
        return p
    if getattr(a, 'profile', None):
        p = DETECT.load(a.profile)
    elif getattr(a, 'model', None):
        try:
            p = DETECT.for_model(a.model)
        except DETECT.DetectError:
            p = model_profile(a.model)
    else:
        p = None
    if p is None and getattr(a, 'opencore_folder', None):
        p = model_profile(None)         # its own OpenCore names the model (its SMBIOS)
    if p is not None:
        a.profile_data = p if p.get('target') and not getattr(a, 'opencore_folder', None) else composed(a, p)
        return a.profile_data
    raise Stopped('no Mac named', why='packs and the OpenCore configuration follow from the Mac',
                  options=['name it: --model MacBookPro9,2', 'or run `hao detect --out mac.json` on it and pass '
                           '--profile mac.json'])


def assembly(name, profile, golden=None, image=None):
    """(path, assembly) for --assembly NAME, else the one that builds image profile IMAGE (its patch_set), else the one
    for the profile's target (TARGET-GOLDEN, no dev recipes)."""
    if name:
        p = assembly_file(name)
        if not p.is_file():
            raise Stopped('no assembly %s' % name, options=['one of: ' + ', '.join(sorted(x.stem for x in
                                                                                         ASSEMBLIES.glob('*.json')))])
        a = composed_paths(json.loads(p.read_text()), p)
        if profile.get('target') and a.get('target') != profile['target']:
            raise Stopped('assembly %s builds for target %s, the Mac is %s' % (p.stem, a.get('target'),
                                                                               profile['target']))
        if image and a.get('patch_set') != image:
            raise Stopped('assembly %s builds set %s, not image profile %s' % (p.stem, a.get('patch_set'), image))
        return p, a
    found = []
    if image:
        for p in sorted(ASSEMBLIES.glob('*.json')):
            a = json.loads(p.read_text())
            if a.get('runner', 'golden') == 'golden' and a.get('patch_set') == image and \
                    (golden is None or a.get('golden_build') == golden):
                found.append((p, a))
        if len(found) != 1:
            raise Stopped('%s assemblies build image profile %s' % (len(found) or 'no', image),
                          options=['name one: --assembly NAME (pipeline/assemblies)'])
        return found[0]
    for p in sorted(ASSEMBLIES.glob('*.json')):
        a = json.loads(p.read_text())
        if a.get('runner', 'golden') == 'golden' and a.get('target') == profile.get('target') and \
                p.stem == '%s-%s' % (a['target'], golden or a['golden_build']):
            found.append((p, a))
    if len(found) != 1:
        raise Stopped('no single release assembly for %s' % profile['model'],
                      options=['name one: --assembly NAME (pipeline/assemblies)'])
    return found[0]


# The shared-cache rebuild is optional, all or nothing; rebuilt is the default (owner, 2026-11-30). The two forms of
# an image are two profiles (pipeline/profiles: "stock_cache" names the form with Apple's cache; patches.py
# stock_cache_problems keeps them equal but for the cache variants) and so two assemblies: the choice picks one.
SHARED_CACHE = ('rebuilt', 'stock')
CACHE_QUESTION = 'Which shared cache should macOS 27 use?'
CACHE_REBUILT = ('Rebuild the shared cache (recommended: faster apps; needs about %d GB more free space and extra '
                 'time)')
CACHE_STOCK = 'Use Apple\'s shared cache (smaller, quicker to install)'


def running_release():
    """The release.json of the hao that runs (release_of's order: the USB installer's, else the one beside hao), or
    None in a checkout."""
    stick = Path(os.environ['HAO_STICK']) if os.environ.get('HAO_STICK') else None
    for rel in ([stick / 'release.json'] if stick else []) + [TOP / 'tools' / 'hao' / 'release.json']:
        try:
            return json.loads(rel.read_text())
        except (OSError, ValueError):
            continue
    return None


def cache_options(path, asm, release=None):
    """{'rebuilt': (path, asm), 'stock': (path, asm)}: assembly ASM (at PATH) and its other form, with or without the
    shared-cache rebuild (its image profile's "stock_cache", or the profile that names it so), else {} (an image with
    one form, e.g. generic). With RELEASE, only a form the release carries ("profiles"), by the release's assembly."""
    profiles = image_profiles()
    name = asm.get('patch_set')
    stock = (profiles.get(name) or {}).get('stock_cache')
    other = stock or next((n for n, p in profiles.items() if p.get('stock_cache') == name), None)
    if other is None:
        return {}
    try:
        if release is not None:
            entry = (release.get('profiles') or {}).get(other)
            if entry is None:
                return {}
            found = assembly(entry['assembly'], {}, image=other)
        else:
            found = assembly(None, {}, golden=asm.get('golden_build'), image=other)
    except Stopped:
        return {}
    return {'rebuilt': (path, asm), 'stock': found} if stock else {'rebuilt': found, 'stock': (path, asm)}


def cache_choice(a, c, path, asm, release=None, ask=True):
    """(path, asm) of the shared cache chosen: --shared-cache, else the question (ASK; the first answer, rebuilt, is
    the default and is taken without asking when the output is JSON lines: the installer's own window runs
    build-image that way). Keeps the answer in a.shared_cache and the assembly in a.assembly, so a later resolve (and
    a --with-image drive's install launcher, which gets --assembly) builds the same."""
    options = cache_options(path, asm, release)
    choice = getattr(a, 'shared_cache', None)
    if not options:
        has = 'rebuilt' if asm.get('cache_rebuild_hook') else 'stock'
        if choice not in (None, has):
            raise Stopped('this image has only %s shared cache' % ('a rebuilt' if has == 'rebuilt' else 'Apple\'s'),
                          options=['leave out --shared-cache, or give --shared-cache %s' % has],
                          untouched='nothing was built')
        return path, asm
    import space as SPACE
    extra = round(SPACE.install_disk()['rebuild'])
    choices = [(CACHE_REBUILT % extra, 'rebuilt'), (CACHE_STOCK, 'stock')]
    if choice is None and ask and getattr(c, 'level', None) != 'json':
        from installer import choose
        choice = choose(c, 'shared-cache', CACHE_QUESTION, choices)
    elif choice is None:
        choice = 'rebuilt'
        c.event('answer', key='shared-cache', choice=1, label=choices[0][0], default=True)
    a.shared_cache = choice
    path, asm = options[choice]
    a.assembly = assembly_ref(path)
    if getattr(a, 'image_profile', None):
        a.image_profile = asm['patch_set']
    c.event('shared-cache', choice=choice, assembly=path.stem)
    return path, asm


def set_file(patches, name):
    """The set NAME: its image profile in PROFILES, else what patches.py set_path finds (a profile or a set file)."""
    p = PROFILES / (name + '.json')
    return p if p.is_file() else patches['set_path'](name)


def recipes_by_pack(asm, profile):
    """{pack: [recipe, ...]} of the assembly's set with the profile's packs, plus "(no pack)" for the rest."""
    patches = runpy.run_path(str(TOP / 'pipeline' / 'patches.py'))
    defs = patches['load_packs']()
    owner = {r: n for n, d in defs.items() for r in d.get('recipes', [])}
    rows = _quiet(lambda: list(patches['plan'](set_file(patches, asm['patch_set']),
                                               target_file(asm),
                                               '%s/%s' % (asm['golden_build'], asm['donor_build']),
                                               packs=profile['packs'])))
    out = {n: [] for n in profile['packs']}
    for stage, name, _ in rows:
        out.setdefault(owner.get(name, '(no pack)'), []).append(name)
    return out


# Commands that put macOS on a Mac (or the drive that will): they refuse an unknown or unproven Mac unless --unproven
GATED = ('install', 'create-installer', 'build-disk')


GENERIC = 'generic'     # the generic image's model pack / release profile (owner, v0.0.1: a software-graphics baseline)
GENERIC_NOTE = ('The generic image is an unsupported baseline for testing: it runs with software graphics on hardware '
                'hao does not know, and nothing about it is proven.')
GENERIC_LINE = 'This generic image is for virtual machines and non-Apple PCs, not for Mac hardware.'


def is_generic(profile):
    return GENERIC in (profile.get('packs') or []) or GENERIC in (profile.get('target'), profile.get('profile'))


def unproven(profile):
    """Why PROFILE is not a proven Mac (PROTOCOL S10): the generic image (always), an unknown GPU, a pack with no
    proof on this model, a model that is not proven. Empty when it is."""
    out = ['the generic image is an unsupported testing baseline'] if is_generic(profile) else []
    if is_generic(profile) and (profile.get('firmware_vendor') or '').startswith('Apple'):
        out.append('this is a Mac (Apple firmware): the generic image is for virtual machines and non-Apple PCs')
    out += ['unknown GPU %s%s: no rule picks its packs' % (d['device'], ' (%s)' % d['name'] if d.get('name') else '')
           for d in profile.get('unknown') or [] if d.get('role') == 'gpu']
    if generic_stand_in(profile):
        return out          # no Mac to prove packs or a model on: the baseline reason says it all
    packs = [n for n, ok in (profile.get('proven') or {}).items() if not ok]
    if packs:
        out.append('packs not proven on %s: %s' % (profile.get('model'), ', '.join(packs)))
    if not profile.get('proven_model') and not packs:
        out.append('%s is not a proven model' % profile.get('model'))
    return out


def proof_gate(a, c, profile, command):
    """Stop COMMAND (exit 5) on an unknown or unproven Mac unless --unproven; with it, warn and keep the reasons for
    the install record (a.unproven_reasons)."""
    reasons = unproven(profile) if command in GATED else []
    image = getattr(a, 'image_profile', None)
    if command in GATED and image and is_generic_target(profile.get('target')):
        # the generic image, chosen by name (--profile generic or its question), is for virtual machines and non-Apple
        # PCs (its VirtualSMC conflicts with a Mac's SMC): for a Mac (Apple firmware, or a Mac model named) it needs
        # --unproven. Otherwise the choice is the consent; the install record and the stick's launcher keep it.
        if (profile.get('firmware_vendor') or '').startswith('Apple') or getattr(a, 'model', None):
            if not getattr(a, 'unproven', False):
                raise Stopped('the generic image is for virtual machines and non-Apple PCs, not a Mac',
                              why=GENERIC_LINE, code=5, untouched='nothing was downloaded or written',
                              options=['choose your Mac model instead', 'or add --unproven to make it anyway (kept in '
                                       'the install record)'])
        reasons = ['the generic image (software graphics) for %s, not a proven Mac'
                   % ((None if generic_stand_in(profile) else profile.get('model')) or GENERIC_FOR)] + reasons
        a.unproven_reasons = reasons
        c.event('unproven', reasons=reasons, allowed=True, image_profile=image)
        c.warning('making the generic image (software graphics, a test baseline): %s' % '; '.join(reasons))
        return
    a.unproven_reasons = reasons
    if command in GATED and is_generic(profile):
        c.print(c.paint('warn', GENERIC_LINE), 'quiet')     # before any confirmation (patcher GEN1, pm)
    if not reasons:
        return
    c.event('unproven', reasons=reasons, allowed=bool(getattr(a, 'unproven', False)))
    if getattr(a, 'unproven', False):
        if is_generic(profile):
            c.print(c.paint('warn', GENERIC_NOTE), 'quiet')
        c.warning('installing on a Mac hao has not proven (--unproven, kept in the install record): %s'
                  % '; '.join(reasons))
        return
    if is_generic(profile):
        raise Stopped('the generic image needs --unproven', why=GENERIC_NOTE, code=5,
                      untouched='nothing was downloaded or written',
                      options=['to install it for testing, run the same command with --unproven: the install record '
                               'keeps it'])
    raise Stopped('%s is not a Mac hao has proven' % profile.get('model'), why='; '.join(reasons), code=5,
                  untouched='nothing was downloaded or written',
                  options=['use a proven Mac (hao detect shows what it finds)'] + (
                      ['or make the generic image (software graphics, a test baseline; for a Mac only with '
                       '--unproven): the same command with --profile %s --unproven' % a.generic_offer]
                      if getattr(a, 'generic_offer', None) else []) +
                          ['or, to try it anyway, run the same command with --unproven: the install record keeps it'])


def resolve(a, c, command):
    """Profile, assembly and recipes, shown on C; the common head of every builder command."""
    profile = mac(a)
    image = image_profile(a)
    if image == BLANK and command in GATED:
        raise Stopped('the blank image has no platform: it does not start a Mac or PC by itself', code=5,
                      why='blank is the OS layer every image shares; a Mac needs its OpenCore and drivers composed '
                          'onto it (docs/layout.md, Blank image)',
                      options=['name your Mac instead: --model MODEL, or --profile FILE from `hao detect` on it',
                               'a virtual machine or a PC without its own OpenCore: --profile generic',
                               'to make the blank image itself: hao build-image --profile blank'],
                      untouched='nothing was downloaded or written')
    target = image_profiles()[image].get('target') if image else None
    if image and is_generic_target(target):
        # the generic image is the same on every Mac: its target's packs (the OS layer), not what this Mac detects
        patches = runpy.run_path(str(TOP / 'pipeline' / 'patches.py'))
        profile = dict(profile, target=target,
                       packs=_quiet(patches['detect_packs'], str(TARGETS / (target + '.json'))))
    elif image and profile.get('target') != target:
        raise Stopped('image profile %s is for target %s, the Mac is %s' % (image, target, profile.get('target')))
    proof_gate(a, c, profile, command)
    path, asm = assembly(getattr(a, 'assembly', None), profile, image=image)
    asked = (command == 'build-image' and getattr(a, 'out', None) is None) or (
        command == 'create-installer' and getattr(a, 'build_on_drive', False) and not getattr(a, 'kit', None))
    if asked or getattr(a, 'shared_cache', None):
        # asked by the user's build-image (in a terminal, or the installer's own window) and create-installer
        # --with-image; the rest (build-image REPO, install from the drive's launcher) build what --assembly names,
        # unless --shared-cache says
        path, asm = cache_choice(a, c, path, asm, running_release(), ask=asked)
    groups = recipes_by_pack(asm, profile)
    proven = 'proven model %s' % c.ok if profile.get('proven_model') else (
        'a test baseline' if generic_stand_in(profile) else 'not proven on this model')
    c.banner('hao %s  macOS 27 %s for %s  (%s)' % (command, asm['golden_build'], shown_model(profile), proven),
             command=command, assembly=path.stem, model=profile['model'], packs=profile['packs'])
    if generic_stand_in(profile):       # its SMBIOS model, board and pack proofs name no machine the user has
        DETECT.show(c, dict(profile, notes=[n for n in profile.get('notes', []) if not n.startswith('packs not proven')]),
                    who=GENERIC_FOR)
    else:
        DETECT.show(c, profile)
    c.print('Recipes  %d in %d packs, set %s, donors %s' % (sum(len(v) for v in groups.values()), len(groups),
                                                            asm['patch_set'], c.paint('tahoe', 'Tahoe ' + asm['donor_build'])),
            'files')
    for pack, names in groups.items():
        c.print('  %s %s' % (c.paint('bold', '%-22s' % pack), ', '.join(names) or '-'), 'edits')
    if asm.get('cache_rebuild_hook'):
        c.print('The shared cache is built for this Mac during installation: its disk needs 55 GB free for it, and '
                'this step can take hours.')
    return profile, path, asm, groups


def gate(c, host, a, policy, minimum):
    """The disk checks; returns the accepted disk's description, or stops."""
    if not a.disk:
        raise Stopped('no disk named', options=['name the whole disk: /dev/diskN (diskutil list %s)' % policy])
    why = DISKS.refusal(host, a.disk, policy, minimum, sources=[s for s in getattr(a, 'sources', []) if s])
    if why:
        raise Stopped('/dev/%s may not be erased: %s' % (DISKS.normalize(a.disk), why),
                      why='hao erases only a disk it can tell is the one you mean',
                      untouched='nothing was written to any disk')
    info, _ = DISKS.describe(host, a.disk)
    a.disk_expect = dict(identity=DISKS.identity(host, a.disk), policy=policy, minimum=minimum,
                         sources=[s for s in getattr(a, 'sources', []) if s])
    c.event('disk', disk=DISKS.normalize(a.disk), policy=policy, size=info.get('TotalSize') or info.get('Size'))
    return info


def show_steps(c, command, groups):
    steps = STEPS[command]
    c.steps(len(steps))
    for title in steps:
        c.step(title, plan=True)
        if title == 'Prepare packs':
            for pack, names in groups.items():
                c.item('%s %d recipes' % (c.paint('bold', '%-22s' % pack), len(names)), 'steps', pack=pack,
                       recipes=names)
        elif title in DISK_DETAIL:
            c.item(DISK_DETAIL[title], 'files')


def golden_run_command(path, repo, overlay_system=None, store=None):
    """golden-run's command line: every build installs from the overlays; OVERLAY_SYSTEM is only checked to be the
    assembly's build, STORE is the edit-engine store."""
    cmd = [sys.executable, '-I', str(TOP / 'pipeline' / 'golden-run'), str(path), '--repo', str(repo)]
    if overlay_system:
        cmd += ['--overlay-system', str(overlay_system)]
    if store:
        cmd += ['--overlay-store', str(store)]
    return cmd


def use_assets(a, c, path):
    """--assets DIR: the clone's store/ is DIR (a link, made when the clone has none), and every row the build
    reads must be there with its pinned hash before anything runs."""
    folder = Path(a.assets).expanduser().resolve()
    if not folder.is_dir():
        raise Stopped('no assets folder at %s' % folder, untouched='nothing was built')
    store = TOP / 'store'
    if store.is_symlink() or store.exists():
        if store.resolve() != folder:
            raise Stopped('this checkout already has a store (%s), not %s' % (store.resolve(), folder),
                          why='a build reads its inputs from one place',
                          options=['use a fresh clone', 'or leave out --assets to build from the existing store'])
    else:
        store.symlink_to(folder)
        c.item('store  -> %s' % c.paint('dim', str(folder)), 'files')
    problems = ASSETS.check(path, folder, here=bool(getattr(a, 'here', False)))
    for p in problems:
        c.item(p, 'quiet', ev='asset.problem', problem=p)
    if problems:
        raise Stopped('%d inputs are missing or wrong in %s' % (len(problems), folder),
                      why='every input is pinned by hash; the build reads nothing else',
                      untouched='nothing was built')
    c.item('inputs  every row present, hashes checked', 'steps', ok=True)


def export_image(a, c, repo, run=subprocess.call):
    """--export FILE: the committed image as one raw disk image file (ssdimg export)."""
    out = Path(a.export).expanduser().resolve()
    cmd = [str(TOP / 'tools' / 'bin' / 'ssdimg'), '-C', str(repo), 'export', str(out)]
    c.event('command', argv=cmd)
    if run(cmd):
        raise Stopped('exporting the image to %s failed' % out, options=['the image is committed in %s' % repo])
    c.item('raw image  %s' % out, 'steps', ok=True)


ADMIN_PROMPT = 'Password to build the macOS 27 image: '


def elevated(c, host):
    """Whether this build runs its root steps through sudo -n: hao runs as the user (the release's `curl | sh` never
    runs it as root) and the command holds an admin.Authorization, as create-installer does. As root: no."""
    return host.euid() != 0 and getattr(c, 'authorization', None) is not None


def ask_admin(c, host):
    """The password, once, before the long work: admin.Authorization keeps it current until the command ends."""
    if not elevated(c, host):
        return
    c.item('Administrator access is needed to assemble the image. Enter your password once.', 'quiet', ev='admin.ask')
    c.authorization.authorize(ADMIN_PROMPT)


def build_image_here(a, c, host, path, groups, run=subprocess.call, profile=None, asm=None):
    """build-image --here: no builder VM. Stage the kit, assemble it on this Mac into a raw image file, keep the sealed
    cryptex images for the next build; the image file is the result (REPO is then the .img path). The Mac needs what
    the VM gives the assembly (root, SIP's filesystem protection off, AMFI relaxed): an Intel Mac booted from the hao
    installer or a hao image, as the North Star's "same assembler against a raw image"."""
    out = Path(a.out).expanduser().resolve()
    bundle = getattr(a, 'bundle', False) is True      # a flag (argparse store_true)
    if out.exists():
        raise Stopped('%s exists' % out, options=['name a new %s' % ('bundle folder' if bundle else 'image file')],
                      untouched='nothing was built')
    if bundle and not BUNDLE_NAME.match(out.name):
        raise Stopped('%s: a bundle folder\'s name has letters, digits and . _ , + - only' % out.name,
                      options=['name the bundle folder without spaces'], untouched='nothing was built')
    # the installer's Recovery (or any Mac with SIP and AMFI relaxed) makes the whole image; an everyday macOS leaves
    # FINISH to the target (pipeline/buildmac-split.json)
    admin = elevated(c, host)
    deferred = bundle and environment_refusal(host, elevated=admin) is not None
    why = environment_refusal(host, finish=deferred, elevated=admin)
    if why:
        raise Stopped('this Mac cannot assemble an image: %s' % why,
                      why='the build formats APFS and makes firmlinks, which macOS allows only with System Integrity '
                          'Protection and AMFI relaxed, as in the installer\'s Recovery or a hao image',
                      options=['run it as root on a Mac started from the hao installer or a hao image',
                               'or build in the builder VM on an Apple silicon Mac (without --here)'],
                      untouched='nothing was built')
    steps = STEPS['build-image-bundle'] if bundle else HERE_STEPS
    c.steps(len(steps))
    work = Path(getattr(a, 'work', None) or BUILDS / datetime.datetime.now().strftime('%Y%m%d-%H%M%S')).resolve()
    # root runs the scripts staged in WORK and reads this kit's store: no one else's to change (on the USB installer
    # only root runs, so there only the mode bits count)
    for where in (work, TOP / 'store'):
        why = SAFE.others_can_change(where, owners=not os.environ.get('HAO_STICK'))
        if why:
            from installer import private_folder_advice
            raise Stopped('the image was not built: %s' % why, options=private_folder_advice(why),
                          untouched='nothing was built')
    # the build's scripts call python3: this Python (the bundled CPython on a Mac without developer tools)
    os.environ['PATH'] = str(Path(sys.executable).parent) + os.pathsep + os.environ.get('PATH', '')
    record = work / 'record'
    golden = str(TOP / 'pipeline' / 'golden-run')
    c.step(steps[0])
    cmd = [sys.executable, '-I', golden, str(path), '--stage-kit', '--work', str(work / 'stage'), '--record', str(record)]
    c.event('command', argv=cmd)
    if run(cmd):
        raise Stopped('preparing the kit failed', options=['the record is in %s' % record], untouched='nothing was built')
    kit = work / 'stage' / 'share'
    local = work / 'local'
    # the assembly writes the whole image file (the assembly's size) next to the staged kit (golden-run checked that)
    disk = runpy.run_path(str(TOP / 'pipeline' / 'diskguard.py'))
    try:
        size = json.loads(Path(path).read_text())['size_bytes'] if Path(path).is_file() else 0   # staging read it
        disk['check'](size / 1e9, 'build-image', out.name, str(work if work.exists() else TOP),
                      out=lambda m: c.item(m, 'steps'))
    except disk['Refused'] as x:
        raise Stopped('not enough disk space to assemble the image: %s' % x,
                      options=['free space on this Mac, then build again'], untouched='nothing was assembled')
    c.step(steps[1])
    prefix = []
    if admin:       # the assembly is the root step: through sudo -n, on the password asked at the start (ask_admin)
        c.authorization.authorize(ADMIN_PROMPT)
        c.authorization.check()
        prefix = ['sudo', '-n']
    cmd = prefix + ['sh', str(kit / 'assembly-source' / 'golden-assemble.sh'), str(kit), str(local)] + (
           ['--finish', ','.join(FINISH)] if deferred else [])
    c.event('command', argv=cmd)
    rc = run(cmd)
    if rc:
        raise Stopped('assembling the image failed (exit %d)' % rc,
                      options=['the assembler\'s record and logs: %s' % (local / 'work')])
    if admin:       # the image and its folder back to the user, who bundles and moves it
        cmd = ['sudo', '-n', '/usr/sbin/chown', '%d:%d' % (os.getuid(), os.getgid()), str(local),
               str(local / 'target.img')]
        c.event('command', argv=cmd)
        if run(cmd):
            raise Stopped('the image could not be handed back to your account', options=[
                'it is at %s' % (local / 'target.img')])
    c.step(steps[2])
    if run([sys.executable, '-I', golden, '--collect-kit', str(record)]):
        c.warning('the sealed cryptex images were not kept for reuse; the next build makes them again')
    out.parent.mkdir(parents=True, exist_ok=True)
    if bundle:
        record = install_record(a, c, profile, path, asm, groups, None, kit) if profile and asm else None
        return bundle_image(a, c, local, out, run, FINISH if deferred else (), profile=profile, record=record,
                            asm=asm)
    if run(['mv', str(local / 'target.img'), str(out)]):
        raise Stopped('moving the image to %s failed' % out, options=['it is at %s' % (local / 'target.img')])
    c.done('image built: %s' % out, image=str(out), record=str(record))
    return 0


def bundle_image(a, c, local, out, run=subprocess.call, finish=FINISH, profile=None, record=None, asm=None):
    """The assembled LOCAL/target.img as the ssdimg bundle OUT (`ssdimg bundle --image --finish`: the one bundle format
    the USB drive, the SSD and the NetBoot server carry), with the one finish manifest (waydown.py, finish_manifest)
    whose "system" is what build.json's "finish" records, then the image file removed: the bundle holds every chunk of
    it. PROFILE (hao detect's; default: --model and the patch set asked) and RECORD (install_record) fill the manifest.
    Returns 0."""
    image, build = local / 'target.img', local / 'work' / 'build.json'
    try:
        left = json.loads(build.read_text()).get('finish')
    except (OSError, ValueError):
        left = None
    if profile is None:
        model, target = getattr(a, 'model', None), getattr(a, 'target_name', None)
        profile = dict(model=model if isinstance(model, str) else None,
                       target=target if isinstance(target, str) else None)
    manifest = local / 'finish.json'
    manifest.write_bytes(WD.encode(finish_manifest(profile, record, left)))
    cmd = [sys.executable, '-I', '-B', '-c', SSDIMG[0], SSDIMG[1], 'bundle', str(out), '--image', str(image),
           '--finish', str(manifest), '--name', out.name]
    if isinstance(profile.get('model'), str):
        cmd += ['--model', profile['model']]
    if asm and asm.get('golden_build'):
        cmd += ['--macos-build', asm['golden_build']]
    c.step(STEPS['build-image-bundle'][3])
    c.event('command', argv=cmd)
    if run(cmd):
        raise Stopped('making the image bundle failed', options=['the image is at %s' % image])
    if run(['rm', '-f', str(image)]):
        c.warning('the image file %s was not removed; the bundle holds it' % image)
    c.event('bundle.made', bundle=str(out), finish=list(finish))
    if deliver_netboot(a, c):
        # the one serve path: create-installer --netboot (install-netboot) serves this bundle folder unchanged
        cmd = [sys.executable, '-I', str(TOP / 'tools' / 'hao' / 'hao'), 'create-installer', '--netboot',
               '--bundle', str(out)]
        c.event('command', argv=cmd)
        rc = run(cmd)
        if rc:
            raise Stopped('serving the image over the network failed', options=[
                'the image bundle is kept: %s' % out, 'serve it again: hao create-installer --netboot --bundle %s' % out])
        c.done('image bundle made and served: %s' % out, bundle=str(out), finish=list(finish))
        return 0
    more = (['to install it over the network: hao create-installer --netboot --bundle %s' % out]
            if getattr(a, 'target_name', None) in NETBOOT_TARGETS else [])
    c.done('image bundle made: %s' % out, bundle=str(out), finish=list(finish), more=more)
    return 0


def deliver_netboot(a, c):
    """Whether to serve the bundle over NetBoot now: --deliver netboot|none answers ahead; otherwise asked, only for a
    patch set NetBoot delivers (MacBookPro9,2) and never inside the installer (it is the target itself)."""
    deliver = getattr(a, 'deliver', None)
    if getattr(a, 'target_name', None) not in NETBOOT_TARGETS or os.environ.get('HAO_STICK'):
        if deliver == 'netboot':
            raise Stopped('NetBoot delivery is for MacBookPro9,2 images built on another Mac',
                          options=['write a drive instead: hao create-installer --bundle FOLDER'])
        return False
    if deliver in ('netboot', 'none'):
        return deliver == 'netboot'
    if getattr(a, 'out_given', True):        # a developer build with REPO: never asks
        return False
    from installer import choose
    return choose(c, 'delivery', 'When the image is built, install it on the MacBook Pro over an Ethernet cable?', [
        ('Yes (recommended): this Mac then serves it; connect the cable and restart the MacBook Pro holding N', True),
        ('No: keep the image here', False)]) is True


# Patch sets build-image offers (pipeline/targets), and the ones NetBoot delivers (owner 2026-11-30: MacBookPro9,2 only)
PATCH_SETS = ('mbp92', 'generic')
NETBOOT_TARGETS = {'mbp92'}
HOME_IMAGES = Path.home() / 'hao-images'


def bundle_name(target, golden_build):
    """The bundle folder's name: the NetBoot server offers letters, digits and . _ , + - only."""
    return 'macOS27-%s-%s' % (golden_build, target)


def given_bundle_name(a):
    """build-image --name: the bundle folder's name the user chose (the hao app names each image it keeps, so one
    Mac can have several), checked against the NetBoot server's rule for a bundle's id before anything runs; None
    when not given."""
    name = getattr(a, 'image_name', None)
    if not isinstance(name, str):
        return None
    if not (BUNDLE_NAME.match(name) and name[0].isalnum() and len(name) <= 100):
        raise Stopped('--name %s: an image\'s name has letters, digits and . _ , + - only, starts with a letter or '
                      'digit and is at most 100 long' % name, code=2, options=['choose another name'],
                      untouched='nothing was built')
    return name


def external_volumes(host):
    """[(label, path)] of the mounted volumes on external disks (diskutil info: not Internal), for the destination."""
    out = []
    for path in sorted(Path('/Volumes').iterdir()) if Path('/Volumes').is_dir() else []:
        if path.is_symlink() or not os.path.ismount(path):
            continue
        r = host.run(['diskutil', 'info', '-plist', str(path)], check=False)
        try:
            info = plistlib.loads(r.stdout) if r.returncode == 0 else {}
        except Exception:
            info = {}
        if info and not info.get('Internal') and info.get('WritableVolume', True):
            out.append(('%s  (%s)' % (path.name, info.get('MediaName') or info.get('DeviceIdentifier') or 'external'),
                        path))
    return out


def ask_image(a, c, host, volumes=None):
    """build-image without REPO, the user's way: which patch set, then where the bundle goes. The answers (or --target,
    --to) become --model/--profile, REPO (the bundle folder), --here --bundle and the work folder, which goes on the
    destination's volume (a drive destination keeps the build off this Mac's SSD: create-installer --with-image)."""
    from installer import choose
    target = getattr(a, 'target', None)
    if target is None and not (getattr(a, 'model', None) or getattr(a, 'profile', None)):
        from installer import OTHER_LABEL, _answer
        target = choose(c, 'patch_set', 'Which patch set?', [
            ('MacBookPro9,2 (MacBook Pro 13-inch, Mid 2012)', 'mbp92'),
            ('generic (software graphics, for virtual machines and non-Apple PCs)', 'generic'),
            (OTHER_LABEL, 'other')])
        if target == 'other':
            a.model = _answer(c, 'Model Identifier (for example MacBookAir5,2): ')
            c.event('answer', key='model', model=a.model)
            target = None
    if target is not None:
        if target not in PATCH_SETS:
            raise Stopped('no patch set %s' % target, options=['one of: ' + ', '.join(PATCH_SETS)],
                          untouched='nothing was built')
        if is_generic_target(target):
            a.profile = generic_profiles()[0] if generic_profiles() else target
        else:
            a.model = target_data(target)['model']
    a.target_name = target
    to = getattr(a, 'to', None)
    if to is None:
        stick = os.environ.get('HAO_STICK')
        choices = [('this Mac\'s disk (%s)' % HOME_IMAGES, HOME_IMAGES)]
        choices += list(volumes if volumes is not None else external_volumes(host))
        if stick:
            choices.append(('the installer\'s own drive (%s)' % stick, Path(stick)))
        to = choose(c, 'destination', 'Where should the image go?', choices)
    a.to = Path(to).expanduser().resolve()
    return a


def inputs_from(a, c, fetch=None):
    """--inputs-from SOURCE: where the build's inputs come from. A folder is an assets folder (--assets); an http(s)
    URL is a server offering one with its assets.json (the build Mac's NetBoot server, for an installer booted over
    the network with nothing on a local drive): fetched first, every file checked, into hao-inputs on the
    destination's volume. Without it: --assets, a release download's own inputs (release_inputs), or this checkout's
    store."""
    source = getattr(a, 'inputs_from', None)
    if not isinstance(source, str):
        return
    if '://' not in source:
        a.assets = source
        return
    folder = Path(a.to) / 'hao-inputs'
    c.item('inputs  from %s into %s' % (source, folder), 'steps')
    try:
        n = (fetch or ASSETS.fetch)(source, folder)
    except (OSError, ValueError) as x:
        raise Stopped('the inputs could not be fetched from %s' % source, cause=str(x),
                      options=['check the connection to the server and run it again: files already fetched are kept'],
                      untouched='nothing was built')
    c.item('inputs  %d files, each sha256 checked' % n, 'steps', ok=True)
    a.assets = str(folder)


def build_image_user(a, c, host, run=subprocess.call, acquire=None, make_run=None):
    """build-image without REPO: ask (ask_image), then build here into DESTINATION/NAME as a bundle. Its inputs:
    --inputs-from or --assets, else a release download's own (release_inputs), else (a checkout) the checkout's
    store."""
    named = given_bundle_name(a)                  # a wrong name stops before the questions and the downloads
    ask_image(a, c, host)
    a.out_given = False
    # the recommended install (MacBookPro9,2): asked with the other questions, before the hours of work; once the
    # bundle is made, create-installer --netboot serves it for one install (bundle_image)
    a.deliver = 'netboot' if deliver_netboot(a, c) else getattr(a, 'deliver', None) or 'none'
    release_path, release = user_release(a)
    if not image_profile(a):
        mac(a)                  # a Mac without a reviewed target is composed here: it names its own assembly
    if release and not isinstance(getattr(a, 'assembly', None), str):
        import installer as INST
        a.assembly = INST.release_assembly(release, image_profile(a))     # as create-installer: the release's image
    profile, path, asm, groups = resolve(a, c, 'build-image')
    inputs_from(a, c)
    if isinstance(getattr(a, 'assets', None), str):
        use_assets(a, c, path)
    a.out = str(a.to / (named or bundle_name(a.target_name or asm['target'], asm['golden_build'])))
    a.here, a.bundle = True, True
    if not getattr(a, 'work', None) and a.to != HOME_IMAGES:
        a.work = str(a.to / ('hao-build-' + datetime.datetime.now().strftime('%Y%m%d-%H%M%S')))
    if not a.dry_run:
        ask_admin(c, host)
        getattr(host, 'keep_awake', lambda: None)()    # the downloads and rows before the assembly's own caffeinate
        # the build's work folder goes on the destination, and root runs its staged scripts: a drive that ignores
        # ownership is turned into one that keeps it, or the build stops (asked once, before the hours of work)
        offer_ownership(c, host, a.to)
    elif SAFE.volume_ignores_ownership(a.to):
        c.item('%s lets any user of this Mac change its files: hao will offer to turn on ownership for it'
               % SAFE.volume_ignores_ownership(a.to), 'steps')
    if release:
        release_inputs(a, c, release_path, release, acquire, make_run)
    if a.dry_run:
        show_steps(c, 'build-image-bundle', groups)
        c.done('dry run: nothing built; the bundle would be %s' % a.out)
        return 0
    a.to.mkdir(parents=True, exist_ok=True)
    return build_image_here(a, c, host, path, groups, run, profile=profile, asm=asm)


def user_release(a):
    """(path, release) the user's build-image takes its inputs from: a.release, the verified copy of the release.json
    beside hao (or --release) that hao's signed_build sets for a release download. (None, None) in a checkout (no
    release.json beside hao) and when --inputs-from or --assets names the inputs."""
    if isinstance(getattr(a, 'inputs_from', None), str) or isinstance(getattr(a, 'assets', None), str):
        return None, None
    release = getattr(a, 'release', None)
    if not isinstance(release, (str, Path)):
        return None, None
    path = Path(release)
    try:
        return path, json.loads(path.read_text())
    except (OSError, ValueError):
        return None, None


def release_inputs(a, c, release_path, release, acquire=None, run=None):
    """build-image from a release (no --inputs-from, no --assets): its inputs come as create-installer's do, by the
    same steps: the release's view for the chosen image (installer.profile_release), every file it pins downloaded
    and checked by size and sha256 (installer.download: tools/acquire), then the rows made on this Mac from Apple's
    downloads (installer.make_rows: pipeline/place, make-on-mac, place, each row checked by its sha256). Every row
    lands in this hao's store/, where the kit's staging (golden-run --stage-kit) reads and checks it again. A drive
    destination also holds the downloads and the userspace images (make-on-mac --userspace-on), off this Mac's disk."""
    import installer as INST
    away = a.to != HOME_IMAGES
    given = getattr(a, 'cache', None)
    cache = Path(given) if isinstance(given, (str, Path)) else (a.to / 'hao-downloads' if away else BUILDS.parent)
    release_path, release = INST.profile_release(a, release_path, release, cache)
    made = release.get('made_on_mac') or []
    c.item('inputs  release %s: %d downloads, %d of our files, %d made on this Mac' % (
        release.get('version') or release.get('release'), len(release.get('downloads') or []),
        len(release.get('assets') or []), len(made)), 'steps', ev='inputs.release', release=str(release_path),
        cache=str(cache), made_on_mac=len(made))
    if not a.dry_run:
        cache.mkdir(parents=True, exist_ok=True)
    INST.download(c, release_path, cache, acquire or runpy.run_path(str(INST.ACQUIRE)), a.dry_run,
                  label='Download', untouched='nothing was built')
    if a.dry_run:
        for row in made:
            c.item('make  %-34s %s' % (row['row'], row.get('producer') or 'from %s' % row.get('from_row')), 'files',
                   ev='inputs.make', row=row['row'])
        return
    userspace = Path(a.work) / 'userspace' if away and isinstance(getattr(a, 'work', None), str) else None
    if userspace:
        userspace.mkdir(parents=True, exist_ok=True)
    INST.make_rows(a, c, release_path, cache, userspace, run=run, untouched='nothing was built')
    c.item('inputs  every row downloaded, placed or made here, and checked by sha256', 'steps', ok=True)


def build_image(a, c, run=subprocess.call, host=None, acquire=None):
    """hao build-image, holding an admin.Authorization (create-installer's privilege model): started as the user, it
    asks the password once and runs its root step (the assembly) through sudo -n."""
    from admin import Authorization
    with Authorization() as authorization:
        c.authorization = authorization
        try:
            return _build_image(a, c, run, host, acquire)
        finally:
            del c.authorization


def _build_image(a, c, run=subprocess.call, host=None, acquire=None):
    if getattr(a, 'out', None) is None:
        return build_image_user(a, c, host or MAC.SystemHost(), run, acquire=acquire)
    profile, path, asm, groups = resolve(a, c, 'build-image')
    if getattr(a, 'assets', None):
        use_assets(a, c, path)
    if getattr(a, 'bundle', False) is True and not getattr(a, 'here', False):
        raise Stopped('--bundle builds on this Mac: it needs --here', options=['add --here'], untouched='nothing was built')
    if getattr(a, 'here', False):
        if a.dry_run:
            show_steps(c, 'build-image-bundle' if getattr(a, 'bundle', False) else 'build-image-here', groups)
            c.done('dry run: nothing built')
            return 0
        return build_image_here(a, c, host or MAC.SystemHost(), path, groups, run, profile=profile, asm=asm)
    patches = runpy.run_path(str(TOP / 'pipeline' / 'patches.py'))
    full = _quiet(patches['detect_packs'], str(target_file(asm)))
    if sorted(full) != sorted(profile['packs']):
        raise Stopped('golden-run builds every pack its target detects (%s), not %s' % (
            ', '.join(full), ', '.join(profile['packs'])), why='choosing packs per build is not wired into golden-run',
            options=['build the detected packs (drop --profile, or use --model)'])
    repo = Path(a.out).resolve()
    show_steps(c, 'build-image', groups)
    cmd = golden_run_command(path, repo, a.overlay_system, a.overlay_store)
    c.event('command', argv=cmd)
    c.print('runs  ' + ' '.join(cmd), 'files')
    if a.dry_run:
        c.done('dry run: nothing built')
        return 0
    if not getattr(a, 'allow_unresolved_swaps', False):
        open_swaps = runpy.run_path(str(TOP / 'pipeline' / 'swaps.py'))['unresolved']()
        for r in open_swaps:
            c.item('%s  %s  swapped %s, only on the laptop' % (r['path'], r['sha256'][:12], r['date']), 'quiet',
                   ev='swap.open', path=r['path'], sha256=r['sha256'])
        if open_swaps:
            raise Stopped('%d live-swapped fixes are in no recipe' % len(open_swaps),
                          why='an image built now would lose them at the next push',
                          options=['put each into a recipe or row, or mark it dropped, in pipeline/live-swaps.tsv',
                                   'build anyway: --allow-unresolved-swaps'], untouched='nothing was built')
    rc = run(cmd)
    if rc:
        raise Stopped('golden-run failed (exit %d)' % rc, why='the image was not committed',
                      options=['the build record is in store/runs/ (golden-run prints its folder)'])
    if getattr(a, 'export', None):
        export_image(a, c, repo, run)
    c.done('image committed to %s' % repo, repo=str(repo))
    return 0


def build_disk(a, c, host, run=subprocess.call):
    if getattr(a, 'disk', None):
        confirm_given_early(a, (DISKS.normalize(a.disk),))
    profile, path, asm, groups = resolve(a, c, 'build-disk')
    info = gate(c, host, a, 'external', asm['size_bytes'])
    show_steps(c, 'build-disk', groups)
    c.print('')
    c.print('disk  %s  everything on it will be erased' % DISKS.label(info))
    if a.dry_run:
        c.done('dry run: the disk passed every check; nothing was written')
        return 0
    if not c.confirm('Erase %s to build macOS 27 on it?' % DISKS.label(info), DISKS.normalize(a.disk), a.confirm,
                     then='erase it'):
        raise Stopped('not confirmed', untouched='nothing was written')
    work = assemble_onto(a, c, host, path, info, 'external', run)
    write_install_record(c, host, DISKS.normalize(a.disk),
                         install_record(a, c, profile, path, asm, groups, DISKS.normalize(a.disk), getattr(a, 'kit', None)))
    c.done('macOS 27 built on /dev/%s; start the Intel Mac from it (hold Option)' % DISKS.normalize(a.disk),
           work=str(work))
    return 0


STATEMENT = TOP / 'tools' / 'hao' / 'data' / 'security-statement.txt'   # releases' one statement (O-2), verbatim


def show_statement(c, shown=True):
    """Releases' reduced-security statement (owner O-2), shown before the user confirms an erase."""
    try:
        text = ' '.join(STATEMENT.read_text().split())
        if not text:
            raise OSError('empty')
    except OSError:
        raise Stopped('the reduced-security statement is missing (%s)' % STATEMENT, code=4,
                      why='hao shows it before anything is erased', untouched='nothing was written')
    c.event('statement', text=text)
    if shown:                         # else the caller shows it (the Plan card)
        c.print('', 'quiet')
        c.print(text, 'quiet')        # plain: amber means "will be erased" and nothing else
    return text


def check_trace(top):
    """The manifest check's trace: TOP/logs/manifest-check-TIME.txt (logs/ is outside the manifest), one line per file
    before it is read, and Python's fault handler writing a traceback there on SIGBUS/SIGSEGV (a page-in failure on
    the drive the check reads). None when the folder cannot be written; the check runs either way."""
    import faulthandler
    import time
    try:
        (top / 'logs').mkdir(exist_ok=True)
        f = open(top / 'logs' / ('manifest-check-%s.txt' % time.strftime('%Y%m%d-%H%M%S')), 'w')
    except OSError:
        return None
    faulthandler.enable(file=f, all_threads=True)
    return f


def new_file_owner(folder):
    """The owner a file made now in FOLDER reads as (a volume mounted without ownership reports uid 99 for it)."""
    import tempfile
    with tempfile.NamedTemporaryFile(dir=folder, prefix='.hao-owner-') as f:
        return os.fstat(f.fileno()).st_uid


def mount_point(path):
    """The mount point of the volume PATH (an existing folder) is on."""
    p = Path(os.path.abspath(path))
    while not os.path.ismount(p) and p != p.parent:
        p = p.parent
    return str(p)


def kit_ownership(c, host, place, owner=None, euid=os.geteuid):
    """Make files the install creates under PLACE (its work folder, or the nearest folder of it that exists) read as
    owned by this user. A Recovery mounts the USB installer's HAO "noowners", so every file there reads as owned by an
    unknown user (99), and the install's own checks of its private copies (made under its work folder, as root) refuse
    them after the shared cache is built (~3 h in). Decided by what a new file there reads as, not by `diskutil info`
    (given a folder rather than a mount point it answers only {Error: Could not find disk}). When the owner is wrong:
    `diskutil enableOwnership` on PLACE's volume, then the same test again; still wrong stops the install before
    anything is erased, and so does a test that cannot run. Returns True when ownership was turned on, False when it was already right."""
    place = Path(place).resolve()               # as assembly resolves it: a link to another volume is followed
    while not place.is_dir() and place != place.parent:
        place = place.parent
    owner = owner or new_file_owner
    want = euid()
    try:
        got = owner(place)
    except OSError as x:
        c.event('kit.ownership.error', path=str(place), error=str(x))
        raise Stopped('the USB drive could not save a test file',
                      why='the installation keeps its working files on the USB installer',
                      options=['Make the USB installer again, then retry.'],
                      untouched='nothing was written to any disk') from None
    if got == want:
        return False
    mount = mount_point(place)
    r = host.run(['diskutil', 'enableOwnership', mount], check=False)
    try:
        after = owner(place)
    except OSError:
        after = None
    ok = after == want
    c.event('kit.ownership', mount=mount, before=got, after=after, enabled=ok, rc=r.returncode)
    if not ok:
        raise Stopped('the USB drive cannot keep the file permissions needed for installation',
                      options=['Make the USB installer again, then retry.'], untouched='nothing was erased')
    c.item('ownership on for %s (the install checks who owns its working copies)' % mount, 'files', ok=True)
    return True


OWNERSHIP_QUESTION = ('This drive lets any user of this Mac change its files. hao can turn on ownership for it '
                      '(other files keep working). Turn it on? [Y/n] ')


def offer_ownership(c, host, place, run=subprocess.run, ignores=None):
    """A drive the user chose for the build (--to) that ignores ownership: any user of this Mac could change the
    scripts hao later runs as root there (safety.volume_ignores_ownership). Asked once; yes turns ownership on with the
    password the command already holds (sudo -n) and takes write access to the drive's top folder from other users
    (its own files keep their permissions); no stops with the plain advice. Returns True when it turned ownership on."""
    ignores = ignores or SAFE.volume_ignores_ownership
    mount = ignores(place)
    if not mount:
        return False
    from installer import _answer, private_folder_advice
    c.event('question', key='ownership', question=OWNERSHIP_QUESTION.strip(), mount=mount)
    answer = _answer(c, OWNERSHIP_QUESTION).strip().lower()
    c.event('answer', key='ownership', answer=answer)
    why = '%s lets any user of this Mac change its files' % mount
    if answer not in ('', 'y', 'yes'):
        raise Stopped('the image was not built: %s' % why, options=private_folder_advice(why),
                      untouched='nothing was built')
    prefix = []
    if host.euid() != 0:
        c.authorization.authorize(ADMIN_PROMPT)
        c.authorization.check()
        prefix = ['sudo', '-n']
    r = run(prefix + ['/usr/sbin/diskutil', 'enableOwnership', mount], capture_output=True, text=True)
    if r.returncode == 0 and os.stat(mount).st_mode & 0o022:
        r = run(prefix + ['/bin/chmod', 'go-w', mount], capture_output=True, text=True)
    c.event('ownership.enabled', mount=mount, rc=r.returncode)
    if r.returncode != 0 or ignores(place):
        raise Stopped('ownership could not be turned on for %s' % mount, options=private_folder_advice(why),
                      untouched='nothing was built')
    c.item('ownership turned on for %s' % mount, 'steps', ok=True)
    return True


def check_drive(a, c):
    """Before the install erases anything: the USB installer the kit is on must match the manifest create-installer
    wrote (owner O-1: custody plus an integrity check). A kit not on a USB installer (build-disk, --kit elsewhere) has
    none to check."""
    import stick as STICK
    kit = Path(a.kit).resolve()
    if os.environ.get('HAO_STICK'):             # run by the USB installer's launcher: the check is not optional
        top = Path(os.environ['HAO_STICK']).resolve()
        if kit != top / 'kit':                  # only the kit the manifest covers
            raise Stopped('the installation files %s are not on the USB installer %s' % (kit, top), code=4,
                          untouched='nothing was erased')
    else:
        top = kit.parent
        if not any(os.path.lexists(top / n) for n in ('stick.json', STICK.MANIFEST)):
            return None                         # a kit that is not on a USB installer (build-disk, a developer's --kit)
    keep_awake()
    total = _manifest_bytes(top / STICK.MANIFEST)
    done = [0]
    trace = check_trace(top)
    with c.task('Checking the USB installer', total=total or None, unit='bytes') as t:
        def seen(rel, size):
            done[0] += size
            t.update(done=done[0])
        def start(rel, size):
            if trace:
                trace.write('%d %s\n' % (size, rel))
                trace.flush()
        try:
            problems = STICK.check_manifest(top, on_file=seen, on_start=start)
        finally:
            if trace:
                import faulthandler
                faulthandler.disable()
                trace.write('end\n')
                trace.close()
    c.event('drive.check', problems=len(problems), files=None)
    if problems:
        path, what = problems[0]
        c.event('drive.check.failure', path=path, problem=what, count=len(problems))
        raise Stopped('the USB installer has changed or is damaged',
                      why='It cannot be used safely to install macOS.', code=4, untouched='nothing was erased',
                      options=['Make the USB installer again, then retry.'])
    return True


def keep_awake():
    """The check reads the whole drive (minutes): keep the Mac awake while this process runs, where caffeinate exists."""
    import shutil
    if shutil.which('caffeinate'):
        subprocess.Popen(['caffeinate', '-dimsu', '-w', str(os.getpid())], stdout=subprocess.DEVNULL,
                         stderr=subprocess.DEVNULL)


def _manifest_bytes(path):
    """The bytes the check reads (each hard-linked file once), for its progress bar."""
    try:
        m = json.loads(Path(path).read_text())
        return int(m.get('bytes') or sum(int(f.get('size') or 0) for f in m.get('files', {}).values()))
    except Exception:                       # only the progress bar's total: the check itself judges the manifest
        return None


def create_installer(a, c, host):
    """The USB stick: asks its questions and runs its steps in installer.py (the user's one command)."""
    import installer
    return installer.create_installer(a, c, host)


def confirm_given_early(a, words):
    """--confirm, given ahead, checked before anything runs: a wrong word is refused at once, not after the drive check
    and the plan (owner 12-03: a script waited three minutes to be told its word was wrong). WORDS: the answers the
    command's question can take."""
    given = getattr(a, 'confirm', None)
    if given is not None and given not in words:
        raise Stopped('--confirm %s is not an answer this command takes' % given, code=2,
                      options=['give --confirm %s' % ' or --confirm '.join(words)], untouched='nothing was written')


def install(a, c, host, run=subprocess.call):
    confirm_given_early(a, ('ERASE', 'RESUME'))     # ERASE, or RESUME to continue a failed install (--resume)
    if getattr(a, 'kit', None) and not a.dry_run:
        check_drive(a, c)                       # first: before any planning code from the drive runs (owner O-1)
    if not getattr(a, 'profile', None) and not getattr(a, 'model', None):
        # this Mac, as it is: a model without a reviewed target is composed (resolve -> mac), and refused there when
        # its CPU cannot run hao or it differs from the Mac the installer was made for
        profile = DETECT.profile(DETECT.facts(host))
        profile['target'], _ = DETECT.target_for_model(profile['model'])
        given = assembly_file(a.assembly) if isinstance(getattr(a, 'assembly', None), str) else None
        if given and given.is_file() and json.loads(given.read_text()).get('target_file'):
            profile['target'] = None    # the installer was made for a composed target: this Mac is checked against it
        a.profile_data = profile
    profile, path, asm, groups = resolve(a, c, 'install')
    if getattr(a, 'kit', None) and not getattr(a, 'sources', None):
        a.sources = [str(Path(a.kit).resolve())]       # never the disk the kit (the stick) is on
    if getattr(a, 'from_bundle', None):                # the way down only: an image built before (or elsewhere)
        if a.dry_run:
            WD.check_image(c, Path(a.from_bundle), profile)
            c.done('dry run: the image passed every check; nothing was written')
            return 0
        return WD.install_bundle(a, c, host, Path(a.from_bundle).resolve(), profile, sources=a.sources or ())
    if getattr(a, 'build_on_drive', False):
        return build_on_drive(a, c, host, profile, path, asm, groups, run)
    if not a.disk:
        import installer
        a.disk = installer.ask_internal_disk(a, c, host, asm['size_bytes'], getattr(a, 'sources', []))
    info = gate(c, host, a, 'internal', asm['size_bytes'])
    prior = resumed_work(a)
    if prior:
        step = failed_step(prior)
        if step not in RESUMABLE:
            raise Stopped('the install in %s cannot be continued: it stopped at %s' % (
                              a.resume, '"%s"' % step_title(step) if step else 'no step'),
                          why='only some steps can run again over what a stopped install left',
                          options=['run it without --resume: it starts from an empty disk'], untouched='nothing was written')
        c.print('Disk   %s  continues the install in %s at "%s"' % (DISKS.label(info), a.resume, step_title(step)))
    else:
        c.print('Disk   %s  will be erased' % DISKS.label(info))
    show_steps(c, 'install', groups)
    if a.dry_run:
        c.done('dry run: the disk passed every check; nothing was written')
        return 0
    if not getattr(a, 'kit', None):
        raise Stopped('no kit named', why='install assembles the kit the USB installer carries',
                      options=['name it: hao install /dev/diskN --kit /Volumes/HAO/kit'], untouched='nothing was written')
    show_statement(c)
    question, word = (('Continue the install on %s? The steps it completed are kept.' % DISKS.label(info), 'RESUME')
                      if prior else
                      ('Install macOS 27 on %s? Everything on it will be erased.' % DISKS.label(info), 'ERASE'))
    if not c.confirm(question, word, a.confirm, then='erase it' if word == 'ERASE' else 'continue'):
        raise Stopped('not confirmed', untouched='nothing was written')
    if not getattr(a, 'local', None) and not getattr(a, 'work', None):
        a.work = str(Path(a.kit).resolve().parent / ('hao-install-' + datetime.datetime.now().strftime('%Y%m%d-%H%M%S')))
    kit_ownership(c, host, assembly_local(a))
    work = assemble_onto(a, c, host, path, info, 'internal', run)
    disk = DISKS.normalize(a.disk)
    m = finish_manifest(profile, install_record(a, c, profile, path, asm, groups, disk, a.kit))
    blessed = WD.finish(c, host, disk, m)
    c.event('install.work', work=str(work))
    # no automatic restart when the start-up disk was not set: the Mac could start something else
    return WD.end(c, host, disk, blessed, m, getattr(a, 'no_restart', False))


DRIVE_STEPS = ('Build macOS 27 on this drive', 'Package it for installing', 'Install it on a disk')
SSDIMG = ('import sys; sys.path.insert(0, sys.argv[1]); from ssdimg.cli import main; main(sys.argv[2:])',
          str(TOP / 'installer' / 'ssd'))      # ssdimg in this Python (the kit's 3.12 in the Recovery: no tools/bin/ssdimg)


def build_on_drive(a, c, host, profile, path, asm, groups, run=subprocess.call):
    """hao install --build-on-drive, the single-laptop way in (INSTALL-PATH-BETA way 1), from the installer's
    Recovery started from an external SSD create-installer wrote with --build-on-drive:

      1. the assembly, as for every install (assemble_onto: golden-assemble.sh, golden-image.py), into the raw image
         LOCAL/target.img (golden-image.py's ImageTarget) on the drive itself; the shared cache is rebuilt and checked
         inside it (golden-gate-shared-cache-install), nothing on the Mac's own disks is touched
      2. the image packaged as a bundle (ssdimg bundle --image, streamfile.py's one format) with the finish manifest
         (waydown.py) inside, the bundle checked chunk by chunk, then the image file removed
      3. the way down (waydown.install_bundle): the user picks the disk and confirms, ssdinstall writes and verifies
         it, the one finish, restart.

    The bundle stays on the drive (WORK/bundle): hao install --from-bundle WORK/bundle writes it again without
    building, and a build Mac's NetBoot server or another Mac's Reinstall macOS can serve it."""
    if not getattr(a, 'kit', None):
        raise Stopped('no kit named', why='the build uses the kit on the drive',
                      options=['name it: hao install --build-on-drive --kit /Volumes/HAO/kit'],
                      untouched='nothing was written')
    tool = WD.find_tool()
    if not tool:                    # before hours of building: the last step needs it
        raise Stopped('this installer has no disk writer', why='macOS 27 is written to the disk by ssdinstall, which '
                      'this drive does not carry', untouched='nothing was written',
                      options=['make the drive again with create-installer --with-image'])
    kit = Path(a.kit).resolve()
    if not getattr(a, 'local', None) and not getattr(a, 'work', None):
        a.work = str(kit.parent / ('hao-install-' + datetime.datetime.now().strftime('%Y%m%d-%H%M%S')))
    import shutil
    import space as SPACE
    room = SPACE.build_drive(image_bytes=asm['size_bytes'], rebuild=bool(asm.get('cache_rebuild_hook')))
    free = shutil.disk_usage(kit.parent).free / SPACE.GB
    c.event('space.check', on_drive_gb=round(room['on_drive'], 1), free_gb=round(free, 1))
    if free < room['on_drive'] and not resumed_work(a):
        raise Stopped('this drive has %.0f GB free; building macOS 27 on it needs %.0f GB' % (free, room['on_drive']),
                      code=3, untouched='nothing was written',
                      options=['make the installer on an SSD of at least %d GB with create-installer --with-image'
                               % room['minimum']])
    steps = DRIVE_STEPS
    c.steps(len(steps))
    if a.dry_run:
        for title in steps:
            c.step(title, plan=True)
        c.done('dry run: nothing was written')
        return 0
    bundle = build_bundle(a, c, host, profile, path, asm, groups, run, steps)
    c.step(steps[2])
    return WD.install_bundle(a, c, host, bundle, profile, sources=[kit], tool=tool)


def build_bundle(a, c, host, profile, path, asm, groups, run=subprocess.call, steps=DRIVE_STEPS):
    """The image as a bundle, built where a.kit and a.work are (the installer's own drive, or any folder a build
    names): the assembly into golden-image.py's ImageTarget (WORK/local/target.img; the shared cache rebuilt and
    checked inside it), then `ssdimg bundle --image` with the finish manifest, `ssdimg bundle-check`, the image file
    removed. Needs what every assembly needs (root, SIP's filesystem protection off, AMFI relaxed). Returns the bundle
    (WORK/bundle). hao build-image calls this to build inside the installer onto the installer's own drive."""
    c.step(steps[0])
    kit_ownership(c, host, assembly_local(a))
    work = assemble_onto(a, c, host, path, None, 'image', run)
    image = assembly_local(a) / 'target.img'
    c.step(steps[1])
    bundle = work / 'bundle'
    finish = work / 'finish.json'
    try:
        left = json.loads((assembly_local(a) / 'work' / 'build.json').read_text()).get('finish')
    except (OSError, ValueError):
        left = None
    m = finish_manifest(profile, install_record(a, c, profile, path, asm, groups, None, a.kit), left)
    finish.write_bytes(WD.encode(m))
    cmd = [sys.executable, '-I', '-B', '-c', SSDIMG[0], SSDIMG[1], 'bundle', str(bundle), '--image', str(image),
           '--finish', str(finish), '--name', 'macOS 27 %s for %s' % (asm['golden_build'], shown_model(profile)),
           '--model', profile['model'], '--macos-build', asm['golden_build']]
    c.event('command', argv=cmd)
    with c.task('Packaging macOS 27 for installing', 'quiet'):
        if run(cmd):
            raise Stopped('packaging macOS 27 failed', why='Nothing on this Mac\'s disks was changed.',
                          options=['Start the installer again.'], untouched='nothing was written to any disk')
    check = [sys.executable, '-I', '-B', '-c', SSDIMG[0], SSDIMG[1], 'bundle-check', str(bundle)]
    c.event('command', argv=check)
    with c.task('Checking the package', 'quiet'):
        if run(check):
            raise Stopped('the packaged macOS 27 did not check', why='the drive may be failing',
                          options=['Start the installer again; if it fails again, use another SSD.'],
                          untouched='nothing was written to any disk')
    image.unlink()
    c.event('bundle', path=str(bundle), image_removed=str(image))
    return bundle


def _sha256(path):
    import hashlib
    h = hashlib.sha256()
    with open(path, 'rb') as f:
        for block in iter(lambda: f.read(1 << 20), b''):
            h.update(block)
    return h.hexdigest()


def release_of():
    """(release, hao_patcher commit, hao_runtime commit) of the hao that runs: the USB installer's release.json
    ($HAO_STICK), else release.json beside hao, else the checkout's commit as "dev COMMIT"."""
    stick = Path(os.environ['HAO_STICK']) if os.environ.get('HAO_STICK') else None
    for rel in ([stick / 'release.json'] if stick else []) + [TOP / 'tools' / 'hao' / 'release.json']:
        try:
            r = json.loads(rel.read_text())
            return r.get('version') or r.get('release'), r.get('hao_patcher'), r.get('hao_runtime')
        except (OSError, ValueError):
            continue
    try:                                            # a development USB installer: the commit create-installer recorded
        commit = json.loads((stick / 'stick.json').read_text()).get('hao_commit') if stick else None
        if commit:
            return 'dev %s' % commit[:8], commit, None
    except (OSError, ValueError):
        pass
    try:
        commit = subprocess.run(['git', '-c', 'safe.directory=%s' % TOP, '-C', str(TOP), 'rev-parse', 'HEAD'],
                                capture_output=True, text=True).stdout.strip()   # a user's checkout, under sudo
    except OSError:
        commit = ''
    return ('dev %s' % commit[:8]) if commit else None, commit or None, None


def install_record(a, c, profile, path, asm, groups, disk, kit=None, now=None):
    """The install record (schema 1) hao status, hao verify and hao update read: what was installed, from what."""
    release, patcher, runtime = release_of()
    recipes = {}
    try:   # each recipe's identity: the digest of what it installs (pipeline/patches.py recipe_digest)
        digest = runpy.run_path(str(TOP / 'pipeline' / 'patches.py'))['recipe_digest']
    except (OSError, SyntaxError, KeyError):
        digest = None
    for names in groups.values():
        for name in names:
            try:
                recipes[name] = digest(name) if digest else None
            except (OSError, ValueError):
                recipes[name] = None
    kit_json = Path(kit) / 'kit.json' if kit else None
    return dict(schema=1, date=(now or datetime.datetime.now().astimezone()).isoformat(timespec='seconds'),
                release=release, hao_patcher=patcher, hao_runtime=runtime, assembly=path.stem,
                patch_set=asm.get('patch_set'), golden_build=asm.get('golden_build'), donor_build=asm.get('donor_build'),
                model=profile.get('model'), board_id=profile.get('board_id'), packs=list(profile.get('packs') or []),
                recipes=recipes, recipes_by_pack={k: list(v) for k, v in groups.items()},
                kit=dict(kit_json_sha256=_sha256(kit_json)) if kit_json and kit_json.is_file() else None,
                disk=disk, command='install' if getattr(a, 'kit', None) else 'build-disk',
                manifests=str(MANIFESTS), unproven=list(getattr(a, 'unproven_reasons', None) or []))


def start_up(c, host, profile, disk):
    """Make DISK the one the machine starts (the finish's startup step, waydown.finish): bless OpenCore's Bootstrap on a
    Mac; on a VM or PC (the generic image) the firmware starts EFI/BOOT/BOOTx64.efi by itself. True when set."""
    return WD.finish(c, host, disk, finish_manifest(profile, None))


def finish_manifest(profile, record, build_finish=None):
    """The finish manifest (waydown.py) of an image made for PROFILE: the one finish, for the direct install and for a
    bundle alike. BUILD_FINISH: golden-image.py build.json's "finish" (what a build left to the target)."""
    return WD.manifest(profile, record, firmware=is_generic_target(profile.get('target')),
                       system=WD.system_of(build_finish))
