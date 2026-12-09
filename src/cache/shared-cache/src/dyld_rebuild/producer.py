"""Build one shared-cache artifact from explicit mounted filesystem views."""
from contextlib import contextmanager
import json
from pathlib import Path
from uuid import UUID
import shutil
import subprocess

from . import atlas, sidecars
from .cache import interpose_sections
from .candidate import CandidateFamily
from .exports import require
from .host_tools import builder_objects, loader
from .loader_generation import cache_manifest, load_root_manifest, read_set, sha
from .program_pool import main_identity
from .run_assembly import emit_structural, prepare_global_objc, assemble_bootstrap, _run
from .run_inputs import prepare_inputs, pin
from .run_loaders import FilesystemViews, collect_program_inputs
from .run_metadata import prepare_metadata
from .run_patch import prepare_patch
from .run_prepare import prepare_producer
from .optimization_report import inspect as inspect_optimizations
from .swift_metadata import provenance

BASE = 'dyld_shared_cache_x86_64'
# Sidecars beside optimizations.json (names outside BASE*, so the family's file list is unchanged): the Swift recipe
# the readback used and the witness runtime's recipe, which `make runtime-probes --runtime-recipe` needs to probe the
# redirected lookups. Both were written only under WORK/build, which the build deletes.
SWIFT_RECIPE = 'swift-recipe.json.gz'
SWIFT_RUNTIME_RECIPE = 'swift-runtime-recipe.json'


def read(record):
    return json.loads(Path(record['path']).read_text())


def write(path, value):
    path.write_text(json.dumps(value, indent=2, sort_keys=True) + '\n')
    return pin(path)


def keep_swift_recipes(recipe, output):
    """Copy the Swift recipe (gzip without a name or time, so equal recipes give equal bytes) and, when the catalog
    made one, the witness runtime's recipe (runtime/recipe.json beside it) into OUTPUT; returns {name: sha256}."""
    import gzip
    recipe, output = Path(recipe), Path(output)
    with recipe.open('rb') as source, (output / SWIFT_RECIPE).open('xb') as raw:
        with gzip.GzipFile(fileobj=raw, mode='wb', filename='', mtime=0, compresslevel=6) as stream:
            shutil.copyfileobj(source, stream, 1 << 20)
    runtime = recipe.parent / 'runtime/recipe.json'
    if runtime.is_file():
        shutil.copyfile(runtime, output / SWIFT_RUNTIME_RECIPE)
    return {name: pin(output / name)['sha256'] for name in (SWIFT_RECIPE, SWIFT_RUNTIME_RECIPE)
            if (output / name).is_file()}


def x86_64_uuid(path):
    """LC_UUID of the x86_64 slice of a Mach-O file (thin or fat), or None."""
    import struct
    data = Path(path).read_bytes()
    off = None
    magic, = struct.unpack_from('>I', data, 0)
    if magic in (0xcafebabe, 0xcafebabf):
        count, = struct.unpack_from('>I', data, 4)
        for i in range(min(count, 64)):
            if magic == 0xcafebabe:
                cpu, _, o, _, _ = struct.unpack_from('>IIIII', data, 8 + i * 20)
            else:
                cpu, _, o, _, _, _ = struct.unpack_from('>IIQQII', data, 8 + i * 32)
            if cpu == 0x01000007:
                off = o
    elif struct.unpack_from('<II', data, 0) == (0xfeedfacf, 0x01000007):
        off = 0
    if off is None:
        return None
    _, _, _, ncmds, _, _ = struct.unpack_from('<IiiIII', data, off + 4)
    at = off + 32
    for _ in range(ncmds):
        cmd, size = struct.unpack_from('<II', data, at)
        if cmd == 0x1b:
            return data[at + 8:at + 24].hex()
        at += size
    return None


