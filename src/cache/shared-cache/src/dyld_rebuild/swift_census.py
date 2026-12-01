"""Census of one process's Swift metadata requests against the installed cache family.

Every generic metadata result of a swift-runtime-graph trace is classed as served by the cache (the prespecialized
table's Apple or catalog entries, or static metadata) or built at run time, and each built key gets its blockers:
what keeps it out of the catalog today. A heap argument is attributed to the traced entry point that made it
(schema-2 traces); "heap-unknown" is a heap argument no traced constructor made: made before the trace began, or
seen only through a lookup (mangled name, conformance query) whose request does not name its structure.

Guest metadata is anything in a file-backed region outside the cache range of the process's vmmap: hao maps the
arm64 images itself, so dyld's own image list misses them.
"""
import argparse
from bisect import bisect_right
from collections import Counter
import hashlib
import json
from pathlib import Path
import re
import struct

GENERIC = ('generic', 'prespecialized')
# Preference when one value is the result of several entry points: constructors first, in this order.
from .swift_runtime_graph import CONSTRUCTORS  # noqa: E402
ANCHOR = '/usr/lib/libobjc.A.dylib'
DESCRIPTOR_KINDS = {16: 'class', 17: 'struct', 18: 'enum'}
CLASSES = ('served: table, Apple entry', 'served: table, catalog entry', 'served: static',
           'built: all-cache struct or enum', 'built: all-cache class', 'built: other entry points',
           'built: unknown heap', 'built: unknown heap, class', 'built: guest')


class CacheView:
    """What the census reads from an installed family: range, image addresses, bytes and table keys."""
    def __init__(self, uuid, base, low, high, images, read, table_keys):
        self.uuid, self.base, self.low, self.high = uuid, base, low, high
        self.images, self.read, self.table_keys = dict(images), read, table_keys

    @classmethod
    def open(cls, path):
        import uuid as uuid_
        from .cache import CacheFamily
        from .swift_metadata import pointer_entries
        family = CacheFamily(path)
        entries, _ = pointer_entries(family)
        return cls(str(uuid_.UUID(bytes=bytes(family.main.data[88:104]))), family.main.mappings[0].address,
                   min(m.address for f in family.files for m in f.mappings),
                   max(m.address + m.size for f in family.files for m in f.mappings),
                   family.images, family.read, set(entries)), family


def table_keys(path):
    """Prespecialized table keys of a family (offsets from its base), e.g. Apple's stock cache."""
    from .cache import CacheFamily
    from .swift_metadata import pointer_entries
    family = CacheFamily(path)
    try:
        return set(pointer_entries(family)[0])
    finally:
        family.close()


VMMAP_REGION = re.compile(r'^(.{24,}?)\s+([0-9a-f]+)-([0-9a-f]+)\s+\[.*?SM=\w+\s+(/\S.*)$')


def vmmap_regions(text):
    """(start, end, path, region type) of every file-backed region of a `vmmap -w` report."""
    rows = []
    for line in text.splitlines():
        m = VMMAP_REGION.match(line.rstrip())
        if m:
            rows.append((int(m.group(2), 16), int(m.group(3), 16), m.group(4), m.group(1).strip()))
    return rows


def image_segments(text):
    """(segment, start, end, path) of an image list: `SEGMENT START-END PATH` per line."""
    rows = []
    for line in text.splitlines():
        parts = line.rstrip('\n').split(' ', 2)
        try:
            seg, span, path = parts
            a, b = (int(x, 16) for x in span.split('-'))
        except ValueError:
            continue
        rows.append((seg, a, b, path))
    return rows


def find_slide(view, regions, segments=None):
    """The slide from the anchor library's __TEXT, in the image list if given, else in the vmmap."""
    if segments:
        start = next((a for seg, a, b, p in segments if p == ANCHOR and seg == '__TEXT'), None)
    else:
        start = next((a for a, b, p, kind in regions if p == ANCHOR and kind.split()[0] == '__TEXT'), None)
    if start is None:
        raise ValueError(f'no __TEXT of {ANCHOR} in the process map')
    return start - view.images[ANCHOR]


def normalize(trace):
    """Requests of a schema-1 (generic only) or schema-2 trace, each with its entry kind."""
    rows = []
    for r in trace['requests']:
        r = dict(r)
        r.setdefault('entry', 'generic')
        r.setdefault('arguments', [])
        rows.append(r)
    return rows


