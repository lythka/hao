"""hao create-installer: the one command a user runs to make the USB installer (`./hao create-installer`; it asks for
administrator access to erase the USB drive and prepare startup).

It asks only what it must, one question at a time, with numbered choices, then runs without further questions:

  1. which Mac the installer is for: a proven model (the first is the default), this Mac (hao detect, offered on an
     Intel Mac), a profile file `hao detect --out` wrote on that Mac, or, when the release carries it, the generic
     image (software graphics, a test baseline for other Intel Macs). This Mac, when it is not a model the release
     can install on, is offered the generic image in a second question (stopping is the default); the generic image
     is only ever made when chosen, there or with --profile generic
  2. which disk is the USB stick: the external, physical whole disks diskutil lists, never an internal disk, the disk
     of the running system or a disk image; a stick that is too small, or that holds this hao folder or its downloads,
     is shown with the reason and cannot be chosen
  3. the confirmation: the disk's name typed, after saying that everything on it will be erased

--model, --profile, the disk argument and --confirm answer them ahead (scripts and tests). Then: Download (the files
release.json pins, beside `hao`, through tools/acquire, each checked by size and sha256), Prepare packs, Write the USB
stick (stick.py: OpenCore and the Recovery on a FAT32 partition, hao and the kit on a Mac OS Extended one).
--dry-run asks the questions and shows the plan; it downloads and writes nothing.

Until the kit is made from the downloads on the user's Mac (workflow plan steps 12/13), the kit is staged from the
checkout's store (golden-run --stage-kit) or named with --kit; the Recovery is the donor build's stock Tahoe
BaseSystem (row `tahoe_basesystem`), or --basesystem FILE. --image FILE (development) writes a raw stick image instead of a
disk: no disk question or confirmation; preparing startup still needs administrator access; QEMU or `dd` take it from there.
"""
import datetime
import json
import os
from pathlib import Path
import plistlib
import runpy
import subprocess
import sys
import contextlib
import tempfile

from console import Stopped, human_size
import builder as BUILD
import compose as COMPOSE
import detect as DETECT
import disks as DISKS
import doctor as DOCTOR
import frontdoor as FD
import livepatch as LP
import shutil
import space as SPACE
import stick as STICK

TOP = Path(__file__).resolve().parents[3]
ACQUIRE = TOP / 'tools' / 'acquire' / 'acquire'
STICK_GB = 64                      # what the README asks for: a stick sold as 64 GB
MINIMUM_BYTES = 60 * 10 ** 9       # sticks sold as 64 GB hold 60 to 64 * 10^9 bytes
DOCTOR_CHECKS = DOCTOR.checks    # hao doctor's survey; tests put a fake here
STEPS = ('Download', 'Prepare', 'Build')


def launcher():
    """hao-VERSION/hao, which the bootstrap leaves in the release folder, as the user types it (~/...), or None."""
    path = TOP.parent / 'hao'
    if not path.is_file():
        return None
    home = str(Path.home())
    return '~' + str(path)[len(home):] if str(path).startswith(home + '/') else str(path)


def report_option(env=None, where=None):
    """How to save a report, in the words of where hao runs. The stick's launchers export HAO_STICK (the HAO volume):
    there the report command is the stick's own; in the Recovery's installer window (HAO_INSTALLER_SESSION) there is no
    other Terminal to type it in: the window offers it. On the installed Mac `hao report` is on PATH; on the build Mac
    hao runs through the install command, so the report is that command again with `sh -s -- report`."""
    env = os.environ if env is None else env
    if env.get('HAO_INSTALLER_SESSION'):
        return ('save a report for developers: choose R when this window asks (it writes the file into the USB '
                'installer\'s reports folder; attach it to a GitHub issue)')
    if env.get('HAO_STICK'):
        return ('save a report for developers: %s/report (it writes the file into the USB installer\'s reports folder; '
                'attach it to a GitHub issue)' % env['HAO_STICK'])
    if (where or FD.where(env)) == 'installed':
        return 'report it: hao report writes a file to attach to a GitHub issue (no names, serials or addresses)'
    shown = launcher()
    if shown:
        return ('report it: %s report writes a file to attach to a GitHub issue (no names, serials or addresses)'
                % shown)
    return ('report it: run the install command again with "sh -s -- report" in place of "sh" at its end; it '
            'writes a file to attach to a GitHub issue (no names, serials or addresses)')


REPORT = report_option()


# -- questions

def _answer(c, prompt):
    try:
        return c.ask(prompt).strip()
    except EOFError:
        raise Stopped('hao needs an answer and got none',
                      why='it was started without a keyboard to answer its questions',
                      options=['Start the installer again with a keyboard connected.'],
                      untouched='nothing was downloaded or written') from None


def choose(c, key, question, choices, default=1, hint=None):
    """Ask QUESTION with CHOICES ([(label, value)], numbered from 1; a None value is listed, dimmed, but cannot be
    chosen) and return the chosen value. The default is marked (›) and taken by an empty answer; HINT is a dim line
    under the list. Anything else not on the list asks again. One layout on every terminal (no boxes)."""
    import safety as SAFE
    numbered = [(label, value) for label, value in choices if value is not None]
    c.event('question', key=key, question=question, choices=[label for label, _ in choices])
    c.close() if hasattr(c, 'close') else None
    c.print('', 'quiet')
    c.print('  ' + c.paint('bold', question), 'quiet')
    n = 0
    for label, value in choices:
        label = SAFE.text(label)             # disk and volume names come from the disks: shown as text
        if value is None:
            c.print(c.paint('dim', '    %s  %s' % ('–' if c.utf else '-', label)), 'quiet')
        else:
            n += 1
            mine = n == default
            c.print('  %s %s  %s' % (c.paint('hao', '›' if c.utf else '>') if mine else ' ', c.paint('hao', str(n)),
                                     c.paint('bold', label) if mine else label), 'quiet')
    if hint:
        c.print(c.paint('dim', '       ' + hint), 'quiet')
    span = '1' if len(numbered) == 1 else '1%s%d' % ('–' if c.utf else '-', len(numbered))
    prompt = '  Choose %s%s: ' % (span, ' [%d]' % default if default else '')
    for _ in range(3):
        text = _answer(c, prompt)
        if not text and default:
            text = str(default)
        if text.isdigit() and 1 <= int(text) <= len(numbered):
            label, value = numbered[int(text) - 1]
            c.event('answer', key=key, choice=int(text), label=label)
            return value
        c.print('  Type 1.' if len(numbered) == 1 else '  Type a number from 1 to %d.' % len(numbered), 'quiet')
    raise Stopped('no choice made', untouched='nothing was downloaded or written',
                  options=['run it again and type one of the numbers shown'])


def proven_models(release):
    """The models a release is proven on (release.json "proven_models"), else those of this checkout's targets whose
    packs are all proven on them."""
    if release and release.get('proven_models'):
        return list(release['proven_models'])
    out = []
    for p in sorted(DETECT.TARGETS.glob('*.json')):
        model = json.loads(p.read_text()).get('model')
        try:
            if model and DETECT.for_model(model)['proven_model']:
                out.append(model)
        except DETECT.DetectError:
            continue
    return out


GENERIC_LABEL = 'the generic image: software graphics, no GPU acceleration; a test baseline'
OTHER_LABEL = ('Another Intel Mac, by its Model Identifier (composed from OCLP\'s model data: not proven, try it and '
               'report)')


def ask_mac(a, c, host, release):
    """Fill a.model, a.profile or a.profile_data from the first question, unless a flag answered it. a.profile may be
    an image profile name (the generic image)."""
    generic = BUILD.generic_profiles(release)
    a.generic_offer = generic[0] if generic else None
    if getattr(a, 'model', None) or getattr(a, 'profile', None) or getattr(a, 'profile_data', None) is not None or \
            getattr(a, 'opencore_folder', None):
        return
    choices = []
    for model in proven_models(release):
        _, target = DETECT.target_for_model(model)
        name = BUILD.model_name(model)
        choices.append(('%-33s %-14s proven' % (name, model) if name != model else
                        '%-14s %s  proven' % (model, (target or {}).get('gpu') or ''), ('model', model)))
    intel = host.run(['uname', '-m'], check=False).stdout.decode(errors='replace').strip() == 'x86_64'
    if intel:
        choices.append(('This Mac (you are running hao on the Mac you will install on)', ('detect', None)))
    if FD.checkout(TOP):                # hao detect is a developer command: its profile file is offered in a checkout
        choices.append(('Another Mac, described by a profile file (`hao detect --out mac.json` run on that Mac)',
                        ('profile', None)))
    if a.generic_offer:
        choices.append(('A virtual machine or a non-Apple PC (not a Mac): ' + GENERIC_LABEL, ('generic', a.generic_offer)))
    choices.append((OTHER_LABEL, ('other', None)))
    kind, model = choose(c, 'mac', 'Which Mac is the installer for?', choices,
                         hint='Your Mac\'s model: Apple menu > About This Mac > More Info > System Report')
    if kind == 'model':
        a.model = model
    elif kind == 'other':
        a.model = _answer(c, 'Model Identifier (for example MacBookAir5,2): ')
        c.event('answer', key='model', model=a.model)
    elif kind == 'generic':
        a.profile = model
    elif kind == 'detect':
        profile = DETECT.profile(DETECT.facts(host))
        profile['target'], _ = DETECT.target_for_model(profile['model'])
        if not profile['target'] and COMPOSE.compose(detected=profile)['support'] != 'generic':
            a.profile_data = profile        # a Mac in OCLP's model table: composed (BUILD.mac), or refused there
            return
        if not profile['target'] and a.generic_offer and getattr(a, 'unproven', False):
            # the generic image is for virtual machines and non-Apple PCs; on a Mac only with --unproven
            pick = choose(c, 'generic', 'This Mac (%s) is not a model this release can install on. Make the generic '
                                        'image (for virtual machines and non-Apple PCs) for it anyway?' % profile['model'],
                          [('No, stop here', 'stop'), ('Yes, ' + GENERIC_LABEL, 'generic')])
            if pick == 'generic':
                a.profile_data, a.profile = profile, a.generic_offer
                return
        if not profile['target']:
            raise Stopped('this Mac (%s) is not one this release can install on' % profile['model'],
                          why='its startup files and hardware support are not described yet',
                          options=['choose a proven model instead', REPORT],
                          untouched='nothing was downloaded or written')
        a.profile_data = profile
    else:
        path = _answer(c, 'Profile file (drag it into this window): ')
        path = path.strip('\'"').replace('\\ ', ' ').strip()
        c.event('answer', key='profile', path=path)
        a.profile = str(Path(path).expanduser())


