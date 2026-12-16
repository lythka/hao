#!/usr/bin/env python3.14
"""recorded.py: the recorded-request suite. Every distinct compile request a capture set holds (first boots and app
sweeps of real HD 4000 laptops: metal27_capture_set) replayed through the stand-in and the image's compiler stack on
the host, each in a process of its own, against the outcome the suite records for it on each build.

  recorded.py run EXPECT --captures DIR --view VIEW [--build BUILD] [--cache DIR] [--other-engine] [--hostrt RT]
                  [--jobs N] [--out DIR]
      replays every distinct request of the capture set DIR (replyseed.py prepare: the key the image VIEW's installed
      compiler service derives, its identities checked against BUILD's record; the reply cache off) and compares each
      outcome with EXPECT's for BUILD. Prints one line per difference and the totals; exit 1 on any difference, on a
      request EXPECT does not list or a listed one the capture set lacks, or on a key the harness and replyseed.py
      derive differently. --out keeps outcomes.json (per request: outcome, status, error, ms, key)
  recorded.py record EXPECT --captures DIR --outcomes FILE --build BUILD [--row NAME --store PATH]
      writes (or updates for BUILD) EXPECT from a run's outcomes.json: one entry per distinct request
  recorded.py check EXPECT [--captures DIR]
      the file alone (no store, no Rosetta: CI): every request has a type, its records, an outcome per build from the
      set, a reason for every refusal, no abort or timeout expected; with DIR, the capture set is the one it lists

Outcomes (replyseed.py outcome): ok (status 0), refused (a failed compile answered to 27: the stand-in's refusal or
the compiler's), abort (the process ended by a signal or another exit: an assertion, a crash), timeout. A request is
identified by replyseed.py group_id (type, binding, plugin path, target data, request bytes); its records keep their
capture names, so a boot-critical request (WindowServer's) is found by name.
"""
import argparse
import collections
import hashlib
import json
import os
from pathlib import Path
import runpy
import sys

HERE = Path(__file__).resolve().parent
OUTCOMES = ('ok', 'refused', 'abort', 'timeout')
EXPECTED = ('ok', 'refused')   # what a request may be expected to give: never an abort or a timeout
BOOT = 'WindowServer'


def seed():
    return runpy.run_path(str(HERE / 'replyseed.py'))


def groups_of(S, captures):
    """{group id: [records]} of the capture folders CAPTURES, records sorted by file name."""
    groups = {}
    for c in S['load_captures'](captures):
        groups.setdefault(S['group_id'](c), []).append(c)
    for g in groups.values():
        g.sort(key=lambda c: Path(c['file']).name)
    return groups


def compare(expect, build, groups, results):
    """Differences between RESULTS ({group: replay result}) and EXPECT for BUILD: a list of text lines."""
    want = expect['requests']
    diff = []
    for g in sorted(set(groups) - set(want)):
        diff.append(f'{g[:16]} type {groups[g][0]["type"]}: not in the suite ({Path(groups[g][0]["file"]).name})')
    for g in sorted(set(want) - set(groups)):
        diff.append(f'{g[:16]}: in the suite, not in the capture set')
    for g in sorted(set(want) & set(results)):
        w, r = want[g]['outcome'].get(build), results[g]
        if w is None:
            diff.append(f'{g[:16]}: no outcome recorded for {build}')
        elif r['outcome'] != w:
            diff.append(f'{g[:16]} type {want[g]["type"]} ({want[g]["captures"][0]}): {build} {r["outcome"]}, expected {w}'
                        + (f': {r["error"]}' if r.get('error') else ''))
        if r.get('key') and r.get('pykey') and r['key'] != r['pykey']:
            diff.append(f'{g[:16]}: the harness keys {r["key"][:16]}, replyseed.py {r["pykey"][:16]}')
    return diff


def run(expect_path, captures, view, build=None, cache=None, other_engine=False, rt=None, jobs=None, out=None):
    S = seed()
    expect = json.loads(Path(expect_path).read_text())
    out = Path(out).resolve() if out else None
    work = (out or Path(os.environ.get('TMPDIR', '/tmp')) / f'recorded-{os.getpid()}') / 'work'
    work.mkdir(parents=True, exist_ok=True)
    P = S['prepare'](work, view, None, rt, build, cache, other_engine)
    P['env']['HAO_REPLY_CACHE'] = '0'
    groups = groups_of(S, captures)
    results = S['replay_groups'](P, groups, work, jobs, quiet=True)
    diff = compare(expect, P['target'], groups, results)
    engine = S['engine_problems'](P, results)
    diff += [f'GPUCompiler 32023 loaded from {p}' for p in engine]
    counts = collections.Counter(r['outcome'] for r in results.values())
    if out:
        (out / 'outcomes.json').write_text(json.dumps(
            {g: {k: r[k] for k in ('outcome', 'rc', 'status', 'error', 'ms', 'key')} for g, r in sorted(results.items())},
            indent=1) + '\n')
    for line in diff:
        print(line)
    boot = [g for g, e in expect['requests'].items() if e.get(BOOT.lower())]
    boot_ok = sum(1 for g in boot if g in results and results[g]['outcome'] == 'ok')
    print(f'recorded: {P["target"]} (profile {P["desc"]["profile"][:16]}, replay host {P["host"]}): {len(results)} requests, '
          + ', '.join(f'{counts[o]} {o}' for o in OUTCOMES) + f'; {BOOT} {boot_ok}/{len(boot)} ok; '
          f'{len(diff)} difference(s)')
    return 1 if diff else 0


