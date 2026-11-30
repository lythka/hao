"""make swiftmeta STAGE: the Swift metadata pipeline, one stage at a time, each with a manifest.

    capture    store raw target records once, tagged (image revision, cache UUID, process, script)
    normalize  raw records -> normalized keys (swift-runtime-graph summarize, swift-capture --captured)
    library    merge into the grow-only metadata library                       (refused: not in this repository)
    generate   expanded catalog -> filtered, gzipped catalog (swift-filter)
    rebuild    catalog + System views -> cache family (make), checked against an expected UUID and file hashes
    use        family -> runtime probes for the target (runtime-probes with the family's witness runtime recipe),
               and the summary of their trace (summarize-runtime)
    check      run a manifest's stage again into a new folder and compare every output byte for byte

Every stage writes NEW_OUTPUT/swiftmeta.json: the stage, its command, the date, the tool (this folder's source
SHA256, revision and checkout label, as a family's build.json records them), every input and output by SHA256, and
which outputs are records (logs, build.json and other files naming host paths or times) rather than products. Every
stage after capture is deterministic: `check` reruns it and requires equal products. A stage that needs a piece this
repository does not have yet refuses and names it; nothing is skipped silently.
"""
import argparse
import gzip
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import time
import uuid

from .exports import Refusal, require
from .swift_metadata import provenance

MAKE = Path(__file__).resolve().parents[2] / 'make'
MANIFEST = 'swiftmeta.json'
BASE = 'dyld_shared_cache_x86_64'
STAGES = ('capture', 'normalize', 'library', 'generate', 'rebuild', 'use')
CAPTURE_KINDS = ('trace', 'trace-stderr', 'constructions', 'reflection', 'swift-keys', 'inventory', 'vmmap')
# Files a step writes that name host paths or times; they are kept and hashed, but `check` does not compare them.
RECORD_NAMES = {'build.json', 'provider-provenance.json', 'swift-recipe.json.gz', 'swift-runtime-recipe.json',
                'profile.json'}

MISSING = {
    'library': 'the grow-only metadata library and its merge are not in this repository (the research library\'s '
               'metadata_library.py and FORMAT.md); pin the library as an input row and port the merge to a make '
               'subcommand first',
    'classify': 'classifying keys by origin (all-cache, guest closure, other entry-point kinds) needs the census '
                'subcommand, which the capture workstream is adding; pass --no-classify to normalize without it',
    'census': 'the per-process census of a booted image (served by the catalog, by static metadata, built at run '
              'time, guest closure) needs the census subcommand, which the capture workstream is adding',
    'swift-keys': 'hao\'s swift-key records are normalized by hao-runtime (tools/hao_swift_keys.py), not by this '
                  'repository',
    'inventory': 'the inventory daemon\'s records need its classifier, which the capture workstream folds in',
    'reflection': 'Remote Mirror captures are not wired into the driver yet: normalize them with make '
                  'swift-live-capture CACHE INVENTORY OUTPUT --captured REFLECTION',
    'vmmap': 'vmmap captures feed the census classifier (capture workstream); nothing normalizes them alone',
    'class': 'generic class metadata is not generated yet (the classes workstream adds it)',
    'other-kinds': 'tuple, function, existential, metatype and pack metadata are not generated yet (the kinds '
                   'workstream adds them)',
}
GENERATED_KINDS = ('struct', 'enum')


def refuse(piece):
    raise Refusal('swiftmeta: ' + MISSING[piece])


def sha256(path):
    with Path(path).open('rb') as stream:
        return hashlib.file_digest(stream, 'sha256').hexdigest()


def files(folder, skip=()):
    """Every regular file under FOLDER as (relative posix name, path), sorted; SKIP names top-level entries."""
    folder = Path(folder)
    return [(p.relative_to(folder).as_posix(), p) for p in sorted(folder.rglob('*'))
            if p.is_file() and not p.is_symlink() and p.relative_to(folder).parts[0] not in skip]


def is_record(name):
    parts = name.split('/')
    return parts[0] == 'logs' or parts[-1] in RECORD_NAMES or name == MANIFEST


def products(manifest):
    return {row['path']: row['sha256'] for row in manifest['outputs'] if not row['record']}