def release_assembly(release, image=None):
    """The assembly RELEASE builds for image profile IMAGE (its "profiles"), else its top-level assembly (the first
    profile's: a release that knows no profiles has only that one)."""
    if not image:
        return release.get('assembly')
    entry = (release.get('profiles') or {}).get(image)
    if entry is None:
        raise Stopped('release %s has no image profile %s' % (release.get('version') or release.get('release'), image),
                      options=['one of: ' + (', '.join(release.get('profiles') or {}) or 'none (an older release)')],
                      untouched='nothing was downloaded or written')
    return entry['assembly']


PROFILE_FIELDS = ('assembly', 'target', 'patch_set', 'recipes', 'dev_only_recipes', 'proven_models')


def release_view(release, name):
    """RELEASE as one image profile NAME sees it: the profile's assembly, target, set and recipes at the top, only the
    downloads, assets and made-on-Mac rows it uses ("profiles"[NAME]["rows"]) and its own harvested rows. The rows of
    the release's one installer Recovery ("installer" "inputs") are every profile's: each USB installer carries it."""
    entry = release['profiles'][name]
    rows = set(entry['rows']) | set((release.get('installer') or {}).get('inputs') or [])
    out = {k: v for k, v in release.items() if k != 'profiles'}
    out.update({k: entry[k] for k in PROFILE_FIELDS if k in entry}, profile=name,
               harvested=list(entry.get('harvested', release.get('harvested', []))))
    out['install_cache_rebuild'] = bool(entry.get('install_cache_rebuild', False))
    for k in ('downloads', 'assets', 'made_on_mac'):
        out[k] = [x for x in release.get(k, []) if x['row'] in rows]
    return out


def signed_release(a, release_path):
    """The release file the USB installer carries: the signed one beside its .sig (hao install checks that signature),
    never profile_release's unsigned view, which only steers the downloads and the rows made here."""
    return getattr(a, 'signed_release_path', None) or release_path


def profile_release(a, path, release, cache):
    """(path, release) the rest of create-installer reads: RELEASE itself when it carries one image profile (or knows
    none), else its view for the chosen profile (release_view), written beside the downloads: the download, the rows
    made on this Mac and the USB installer then hold only what that image uses."""
    profiles = release.get('profiles') or {}
    if len(profiles) < 2:
        return path, release
    name = BUILD.image_profile(a) or getattr(a, 'release_profile', None) or \
        next((n for n, p in profiles.items() if p.get('assembly') == a.assembly), None)
    if name is None:
        return path, release
    view = release_view(release, name)
    folder = Path(cache) / 'releases'
    if a.dry_run:
        import tempfile
        folder = Path(tempfile.mkdtemp(prefix='hao-release-'))
    folder.mkdir(parents=True, exist_ok=True)
    out = folder / ('%s-%s.json' % (release.get('release', 'release'), name))
    out.write_text(json.dumps(view, indent=1) + '\n')
    files = len(view['downloads']) + len(view['assets'])
    a.release_view = dict(profile=name, path=str(out), files=files)
    return out, view


def plain_refusal(why, minimum_gb=None):
    """disks.refusal's reason in a user's words (MINIMUM_GB: the drive --with-image needs)."""
    small = ('it is too small: an SSD of at least %d GB is needed' % minimum_gb if minimum_gb else
             'it is too small: a USB drive of at least %d GB is needed' % STICK_GB)
    for start, words in (('not a whole disk name', 'it is not a whole disk; name the whole disk, like disk4'),
                         ('the disk could not be read', 'there is no such disk'),
                         ('not a whole disk', 'it is part of a disk; name the whole disk, like disk4'),
                         ('virtual', 'it is a disk image, not a USB drive'),
                         ('internal', 'it is this Mac\'s internal disk'),
                         ('holds the running system', 'it holds the macOS you are running'),
                         ('too small', small),
                         ('this is the drive the installer', 'it holds this hao folder or its downloads')):
        if why.startswith(start):
            return words
    return why


def sticks(host, minimum, sources):
    """[(disk, diskutil info, refusal or None)] of the external physical whole disks: the ones that may be erased,
    and the ones a user would recognise but that are refused (too small, holding hao's files). Internal disks, the
    running system's and disk images are left out."""
    r = host.run(['diskutil', 'list', '-plist', 'external', 'physical'], check=False)
    try:
        whole = plistlib.loads(r.stdout).get('WholeDisks', []) if r.returncode == 0 else []
    except Exception:
        whole = []
    out = []
    for disk in whole:
        why = DISKS.refusal(host, disk, 'external', minimum, sources=sources)
        if why and not why.startswith(('too small', 'this is the drive the installer')):
            continue
        info, _ = DISKS.describe(host, disk)
        out.append((disk, info, why))
    return out


def ask_disk(a, c, host, minimum, sources):
    """The stick: the disk argument checked, else the second question. Returns its diskutil info."""
    if a.disk:
        why = DISKS.refusal(host, a.disk, 'external', minimum, sources=sources)
        if why:
            raise Stopped('hao will not erase %s: %s' % (DISKS.normalize(a.disk), plain_refusal(why, drive_gb(a))),
                          why='hao erases only an external disk it can tell is the USB drive you mean',
                          untouched='nothing was downloaded or written',
                          options=['run it again and choose the USB drive from the list'])
        return DISKS.describe(host, a.disk)[0]
    while True:
        found = sticks(host, minimum, sources)
        usable = [(d, info) for d, info, why in found if not why]
        if usable:
            break
        for d, info, why in found:
            c.print('  %s: %s' % (DISKS.label(info), plain_refusal(why, drive_gb(a))), 'quiet')
        c.event('question', key='plug-in')
        c.print('', 'quiet')
        c.print('No USB drive found. Plug in a USB drive of at least %d GB.' % STICK_GB, 'quiet')
        if _answer(c, 'Press Return to look again, or type q to quit: ').lower().startswith('q'):
            raise Stopped('no USB drive chosen', untouched='nothing was downloaded or written',
                          options=['plug in a USB drive of at least %d GB and run it again' % STICK_GB])
    def row(disk, info, why):
        size = (info.get('TotalSize') or info.get('Size') or 0) / 1e9
        name = (info.get('MediaName') or info.get('IORegistryEntryName') or 'disk').strip()
        reason = plain_refusal(why, drive_gb(a)) if why else ''
        if reason.startswith('it is too small'):
            reason = 'too small'                 # the hint under the list gives the size it needs
        return '%-26s %-7s %6.1f GB%s' % (name[:26], disk, size, '   ' + reason if reason else '')
    choices = [(row(disk, info, why), None if why else disk) for disk, info, why in found]
    # one usable drive is the default; the erase question that follows names it and asks for its name typed out
    a.disk = choose(c, 'disk', 'Which USB drive?', choices, default=1 if len(usable) == 1 else None,
                    hint='At least %d GB; it is erased. This Mac\'s own disks are never listed.'
                    % (drive_gb(a) or STICK_GB))
    return dict(usable)[a.disk]


def drive_gb(a):
    """The SSD size --with-image needs (space.build_drive's minimum, GB), or None for a USB installer."""
    return getattr(a, 'drive_minimum_gb', None)


def build_drive_space(a, release):
    """space.build_drive for the release's assembly (its image size; the shared cache rebuilt in it or not), kept in
    a.drive_minimum_gb."""
    size, rebuild = None, True
    if getattr(a, 'assembly', None):
        p = BUILD.ASSEMBLIES / (a.assembly + '.json')
        if p.is_file():
            asm = json.loads(p.read_text())
            size, rebuild = asm.get('size_bytes'), bool(asm.get('cache_rebuild_hook'))
    room = SPACE.build_drive(release, image_bytes=size, rebuild=rebuild)
    a.drive_minimum_gb = room['minimum']
    return room


def choose_cache(a, c, release):
    """create-installer --with-image: the shared cache of the image built on the drive (builder.cache_choice: asked,
    or --shared-cache), before the drive's minimum is computed from its assembly, which the drive's launcher then
    names. Prepared installation files (--kit) were made for one assembly: they decide."""
    if getattr(a, 'kit', None):
        return
    if getattr(a, 'assembly', None) and (BUILD.ASSEMBLIES / (a.assembly + '.json')).is_file():
        BUILD.cache_choice(a, c, *BUILD.assembly(a.assembly, {}), release=release)


