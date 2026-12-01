"""Census captures -> a portable request graph for make metadata-expand: the struct and enum keys a process built
at run time whose whole closure is in the cache ("built: all-cache struct or enum"), as constructors of Apple's
stock cache.

    make census-requests --family INSTALLED --stock STOCK --output OUT CAPTURE...

Each CAPTURE is a capture.sh output folder (trace.txt, profile.json, vmmap.txt, images.txt, meta.json) taken on
the family INSTALLED, or a folder with an already summarized trace.json beside its vmmap.txt. A root becomes a `generic` constructor of its descriptor and its type arguments only (the
pinned witness-graph worker completes the witness keys itself, by conformance lookup). An argument is a `reference`
when it is file-backed metadata whose section, image UUID and descriptor word are the same in STOCK, else the
`generic` constructor of the traced request that made it. A key that names an image STOCK does not have, or the same
image with another build (the folded providers), is dropped with its reason: the catalog is made against STOCK.

OUT/requests.json is a swift-metadata-graph (`make metadata-expand --request-graph`, with `--inventory
OUT/observed.json`, whose identity the graph's `inputs` names); OUT/observed.json lists every root key per process
and what became of it; OUT/report.txt the counts.
"""
import argparse
from collections import Counter
import hashlib
import json
from pathlib import Path
import struct

from .exports import Refusal
from .metadata_graph import MetadataGraph, binary_reference
from .metadata_inventory import inputs as observation_inputs

ROOT_CLASS = 'built: all-cache struct or enum'
# --kinds all (coverage B): also keys whose arguments other runtime entry points made, and those results themselves,
# named by mangled type name for the native worker to resolve (KINDS.md: wrappers, existentials, tuples, metatypes)
ALL_CLASSES = (ROOT_CLASS, 'built: other entry points')
NAMED_KINDS = ('tuple', 'metatype', 'existential', 'existential-metatype', 'objc-class')
RESOLVER = '/usr/lib/swift/libswiftCore.dylib'
VALUE_KINDS = (17, 18)
DELTA_MASK = 0x00ffff0000000000


class Drop(Exception):
    pass


def rebased(raw, base):
    """A pointer as an x86_64 cache file stores it (slide info v2: delta bits 0x00ffff0000000000, value_add the
    cache base) as its unslid address."""
    value = raw & ~DELTA_MASK
    return value + base if value else 0


