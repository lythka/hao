"""Read Apple's existing program pool and path trie through the native worker."""
import hashlib
import json
import posixpath
from pathlib import Path
import struct
from tempfile import TemporaryDirectory

from .exports import require
from .native_intake import _invoke
from .run_inputs import pin


def original_inventory(worker, family):
    pool, size, trie, trie_size = struct.unpack_from('<QQQI', family.main.data, 336)
    require(pool and size and trie and trie_size, 'original program metadata missing')
    with TemporaryDirectory() as temp:
        root = Path(temp)
        capture = root/'pool-and-trie'
        with capture.open('wb') as f:
            f.write(struct.pack('<QQ', size, trie_size))
            f.write(family.read(pool, size))
            f.write(family.read(trie, trie_size))
        out = root/'inventory'
        _invoke(worker, out, {'operation': 'program-inventory', 'capture': str(capture),
                              'capture-sha256': pin(capture)['sha256'], 'out': str(out)}, {'inventory.json'})
        result = json.loads((out/'inventory.json').read_bytes())
        return result['rows'], result['keys']


def serializer_inputs(worker, manifest, root, directory, programs):
    """Return the verified generator arguments and install its TSV inputs."""
    destination = Path(directory)
    with TemporaryDirectory(dir=destination) as temp:
        out = Path(temp)/'mapping'
        request = {'operation': 'serializer-inputs', 'capture': str(Path(manifest['path']).resolve()),
                   'capture-sha256': manifest['sha256'], 'root': str(root),
                   'directory': str(directory), 'batch': int(programs), 'out': str(out.resolve())}
        expected = {'root.tsv', 'arguments.json'}
        if programs:
            expected.add('batch.tsv')
        _invoke(worker, out, request, expected)
        args = json.loads((out/'arguments.json').read_bytes())
        for name in expected - {'arguments.json'}:
            (out/name).rename(destination/name)
        return args['main'], args['programs']


def program_dependencies(worker, files):
    """Read all currently known program mains in one worker invocation."""
    with TemporaryDirectory() as temp:
        directory = Path(temp)
        source = directory/'paths.json'
        source.write_text(json.dumps({p: v['physical_path'] for p, v in files.items()}))
        out = directory/'output'
        _invoke(worker, out, {'operation': 'program-dependencies', 'capture': str(source),
                              'capture-sha256': pin(source)['sha256'], 'out': str(out)}, {'dependencies.json'})
        result = json.loads((out/'dependencies.json').read_bytes())
        require(result.keys() == files.keys(), 'native program metadata inventory differs')
        return result



def program_closure(worker, family, programs, metadata, files, ensure):
    """Resolve disk candidates only through the caller's current explicit filesystem views."""
    address,size=struct.unpack_from('<QQ',family.main.data,0x108)
    spec=dict(main=str(family.main.path), images=len(family.images), files=len(family.files),
              trie_sha256=hashlib.sha256(family.read(address,size)).hexdigest(), programs=programs)
    disk=dict(metadata)
    while True:
        with TemporaryDirectory() as temp:
            directory=Path(temp)
            capture=directory/'inputs.json'
            capture.write_text(json.dumps(dict(spec,disk=disk),separators=(',',':')))
            out=directory/'closure'
            _invoke(worker,out,{'operation':'program-closure','capture':str(capture),
                                'capture-sha256':pin(capture)['sha256'],'out':str(out)}, {'closure.json'})
            reply=json.loads((out/'closure.json').read_bytes())
        if 'requests' not in reply:
            return reply['edges'],reply['unresolved'],reply['order']
        found={}
        requests=reply['requests']
        require(requests and len(set(requests))==len(requests),'invalid closure lookup requests')
        for path in requests:
            require(path.startswith('/') and path==posixpath.normpath(path) and path not in disk,
                    'invalid or repeated closure lookup path')
            if ensure(path,batch=True):
                found[path]=files[path]
            else:
                disk[path]=None
        if found:
            disk.update(program_dependencies(worker,found))
