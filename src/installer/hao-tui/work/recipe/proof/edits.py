#!/usr/bin/env python3.14
"""edits: the Python edit engine on one path's edit specs, for work/recipe's tests until work/patch applies them.

  edits.py JOB.json

JOB: {"top", "store", "specs": [edit spec file...], "input", "out", "entitlements"}. It applies the specs in order to the
file "input" (src/host-tools/edit-engine through its artifact store) and signs the result once as the last spec that signs
says, exactly as pipeline/materialize.py's compose() does, and writes it to "out". "entitlements" is the file a signature
takes its entitlements from, read by the caller. A refusal (expected bytes that differ, a signature that cannot be made)
prints its reason and exits 3.
"""
import json
from pathlib import Path
import runpy
import sys


class Given:
    def __init__(self, path):
        self.path = path

    def entitlements_source(self, src):
        return Path(self.path).read_bytes()


def main(argv):
    job = json.loads(Path(argv[1]).read_text())
    mat = runpy.run_path(str(Path(job['top']) / 'pipeline' / 'materialize.py'))
    engine, spec_mod, store_mod = mat['ENGINE'], mat['SPEC'], mat['STORE']
    store = store_mod.Store(job['store'])
    data = Path(job['input']).read_bytes()
    original, signing = data, None
    try:
        for file in job['specs']:
            spec = spec_mod.load(file)
            data, _ = engine.apply_stored(spec, data, store, repo=job['top'])
            signing = spec.get('sign') or signing
        if signing:
            data = mat['sign'](data, signing, original, Given(job['entitlements']) if job.get('entitlements') else None)
    except (mat['Unresolved'], engine.EditError) as x:
        print(str(x), file=sys.stderr)
        return 3
    Path(job['out']).write_bytes(data)
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