class Stage:
    """One stage run into a new OUTPUT folder: its steps' logs and the manifest."""

    def __init__(self, name, output, argv, deterministic=True):
        self.name, self.output, self.argv, self.deterministic = name, Path(output), argv, deterministic
        require(not self.output.exists(), f'swiftmeta {name}: {self.output} exists; give a new folder')
        self.output.mkdir(parents=True)
        self.inputs, self.steps, self.fields = [], [], {}
        self.skip = set()       # top-level folders kept for debugging (--keep-work), not outputs

    def input(self, role, path):
        path = Path(path)
        require(path.exists(), f'swiftmeta {self.name}: {role} {path} does not exist')
        rows = [(path.name, path)] if path.is_file() else files(path)
        for name, item in rows:
            self.inputs.append(dict(role=role, path=str(item.resolve()), size=item.stat().st_size,
                                    sha256=sha256(item)))
        return path

    def make(self, label, *arguments, run=subprocess.run):
        """Run `make SUBCOMMAND ...` with its output kept under logs/LABEL.log."""
        command = [sys.executable, '-I', '-B', str(MAKE), *map(str, arguments)]
        logs = self.output / 'logs'
        logs.mkdir(exist_ok=True)
        started = time.monotonic()
        with (logs / (label + '.log')).open('w') as log:
            result = run(command, stdout=log, stderr=subprocess.STDOUT)
        subcommand = str(arguments[0])
        subcommand = 'build' if subcommand.startswith('-') or os.sep in subcommand else subcommand
        self.steps.append(dict(label=label, subcommand=subcommand, argv=command[3:], returncode=result.returncode,
                               seconds=round(time.monotonic() - started, 3)))
        if result.returncode:
            self.write(verdict='FAIL')
            raise Refusal(f'swiftmeta {self.name}: make {subcommand} failed '
                          f'(exit {result.returncode}); see {logs / (label + ".log")}')
        return result

    def write(self, **fields):
        self.fields.update(fields)
        outputs = [dict(path=name, size=path.stat().st_size, sha256=sha256(path), record=is_record(name))
                   for name, path in files(self.output, skip=self.skip) if name != MANIFEST]
        inputs = sorted(self.inputs, key=lambda r: (r['role'], r['path']))
        record = provenance([], operation='swiftmeta', stage=self.name, argv=self.argv,
                            deterministic=self.deterministic, steps=self.steps, outputs=outputs,
                            **self.fields)
        record['inputs'] = inputs
        (self.output / MANIFEST).write_text(json.dumps(record, indent=2, sort_keys=True) + '\n')
        return record


def gzip_file(source, destination):
    """gzip with no name and no time, so equal input gives equal bytes."""
    with Path(source).open('rb') as stream, Path(destination).open('xb') as raw:
        with gzip.GzipFile(fileobj=raw, mode='wb', filename='', mtime=0, compresslevel=6) as out:
            shutil.copyfileobj(stream, out, 1 << 20)


def family_identity(folder):
    with (Path(folder) / BASE).open('rb') as stream:
        header = stream.read(104)
    require(len(header) == 104 and header.startswith(b'dyld_v1'), f'not a dyld cache: {folder / BASE}')
    return str(uuid.UUID(bytes=header[88:104]))


def compare_family(folder, expected):
    """Differences between the family in FOLDER and an expected {cache_uuid, files} record (empty when equal)."""
    found = {p.name: sha256(p) for p in sorted(Path(folder).glob(BASE + '*'))}
    want = expected['files']
    problems = []
    if set(found) != set(want):
        problems.append(dict(problem='file list', missing=sorted(set(want) - set(found)),
                             extra=sorted(set(found) - set(want))))
    problems += [dict(problem='sha256', file=name, expected=want[name], found=found[name])
                 for name in sorted(set(found) & set(want)) if found[name] != want[name]]
    identity = family_identity(folder)
    if identity != str(uuid.UUID(expected['cache_uuid'])):
        problems.append(dict(problem='uuid', expected=expected['cache_uuid'], found=identity))
    return problems


# Stages -------------------------------------------------------------------------------------------------------------

