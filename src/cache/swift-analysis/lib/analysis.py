"""Use LLVM, dyld_info and Swift's demangler as the binary-format authorities."""
import argparse
from bisect import bisect_right
from collections import Counter
from datetime import datetime, timezone
import hashlib
import gzip
import json
from pathlib import Path
import re
import subprocess
import sys
import os
import shutil
import zipfile

UNIT = Path(__file__).resolve().parents[1]
REVISION = 17
GHIDRA_SHA256 = '2c2cd776db3c1f6a097ba418922378ac3649cadd5e844a6f5f088ae628a7be67'
INSTRUCTION = re.compile(r'^([0-9a-fA-F]+):\s+(\S+)(?:\s+(.*))?$')
CONFORMANCE = re.compile(r'protocol conformance\[(\d+)\]: type: (.*), protocol: (.*), conformance: (0x[0-9A-Fa-f]+), flags: (0x[0-9A-Fa-f]+)')


def write_json(path, data):
    path.write_text(json.dumps(data, indent=2, sort_keys=True) + '\n')


def read_jsonl(path):
    # LLVM's JSON writer may emit U+0085/U+2028/U+2029 inside strings. Python
    # splitlines treats those as separators; a JSON Lines stream does not.
    with path.open() as stream:
        for line in stream:
            yield json.loads(line)


def digest(path):
    h = hashlib.sha256()
    with path.open('rb') as f:
        for data in iter(lambda: f.read(1024 * 1024), b''):
            h.update(data)
    return h.hexdigest()


def command(args, output=None, stdin=None):
    if output:
        with output.open('w') as f, output.with_suffix(output.suffix + '.stderr').open('w') as e:
            subprocess.run(args, stdout=f, stderr=e, input=stdin, text=True, check=True)
    else:
        return subprocess.check_output(args, text=True, input=stdin)


def function_starts(text):
    return sorted(set(int(line, 16) for line in text.splitlines()
                      if re.fullmatch(r'[0-9a-fA-F]{8,16}', line.strip())))


def transfer_inventory(lines, starts):
    """Retain indirect edges and undecoded instructions; neither is a resolved call."""
    transfers, undecoded = [], []
    counts = Counter()
    previous = None
    for line in lines:
        if line.startswith('('):
            previous = None
        match = INSTRUCTION.match(line)
        if not match:
            continue
        address, mnemonic, operands = match.groups()
        address = int(address, 16)
        # LLVM omits an arm64 instruction entirely on decode failure. A gap is
        # retained even when the diagnostic does not give its address.
        if previous is not None and address > previous + 4:
            undecoded.append(dict(address=hex(previous + 4), end=hex(address),
                                  reason='disassembly_gap'))
        previous = address
        operands = operands or ''
        counts['instructions'] += 1
        index = bisect_right(starts, address) - 1
        owner = starts[index] if index >= 0 else None
        if mnemonic in ('.long', '.word', '<unknown>'):
            undecoded.append(dict(address=hex(address), text=line.strip()))
        if mnemonic not in ('b', 'bl', 'br', 'blr', 'braa', 'brab', 'braaz', 'brabz',
                            'blraa', 'blrab', 'blraaz', 'blrabz'):
            continue
        symbol_match = re.search(r'symbol stub for: (\S+)', operands)
        symbol = symbol_match.group(1) if symbol_match else None
        target_match = re.match(r'0x([0-9a-fA-F]+)\b', operands)
        target = int(target_match.group(1), 16) if target_match else None
        same_function = (target is not None and owner is not None and target >= owner
                         and index + 1 < len(starts) and target < starts[index + 1])
        # The final function's end is not implied by LC_FUNCTION_STARTS. Keep its
        # branches in the unresolved inventory rather than guessing its extent.
        if mnemonic == 'b' and same_function:
            continue
        kind = ('direct_call' if mnemonic == 'bl' else 'direct_branch') if target is not None else 'indirect_transfer'
        row = dict(address=hex(address), function=hex(owner) if owner is not None else None,
                   instruction=mnemonic, target=hex(target) if target is not None else None,
                   symbol=symbol, kind=kind)
        if symbol and symbol.startswith(('_$s', '_$S')) and symbol.endswith('Ma'):
            row['role'] = 'metadata_accessor'
        elif symbol == '_swift_getWitnessTable':
            row['role'] = 'witness_table'
        elif symbol and symbol.startswith('_swift_'):
            row['role'] = 'swift_runtime'
        else:
            row['role'] = 'other'
        transfers.append(row)
    return transfers, undecoded, counts