class Namer:
    """Mangled type names (Swift's mangling, without the $s prefix) of traced or cached metadata, for a native worker
    to resolve; None when a part cannot be named. A wrong name only fails to resolve on the target (dropped)."""

    def __init__(self, builder):
        self.b, self.symbols, self.memo = builder, {}, {}

    def symbol(self, address):
        """The symbol at an unslid installed-family address, from its image's symbol table."""
        from .runtime_probes import cached_symbols
        try:
            image = self.b.irefs.encode(address)['image']
        except Refusal:
            return None
        if image not in self.symbols:
            try:
                self.symbols[image] = {a: n for n, a in cached_symbols(self.b.installed, image).items()}
            except Exception:
                self.symbols[image] = {}
        return self.symbols[image].get(address)

    def nominal(self, descriptor):
        symbol = self.symbol(descriptor)
        if not symbol or not symbol.startswith('_$s') or not symbol.endswith('Mn'):
            return None
        rel = struct.unpack('<i', bytes(self.b.installed.read(descriptor + 4, 4)))[0]
        parent = descriptor + 4 + (rel & ~1)
        if rel & 1:
            parent = rebased(self.b.word(self.b.installed.read, parent), self.b.ibase)
        if parent:
            flags = struct.unpack('<I', bytes(self.b.installed.read(parent, 4)))[0]
            if flags & 0x1f in (16, 17, 18) and flags & 0x80:
                return None                       # nested in a generic type: its arguments are not one list
        return symbol[3:-2]

    def static(self, address):
        symbol = self.symbol(address)
        if symbol and symbol.startswith('_$s') and symbol.endswith('N'):
            return symbol[3:-1]
        symbol = self.symbol(address - 8)
        if symbol and symbol.startswith('_$s') and symbol.endswith('Mf'):
            return symbol[3:-2]
        return None

    def objc_class(self, address):
        """So<len><name>C for an Objective-C class in the cache (its class_ro name)."""
        read, base = self.b.installed.read, self.b.ibase
        try:
            data = rebased(self.b.word(read, address + 32), base) & ~7
            name = rebased(self.b.word(read, data + 24), base)
            text = bytes(read(name, 128)).split(b'\0', 1)[0].decode('ascii')
        except Exception:
            return None
        return f'So{len(text)}{text}C' if text and text.isidentifier() else None

    def protocol(self, ref):
        if ref & 1:
            return None                           # an Objective-C protocol: not named here
        symbol = self.symbol(ref - self.b.census.slide)
        return symbol[3:-2] if symbol and symbol.startswith('_$s') and symbol.endswith('Mp') else None

    def name(self, value, depth=0):
        if depth > 16 or value is None:
            return None
        census = self.b.census
        if value in self.memo:
            return self.memo[value]
        result = None
        where = census.where(value)
        if where == 'cache':
            offset = value - census.slide - self.b.ibase
            result = self.static(self.b.ibase + offset)
            if result is None and offset in self.b.table:
                key = self.b.table[offset]
                nominal = self.nominal(self.b.ibase + key[0])
                params = self.params(self.b.ibase + key[0])
                if nominal and params is not None and len(key) >= 1 + params:
                    names = [self.name(self.b.ibase + k + census.slide, depth + 1) for k in key[1:1 + params]]
                    result = nominal + 'y' + ''.join(names) + 'G' if all(names) and params else None
        made = census.made.get(value)
        if result is None and made is not None:
            r = census.requests[made]
            args = r['arguments']
            if r['entry'] in ('generic', 'prespecialized') and census.where(r['descriptor']) == 'cache':
                d = r['descriptor'] - census.slide
                nominal, params = self.nominal(d), self.params(d)
                if nominal and params:
                    names = [self.name(a, depth + 1) for a in args[:params]]
                    result = nominal + 'y' + ''.join(names) + 'G' if all(names) else None
            elif r['entry'] == 'metatype' and args:
                inner = self.name(args[0], depth + 1)
                result = inner + 'm' if inner else None
            elif r['entry'] == 'existential-metatype' and args:
                inner = self.name(args[0], depth + 1)
                result = inner + 'Xp' if inner else None
            elif r['entry'] == 'tuple' and not r.get('descriptor'):     # labels pointer: unlabeled only
                names = [self.name(a, depth + 1) for a in args]
                if not names:
                    result = 'yt'
                elif all(names) and len(names) > 1:
                    result = names[0] + '_' + ''.join(names[1:]) + 't'
            elif r['entry'] == 'existential':
                superclass, protocols = (args[0] if args else 0), args[1:]
                names = [self.protocol(p) for p in protocols]
                if all(names):
                    plist = (names[0] + '_' + ''.join(names[1:])) if names else 'y'
                    if superclass:
                        sup = self.name(superclass, depth + 1)
                        result = plist + sup + 'Xc' if sup else None
                    elif r.get('constraint') == 0:
                        result = plist + 'Xl'
                    else:
                        result = plist + 'p'
            elif r['entry'] == 'objc-class' and census.where(r.get('descriptor') or 0) == 'cache':
                result = self.objc_class(r['descriptor'] - census.slide)
        self.memo[value] = result
        return result

    def params(self, descriptor):
        flags = struct.unpack('<I', bytes(self.b.installed.read(descriptor, 4)))[0]
        if flags & 0x1f not in VALUE_KINDS + (16,):
            return None
        if not flags & 0x80:
            return 0
        offset = 52 if flags & 0x1f == 16 else 36
        return struct.unpack('<H', bytes(self.b.installed.read(descriptor + offset, 2)))[0]