class Census:
    def __init__(self, view, requests, regions, slide, stock_keys=None):
        self.view, self.requests, self.slide, self.stock = view, requests, slide, stock_keys
        self.lo, self.hi = view.low + slide, view.high + slide
        self.guest = sorted((a, b, p) for a, b, p, _ in regions if not (self.lo <= a < self.hi))
        self.gstarts = [g[0] for g in self.guest]
        rank = {k: i for i, k in enumerate(CONSTRUCTORS)}
        self.made = {}
        for i, r in enumerate(requests):
            value = r.get('metadata')
            if not value or self.where(value) != 'heap':
                continue
            j = self.made.get(value)
            if j is None or rank.get(r['entry'], len(rank)) < rank.get(requests[j]['entry'], len(rank)):
                self.made[value] = i
        self.memo = {}

    def where(self, x):
        if x is None:
            return 'missing'
        if x == 0:
            return 'null'
        if self.lo <= x < self.hi:
            return 'cache'
        i = bisect_right(self.gstarts, x) - 1
        if i >= 0 and self.guest[i][0] <= x < self.guest[i][1]:
            return 'guest'
        return 'heap'

    def guest_image(self, x):
        i = bisect_right(self.gstarts, x) - 1
        return self.guest[i][2] if i >= 0 and self.guest[i][0] <= x < self.guest[i][1] else None

    def descriptor_kind(self, x):
        if self.where(x) != 'cache':
            return 'guest-descriptor' if self.where(x) == 'guest' else self.where(x)
        try:
            flags = struct.unpack('<I', bytes(self.view.read(x - self.slide, 4)))[0]
        except Exception:
            return '?'
        return DESCRIPTOR_KINDS.get(flags & 0x1f, 'kind%d' % (flags & 0x1f))

    def origin(self, value):
        """The entry kind that made a heap value, or None."""
        i = self.made.get(value)
        if i is None:
            return None
        kind = self.requests[i]['entry']
        return kind if kind in CONSTRUCTORS else None

    def blockers(self, i, stack=()):
        """What keeps request i's result out of the cache: through every traced constructor it depends on."""
        if i in self.memo:
            return self.memo[i]
        if i in stack:
            return frozenset()
        r, found = self.requests[i], set()
        d = r.get('descriptor')
        if d:
            w = self.where(d)
            if w == 'guest':
                found.add('guest')
            elif r['entry'] in GENERIC and w == 'cache' and self.descriptor_kind(d) == 'class':
                found.add('class-descriptor')
        for a in r['arguments']:
            w = self.where(a)
            if w == 'guest':
                found.add('guest')
            elif w in ('heap', 'missing'):
                kind = self.origin(a) if w == 'heap' else None
                if kind is None:
                    found.add('heap-unknown')
                    continue
                if kind not in GENERIC:
                    found.add('made:' + kind)
                found |= self.blockers(self.made[a], stack + (i,))
        self.memo[i] = frozenset(found)
        return self.memo[i]

    def key(self, r):
        base = self.view.base
        return tuple([r['descriptor'] - self.slide - base] +
                     [a - self.slide - base if a and self.lo <= a < self.hi else a for a in r['arguments']])

    def classify(self, i):
        r = self.requests[i]
        if self.where(r['metadata']) == 'cache':
            if self.key(r) in self.view.table_keys:
                return 'served: table, Apple entry' if self.stock is not None and self.key(r) in self.stock \
                    else 'served: table, catalog entry'
            return 'served: static'
        b = self.blockers(i)
        if 'guest' in b:
            return 'built: guest'
        if 'heap-unknown' in b:
            return 'built: unknown heap, class' if 'class-descriptor' in b else 'built: unknown heap'
        if any(x.startswith('made:') for x in b):
            return 'built: other entry points'
        return 'built: all-cache class' if 'class-descriptor' in b else 'built: all-cache struct or enum'

    def describe(self, x):
        w = self.where(x)
        if w == 'cache':
            return f'cache+{x - self.slide - self.view.base:#x}'
        if w == 'guest':
            return f'guest:{self.guest_image(x)}'
        return w