WITH_IMAGE = 'Also build macOS Golden Gate on this drive?'


def ask_with_image(a, c, release, info):
    """When the chosen drive is large enough to build on (space.build_drive) and --with-image was not given: ask
    whether to make it a drive the Intel Mac builds macOS on (No, the default, keeps the plain installer). Asked with
    the other questions, before anything is erased; not asked when the answers are given ahead (--confirm).
    Returns the disk writer's files when the answer is yes, else None."""
    if getattr(a, 'build_on_drive', False) or getattr(a, 'confirm', None) is not None or release is None:
        return None
    room = build_drive_space(a, release)
    size = info.get('TotalSize') or info.get('Size') or 0
    if size < room['minimum'] * 10 ** 9:
        return None
    if not choose(c, 'with-image', WITH_IMAGE, [
            ('No: only the installer; it builds macOS on the Mac\'s own disk', False),
            ('Yes: the Mac builds macOS on this drive first, then installs it from here (no second Mac needed)', True)]):
        return None
    a.build_on_drive = True
    choose_cache(a, c, release)
    build_drive_space(a, release)
    return ssdtools(a)


def ssdtools(a):
    """{name: file} of the disk writer a --with-image drive also carries in HAO/ssdtools (the Recovery's rec-reinstall
    has it too, at /usr/local/ssdtools): rows ssdinstall and ssdpush_agent_x86_64 (src/build outputs, release assets),
    or --ssdtools DIR (developers), each with the sha256 its row pins."""
    rows = {'ssdinstall': 'ssdinstall', 'ssdpush-agent-macos-x86_64': 'ssdpush_agent_x86_64'}
    common = TOP / 'pipeline' / 'inputs' / 'common'
    out = {}
    for name, row in rows.items():
        if getattr(a, 'ssdtools', None):
            f = Path(a.ssdtools).expanduser().resolve() / name
            pinned = next((l.split()[0] for l in (common / row).read_text().splitlines()
                           if l.strip() and not l.startswith('#')), None)
            if not f.is_file() or STICK.sha256(f) != pinned:
                raise Stopped('%s is not the pinned %s' % (f, row), code=4, untouched='nothing was downloaded or written')
            out[name] = f
        else:
            out[name] = lock_path(common, row)
    return out


def ask_internal_disk(a, c, host, minimum, sources):
    """hao install's question when no disk is named (the stick's Recovery): which internal disk to erase. Lists the
    internal physical whole disks; one refused (too small, holding the running system or the stick's files) is shown
    with the reason and cannot be chosen. Returns the disk name."""
    r = host.run(['diskutil', 'list', '-plist', 'internal', 'physical'], check=False)
    try:
        whole = plistlib.loads(r.stdout).get('WholeDisks', []) if r.returncode == 0 else []
    except Exception:
        whole = []
    choices = []
    for disk in whole:
        why = DISKS.refusal(host, disk, 'internal', minimum, sources=sources)
        try:
            info, _ = DISKS.describe(host, disk)
        except LP.PatchError:
            continue
        choices.append((DISKS.label(info) + ('  (%s)' % why if why else ''), None if why else disk))
    if not any(v for _, v in choices):
        for label, _ in choices:
            c.print('  ' + label, 'quiet')
        raise Stopped('no internal disk macOS 27 can be installed on',
                      why='hao installs only onto an internal disk of at least %s' % human_size(minimum),
                      options=['in Disk Utility, check that the internal disk is there', REPORT],
                      untouched='nothing was written')
    return choose(c, 'disk', 'Which disk should macOS 27 be installed on? Everything on it will be erased.', choices,
                  default=None)


# -- the steps

def load_release(path):
    if not path or not Path(path).is_file():
        return None
    return json.loads(Path(path).read_text())


def administrator(c, host, disk, run=subprocess.run):
    """Authorize erasing DISK; startup preparation may need fresh authorization. The erase commands
    then run through sudo -n (stick.as_admin). As root: nothing to ask."""
    if host.euid() == 0:
        return
    c.item('Your password, once: hao erases the drive and prepares its startup. It is kept only while this command '
           'runs.', 'quiet', ev='admin.ask', disk=disk)
    if getattr(c, 'authorization', None) is not None:
        c.authorization.authorize('Password for the USB installer: ')
    else:
        from admin import Authorization
        with Authorization(run=run) as authorization:
            authorization.authorize('Password for the USB installer: ')
    c.item('Ready. From here hao works on its own; Ctrl-C stops it and keeps what is done.', 'quiet', ok=True,
           ev='admin.given')


RECOVERY_SET = 'recovery'          # pipeline/sets/recovery.txt: the installer's own patch set (the rec-* recipes)
RECOVERY_PACKS = 'recovery,recovery-mbp92'   # opt-in packs; each is used for a target its detect rule selects
RECOVERY_GROW = '3200m'            # the BaseSystem grown to hold the overlay (the Python)


def expand_kdk(asm, dest):
    """The donor build's KDK (row kdk, hash-checked) expanded as stages/inputs.sh expands it: the dmg attached read
    only, its KernelDebugKit.pkg expanded (pkgutil, no administrator access), the payload's System/Library/Extensions
    kept at DEST/System/Library/Extensions: the Tahoe kexts with their executables, which the Recovery's OpenCore adds.
    Returns DEST."""
    dmg = lock_path(TOP / 'pipeline' / 'inputs' / asm['donor_build'], 'kdk')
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


def recovery_overlay(c, asm, source, work, host=None):
    """The Recovery's overlays (pipeline/materialize.py over the recovery set, through the edit engine and signing, as
    for every image recipe), made as this user: SOURCE (the stock BaseSystem) is attached read only for the files a
    recipe moves aside. Returns the overlay folders. A path that is deferred (the kexts and IO80211 the root-patched
    System gives, the Recovery kernel collection: not made on this Mac) is reported and left out; an unresolved one
    stops."""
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
        with contextlib.redirect_stdout(__import__('io').StringIO()):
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
                      bad[0].get('reason')), options=[REPORT], untouched=NOT_TOUCHED)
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


@contextlib.contextmanager
def installer_recovery(c, host, source, asm=None):
    """The installer's Recovery: the recovery set's overlay (recovery_overlay) installed into a private copy of the
    stock BaseSystem by installer-boot/prepare, as root; the pinned Apple input stays unchanged. One Recovery build for
    the stick, the SSD and NetBoot. Yields (the prepared BaseSystem.dmg, the installer_boot tar for the EFI loader, the Recovery's kexts for
    OpenCore: (EFI overlay, Kernel Add entries) or None)."""
    import progress
    try:
        assets = lock_path(TOP / 'pipeline/inputs/common', 'installer_boot')
    except Stopped as error:
        raise Stopped('the installer startup files could not be checked', cause=str(error),
                      untouched='the USB installer is incomplete',
                      options=['Download the release again and rerun the same command.']) from None
    prefix = []
    if host.euid() != 0:
        prefix = ['sudo', '-n']
        c.authorization.authorize('Password to prepare the USB installer: ')
        c.authorization.check()
    work = tempfile.mkdtemp(prefix='hao-installer-startup-')
    c.event('installer.startup.work', path=work)
    prepared = False
    started = c.clock()
    try:
        output = Path(work) / 'BaseSystem.dmg'
        c.build_task.on_tick = None
        c.build_task.total = None
        c.build_task.update(tail='preparing automatic installer startup')
        runner = progress.Runner(c, 'create-installer')
        overlays, esp_overlay, order = recovery_overlay(c, asm, source, work) if asm else ([], None, [])
        kexts = (esp_overlay, STICK.recovery_kexts(esp_overlay, order)) if esp_overlay else None
        command = prefix + [sys.executable, '-I', str(TOP / 'src/installer/installer-boot/prepare'),
                            str(source), str(output), '--control-stdin', '--grow', RECOVERY_GROW] + [
                            x for o in overlays for x in ('--overlay', o)]
        if runner(command, cancel_stdin=True) or not output.is_file():
            raise Stopped('installer startup could not be prepared',
                          options=['Run the same command again. The downloads are kept.', REPORT])
        prepared = True  # helper returned after confirmed unmount and detach
        c.event('installer.startup', source_sha256=STICK.sha256(source),
                prepared_sha256=STICK.sha256(output), assets_sha256=STICK.sha256(assets),
                prepared_bytes=output.stat().st_size, seconds=round(c.clock() - started, 3))
        c.build_task.update(tail='writing and checking the USB installer')
        yield output, assets, kexts
    finally:
        if prepared:
            shutil.rmtree(work)
        else:
            # A privileged helper interrupted during detach may retain a mount.
            # Never recursively remove its workspace without a confirmed exit.
            c.event('installer.startup.retained', path=work)


def no_release(path):
    return Stopped('there is no release.json beside hao (%s)' % path,
                   why='it lists every file to download, each with its size and sha256; hao downloads nothing else',
                   options=['run the install command from the install guide again: it downloads the release with '
                            'its release.json'],
                   untouched='nothing was downloaded or written')


def origin_of(row):
    """The origin tag of a download row (the mockups' Apple / Tahoe / OCLP / hao), '' for other sources (Python). Our assets are hao's."""
    name, url = row.get('name', ''), row.get('url', '')
    if '25G' in name or row.get('row') in ('installer', 'kdk'):
        return 'tahoe'
    if 'apple.com' in url:
        return 'apple'
    if 'PatcherSupportPkg' in url or 'OpenCore' in url:
        return 'oclp'
    if row.get('kind') == 'asset' or url.startswith('https://github.com/lythka/hao-patcher/releases/'):
        return 'hao'
    return ''