class Builder:
    """Translate one capture's keys (installed-family addresses) into stock-cache constructors."""

    def __init__(self, graph, installed, stock, installed_refs, stock_refs, kinds='value'):
        self.graph, self.installed, self.stock = graph, installed, stock
        self.irefs, self.srefs = installed_refs, stock_refs
        self.loads, self.kinds = set(), kinds
        self.namer = Namer(self)

    def portable(self, offset):
        """A binary reference for an installed-family offset that names the same bytes' place in STOCK."""
        try:
            ref = self.irefs.encode(self.ibase + offset)
        except Refusal as error:
            raise Drop('not file-backed in the installed family: ' + str(error))
        try:
            self.srefs.decode(dict(ref, kind='binary'))
        except (Refusal, KeyError):
            raise Drop('not in the stock cache: ' + ref['image'])
        return ref

    def stock_address(self, ref):
        return self.srefs.decode(dict(ref, kind='binary'))

    def word(self, read, address):
        return struct.unpack('<Q', bytes(read(address, 8)))[0]

    def reference(self, offset):
        """Static metadata in the cache: the same section place in STOCK, with the same kind and descriptor."""
        ref = self.portable(offset)
        address = self.stock_address(ref)
        kind_i, kind_s = self.word(self.installed.read, self.ibase + offset), self.word(self.stock.read, address)
        if kind_i != kind_s:
            raise Drop(f'metadata kind differs in the stock cache ({kind_i:#x} != {kind_s:#x})')
        if kind_i in (0x200, 0x201, 0x202):
            d_i = rebased(self.word(self.installed.read, self.ibase + offset + 8), self.ibase)
            d_s = rebased(self.word(self.stock.read, address + 8), self.stock.main.mappings[0].address)
            try:
                same = self.irefs.encode(d_i) == self.srefs.encode(d_s)
            except Refusal:
                same = False
            if not same:
                raise Drop('metadata descriptor differs in the stock cache')
        self.loads.add(ref['image'])
        return self.graph.constructor('reference', metadata=binary_reference(ref, 'x86_64'))

    def descriptor(self, offset):
        ref = self.portable(offset)
        flags = struct.unpack('<I', bytes(self.installed.read(self.ibase + offset, 4)))[0]
        stock_flags = struct.unpack('<I', bytes(self.stock.read(self.stock_address(ref), 4)))[0]
        if flags != stock_flags:
            raise Drop('descriptor flags differ in the stock cache')
        if flags & 0x1f not in VALUE_KINDS or not flags & 0x80:
            raise Drop('not a generic struct or enum descriptor')
        params, _, keys, header_flags = struct.unpack('<4H', bytes(self.installed.read(self.ibase + offset + 36, 8)))
        if header_flags & ~2:
            raise Drop('generic context with packs or values')
        self.loads.add(ref['image'])
        return ref, params

    def keyed(self, key, depth):
        """The constructor of a prespecialized-table key (cache offsets): a catalog record the process got from the
        table, made again from its descriptor and type arguments."""
        if depth > 32:
            raise Drop('argument chain too deep')
        ref, params = self.descriptor(key[0])
        if len(key) < 1 + params:
            raise Drop('table key shorter than its type parameters')
        return self.graph.constructor('generic', descriptor=binary_reference(ref, 'x86_64'),
                                      arguments=[self.cached(k, depth + 1) for k in key[1:1 + params]])

    def cached(self, offset, depth):
        """An argument inside the installed cache: static metadata, or a table record."""
        try:
            return self.reference(offset)
        except Drop:
            if offset not in self.table:
                raise
        return self.keyed(self.table[offset], depth)

    def generic(self, index, depth=0):
        """The constructor of traced request INDEX (a generic value result)."""
        census, request = self.census, self.census.requests[index]
        if depth > 32:
            raise Drop('argument chain too deep')
        descriptor = request['descriptor']
        if census.where(descriptor) != 'cache':
            raise Drop('descriptor outside the cache')
        ref, params = self.descriptor(descriptor - census.slide - self.ibase)
        arguments = request['arguments'][:params]
        if len(arguments) != params:
            raise Drop('fewer arguments than type parameters')
        return self.graph.constructor('generic', descriptor=binary_reference(ref, 'x86_64'),
                                      arguments=[self.argument(a, depth + 1) for a in arguments])

    def argument(self, value, depth):
        census = self.census
        where = census.where(value)
        made = census.made.get(value)
        if where == 'cache':
            try:
                return self.cached(value - census.slide - self.ibase, depth)
            except Drop:
                if made is None:
                    raise
        if made is not None and census.requests[made]['entry'] in ('generic', 'prespecialized'):
            return self.generic(made, depth)
        if self.kinds == 'all' and made is not None and census.requests[made]['entry'] in NAMED_KINDS:
            name = self.namer.name(value)
            if name is None:
                raise Drop(f'{census.requests[made]["entry"]} argument cannot be named')
            return self.graph.constructor('resolve', name=name)
        if made is not None:
            raise Drop(f'argument made by {census.requests[made]["entry"]}')
        raise Drop(f'argument is {where}, not made by a traced generic request')