def run(view, trace, vmmap_text, images_text=None, stock_keys=None):
    requests = normalize(trace)
    regions = vmmap_regions(vmmap_text)
    slide = find_slide(view, regions, image_segments(images_text) if images_text else None)
    c = Census(view, requests, regions, slide, stock_keys)
    classes, blocker_sets, origins, unknown, kinds = Counter(), Counter(), Counter(), set(), {}
    unknown_seen_by, rows, built_in_table = Counter(), [], 0
    for i, r in enumerate(requests):
        if r['entry'] not in GENERIC:
            continue
        cls = c.classify(i)
        classes[cls] += 1
        table = ('apple' if cls == 'served: table, Apple entry' else 'catalog' if cls == 'served: table, catalog entry'
                 else None)
        b = sorted(c.blockers(i)) if cls.startswith('built') else []
        if cls.startswith('built'):
            blocker_sets[tuple(b)] += 1
            built_in_table += c.key(r) in view.table_keys
        args = []
        for a in r['arguments']:
            w = c.where(a)
            made = c.origin(a) if w == 'heap' else None
            if w == 'heap' and cls.startswith('built'):    # what blocks a built key; served keys need nothing
                origins[made or 'unknown'] += 1
                if made is None:
                    unknown.add(a)
                    j = c.made.get(a)
                    if j is not None:
                        unknown_seen_by[requests[j]['entry']] += 1
            args.append(dict(where=c.describe(a), **({'made_by': made} if made else {})))
        rows.append(dict(result=hex(r['metadata']), entry=r['entry'], descriptor=c.describe(r['descriptor']),
                         descriptor_kind=c.descriptor_kind(r['descriptor']), class_=cls, blockers=b, table=table,
                         arguments=args, **({'wall': r['wall']} if 'wall' in r else {})))
    for i, r in enumerate(requests):
        k = kinds.setdefault(r['entry'], dict(results=0, where=Counter(), built=Counter()))
        k['results'] += 1
        w = c.where(r.get('metadata'))
        k['where'][w] += 1
        if r['entry'] not in GENERIC and w == 'heap':
            k['built'][', '.join(sorted(c.blockers(i))) or 'all-cache'] += 1
    for k in kinds.values():
        k['where'], k['built'] = dict(k['where']), dict(k['built'].most_common())
    served = sum(v for k, v in classes.items() if k.startswith('served'))
    return dict(
        schema=1, kind='swift-metadata-census', cache_uuid=view.uuid, trace_cache_uuid=trace.get('cache_uuid'),
        slide=hex(slide), cache_range=[hex(c.lo), hex(c.hi)], trace_schema=trace.get('schema', 1),
        trace_complete=trace.get('complete'), generic_results=sum(classes.values()), served=served,
        built=sum(classes.values()) - served, classes={k: classes.get(k, 0) for k in CLASSES},
        blocker_sets=[dict(blockers=list(k), results=v) for k, v in blocker_sets.most_common()],
        built_keys_in_table=built_in_table, heap_arguments_by_origin=dict(origins.most_common()),
        unknown_heap_arguments=len(unknown), unknown_seen_only_through=dict(unknown_seen_by),
        entry_points=kinds, stock_compared=stock_keys is not None, keys=rows,
        terms={'heap-unknown': 'a heap argument no traced constructor made: made before the trace began, or seen '
                               'only through a lookup',
               'made:KIND': 'a heap argument made by that entry point: catalogable once the generator makes KIND',
               'class-descriptor': 'a generic class: the generator makes structs and enums only',
               'guest': 'a descriptor or argument in an arm64 image hao maps: not the x86_64 cache'})


def report(result):
    lines = [f'cache {result["cache_uuid"]} slide {result["slide"]} range {" ".join(result["cache_range"])}',
             f'generic results {result["generic_results"]}: served {result["served"]}, built {result["built"]}']
    for k, v in result['classes'].items():
        lines.append(f'  {k:34} {v}')
    lines.append('blocker sets of built results:')
    for row in result['blocker_sets']:
        lines.append(f'  {", ".join(row["blockers"]) or "none (catalogable now)":60} {row["results"]}')
    lines.append(f'built results whose key is in the table: {result["built_keys_in_table"]}')
    lines.append('heap arguments of built keys, by the entry point that made them: ' +
                 ', '.join(f'{k} {v}' for k, v in result['heap_arguments_by_origin'].items()))
    lines.append(f'distinct heap arguments of built keys, origin unknown: {result["unknown_heap_arguments"]}')
    if result['unknown_seen_only_through']:
        lines.append('  of which seen only through a lookup: ' +
                     ', '.join(f'{k} {v}' for k, v in result['unknown_seen_only_through'].items()))
    lines.append('entry points (distinct results by where the result lives):')
    for kind, k in sorted(result['entry_points'].items(), key=lambda kv: -kv[1]['results']):
        lines.append(f'  {kind:22} {k["results"]:6}  ' + ' '.join(f'{w} {n}' for w, n in sorted(k['where'].items())))
    if not result['stock_compared']:
        lines.append('no stock family given: every table hit is counted as a catalog entry')
    return '\n'.join(lines) + '\n'


