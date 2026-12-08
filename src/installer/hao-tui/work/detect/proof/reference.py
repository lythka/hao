#!/usr/bin/env python3.14
"""What the Python says, for work/detect's comparison (reference_test.go): run as

  python3.14 -I -B reference.py TOP RELEASE.json OUT

TOP is a hao tree, RELEASE.json a release, OUT a new folder. It writes OUT/reference.json: for every model of OCLP's
table and a few that are not in it, what compose.py composes, fits and would write; what chosen.py answers for each
kind of choice, with the release as it is and with variants of it; what detect.py reads from the test suite's fake
Macs and what follows for each; and what safety.others_can_change says about a few folders made here. Files are named
by their SHA256. Nothing of the Mac it runs on is read.
"""
import base64
import hashlib
import json
import os
from pathlib import Path
import subprocess
import sys

TOP, RELEASE, OUT = Path(sys.argv[1]).resolve(), Path(sys.argv[2]).resolve(), Path(sys.argv[3]).resolve()
sys.path.insert(0, str(TOP / 'tools' / 'hao' / 'src'))
sys.path.insert(0, str(TOP / 'tools' / 'hao' / 'tests'))
import builder as BUILD  # noqa: E402
import chosen as CHOSEN  # noqa: E402
import compose as C  # noqa: E402
from console import Stopped  # noqa: E402
import detect as D  # noqa: E402
import safety as SAFE  # noqa: E402
from test_cli import FakeMac, LAPTOP_PCI, pci  # noqa: E402

GiB = 1 << 30


def sha(data):
    return hashlib.sha256(data).hexdigest()


def tree(root):
    root = Path(root)
    return {str(p.relative_to(root)): sha(p.read_bytes()) for p in sorted(root.rglob('*')) if p.is_file()} \
        if root.is_dir() else {}


def composed(r):
    out = {k: r.get(k) for k in ('name', 'support', 'packs', 'deferred', 'notes', 'overlay', 'base')}
    out.update(target=sha(r['target_bytes']), profile=sha(r['profile_bytes']), verdict=C.verdict(r),
               kept=(r['target'].get('composed') or {}).get('kept'))
    return out


def compose_case(root, name, **kw):
    try:
        r = C.compose(**kw)
    except C.ComposeError as x:
        return {'error': str(x)}
    out = {'composed': composed(r)}
    f = C.fit(r)
    out['fitted'] = composed(f)
    if f['support'] in ('composed', 'partial'):
        asm = C.materialize(f, root=root / name, replace=True)
        out['assembly'] = str(asm.relative_to(root / name / f['name']))
        out['files'] = tree(root / name / f['name'])
    return out


def place(text, composed_root):
    return text.replace(str(composed_root), '{COMPOSED}').replace(str(TOP), '{TOP}')


def chosen_case(release, kind, name, root, host=None):
    os.environ['HAO_COMPOSED'] = str(root)
    try:
        got = CHOSEN.choose(str(release), kind, name, host)
    except Stopped as x:
        return {'stop': {'what': place(x.what, root), 'why': place(x.why or x.cause or '', root),
                         'left': x.untouched or '', 'options': [place(o, root) for o in x.options]}}
    except Exception as x:      # chosen.py ends with a traceback: the app says "could not be found out"
        return {'crash': '%s: %s' % (type(x).__name__, x)}
    view = json.dumps(got['release'])
    return {'assembly': place(got['assembly'], root), 'target': place(got['target'], root), 'set': place(got['set'], root),
            'skip': got['skip_optional'], 'release': sha(view.encode()), 'release_bytes': len(view),
            'profile': got['release'].get('profile'), 'record': {k: (place(v, root) if isinstance(v, str) else v)
                                                                for k, v in got['record'].items()},
            'files': tree(root)}


class Recorded:
    """A fake Mac that keeps what it was asked and what it said, so that Go's fake says the same."""

    def __init__(self, mac):
        self.mac, self.said = mac, []

    def run(self, argv, check=True, timeout=120):
        try:
            r = self.mac.run(argv, check=check, timeout=timeout)
        except Exception:
            self.said.append({'argv': [str(a) for a in argv], 'fails': True})
            raise
        self.said.append({'argv': [str(a) for a in argv], 'out': base64.b64encode(r.stdout).decode()})
        return r

    def __getattr__(self, name):
        return getattr(self.mac, name)


class Mac(FakeMac):
    """test_cli's fake Mac with a firmware vendor and its own processor."""

    def __init__(self, firmware='Apple', features=None, leaf7=None, cpu=None, **kw):
        super().__init__(**kw)
        self.firmware, self.features, self.leaf7, self.cpu = firmware, features, leaf7, cpu

    def answer(self, argv):
        if argv[:2] == ['sysctl', '-n']:
            if argv[2] == 'machdep.cpu.features' and self.features is not None:
                return self.features.encode() if self.features else None
            if argv[2] == 'machdep.cpu.leaf7_features' and self.leaf7 is not None:
                return self.leaf7.encode() if self.leaf7 else None
            if argv[2] == 'machdep.cpu.brand_string' and self.cpu is not None:
                return self.cpu.encode()
        return super().answer(argv)


