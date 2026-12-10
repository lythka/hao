#!/usr/bin/env python3.14
"""reference: what the Python recipe engine makes of one case, for the comparison with work/recipe (Go).

  reference.py CASE.json

CASE: {"top", "set", "target", "donor", "golden", "out", "system", "base_root", "packs", "builds", "expanded",
"store", "recovery"}. It writes pipeline/materialize.py's overlays into OUT (as golden-run calls it, or, with
"recovery", as tools/hao/src/recovery.py does: the recovery set filtered to the target's Recovery packs) and, beside it
in OUT.meta, plan.json (patches.py plan with its record and messages: without rows, with the rows and the detected
packs, and with an optional group left out), ledger.json and lint.json (pipeline/ledger.py) and overlay-plan.json (pipeline/overlays.py schedule, as golden-run calls it) or, for a
Recovery, split.json and the folder split (recovery.py split_efi on a copy of OUT).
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
    plans = {'plan': plan, 'record': record, 'said': said.getvalue().splitlines()}
    if not case.get('recovery'):
        # as golden-run plans a build: the rows decide the optional recipes, the detected packs the rest; and with the
        # optional group "caches" left out
        locks = [str(top / 'pipeline' / 'inputs' / d) for d in ('golden/' + case['golden'], case['donor'], 'common')]
        for key, skip in (('rows', ()), ('skip', ('caches', 'none'))):
            record, said = {}, io.StringIO()
            with contextlib.redirect_stderr(said):
                steps = patches['plan'](setfile, target, build, locks=locks, skip=skip, record=record,
                                        packs=patches['detect_packs'](target))
            plans[key] = {'plan': steps, 'record': record, 'said': said.getvalue().splitlines()}
    (meta / 'plan.json').write_text(json.dumps(plans, indent=1, sort_keys=True) + '\n')
    if not case.get('recovery') and not case.get('packs'):
        # as golden-run chooses them: the packs of the recipes the build runs, opt-in packs included
        packs = ','.join(sorted({json.loads((top / 'patches' / n / 'patch.json').read_text()).get('pack')
                                 for _, n, _ in plans['rows']['plan']} - {None}))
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
    if not case.get('recovery'):
        # the install plan, as golden-run makes it for a build from overlays (no pinned inventory, no --hook)
        overlays = runpy.run_path(str(top / 'pipeline' / 'overlays.py'))
        rows = [(stage, name) for stage, name, _ in plans['rows']['plan'] if stage != 'recovery']
        recipe = lambda name: json.loads((top / 'patches' / name / 'patch.json').read_text())
        script = lambda name: {'oclp-hook': 'src/kc-hook.sh', 'post': 'apply.sh'}.get(recipe(name).get('stage'))
        step = lambda name: bool(script(name)) and (top / 'patches' / name / script(name)).is_file()
        layered = lambda name: bool(recipe(name).get('files')) and all(f.get('layer') for f in recipe(name)['files'])
        links = overlays['firmlinks'](case.get('system'))
        try:
            plan = overlays['schedule'](
                rows, ledger, report, overlays['load_manifests'](str(out)), links=links,
                no_hook={n for _, n in rows if not step(n)},
                split={n for _, n in rows if step(n) and not (recipe(n).get('target_step') or {}).get('whole')},
                layered={n for _, n in rows if layered(n)})
            for s in plan['steps']:
                pre = recipe(s['name']).get('preconditions')
                if pre:
                    s['preconditions'] = [dict(x, volume=overlays['volume_of'](x['path'], s['stage'], links) or 'system')
                                          for x in pre]
        except overlays['PlanError'] as x:
            plan = {'refused': str(x)}
        (meta / 'overlay-plan.json').write_text(json.dumps(plan, indent=1) + '\n')
    else:
        # what recovery.py does with the overlays next: the EFI partition's files into an overlay of their own
        import shutil
        shutil.copytree(out, meta / 'split', symlinks=True, ignore=shutil.ignore_patterns('store'))
        sys.path.insert(0, str(top / 'tools' / 'hao' / 'src'))
        recovery = runpy.run_path(str(top / 'tools' / 'hao' / 'src' / 'recovery.py'))
        folders, esp, order = recovery['split_efi'](str(meta / 'split'))
        (meta / 'split.json').write_text(json.dumps({
            'overlays': [os.path.basename(f) for f in folders], 'esp': os.path.basename(esp) if esp else None,
            'order': order}, indent=1) + '\n')
    counts = {}
    for r in report:
        counts[r['outcome']] = counts.get(r['outcome'], 0) + 1
    print(json.dumps({'recipes': len(plan), 'paths': len(report), 'counts': counts}))
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
