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
VALUE_KINDS = (17, 18)
DELTA_MASK = 0x00ffff0000000000


class Drop(Exception):
    pass


def rebased(raw, base):
    """A pointer as an x86_64 cache file stores it (slide info v2: delta bits 0x00ffff0000000000, value_add the
    cache base) as its unslid address."""
    value = raw & ~DELTA_MASK
    return value + base if value else 0


class Builder:
    """Translate one capture's keys (installed-family addresses) into stock-cache constructors."""

    def __init__(self, graph, installed, stock, installed_refs, stock_refs):
        self.graph, self.installed, self.stock = graph, installed, stock
        self.irefs, self.srefs = installed_refs, stock_refs
        self.loads = set()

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
        raise Drop(f'argument is {where}, not made by a traced generic request')


def run(captures, installed_path, stock_path):
    from .loader_generation import LoaderFamily
    from .swift_census import CacheView, Census, find_slide, image_segments, normalize, vmmap_regions
    from .swift_metadata import References, pointer_entries
    from .swift_runtime_graph import summarize_capture
    graph = MetadataGraph()
    view, family = CacheView.open(installed_path)
    stock = LoaderFamily(stock_path)
    try:
        builder = Builder(graph, family, stock, References(family), References(stock))
        builder.ibase = view.base
        entries, _ = pointer_entries(family)
        builder.table = {values[0]: key for key, values in entries.items() if len(values) == 1}
        roots, observed, reasons = {}, [], Counter()
        for capture in captures:
            capture = Path(capture)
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
                if census.classify(i) != ROOT_CLASS:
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
        for number, (constructor, root) in enumerate(sorted(roots.items()), 1):
            graph.request(f'census-{number}', root['owner'], constructor, source=sorted(root['processes']))
        graph.document['loads'] = sorted(builder.loads)
        graph.document['evidence']['frontend'] = dict(
            kind='census', family=view.uuid, captures=[str(Path(c).name) for c in captures],
            observed=len(observed), requested=len(roots), dropped=dict(reasons),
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
    ap.add_argument('captures', type=Path, nargs='+', help='capture.sh output folders')
    a = ap.parse_args(argv)
    a.output.mkdir(parents=True, exist_ok=False)
    graph, observed = run(a.captures, a.family, a.stock)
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
