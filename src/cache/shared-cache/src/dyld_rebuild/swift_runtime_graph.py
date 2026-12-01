"""Capture complete runtime metadata request keys and their results read-only.

Unlike a prespecialized-table miss trace, these probes bracket the actual runtime
constructors. Arguments come from the request, including inherited parameters and
witnesses; no TypeRef-to-key reconstruction is involved.

Schema 1 (`generate`, `summarize`) traces swift_getGenericMetadata only. Schema 2
(`capture_profile`, `generate_capture`, `summarize_capture`) traces every entry point in
ENTRY_POINTS that the installed libswiftCore exports, with its result, so that a
census can attribute each heap argument to the entry point that made it.
"""
import argparse
from bisect import bisect_right
from collections import Counter
import hashlib
import json
from pathlib import Path
import shutil
import struct
import uuid

from .swift_metadata import provenance, write_json


def generate(profile, seconds=30):
    f=profile['functions']['generic_return']
    entry=f'pid$target::-:CACHEADDR_{profile["generic_address"]:x}_END'
    returns=',\n'.join(f'pid$target::-:CACHEADDR_{f["address"]+offset:x}_END' for offset in f['returns'])
    rows=['#pragma D option quiet','#pragma D option bufsize=32m','#pragma D option dynvarsize=32m',
          f'dtrace:::BEGIN {{ printf("B\\t{profile["cache_uuid"]}\\n"); }}',
          entry+'''\n{
 self->rg_depth++; rg_calls++;
 rg_desc[tid,self->rg_depth]=uregs[R_RDX];
 rg_request[tid,self->rg_depth]=uregs[R_RDI];
 self->rg_flags=*(uint32_t*)copyin(uregs[R_RDX],4);
 self->rg_kind=self->rg_flags&31;
 self->rg_count=0;self->rg_params=0;
 if(self->rg_flags&128) {
  if(self->rg_kind==16) {
   self->rg_count=*(uint16_t*)copyin(uregs[R_RDX]+56,2);
   self->rg_params=*(uint16_t*)copyin(uregs[R_RDX]+52,2);
  }
  if(self->rg_kind==17 || self->rg_kind==18) {
   self->rg_count=*(uint16_t*)copyin(uregs[R_RDX]+40,2);
   self->rg_params=*(uint16_t*)copyin(uregs[R_RDX]+36,2);
  }
 }
 rg_count[tid,self->rg_depth]=self->rg_count;
 rg_params[tid,self->rg_depth]=self->rg_params;
''']
    for i in range(63):
        rows.append(f' if(self->rg_count>{i}) rg_arg[tid,self->rg_depth,{i}]=*(uint64_t*)copyin(uregs[R_RSI]+{8*i},8);')
    rows.append('}')
    rows.append(returns+'''\n/self->rg_depth>0/\n{
 self->rg_result=uregs[R_RAX]; self->rg_state=uregs[R_RDX];
 if(!rg_seen[self->rg_result,self->rg_state]) {
  rg_seen[self->rg_result,self->rg_state]=1;
  rg_sequence[tid]++;
  printf("R\\t%llu\\t%llu\\t%llx\\t%u\\t%u\\t%llx\\t%llu\\t%llu\\n",
    (uint64_t)tid,(uint64_t)rg_sequence[tid],(uint64_t)rg_desc[tid,self->rg_depth],(uint32_t)rg_params[tid,self->rg_depth],
    (uint32_t)rg_count[tid,self->rg_depth],(uint64_t)self->rg_result,(uint64_t)self->rg_state,(uint64_t)rg_request[tid,self->rg_depth]);
''')
    for i in range(63):
        rows.append(f'  if(rg_count[tid,self->rg_depth]>{i}) printf("A\\t%llu\\t%llu\\t{i}\\t%llx\\n",(uint64_t)tid,(uint64_t)rg_sequence[tid],(uint64_t)rg_arg[tid,self->rg_depth,{i}]);')
    rows.append(' }')
    for i in range(63):
        rows.append(f' if(rg_count[tid,self->rg_depth]>{i}) rg_arg[tid,self->rg_depth,{i}]=0;')
    rows.append(''' rg_desc[tid,self->rg_depth]=0;rg_count[tid,self->rg_depth]=0;
 rg_request[tid,self->rg_depth]=0;rg_params[tid,self->rg_depth]=0;
 self->rg_depth--;rg_returns++;
}''')
    rows.append(f'tick-1s {{ rg_seconds++;if(rg_seconds>={seconds}) exit(0); }}')
    rows.append('dtrace:::ERROR { printf("ERROR\\n"); }')
    rows.append('dtrace:::END { printf("E\\t%llu\\t%llu\\n",(uint64_t)rg_calls,(uint64_t)rg_returns); }')
    return '\n'.join(rows)+'\n'


