"""make swift-filter CATALOG ALLOCATION REPLAY NEW_OUTPUT: drop the entries of a catalog whose native replay changed
identity, and every entry that refers to one of them, transitively.

CATALOG is a metadata-expand catalog.json and ALLOCATION its verification/allocation.json (the layout the replay ran);
REPLAY is that replay's JSONL, run to the end (REPLAY_CONTINUE), whose `identity_failure` lines index ALLOCATION's
records. NEW_OUTPUT/catalog.json is the filtered catalog and NEW_OUTPUT/dropped.json what was dropped and why. Fail-closed:
only records with their own passing replay result are kept (identity failures, non-direct results, uncovered or
invalid witness lookups and records without a result are dropped, with everything that refers to them), and the
evidence must belong to the catalog and show a completed run. `stage` in dropped.json says whether anything was
rejected: a rejecting filter is a diagnostic; the filtered catalog is verified by replaying it again before pinning.
"""
import argparse
import json
import sys
from pathlib import Path

from .swift_metadata import write_json


def owned(row):
    """The catalog ids a record or witness refers to: its key's and its pointers' owned references."""
    refs = list(row['key']) + [p['ref'] for p in row.get('pointers', [])]
    return {r['owned'] for r in refs if isinstance(r, dict) and 'owned' in r}


class EvidenceError(ValueError):
    """The replay evidence does not belong to this catalog and layout, or does not show a completed run."""


def classify(layout, replay_lines):
    """{layout index: (verdict, reason)} for every record the replay layout holds. A record passes only with its own
    passing result: a direct identity match, and for a witness an ordinary lookup that adopted a catalog witness.
    Everything else is rejected with its reason: an identity failure, a non-direct result, a generic class record
    without a passing class check (equal to Swift's own construction of its key, realized and read back through
    Objective-C), an uncovered witness (the runtime's own witness answered the ordinary lookup), an invalid ordinary
    result, or no result at all.
    The footer's failure count must equal the records the worker failed: those with an identity_failure line (any
    check), a non-direct result, or a witness whose ordinary result is not valid; its class_failures the failed class
    checks; a failed policy check refuses the evidence."""
    try:
        events = [json.loads(line) for line in replay_lines if line.strip()]
    except json.JSONDecodeError as error:
        raise EvidenceError(f'replay line is not JSON: {error}')
    if not events or 'record' in events[-1] or events[-1].get('complete') is not True:
        raise EvidenceError('replay did not run to its end (no complete footer)')
    footer, records = events[-1], layout['records']
    if footer.get('policy_failures'):
        raise EvidenceError(f"replay policy checks failed ({footer['policy_failures']})")
    results, failed, classes = {}, set(), {}
    for event in events:
        for field in ('record', 'identity_failure', 'class_check'):
            if field in event:
                index = event[field]
                if type(index) is not int or not 0 <= index < len(records):
                    raise EvidenceError(f'replay {field} {index!r} is outside the layout ({len(records)} records)')
        if 'record' in event:
            results.setdefault(event['record'], []).append(event)
        if 'identity_failure' in event:
            failed.add(event['identity_failure'])
        if 'class_check' in event:
            if event['class_check'] in classes:
                raise EvidenceError(f'replay repeats the class check of record {event["class_check"]}')
            classes[event['class_check']] = event
    verdicts = {}
    for index, record in enumerate(records):
        rows = results.get(index, [])
        if index in failed:
            verdicts[index] = ('rejected', 'identity_failure')
        elif not rows:
            verdicts[index] = ('rejected', 'no_result')
        elif any(row.get('direct') is not True for row in rows):
            verdicts[index] = ('rejected', 'not_direct')
        elif record.get('abi_family') == 'generic-class' and not (
                classes.get(index, {}).get('native') is True and classes.get(index, {}).get('objc') is True):
            # Served as Complete with no completion (CLASSES.md): the record must equal Swift's own construction of
            # its key and be realized and read back through Objective-C, else it is refused.
            verdicts[index] = ('rejected', 'class_check')
        elif record['kind'] == 'protocol-witness':
            row = rows[-1]
            if row.get('ordinary_valid') is not True:
                verdicts[index] = ('rejected', 'ordinary_invalid')
            elif row.get('ordinary_source') == 'runtime':
                verdicts[index] = ('rejected', 'uncovered')
            elif (row.get('ordinary') is True and
                  row.get('ordinary_source') == 'catalog' and isinstance(row.get('ordinary_record'), int) and
                  0 <= row['ordinary_record'] < len(records) and
                  records[row['ordinary_record']]['kind'] == 'protocol-witness'):
                verdicts[index] = ('passed', None)
            else:
                verdicts[index] = ('rejected', 'ordinary_invalid')
        else:
            verdicts[index] = ('passed', None)
    if any(records[i].get('abi_family') != 'generic-class' for i in classes):
        raise EvidenceError('replay has a class check for a record the layout does not hold as a class')
    if 'class_failures' in footer and footer['class_failures'] != sum(
            1 for event in classes.values() if not (event.get('native') is True and event.get('objc') is True)):
        raise EvidenceError(f'replay footer reports {footer["class_failures"]} class failures; the class checks show '
                            'another number')
    worker_failed = sum(1 for index, (verdict, why) in verdicts.items()
                        if why in ('identity_failure', 'not_direct') or
                        (why == 'ordinary_invalid' and results[index][-1].get('ordinary_valid') is not True))
    reported = footer.get('failures')
    if reported is not None and reported != worker_failed:
        raise EvidenceError(f'replay footer reports {reported} failures; the result lines show another number')
    return verdicts