def sha(path):
    with open(path, 'rb') as f:
        return hashlib.file_digest(f, 'sha256').hexdigest()


def main(argv):
    ap = argparse.ArgumentParser(prog='make census', description=__doc__.split('\n\n')[0] + ' With the cache '
                                 'features beside it (census_features.py).')
    ap.add_argument('--family', type=Path, required=True, help='installed family (dyld_shared_cache_x86_64)')
    ap.add_argument('--stock', type=Path, help="Apple's family of the same build: splits table hits Apple/catalog")
    ap.add_argument('--capture', type=Path, help='a capture.sh output folder (trace.txt, vmmap.txt, profile.json)')
    ap.add_argument('--trace', type=Path, help='a summarized swift-runtime-graph trace (JSON)')
    ap.add_argument('--vmmap', type=Path, help='vmmap -w of the traced process')
    ap.add_argument('--images', type=Path, help='image list, SEGMENT START-END PATH per line (default: the vmmap)')
    ap.add_argument('--output', type=Path, required=True, help='census JSON; the text report goes beside it (.txt)')
    a = ap.parse_args(argv)
    inputs, meta = [], None
    if a.capture:
        from .swift_runtime_graph import summarize_capture
        profile = json.loads((a.capture / 'profile.json').read_text())
        err = a.capture / 'dtrace.err'
        trace = summarize_capture((a.capture / 'trace.txt').read_text(), err.read_text() if err.exists() else '',
                                  profile)
        meta = json.loads((a.capture / 'meta.json').read_text()) if (a.capture / 'meta.json').exists() else None
        vmmap = a.vmmap or a.capture / 'vmmap.txt'
        images = a.images
        inputs += [a.capture / n for n in ('trace.txt', 'profile.json', 'meta.json') if (a.capture / n).exists()]
        a.output.parent.mkdir(parents=True, exist_ok=True)
        a.output.with_suffix('.trace.json').write_text(json.dumps(trace, indent=1, sort_keys=True) + '\n')
    elif a.trace and a.vmmap:
        trace, vmmap, images = json.loads(a.trace.read_text()), a.vmmap, a.images
        inputs.append(a.trace)
    else:
        ap.error('give --capture DIR, or --trace and --vmmap')
    inputs += [vmmap] + ([images] if images else [])
    view, family = CacheView.open(a.family)
    try:
        stock = table_keys(a.stock) if a.stock else None
        result = run(view, trace, vmmap.read_text(), images.read_text() if images else None, stock)
        from .census_features import features as cache_features
        regions = vmmap_regions(vmmap.read_text())
        listed = images or (a.capture / 'images.txt' if a.capture and (a.capture / 'images.txt').is_file() else None)
        segments = image_segments(listed.read_text()) if listed else \
            [(kind.split()[0], start, end, path) for start, end, path, kind in regions]
        process = (meta or {}).get('process') or ''
        result['features'] = cache_features(a.capture or a.trace.parent, trace, view, family,
                                            Census(view, normalize(trace), regions, int(result['slide'], 16)),
                                            segments, process)
    finally:
        family.close()
    problems = []
    if trace.get('cache_uuid') and trace['cache_uuid'] != view.uuid:
        problems.append(f'trace cache {trace["cache_uuid"]} is not the family {view.uuid}')
    if meta:
        result['capture'] = {k: meta.get(k) for k in ('process', 'pid', 'scenario', 'mode', 'image_revision',
                                                      'os_build', 'started', 'ended', 'hao_env')}
        if meta.get('slide') and int(meta['slide'], 16) != int(result['slide'], 16):
            problems.append(f'bound slide {meta["slide"]} differs from the process map {result["slide"]}')
    result['problems'] = problems + ([] if trace.get('complete', True) else ['trace incomplete: ' +
                                                                            '; '.join(trace.get('errors', [])[:5])])
    result['inputs'] = [dict(path=str(p), sha256=sha(p)) for p in inputs]
    a.output.parent.mkdir(parents=True, exist_ok=True)
    a.output.write_text(json.dumps(result, indent=1, sort_keys=True) + '\n')
    from .census_features import report as features_report
    text = report(result) + features_report(result['features']) + ''.join(f'PROBLEM: {p}\n' for p in result['problems'])
    a.output.with_suffix('.txt').write_text(text)
    print(text, end='')
    return 1 if problems else 0
