"""Optional native operations on the finished, read-only family."""
import hashlib
import json
import stat
from pathlib import Path
from tempfile import TemporaryDirectory

from .native_intake import _invoke


def inventory(worker, family):
    with TemporaryDirectory(prefix='cache-verify-') as scratch:
        out = Path(scratch) / 'receipt'
        _invoke(worker, out, dict(operation='verify', family=str(Path(family).resolve()),
                                  out=str(out)), {'family.json'})
        return json.loads((out / 'family.json').read_bytes())


def copy_members(worker, main, records, output):
    """Publish the cloned members after checking them against program-finalize."""
    from .exports import require
    from os import rename
    expected = {Path(row['path']).name: row for row in records}
    with TemporaryDirectory(prefix='.family-stage-', dir=output.parent) as scratch:
        stage = Path(scratch) / 'members'
        pins = _invoke(worker, stage, dict(operation='write-family', family=str(main.parent.resolve()),
                                           out=str(stage)), set(expected))
        for name, pin in pins.items():
            require(all(pin[k] == expected[name][k] for k in ('sha256', 'size')),
                    'copied cache member differs: ' + name)
        # The producer has reserved this empty output directory.
        stage.chmod(output.stat().st_mode & 0o7777)
        rename(stage, output)


def render_map(worker, mappings, images):
    with TemporaryDirectory(prefix='cache-map-') as scratch:
        model = Path(scratch) / 'map-model.json'
        model.write_text(json.dumps(dict(mappings=mappings, images=images)))
        out = Path(scratch) / 'rendered'
        _invoke(worker, out, dict(operation='render-map', model=str(model), out=str(out)), {'cache.map'})
        return (out / 'cache.map').read_text()


def write_atlas(worker, value, destination):
    # JSON has no byte strings, shared containers, or portable dictionary order.
    containers = {}

    def model(node):
        if isinstance(node, bytes):
            return {'bytes': node.hex()}
        if isinstance(node, (list, dict)):
            identity = id(node)
            if identity in containers:
                return {'ref': containers[identity]}
            containers[identity] = len(containers)
            if isinstance(node, dict):
                return {'pairs': [[key, model(item)] for key, item in node.items()]}
            return [model(item) for item in node]
        return node

    with TemporaryDirectory(prefix='.atlas-', dir=destination.parent) as scratch:
        input_path = Path(scratch) / 'atlas-model.json'
        input_path.write_text(json.dumps(dict(uuid=next(iter(value['uuids'])), tree=model(value))))
        out = Path(scratch) / 'rendered'
        _invoke(worker, out, dict(operation='render-atlas', model=str(input_path), out=str(out)), {'cache.atlas'})
        destination.hardlink_to(out / 'cache.atlas')


def keep_recipes(worker, recipe, output):
    recipe = Path(recipe).resolve()
    names = {'swift-recipe.json.gz'}
    if (recipe.parent / 'runtime/recipe.json').is_file():
        names.add('swift-runtime-recipe.json')
    with TemporaryDirectory(prefix='.recipes-', dir=output) as scratch:
        out = Path(scratch) / 'saved'
        pins = _invoke(worker, out, dict(operation='preserve-recipes', recipe=str(recipe), out=str(out)), names)
        linked = []
        try:
            for name in sorted(names):
                path = output / name
                path.hardlink_to(out / name)
                linked.append(path)
        except BaseException:
            for path in linked:
                path.unlink()
            raise
        return {name: pins[name]['sha256'] for name in names}


def sidecar_images(worker, family):
    with TemporaryDirectory(prefix='cache-images-') as scratch:
        out = Path(scratch) / 'images'
        _invoke(worker, out, dict(operation='sidecar-images', family=str(family.main.path.resolve()),
                                  images=len(family.images), subcaches=len(family.files)-1, out=str(out)),
                {'images.json'})
        rows = json.loads((out / 'images.json').read_bytes())
    # The atlas encoder preserves the original factory dictionary key order.
    return [dict(segs=row['segs'], name=row['name'], padr=row['padr'], uuid=bytes.fromhex(row['uuid']),
                 **({'cput': row['cput']} if 'cput' in row else {})) for row in rows]