def clear_same_uuid_overrides(blob, views, images):
    """27's cached loaders are all isOverridable with no file validation, so any on-disk file at a cached path counts as
    a root and drops every dependent to JIT loaders. 27's x86_64 OS cryptex ships libsystem_kernel/platform/pthread as
    files with the cache images' own UUIDs, so stock's set is never used either. A cached loader stays overridable unless
    every on-disk copy (System, OS and App cryptex views) carries the cache image's x86_64 LC_UUID; a real root still wins."""
    data = bytearray(Path(blob).read_bytes())
    cleared = []
    for row in read_set(bytes(data), images, app=False)['loaders']:
        copies = [views.roots[v] / row['path'].lstrip('/') for v in ('system', 'os', 'app') if views.roots.get(v) is not None]
        copies = [c for c in copies if c.is_file()]
        if not copies:
            continue
        try:
            uuids = {x86_64_uuid(c) for c in copies}
        except Exception:   # unreadable or not Mach-O: keep it overridable
            continue
        if uuids == {row['uuid']}:
            at = row['offset'] + 0x2c
            bits = int.from_bytes(data[at:at + 2], 'little')
            if bits & 2:
                data[at:at + 2] = (bits & ~2).to_bytes(2, 'little')
                cleared.append(row['path'])
    Path(blob).write_bytes(bytes(data))
    return cleared


def serialize(helper, manifest, collection, directory, *, programs=False, cached=None, views=None, worker=None):
    directory.mkdir()
    main, count, images, inputs = cache_manifest(manifest)
    mapping = directory / 'root.tsv'
    if worker:
        from .native_program_inventory import serializer_inputs
        from .loader_generation import ROOT
        first, paths = serializer_inputs(worker, collection['root'], ROOT, directory, programs)
    else:
        files, paths = load_root_manifest(collection['root']['path'])
        mapping.write_text(''.join(f"{path}\t{row['physical_path']}\n" for path, row in sorted(files.items())))
        first = files[paths[0]]['physical_path']
    command = [str(helper), str(main), first, paths[0]]
    if not programs:
        blob = directory / 'cached-dylibs.pbl'
        subprocess.run([*command, str(blob), 'cached', str(images), str(count), str(mapping), '-'], check=True)
        cleared = clear_same_uuid_overrides(blob, views, images) if views is not None else []
        if cleared:
            print('cached loaders not overridable (on-disk copies are the cache images): ' + ', '.join(cleared), flush=True)
        return write(directory / 'result.json', dict(mode='cached', cache_inputs=inputs, not_overridable=cleared,
                     cached_set=dict(file=blob.name, size=blob.stat().st_size, sha256=sha(blob))))
    batch = directory / 'batch.tsv'
    if not worker:
        batch.write_text(''.join(f'{path}\t{directory}/program-{i:04d}.pbl\t{directory}/program-{i:04d}.log\n'
                             for i, path in enumerate(paths)))
    subprocess.run([*command, str(directory / 'batch-output'), 'program-batch', str(images), str(count),
                    str(mapping), str(cached), str(batch)], check=True)
    rows = []
    jit = []
    for index, path in enumerate(paths):
        blob = directory / f'program-{index:04d}.pbl'
        if not blob.exists():
            log = (directory / f'program-{index:04d}.log').read_text(errors='replace')
            if 'generation skipped (interposing)' in log:
                jit.append((path, 'interposing closure: dyld uses JIT loaders'))
            elif 'generation skipped (unlaunchable)' in log:
                why = log.split('generation skipped (unlaunchable): ', 1)[1].splitlines()[0]
                print(f'program not launchable on this image, no set: {path}: {why}', flush=True)
                jit.append((path, 'unlaunchable: ' + why))
            else:
                require(False, 'program serializer refused ' + path)
            continue
        data = blob.read_bytes()
        parsed = read_set(data, images, app=True)
        rows.append(dict(main_identity(data), file=blob.name, size=len(data), sha256=sha(blob),
                         loader_count=len(parsed['loaders'])))
    inventory = read(collection['inventory'])
    kept = set(paths) - {path for path, _ in jit}
    entries = {key: path for key, path in inventory['original_keys'].items()
               if not key.startswith('/cdhash/') and path in kept}
    retired = list(inventory['retired_programs']) + [
        dict(path=path, reason=reason,
             retired_keys=sorted(k for k, v in inventory['original_keys'].items() if v == path)) for path, reason in jit]
    for row in sorted(rows, key=lambda r: r['path'].encode()):
        if row['check_cdhash']:
            entries['/cdhash/' + row['cdhash']] = row['path']
    return write(directory / 'result.json', dict(schema=1, programs=rows,
                 required_program_paths=inventory['required_program_paths'],
                 retired_programs=retired, program_trie_entries=entries))


