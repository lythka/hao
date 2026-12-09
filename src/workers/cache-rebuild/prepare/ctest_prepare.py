"""The worker's `prepare` on a made-up cache: its documents must be Python's, byte for byte, and refusals leave
nothing behind. python3 ctest_prepare.py WORKER CORE-TESTS PYTHON-SRC"""
import hashlib
import json
from pathlib import Path
import subprocess
import sys
import tempfile

worker, core_tests, source = sys.argv[1:4]
sys.path.insert(0, source)
from dyld_rebuild.candidate import CandidateFamily
from dyld_rebuild.graphics_identity import normalize_graphics
from dyld_rebuild.provider_layout import Provider
from dyld_rebuild.run_inputs import pin
from dyld_rebuild.run_prepare import import_closure, producer_plan

BUILD = '99Z1'


def text(value):
    return json.dumps(value, indent=2, sort_keys=True) + '\n'


def make(root, canonical, change=None):
    """A made-up intake below ROOT for one provider that takes the path CANONICAL in the cache."""
    made = root / 'made'
    made.mkdir()
    subprocess.run([core_tests, 'describe', str(made)], check=True, capture_output=True)
    dyld = root / 'os/System/Library/dyld'
    dyld.mkdir(parents=True)
    for suffix in ('', '.01'):
        (made / ('dyld_shared_cache_x86_64' + suffix)).rename(dyld / ('dyld_shared_cache_x86_64' + suffix))
    system = root / 'system'
    (system / 'usr/lib').mkdir(parents=True)
    library = system / 'usr/lib/libfixture.dylib'
    data = (made / 'libfixture.dylib').read_bytes()
    library.write_bytes(change(data) if change else data)
    (system / 'usr/lib/dyld').write_bytes(b'not read, only pinned\n')
    (system / 'version').write_bytes(b'made up\n')
    intake = root / 'intake'
    intake.mkdir()
    files = [pin(dyld / 'dyld_shared_cache_x86_64'), pin(dyld / 'dyld_shared_cache_x86_64.01')]
    name = '/usr/lib/libfixture.dylib'
    record = dict(pin(library), canonical_path=canonical, install_name=name,
                  normalization=None if canonical == name else dict(source_install_name=name, canonical_install_name=canonical))
    documents = {
        'capture-manifest.json': dict(schema=1, build=BUILD, main=files[0]['path'], files=files, images=2, cache_files=2),
        'provider-inputs.json': dict(schema=1, build=BUILD, providers={'fixture': canonical},
                                     inputs={'fixture': record, 'cache_main': files[0]}),
        'run-provenance.json': dict(schema=1, build=BUILD, kind='dyld-cache-build/run-inputs',
                                    pristine_os=str((root / 'os').resolve()), patched_system=str(system.resolve()),
                                    build_evidence=dict(pristine_os=pin(system / 'version'), patched_system=pin(system / 'version')),
                                    provider_sources={'fixture': dict(origin='system', install_path=canonical,
                                                                      path=record['path'], sha256=record['sha256'])},
                                    target_dyld=pin(system / 'usr/lib/dyld')),
    }
    pins = {}
    for name, value in documents.items():
        (intake / name).write_text(text(value))
        pins[name] = pin(intake / name)
    return intake.resolve(), pins, documents


def run(intake, pins, out, architecture=None):
    out.mkdir(mode=0o700)
    # The made-up cache has no ObjC, Swift or loader tables: the plan and the closure are what is compared.
    request = {'operation': 'prepare', 'intake': str(intake), 'intake-pins': pins, 'build': BUILD, 'out': str(out),
               'baselines': False}
    prefix = ['arch', architecture] if architecture else []
    process = subprocess.Popen(['/bin/sh', '-c', 'exec 3>&1; exec "$@" >&2', 'prepare', *prefix, worker],
                               stdin=subprocess.PIPE, stdout=subprocess.PIPE, cwd=out)
    process.stdin.write(json.dumps(request).encode() + b'\n')
    process.stdin.flush()
    lines = [json.loads(line) for line in process.stdout]
    process.stdin.close()
    return process.wait(), lines[-1]


