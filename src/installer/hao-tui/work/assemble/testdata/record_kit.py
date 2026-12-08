"""Writes kit/: a kit.json made by pipeline/kit.py from golden-run's own configuration, and what kit.py renders from
it for each kind of run. The Go renderer has to write the same bytes (kit_test.go).

    python3.14 -I -B work/assemble/testdata/record_kit.py     (from src/installer/hao-tui)
"""
import json
from pathlib import Path
import runpy
import tempfile

HERE = Path(__file__).resolve().parent
TOP = HERE.parents[5]
KIT = runpy.run_path(str(TOP / 'pipeline/kit.py'))
RUN = runpy.run_path(str(TOP / 'pipeline/golden-run'))
ROWS = [('oclp-hook', 'darwin27-kernel'), ('oclp-hook', 'golden-gate-userspace'), ('oclp-hook', 'selectors'),
        ('post', 'hao-opencore')]
RECIPE = dict(size_bytes=80, name='GG', golden_build='26B131', donor_build='25G342', target='mbp92')
LOCAL = '/Volumes/builder-work-x/job'
IDENTITY = dict(media='Fixture SSD', size=500 * 10 ** 9, bus='SATA', path='IODeviceTree:/PCI0@0/SATA@1F,2/PRT0@0/PMP@0',
                partitions=['C0DE-0002', 'E5A1-0001'])
RENDERS = {
    'image': [],
    'disk': ['--disk', 'disk9', '--confirm-disk', 'disk9', '--disk-identity', 'IDENTITY'],
    'external': ['--disk', '/dev/disk9', '--confirm-disk', 'disk9', '--external'],
    'finish': ['--finish', 'firmlinks,snapshot'],
    'nocache': ['--no-cryptex-cache'],
}


def main():
    out = HERE / 'kit'
    with tempfile.TemporaryDirectory() as folder:
        root = Path(folder) / 'share'
        (root / 'kdk/KDK_25.kdk').mkdir(parents=True)
        (root / 'patches.txt').write_text(''.join(s + ' ' + n + ' input\n' for s, n in ROWS))
        for i, (stage, name) in enumerate(ROWS, 1):
            path = root / ('hooks' if stage == 'oclp-hook' else 'post') / ('%02d-%s' % (i, name))
            path.mkdir(parents=True)
            (path / ('apply.sh' if stage == 'post' else 'kc-hook.sh')).touch()
        config = RUN['guest_config'](RECIPE, root, LOCAL, overlays=True, cryptex_cache=True)
        kit = KIT['template'](config, 'mbp92-26B131', RUN['GUEST'], LOCAL)
        (out / 'kit.json').write_text(json.dumps(kit, indent=1) + '\n')
        (out / 'identity.json').write_text(json.dumps(IDENTITY) + '\n')
        for name, options in RENDERS.items():
            options = [str(out / 'identity.json') if o == 'IDENTITY' else o for o in options]
            target = out / ('render-%s.json' % name)
            config = KIT['render'](kit, '/Volumes/HAO/kit', '/Volumes/Work/hao', **arguments(options))
            target.write_text(json.dumps(config, indent=2) + '\n')


def arguments(options):
    a = {}
    it = iter(options)
    for o in it:
        if o == '--disk':
            a['disk'] = next(it)
        elif o == '--confirm-disk':
            a['confirm_disk'] = next(it)
        elif o == '--disk-identity':
            a['disk_identity'] = json.loads(Path(next(it)).read_text())
        elif o == '--external':
            a['disk_policy'] = 'external'
        elif o == '--finish':
            a['finish'] = [k for k in next(it).split(',') if k]
        elif o == '--no-cryptex-cache':
            a['cryptex_cache'] = False
    return a


if __name__ == '__main__':
    main()
