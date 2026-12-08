#!/usr/bin/env python3.14
"""reference: what the Python recipe engine makes of one case, for the comparison with work/recipe (Go).

  reference.py CASE.json

CASE: {"top", "set", "target", "donor", "golden", "out", "system", "base_root", "packs", "builds", "expanded",
"store", "recovery"}. It writes pipeline/materialize.py's overlays into OUT (as golden-run calls it, or, with
"recovery", as tools/hao/src/recovery.py does: the recovery set filtered to the target's Recovery packs) and, beside it
in OUT.meta, plan.json (patches.py plan with its record and messages), ledger.json and lint.json (pipeline/ledger.py).
"builds" is a folder: BUILDS/NAME/build is recipe NAME's make.sh output, made here once when it is not there, so both
engines read the same one.
"""
import contextlib
import io
import json
import os
from pathlib import Path
import runpy
import subprocess
import sys


def main(argv):
    case = json.loads(Path(argv[1]).read_text())
    top = Path(case['top'])
    out, meta = Path(case['out']), Path(case['out'] + '.meta')
    meta.mkdir(parents=True)
    patches = runpy.run_path(str(top / 'pipeline' / 'patches.py'))
    target = str(top / 'pipeline' / 'targets' / (case['target'] + '.json'))
    packs = case.get('packs') or 'auto'
    if case.get('recovery'):
        chosen = []
        board = json.loads(Path(target).read_text()).get('board_id')
        for name in 'recovery,recovery-mbp92'.split(','):
            d = json.loads((top / 'packs' / (name + '.json')).read_text()).get('detect', {})
            if d.get('any_intel') or board in d.get('board_ids', []):
                chosen.append(name)
        packs = ','.join(chosen)
        keep = [n for n in patches['names'](str(top / 'pipeline' / 'sets' / 'recovery.txt'))
                if json.loads((top / 'patches' / n / 'patch.json').read_text()).get('pack') in chosen]
        setfile = str(meta / 'recovery-set.txt')
        Path(setfile).write_text(''.join(n + '\n' for n in keep))
    else:
        setfile = patches['set_path'](case['set'], str(top))
    build = '%s/%s' % (case['golden'], case['donor']) if case.get('golden') else case['donor']
    record, said = {}, io.StringIO()
    with contextlib.redirect_stderr(said):
        plan = patches['plan'](setfile, target, build, locks=None, record=record)
    (meta / 'plan.json').write_text(json.dumps({'plan': plan, 'record': record, 'said': said.getvalue().splitlines()},
                                               indent=1, sort_keys=True) + '\n')
    builds = {}
    for _, name, _ in plan:
        script = top / 'patches' / name / 'make.sh'
        dest = Path(case['builds']) / name / 'build'
        if script.is_file():
            if not dest.is_dir():
                dest.parent.mkdir(parents=True, exist_ok=True)
                subprocess.run(['sh', str(script), str(dest)], check=True, stdout=subprocess.DEVNULL)
            builds[name] = dest
    materialize = runpy.run_path(str(top / 'pipeline' / 'materialize.py'))
    with contextlib.redirect_stderr(io.StringIO()):
        report, ledger = materialize['run'](setfile, target, case['donor'], str(out), case.get('store'),
                                            case.get('system'), packs=packs, golden=case.get('golden'), builds=builds,
                                            base_root=case.get('base_root'), expanded=case.get('expanded'))
    (meta / 'ledger.json').write_text(json.dumps(ledger, indent=1, sort_keys=True) + '\n')
    led = runpy.run_path(str(top / 'pipeline' / 'ledger.py'))
    (meta / 'lint.json').write_text(json.dumps(led['lint'](ledger, led['expected_chains']()), indent=1) + '\n')
    counts = {}
    for r in report:
        counts[r['outcome']] = counts.get(r['outcome'], 0) + 1
    print(json.dumps({'recipes': len(plan), 'paths': len(report), 'counts': counts}))
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