def filter_catalog(catalog, layout, replay_lines, catalog_sha256):
    """(filtered catalog, report) for CATALOG, the replay's ALLOCATION layout and its JSONL lines: keep only records
    with their own passing evidence, and drop every rejected record and everything that refers to it, transitively.
    The layout must hold exactly the catalog's records and witnesses and name the SHA256 of the catalog file it was
    made from (CATALOG_SHA256): IDs alone do not show that these bytes were the ones replayed. A report whose `stage` is `rejected` is a
    completed diagnostic, not verification: the filtered catalog is verified by replaying it again."""
    if layout.get('catalog_sha256') != catalog_sha256:
        raise EvidenceError('the replay layout was not made from this catalog file '
                            f'(layout names {layout.get("catalog_sha256")}, catalog is {catalog_sha256})')
    rows = catalog['records'] + catalog['witnesses']
    ids = [r['id'] for r in rows]
    laid = [r['id'] for r in layout['records']]
    if len(set(ids)) != len(ids):
        raise EvidenceError(f'the catalog repeats {len(ids) - len(set(ids))} ids')
    if len(set(laid)) != len(laid) or set(laid) != set(ids):
        raise EvidenceError(f'the replay layout does not hold exactly this catalog ({len(set(laid) - set(ids))} '
                            f'unknown, {len(set(ids) - set(laid))} without a layout place)')
    verdicts = classify(layout, replay_lines)
    reasons = {}
    for index, (verdict, why) in verdicts.items():
        if verdict != 'passed':
            reasons.setdefault(why, []).append(laid[index])
    # A record that embeds a generic class record other than as a class record's superclass would hand Swift that
    # class without the runtime's registration (swift_class.class_edge_violations): left out with its dependents.
    from .swift_class import class_edge_violations
    already = {i for group in reasons.values() for i in group}
    edges = sorted(i for i in class_edge_violations(catalog) if i not in already)
    if edges:
        reasons['class_edge'] = edges
    rejected = {i for group in reasons.values() for i in group}
    dropped = set(rejected)
    while True:
        more = {r['id'] for r in rows if r['id'] not in dropped and owned(r) & dropped}
        if not more:
            break
        dropped |= more
    filtered = dict(catalog, records=[r for r in catalog['records'] if r['id'] not in dropped],
                    witnesses=[r for r in catalog['witnesses'] if r['id'] not in dropped])
    report = dict(stage='rejected' if rejected else 'passed', rejected={k: sorted(v) for k, v in sorted(reasons.items())},
                  identity_failures=sorted(reasons.get('identity_failure', [])), dependents=sorted(dropped - rejected),
                  dropped=sorted(dropped), records=len(filtered['records']), witnesses=len(filtered['witnesses']))
    return filtered, report


def main(argv=None):
    p = argparse.ArgumentParser(prog='make swift-filter', description=__doc__,
                                formatter_class=argparse.RawDescriptionHelpFormatter)
    for name in ('catalog', 'allocation', 'replay', 'output'):
        p.add_argument(name, type=Path)
    a = p.parse_args(argv)
    import hashlib
    raw = a.catalog.read_bytes()
    try:
        catalog, report = filter_catalog(json.loads(raw), json.loads(a.allocation.read_text()),
                                         a.replay.read_text().splitlines(), hashlib.sha256(raw).hexdigest())
    except EvidenceError as error:
        print(f'swift-filter: refused: {error}', file=sys.stderr)
        return 2
    a.output.mkdir(parents=True, exist_ok=False)
    write_json(a.output / 'catalog.json', catalog)
    write_json(a.output / 'dropped.json', report)
    print(json.dumps({k: (len(v) if isinstance(v, list) else {r: len(i) for r, i in v.items()} if isinstance(v, dict)
                          else v) for k, v in report.items()}))
    return 0