def summarize(text,stderr,profile):
    requests={};arguments={};errors=[];begin=[];end=[]
    for line in text.splitlines():
        p=line.split('\t')
        if p[0]=='B':begin.append(p[1])
        elif p[0]=='E':end.append(dict(calls=int(p[1]),returns=int(p[2])))
        elif p[0]=='R':
            key=(int(p[1]),int(p[2]))
            if key in requests:errors.append('duplicate request')
            requests[key]=dict(descriptor=int(p[3],16),parameters=int(p[4]),count=int(p[5]),
                               metadata=int(p[6],16),state=int(p[7]),request=int(p[8]))
        elif p[0]=='A':
            key=(int(p[1]),int(p[2]));index=int(p[3])
            args=arguments.setdefault(key,{})
            if index in args:errors.append('duplicate argument')
            args[index]=int(p[4],16)
        elif line.strip():errors.append(line)
    if begin!=[profile['cache_uuid']]:errors.append('cache identity differs or missing')
    if len(end)!=1:errors.append('missing end')
    for line in stderr.splitlines():
        if any(s in line.lower() for s in ('error','drop','invalid','failed')):errors.append(line)
    for key,row in requests.items():
        args=arguments.get(key,{})
        if set(args)!=set(range(row['count'])):errors.append('incomplete key')
        row['arguments']=[args.get(i) for i in range(min(row['count'],63))]
    if arguments.keys()-requests.keys():errors.append('arguments without request')
    return dict(cache_uuid=profile['cache_uuid'],complete=not errors,errors=errors,
                totals=end[0] if end else None,unique_results=len(requests),
                states=dict(Counter(r['state'] for r in requests.values())),
                requests=[r for _,r in sorted(requests.items())],
                scope='Observed canonical runtime requests, deduplicated by result/state. '
                      'Unobserved dependency factories and witness payloads still need capture.')


# Schema 2: every metadata-producing runtime entry point, with results.
#
# Sources are read at the entry instruction: System V registers (the runtime's entry
# points take C arguments), or S8/S16 for the stack words above the return address.
# fields: at most three named scalars (f0, f1, f2); 'descriptor' names the context the
# key belongs to (type, conformance, opaque or protocol descriptor, shape, tuple labels).
# inline: argument sources in key order; array: (base, count) appended after them, where
# count is 'generic:REG' (key arguments of the generic context descriptor in REG),
# 'low16:REG' or 'reg:REG'. result: 'response' (rax, state in rdx), 'pointer' (rax) or
# 'subject' (the metadata an initializer completes: the descriptor field).
ENTRY_POINTS = (
    ('generic', ('swift_getGenericMetadata',), (('descriptor', 'RDX'), ('request', 'RDI')), (),
     ('RSI', 'generic:RDX'), 'response'),
    ('prespecialized', ('swift_getCanonicalPrespecializedGenericMetadata',),
     (('descriptor', 'RDX'), ('request', 'RDI'), ('token', 'RCX')), (), ('RSI', 'generic:RDX'), 'response'),
    ('canonical-specialized', ('swift_getCanonicalSpecializedMetadata',),
     (('descriptor', 'RSI'), ('request', 'RDI'), ('cache', 'RDX')), (), None, 'response'),
    ('tuple', ('swift_getTupleTypeMetadata',), (('descriptor', 'RCX'), ('request', 'RDI'), ('flags', 'RSI')), (),
     ('RDX', 'low16:RSI'), 'response'),
    ('tuple', ('swift_getTupleTypeMetadata2',), (('descriptor', 'RCX'), ('request', 'RDI')), ('RSI', 'RDX'), None,
     'response'),
    ('tuple', ('swift_getTupleTypeMetadata3',), (('descriptor', 'R8'), ('request', 'RDI')), ('RSI', 'RDX', 'RCX'),
     None, 'response'),
    ('function', ('swift_getFunctionTypeMetadata',), (('flags', 'RDI'),), ('RCX',), ('RSI', 'low16:RDI'), 'pointer'),
    ('function', ('swift_getFunctionTypeMetadata0',), (('flags', 'RDI'),), ('RSI',), None, 'pointer'),
    ('function', ('swift_getFunctionTypeMetadata1',), (('flags', 'RDI'),), ('RDX', 'RSI'), None, 'pointer'),
    ('function', ('swift_getFunctionTypeMetadata2',), (('flags', 'RDI'),), ('RCX', 'RSI', 'RDX'), None, 'pointer'),
    ('function', ('swift_getFunctionTypeMetadata3',), (('flags', 'RDI'),), ('R8', 'RSI', 'RDX', 'RCX'), None,
     'pointer'),
    ('function', ('swift_getFunctionTypeMetadataDifferentiable',), (('flags', 'RDI'), ('differentiability', 'RSI')),
     ('R8',), ('RDX', 'low16:RDI'), 'pointer'),
    ('function', ('swift_getFunctionTypeMetadataGlobalActor',), (('flags', 'RDI'), ('differentiability', 'RSI')),
     ('R8', 'R9'), ('RDX', 'low16:RDI'), 'pointer'),
    ('function', ('swift_getExtendedFunctionTypeMetadata',),
     (('flags', 'RDI'), ('differentiability', 'RSI'), ('extended', 'S8')), ('R8', 'R9', 'S16'),
     ('RDX', 'low16:RDI'), 'pointer'),
    ('existential', ('swift_getExistentialTypeMetadata',), (('constraint', 'RDI'),), ('RSI',), ('RCX', 'reg:RDX'),
     'pointer'),
    # The generalization arguments' count lives in the shape's trailing signature; not read here.
    ('extended-existential', ('swift_getExtendedExistentialTypeMetadata',
                              'swift_getExtendedExistentialTypeMetadata_unique'),
     (('descriptor', 'RDI'), ('arguments', 'RSI')), (), None, 'pointer'),
    ('existential-metatype', ('swift_getExistentialMetatypeMetadata',), (), ('RDI',), None, 'pointer'),
    ('metatype', ('swift_getMetatypeMetadata',), (), ('RDI',), None, 'pointer'),
    ('foreign', ('swift_getForeignTypeMetadata',), (('descriptor', 'RSI'), ('request', 'RDI')), (), None, 'response'),
    ('objc-class', ('swift_getObjCClassMetadata',), (('descriptor', 'RDI'),), (), None, 'pointer'),
    ('singleton', ('swift_getSingletonMetadata',), (('descriptor', 'RSI'), ('request', 'RDI')), (), None,
     'response'),
    ('fixed-array', ('swift_getFixedArrayTypeMetadata',), (('count', 'RSI'), ('request', 'RDI')), ('RDX',), None,
     'response'),
    ('opaque', ('swift_getOpaqueTypeMetadata2', 'swift_getOpaqueTypeMetadata'),
     (('descriptor', 'RDX'), ('request', 'RDI'), ('index', 'RCX')), (), ('RSI', 'generic:RDX'), 'response'),
    ('opaque-conformance', ('swift_getOpaqueTypeConformance2', 'swift_getOpaqueTypeConformance'),
     (('descriptor', 'RSI'), ('index', 'RDX')), (), ('RDI', 'generic:RSI'), 'pointer'),
    ('witness', ('swift_getWitnessTable', 'swift_getWitnessTableRelative'), (('descriptor', 'RDI'),), ('RSI',), None,
     'pointer'),
    ('assoc-type', ('swift_getAssociatedTypeWitness', 'swift_getAssociatedTypeWitnessRelative'),
     (('descriptor', 'R8'), ('request', 'RDI')), ('RDX', 'RSI'), None, 'response'),
    ('assoc-conformance', ('swift_getAssociatedConformanceWitness', 'swift_getAssociatedConformanceWitnessRelative'),
     (('descriptor', 'R8'),), ('RSI', 'RDI'), None, 'pointer'),
    ('conforms', ('swift_conformsToProtocol', 'swift_conformsToProtocol2', 'swift_conformsToProtocolCommon',
                  'swift_conformsToProtocolWithExecutionContext'), (('descriptor', 'RSI'),), ('RDI',), None, 'pointer'),
    ('mangled-name', ('swift_getTypeByMangledNameInContext', 'swift_getTypeByMangledNameInContext2'),
     (('descriptor', 'RDX'), ('name', 'RDI'), ('length', 'RSI')), (), None, 'pointer'),
    ('mangled-name', ('swift_getTypeByMangledNameInContextInMetadataState',
                      'swift_getTypeByMangledNameInContextInMetadataState2'),
     (('descriptor', 'RCX'), ('name', 'RSI'), ('length', 'RDX')), (), None, 'pointer'),
    ('mangled-name', ('swift_getTypeByMangledNameInEnvironment',), (('descriptor', 'RDX'), ('name', 'RDI'),
                                                                     ('length', 'RSI')), (), None, 'pointer'),
    ('mangled-name', ('swift_getTypeByMangledNameInEnvironmentInMetadataState',),
     (('descriptor', 'RCX'), ('name', 'RSI'), ('length', 'RDX')), (), None, 'pointer'),
    ('init-class', ('swift_initClassMetadata2', 'swift_initClassMetadata', 'swift_updateClassMetadata2',
                    'swift_updateClassMetadata'), (('descriptor', 'RDI'),), (), None, 'subject'),
    ('init-value', ('swift_initStructMetadata', 'swift_initStructMetadataWithLayoutString',
                    'swift_initEnumMetadataSingleCase', 'swift_initEnumMetadataSingleCaseWithLayoutString',
                    'swift_initEnumMetadataSinglePayload', 'swift_initEnumMetadataSinglePayloadWithLayoutString',
                    'swift_initEnumMetadataMultiPayload', 'swift_initEnumMetadataMultiPayloadWithLayoutString',
                    'swift_initRawStructMetadata', 'swift_initRawStructMetadata2'), (('descriptor', 'RDI'),), (),
     None, 'subject'),
)
# Kinds whose request names the result structurally (a key a generator could reproduce). The rest are
# lookups or initializers: they show a value exists, not what it is made of.
CONSTRUCTORS = ('generic', 'prespecialized', 'tuple', 'function', 'existential', 'extended-existential',
                'existential-metatype', 'metatype', 'foreign', 'objc-class', 'fixed-array', 'opaque',
                'opaque-conformance', 'witness', 'assoc-type', 'assoc-conformance', 'singleton',
                'canonical-specialized')
