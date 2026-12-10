"""Turn upstream static type expressions into matching-runtime generation requests."""
from collections import Counter
import json
import sys
from pathlib import Path

from analysis import UNIT, command, provenance, read_jsonl, write_json

# The shared-cache unit owns the graph and runtime/installation backends.
sys.path.insert(0, str(UNIT.parents[1] / "cryptex/rebuild/src"))
from dyld_rebuild.metadata_graph import MetadataGraph


def walk(node):
    yield node
    for child in node.get('children', []):
        yield from walk(child)


def sources(data, prefix=''):
    """Retain each declaration/field/associated-type/type-reference source, including failures. PREFIX names the
    inventory the rows come from when several are combined (a binary and the cache images it links)."""
    rows = []
    for i, field in enumerate(data['fields']):
        rows.append(dict(source=f'fields/{i}', name=field['mangled']))
        for j, prop in enumerate(field['properties']):
            rows.append(dict(source=f'fields/{i}/properties/{j}', name=prop['mangled']))
    for i, assoc in enumerate(data['associated_types']):
        rows.append(dict(source=f'associated_types/{i}', name=assoc['mangled']))
        for j, alias in enumerate(assoc['aliases']):
            rows.append(dict(source=f'associated_types/{i}/aliases/{j}', name=alias['mangled']))
    for i, conformance in enumerate(data['conformances']):
        rows.append(dict(source=f'conformances/{i}', name=conformance['mangled']))
    # Every name the image's __swift5_typeref section holds (static-mirror/scan-json.h typeReferences): the type
    # expressions its code instantiates by mangled name, beyond the reflection records above. Names the reader
    # could not resolve or remangle stay as failures.
    for i, ref in enumerate(data.get('type_references', [])):
        rows.append(dict(source=f'type_references/{i}', name=ref.get('mangled')))
    if prefix:
        for row in rows:
            row['source'] = prefix + row['source']
    return rows


def nominal_module(node):
    """Follow declaration contexts only, never a generic argument's module."""
    if node['kind'] == 'Module':
        return node['text']
    if node.get('children'):
        return nominal_module(node['children'][0])
    return None


def opaque_plan(requests, trees, owners):
    """Use upstream descriptor schemas and let the native runtime build witnesses."""
    by_name = {r['name']: r for r in requests}
    definitions, identities, visiting, loads = [], {}, set(), set()
    def construct(name):
        if name in identities:
            return identities[name]
        if name in visiting:
            raise ValueError('recursive opaque constructor dependency')
        visiting.add(name)
        try:
            if name in by_name:
                source = by_name[name]
                if source.get('error'):
                    raise ValueError(source['error'])
                params, args = source['parameters'], source['arguments']
                if source['flags'] & ~2 or any(p['kind'] != 0 for p in params):
                    raise ValueError('opaque constructor has pack or value parameters')
                if len(params) != len(args) or any(a is None for a in args):
                    raise ValueError('opaque generic arguments are incomplete')
                if source['ordinal'] >= source['underlying_types']:
                    raise ValueError('opaque ordinal outside descriptor')
                arguments = [construct(a) for p, a in zip(params, args) if p['key']]
                requirements = [r for r in source['requirements'] if r['key']]
                if any(r['kind'] != 0 or r['pack'] or r['value'] or r.get('objc') for r in requirements):
                    raise ValueError('opaque key requirement needs another runtime operation')
                if len(arguments)+len(requirements) != source['key_arguments']:
                    raise ValueError('opaque constructor key width differs')
                loads.add(source['descriptor_reference']['image'])
                row = dict(operation='opaque', descriptor_reference=source['descriptor_reference'],
                           context_reference=source['context_reference'], ordinal=source['ordinal'],
                           key_arguments=source['key_arguments'], arguments=arguments, requirements=requirements)
            else:
                tree = trees.get(name, {}).get('tree')
                if not tree:
                    raise ValueError('opaque argument has no compiler type tree')
                nodes = list(walk(tree))
                if any(n['kind'].startswith(('Dependent', 'Opaque', 'Pack')) or n['kind']=='AnonymousContext'
                       for n in nodes):
                    raise ValueError('opaque argument still requires generic or image context')
                modules = {n['text'] for n in nodes if n['kind']=='Module'}
                if any(not owners.get(m) for m in modules):
                    raise ValueError('opaque argument requires non-cache image')
                for module in modules:
                    loads.update(owners[module])
                row = dict(operation='resolve', name=name)
            identity = str(len(definitions)+1)
            definitions.append(dict(row, id=identity))
            identities[name] = identity
            return identity
        finally:
            visiting.discard(name)
    records, coverage = [], []
    for name, source in sorted(by_name.items()):
        row = dict(name=name)
        try:
            identity = construct(name)
            records.append(dict(name=name, owner=source['descriptor_reference']['image'], dependency=identity))
            row['state'] = 'runtime_opaque_constructor_candidate'
        except (ValueError, KeyError) as error:
            row.update(state='unresolved', reason=str(error))
        coverage.append(row)
    by_id = {d['id']: d for d in definitions}
    used = set()
    def include(identity):
        if identity in used:
            return
        used.add(identity)
        for child in by_id[identity].get('arguments', []):
            include(child)
    for record in records:
        include(record['dependency'])
    return [d for d in definitions if d['id'] in used], records, coverage, loads


