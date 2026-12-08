"""The disk space making the USB installer needs, stage by stage (`hao create-installer --plan`; owner, 2026-11-16:
"figure out what the minimum required space at any given time is").

At each stage, what must exist on this Mac and on the USB drive: the downloads and our assets (sizes from release.json),
the IPSW's disk images, streamed straight onto the drive (release.json's IPSW pins), and the rows made on this Mac
(sizes measured, tools/hao/data/space-plan.json). The IPSW and the installer are read by range, never stored. Each
work tree is deleted once the rows made from it check. The peak is the largest stage; create-installer refuses before
writing anything when this Mac's free space or the drive is smaller.
"""
import json
from pathlib import Path

DATA = Path(__file__).resolve().parents[1] / 'data' / 'space-plan.json'
GB = 1e9


def load():
    return json.loads(DATA.read_text())


def to_fetch(release, cache=None):
    """(files, bytes) still to download for RELEASE into CACHE, as acquire fetches them: each download that is not
    streamed and each asset but the bootstrap, present when CACHE/sha256/SHA256 holds it at its pinned size; an asset
    that comes out of the release's bundle needs the whole bundle once (12-03: a dry run said "nothing" while one
    member was missing, and the real run then needed the 150 MB bundle)."""
    def here(x):
        p = Path(cache) / 'sha256' / str(x.get('sha256')) if cache is not None else None
        return bool(p) and p.is_file() and p.stat().st_size == x.get('size')
    bundle = release.get('bundle') or {}
    files, size, need_bundle = 0, 0, False
    for x in [x for x in release.get('downloads', []) if not x.get('stream')] + \
            [a for a in release.get('assets', []) if a.get('role') != 'bootstrap']:
        if here(x):
            continue
        if x.get('bundle') and x.get('bundle') == bundle.get('file'):
            need_bundle = True                                   # it comes out of the bundle: counted once, below
            continue
        files, size = files + 1, size + int(x.get('size') or 0)
    if need_bundle and not here(bundle):
        files, size = files + 1, size + int(bundle.get('size') or 0)
    return files, size


def plan(release, cache=None, data=None):
    """{'stages': [(name, mac GB, drive GB, what)], 'mac_peak', 'drive_need', 'download', 'read_by_range'}."""
    d = data or load()
    m = d['measured']
    downloads = [x for x in release.get('downloads', []) if not x.get('stream')]
    streamed = [x for x in release.get('downloads', []) if x.get('stream')]
    assets = release.get('assets', [])

    fetch_files, fetch_bytes = to_fetch(release, cache)
    fetched = fetch_bytes / GB
    kept = sum(x['size'] for x in downloads + assets) / GB
    images = 0.0
    for x in streamed:
        images += sum(i['size'] for i in (x.get('pins') or {}).get('images', {}).values()) / GB
    images = images or 23.7                      # a release without IPSW pins: the 26B131 images
    read = m['ipsw_read_gb'] + m['installer_read_gb'] if streamed else 0.0
    stages = []
    mac = kept
    stages.append(('download', mac, 0.0, 'Apple\'s small files, OCLP, OpenCore, Python, our assets (%.1f GB to fetch)'
                   % fetched))
    mac += m['place_unpack_gb']
    stages.append(('place', mac, 0.0, 'our assets unpacked where the rows read them; the rest APFS clones'))
    drive = images
    stages.append(('userspace', mac + m['scratch_gb'], drive, 'the IPSW\'s System, Rosetta and cryptex images; each '
                   'encrypted one is checked on the drive, then decrypted onto it'))
    mac += m['made_small_gb']
    stages.append(('IPSW rows', mac + m['metallib_work_gb'], drive, 'kernel, Metal libraries (from the images on the '
                   'drive), OCLP hardware, Python packages'))
    stages.append(('donors', mac + m['donor_tree_gb'] + m['donor_rows_gb'] + m['donor_scratch_gb'] + m['scratch_gb'],
                   drive,
                   'one x86_64 pass over the installer, read by range; its tree is deleted after'))
    mac += m['donor_rows_gb']
    # pipeline/stages/inputs.sh stages a row on the drive (KIT_ON_DRIVE) as a checked copy beside it (lock.py stage:
    # cp -c). HAO is Mac OS Extended, which has no clones: cp copies, so the images are on the drive twice until the
    # writer moves the copy into the kit and deletes the originals (56 GB measured at this peak, 2026-12-01)
    staged = drive + images + m['kit_rest_drive_gb']
    stages.append(('kit', mac + m['kit_stage_mac_gb'], staged, 'the kit staged on this Mac; on the drive the images '
                   'and their checked copy (Mac OS Extended copies: no clones)'))
    stages.append(('startup', mac + m['kit_stage_mac_gb'] + d.get('recovery_work_gb', 3.0), staged,
                   'a private writable Recovery copy and its compressed automatic-startup image'))
    drive += m['kit_rest_drive_gb'] + m['hao_folder_gb'] + d['boot_partition_gb']
    stages.append(('write', mac + m['kit_stage_mac_gb'], staged + m['hao_folder_gb'] + d['boot_partition_gb'],
                   'OpenCore and the Recovery, hao and the kit onto the drive; then the checked images are moved into '
                   'the kit and the originals deleted'))
    stages.append(('after', mac, drive, 'the staged kit removed from this Mac (--keep-kit keeps it); downloads and '
                   'made rows kept for the next run'))
    return dict(stages=stages, mac_peak=max(s[1] for s in stages), drive_need=max(s[2] for s in stages),
                download=fetched, download_files=fetch_files, download_bytes=fetch_bytes, read_by_range=read, margin=d['margin_gb'], drive_fraction=d['drive_free_fraction'],
                install_cache_rebuild=bool(release.get('install_cache_rebuild')))