def run(captures, installed_path, stock_path, kinds='value'):
    from .loader_generation import LoaderFamily
    from .swift_census import CacheView, Census, find_slide, image_segments, normalize, vmmap_regions
    from .swift_metadata import References, pointer_entries
    from .swift_runtime_graph import summarize_capture
    graph = MetadataGraph()
    view, family = CacheView.open(installed_path)
    stock = LoaderFamily(stock_path)
    try:
        builder = Builder(graph, family, stock, References(family), References(stock), kinds)
        builder.ibase = view.base
        entries, _ = pointer_entries(family)
        builder.table = {values[0]: key for key, values in entries.items() if len(values) == 1}
        roots, observed, reasons, skipped = {}, [], Counter(), []
        for capture in captures:
            capture = Path(capture)
            if not ((capture / 'trace.txt').is_file() or (capture / 'trace.json').is_file()) \
                    or not (capture / 'vmmap.txt').is_file():
                skipped.append(capture.name)        # no trace, or the process was gone before its map was read
                continue
            meta = json.loads((capture / 'meta.json').read_text()) if (capture / 'meta.json').is_file() else {}
            process = meta.get('process') or capture.name
            if (capture / 'trace.txt').is_file():
                profile = json.loads((capture / 'profile.json').read_text())
                error = capture / 'dtrace.err'
                trace = summarize_capture((capture / 'trace.txt').read_text(),
                                          error.read_text() if error.is_file() else '', profile)
            else:       # an already summarized trace (swift-runtime-graph summarize, or census's .trace.json)
                trace = json.loads((capture / 'trace.json').read_text())
            if trace.get('cache_uuid') and trace['cache_uuid'] != view.uuid:
                raise Refusal(f'{capture}: traced on cache {trace["cache_uuid"]}, not the family {view.uuid}')
            requests = normalize(trace)
            regions = vmmap_regions((capture / 'vmmap.txt').read_text())
            images = capture / 'images.txt'
            slide = find_slide(view, regions, image_segments(images.read_text()) if images.is_file() else None)
            census = Census(view, requests, regions, slide)
            builder.census = census
            seen = set()
            for i, request in enumerate(requests):
                if request['entry'] not in ('generic', 'prespecialized'):
                    continue
                cls = census.classify(i)
                # A witness-table argument is not part of the worker's constructor (it rebuilds the witness keys
                # by conformance lookup), so a key blocked only by one is a struct or enum key like the others.
                witness_only = cls == 'built: other entry points' and census.blockers(i) <= {'made:witness'}
                if cls not in (ALL_CLASSES if kinds == 'all' else (ROOT_CLASS,)) and not witness_only:
                    continue
                key = census.key(request)
                if key in seen:
                    continue
                seen.add(key)
                row = dict(process=process, key=[hex(k) if isinstance(k, int) else k for k in key])
                try:
                    constructor = builder.generic(i)
                    node = graph.document['constructors'][constructor]
                    row.update(state='requested', constructor=constructor)
                    roots.setdefault(constructor, dict(owner=node['descriptor']['image'], processes=set()))
                    roots[constructor]['processes'].add(process)
                except Drop as reason:
                    row.update(state='dropped', reason=str(reason))
                    reasons[str(reason).split(':')[0]] += 1
                observed.append(row)
            if kinds == 'all':      # the other kinds' own results, as roots of their own (resolved by name)
                for request in requests:
                    if request['entry'] not in NAMED_KINDS or census.where(request.get('metadata')) != 'heap':
                        continue
                    value = request['metadata']
                    if ('named', value) in seen:
                        continue
                    seen.add(('named', value))
                    name = builder.namer.name(value)
                    row = dict(process=process, key=[request['entry'], hex(value)], kind=request['entry'])
                    if name is None:
                        row.update(state='dropped', reason=f'{request["entry"]} cannot be named')
                        reasons[row['reason']] += 1
                    else:
                        constructor = graph.constructor('resolve', name=name)
                        row.update(state='requested', constructor=constructor, name=name)
                        roots.setdefault(constructor, dict(owner=RESOLVER, processes=set()))
                        roots[constructor]['processes'].add(process)
                    observed.append(row)
        if kinds == 'all':
            builder.loads.add(RESOLVER)
        for number, (constructor, root) in enumerate(sorted(roots.items()), 1):
            graph.request(f'census-{number}', root['owner'], constructor, source=sorted(root['processes']))
        graph.document['loads'] = sorted(builder.loads)
        graph.document['evidence']['frontend'] = dict(
            kind='census', family=view.uuid, captures=[str(Path(c).name) for c in captures],
            observed=len(observed), requested=len(roots), dropped=dict(reasons), skipped=skipped,
            scope='Struct and enum keys a process built at run time with the whole closure in the cache.')
        return graph, observed
    finally:
        family.close()
        stock.close()