def conformances(text):
    rows = []
    for line in text.splitlines():
        m = CONFORMANCE.search(line)
        if m:
            index, name, protocol, address, flags = m.groups()
            rows.append(dict(index=int(index), type=name, protocol=protocol,
                             address=hex(int(address, 16)), flags=hex(int(flags, 16))))
    return rows


def demangle_trees(text):
    """Preserve the compiler's full tree, including unknown kinds and failures."""
    result, name, lines = {}, None, []
    for line in text.splitlines():
        if line.startswith('Demangling for '):
            if name is not None:
                result[name] = '\n'.join(lines).strip()
            name, lines = line[len('Demangling for '):], []
        elif name is not None:
            lines.append(line)
    if name is not None:
        result[name] = '\n'.join(lines).strip()
    return result


def swift_sections(headers):
    rows, row = [], None
    for line in headers.splitlines():
        if line.startswith('Load command'):
            row = None
        fields = line.split()
        if len(fields) == 2 and fields[0] == 'sectname':
            row = dict(name=fields[1])
            if fields[1].startswith('__swift5_'):
                rows.append(row)
        elif row is not None and len(fields) == 2 and fields[0] in ('segname', 'addr', 'size'):
            row[fields[0]] = fields[1] if fields[0]=='segname' else int(fields[1], 16)
    return rows


def image_identity(headers):
    identity, segment, segment_command = dict(segments={}), None, False
    for line in headers.splitlines():
        fields = line.split()
        if line.startswith('Load command'):
            segment, segment_command = None, False
        elif fields == ['cmd', 'LC_SEGMENT_64']:
            segment_command = True
        elif len(fields)==2 and fields[0]=='segname' and segment_command:
            segment = fields[1]
        elif len(fields)==2 and fields[0]=='vmaddr' and segment is not None:
            identity['segments'][segment] = int(fields[1],16)
            segment_command = False
        elif len(fields)==2 and fields[0]=='uuid':
            identity['uuid'] = fields[1].lower()
    return identity


def match_observed(types, identity, graph):
    by_address = {t['address']:t for t in types if 'address' in t}
    rows = []
    for root in graph['roots']:
        ref = root.get('descriptor_reference')
        if not ref or 'section' in ref:
            continue
        row = dict(root=root['root'], observed_name=root['observed_name'], reference=ref)
        if ref['image_uuid'].lower() != identity.get('uuid'):
            row['state'] = 'different_image_uuid'
        elif ref['segment'] not in identity['segments']:
            row['state'] = 'segment_not_found'
        else:
            address = hex(identity['segments'][ref['segment']]+ref['offset'])
            row['descriptor_address'] = address
            descriptor = by_address.get(address)
            if descriptor is None:
                row['state'] = 'not_in_type_table'
            elif descriptor['status']!='parsed':
                row['state'] = 'descriptor_parse_failed'
            else:
                row.update(state='matched_descriptor', name=descriptor['name'], kind=descriptor['kind'],
                           generic_parameters=descriptor.get('generic_parameters',0),
                           key_arguments=descriptor.get('key_arguments',0),
                           generic_requirements=descriptor.get('generic_requirements',0),
                           parameter_schema=descriptor.get('parameter_schema',[]),
                           requirement_schema=descriptor.get('requirement_schema',[]),
                           generation_state='not_generated')
        rows.append(row)
    return rows