def record(expect_path, captures, outcomes_path, build, row=None, store=None):
    S = seed()
    groups = groups_of(S, captures)
    outcomes = json.loads(Path(outcomes_path).read_text())
    p = Path(expect_path)
    expect = json.loads(p.read_text()) if p.exists() else {'format': 1, 'requests': {}}
    if set(outcomes) != set(groups):
        raise SystemExit('the outcomes are not of this capture set')
    index = Path(captures[0]) / 'index.json'
    expect['capture_set'] = {'row': row or expect.get('capture_set', {}).get('row'),
                             'store': store or expect.get('capture_set', {}).get('store'),
                             'records': sum(len(g) for g in groups.values()), 'distinct': len(groups),
                             'index_sha256': hashlib.sha256(index.read_bytes()).hexdigest() if index.is_file() else None}
    for g, cs in groups.items():
        o = outcomes[g]
        if o['outcome'] not in EXPECTED:
            raise SystemExit(f'{g[:16]}: {build} gave {o["outcome"]} ({o.get("error")}): fix it before recording')
        e = expect['requests'].setdefault(g, {})
        e['type'] = cs[0]['type']
        e['bound'] = cs[0]['plugin'] != 0xffffffff
        e['request_sha256'] = hashlib.sha256(cs[0]['request']).hexdigest()
        e['captures'] = [Path(c['file']).name for c in cs]
        e[BOOT.lower()] = sum(1 for c in cs if c['process'] == BOOT)
        e.setdefault('outcome', {})[build] = o['outcome']
        if o['outcome'] == 'refused':
            e.setdefault('reason', {})[build] = o['error']
        elif 'reason' in e:
            e['reason'].pop(build, None)
            if not e['reason']:
                del e['reason']
    expect['requests'] = dict(sorted(expect['requests'].items()))
    p.parent.mkdir(parents=True, exist_ok=True)
    p.write_text(json.dumps(expect, indent=1, sort_keys=True) + '\n')
    return expect


def check(expect, captures=None):
    """Problems of an expectations dict (list of text); with CAPTURES, against that capture set too."""
    bad = []
    cs = expect.get('capture_set', {})
    reqs = expect.get('requests', {})
    if len(reqs) != cs.get('distinct'):
        bad.append(f'{len(reqs)} requests, the capture set has {cs.get("distinct")} distinct')
    if sum(len(e.get('captures', [])) for e in reqs.values()) != cs.get('records'):
        bad.append('the requests do not hold every record of the capture set once')
    names = [n for e in reqs.values() for n in e.get('captures', [])]
    if len(names) != len(set(names)):
        bad.append('a record is listed twice')
    builds = {b for e in reqs.values() for b in e.get('outcome', {})}
    for g, e in reqs.items():
        if len(g) != 64 or set(g) - set('0123456789abcdef'):
            bad.append(f'{g[:16]}: not a request id')
        if not isinstance(e.get('type'), int) or not e.get('captures'):
            bad.append(f'{g[:16]}: no type or no records')
        if set(e.get('outcome', {})) != builds:
            bad.append(f'{g[:16]}: outcomes for {sorted(e.get("outcome", {}))}, the suite has {sorted(builds)}')
        for b, o in e.get('outcome', {}).items():
            if o not in EXPECTED:
                bad.append(f'{g[:16]}: {b} expects {o}: an abort or a timeout is never an expected outcome')
            if o == 'refused' and not e.get('reason', {}).get(b):
                bad.append(f'{g[:16]}: {b} refused without a reason')
        if e.get(BOOT.lower(), 0) != sum(1 for n in e.get('captures', []) if f'{BOOT}-' in n):
            bad.append(f'{g[:16]}: {BOOT} count does not match its records')
    if captures:
        S = seed()
        groups = groups_of(S, captures)
        for g in sorted(set(groups) ^ set(reqs)):
            bad.append(f'{g[:16]}: ' + ('not in the suite' if g in groups else 'not in the capture set'))
        for g in set(groups) & set(reqs):
            if [Path(c['file']).name for c in groups[g]] != reqs[g]['captures']:
                bad.append(f'{g[:16]}: other records')
    return bad


def main(argv=None):
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = ap.add_subparsers(dest='cmd', required=True)
    r = sub.add_parser('run'); r.add_argument('expect'); r.add_argument('--captures', nargs='+', required=True)
    r.add_argument('--view', required=True); r.add_argument('--build'); r.add_argument('--cache')
    r.add_argument('--other-engine', action='store_true'); r.add_argument('--hostrt'); r.add_argument('--jobs', type=int)
    r.add_argument('--out')
    w = sub.add_parser('record'); w.add_argument('expect'); w.add_argument('--captures', nargs='+', required=True)
    w.add_argument('--outcomes', required=True); w.add_argument('--build', required=True)
    w.add_argument('--row'); w.add_argument('--store')
    c = sub.add_parser('check'); c.add_argument('expect'); c.add_argument('--captures', nargs='*')
    a = ap.parse_args(argv)
    if a.cmd == 'run':
        return run(a.expect, a.captures, a.view, a.build, a.cache, a.other_engine, a.hostrt, a.jobs, a.out)
    if a.cmd == 'record':
        e = record(a.expect, a.captures, a.outcomes, a.build, a.row, a.store)
        print(f'{a.expect}: {len(e["requests"])} requests, {a.build}: ' +
              ', '.join(f'{n} {o}' for o, n in collections.Counter(x['outcome'][a.build] for x in e['requests'].values()).items()))
        return 0
    bad = check(json.loads(Path(a.expect).read_text()), a.captures)
    print('\n'.join(bad) or f'{a.expect}: consistent')
    return 1 if bad else 0


if __name__ == '__main__':
    sys.exit(main())