def capture(a, argv):
    """Raw records are not reproducible (ASLR, timing): they are stored once, tagged and hashed. The target runs
    the bundles that swift-runtime-graph prepare, swift-capture --prepare-only and swift-live-capture prepare make."""
    stage = Stage('capture', a.output, argv, deterministic=False)
    tags = dict(image_revision=a.image_revision, cache_uuid=str(uuid.UUID(a.cache_uuid)), process=a.process,
                script=a.script)
    raw = stage.output / 'raw'
    raw.mkdir()
    rows = []
    for item in a.raw:
        kind, _, path = item.partition('=')
        require(kind in CAPTURE_KINDS and path, f'swiftmeta capture: give KIND=PATH, KIND one of {CAPTURE_KINDS}')
        source = stage.input(kind, path)
        require(source.is_file(), f'swiftmeta capture: {source} is not a file')
        name = f'{kind}-{source.name}'
        require(not (raw / name).exists(), f'swiftmeta capture: two records named {name}')
        shutil.copyfile(source, raw / name)
        rows.append(dict(kind=kind, file='raw/' + name))
    (stage.output / 'capture.json').write_text(json.dumps(dict(schema=1, tags=tags, records=rows), indent=2,
                                                          sort_keys=True) + '\n')
    stage.write(tags=tags)
    return stage.output


def normalize(a, argv):
    capture_dir = Path(a.capture)
    record = json.loads((capture_dir / 'capture.json').read_text())
    kinds = {row['kind'] for row in record['records']}
    for kind in sorted(kinds & {'swift-keys', 'inventory', 'reflection', 'vmmap'}):
        refuse(kind)
    if not a.no_classify:
        refuse('classify')
    if kinds & {'trace', 'trace-stderr'}:
        require(a.graph_profile, 'swiftmeta normalize: a trace needs --graph-profile (swift-runtime-graph prepare\'s '
                                 'profile.json)')
    if 'constructions' in kinds:
        require(a.cache and a.recipe, 'swiftmeta normalize: native constructions need --cache and --recipe')
    stage = Stage('normalize', a.output, argv)
    stage.input('capture', capture_dir)
    traces = [row for row in record['records'] if row['kind'] == 'trace']
    errors = [row for row in record['records'] if row['kind'] == 'trace-stderr']
    require(len(errors) == len(traces), 'swiftmeta normalize: each trace needs its trace-stderr record')
    for index, (trace, error) in enumerate(zip(traces, errors)):
        stage.input('graph-profile', a.graph_profile)
        stage.make(f'graph-{index}', 'swift-runtime-graph', 'summarize', a.graph_profile,
                   capture_dir / trace['file'], capture_dir / error['file'], stage.output / f'graph-{index}.json')
    for index, row in enumerate(r for r in record['records'] if r['kind'] == 'constructions'):
        stage.input('cache', a.cache)
        stage.input('recipe', a.recipe)
        stage.make(f'constructions-{index}', 'swift-capture', a.cache, a.recipe,
                   stage.output / f'constructions-{index}', '--captured', capture_dir / row['file'])
    stage.write(tags=record['tags'], omitted=['classify (census subcommand not in this tree)'])
    return stage.output


def library(a, argv):
    refuse('library')


def generate(a, argv):
    kinds = set(a.kinds.split(',')) if a.kinds else set(GENERATED_KINDS)
    if 'class' in kinds:
        refuse('class')
    if kinds - set(GENERATED_KINDS) - {'class'}:
        refuse('other-kinds')
    stage = Stage('generate', a.output, argv)
    stage.input('expanded', a.expanded)
    stage.input('allocation', a.allocation)
    stage.input('replay', a.replay)
    stage.make('swift-filter', 'swift-filter', a.expanded, a.allocation, a.replay, stage.output / 'filter')
    gzip_file(stage.output / 'filter/catalog.json', stage.output / 'swift-catalog.json.gz')
    catalog = stage.output / 'swift-catalog.json.gz'
    verdict = {}
    if a.expect_sha256:
        found = sha256(catalog)
        verdict = dict(expected_sha256=a.expect_sha256, verdict='PASS' if found == a.expect_sha256 else 'FAIL')
    stage.write(kinds=sorted(kinds), catalog_sha256=sha256(catalog), **verdict)
    require(verdict.get('verdict') != 'FAIL', f'swiftmeta generate: {catalog} is {sha256(catalog)}, '
                                              f'expected {a.expect_sha256}')
    return stage.output