def descriptors(args):
    out = args.output.resolve()
    out.mkdir(parents=True, exist_ok=False)
    source, ghidra = args.binary.resolve(), args.ghidra.resolve()
    command(['xcrun','lipo',str(source),'-thin',args.arch,'-output',str(out/'input.macho')])
    command(['xcrun','llvm-objdump','--macho','--private-headers',str(out/'input.macho')],out/'headers.txt')
    identity = image_identity((out/'headers.txt').read_text())
    write_json(out/'identity.json',identity)
    (out/'project').mkdir()
    invocation = [str(ghidra/'support/analyzeHeadless'),str(out/'project'),'types','-import',
                  str(out/'input.macho'),'-noanalysis','-scriptPath',str(UNIT/'ghidra'),
                  '-postScript','ExportSwiftTypes.java',str(out/'types.json')]
    with (out/'ghidra.log').open('w') as log:
        subprocess.run(invocation,env=dict(os.environ,JAVA_HOME=str(args.java_home.resolve())),
                       stdout=log,stderr=subprocess.STDOUT,check=True)
    types = json.loads((out/'types.json').read_text())
    declared = sum(s['size']//4 for s in swift_sections((out/'headers.txt').read_text()) if s['name']=='__swift5_types')
    summary = dict(declared_type_slots=declared, exported_type_slots=len(types),
                   unvisited_type_slots=declared-len(types),
                   states=dict(Counter(t['status'] for t in types)),identity=identity)
    inputs = [source,Path(__file__),UNIT/'ghidra/ExportSwiftTypes.java',ghidra/'Ghidra/application.properties']
    if args.observed_graph:
        matches = match_observed(types,identity,json.loads(args.observed_graph.read_text()))
        write_json(out/'observed-dependencies.json',matches)
        summary['observed_descriptor_states'] = dict(Counter(r['state'] for r in matches))
        summary['scope'] = 'Image-owned descriptor references, joined by exact image UUID and segment offset. Matching does not instantiate metadata or resolve witness tables.'
        inputs.append(args.observed_graph)
    write_json(out/'summary.json',summary)
    inputs += sorted(ghidra.glob('Ghidra/**/lib/*.jar'))
    inputs += [Path(command(['xcrun','--find',t]).strip()) for t in ('lipo','llvm-objdump')]
    write_json(out/'build.json',provenance(inputs,architecture=args.arch,invocation=invocation,
               java=command([str(args.java_home/'bin/java'),'--version'])))
    print(json.dumps(summary,indent=2))


def provenance(inputs, **details):
    root = UNIT.parents[1]
    return dict(unit='cache/swift-analysis', revision=REVISION,
                git_commit=command(['git', '-C', str(root), 'rev-parse', 'HEAD']).strip(),
                git_dirty=bool(command(['git', '-C', str(root), 'status', '--porcelain']).strip()),
                date=datetime.now(timezone.utc).isoformat(),
                inputs=[dict(path=str(p.resolve()), sha256=digest(p)) for p in inputs], **details)


def inventory(args):
    out = args.output
    out.mkdir(parents=True, exist_ok=False)
    source = args.binary.resolve()
    tools = {name: command(['xcrun', '--find', name]).strip()
             for name in ('llvm-objdump', 'dyld_info', 'swift-demangle', 'lipo')}
    command([tools['lipo'], str(source), '-thin', args.arch, '-output', str(out/'input.macho')])
    command([tools['llvm-objdump'], '--macho', '--disassemble', '--no-show-raw-insn',
             '--arch='+args.arch, str(out/'input.macho')], out/'disassembly.txt')
    command([tools['llvm-objdump'], '--macho', '--function-starts=addrs', str(out/'input.macho')], out/'function-starts.txt')
    command([tools['dyld_info'], '-swift_protocols', str(out/'input.macho')], out/'conformances.txt')
    command([tools['dyld_info'], '-fixups', str(out/'input.macho')], out/'fixups.txt')
    command([tools['llvm-objdump'], '--macho', '--private-headers', str(out/'input.macho')], out/'headers.txt')
    starts = function_starts((out/'function-starts.txt').read_text())
    with (out/'disassembly.txt').open() as f:
        transfers, undecoded, counts = transfer_inventory(f, starts)
    roots = [r for r in transfers if r['role'] == 'metadata_accessor']
    symbols = sorted({r['symbol'] for r in transfers if r['symbol'] and r['symbol'].startswith(('_$s', '_$S'))})
    # Swift's tree output, unlike display names, retains bound types, generic
    # constraints and nested declaration contexts when present in the symbol.
    command([tools['swift-demangle'], '--expand', '--tree-only'], out/'demangle.txt', '\n'.join(symbols)+'\n')
    trees = demangle_trees((out/'demangle.txt').read_text())
    write_json(out/'symbols.json', [dict(symbol=s, tree=trees.get(s),
        state='parsed' if trees.get(s, '').startswith('kind=') else 'unresolved') for s in symbols])
    write_json(out/'functions.json', [hex(a) for a in starts])
    write_json(out/'transfers.json', transfers)
    write_json(out/'conformances.json', conformances((out/'conformances.txt').read_text()))
    write_json(out/'roots.json', [dict(**r, dependency_state='not_analyzed') for r in roots])
    write_json(out/'undecoded.json', undecoded)
    sections = swift_sections((out/'headers.txt').read_text())
    write_json(out/'sections.json', sections)
    summary = dict(architecture=args.arch, function_starts=len(starts),
                   declared_type_slots=sum(s['size']//4 for s in sections if s['name']=='__swift5_types'),
                   metadata_accessor_sites=len(roots), metadata_accessor_symbols=len({r['symbol'] for r in roots}),
                   metadata_accessor_functions=len({r['function'] for r in roots}),
                   transfers=dict(Counter(r['kind'] for r in transfers)),
                   conformance_records=len(conformances((out/'conformances.txt').read_text())),
                   instruction_count=counts['instructions'], decode_gaps=len(undecoded),
                   swift_symbols=len(symbols), parsed_symbols=sum(bool(trees.get(s,'').startswith('kind=')) for s in symbols),
                   scope='Direct imported metadata-accessor sites in this binary slice. '
                         'This is not the set of concrete generic instantiations. Internal accessors, '
                         'symbolic typerefs, indirect calls and framework dependencies remain OPEN.',
                   resolved_dependency_roots=0)
    write_json(out/'summary.json', summary)
    write_json(out/'build.json', provenance([source, *map(Path, tools.values()),
                *sorted(p for p in UNIT.rglob('*') if p.is_file() and '__pycache__' not in p.parts)],
                architecture=args.arch, tools=tools, python=sys.version))
    print(json.dumps(summary, indent=2))


def toolchain(args):
    """Build the pinned upstream decompiler on this arm64 Mac; no project patch."""
    if digest(args.archive) != GHIDRA_SHA256:
        raise ValueError('Expected the Ghidra 12.2 public source/binary archive (README provenance)')
    out = args.output.resolve()
    out.mkdir(parents=True, exist_ok=False)
    with zipfile.ZipFile(args.archive) as archive:
        archive.extractall(out)
        for member in archive.infolist():
            mode = member.external_attr >> 16
            if mode & 0o111:
                (out/member.filename).chmod(mode & 0o777)
    ghidra = out/'ghidra_12.2_PUBLIC'
    native = ghidra/'Ghidra/Features/Decompiler/src/decompile/cpp'
    with (out/'native-build.log').open('w') as log:
        subprocess.run(['make', '-j8', 'ghidra_opt', 'ARCH_TYPE=-arch arm64',
                        'ADDITIONAL_FLAGS=-mmacosx-version-min=13.0', 'OSDIR=mac_arm_64'],
                       cwd=native, stdout=log, stderr=subprocess.STDOUT, check=True)
    binary = ghidra/'Ghidra/Features/Decompiler/os/mac_arm_64/decompile'
    binary.parent.mkdir(parents=True, exist_ok=True)
    shutil.copy2(native/'ghidra_opt', binary)
    write_json(out/'build.json', provenance([args.archive, Path(__file__)],
        ghidra='12.2', ghidra_root=str(ghidra), native_decompiler_sha256=digest(binary),
        compiler=command(['clang++', '--version'])))
    print(ghidra)


def dependency_boundaries(values, operations, key):
    """Describe SSA sources, without treating a physical register as a type key."""
    seen, found, todo = set(), {}, [key]
    while todo:
        key = todo.pop()
        if key in seen:
            continue
        seen.add(key)
        v = values[key]
        op = operations.get(v.get('definition'))
        if v['constant']:
            found[('constant', v['offset'])] = dict(kind='constant', value=v['offset'])
        elif op is None:
            found[('input', key)] = dict(kind='input' if v['input'] else 'unresolved_value', value=key)
        elif op['opcode'] in ('CALL', 'CALLIND', 'INDIRECT', 'CALLOTHER'):
            found[(op['opcode'], op['id'])] = dict(kind=op['opcode'], operation=op['id'], symbol=op.get('symbol'))
        else:
            if op['opcode'] == 'LOAD':
                found[('LOAD', op['id'])] = dict(kind='LOAD', operation=op['id'])
            todo.extend(op['inputs'])
    return sorted(found.values(), key=lambda v: json.dumps(v, sort_keys=True))


def summarize(roots, dataflow):
    by_function, result, function_counts = {}, {}, Counter()
    for root in roots:
        by_function.setdefault(root['function'], []).append(root)
    for function in dataflow:
        function_counts[function['status']] += 1
        values = {v['id']: v for v in function.get('values', [])}
        operations = {o['id']: o for o in function.get('operations', [])}
        calls = {}
        for op in operations.values():
            if op['opcode'] == 'CALL':
                calls.setdefault((op['address'], op.get('target')), []).append(op)
        boundaries = {}
        for root in by_function.get(function['function'], []):
            row = dict(root)
            matches = calls.get((root['address'], root['target']), [])
            if len(matches) == 1:
                op = matches[0]
                for v in op['inputs'][1:]:
                    if v not in boundaries:
                        boundaries[v] = dependency_boundaries(values, operations, v)
                row.update(dependency_state='register_dependencies_semantics_open', operation=op['id'],
                           registers=[dict(register='x'+str(i), value=v,
                              sources=boundaries[v])
                              for i, v in enumerate(op['inputs'][1:])])
            else:
                row.update(dependency_state='call_not_recovered', function_status=function['status'])
            result[root['address']] = row
    result = [result.get(r['address'], dict(r, dependency_state='no_ssa')) for r in roots]
    counts = dict(Counter(r['dependency_state'] for r in result))
    summary = dict(roots=len(roots), states=counts,
                   functions=dict(function_counts),
                   semantically_closed_roots=0,
                   scope='Physical SSA dependencies with a conservative metadata-accessor ABI envelope. '
                         'Trailing registers can be unused. Arity, witnesses, memory contents, internal-call '
                         'summaries and cross-image closure are OPEN; this is not a generation recipe.')
    return result, summary


def dataflow(args):
    out = args.output.resolve()
    out.mkdir(parents=True, exist_ok=False)
    project = out/'project'
    project.mkdir()
    inventory = args.inventory.resolve()
    ghidra = args.ghidra.resolve()
    env = dict(os.environ, JAVA_HOME=str(args.java_home.resolve()),
               GHIDRA_SWIFT_DEMANGLER=command(['xcrun', '--find', 'swift-demangle']).strip())
    invocation = [str(ghidra/'support/analyzeHeadless'), str(project), 'swift',
                  '-import', str(inventory/'input.macho'), '-scriptPath', str(UNIT/'ghidra'),
                  '-postScript', 'ExportSwiftTypes.java', str(out/'types.json'),
                  '-postScript', 'ExportSwiftDependencies.java', str(inventory/'roots.json'),
                  str(out/'dataflow.jsonl.gz'), '-analysisTimeoutPerFile', '600', '-max-cpu', '6']
    with (out/'ghidra.log').open('w') as log:
        subprocess.run(invocation, stdout=log, stderr=subprocess.STDOUT, env=env, check=True)
    with gzip.open(out/'dataflow.jsonl.gz', 'rt') as stream:
        roots, summary = summarize(json.loads((inventory/'roots.json').read_text()),
                                   (json.loads(line) for line in stream))
    types = json.loads((out/'types.json').read_text())
    summary['type_descriptor_slots'] = len(types)
    summary['type_descriptor_states'] = dict(Counter(t['status'] for t in types))
    declared = json.loads((inventory/'summary.json').read_text())['declared_type_slots']
    summary['declared_type_slots'] = declared
    summary['unvisited_type_slots'] = declared-len(types)
    write_json(out/'dependencies.json', roots)
    write_json(out/'summary.json', summary)
    inputs = [inventory/'input.macho', inventory/'roots.json', inventory/'build.json',
              ghidra/'Ghidra/application.properties', ghidra/'Ghidra/Features/Decompiler/os/mac_arm_64/decompile',
              UNIT/'ghidra/ExportSwiftDependencies.java', Path(__file__)]
    inputs.append(UNIT/'ghidra/ExportSwiftTypes.java')
    inputs += sorted(ghidra.glob('Ghidra/**/lib/*.jar'))
    inputs += sorted(ghidra.glob('Ghidra/Processors/AARCH64/data/languages/*'))
    write_json(out/'build.json', provenance([p for p in inputs if p.is_file()], invocation=invocation,
               ghidra_properties=(ghidra/'Ghidra/application.properties').read_text(),
               java=command([str(args.java_home/'bin/java'), '--version'])))
    print(json.dumps(summary, indent=2))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest='command')
    from static_mirror import add_commands
    add_commands(commands)
    from generation_graph import add_command
    add_command(commands)
    from bindings import add_command as add_bindings
    add_bindings(commands)
    inv = commands.add_parser('inventory', help='enumerate a binary slice with LLVM and Apple tools')
    inv.add_argument('binary', type=Path)
    inv.add_argument('output', type=Path)
    inv.add_argument('--arch', default='arm64e', choices=['arm64e', 'arm64'])
    inv.set_defaults(run=inventory)
    tc = commands.add_parser('toolchain', help='build the pinned upstream Ghidra decompiler')
    tc.add_argument('archive', type=Path)
    tc.add_argument('output', type=Path)
    tc.set_defaults(run=toolchain)
    df = commands.add_parser('dataflow', help='export Ghidra SSA for every inventoried accessor caller')
    df.add_argument('inventory', type=Path)
    df.add_argument('ghidra', type=Path)
    df.add_argument('output', type=Path)
    df.add_argument('--java-home', type=Path, required=True)
    df.set_defaults(run=dataflow)
    ds = commands.add_parser('descriptors',help='parse every type slot and join captured image-owned descriptors')
    ds.add_argument('binary',type=Path)
    ds.add_argument('ghidra',type=Path)
    ds.add_argument('output',type=Path)
    ds.add_argument('--arch',required=True,choices=['x86_64','arm64','arm64e'])
    ds.add_argument('--java-home',type=Path,required=True)
    ds.add_argument('--observed-graph',type=Path)
    ds.set_defaults(run=descriptors)
    args = parser.parse_args()
    if not args.command:
        parser.print_help()
        return
    args.run(args)