MAX_ARGUMENTS = 63
ANCHOR = '/usr/lib/libobjc.A.dylib'
# Cache features beside the Swift trace (F lines): what dyld's shared-cache tables serve in this process.
# calls: entries counted (libdyld's exports tail-jump into dyld, so their results are not readable here; a call
# shows the caller consulted that cache table). where: each result classed as null, inside the mapped cache
# (preoptimized: a selector string, class or protocol the cache holds) or outside it (made by the runtime).
LIBDYLD, LIBOBJC = '/usr/lib/system/libdyld.dylib', '/usr/lib/libobjc.A.dylib'
FEATURES = (
    ('dyld-objc-selector-table', LIBDYLD, '__dyld_get_objc_selector', 'calls'),
    ('dyld-objc-class-table', LIBDYLD, '__dyld_for_each_objc_class', 'calls'),
    ('dyld-objc-protocol-table', LIBDYLD, '__dyld_for_each_objc_protocol', 'calls'),
    ('dyld-objc-constant', LIBDYLD, '__dyld_is_objc_constant', 'calls'),
    ('dyld-swift-conformance-table', LIBDYLD, '__dyld_find_protocol_conformance', 'calls'),
    ('dyld-swift-foreign-conformance-table', LIBDYLD, '__dyld_find_foreign_type_protocol_conformance', 'calls'),
    ('dyld-swift-prespecialized-table', LIBDYLD, '__dyld_find_pointer_hash_table_entry', 'calls'),
    ('dyld-override-flag-read', LIBDYLD, '_dyld_shared_cache_some_image_overridden', 'calls'),
    ('dyld-dlopen', LIBDYLD, '_dlopen', 'calls'),
    ('objc-selector', LIBOBJC, '__ZL18__sel_registerNamePKcbb', 'where'),
    ('objc-getClass', LIBOBJC, '_objc_getClass', 'where'),
    ('objc-lookUpClass', LIBOBJC, '_objc_lookUpClass', 'where'),
    ('objc-getProtocol', LIBOBJC, '_objc_getProtocol', 'where'),
    ('objc-allocateClassPair', LIBOBJC, '_objc_allocateClassPair', 'calls'),
    ('objc-readClassPair', LIBOBJC, '_objc_readClassPair', 'calls'),
    ('objc-addMethod', LIBOBJC, '_class_addMethod', 'calls'),
)


