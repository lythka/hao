"""The core and the Python readers must read the same from the made-up cache: python3 agree.py CORE-TESTS SRC."""
import json
import subprocess
import sys
import tempfile
from dataclasses import astuple
from pathlib import Path

tests, source = sys.argv[1:3]
sys.path.insert(0, source)
from dyld_rebuild import codesign
from dyld_rebuild.cache import CacheFamily
from dyld_rebuild.cache_exports import cached_image, path_trie
from dyld_rebuild.candidate import CandidateFamily
from dyld_rebuild.provider_layout import Provider
from dyld_rebuild.slides import family_slides
import struct


def image(value):
    return dict(install_name=value.install_name,
                dependencies=[[d.path, d.command, getattr(d, 'use_flags', None)] for d in value.dependencies],
                exports={name: [e.flags, e.value, e.ordinal, e.imported_name, e.extra] for name, e in value.exports.items()})


def python(directory):
    path = directory / 'dyld_shared_cache_x86_64'
    CacheFamily(path).close()
    family = CandidateFamily(path, image_count=2, subcache_count=1)
    trie = family.read(*struct.unpack_from('<QQ', family.main.data, 264))
    out = dict(images=[[p, a] for p, a in family.images], aliases=path_trie(trie, len(family.images)),
               files=[dict(name=f.path.name, header=f.mapping_offset, mappings=[list(astuple(m)) for m in f.mappings],
                           signature_offset=f.signature_offset, signature_size=f.signature_size) for f in family.files],
               cached={p: image(cached_image(family, a)) for p, a in family.images}, slides=[], signatures=[])
    for file in family.files:
        info = codesign.inspect(file.data)
        out['signatures'].append({k: info[k] for k in ('identifier', 'code_limit', 'signature_size', 'text_size', 'pages', 'cdhash')})
    for file, mapping, slide in family_slides(family):
        members = []
        for index in range(len(slide.starts)):
            members += [[offset, raw, slide.decode(raw)] for offset, raw in slide.page(index).items()]
        out['slides'].append(dict(file=file.path.name, address=mapping.address, members=members))
    family.close()
    p = Provider('fixture', (directory / 'libfixture.dylib').read_bytes(), '/usr/lib/libfixture.dylib')
    out['provider'] = dict(
        image=image(p.image), segments=[list(astuple(s)) for s in p.segments],
        sections=[[s[k] for k in ('index', 'segment', 'name', 'address', 'size', 'offset', 'flags', 'alignment', 'command_offset')]
                  for s in p.sections],
        imports=[list(astuple(r)) for r in p.import_rows],
        commands=[[c['command'], c['offset'], c['size']] for c in p.commands],
        linkedit=[[l['kind'], l['offset'], l['size']] for l in p.linkedit],
        rebases={str(k): v for k, v in p.rebases.items()},
        binds={str(k): [b['symbol'], b['provider'], b['addend'], b['weak_import']] for k, b in p.reader.binds.items()},
        interpose=[[t['field'], t['replacement'], t['original']['symbol']] for t in p.interpose],
        fixup_fields=p.fixup_fields, split=p.split['format'], import_format=p.import_info['format'], base=p.base)
    return out


with tempfile.TemporaryDirectory() as scratch:
    for prefix in ([], ['arch', '-x86_64']):
        directory = Path(scratch) / ('x86' if prefix else 'native')
        directory.mkdir()
        text = subprocess.run([*prefix, tests, 'describe', str(directory)], check=True, capture_output=True, text=True).stdout
        expected = python(directory)
        if json.loads(text) != expected:
            sys.exit('the core and Python read the made-up cache differently')
        # The core's writer must also spell the document as Python does.
        if text != json.dumps(json.loads(text, object_pairs_hook=dict), indent=2, sort_keys=True) + '\n':
            sys.exit('the core writes JSON differently from Python')
print('the core and the Python readers agree')