def python(intake, pins, documents, out):
    """What Python's prepare_producer writes for the same intake."""
    capture, inputs, provenance = (documents[n] for n in ('capture-manifest.json', 'provider-inputs.json', 'run-provenance.json'))
    rows = capture['files'] + [inputs['inputs']['fixture'], provenance['target_dyld']] + list(provenance['build_evidence'].values())
    verified = {row['path']: pin(row['path']) for row in rows}
    record = inputs['inputs']['fixture']
    raw = Path(record['path']).read_bytes()
    prepared, normalizations, files = {}, {}, {}
    if record['normalization']:
        raw, transformation = normalize_graphics(raw, record['sha256'], record['normalization']['source_install_name'], record['canonical_path'])
        prepared['fixture'] = dict(path=str(out / 'producer-inputs/fixture'), size=len(raw), sha256=hashlib.sha256(raw).hexdigest())
        normalizations['fixture'] = dict(**prepared['fixture'], transformation=transformation, verification={})
        files['producer-inputs/fixture'] = raw
    else:
        prepared['fixture'] = pin(record['path'])
    providers = {'fixture': Provider('fixture', raw, record['canonical_path'])}
    family = CandidateFamily(capture['main'], image_count=2, subcache_count=1)
    try:
        files['import-closure.json'] = text(import_closure(family, providers)).encode()
        plan = producer_plan(family, inputs, providers, prepared, intake / 'provider-inputs.json', normalizations, verified)
    finally:
        family.close()
    plan['source_manifest'] = dict(path=str(intake / 'capture-manifest.json'), sha256=pins['capture-manifest.json']['sha256'])
    files['provider-plan.json'] = text(plan).encode()
    return files, plan


def check(condition, message):
    if not condition:
        sys.exit('prepare test failed: ' + message)


with tempfile.TemporaryDirectory() as scratch:
    scratch = Path(scratch).resolve()
    # An added image, and one that replaces a cache image under a new install name.
    for number, canonical in enumerate(('/usr/lib/libfixture.dylib', '/usr/lib/libmain.dylib')):
        root = scratch / f'case{number}'
        root.mkdir()
        intake, pins, documents = make(root, canonical)
        for architecture in (None, '-x86_64'):
            out = root / ('out' + (architecture or ''))
            code, last = run(intake, pins, out, architecture)
            check(code == 0 and 'result' in last, f'{canonical}: {last}')
            expected, plan = python(intake, pins, documents, out)
            written = {str(p.relative_to(out)): p.read_bytes() for p in out.rglob('*') if p.is_file()}
            check(set(written) == set(expected), f'{canonical}: files {sorted(written)}')
            for name in expected:
                check(written[name] == expected[name], f'{canonical}: {name} differs from Python')
            check({row['path']: (row['size'], row['sha256']) for row in last['result']['files']} ==
                  {name: (len(data), hashlib.sha256(data).hexdigest()) for name, data in written.items()}, 'result rows')
        check(len(plan['interpositions']) == 1 and plan['interpositions'][0]['symbol'] == '_open', 'interpose plan')
        check(bool(plan['path_trie']['replacements']) == bool(number) and bool(plan['normalization']) == bool(number), 'case shape')

    # Refusals: each stops with its reason and leaves the folder empty.
    def refused(name, reason, change=None, spoil=None):
        root = scratch / name
        root.mkdir()
        intake, pins, documents = make(root, '/usr/lib/libfixture.dylib', change)
        if spoil:
            spoil(root, pins)
        out = root / 'out'
        code, last = run(intake, pins, out)
        check(code == 1 and last.get('stop', {}).get('facts', {}).get('reason') == reason, f'{name}: {last}')
        check(not any(out.iterdir()), f'{name}: files left behind')

    refused('unresolved', 'provider-import-unresolved', change=lambda data: data.replace(b'_puts\0', b'_putz\0'))
    refused('drift', 'input-pin-drift',
            spoil=lambda root, pins: (root / 'system/usr/lib/dyld').write_bytes(b'changed after the intake\n'))
    refused('pins', 'input-pin-drift', spoil=lambda root, pins: pins['run-provenance.json'].update(sha256='0' * 64))
    refused('outside', 'intake-pin-path', spoil=lambda root, pins: pins['run-provenance.json'].update(path=str(root / 'elsewhere.json')))
    # The tuple's original becomes the library's own export (ordinal 0, _fix): an image may not interpose itself.
    refused('self', 'image-interposes-its-own-export',
            change=lambda data: data.replace(b'\x40_open\0\x71\x28\x90', b'\x10\x40_fix\0\x71\x28\x90'))
print('prepare: documents equal to Python for two cases on both architectures; 5 refusals')