def rebuild(a, argv):
    views = (a.system, a.os, a.app, a.data)
    require(bool(a.image) != any(views) and (a.image or all(views)),
            'swiftmeta rebuild: give IMAGE, or all of --system, --os, --app and --data')
    expected = json.loads(Path(a.expect).read_text()) if a.expect else None
    stage = Stage('rebuild', a.output, argv)
    catalog = stage.input('catalog', a.catalog)
    for name in a.features:
        if name.endswith('.json'):
            stage.input('features', name)
        else:
            stage.input('features', MAKE.parent / 'features' / (name + '.json'))
    if a.expect:
        stage.input('expect', a.expect)
    work = stage.output / 'work'
    if catalog.suffix == '.gz':           # the release row is gzipped; the producer reads JSON
        unpacked = stage.output / 'work-catalog/catalog.json'
        unpacked.parent.mkdir()
        with gzip.open(catalog, 'rb') as source, unpacked.open('xb') as out:
            shutil.copyfileobj(source, out, 1 << 20)
        catalog = unpacked
    command = ['--features', *a.features, '--swift-catalog', catalog, '--work', work,
               '--output', stage.output / 'family']
    command += [a.image] if a.image else ['--system', a.system, '--os', a.os, '--app', a.app, '--data', a.data]
    if a.program_files:
        command += ['--program-files', a.program_files]
    if a.keep_work:
        stage.skip.update(('work', 'work-catalog'))
    try:
        stage.make('build', *command)
    finally:
        if not a.keep_work:
            for path in (work, stage.output / 'work-catalog'):
                if path.exists():
                    shutil.rmtree(path)
    family = stage.output / 'family'
    fields = dict(cache_uuid=family_identity(family),
                  sidecars=sorted(p.name for p in family.iterdir() if p.name.startswith('swift-')))
    if expected:
        problems = compare_family(family, expected)
        fields.update(expected_uuid=expected['cache_uuid'], verdict='FAIL' if problems else 'PASS',
                      problems=problems)
    stage.write(**fields)
    require(fields.get('verdict') != 'FAIL', f'swiftmeta rebuild: the family differs from {a.expect}: '
                                             f'{fields.get("problems", [])[:3]}')
    return stage.output


def use(a, argv):
    if a.census:
        refuse('census')
    family = Path(a.family)
    recipe = Path(a.runtime_recipe) if a.runtime_recipe else family / 'swift-runtime-recipe.json'
    require(recipe.is_file(), f'swiftmeta use: {family} has no swift-runtime-recipe.json (a family built before the '
                              'producer kept it); rebuild it, or give --runtime-recipe from its build\'s work folder')
    stage = Stage('use', a.output, argv)
    for name in sorted(p.name for p in family.glob(BASE + '*')):
        stage.input('family', family / name)
    stage.input('runtime-recipe', recipe)
    stage.input('dyld', a.dyld)
    command = ['runtime-probes', family / BASE, a.dyld, stage.output / 'probes', '--runtime-recipe', recipe]
    if a.catalog:
        stage.input('catalog', a.catalog)
        command += ['--swift-catalog', a.catalog]
    stage.make('runtime-probes', *command)
    if a.trace:
        stage.input('trace', a.trace)
        summary = ['summarize-runtime', stage.output / 'probes/profile.json', a.trace,
                   stage.output / 'runtime-summary.json']
        if a.stderr:
            stage.input('stderr', a.stderr)
            summary += ['--stderr', a.stderr]
        stage.make('summarize-runtime', *summary)
    stage.write(cache_uuid=family_identity(family),
                pending=None if a.trace else 'run probes/runtime.d on the target, then use --trace')
    return stage.output


def check(a, argv):
    """Run MANIFEST's stage again into a new OUTPUT and require the same inputs and products."""
    manifest = json.loads(Path(a.manifest).read_text())
    require(manifest.get('operation') == 'swiftmeta' and manifest['stage'] in STAGES, 'not a swiftmeta manifest')
    require(manifest['deterministic'], f'swiftmeta check: {manifest["stage"]} is not deterministic (raw records)')
    for row in manifest['inputs']:
        require(Path(row['path']).is_file() and sha256(row['path']) == row['sha256'],
                f'swiftmeta check: input changed or missing: {row["path"]}')
    rerun = list(manifest['argv'])
    rerun[rerun.index('--output') + 1] = str(a.output)
    require(main(rerun) == 0, f'swiftmeta check: the rerun of {manifest["stage"]} stopped')
    again = json.loads((Path(a.output) / MANIFEST).read_text())
    first, second = products(manifest), products(again)
    differ = sorted(n for n in set(first) | set(second) if first.get(n) != second.get(n))
    print(json.dumps(dict(stage=manifest['stage'], products=len(first), differ=differ), indent=2))
    require(not differ, f'swiftmeta check: {len(differ)} products differ: {differ[:5]}')
    return Path(a.output)