def _loaders(system, os_root, app, data, program_files, intake, assembly, meta, work, workers):
    """Cached and program prebuilt loaders (dyld-1378 serializer); returns the final program-input collection."""
    views = FilesystemViews(system=system, os_root=os_root, app=app, data=data, program_files=program_files)
    collection = collect_program_inputs(intake['capture-manifest.json']['path'], assembly['path'],
                                        views, work / 'program-inputs', worker=workers.get('program-inputs'))
    print('Build host loader serializer', flush=True)
    helper = loader(work / 'loader')
    cached = serialize(helper, assembly['path'], collection, work / 'cached', views=views, worker=workers.get('loader-serializer'))
    md = read(meta)
    allocation = md['outputs']['metadata-layout.json']
    layout = read(allocation)
    main, files, images, _ = cache_manifest(assembly['path'])
    blob = work / 'cached/cached-dylibs.pbl'
    decoded = read_set(blob.read_bytes(), images, app=False)
    addresses = work / 'cached/addresses.json'
    write(addresses, dict(base=layout['cached_pbl']['address'], alignment=8,
                         size=blob.stat().st_size, sha256=sha(blob),
                         loaders=[dict(index=i, path=row['path'], offset=row['offset'],
                                       address=layout['cached_pbl']['address'] + row['offset'])
                                  for i, row in enumerate(decoded['loaders'])]))
    source = intake['capture-manifest.json']
    _run(work, 'headers', 'tools/build-objc-tables.py', 'headers', '--candidate', main,
         '--subcache-count', files - 1, '--metadata-plan', md['outputs']['provider-objc/tables-input.json']['path'],
         '--allocation', allocation['path'], '--pbl-addresses', addresses, '--cached-pbl', blob,
         '--output-dir', work / 'headers', '--source-manifest', source['path'],
         '--source-manifest-sha256', source['sha256'], *(['--worker', workers['headers']] if 'headers' in workers else []))
    _run(work, 'cached-finalize', 'tools/finalize-cached-loaders.py', '--bootstrap-manifest', assembly['path'],
         '--header-report', work / 'headers/report.json', '--pbl-report', cached['path'], '--output', work / 'cached-family')
    cached_manifest = work / 'cached-family/build-report.json'
    final_collection = collect_program_inputs(source['path'], cached_manifest, views, work / 'final-program-inputs', worker=workers.get('program-inputs'))
    serialize(helper, cached_manifest, final_collection, work / 'cached-final', views=views, worker=workers.get('loader-serializer'))
    programs = serialize(helper, cached_manifest, final_collection, work / 'programs', programs=True,
                         cached=work / 'cached-final/cached-dylibs.pbl', worker=workers.get('loader-serializer'))
    _run(work, 'program-finalize', 'tools/finalize-program-loaders.py', '--cache-manifest', cached_manifest,
         '--program-report', programs['path'], '--program-report-sha256', programs['sha256'],
         '--source-manifest', source['path'], '--source-manifest-sha256', source['sha256'],
         '--output', work / 'final')
    return final_collection