UNTOUCHED = 'the USB drive is erased and holds no installer yet'
NOT_TOUCHED = 'the USB drive was not touched'   # steps shared with --netboot; after create-installer's erase: UNTOUCHED    # create-installer's state when these steps fail


def download(c, release_path, cache, acquire, dry_run, assets_from=None, label='[1/3] Download', untouched=UNTOUCHED):
    """Step 1: every file release.json pins, into the cache, each checked by size and sha256. build-image from a
    release runs it too (builder.release_inputs), with its own LABEL and UNTOUCHED wording."""
    try:
        rows = acquire['load'](release_path, **({'assets_from': assets_from} if assets_from else {}))
    except acquire['AcquireError'] as x:
        raise Stopped('release.json is damaged: %s' % x, why='every file must be pinned by URL, size and sha256',
                      options=['run the install command again: it downloads the release again'],
                      untouched='nothing was downloaded or written')
    total = sum(r['size'] for r in rows if not r.get('stream'))   # a streamed one is read by range, not downloaded
    c.event('download.plan', files=len(rows), bytes=total, cache=str(cache))
    if dry_run:
        # what is still to fetch, counted as the plan counts it (space.to_fetch): a bundle member needs its bundle
        try:
            need, need_bytes = SPACE.to_fetch(json.loads(Path(release_path).read_text()), cache)
        except (OSError, ValueError):
            need, need_bytes = None, None
        c.item('%d files, %s, each checked by size and sha256%s' % (
            len(rows), human_size(total),
            '' if need is None else ', all already on this Mac' if not need else
            ', %d to download (%s)' % (need, human_size(need_bytes))))
        return rows
    done = {}
    by_name = {r['name']: r for r in rows}
    task = c.task(label, 'quiet', total=total, unit='bytes')

    def on(ev):
        k = ev['ev']
        if k == 'progress':
            done[ev['name']] = ev['done']
            task.update(done=sum(done.values()))
            c.event('fetch.progress', **{x: y for x, y in ev.items() if x != 'ev'})
            return
        c.event('fetch.' + k, **{x: y for x, y in ev.items() if x != 'ev'})
        if k == 'streamed':
            c.item('%s %-44s %s' % (c.paint.origin(origin_of(by_name.get(ev['name'], {})), 6), ev['name'],
                                    'read by range when the rows are made'), 'files', ok=True)
        if k in ('ok', 'reused'):
            # the release archive is not a row: its bytes are counted through its members
            done[ev['name']] = by_name[ev['name']]['size'] if ev['name'] in by_name else 0
            task.update(done=sum(done.values()))
            c.item('%s %-44s %s' % (c.paint.origin(origin_of(by_name.get(ev['name'], {})), 6), ev['name'],
                                    'already here' if k == 'reused' else 'sha256'), 'files', ok=True)
        elif k == 'mirror-failed':
            c.item('%-44s %s: %s' % (ev['name'], ev['url'], ev['error']), 'files')
    try:
        acquire['fetch'](rows, cache, on_event=on)
    except acquire['AcquireError'] as x:
        task.end(False)
        raise Stopped('a download failed', cause=str(x).splitlines()[0],
                      why='hao uses only the exact files the release pins',
                      options=['check the internet connection and run the same command again: finished files are '
                               'kept and a partial one resumes', REPORT],
                      untouched=untouched)
    except BaseException:
        task.end(False)
        raise
    task.total = None
    task.update(text='%s  %d files, %s' % (label, len(rows), human_size(total)))
    task.end(True)
    c.event('download.done', files=len(rows), bytes=total)
    return rows


def show_plan(c, release, cache):
    p = SPACE.plan(release, cache)
    for line in SPACE.lines(p):
        c.print(line, 'quiet')
    c.event('space.plan', mac_peak_gb=round(p['mac_peak'], 1), drive_need_gb=round(p['drive_need'], 1),
            drive_size_gb=SPACE.drive_size_gb(p), download_gb=round(p['download'], 1))
    return p


def plan_minutes(release):
    """About how long this Mac builds, in minutes: the reference minutes (pipeline/build-weights.json) of the rows this
    release makes here, staging the kit and writing the drive."""
    try:
        w = json.loads((TOP / 'pipeline' / 'build-weights.json').read_text())
    except (OSError, ValueError):
        return None
    rows = [m.get('row') if isinstance(m, dict) else m for m in (release or {}).get('made_on_mac') or ()]
    return sum(w['rows'].get(r, w.get('default', 1)) for r in rows if r) + w.get('kit', 0) + w.get('write', 0)


def plan_card(c, profile, asm, groups, info, image, release, cache):
    """What is about to happen, in one card, before the reduced-security statement and the erase question: the Mac,
    where each part of macOS comes from, the drive, the space, the download and the time."""
    model = BUILD.shown_model(profile)
    name = BUILD.model_name(model)
    tag = c.paint('ok', 'proven') if profile.get('proven_model') else 'experimental'   # amber is for erasing only
    fixes = sum(len(v) for v in groups.values())
    runtime = ((release or {}).get('hao_runtime') or '')[:7]
    oclp = 'oclp_hardware' in json.dumps(asm.get('rows') or asm)
    if image:
        drive = 'the image file %s' % Path(str(info.get('MediaName'))).name
    else:
        drive = '%s, erased' % DISKS.label(info)
    rows = [('For', '%s%s   %s' % (name, ' · ' + model if name != model else '', tag)),
            ('macOS', '%s%s' % (BUILD.macos_name(asm['golden_build'])[6:], ', its shared cache rebuilt for this Mac'
                                if asm.get('cache_rebuild_hook') else '')),
            ('Intel', 'drivers from %s%s' % (c.paint('tahoe', 'macOS Tahoe ' + asm['donor_build']),
                                             ' · ' + c.paint('oclp', 'OCLP') + ' graphics, Wi-Fi, audio' if oclp else '')),
            ('ARM apps', '%s runs them on the Intel CPU' % c.paint('hao', ('hao-runtime ' + runtime).strip())),
            ('Fixes', '%d, each one listed by %s' % (fixes, c.paint('bold', 'hao explain'))),
            ('Drive', drive)]
    if release:
        try:
            sp = SPACE.plan(release, cache)
            rows.append(('This Mac', '%.1f GB at the peak, given back at the end' % sp['mac_peak']))
            if sp.get('download_files'):
                rows.append(('Download', '%d %s, %s, each checked against the release' % (
                    sp['download_files'], 'file' if sp['download_files'] == 1 else 'files',
                    human_size(sp['download_bytes']))))
            else:
                rows.append(('Download', 'nothing: every file is already on this Mac, checked'))
        except Exception:           # the space check that follows stops with the reason
            pass
        mins = plan_minutes(release)
        if mins:
            rows.append(('Time', 'about %d minutes after the downloads; safe to walk away, with the lid open'
                         % max(5, int(round(mins / 5.0)) * 5)))
    c.event('plan', rows=[(k, plain_text(v)) for k, v in rows])
    if c.rich and c.at('steps'):
        from rich.panel import Panel
        from rich.table import Table
        from rich.text import Text
        grid = Table.grid(padding=(0, 3))
        grid.add_column(style=c.style('dim'), no_wrap=True)
        grid.add_column(overflow='fold')
        for k, v in rows:
            grid.add_row(k, Text.from_ansi(v))
        statement = BUILD.show_statement(c, shown=False)      # owner O-2: in the card, before the erase question
        if c.wide():
            import dashboard
            c.statement_shown = True
            c.block(dashboard.plan_card(c, rows, statement))
            return
        grid.add_row('', '')
        grid.add_row('Security', Text(statement))
        c.statement_shown = True
        c.block(Panel(grid, title=Text(' Plan ', style='bold'), title_align='left',
                      border_style=c.style('dim'), padding=(1, 2), width=min(c.width(), 80)))
    else:
        c.print('Plan', 'quiet')
        for k, v in rows:
            c.print('  %-9s %s' % (k, v), 'quiet')


def plain_text(text):
    import re
    return re.sub(r'\033\[[0-9;]*m', '', str(text))


def existing(folder):
    """FOLDER, or the nearest folder above it that exists (what will hold it)."""
    folder = Path(folder)
    while not folder.exists() and folder != folder.parent:
        folder = folder.parent
    return folder


def space_problems(p, cache, drive_bytes, usage=shutil.disk_usage, stat=os.stat):
    """SPACE.problems for every volume this Mac's share lands on, not only the download cache's: the store (the rows
    made here and make-on-mac's work trees), the staged kit (BUILD.BUILDS) and the temporary folder (the Recovery's
    private copy). The cache's volume needs the downloads; the others the rest of the peak (all of it when the cache is
    on the same volume). --cache moves only the downloads."""
    folders = [existing(cache), existing(TOP / 'store'), existing(BUILD.BUILDS), existing(tempfile.gettempdir())]
    devs = {}
    for f in folders:
        devs.setdefault(stat(f).st_dev, f)
    downloads = p['stages'][0][1]
    cache_dev = stat(folders[0]).st_dev
    work_devs = (stat(folders[1]).st_dev, stat(folders[2]).st_dev)
    out = []
    for i, (dev, folder) in enumerate(devs.items()):
        if len(devs) == 1:
            share = p
        elif dev == cache_dev and dev not in work_devs:
            share = dict(p, mac_peak=downloads)
        else:
            share = dict(p, mac_peak=p['mac_peak'] - (downloads if dev != cache_dev else 0))
        for problem in SPACE.problems(share, usage(folder).free, drive_bytes if i == 0 else None):
            out.append(problem if len(devs) == 1 else
                       problem.replace('this Mac has', 'this Mac has, on the volume of %s,' % folder))
    return out


