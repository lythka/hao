"""Cache features of one captured process, beside its Swift census: how much of what the shared cache precomputes
the process actually used.

- dyld: whether the program has a launch loader set in the cache's program pool (keyed by path, with its cdhash
  check), the images it mapped from the cache and from disk, and any cache image mapped from disk instead (an
  overridden image: dyld then reports the override flag true, which turns off Swift's precomputed tables).
- ObjC and Swift tables: the F counters of the capture (calls into dyld's selector, class, protocol, conformance
  and prespecialized tables; selector, class and protocol results inside the cache, i.e. preoptimized, or made at
  run time), and Swift conformance query results by where they live.
- refusals: hao's log lines for this process that refuse, deny or fail something.
"""
from collections import Counter
from pathlib import Path
import re

REFUSAL = re.compile(r'refus|denied|deny|fail|not allowed|unsupported', re.I)


def launch_sets(family):
    from .program_pool import original_inventory
    try:
        rows, _ = original_inventory(family)
    except Exception as error:          # a family without a program pool
        return {}, str(error)
    return rows, None


def images(segments, view, slide):
    """(path -> 'cache'|'disk') for every image with a __TEXT segment in the process."""
    lo, hi = view.low + slide, view.high + slide
    found = {}
    for segment, start, _, path in segments:
        if segment == '__TEXT':
            found[path] = 'cache' if lo <= start < hi else 'disk'
    return found


def features(capture, trace, view, family, census, segments, process):
    capture = Path(capture)
    sets, pool_error = launch_sets(family)
    mapped = images(segments, view, census.slide)
    cache_paths = set(view.images)
    main = next((p for p in mapped if p.endswith('/Contents/MacOS/' + process) or p.endswith('/' + process)), None)
    launch = sets.get(main) if main else None
    overridden = sorted(p for p, where in mapped.items() if where == 'disk' and p in cache_paths)
    conforms = Counter()
    for r in trace.get('requests', []):
        if r.get('entry') == 'conforms':
            conforms[census.where(r.get('result')) if r.get('result') else 'null'] += 1
    calls = sum(v.get('calls', 0) for k, v in trace.get('entries', {}).items() if v.get('kind') == 'conforms')
    log = capture / 'hao-process.log'
    refusals = [line.strip() for line in log.read_text(errors='replace').splitlines() if REFUSAL.search(line)] \
        if log.is_file() else []
    return dict(
        dyld=dict(main=main, launch_set=bool(launch), launch_set_checks_cdhash=bool(launch and launch['check_cdhash']),
                  program_pool_error=pool_error, images_from_cache=sum(w == 'cache' for w in mapped.values()),
                  images_from_disk=sorted(p for p, w in mapped.items() if w == 'disk'),
                  overridden_cache_images=overridden, override_flag_inferred=bool(overridden)),
        tables=trace.get('features', {}),
        swift_conformance=dict(calls=calls, distinct_results=dict(conforms)),
        refusals=dict(count=len(refusals), first=refusals[:20]))


def report(f):
    d = f['dyld']
    lines = ['cache features:',
             f'  dyld: launch set in cache {"yes" if d["launch_set"] else "no"}'
             f'{" (cdhash checked)" if d["launch_set_checks_cdhash"] else ""} for {d["main"]}; images from cache '
             f'{d["images_from_cache"]}, from disk {len(d["images_from_disk"])}; overridden cache images '
             f'{len(d["overridden_cache_images"])} (override flag {"ON" if d["override_flag_inferred"] else "off"})']
    for name, row in sorted(f['tables'].items()):
        extra = '' if row['mode'] != 'where' else (f'  results: cache {row["cache"]}, runtime {row["runtime"]}, '
                                                   f'null {row["null"]}')
        lines.append(f'  {name:38} calls {row["calls"]:8}{extra}')
    s = f['swift_conformance']
    lines.append(f'  swift conformance queries {s["calls"]}; distinct results by place: ' +
                 ', '.join(f'{k} {v}' for k, v in sorted(s['distinct_results'].items())))
    lines.append(f'  hao refusals/failures in its log: {f["refusals"]["count"]}')
    return '\n'.join(lines) + '\n'
