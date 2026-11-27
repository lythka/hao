"""make swift-filter CATALOG ALLOCATION REPLAY NEW_OUTPUT: drop the entries of a catalog whose native replay changed
identity, and every entry that refers to one of them, transitively.

CATALOG is a metadata-expand catalog.json and ALLOCATION its verification/allocation.json (the layout the replay ran);
REPLAY is that replay's JSONL, run to the end (REPLAY_CONTINUE), whose `identity_failure` lines index ALLOCATION's
records. NEW_OUTPUT/catalog.json is the filtered catalog and NEW_OUTPUT/dropped.json what was dropped and why. A
filtered catalog is verified again by staging and replaying it (metadata-expand) before it is pinned.
"""
import argparse
import json
from pathlib import Path

from .swift_metadata import write_json


def owned(row):
    """The catalog ids a record or witness refers to: its key's and its pointers' owned references."""
    refs = list(row['key']) + [p['ref'] for p in row.get('pointers', [])]
    return {r['owned'] for r in refs if isinstance(r, dict) and 'owned' in r}


def filter_catalog(catalog, layout, replay_lines):
    """(filtered catalog, dropped record) for CATALOG, the replay's ALLOCATION layout and its JSONL lines."""
    bad = {layout['records'][json.loads(l)['identity_failure']]['id'] for l in replay_lines if 'identity_failure' in l}
    rows = catalog['records'] + catalog['witnesses']
    dropped = set(bad)
    while True:
        more = {r['id'] for r in rows if r['id'] not in dropped and owned(r) & dropped}
        if not more:
            break
        dropped |= more
    catalog = dict(catalog, records=[r for r in catalog['records'] if r['id'] not in dropped],
                   witnesses=[r for r in catalog['witnesses'] if r['id'] not in dropped])
    return catalog, dict(identity_failures=sorted(bad), dropped=sorted(dropped),
                         records=len(catalog['records']), witnesses=len(catalog['witnesses']))


def main(argv=None):
    p = argparse.ArgumentParser(prog='make swift-filter', description=__doc__,
                                formatter_class=argparse.RawDescriptionHelpFormatter)
    for name in ('catalog', 'allocation', 'replay', 'output'):
        p.add_argument(name, type=Path)
    a = p.parse_args(argv)
    catalog, report = filter_catalog(json.loads(a.catalog.read_text()), json.loads(a.allocation.read_text()),
                                     a.replay.read_text().splitlines())
    a.output.mkdir(parents=True, exist_ok=False)
    write_json(a.output / 'catalog.json', catalog)
    write_json(a.output / 'dropped.json', report)
    print(json.dumps({k: len(v) if isinstance(v, list) else v for k, v in report.items()}))
    return 0