def check_space(c, release, cache, drive_bytes):
    """Before anything is written: this Mac's free space against the plan's peak, the drive against its need."""
    p = SPACE.plan(release, cache)
    bad = space_problems(p, cache, drive_bytes)
    c.event('space.check', mac_peak_gb=round(p['mac_peak'], 1), drive_need_gb=round(p['drive_need'], 1),
            problems=bad)
    if bad:
        raise Stopped(bad[0], why='hao checks the space every stage needs before it writes anything',
                      options=['see what each stage needs: the install command with "sh -s -- create-installer '
                               '--plan" in place of "sh" at its end'] + (
                          ['free space on this Mac and run it again'] if 'this Mac' in bad[0] else
                          ['use a USB drive of at least %d GB' % SPACE.drive_size_gb(p)]),
                      untouched='nothing was downloaded or written')
    c.item('space  %.1f GB at the peak on this Mac, %.1f GB on the USB drive' % (p['mac_peak'], p['drive_need']),
           ok=True)
    return p


def private_folder_advice(why):
    """What the user can do about a folder safety.others_can_change refused, in its words (WHY)."""
    if 'lets any user of this Mac change its files' in why:
        return ['run the command from a folder on this Mac\'s own disk',
                'or turn on ownership for that drive: select it in the Finder, choose File > Get Info, and turn off '
                '"Ignore ownership on this volume"']
    return ['make that folder yours and not writable by others (chmod go-w), or use another']


def check_private(release_path, untouched=UNTOUCHED):
    """Stop unless what root unpacks and runs from (the store, the release) is no one else's to change. The download
    cache is not among them: nothing is used from it in place. pipeline/place clones each file into a private folder in
    the store and checks that copy's sha256 before moving it in, and make-on-mac's archive_tool hashes the very bytes it
    extracts into a private folder; so the cache may sit on a drive any user can change (an external drive that ignores
    ownership). create-installer runs it before it erases the drive too, so a refusal leaves the drive as it was."""
    import safety as SAFE
    for where in (TOP / 'store', release_path):
        why = SAFE.others_can_change(where)
        if why:
            raise Stopped('the macOS files were not prepared: %s' % why,
                          untouched=untouched, options=private_folder_advice(why))


def make_rows(a, c, release_path, cache, userspace_on, run=None, untouched=UNTOUCHED):
    """place + make-on-mac: the rows the release does not ship, made here from Apple's files (the IPSW and the
    installer read by range), the userspace images straight onto the drive (USERSPACE_ON; None: in the store). The
    plan's check has run, so the maintainers' disk floor (pipeline/diskguard.py) is not applied. build-image from a
    release runs it too (builder.release_inputs)."""
    if run is None:
        import progress
        run = getattr(c, 'run', None) or progress.Runner(c, 'create-installer')
    env = dict(os.environ, HAO_DISK_FLOOR_GB=os.environ.get('HAO_DISK_FLOOR_GB', '1'))
    (TOP / 'store').mkdir(exist_ok=True)
    check_private(release_path, untouched)
    place = [sys.executable, '-I', str(TOP / 'pipeline' / 'place'), str(release_path), str(cache)]
    # place again after the producers: it completes the rows that are plain copies out of rows made here
    make = [sys.executable, '-I', str(TOP / 'pipeline' / 'make-on-mac'), str(release_path)] + (
        ['--userspace-on', str(userspace_on)] if userspace_on else []) + ['--cache', str(cache)]
    for cmd in (place, make, place):
        c.event('command', argv=cmd)
        if run(cmd, env=env):
            est = getattr(getattr(c, 'build_task', None), 'build_estimate', None) or {}
            failed, why = est.get('failed'), est.get('failed_why')
            raise Stopped('preparing the macOS files failed' + (': %s' % failed if failed else ''),
                          cause=why or None,
                          options=['Run the same command again: the files already prepared are kept.', REPORT],
                          untouched=untouched)
    c.event('inputs.checked', ok=True)