HASWELL = 'FPU VME SSE SSE2 SSE3 SSSE3 SSE4.1 SSE4.2 POPCNT AES AVX1.0 RDRAND F16C FMA'
MACS = {
    'the proven laptop': dict(),
    'the proven laptop, another board': dict(board=b'Mac-0000000000000000\0'),
    'a Mac mini with the laptop\'s graphics': dict(model='Macmini6,2', board=b'Mac-F65AE981FFA204ED\0', devices=LAPTOP_PCI[:1]),
    'a 15-inch with two graphics cards': dict(model='MacBookPro9,1', board=b'Mac-4B7AC7E43945597E\0',
                                             devices=[pci(0x10de, 0x0fd5, 0x030000, 'display')] + LAPTOP_PCI),
    'a Retina 15-inch read in its Recovery': dict(model='MacBookPro10,1', board=b'Mac-C3EC7CD22292981F\0',
                                                 devices=[pci(0x8086, 0x0166, 0x030000, 'display'),
                                                          pci(0x10de, 0x0fd5, 0x030000, 'display'),
                                                          pci(0x14e4, 0x4331, 0x028000, 'pci14e4,4331')]),
    'a Haswell MacBook Air': dict(model='MacBookAir6,2', board=b'Mac-7DF21CB3ED6977E5\0', features=HASWELL,
                                  leaf7='RDWRFSGS BMI1 AVX2 SMEP BMI2 ERMS',
                                  devices=[pci(0x8086, 0x0a26, 0x030000, 'display'), pci(0x14e4, 0x43a0, 0x028000, 'pci14e4,43a0'),
                                           pci(0x8086, 0x9c20, 0x040300, 'pci8086,9c20')]),
    'a Mac Pro with an unknown card': dict(model='MacPro5,1', board=b'Mac-F221BEC8\0',
                                          devices=[pci(0x1002, 0x67df, 0x030000, 'display'), pci(0x1b21, 0x0612, 0x010600, 'sata')]),
    'an old Mac whose processor lacks what hao needs': dict(model='MacBookPro3,1', board=b'Mac-F4238BC8\0',
                                                           features='FPU SSE SSE2 SSE3 SSSE3', leaf7='', devices=[]),
    'a Mac nobody knows': dict(model='MacBookPro99,1', board=b'Mac-FFFFFFFFFFFFFFFF\0', devices=LAPTOP_PCI[:1]),
    'a virtual machine': dict(model='iMac20,1', board=b'Mac-CFF7D910A743CAAF\0', devices=[], firmware='EDK II'),
    'a virtual machine dressed as the laptop': dict(firmware='EDK II', devices=[pci(0x1234, 0x1111, 0x030000, 'display')]),
    'a PC': dict(model='Surface Book', board=None, firmware='Microsoft Corporation', features=HASWELL,
                 leaf7='RDWRFSGS BMI1 AVX2 SMEP BMI2 ERMS', cpu='Intel(R) Core(TM) i7-6600U CPU @ 2.60GHz',
                 devices=[pci(0x8086, 0x1916, 0x030000, 'display'), pci(0x11ab, 0x2b38, 0x028000, 'wifi'),
                          pci(0x8086, 0x9d70, 0x040300, 'audio')]),
    'a PC whose processor lacks what hao needs': dict(model='OptiPlex 755', board=None, firmware='Dell Inc.',
                                                     features='FPU SSE SSE2 SSE3 SSSE3', leaf7='', devices=[]),
    'a build Mac with Apple silicon': dict(model='Mac16,6', board=None, machine='arm64', devices=[], firmware=None,
                                           features='', leaf7='', cpu='Apple M4 Max'),
    'a Mac without a firmware node': dict(firmware=None),
}

GENERIC_ROWS = ['tahoe_native_donors', 'tahoe_extensions_donors', 'tahoe_boot_donors', 'tahoe_driverkit_donors',
                'tahoe_recovery_donors', 'kdk']


def variants(release):
    """The release, and others made from it: one that also carries the generic image, one with a single image, one
    without the parts a chosen Mac needs."""
    with_generic = json.loads(json.dumps(release))
    with_generic['profiles']['generic'] = dict(assembly='generic-26B131', target='generic', patch_set='generic',
                                               rows=GENERIC_ROWS, recipes={}, proven_models=[])
    single = {k: v for k, v in release.items() if k != 'profiles'}
    return {'release': release, 'with-generic': with_generic, 'single': single,
            'no-installer': dict(release, installer=None),
            'no-assembly': {k: v for k, v in single.items() if k != 'assembly'},
            'other-assembly': dict(single, assembly='generic-26B131'),
            'missing-assembly': dict(single, assembly='mbp92-99Z999')}