def image_code(family, path):
    """Function starts and data-in-code ranges of one cached image (from its own load commands)."""
    from .cache import commands
    from .x86 import function_starts
    header = dict(family.images)[path]
    cmds = commands(family, header)
    segments = {raw[8:24].rstrip(b'\0'): struct.unpack_from('<4Q', raw, 24) for _, cmd, raw in cmds if cmd == 0x19}
    link_vm, _, link_off, _ = segments[b'__LINKEDIT']
    text_vm, text_size = segments[b'__TEXT'][:2]

    def linkedit(cmd):
        rows = [struct.unpack_from('<II', raw, 8) for _, c, raw in cmds if c == cmd]
        return bytes(family.read(link_vm + rows[0][0] - link_off, rows[0][1])) if rows and rows[0][1] else b''
    starts = function_starts(linkedit(0x26), text_vm, text_vm, text_vm + text_size)
    dic = linkedit(0x29)
    rows = [struct.unpack_from('<IHH', dic, i) for i in range(0, len(dic), 8)]
    data = sorted((header + o, header + o + n) for o, n, _ in rows)
    # DICE_KIND_JUMP_TABLE32: int32 entries relative to the table's start (LLVM's x86_64 switch lowering).
    tables = {header + o: [header + o + struct.unpack('<i', bytes(family.read(header + o + i, 4)))[0]
                           for i in range(0, n - n % 4, 4)] for o, n, kind in rows if kind == 4}
    return dict(text=(text_vm, text_vm + text_size), starts=starts, data=data, tables=tables)


def capture_returns(dis, read, start, code, stops=frozenset(), extra=()):
    """Return sites at the entry's stack depth.

    Follows direct branches and tail jumps (a tail-called function returns at the caller's
    depth), never calls. Stays inside `code` (one image's text, bounded by its function starts,
    never inside its data-in-code) or an `extra` (lo, hi) code range, such as an injected
    runtime blob. A jump to another entry in `stops` is that entry's call. Anything else is
    reported, not probed: a probe written into data would corrupt it. A register jump after a
    RIP-relative lea of a data-in-code jump table (`tables`) follows the table's entries.
    """
    lo, hi = code['text']
    starts, data = code['starts'], code['data']
    dstarts = [d[0] for d in data]

    def in_data(pc):
        i = bisect_right(dstarts, pc) - 1
        return i >= 0 and pc < data[i][1]

    def limit(pc):
        if lo <= pc < hi:
            i = bisect_right(starts, pc)
            end = starts[i] if i < len(starts) else hi
            j = bisect_right(dstarts, pc)
            return min(end, dstarts[j]) if j < len(dstarts) else end
        for a, b in extra:
            if a <= pc < b:
                return b
        return None

    todo, seen, rets, untraced, continues, indirect = [start], set(), set(), set(), set(), set()
    while todo:
        pc = todo.pop()
        if pc in stops and pc != start:
            continues.add(pc)
            continue
        end = limit(pc)
        if end is None or in_data(pc):
            untraced.add(pc)
            continue
        table = None
        while pc < end and pc not in seen:
            seen.add(pc)
            ins = dis.decode(bytes(read(pc, min(15, end - pc))), pc)
            if ins is None:
                break
            text, b = ins.text.strip(), ins.data
            if text.startswith('lea') and '(%rip)' in text and ins.rip_target in code.get('tables', {}):
                table = ins.rip_target
            if text.startswith('ret'):
                rets.add(pc)
                break
            target = None
            if b[0] == 0xeb or 0x70 <= b[0] <= 0x7f:
                target = ins.end + struct.unpack('<b', b[-1:])[0]
            elif b[0] == 0xe9 or (len(b) > 1 and b[0] == 0x0f and 0x80 <= b[1] <= 0x8f):
                target = ins.end + struct.unpack('<i', b[-4:])[0]
            if target is not None:
                todo.append(target)
            if text.startswith('jmp'):
                if target is None and table is not None and text.startswith(('jmpq\t*%', 'jmp\t*%')):
                    todo.extend(code['tables'][table])
                elif target is None:
                    indirect.add(pc)
                break
            if text.startswith(('ud2', 'hlt', 'int3')):
                break
            pc = ins.end
    return dict(returns=sorted(rets), untraced=sorted(untraced), continues=sorted(continues),
                indirect=sorted(indirect))