def this_mac():
    """macOS 27.2.1 · Apple silicon · 1,140 GB free: the build Mac in one line."""
    import platform
    mac = platform.mac_ver()[0]
    arch = 'Apple silicon' if platform.machine() == 'arm64' else 'Intel'
    try:
        free = '%s GB free' % format(shutil.disk_usage(str(Path.home())).free // 10 ** 9, ',')
    except OSError:
        free = ''
    return ' · '.join(x for x in ('macOS ' + mac if mac else '', arch, free) if x)


def start_header(c, release):
    """The first screen, before any question: hao and what it makes, the release and its signature, this Mac (hao
    doctor's checks, run just before). Every line is checked, or says what it is instead."""
    import console_ui
    version = (release or {}).get('version') or getattr(c, 'release', None) or ''
    right = '%s for Intel Macs' % BUILD.macos_name((release or {}).get('golden_build'))
    width = c.card_width() - 2
    title = '%s %s' % (c.paint('bold', 'hao'), c.paint('hao', version))
    pad = max(2, width - len('hao ' + version) - len(right))
    check = getattr(c, 'release_check', None) or {}
    rows = []
    if release is not None and version:
        if check.get('unsigned'):
            rows.append(('Release', '%s · a developer preview, not signed: each file is checked against SHA256SUMS'
                         % version, None))
        elif check.get('key'):
            rows.append(('Release', '%s · signed by the hao release key' % version, True))
        else:
            rows.append(('Release', version, None))
    notes = [r for r in getattr(c, 'preflight', None) or () if r['state'] == 'warn']
    rows.append(('This Mac', this_mac() + (' · %d note%s (hao doctor)' % (len(notes), '' if len(notes) == 1 else 's')
                                           if notes else ''), not notes))
    if c.wide() and c.at('quiet'):
        import dashboard
        c.print('', 'quiet')
        c.block(dashboard.header_block(c, version, right, rows), level='quiet')
        c.print('', 'quiet')
        return
    c.print('', 'quiet')
    c.print('  %s%s%s' % (title, ' ' * pad, c.paint('dim', right)), 'quiet')
    c.print('  ' + c.paint('dim', ('─' if c.utf else '-') * (width - 2)), 'quiet')
    for label, text, ok in rows:
        line = '  %s %s' % (c.paint('dim', '%-10s' % label), text)
        if ok and len(console_ui.plain(line)) <= width - 1:
            line = console_ui.at_column(line, width) + c.ok       # the check mark at the right edge, as in doctor
        c.print(line, 'quiet')
    c.print('', 'quiet')


def preflight(c, release, cache):
    """hao doctor --for create-installer, before any question: a failed check stops with doctor's own exit code."""
    results = DOCTOR_CHECKS('create-installer', FD.where(), release, cache, offline=False)
    for result in results:
        c.event('doctor.check', **result)
    failed = [r for r in results if r['state'] == 'fail']
    c.preflight = results
    if failed:
        raise Stopped('%d check%s failed: %s' % (len(failed), '' if len(failed) == 1 else 's',
                                                 '; '.join(r['detail'] for r in failed)),
                      why='hao cannot make the USB installer on this Mac until this is fixed',
                      untouched='nothing was downloaded or written',
                      options=[r['fix'] for r in failed if r['fix']] + [
                          'see every check: the install command with "sh -s -- doctor" in place of "sh" at its end'],
                      code=5)


def create_installer(a, c, host, acquire=None):
    from admin import Authorization
    with Authorization() as authorization:
        c.authorization = authorization
        try:
            return _create_installer(a, c, host, acquire)
        except Stopped as x:
            if getattr(a, 'drive_erased', False) and x.untouched == NOT_TOUCHED:
                # the shared steps (kit, Recovery) say so for --netboot, where no drive is erased; here it was
                x.untouched = ('the USB installer image was removed: it held no installer' if getattr(a, 'image', None)
                               else UNTOUCHED)
            drop_image(a, host)
            raise
        except BaseException:
            drop_image(a, host)
            raise
        finally:
            del c.authorization


def drop_image(a, host):
    """A stopped --image run: detach the image it attached and remove the file it made, which holds no installer, so
    the same command can run again and no "HAO 1" is left mounted beside the next run's drive."""
    made = getattr(a, 'image_made', None)
    if not made:
        return
    image, disk = made
    a.image_made = None
    if disk:
        host.run(['hdiutil', 'detach', '-force', '/dev/' + disk], check=False, timeout=300)
    try:
        Path(image).unlink()
    except OSError:
        pass


def own_opencore(a, c):
    """create-installer --opencore EFI_FOLDER: the user's own OpenCore with what macOS 27 needs merged in
    (src/byo_opencore.py), shown first. The image is then blank with that OpenCore as its ESP base (a composed target:
    build-efi base user, pack user-opencore), and the USB installer starts with it too; the kernel repairs and two
    kexts are bound when hao install links the kernel (hao-opencore), and opencore-user gives their boot arguments
    back (docs/layout.md, Composed targets)."""
    import byo_opencore as BYO
    try:
        p = BYO.plan(a.opencore)
    except BYO.MergeError as x:
        raise Stopped(str(x), untouched='nothing was downloaded or written', code=5) from None
    BYO.show(c, p)
    c.event('opencore.merge', config=p['config'], changes=len(p['changes']), at_install=len(p['at_install']))
    a.opencore_folder, a.opencore = str(Path(a.opencore).expanduser().resolve()), None   # not the stick's ESP file


def _create_installer(a, c, host, acquire=None):
    if getattr(a, 'opencore', None) and Path(a.opencore).expanduser().is_dir():
        own_opencore(a, c)
    release_path = Path(getattr(a, 'release', None) or TOP / 'tools' / 'hao' / 'release.json')
    cache = Path(getattr(a, 'cache', None) or BUILD.BUILDS.parent)
    minimum = getattr(a, 'minimum_bytes', None) or MINIMUM_BYTES
    release = load_release(release_path)
    if getattr(a, 'plan', False):
        if release is None:
            raise no_release(release_path)
        show_plan(c, release, cache)
        if getattr(a, 'build_on_drive', False):
            if not getattr(a, 'assembly', None):
                a.assembly = release_assembly(release, None)
            path, asm = BUILD.assembly(a.assembly, {})
            forms = BUILD.cache_options(path, asm, release) or {'chosen': (path, asm)}
            for form, (p, _) in forms.items():
                if getattr(a, 'shared_cache', None) not in (None, form):
                    continue
                a.assembly = p.stem
                room = build_drive_space(a, release)
                if form != 'chosen':
                    c.print('with the shared cache %s:' % form, 'quiet')
                for line in SPACE.build_drive_lines(room):
                    c.print(line, 'quiet')
                c.event('space.build_drive', need_gb=round(room['need'], 1), minimum_gb=room['minimum'],
                        size_gb=room['size'], shared_cache=None if form == 'chosen' else form)
        return 0
    preflight(c, release, cache)
    if release is not None and not release.get('installer') and not getattr(a, 'kit', None):
        # 12-03: a release without its installer Recovery stopped 8 minutes in, after the password: say it at once
        raise Stopped('this release cannot make a USB installer: it carries no installer Recovery',
                      cause='release.json has no "installer" entry (the Recovery recipes and the rows they need)',
                      untouched='nothing was downloaded or written',
                      options=['use a release that names its installer (cut by pipeline/release-cut from an assembly '
                               'with an "installer")'])
    start_header(c, release)
    image = getattr(a, 'image', None)
    if image and not a.dry_run and os.path.lexists(Path(image).expanduser()):
        raise Stopped('%s exists: choose a new name' % image, untouched='nothing was downloaded or written',
                      options=['name a new file: --image FILE', 'or move that file away first'])
    bundle = getattr(a, 'bundle', None)
    if isinstance(bundle, list):        # --bundle is repeatable for --netboot; a drive carries one image
        if len(bundle) > 1:
            raise Stopped('a drive carries one image: give --bundle once', untouched='nothing was downloaded or written')
        bundle = bundle[0] if bundle else None
    bundle = Path(bundle).expanduser().resolve() if isinstance(bundle, (str, Path)) else None
    if bundle is not None:
        # a finished image (hao build-image --here --bundle): the drive carries it instead of the kit
        try:
            STICK.bundle_check(bundle)
        except STICK.StickError as x:
            raise Stopped(str(x), untouched='nothing was downloaded or written',
                          options=['make the bundle again: hao build-image --here --bundle'])
        if getattr(a, 'folder', None) or getattr(a, 'kit', None) or getattr(a, 'build_on_drive', False):
            raise Stopped('--bundle puts a finished image on the drive: no --folder, --kit or --with-image with it',
                          untouched='nothing was downloaded or written')
    folder = Path(a.folder).expanduser().resolve() if getattr(a, 'folder', None) else None
    if folder is not None:      # HAO's contents only, for a volume made elsewhere (a NetBoot Recovery fetches it)
        if folder.exists() and (not folder.is_dir() or any(folder.iterdir())):
            raise Stopped('%s is not a new or empty folder' % folder, untouched='nothing was downloaded or written',
                          options=['name a new folder: --folder DIR'])
        image = str(folder)     # from here on it is written like an image: no root, no disk question, no erase
    if not a.dry_run and not image:
        if release is None and not getattr(a, 'kit', None):
            raise no_release(release_path)
    ask_mac(a, c, host, release)
    if not BUILD.image_profile(a) and not getattr(a, 'kit', None) and (
            getattr(a, 'model', None) or getattr(a, 'profile', None) or getattr(a, 'profile_data', None) is not None
            or getattr(a, 'opencore_folder', None)):
        BUILD.mac(a)            # a Mac without a reviewed target is composed here: it names its own assembly
    if release and not getattr(a, 'assembly', None):
        a.assembly = release_assembly(release, BUILD.image_profile(a))
    if getattr(a, 'kit', None) and not getattr(a, 'assembly', None):
        a.assembly = kit_assembly(a.kit)
    tools = None
    if getattr(a, 'build_on_drive', False):
        choose_cache(a, c, release)
        # an external SSD the Intel Mac builds macOS 27 on, then installs from: the same drive as the USB installer
        # (EFI, HAOBOOT, HAO filling the rest), large enough for the build (space.build_drive), with the disk writer
        room = build_drive_space(a, release)
        minimum = max(minimum, room['minimum'] * 10 ** 9)
        tools = ssdtools(a)
        c.item('drive  an SSD of at least %d GB: macOS 27 is built on it, then installed from it' % room['minimum'],
               'steps', ev='space.build_drive', minimum_gb=room['minimum'])
    if release:
        a.signed_release_path = release_path   # the signed release (and its .sig) is what the USB installer carries
        release_path, release = profile_release(a, release_path, release, cache)
    a.sources = input_paths(a, cache, release_path)
    if folder is not None:
        info = dict(DeviceIdentifier='folder', MediaName=str(folder), TotalSize=None)
    elif image:
        info = dict(DeviceIdentifier='image', MediaName=str(image), TotalSize=a.image_size)
    else:
        info = ask_disk(a, c, host, minimum, a.sources)
        tools = ask_with_image(a, c, release, info) or tools
    disk = DISKS.normalize(a.disk) if not image else None
    c.print('', 'quiet')
    profile, path, asm, groups = BUILD.resolve(a, c, 'create-installer')
    if folder is not None:
        c.print('Folder %s  (the USB installer\'s HAO volume only: hao, the kit, install and report)' % folder)
    else:
        if not image:
            c.event('disk', disk=disk, policy='external', size=info.get('TotalSize') or info.get('Size'))
        plan_card(c, profile, asm, groups, info, image, release, cache)
    if bundle is not None:
        need = bundle_drive_bytes(a, asm, bundle)
        size = info.get('TotalSize') or info.get('Size')
        if size and size < need:
            raise Stopped('%s is too small for this image: it needs %.1f GB' % (DISKS.label(info), need / 1e9),
                          untouched='nothing was downloaded or written', options=['use a bigger drive'])
        c.print('Image  %s  (%.1f GB, made on this Mac)' % (bundle.name, STICK.tree_bytes(bundle) / 1e9))
    if not getattr(c, 'statement_shown', False):
        BUILD.show_statement(c)             # every run, before any confirmation (owner O-2); the Plan card holds it
    if not a.dry_run and not image:
        c.print('')
        expect = dict(identity=DISKS.identity(host, disk), policy='external', minimum=minimum, sources=a.sources)
        if not c.confirm('Everything on %s will be erased.' % DISKS.label(info), disk, a.confirm, then='erase it'):
            raise Stopped('not confirmed', untouched='nothing was downloaded or written')
        a.disk_expect = expect
    make_here = bool(release and release.get('made_on_mac') and not getattr(a, 'kit', None) and bundle is None)
    if not a.dry_run:
        getattr(host, 'keep_awake', lambda: None)()     # an hour of work: "safe to walk away" (the plan card)
    if make_here and not a.dry_run:
        check_space(c, release, cache, info.get('TotalSize') or info.get('Size'))
        check_private(release_path, 'nothing was downloaded or written')    # before the erase, not after it
    parts = None
    if not a.dry_run and folder is not None:
        (folder / STICK.BUILD_DIR).mkdir(parents=True, exist_ok=True)
        a.drive_build = folder / STICK.BUILD_DIR
    elif not a.dry_run:
        # erase the drive first: the userspace images are made straight onto it
        opencore = opencore_input(a, asm)
        if image:
            made = Path(image).expanduser().resolve()
            try:
                disk = STICK.attach_image(host, made, a.image_size)
            except STICK.StickError as x:
                raise Stopped(str(x).splitlines()[0], untouched='nothing was downloaded or written',
                              options=['name a new file: --image FILE'])
            a.image_made = (made, disk)
            c.item('USB installer image %s attached as /dev/%s' % (image, disk), 'files')
        if image or not STICK.own_device(disk):
            administrator(c, host, disk)
        erase_task = c.task('Preparing the USB drive', 'quiet')
        try:
            parts = STICK.prepare(host, disk, opencore, getattr(a, 'basesystem', None),
                                  on_step=lambda text: c.event('stick.step', text=text, ok=True),
                                  expect=getattr(a, 'disk_expect', None))
        except (STICK.StickError, OSError, LP.PatchError) as x:
            erase_task.end(False)
            raise Stopped('erasing the USB drive failed', cause=str(x).splitlines()[0], options=[REPORT],
                          untouched='nothing was downloaded')
        erase_task.drop()
        a.drive_erased = True
        a.drive_build = Path(parts[STICK.KIT_NAME][1]) / STICK.BUILD_DIR
    c.steps(len(STEPS))
    if a.dry_run:
        c.step(STEPS[0], plan=True)
    else:
        c.event('step.start', step=STEPS[0], index=1, of=3)
    if getattr(a, 'kit', None):
        c.item('the kit is given (--kit): it holds every input, nothing is downloaded', ev='download.plan', files=0)
    elif release is None:
        c.item('no release.json beside hao: the files to download are not known here', ev='download.plan', files=None)
    else:
        download(c, release_path, cache, acquire or runpy.run_path(str(ACQUIRE)), a.dry_run)
    if a.dry_run:
        c.step(STEPS[1], plan=True)
    else:
        c.event('step.start', step=STEPS[1], index=2, of=3)
    shown = BUILD.model_name(BUILD.shown_model(profile))
    prepared = '%d fixes for %s%s' % (sum(len(v) for v in groups.values()), 'the ' if shown.startswith('Mac') else '',
                                      shown)
    c.event('packs', text=prepared, ok=not a.dry_run, packs=profile['packs'])
    if a.dry_run:
        c.item(prepared)
    else:
        c.print('[2/3] Prepare  ' + prepared + '  ' + c.ok, 'quiet')
    for pack, names in groups.items():
        c.item('%s %d recipes' % (c.paint('bold', '%-22s' % pack), len(names)), 'files')
    if not a.dry_run:
        c.event('step.start', step=STEPS[2], index=3, of=3)
        c.build_task = c.task('[3/3] Build', 'quiet')
        # what the wide dashboard's header names: the Mac, the macOS it gets, the volume whose free space it shows
        c.target_model = BUILD.model_name(BUILD.shown_model(profile))
        c.macos_line = BUILD.macos_name(asm['golden_build'])
        c.space_path = str(existing(cache))
        # the last build step's origin: the drive by its name (an image file by its file name)
        c.build_task.drive_label = (Path(str(info.get('MediaName'))).name if image else
                                    str(info.get('MediaName') or DISKS.label(info)))[:20]
        a.drive_label = None if image else DISKS.label(info)
        c.heartbeat = 2 if c.animate else 30
    if make_here and not a.dry_run:
        if parts is not None:
            try:
                STICK.check_mounts(host, disk, parts)    # the images go straight onto HAO: it must still be the drive
            except STICK.StickError as x:
                raise Stopped('the USB drive changed while hao was working', cause=str(x), options=[REPORT],
                              untouched='nothing more was written')
        make_rows(a, c, release_path, cache, a.drive_build)
    if a.dry_run:
        c.step(STEPS[2], plan=True)
        c.item('prepare %s with startup files and the macOS installer'
               % (disk or 'the image'))
        c.done('dry run: nothing was downloaded or written')
        return 0
    kit = prepare_kit(a, c, path) if bundle is None else None
    a.kit_dir = kit
    basesystem, opencore = stick_inputs(a, asm)
    record = dict(created=datetime.datetime.now().isoformat(timespec='seconds'), model=profile['model'],
                  target=asm['target'], assembly=BUILD.assembly_ref(path), golden_build=asm['golden_build'],
                  donor_build=asm['donor_build'], basesystem=Path(basesystem).name,
                  hao_commit=BUILD.release_of()[1],      # the install record names it (a dev drive has no git)
                  unproven=list(getattr(a, 'unproven_reasons', None) or []),   # its install launcher passes --unproven
                  build_on_drive=bool(tools))                                 # and --build-on-drive
    if getattr(a, 'image_profile', None):
        record['profile'] = a.image_profile
    if folder is not None:
        try:
            rec = STICK.write_kit(folder, kit, TOP, signed_release(a, release_path) if release else None, record,
                                  ssdtools=tools)
        except (STICK.StickError, OSError, LP.PatchError) as x:
            raise Stopped('writing the folder failed', cause=str(x).splitlines()[0], options=[REPORT])
        c.item('%s  hao, the kit (%.1f GB), install and report; checked file by file' % (folder, rec['kit_bytes'] / 1e9),
               'steps', ok=True)
        c.event('stick.written', stick=rec)
        left = finish_kit(a, c, kit) + [STICK.CUSTODY]
        c.build_task.on_tick = None
        c.build_task.total = None
        c.build_task.tail = ''
        c.build_task.end(True)
        c.done('USB installer contents written to %s (a volume with these files at its root installs as the USB '
               'installer does: ./install)' % folder, more=left)
        return 0
    estimate = getattr(c.build_task, 'build_estimate', None)
    if estimate and estimate['total']:
        staging, write = estimate.get('reserve') or [1, 1]   # reference minutes; `kit` stays the kit's path
        completed = estimate['total'] + staging      # this Mac's pace so far, applied to the drive's share
        estimate.update(done=completed, count=0, fraction=0, writing=True,
                        finish_at=c.clock() + (c.clock() - estimate['started']) * write / completed)
        c.build_task.on_tick()
    else:
        c.build_task.total = None
        c.build_task.update(tail='writing and checking the USB installer')
    import progress as PROG
    began = c.clock()
    if estimate:
        PROG.plan_mark(c, estimate, 'write', 'running')
    redraw = getattr(c.build_task, 'on_tick', None)   # the build view's redraw; preparing the Recovery replaces it

    def drawing():
        # back to the build view once the Recovery is prepared: the running drive step, its "doing now" and the time
        if estimate and redraw:
            estimate['sub'] = None             # the last child's byte count is not the drive's
            c.build_task.on_tick = redraw
            if estimate.get('total'):
                redraw()

    def on_step(text):
        # the drive's own steps: the running step's "doing now" line, each kept as an event
        c.event('stick.step', text=text, ok=True)
        for st in (estimate or {}).get('plan') or ():
            if st['key'] == 'write':
                st['doing'] = ' '.join(str(text).split())[:66]
        c.build_task.update()
    try:
        with installer_recovery(c, host, basesystem, asm=asm) as (prepared_recovery, boot_assets, kexts):
            drawing()
            rec = STICK.write(host, disk, prepared_recovery, opencore, kit, TOP,
                              release=signed_release(a, release_path) if release else None,
                              record=record, on_step=on_step,
                              parts=parts, boot_assets=boot_assets, ssdtools=tools, kexts=kexts, bundle=bundle)
    except (STICK.StickError, OSError, LP.PatchError) as x:
        raise Stopped('writing the USB installer failed', cause=str(x).splitlines()[0],
                      why='the USB drive is erased and incomplete; it will not start',
                      options=['run the same command again: it starts from an empty USB drive; the downloads are kept',
                               REPORT])
    finally:
        if image:
            host.run(['hdiutil', 'detach', '/dev/' + disk], check=False, timeout=300)
    a.image_made = None          # written: the image is the user's now
    if estimate:
        PROG.plan_mark(c, estimate, 'write', 'done', seconds=c.clock() - began)
    c.event('stick.written', stick=rec)
    left = finish_kit(a, c, kit) if kit is not None else []
    c.build_task.on_tick = None
    c.build_task.total = None
    c.build_task.tail = ''
    c.build_task.end(True)
    if image:
        card = done_card(c, a, profile, release, image=image)
        c.done('USB installer image written: %s' % image, disk=disk, more=left + plain_done(card), card=card)
        return 0
    # the writer leaves the stick unmounted; eject it, so the last line can say it may be unplugged
    ejected = host.run(['diskutil', 'eject', '/dev/' + disk], check=False, timeout=300).returncode == 0
    card = done_card(c, a, profile, release, drive=getattr(a, 'drive_label', None) or disk, ejected=ejected)
    c.done('the USB installer is ready%s' % (
               ' and ejected: you can unplug it' if ejected else
               ' (it could not be ejected: eject it in Finder before unplugging)'), disk=disk, ejected=ejected,
           more=left + plain_done(card), card=card)
    return 0


def next_steps(model):
    """What to do on the Mac the installer is for, as README.md's install steps say it (card and plain alike)."""
    short = BUILD.model_name(model).split(' (')[0]
    return ['Plug the USB drive into the %s, with its power adapter.' % short,
            'Hold Option while it starts, and choose EFI Boot. The installer opens by itself.',
            'Choose the internal disk and confirm: it is erased. Installing takes several hours (it rebuilds the '
            'shared cache); the Mac then restarts into Setup Assistant.']


def done_card(c, a, profile, release, image=None, drive=None, ejected=False):
    """The end of create-installer (Console.done's card): what was made and for which Mac, the next steps there, the
    custody advice, then a receipt of what was made and checked."""
    model = BUILD.shown_model(profile)
    name = BUILD.model_name(model)
    sub = '%s for the %s' % (BUILD.macos_name((release or {}).get('golden_build')), name)
    rows = []
    if release:
        rows.append(('Release', '%s · %s' % (release.get('version') or release.get('release') or '',
                                             'not signed (developer preview)' if release.get('unsigned') else 'signed')))
    if image:
        rows.append(('Image', str(image)))
        steps, head = ['Write it to a USB drive of 64 GB or more, or start a virtual machine from it.'], 'Next'
    else:
        rows.append(('Drive', '%s · %s' % (drive, 'ejected: you can unplug it' if ejected else
                                           'eject it in the Finder before unplugging')))
        steps, head = next_steps(model), 'Next, on the %s' % name.split(' (')[0]
    rows.append(('Time', console_elapsed(c.clock() - c.started)))
    title = '%s  %s' % (c.ok, c.paint('bold', 'The USB installer image is ready' if image else
                                      'The USB installer is ready'))
    return dict(title=title, sub=sub, steps_title=head, steps=steps, notes=[STICK.CUSTODY], rows=rows,
                footer='Something wrong later?  %s writes a file to attach to an issue.' % c.paint(
                    'bold', '%s report' % (launcher() or 'hao')))


def plain_done(card):
    """The card's content as plain lines (piped output, --quiet, the log): the same steps, in the same words."""
    out = [card['sub'], '%s:' % card['steps_title']]
    out += ['  %d  %s' % (i, step) for i, step in enumerate(card['steps'], 1)]
    card['plain'] = out + card['notes']     # Console.done leaves these out under the card, which shows them itself
    return card['plain']


def console_elapsed(seconds):
    import console_ui
    return console_ui.elapsed(seconds)


def bundle_drive_bytes(a, asm, bundle):
    """What a drive carrying BUNDLE needs: the bundle, and HAOBOOT as stick.partition makes it (stick.boot_mb of this
    target's Recovery and OpenCore), with the slack the HAO volume's own structures take (one percent)."""
    basesystem, opencore = stick_inputs(a, asm)
    boot = STICK.boot_mb(Path(basesystem).stat().st_size, Path(opencore).stat().st_size) * STICK.MB
    return int((STICK.tree_bytes(bundle) + STICK.tree_bytes(TOP / 'tools' / 'hao')) * 1.01) + boot


def finish_kit(a, c, kit):
    """After the drive is written and its kit checked file by file (stick.verify_kit): remove the kit staged on this
    Mac (its folder WORK/stage; the record stays), unless --keep-kit or the kit was given with --kit. Returns the
    summary lines."""
    if getattr(a, 'kit', None):
        return []
    stage = Path(kit).parent
    if stage.name != 'stage' or not (stage / 'share' / 'kit.json').is_file():
        return []
    if getattr(a, 'keep_kit', False):
        c.event('kit.kept', path=str(stage))
        return ['The staged kit stays on this Mac (--keep-kit): %s' % stage]
    before = shutil.disk_usage(stage).free        # what removing it frees: clones and hard links of the store free little
    shutil.rmtree(stage, ignore_errors=True)
    if stage.exists():
        c.warning('the staged kit could not be removed: %s' % stage)
        return ['The staged kit is still on this Mac: %s' % stage]
    freed = max(0, shutil.disk_usage(stage.parent).free - before)
    c.event('kit.removed', path=str(stage), freed=freed)
    c.item('removed the staged kit from this Mac (the USB installer has it)', 'files', ok=True)
    return []


def input_paths(a, cache, release_path):
    """Every place create-installer reads from or works in, as existing paths (a path not made yet: its nearest
    existing folder; a link: where it points too): the drive that holds any of them is never erased."""
    out = []
    for p in [TOP, cache, release_path] + [getattr(a, k, None) for k in ('kit', 'basesystem', 'opencore', 'work')]:
        if not p:
            continue
        p = Path(p).expanduser()
        for q in (p, p.resolve()):
            while not q.exists() and q != q.parent:
                q = q.parent
            if str(q) not in out:
                out.append(str(q))
    return out


def lock_path(*argv):
    """pipeline/lock.py path ...: an input row's file, hash-checked."""
    r = subprocess.run([sys.executable, '-I', str(TOP / 'pipeline' / 'lock.py'), 'path'] + [str(x) for x in argv],
                       stdout=subprocess.PIPE, stderr=subprocess.PIPE)
    if r.returncode:
        raise Stopped('a file the installer needs is missing or damaged', cause=r.stderr.decode(errors='replace').strip()[:300],
                      untouched=NOT_TOUCHED)
    return Path(r.stdout.decode().strip())


def opencore_input(a, asm):
    """--opencore, else the target's esp row when this store has it, else None (the kit's own ESP is used later)."""
    if getattr(a, 'opencore', None):
        return Path(a.opencore).expanduser().resolve()
    try:
        return lock_path(BUILD.target_file(asm), 'esp')
    except Stopped:
        return None


def kit_esp_tar(kit, work):
    """The ESP the kit's install writes (golden-run's build-efi.py from pinned OCLP resources: EFI/OC and the
    Bootstrap), as a tar for the stick: a fresh Mac has no harvested esp row."""
    import tarfile
    esp = Path(kit) / 'assembly-source' / 'esp'
    if not (esp / 'EFI' / 'OC' / 'config.plist').is_file():
        return None
    out = Path(work) / 'kit-esp.tar'
    out.parent.mkdir(parents=True, exist_ok=True)
    with tarfile.open(out, 'w') as t:
        t.add(esp, arcname='.')
    return out


def stick_inputs(a, asm):
    """(BaseSystem.dmg, the target's ESP tar): --basesystem or the donor build's stock Tahoe BaseSystem (row
    tahoe_basesystem, made on the Mac by donor-inputs); the ESP row
    of targets/TARGET.json (OpenCore as OCLP installs it on that model)."""
    basesystem = getattr(a, 'basesystem', None)
    if basesystem:
        basesystem = Path(basesystem).expanduser().resolve()
    else:
        basesystem = lock_path(TOP / 'pipeline' / 'inputs' / asm['donor_build'], 'tahoe_basesystem')
    if not basesystem.is_file():
        raise Stopped('no BaseSystem.dmg at %s' % basesystem, untouched=NOT_TOUCHED)
    if getattr(a, 'opencore', None):
        opencore = Path(a.opencore).expanduser().resolve()
        if not opencore.is_file():
            raise Stopped('no OpenCore ESP file at %s' % opencore, untouched=NOT_TOUCHED)
        return basesystem, opencore
    opencore = opencore_input(a, asm)
    if opencore is None and getattr(a, 'kit_dir', None):
        opencore = kit_esp_tar(a.kit_dir, Path(a.kit_dir).parent)
    if opencore is None:
        raise Stopped('the startup files (OpenCore) for this Mac are missing from the release',
                      untouched='the USB drive is erased and holds no installer yet')
    return basesystem, opencore


def kit_assembly(kit):
    """The assembly a staged kit was made from (kit.json), or None."""
    try:
        return json.loads((Path(kit).expanduser() / 'kit.json').read_text()).get('assembly')
    except (OSError, ValueError):
        return None


def link_on_target(a):
    """Whether hao install links the kernel collections on the target (the default, the release path) rather than
    the kit carrying prelinked ones (--prelinked, development: they come from a builder-VM build)."""
    return not getattr(a, 'prelinked', False)


def prepare_kit(a, c, path, run=subprocess.call):
    """The kit the stick carries: --kit, else staged now (golden-run --stage-kit) from the checkout's store."""
    if getattr(a, 'kit', None):
        kit = Path(a.kit).expanduser().resolve()
    else:
        work = Path(getattr(a, 'work', None) or BUILD.BUILDS / datetime.datetime.now().strftime('%Y%m%d-%H%M%S')).resolve()
        cmd = [sys.executable, '-I', str(TOP / 'pipeline' / 'golden-run'), str(path), '--stage-kit'] + (
            ['--link-on-target'] if link_on_target(a) else []) + (
            [] if getattr(a, 'cryptex_cache', False) else ['--no-cryptex-cache']) + [
               '--work', str(work / 'stage'), '--record', str(work / 'record')]
        c.event('command', argv=cmd)
        c.item('prepare the kit  ' + c.paint('dim', str(work / 'stage' / 'share')), 'files')
        drive = getattr(a, 'drive_build', None)
        env = dict(os.environ, KIT_ON_DRIVE=str(Path(drive).resolve()),
                   HAO_DISK_FLOOR_GB=os.environ.get('HAO_DISK_FLOOR_GB', '1')) if drive else None
        if (run(cmd, env=env) if env else run(cmd)):
            raise Stopped('preparing the installation files failed',
                          options=['the details are in %s' % (work / 'record'), REPORT],
                          untouched=NOT_TOUCHED)
        kit = work / 'stage' / 'share'
    if not (kit / 'kit.json').is_file():
        raise Stopped('%s holds no installation files (no kit.json)' % kit, untouched=NOT_TOUCHED)
    prelinked = prelinked_kc(kit)
    if prelinked is None and link_on_target(a):
        c.item('kit  %s  (kernel collections linked by the install, as root)' % c.paint('dim', str(kit)), 'files',
               ok=True)
        return kit
    if prelinked is None:
        raise Stopped('the kit has no prelinked kernel collections (--prelinked)',
                      why='--prelinked asks for collections linked in advance, and this kit has none',
                      options=['leave out --prelinked: hao install then links them on the target Mac',
                               'or build this image once in the builder VM (hao build-image, or golden-run ASSEMBLY '
                               '--repo REPO): it stores them, and a kit staged afterwards carries them',
                               'the kit record names the key it looked for: %s' % (kit.parent.parent / 'record')],
                      untouched=NOT_TOUCHED)
    c.item('kit  %s  (kernel collections prelinked, key %s)' % (c.paint('dim', str(kit)), prelinked['key']),
           'files', ok=True)
    return kit


def prelinked_kc(kit):
    """The kit's prelinked/prelinked.json of darwin27-kernel (pipeline/prelinked_kc.py), or None."""
    for found in sorted(Path(kit).glob('hooks/*darwin27-kernel/prelinked/prelinked.json')):
        return json.loads(found.read_text())
    return None