def plan(source_rows, trees, owners, base, opaque=()):
    types, failures = {}, []
    for source in source_rows:
        result = trees.get(source['name'], {})
        if 'tree' not in result:
            failures.append(dict(source, reason=result.get('error', 'upstream type unavailable')))
            continue
        for node in walk(result['tree']):
            children = node.get('children', [])
            if node['kind'] != 'Type' or not children or not (
                    children[0]['kind'].startswith('BoundGeneric') or children[0]['kind'] == 'Metatype'):
                continue
            name = node.get('mangled')
            if not name:
                failures.append(dict(source, reason='upstream could not remangle nested type'))
                continue
            types.setdefault(name, dict(tree=node, sources=set()))['sources'].add(source['source'])
    existing = {r['name'] for r in base['records']}
    records, coverage, loads = [], [], set()
    for name, item in sorted(types.items()):
        node = item['tree']
        all_nodes = list(walk(node))
        modules = sorted({n['text'] for n in all_nodes if n['kind'] == 'Module'})
        missing = [m for m in modules if not owners.get(m)]
        abstract = sorted({n['kind'] for n in all_nodes if
                           n['kind'].startswith(('Dependent', 'Opaque', 'Pack')) or
                           n['kind'] in ('GenericTypeParamDecl', 'GenericTypeParamType')})
        anonymous = any(n['kind'] == 'AnonymousContext' for n in all_nodes)
        module = nominal_module(node)
        row = dict(name=name, display=node.get('display'), modules=modules,
                   sources=sorted(item['sources']), existing_catalog_name=name in existing)
        if abstract:
            row.update(state='requires_generic_or_opaque_context', details=abstract)
        elif anonymous:
            row.update(state='requires_image_context_identity')
        elif missing:
            row.update(state='requires_non_cache_image', details=missing)
        elif not owners.get(module):
            row.update(state='owner_unresolved', details=module)
        else:
            row.update(state='runtime_generation_candidate')
            # The Swift resolver supplies canonical metadata and witnesses for
            # this complete expression. No ABI-specific witness construction here.
            records.append(dict(name=name, owner=owners[module][0]))
            for m in modules:
                loads.update(owners[m])
        coverage.append(row)
    definitions = []
    if opaque:
        definitions, more, opaque_coverage, extra_loads = opaque_plan(opaque, trees, owners)
        records.extend(more)
        loads.update(extra_loads)
    report = dict(sources=len(source_rows), source_failures=failures,
                  type_expressions=len(coverage),
                  states=dict(Counter(r['state'] for r in coverage)), entries=coverage,
                  scope='Concrete expressions in static reflection sections. Not full machine-code '
                        'dependency closure or successful generation. Retained names do not prove '
                        'coverage of every metadata-key variant. All unsupported expressions stay listed.')
    if opaque:
        report['opaque_entries'] = opaque_coverage
        report['opaque_states'] = dict(Counter(r['state'] for r in opaque_coverage))
    graph = MetadataGraph.from_plan(definitions, records, loads)
    graph.frontend_evidence(report)
    return graph.document, report


def run(args):
    out = args.output.resolve()
    out.mkdir(parents=True, exist_ok=False)
    semantic = args.semantic.resolve()
    rows = sources(json.loads((semantic / 'types.json').read_text()))
    names = sorted({r['name'] for r in rows if r['name']})
    opaque_path = semantic / 'cache-view/opaque-requests.json'
    opaque = json.loads(opaque_path.read_text())['requests'] if opaque_path.exists() else []
    names = sorted(set(names) | {r['name'] for r in opaque} |
                   {a for r in opaque for a in r['arguments'] if a})
    executable = args.toolchain.resolve() / 'build/swift-type-graph-json'
    command([str(executable)], out / 'type-trees.jsonl', stdin=''.join(json.dumps(n)+'\n' for n in names))
    trees = {r['input']: r for r in read_jsonl(out / 'type-trees.jsonl')}
    owners_doc = json.loads(args.owners.read_text())
    owners = owners_doc.get('owners', owners_doc)
    graph, report = plan(rows, trees, owners, json.loads(args.base_catalog.read_text()), opaque)
    graph['inputs'] = sorted(json.loads((semantic/'build.json').read_text()).get('binary_inputs', []),
                             key=lambda row: row['sha256'])
    write_json(out / 'graph.json', graph)
    write_json(out / 'coverage.json', report)
    write_json(out / 'build.json', provenance(
        [semantic / 'types.json', semantic / 'build.json', args.owners, args.base_catalog,
         executable, args.toolchain.resolve() / 'build.json', UNIT / 'static-mirror/type-graph.cpp', Path(__file__),
         UNIT.parent / 'shared-cache/src/dyld_rebuild/metadata_graph.py']
        + ([opaque_path] if opaque else []),
        operation='static-type-generation-graph'))
    print(json.dumps({k: v for k, v in report.items() if k not in ('entries', 'source_failures', 'opaque_entries')}, indent=2))


def add_command(commands):
    p = commands.add_parser('graph', help='make a portable dependency graph from concrete static type expressions')
    for name in ('semantic', 'toolchain', 'owners', 'base_catalog', 'output'):
        p.add_argument(name, type=Path)
    p.set_defaults(run=run)