def private_cases(root):
    root.mkdir(parents=True)
    made = {}
    for name, mode in (('mine', 0o755), ('open', 0o777), ('sticky', 0o1777), ('group', 0o775)):
        (root / name).mkdir()
        os.chmod(root / name, mode)
        made[name] = root / name
    for name, entry in (('allowed', 'everyone allow add_file'), ('denied', 'everyone deny delete'),
                        ('inherited', 'everyone allow list,search,file_inherit')):
        (root / name).mkdir()
        subprocess.run(['/bin/chmod', '+a', entry, str(root / name)], check=True)
        made[name] = root / name
    (root / 'open' / 'inside').mkdir()
    os.symlink(root / 'open' / 'inside', root / 'link')
    os.symlink(root / 'nowhere', root / 'dangling')
    made.update({'inside an open folder': root / 'open' / 'inside', 'through a link': root / 'link',
                 'a dangling link': root / 'dangling', 'not there yet': root / 'mine' / 'later' / 'file',
                 'a file below an access list': root / 'allowed' / 'file', 'with dots': root / 'open' / '..' / 'mine',
                 'the store': TOP / 'store', 'the release': RELEASE})
    return {name: {'path': str(p), 'why': SAFE.others_can_change(p) or ''} for name, p in made.items()}


def main():
    OUT.mkdir(parents=True)
    release = json.loads(RELEASE.read_text())
    table = C.table()
    models = list(table['models']) + ['Foo1,1', 'iMac99,9']
    ref = {'top': str(TOP), 'release': str(RELEASE), 'models': len(table['models']), 'compose': {}, 'chosen': {},
           'macs': {}, 'releases': {}}
    for m in models:
        ref['compose'][m] = compose_case(OUT / 'py' / 'compose', C.name_for(m), model=m)
    ref['compose']['MacBookPro9,2 composed'] = compose_case(OUT / 'py' / 'compose', 'golden-off', model='MacBookPro9,2',
                                                             golden=False)
    for vname, rel in variants(release).items():
        path = OUT / 'releases' / (vname + '.json')
        path.parent.mkdir(exist_ok=True)
        if vname == 'release':
            path = RELEASE
        else:
            path.write_text(json.dumps(rel))
        ref['releases'][vname] = str(path)
        asks = [(k, m) for m in models for k in ('model', 'other')] if vname in ('release', 'with-generic') else \
            [(k, m) for m in ('MacBookPro9,2', 'MacBookPro10,2', 'iMac14,2') for k in ('model', 'other')]
        asks += [('generic', n) for n in ('generic', 'blank', 'nope', 'beta-v0.0.1', 'golden-gate-26B131', 'dev-generic',
                                          'x/y', 'mac.json')]
        for kind, name in asks:
            key = '%s|%s|%s' % (vname, kind, name)
            ref['chosen'][key] = chosen_case(path, kind, name, OUT / 'py' / 'chosen' / key.replace('|', '_').replace('/', '_'))
        print(vname, len(asks), file=sys.stderr, flush=True)
    for name, kw in MACS.items():
        host = Recorded(Mac(**kw))
        case = {}
        try:
            facts = D.facts(host)
            p = D.profile(facts)
            p['target'] = D.target_for_model(p['model'])[0]
            case['profile'] = json.dumps(p, indent=1) + '\n'
            case['compose'] = compose_case(OUT / 'py' / 'macs', name.replace(' ', '-'), detected=p)
        except Exception as x:
            case['crash'] = '%s: %s' % (type(x).__name__, x)
        case['said'] = host.said
        for vname in ('release', 'with-generic'):
            again = Recorded(Mac(**kw))
            case['chosen ' + vname] = chosen_case(ref['releases'][vname], 'detect', None,
                                                  OUT / 'py' / 'detect' / (vname + '-' + name.replace(' ', '-')), again)
        ref['macs'][name] = case
    ref['for_model'] = {}
    for m in ('MacBookPro9,2', 'iMac20,1', 'MacBookPro10,2'):
        try:
            ref['for_model'][m] = json.dumps(D.for_model(m), indent=1) + '\n'
        except D.DetectError as x:
            ref['for_model'][m] = None
    ref['named'] = json.dumps(BUILD.model_profile('MacBookPro10,2'), indent=1) + '\n'
    ref['private'] = private_cases(OUT / 'private')
    (OUT / 'reference.json').write_text(json.dumps(ref, indent=1) + '\n')


if __name__ == '__main__':
    main()