def derive_sidecars(worker, main, image_count, subcache_count, exclusions, output):
    """Read the final family and publish its atlas and map from the same invocation."""
    with TemporaryDirectory(prefix='.sidecars-', dir=output) as scratch:
        rules = Path(scratch) / 'exclusions.json'
        rules.write_text(json.dumps(exclusions))
        stage = Path(scratch) / 'derived'
        _invoke(worker, stage, dict(operation='derive-sidecars', family=str(main.resolve()),
                                   images=image_count, subcaches=subcache_count, exclusions=str(rules),
                                   out=str(stage)), {'cache.atlas', 'cache.map'})
        atlas = output / (main.name + '.atlas')
        atlas.hardlink_to(stage / 'cache.atlas')
        try:
            (output / (main.name + '.map')).hardlink_to(stage / 'cache.map')
        except BaseException:
            atlas.unlink()
            raise


def finish_family(worker, main, records, images, subcaches, exclusions, output, expected_uuid):
    """Check the final readback against the source records before publishing the private directory."""
    from .exports import require
    from .native_session import dispatch

    expected = {Path(r['path']).name: r for r in records}
    members = set(expected) | {main.name + '.map', main.name + '.atlas'}
    with TemporaryDirectory(dir=output.parent) as scratch:
        rules = Path(scratch) / 'exclusions.json'
        rules.write_text(json.dumps(exclusions))
        request = dict(operation='finish-family', family=str(main.resolve()), images=images,
                       subcaches=subcaches, exclusions=str(rules.resolve()), out=str(output.resolve()))
        result = dispatch(worker, output, request)
    rows = {row['path']: row for row in result}
    require(len(rows) == len(result) and rows.keys() == members | {'family.json'} and
            {p.name for p in output.iterdir()} == rows.keys(), 'native final file list differs')
    for name, row in rows.items():
        st = (output / name).lstat()
        require(stat.S_ISREG(st.st_mode) and st.st_size == row['size'], 'native final file differs: ' + name)
    receipt_path = output / 'family.json'
    data = receipt_path.read_bytes()
    require(hashlib.sha256(data).hexdigest() == rows['family.json']['sha256'], 'native final receipt differs')
    receipt = json.loads(data)
    require(receipt == dict(cache_uuid=expected_uuid, files={name: rows[name]['sha256'] for name in members}),
            'native readback differs')
    for name, wanted in expected.items():
        require(all(rows[name][key] == wanted[key] for key in ('size', 'sha256')),
                'copied cache member differs: ' + name)
    receipt_path.unlink()
    print('native operation finish-family', flush=True)
    return receipt


def finish_loaders(worker, manifest, layout, capture, views, selection, provenance, recipe, build, output):
    """The native 'loaders' operation from the conformance family (MANIFEST) to the finished family in OUTPUT: the
    program inputs, the loader sets, the header links, the pool and trie, signing, the sidecars, the metadata files
    and the read-back. Returns the verified receipt {cache_uuid, files}."""
    from uuid import UUID
    from .artifacts import helper
    from .exports import require
    from .native_session import dispatch
    from .run_inputs import pin
    family = Path(manifest).parent / 'dyld_shared_cache_x86_64'
    manifest, capture_doc = json.loads(Path(manifest).read_text()), json.loads(Path(capture['path']).read_text())
    generator = helper('generator')
    request = dict(operation='loaders', family=str(family),
                   images=manifest['images'], subcaches=len(manifest['original_files']) - 1, layout=str(layout),
                   source=capture_doc['main'], capture=capture['path'], build=build, selection=str(selection),
                   provenance=str(provenance), generator=str(generator), out=str(output))
    request['source-images'] = capture_doc['images']
    request['source-subcaches'] = capture_doc['cache_files'] - 1
    request['generator-sha256'] = pin(generator)['sha256']
    if recipe:
        request['recipe'] = str(recipe)
        runtime = Path(recipe).parent / 'runtime/recipe.json'
        if runtime.is_file():
            request['runtime-recipe'] = str(runtime)
    request.update({view: str(path) for view, path in views.items() if path is not None})
    Path(output).mkdir(mode=0o700)
    files = {row['path']: row for row in dispatch(worker, output, request)}
    names = {p.name for p in Path(output).iterdir()}
    require(names == set(files), 'native loaders file list differs')
    family_files = {name: row['sha256'] for name, row in files.items() if name.startswith('dyld_shared_cache_x86_64')}
    with (Path(output) / 'dyld_shared_cache_x86_64').open('rb') as stream:
        uuid = str(UUID(bytes=stream.read(104)[88:104]))
    print('native operation loaders', flush=True)
    return dict(cache_uuid=uuid, files=dict(sorted(family_files.items())))