def parser():
    p = argparse.ArgumentParser(prog='make swiftmeta', description=__doc__,
                                formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = p.add_subparsers(dest='stage', required=True)

    s = sub.add_parser('capture', help='store raw target records, tagged')
    s.add_argument('--output', type=Path, required=True)
    for name in ('image-revision', 'cache-uuid', 'process', 'script'):
        s.add_argument('--' + name, required=True)
    s.add_argument('raw', nargs='+', help='KIND=PATH; KIND: ' + ', '.join(CAPTURE_KINDS))

    s = sub.add_parser('normalize', help='raw records -> normalized keys')
    s.add_argument('--output', type=Path, required=True)
    s.add_argument('--capture', type=Path, required=True, help='a capture stage output')
    s.add_argument('--graph-profile', type=Path, help='swift-runtime-graph prepare profile.json for traces')
    s.add_argument('--cache', type=Path, help='main cache file the native constructions ran against')
    s.add_argument('--recipe', type=Path, help='the swift-capture recipe of those constructions')
    s.add_argument('--no-classify', action='store_true', help='normalize without classifying keys by origin')

    s = sub.add_parser('library', help='merge into the metadata library (not in this repository yet)')
    s.add_argument('--output', type=Path)

    s = sub.add_parser('generate', help='expanded catalog -> filtered, gzipped catalog')
    s.add_argument('--output', type=Path, required=True)
    s.add_argument('--expanded', type=Path, required=True, help='metadata-expand catalog.json')
    s.add_argument('--allocation', type=Path, required=True, help='its verification/allocation.json')
    s.add_argument('--replay', type=Path, required=True, help='that layout\'s native replay JSONL, run to the end')
    s.add_argument('--kinds', help='comma-separated metadata kinds; generated today: ' + ', '.join(GENERATED_KINDS))
    s.add_argument('--expect-sha256', help='the gzipped catalog must have this SHA256 (the hardening gate)')

    s = sub.add_parser('rebuild', help='catalog + System views -> cache family')
    s.add_argument('--output', type=Path, required=True)
    s.add_argument('image', nargs='?', type=Path, help='a disk image (make mounts it read-only)')
    for name in ('system', 'os', 'app', 'data', 'program-files'):
        s.add_argument('--' + name, type=Path)
    s.add_argument('--catalog', type=Path, required=True, help='swift-catalog.json or .json.gz')
    s.add_argument('--features', nargs='+', required=True)
    s.add_argument('--expect', type=Path, help='{cache_uuid, files} record, e.g. pipeline/cache-rebuild/26B131.json')
    s.add_argument('--keep-work', action='store_true')

    s = sub.add_parser('use', help='family -> runtime probes; their trace -> summary')
    s.add_argument('--output', type=Path, required=True)
    s.add_argument('--family', type=Path, required=True)
    s.add_argument('--dyld', type=Path, required=True, help='the target\'s /usr/lib/dyld')
    s.add_argument('--catalog', type=Path, help='the catalog installed in the family (JSON)')
    s.add_argument('--runtime-recipe', type=Path,
                   help='the witness runtime recipe; default FAMILY/swift-runtime-recipe.json')
    s.add_argument('--trace', type=Path, help='the probes\' trace from the target')
    s.add_argument('--stderr', type=Path)
    s.add_argument('--census', action='store_true', help='classify every key the trace met')

    s = sub.add_parser('check', help='run a manifest\'s stage again and compare its products')
    s.add_argument('manifest', type=Path)
    s.add_argument('--output', type=Path, required=True)
    return p


def absolute_argument(text, previous=None):
    """A path argument made absolute, so a manifest's command reruns from anywhere (KIND=PATH keeps its KIND)."""
    if text.startswith('-') or not (os.sep in text or previous == '--output' or Path(text).exists()):
        return text
    kind, equals, path = text.partition('=')
    if equals and kind in CAPTURE_KINDS:
        return kind + '=' + str(Path(path).resolve())
    return str(Path(text).resolve())


def main(argv):
    a = parser().parse_args(argv)
    absolute = [absolute_argument(x, p) for p, x in zip([None, *argv], argv)]
    action = dict(capture=capture, normalize=normalize, library=library, generate=generate, rebuild=rebuild,
                  use=use, check=check)[a.stage]
    try:
        output = action(a, absolute)
    except Refusal as error:
        print(error, file=sys.stderr)
        return 5
    print(output)
    return 0
