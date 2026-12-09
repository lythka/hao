#!/usr/bin/env python3.14
"""reference: what pipeline/stages/golden-overlays.py does with one plan, for the comparison with work/overlay (Go).

  reference.py CASE.json

CASE: {"top", "plan", "files", "roots": {"system", "data", "esp"}, "records", "recipes", "overlays", "fake", "calls"}.
It installs each recipe of "recipes" (default: every step of the plan in "overlay" mode, in the plan's order) into
"roots" as golden-overlays.py's main does, and writes RECORDS/NAME.json as --record does. With "overlays" it first
links the staged files into "files" with pipeline/overlays.py stage_files, as golden-run does. With "fake" the
installer is told it is root, and every chown and chflags it would make is written to "calls" instead of made:
[op, volume, path, numbers...]. A refusal ends it: it writes RECORDS/NAME.refused with the message and exits 3.
"""
import json
import os
from pathlib import Path
import runpy
import sys


def main(argv):
    case = json.loads(Path(argv[1]).read_text())
    top = Path(case['top'])
    plan = json.loads(Path(case['plan']).read_text())
    if case.get('overlays') and not Path(case['files']).exists():
        runpy.run_path(str(top / 'pipeline' / 'overlays.py'))['stage_files'](plan, case['overlays'], case['files'])
    G = runpy.run_path(str(top / 'pipeline' / 'stages' / 'golden-overlays.py'))
    livepatch = G['load_livepatch'](top / 'tools' / 'hao' / 'src' / 'livepatch.py')
    roots = {k: v for k, v in case['roots'].items() if v}
    records = Path(case['records'])
    records.mkdir(parents=True, exist_ok=True)
    calls = []

    def where(p):
        p = os.path.abspath(p)
        for volume, root in roots.items():
            root = os.path.abspath(root)
            if p == root or p.startswith(root + os.sep):
                return [volume, os.path.relpath(p, root)]
        return [None, p]

    attributes = None
    if case.get('fake'):
        attributes = livepatch.Attributes(roots.get('data') or roots['system'], privileged=True,
                                          chown=lambda p, u, g: calls.append(['chown'] + where(p) + [u, g]),
                                          chflags=lambda p, bits: calls.append(['chflags'] + where(p) + [bits]))
    recipes = case.get('recipes')
    if recipes is None:
        recipes = [s['name'] for s in plan['steps'] if s.get('mode') == 'overlay']
    status = 0
    for name in recipes:
        try:
            record = G['install'](plan, case['files'], name, roots, livepatch, attributes)
        except Exception as x:
            (records / (name + '.refused')).write_text('%s: %s\n' % (type(x).__name__, x))
            status = 3
            break
        (records / (name + '.json')).write_text(json.dumps(record, indent=1) + '\n')
    if case.get('calls'):
        Path(case['calls']).write_text(json.dumps(calls) + '\n')
    return status


if __name__ == '__main__':
    sys.exit(main(sys.argv))