def main(argv):
    ap = argparse.ArgumentParser(prog='make census-requests', description=__doc__.split('\n\n')[0])
    ap.add_argument('--family', type=Path, required=True, help='the installed family the captures ran on')
    ap.add_argument('--stock', type=Path, required=True, help="Apple's family of the same build (262FA161)")
    ap.add_argument('--output', type=Path, required=True)
    ap.add_argument('--kinds', choices=('value', 'all'), default='value',
                    help='value: struct and enum keys (default); all: also keys and results of tuples, metatypes, '
                         'existentials and Objective-C class wrappers, named for the worker (KINDS.md)')
    ap.add_argument('captures', type=Path, nargs='+', help='capture.sh output folders')
    a = ap.parse_args(argv)
    a.output.mkdir(parents=True, exist_ok=False)
    graph, observed = run(a.captures, a.family, a.stock, a.kinds)
    observed_path = a.output / 'observed.json'
    observed_path.write_text(json.dumps(dict(schema=1, kind='swift-census-observed', keys=observed), indent=1,
                                        sort_keys=True) + '\n')
    graph.document['inputs'] = observation_inputs([observed_path], [])
    (a.output / 'requests.json').write_text(json.dumps(graph.document, indent=1, sort_keys=True) + '\n')
    by_process = Counter((r['process'], r['state']) for r in observed)
    frontend = graph.document['evidence']['frontend']
    lines = [f'family {frontend["family"]}: {frontend["observed"]} root keys observed, '
             f'{frontend["requested"]} distinct constructors requested']
    lines += [f'  dropped {n:5}  {reason}' for reason, n in sorted(frontend['dropped'].items(), key=lambda x: -x[1])]
    for process in sorted({p for p, _ in by_process}):
        lines.append(f'  {process:24} requested {by_process[(process, "requested")]:5}  '
                     f'dropped {by_process[(process, "dropped")]:5}')
    text = '\n'.join(lines) + '\n'
    (a.output / 'report.txt').write_text(text)
    print(text, end='')
    print(hashlib.sha256((a.output / 'requests.json').read_bytes()).hexdigest(), a.output / 'requests.json')
    return 0