def problems(p, mac_free_bytes, drive_bytes=None):
    """What stops the run before it writes anything: too little free space here, or a drive too small."""
    out = []
    need = p['mac_peak'] + p['margin']
    if mac_free_bytes / GB < need:
        out.append('this Mac has %.1f GB free; making the USB installer needs %.1f GB at its peak (%.1f + %.0f margin)'
                   % (mac_free_bytes / GB, need, p['mac_peak'], p['margin']))
    if drive_bytes is not None and drive_bytes * p['drive_fraction'] / GB < p['drive_need']:
        out.append('the USB drive holds %.1f GB; the installer needs %.1f GB (a %d GB drive or larger)' % (
            drive_bytes / GB, p['drive_need'], drive_size_gb(p)))
    return out


CACHE_REBUILD = Path(__file__).resolve().parents[3] / 'pipeline' / 'cache-rebuild' / '26B131.json'


def install_disk(cache_rebuild=CACHE_REBUILD, data=None, rebuild=True):
    """The internal disk hao install needs, in GB: {installed, rebuild, peak, margin, minimum}. During the install the
    disk holds the new system (installed_gb) and, when the shared cache is rebuilt (REBUILD; hao build-image's
    question), the rebuild: it refuses to start with less than its spec's space_bytes free, and installs the family
    (family_gb) only with its inventory's install_space_bytes free. The peak is the system plus the larger of the two
    (with Apple's shared cache, the system alone); the minimum adds margin_gb and rounds up to 10 GB."""
    d = (data or load())['install_disk']
    installed = sum(d['installed_gb'].values())
    spec = json.loads(Path(cache_rebuild).read_text())
    inputs = json.loads(Path(cache_rebuild).with_name(Path(cache_rebuild).stem + '-inputs.json').read_text())
    work = max(spec['space_bytes'] / GB, d['family_gb'] + inputs['install_space_bytes'] / GB)
    peak = installed + (work if rebuild else 0.0)
    minimum = -(-(peak + d['margin_gb']) // 10) * 10
    return dict(installed=installed, rebuild=work, peak=peak, margin=d['margin_gb'], minimum=int(minimum))


def build_drive(release=None, image_bytes=None, cache_rebuild=CACHE_REBUILD, data=None, rebuild=True):
    """The external SSD the installer builds macOS 27 on (create-installer --with-image; the single-laptop way in),
    in GB. The drive holds the USB installer (EFI, the Recovery, hao and the kit: plan()'s drive need, or with no
    release the same measured parts), then during the build, on its HAO volume: the image file the assembly writes
    (golden-image.py's ImageTarget: the assembly's size_bytes, never less than install_disk's minimum, because the
    shared cache is rebuilt and checked inside it unless REBUILD is false; Mac OS Extended allocates the whole file),
    the assembler's own copies (measured: local_work_gb) and the bundle made from the image (measured: the beta
    image's data chunks, uncompressed in the Recovery, whose Python has no zstd). Returns {parts: [(name, GB, what)],
    on_drive (free space the build needs on HAO when it starts), need, minimum (rounded up to 10 GB), size (the drive
    size to buy)}."""
    d = data or load()
    b = d['build_drive']
    disk = install_disk(cache_rebuild, d, rebuild)
    image = max((image_bytes or 0) / GB, disk['minimum'])
    if release is not None:
        installer = plan(release, data=d)['drive_need']
    else:
        m = d['measured']
        installer = 23.7 + m['kit_rest_drive_gb'] + m['hao_folder_gb'] + d['boot_partition_gb']
    parts = [('installer', installer, 'OpenCore, the Recovery, hao and the kit, as on the USB installer'),
             ('efi', b['efi_gb'], 'the EFI partition every GPT disk has'),
             ('image', image, 'the macOS 27 image built on the drive' + (', with room to rebuild the shared cache in it'
                                                                          if rebuild else '')),
             ('work', b['local_work_gb'], 'the build\'s own copies of its tools'),
             ('bundle', b['bundle_gb'], 'the image packaged for installing, made before the image file is removed')]
    on_drive = image + b['local_work_gb'] + b['bundle_gb'] + b['margin_gb']
    need = sum(x[1] for x in parts) + b['margin_gb']
    minimum = int(-(-need // 10) * 10)
    size = MINIMUM_DRIVE_GB
    while size * d['drive_free_fraction'] < minimum:
        size *= 2
    return dict(parts=parts, on_drive=on_drive, need=need, margin=b['margin_gb'], minimum=minimum, size=size)


def build_drive_lines(p):
    out = ['%-10s %8s  %s' % ('part', 'drive', 'what')]
    for name, gb, what in p['parts']:
        out.append('%-10s %5.1f GB  %s' % (name, gb, what))
    out.append('the drive needs %.1f GB with a %.0f GB margin: at least %d GB (a %d GB SSD or larger)'
               % (p['need'], p['margin'], p['minimum'], p['size']))
    return out


MINIMUM_DRIVE_GB = 64      # what create-installer accepts (installer.STICK_GB; disks refuses under 60 * 10^9 bytes):
                           # up to 41 GB is written when the userspace images are copied from this Mac's store


def drive_size_gb(p):
    """The drive size to ask for: the smallest size sold (64, 128, ...) that holds the installer, never below what
    create-installer accepts."""
    size = MINIMUM_DRIVE_GB
    while size * p['drive_fraction'] < p['drive_need']:
        size *= 2
    return size


def lines(p):
    out = ['%-10s %8s %8s  %s' % ('stage', 'this Mac', 'drive', 'what is on disk')]
    for name, mac, drive, what in p['stages']:
        out.append('%-10s %6.1f GB %5.1f GB  %s' % (name, mac, drive, what))
    out.append('peak: %.1f GB on this Mac (plus a %.0f GB margin), %.1f GB on the USB drive (a %d GB drive or larger); '
               '%.1f GB downloaded, %.1f GB read by range from Apple\'s IPSW and installer'
               % (p['mac_peak'], p['margin'], p['drive_need'], drive_size_gb(p), p['download'], p['read_by_range']))
    if p.get('install_cache_rebuild'):
        out.append('On the target during install: shared-cache rebuild needs 55 GB free scratch space; '
                   'this can take several hours on the target Mac.')
    return out
