"""fixture.py DIR: a stand-in for the cache builder, for tests of the layer: an archive whose `make` takes the real
one's arguments and whose dyld_rebuild has the functions the real one's phases begin with, called in the real order.
It writes a small family from its inputs. Also a catalog with the real header, four views and the request for them,
which is printed. With "slow" as a second argument each phase waits for the file DIR/go to exist."""
import io
import json
from pathlib import Path
import sys
import tarfile
import uuid

SOURCE = '11111111-2222-3333-4444-555555555555'

MAKE = r'''
import argparse, os, sys
from pathlib import Path
HERE = Path(__file__).resolve().parent
sys.path.insert(0, str(HERE / 'src'))
from dyld_rebuild.producer import build
from dyld_rebuild import disk_guard
p = argparse.ArgumentParser()
for name in ('system', 'os', 'app', 'data', 'swift-catalog', 'work', 'output'):
    p.add_argument('--' + name, type=Path, required=True)
p.add_argument('--features', nargs='+', required=True)
p.add_argument('--swift-guest-catalog', type=Path, action='append', default=[])
a = p.parse_args()
a.work.mkdir(parents=True)
from dyld_rebuild.witness_runtime import prepare as prepare_runtime
toolchain = prepare_runtime(None, a.work / 'runtime-toolchain')
result = build(a.system, a.os, a.app, a.data, a.features, a.work / 'build', a.output, a.swift_catalog, a.swift_guest_catalog)
disk_guard.remove_intermediates(a.work)
print(f'rebuilt_cache - {result}')
'''

PRODUCER = r'''
import hashlib, os, subprocess, time
from pathlib import Path
from .run_assembly import emit_structural, prepare_global_objc, assemble_bootstrap, _run

def step(name):
    go = os.environ.get('FIXTURE_WAIT')
    while go and not os.path.exists(go):
        time.sleep(0.01)
    return name
def prepare_inputs(*a): print('Read cache and selected providers', flush=True); return step('inputs')
def prepare_producer(*a): return step('prepare')
def prepare_metadata(*a): return step('metadata')
def prepare_patch(*a): return step('patch')
def collect_program_inputs(*a): return step('programs')
def loader(*a): print('Build host loader serializer', flush=True); return step('loader')
def serialize(*a, programs=False, cached=None, views=None): return step('serialize')
class CandidateFamily:
    def __init__(self, *a): step('family')

def build(system, os_root, app, data, features, work, output, catalog, guests):
    work.mkdir(parents=True)
    prepare_inputs(); prepare_producer(); emit_structural(work); prepare_metadata(); prepare_patch()
    prepare_global_objc(work); assemble_bootstrap(work)
    from .swift_conformance import regenerate
    regenerate()
    collect_program_inputs(); loader(); serialize(views=1)
    _run(work, 'headers', 'tool'); _run(work, 'cached-finalize', 'tool')
    collect_program_inputs(); serialize(views=1); serialize(programs=True)
    _run(work, 'program-finalize', 'tool')
    CandidateFamily(); CandidateFamily()
    seed = hashlib.sha256(('\n'.join([*features, catalog.read_bytes().hex(), *(g.read_bytes().hex() for g in guests),
                                      (system / 'System/version').read_text()])).encode()).digest()
    (work / 'main').write_bytes(b'dyld_v1  x86_64' + seed * 100)
    (work / 'sub').write_bytes(seed * 3000)
    output.mkdir(parents=True)
    subprocess.run(['cp', str(work / 'main'), str(output / 'dyld_shared_cache_x86_64')], check=True)
    subprocess.run(['cp', str(work / 'sub'), str(output / 'dyld_shared_cache_x86_64.01')], check=True)
    (output / 'dyld_shared_cache_x86_64.map').write_text('map of ' + seed.hex() + '\n')
    (output / 'retired-roots.txt').write_text('usr/lib/libexample.dylib\n')
    return output
'''

ASSEMBLY = r'''
def _run(out, name, tool, *argv):
    print(name, flush=True)
def emit_structural(out): _run(out, 'emit', 'tool')
def prepare_global_objc(out):
    for name in ('tables', 'bootstrap', 'package'):
        _run(out, name, 'tool')
def assemble_bootstrap(out): _run(out, 'assemble', 'tool')
'''

FILES = {
    'src/cache/shared-cache/make': MAKE,
    'src/cache/shared-cache/src/dyld_rebuild/__init__.py': '',
    'src/cache/shared-cache/src/dyld_rebuild/producer.py': PRODUCER,
    'src/cache/shared-cache/src/dyld_rebuild/run_assembly.py': ASSEMBLY,
    'src/cache/shared-cache/src/dyld_rebuild/swift_conformance.py':
        "def regenerate(*a): print('Rebuild Swift conformance lookups', flush=True)\n",
    'src/cache/shared-cache/src/dyld_rebuild/witness_runtime.py': 'def prepare(*a): return None\n',
    'src/cache/shared-cache/src/dyld_rebuild/disk_guard.py':
        "import shutil\ndef remove_intermediates(work): shutil.rmtree(work / 'build', ignore_errors=True)\n",
}


def make(folder):
    """Writes the fixture into the new folder FOLDER and returns the request for it, without "out"."""
    folder = Path(folder)
    folder.mkdir(parents=True)
    with tarfile.open(folder / 'builder.tar.gz', 'w:gz') as tar:
        for name, text in sorted(FILES.items()):
            info = tarfile.TarInfo(name)
            info.size = len(text.encode())
            tar.addfile(info, io.BytesIO(text.encode()))
    catalog = bytearray(88)
    catalog[:8] = b'HAOSWCAT'
    catalog[8:12] = (1).to_bytes(4, 'little')
    catalog[40:56] = uuid.UUID(SOURCE).bytes
    (folder / 'catalog.bin').write_bytes(bytes(catalog) + b'catalog body')
    for view in ('system', 'os', 'app', 'data'):
        (folder / view / 'System').mkdir(parents=True)
    (folder / 'system/System/version').write_text('fixture 1\n')
    return dict(system=str(folder / 'system'), os=str(folder / 'os'), app=str(folder / 'app'), data=str(folder / 'data'),
                builder=str(folder / 'builder.tar.gz'), catalog=str(folder / 'catalog.bin'), features='fixture',
                source_cache_uuid=SOURCE)


if __name__ == '__main__':
    print(json.dumps(make(sys.argv[1])))