@contextmanager
def _destination(output, combined):
    if not combined:
        yield output
        return
    from tempfile import TemporaryDirectory
    from .native_emit import _publish
    require(not output.exists() and not output.is_symlink(), 'output already exists')
    output.parent.mkdir(parents=True, exist_ok=True)
    with TemporaryDirectory(prefix='.cache-family-', dir=output.parent) as scratch:
        stage = Path(scratch) / 'family'
        yield stage
        _publish(stage, output)


def build(system, os_root, app, data, build_id, selection, work, output, program_files=None, swift_catalog=None,
          swift_runtime_toolchain=None, prebuilt_loaders=True, guest_catalogs=(), workers=None):
    from .native_session import current
    combined = current() is not None and ({'write-family', 'sidecars', 'verify'} <= (workers or {}).keys()
                                           or 'loaders' in (workers or {}))
    with _destination(output, combined) as destination:
        _build(system, os_root, app, data, build_id, selection, work, destination, program_files,
               swift_catalog, swift_runtime_toolchain, prebuilt_loaders, guest_catalogs, workers, combined)
    return output


def _build(system, os_root, app, data, build_id, selection, work, output, program_files, swift_catalog,
           swift_runtime_toolchain, prebuilt_loaders, guest_catalogs, workers, combined):
    work.mkdir(parents=True)
    print('Read cache and selected providers', flush=True)
    workers = workers or {}
    if workers:
        executable = next(iter(workers.values()))
        write(work / 'native-selection.json', dict(worker=pin(executable), phases=sorted(workers),
              producer=pin(Path(__file__)), entry=pin(Path(__file__).resolve().parents[2]/'make')))
    read_cache_worker = workers.get('read-cache')
    write_family_worker = workers.get('write-family')
    map_worker = workers.get('sidecars')
    if read_cache_worker is None:
        intake = prepare_inputs(os_root, system, build_id, work / 'intake', provider_profile=selection)
    else:
        from .native_intake import prepare_native
        intake = prepare_native(read_cache_worker, os_root, system, build_id, work / 'intake', selection)
    prepared = prepare_producer(work / 'intake', work / 'prepare', intake_pins=intake, build=build_id, prepare_worker=workers.get('prepare'))
    prep = prepared['report']
    structure = emit_structural(prep['path'], work / 'structural', preparation_sha256=prep['sha256'],
                                emit_worker=workers.get('emit'))['structural_manifest']
    meta = prepare_metadata(prep['path'], structure['path'], work / 'metadata',
                            preparation_sha256=prep['sha256'], structural_sha256=structure['sha256'],
                            swift_catalog=swift_catalog,swift_runtime_toolchain=swift_runtime_toolchain,
                            guest_catalogs=guest_catalogs, objc_worker=workers.get('metadata'))['report']
    patch = prepare_patch(prep['path'], meta['path'], structure['path'], work / 'patch',
                          preparation_sha256=prep['sha256'], metadata_sha256=meta['sha256'],
                          structural_sha256=structure['sha256'])
    global_ = prepare_global_objc(prep['path'], meta['path'], structure['path'], work / 'global',
                                 preparation_sha256=prep['sha256'], metadata_sha256=meta['sha256'],
                                 structural_sha256=structure['sha256'], workers=workers)['report']
    assembly = assemble_bootstrap(prep['path'], meta['path'], global_['path'], structure['path'],
                                 patch['patch_report']['path'], patch['lookup_report']['path'], work / 'assembled',
                                 preparation_sha256=prep['sha256'], metadata_sha256=meta['sha256'],
                                 global_sha256=global_['sha256'], structural_sha256=structure['sha256'],
                                 patch_sha256=patch['patch_report']['sha256'],
                                 lookup_sha256=patch['lookup_report']['sha256'])['assembled_manifest']
    from .swift_conformance import regenerate
    print('Rebuild Swift conformance lookups', flush=True)
    assembly = regenerate(assembly['path'], work / 'conformance', worker=workers.get('swift-conformance'))
    if 'loaders' in workers:
        # Everything after the conformance stage in one native operation, into the staged output folder.
        from .native_final import finish_loaders
        require(combined and prebuilt_loaders and swift_catalog and not guest_catalogs and program_files is None,
                'the native loaders phase covers the release build only')
        manifest = dict(json.loads(Path(assembly['path']).read_text()), _path=assembly['path'])
        md = read(meta)
        recipe = md['outputs']['swift/recipe.json']['path']
        receipt = finish_loaders(workers['loaders'], manifest, md['outputs']['metadata-layout.json']['path'],
                                 intake['capture-manifest.json'], dict(system=system, os=os_root, app=app, data=data),
                                 selection, intake['run-provenance.json']['path'],
                                 recipe, build_id, output)
        write(work / 'verified-family.json', receipt)
        return output
    md = read(meta)
    allocation = md['outputs']['metadata-layout.json']
    layout = read(allocation)
    source = intake['capture-manifest.json']
    if prebuilt_loaders:
        final_collection = _loaders(system, os_root, app, data, program_files, intake, assembly, meta, work, workers)
    else:
        # fold-in v1 (pm 2026-11-14): no loader sets. Nothing from the source cache's sets is carried; dyld uses
        # JIT loaders. The program-file views are not needed.
        print('Finish without prebuilt loaders', flush=True)
        _run(work, 'no-loaders', 'tools/finalize-no-loaders.py', '--bootstrap-manifest', assembly['path'],
             '--output', work / 'final')
        final_collection = None
    main, files, images, final_records = cache_manifest(work / 'final/build-report.json')
    source_info = read(source)
    original = CandidateFamily(source_info['main'], image_count=source_info['images'], subcache_count=source_info['cache_files'] - 1)
    try:
        exclusions = sidecars.calibrate(original, atlas.read(Path(source_info['main'] + '.atlas'), bytes(original.main.data[88:104])),
                                        Path(source_info['main'] + '.map').read_text(), map_worker=map_worker)
    finally:
        original.close()
    family = CandidateFamily(main, image_count=images, subcache_count=files - 1)
    try:
        if combined:
            expected_uuid = str(UUID(bytes=bytes(family.main.data[88:104])))
        left = interpose_sections(family)
        require(not left, f'interpose section left in cache images (dyld ignores it there): {left[:4]}')
        if not map_worker:
            value, text, _ = sidecars.derive(family, exclusions)
        swift_recipe = read(md['outputs']['swift/recipe.json']) if swift_catalog else None
        optimizations = inspect_optimizations(family, layout, swift_recipe, prebuilt_loaders=prebuilt_loaders)
        # The guest metadata provider, read back from the built cache: header v2 at the recipe's offset and the
        # region it names must parse before the family's sidecar may point at them (contract 3a).
        provider = (swift_recipe or {}).get('witness_runtime', {}).get('guest_provider')
        side = None
        if provider:
            from .guest_region import family_provider, sidecar
            base = family.main.mappings[0].address
            region_offset, region_size, entries = family_provider(family.read, base, provider['offset'])
            require((region_offset, region_size) == (provider['region_offset'], provider['region_size']),
                    'built provider header differs from its recipe')
            side = sidecar(bytes(family.main.data[88:104]), provider['offset'])
            optimizations['guest_records'] = dict(provider_offset=provider['offset'], region_offset=region_offset,
                                                  region_size=region_size, entries=entries)
    finally:
        family.close()
    metadata_dir = output.parent / 'metadata' if combined else output
    metadata_dir.mkdir(parents=True)
    if not combined:
        if write_family_worker:
            from .native_final import copy_members
            copy_members(write_family_worker, main, final_records, output)
        else:
            for path in main.parent.glob(BASE + '*'):
                subprocess.run(['cp', '-c', str(path), str(output / path.name)], check=True)
        if map_worker:
            from .native_final import derive_sidecars
            derive_sidecars(map_worker, output / main.name, images, files - 1, exclusions, output)
        else:
            atlas.write(output / (BASE + '.atlas'), value)
            (output / (BASE + '.map')).write_text(text)
    if side:
        from .guest_region import SIDECAR_NAME
        (metadata_dir / SIDECAR_NAME).write_bytes(side)
    selected = json.loads(Path(selection).read_text())['providers']
    (metadata_dir / 'retired-roots.txt').write_text(''.join(path.lstrip('/') + '\n' for path in selected.values()))
    optimizations['swift']['conformance'] = read(assembly)['conformance']
    write(metadata_dir / 'optimizations.json', optimizations)
    kept = {}
    if swift_catalog:
        recipe = md['outputs']['swift/recipe.json']['path']
        if write_family_worker:
            from .native_final import keep_recipes
            kept = keep_recipes(write_family_worker, recipe, metadata_dir)
        else:
            kept = keep_swift_recipes(recipe, metadata_dir)
    run = read(intake['run-provenance.json'])
    write(metadata_dir / 'provider-provenance.json', dict(schema=1, build=build_id, provider_sources=run['provider_sources']))
    # Include the inputs actually used for the family and executable loaders,
    # not just paths to a build machine's mounted volumes.
    plan = read(read(prep)['artifacts']['provider-plan.json'])
    root_files = load_root_manifest(final_collection['root']['path'])[0] if final_collection else {}
    inputs = {str(Path(row['path']).resolve()) for row in source_info['files']}
    inputs.update(str(Path(row['input_path']).resolve()) for row in plan['providers'])
    inputs.update(str(Path(row['physical_path']).resolve()) for row in root_files.values())
    inputs.update((str(Path(selection).resolve()), str(Path(system) / 'System/Library/CoreServices/SystemVersion.plist')))
    if swift_catalog:
        inputs.add(str(Path(swift_catalog).resolve()))
        capture_record = Path(swift_catalog).parent / 'build.json'
        if capture_record.is_file():
            inputs.add(str(capture_record.resolve()))
    inputs.update(str(Path(p).resolve()) for p in guest_catalogs)
    if swift_runtime_toolchain:
        inputs.update(str((Path(swift_runtime_toolchain)/name).resolve()) for name in ('runtime.o','relocate','build.json'))
    # These are external, source-built linker inputs, not products of this cache run.
    from .artifacts import helper
    for name in ('generator', 'objc-writer', 'swift-table-writer'):
        artifact = helper(name)
        if artifact is not None:
            inputs.add(str(artifact.resolve()))

    record = provenance(sorted(inputs), build=build_id, architecture='x86_64', providers=selected,
          images=images, cache_files=files, system=str(system), os=str(os_root),
          program_files=str(program_files) if program_files else None, native_acceptance='OPEN', optimizations=optimizations,
          prebuilt_loaders=prebuilt_loaders, sidecars=kept)
    from .artifacts import REPO as builder_root
    marker = builder_root / 'DEVELOPMENT.json'
    if marker.is_file():
        # a development builder (its own runtime object and template; maybe class records): never shippable
        record['development'] = dict(json.loads(marker.read_text()), class_records=_class_development())
    write(metadata_dir / 'build.json', record)
    if combined:
        from .native_final import finish_family
        from .native_emit import _publish
        output.mkdir()
        receipt = finish_family(write_family_worker, main, final_records, images, files - 1, exclusions, output, expected_uuid)
        for item in metadata_dir.iterdir():
            _publish(item, output / item.name)
        write(work / 'verified-family.json', receipt)
    elif 'verify' in workers:
        from .native_final import inventory
        write(work / 'verified-family.json', inventory(workers['verify'], output))
    return output


def _class_development():
    from .swift_class import DEVELOPMENT
    return DEVELOPMENT