def thunk_target(dis, read, address, code, extra=()):
    """Where a pure jump thunk goes (frame setup and teardown, then one jmp out of it), else None.

    Its target takes the same registers and stack, and internal callers may call it directly, so
    the entry probe belongs there. The target must be code the return walk may enter.
    """
    starts = code['starts']
    i = bisect_right(starts, address)
    end = starts[i] if i < len(starts) else code['text'][1]
    pc = address
    while pc < end:
        ins = dis.decode(bytes(read(pc, min(15, end - pc))), pc)
        if ins is None:
            return None
        if ins.data[:1] == b'\xe9':
            target = ins.direct_target
            inside = code['text'][0] <= target < code['text'][1] or any(a <= target < b for a, b in extra)
            return target if inside and not (address <= target < end) else None
        if ins.data not in (b'\x55', b'\x48\x89\xe5', b'\x5d', b'\x90'):
            return None
        pc = ins.end
    return None


def capture_profile(cache, runtime_recipe=None):
    """Entry points, return sites and the identity check for one installed cache family."""
    from .loader_generation import LoaderFamily
    from .runtime_probes import cached_symbols
    from .x86 import Disassembler
    family, dis = LoaderFamily(cache), Disassembler()
    try:
        swift = cached_symbols(family, '/usr/lib/swift/libswiftCore.dylib')
        code = image_code(family, '/usr/lib/swift/libswiftCore.dylib')
        extra = []
        if runtime_recipe:
            recipe = json.loads(Path(runtime_recipe).read_text())
            extra = [(b['address'], b['address'] + len(b['data']) // 2) for b in recipe['blobs']]
        exports, absent, aliases, placed = [], [], {}, {}
        for kind, names, fields, inline, array, result in ENTRY_POINTS:
            for name in names:
                if '_' + name not in swift:
                    absent.append(name)
                    continue
                address, chain = swift['_' + name], []
                while (target := thunk_target(dis, family.read, address, code, extra)) and target not in chain:
                    chain.append(address)
                    address = target
                if address in placed:                  # same implementation, same registers: one probe
                    aliases.setdefault(placed[address], []).append(name)
                    continue
                placed[address] = name
                exports.append((kind, name, address, fields, inline, array, result))
        stops = {e[2] for e in exports}
        entries, untraced = [], []
        for index, (kind, name, address, fields, inline, array, result) in enumerate(exports, 1):
            walk = capture_returns(dis, family.read, address, code, stops, extra)
            walk['export'] = swift['_' + name]
            walk['aliases'] = aliases.get(name, [])
            if not walk['returns']:
                # No result can be read (an injected wrapper without its recipe, or only untraced tails):
                # no entry probe either, so no frame is left behind.
                untraced.append(dict(symbol=name, kind=kind, address=address, **walk))
                continue
            entries.append(dict(id=index, kind=kind, symbol=name, address=address,
                                fields=[f for f, _ in fields], sources=dict(fields), inline=list(inline),
                                array=list(array) if array else None, result=result, **walk))
        base = family.main.mappings[0].address
        return dict(schema=2, kind='swift-runtime-capture',
                    cache_uuid=str(uuid.UUID(bytes=bytes(family.main.data[88:104]))), cache_base=base,
                    identity_address=base + 88, anchor=dict(path=ANCHOR, segment='__TEXT',
                                                            address=dict(family.images)[ANCHOR]),
                    entries=entries, absent=absent, untraced_entries=untraced,
                    features=feature_probes(family, dis, extra=()),
                    cache_end=max(m.address + m.size for f in family.files for m in f.mappings),
                    scope='Every result of the listed entry points at the entry depth, deduplicated by entry, '
                          'result, state, first two fields and first argument. Calls that leave through an '
                          'untraced tail jump are counted (K) but have no result.')
    finally:
        dis.close()
        family.close()


def feature_probes(family, dis, extra=()):
    """The FEATURES this family has, with their entry address and (for `where`) return sites."""
    from .runtime_probes import cached_symbols
    rows, symbols, codes = [], {}, {}
    for index, (name, image, symbol, mode) in enumerate(FEATURES, 1):
        if image not in dict(family.images):
            continue
        table = symbols.setdefault(image, cached_symbols(family, image))
        if symbol not in table:
            continue
        row = dict(id=index, name=name, image=image, symbol=symbol, mode=mode, address=table[symbol], returns=[])
        if mode == 'where':
            code = codes.setdefault(image, image_code(family, image))
            row['returns'] = capture_returns(dis, family.read, row['address'], code, frozenset(), extra)['returns']
            if not row['returns']:
                row['mode'] = 'calls'
        rows.append(row)
    return rows


def _source(src):
    if src.startswith('S'):
        return f'*(uint64_t*)copyin(uregs[R_RSP]+{int(src[1:])},8)'
    return f'uregs[R_{src}]'


def generate_capture(profile, seconds=30):
    """A D template whose addresses are CACHEADDR_<unslid hex>_END tokens (bound on the target)."""
    def addr(a):
        return f'CACHEADDR_{a:x}_END'
    rows = ['#pragma D option quiet', '#pragma D option bufsize=64m', '#pragma D option dynvarsize=128m',
            '#pragma D option switchrate=10hz',
            f'dtrace:::BEGIN {{ printf("B\\t{profile["cache_uuid"]}\\t%llu\\n",(uint64_t)walltimestamp);\n'
            ' printf("P\\t%d\\n",$target);\n'
            ' cg_seen[(uint64_t)0,(uint64_t)0,(uint64_t)0,(uint64_t)0,(uint64_t)0]=0; }']
    entries = profile['entries']
    probes = {e['id']: f'pid$target::-:{addr(e["address"])}' for e in entries}
    for e in entries:
        sp, names = 'this->sp', [*e['fields'], 0, 0, 0][:3]
        body = [' this->sp=uregs[R_RSP];', f' cg_kind[tid,{sp}]={e["id"]};',
                f' cg_resp[tid,{sp}]={1 if e["result"] == "response" else 0};']
        for slot, name in enumerate(names):
            value = _source(e['sources'][name]) if name else '0'
            body.append(f' cg_f{slot}[tid,{sp}]={value};')
        for i, src in enumerate(e['inline']):
            body.append(f' cg_arg[tid,{sp},{i}]={_source(src)};')
        count = '0'
        if e['array']:
            base, spec = e['array']
            how, reg = spec.split(':')
            if how == 'generic':
                body += [f' this->d={_source(reg)}; this->fl=*(uint32_t*)copyin(this->d,4); this->dk=this->fl&31;',
                         ' this->c=0;',
                         ' if((this->fl&128) && this->dk==16) this->c=*(uint16_t*)copyin(this->d+56,2);',
                         ' if((this->fl&128) && (this->dk==17 || this->dk==18)) this->c=*(uint16_t*)copyin(this->d+40,2);',
                         ' if((this->fl&128) && this->dk==4) this->c=*(uint16_t*)copyin(this->d+12,2);']
            elif how == 'low16':
                body.append(f' this->c={_source(reg)}&0xffff;')
            else:
                body.append(f' this->c={_source(reg)};')
            body += [f' self->cg_base={_source(base)}; self->cg_off={len(e["inline"])}; self->cg_sp={sp};',
                     f' self->cg_cnt=this->c>{MAX_ARGUMENTS - len(e["inline"])}?'
                     f'{MAX_ARGUMENTS - len(e["inline"])}:this->c;']
            count = 'this->c'
        body.append(f' cg_n[tid,{sp}]={len(e["inline"])}+{count};')
        body.append(f' @cg_calls[{e["id"]}]=count();')
        rows.append(probes[e['id']] + '\n{\n' + '\n'.join(body) + '\n}')
    arrays = [probes[e['id']] for e in entries if e['array']]
    if arrays:
        copy = [f' if(self->cg_cnt>{i}) cg_arg[tid,self->cg_sp,self->cg_off+{i}]='
                f'*(uint64_t*)copyin(self->cg_base+{8 * i},8);' for i in range(MAX_ARGUMENTS)]
        rows.append(',\n'.join(arrays) + '\n/self->cg_cnt>0/\n{\n' + '\n'.join(copy) + '\n self->cg_cnt=0;\n}')
    base = profile['identity_address']
    rows.append(',\n'.join(probes.values()) + f'''\n/!cg_ident/
{{ cg_ident=1; printf("I\\t%llx\\t%llx\\t%llu\\n",*(uint64_t*)copyin(0x{addr(base)},8),
  *(uint64_t*)copyin(0x{addr(base + 8)},8),(uint64_t)walltimestamp); }}''')
    sites = sorted({r for e in entries for r in e['returns']})
    k = 'cg_kind[tid,this->sp]'
    # DIF evaluates at most five tuple keys: entry and state share one.
    seen = 'cg_seen[this->ks,this->r,this->f0,this->f1,this->a0]'
    ret = [' this->sp=uregs[R_RSP]; this->rk=cg_kind[tid,this->sp]; this->r=(uint64_t)uregs[R_RAX];',
           ' this->st=(uint64_t)(cg_resp[tid,this->sp]?uregs[R_RDX]:0);', ' @cg_rets[this->rk]=count();',
           ' this->f0=(uint64_t)cg_f0[tid,this->sp]; this->f1=(uint64_t)cg_f1[tid,this->sp];'
           ' this->a0=(uint64_t)cg_arg[tid,this->sp,0]; this->ks=((uint64_t)this->rk<<16)|(this->st&0xffff);',
           f' this->fresh={seen}==0;',
           f' if(this->fresh) {{ {seen}=1; cg_seq[tid]++; this->q=cg_seq[tid];',
           '  printf("G\\t%u\\t%llu\\t%llu\\t%llu\\t%llx\\t%llx\\t%llx\\t%u\\t%llx\\t%llu\\n",(uint32_t)this->rk,'
           '(uint64_t)tid,(uint64_t)this->q,(uint64_t)walltimestamp,(uint64_t)cg_f0[tid,this->sp],'
           '(uint64_t)cg_f1[tid,this->sp],(uint64_t)cg_f2[tid,this->sp],(uint32_t)cg_n[tid,this->sp],'
           '(uint64_t)this->r,(uint64_t)this->st); }']
    for i in range(MAX_ARGUMENTS):
        ret.append(f' if(this->fresh && cg_n[tid,this->sp]>{i}) printf("A\\t%llu\\t%llu\\t{i}\\t%llx\\n",'
                   f'(uint64_t)tid,(uint64_t)this->q,(uint64_t)cg_arg[tid,this->sp,{i}]);')
    for i in range(MAX_ARGUMENTS):
        ret.append(f' if(cg_n[tid,this->sp]>{i}) cg_arg[tid,this->sp,{i}]=0;')
    ret.append(f' {k}=0; cg_resp[tid,this->sp]=0; cg_n[tid,this->sp]=0;'
               ' cg_f0[tid,this->sp]=0; cg_f1[tid,this->sp]=0; cg_f2[tid,this->sp]=0;')
    rows.append(',\n'.join(f'pid$target::-:{addr(a)}' for a in sites) + '\n/cg_kind[tid,uregs[R_RSP]]/\n{\n'
                + '\n'.join(ret) + '\n}')
    features = profile.get('features', [])
    if features:
        lo, hi = addr(profile['cache_base']), addr(profile['cache_end'])
        for f in features:
            body = [f' @cf[{f["id"]},-1]=count();']
            if f['mode'] == 'where':
                body.append(f' cf_on[tid,uregs[R_RSP]]={f["id"]};')
            rows.append(f'pid$target::-:{addr(f["address"])}\n{{\n' + '\n'.join(body) + '\n}')
            if f['mode'] == 'where':
                rows.append(',\n'.join(f'pid$target::-:{addr(a)}' for a in f['returns']) +
                            f'\n/cf_on[tid,uregs[R_RSP]]=={f["id"]}/\n{{\n'
                            ' this->v=(uint64_t)uregs[R_RAX];\n'
                            f' @cf[{f["id"]},this->v==0?0:(this->v>=0x{lo} && this->v<0x{hi})?1:2]=count();\n'
                            ' cf_on[tid,uregs[R_RSP]]=0;\n}')
    rows.append(f'tick-1s {{ cg_seconds++; if(cg_seconds>={seconds}) exit(0); }}')
    rows.append('dtrace:::ERROR { printf("ERROR\\t%d\\t%d\\t%llx\\n",arg3,arg4,(uint64_t)arg5); }')
    rows.append('dtrace:::END { printa("K\\t%d\\t%@d\\n",@cg_calls); printa("T\\t%d\\t%@d\\n",@cg_rets); '
                + ('printa("F\\t%d\\t%d\\t%@d\\n",@cf); ' if features else '') + 'printf("E\\n"); }')
    return '\n\n'.join(rows) + '\n'


def template_addresses(script):
    """Every unslid address token in a template, for the target's binder."""
    import re
    return sorted(set(re.findall(r'CACHEADDR_([0-9a-f]+)_END', script)), key=lambda a: int(a, 16))


def summarize_capture(text, stderr, profile):
    """Requests per entry point, with their results; lines in any per-CPU order."""
    entries = {e['id']: e for e in profile['entries']}
    requests, arguments, errors, begin, ident = {}, {}, [], [], []
    calls, returns, ended, observed = Counter(), Counter(), False, []
    for line in text.splitlines():
        p = line.split('\t')
        if p[0] == 'B':
            begin.append(p[1])
        elif p[0] == 'I':
            ident.append(str(uuid.UUID(bytes=struct.pack('<QQ', int(p[1], 16), int(p[2], 16)))))
        elif p[0] == 'E':
            ended = True
        elif p[0] == 'P':
            pass
        elif p[0] == 'F':
            observed.append((int(p[1]), int(p[2]), int(p[3])))
        elif p[0] in ('K', 'T'):
            (calls if p[0] == 'K' else returns)[int(p[1])] += int(p[2])
        elif p[0] == 'G':
            key = (int(p[2]), int(p[3]))
            if key in requests:
                errors.append('duplicate request')
            e = entries.get(int(p[1]))
            if e is None:
                errors.append(f'unknown entry {p[1]}')
                continue
            fields = {('field_' + k if k in ('count', 'entry', 'symbol', 'wall', 'result', 'state', 'metadata') else k): v
                      for k, v in zip(e['fields'], (int(v, 16) for v in p[5:8]))}     # fixed-array's 'count'
            row = dict(entry=e['kind'], symbol=e['symbol'], wall=int(p[4]), count=int(p[8]),
                       result=int(p[9], 16), **fields)
            row['state'] = int(p[10]) if e['result'] == 'response' else 0
            row['metadata'] = row['descriptor'] if e['result'] == 'subject' else row['result']
            requests[key] = row
        elif p[0] == 'A':
            key, index = (int(p[1]), int(p[2])), int(p[3])
            args = arguments.setdefault(key, {})
            if index in args:
                errors.append('duplicate argument')
            args[index] = int(p[4], 16)
        elif p[0] == 'ERROR':
            errors.append(line)
        elif line.strip():
            errors.append(line)
    if begin != [profile['cache_uuid']]:
        errors.append('cache identity differs or missing')
    if not ident or any(i != profile['cache_uuid'] for i in ident):
        errors.append('mapped cache identity differs or missing (wrong slide or cache)')
    if not ended:
        errors.append('missing end')
    for line in stderr.splitlines():
        if any(s in line.lower() for s in ('error', 'drop', 'invalid', 'failed')):
            errors.append(line)
    truncated = 0
    for key, row in requests.items():
        args = arguments.get(key, {})
        captured = min(row['count'], MAX_ARGUMENTS)
        if set(args) != set(range(captured)):
            errors.append('incomplete key')
        truncated += row['count'] > MAX_ARGUMENTS
        row['arguments'] = [args.get(i) for i in range(captured)]
    if arguments.keys() - requests.keys():
        errors.append('arguments without request')
    per_entry = {}
    for e in profile['entries']:
        per_entry[e['symbol']] = dict(kind=e['kind'], calls=calls[e['id']], returns=returns[e['id']],
                                      results=sum(r['symbol'] == e['symbol'] for r in requests.values()))
    ordered = [r for _, r in sorted(requests.items(), key=lambda kv: (kv[1]['wall'], kv[0]))]
    features = {}
    for f in profile.get('features', []):
        row = features[f['name']] = dict(symbol=f['symbol'], mode=f['mode'], calls=0)
        if f['mode'] == 'where':
            row.update(null=0, cache=0, runtime=0)
    names = {f['id']: f['name'] for f in profile.get('features', [])}
    for fid, where, n in observed:
        if fid not in names:
            errors.append(f'unknown feature {fid}')
            continue
        row = features[names[fid]]
        if where == -1:
            row['calls'] += n
        elif row['mode'] == 'where':
            row[('null', 'cache', 'runtime')[where]] += n
    return dict(schema=2, cache_uuid=profile['cache_uuid'], complete=not errors, errors=errors,
                totals=dict(calls=sum(calls.values()), returns=sum(returns.values())),
                unique_results=len(requests), truncated_keys=truncated, entries=per_entry,
                requests=ordered, absent_entry_points=profile.get('absent', []), features=features,
                scope=profile['scope'])


TARGET_DRIVER = Path(__file__).resolve().parents[2] / 'tools/swiftmeta-capture.sh'


def write_bundle(profile, output, seconds=30, inputs=()):
    """The target bundle: template, addresses, identity and the /bin/sh driver; no compiled helper."""
    output = Path(output)
    output.mkdir(parents=True, exist_ok=False)
    script = generate_capture(profile, seconds)
    (output / 'capture.d.template').write_text(script)
    write_json(output / 'profile.json', profile)
    digest = hashlib.sha256((output / 'profile.json').read_bytes()).hexdigest()
    (output / 'bundle.env').write_text(
        f'CACHE_UUID={profile["cache_uuid"]}\nANCHOR_PATH={profile["anchor"]["path"]}\n'
        f'ANCHOR_SEGMENT={profile["anchor"]["segment"]}\nANCHOR_ADDRESS={profile["anchor"]["address"]:x}\n'
        f'PROFILE_SHA256={digest}\nTRACE_SECONDS={seconds}\n')
    shutil.copyfile(TARGET_DRIVER, output / 'capture.sh')
    (output / 'capture.sh').chmod(0o755)
    write_json(output / 'build.json', provenance([*inputs, Path(__file__), TARGET_DRIVER],
                                                 operation='swift-runtime-capture-plan',
                                                 cache_uuid=profile['cache_uuid']))
    return output


def plan_main(argv):
    ap = argparse.ArgumentParser(prog='make capture-plan', description='Prepare the target capture bundle for an '
                                 'installed cache family: every metadata-producing Swift runtime entry point.')
    ap.add_argument('cache', type=Path, help='the installed family\'s main file (dyld_shared_cache_x86_64)')
    ap.add_argument('output', type=Path, help='bundle folder (new)')
    ap.add_argument('--runtime-recipe', type=Path,
                    help='witness_runtime recipe.json of the family (default: swift-runtime-recipe.json beside '
                         'CACHE): lets return walks enter its injected wrappers')
    ap.add_argument('--seconds', type=int, default=30, help='trace length (the driver can override it)')
    a = ap.parse_args(argv)
    sidecar = a.cache.parent / 'swift-runtime-recipe.json'
    if a.runtime_recipe is None and sidecar.is_file():
        a.runtime_recipe = sidecar
    profile = capture_profile(a.cache, a.runtime_recipe)
    write_bundle(profile, a.output, a.seconds, [a.cache] + ([a.runtime_recipe] if a.runtime_recipe else []))
    traced = Counter(e['kind'] for e in profile['entries'])
    print(json.dumps(dict(cache_uuid=profile['cache_uuid'], entries=len(profile['entries']), kinds=traced,
                          return_sites=len({r for e in profile['entries'] for r in e['returns']}),
                          bound_addresses=len(template_addresses((a.output / 'capture.d.template').read_text())),
                          untraced_tails=sum(len(e['untraced']) for e in profile['entries']),
                          absent=profile['absent']), indent=1))
    print(a.output)
    return 0


def main(argv):
    ap=argparse.ArgumentParser(description=__doc__);sub=ap.add_subparsers(dest='action',required=True)
    prep=sub.add_parser('prepare');prep.add_argument('profile',type=Path);prep.add_argument('output',type=Path)
    prep.add_argument('--seconds',type=int,default=30)
    check=sub.add_parser('summarize')
    for name in ('profile','trace','stderr','output'):check.add_argument(name,type=Path)
    a=ap.parse_args(argv);profile=json.loads(a.profile.read_text())
    if a.action=='summarize':
        read=summarize_capture if profile.get('schema')==2 else summarize
        result=read(a.trace.read_text(),a.stderr.read_text(),profile)
        write_json(a.output,result);print(json.dumps({k:v for k,v in result.items() if k!='requests'},indent=2))
        return 0 if result['complete'] else 1
    if profile.get('schema')==2:
        write_bundle(profile,a.output,a.seconds,[a.profile])
        return 0
    a.output.mkdir(parents=True,exist_ok=False)
    (a.output/'runtime-graph.d').write_text(generate(profile,a.seconds))
    write_json(a.output/'profile.json',profile)
    source=Path(__file__).resolve().parents[2]/'tools/bind-runtime-probes.c'
    binary=a.output/'bind-runtime-probes'
    from .helper_build import probe
    probe('bind-runtime-probes', binary)
    write_json(a.output/'build.json',provenance([a.profile,Path(__file__),source],operation='swift-runtime-constructor-capture'))
    return 0
