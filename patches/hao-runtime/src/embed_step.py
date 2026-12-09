"""embed_step.py SYSTEM PAYLOAD: the hao runtime's target step, after the overlays installed the payload's files.

The payload's own hao-install.py (PAYLOAD/hao-install.py, from the pinned row) does its install in steps 0-6
(install_staged); this runs the same steps through its own functions, in its order, with two differences, both
because the overlays now install those files (patches/hao-runtime*/patch.json "files"):
  1. install_root is not run: every root/ file of the payload must already be at SYSTEM with the payload's bytes
     (the overlays installed it; a file that is not is an error, as a failed install was). install.json's
     "installed_files" counts them, as install_root's count did.
  3. replace_files runs without writing: usr/lib/dyld is the replace/ file's declared overlay (installed at its last
     writer's turn, golden-gate-dyld-internal's when the set has it); "replaced" records it as before.
Steps 0, 2 (embed the x86_64 stub slice into every program of the embed manifest found here with the recorded
source hash), 4 (the AOT cache folders), 5 (no unbound stub anywhere) and 6 (install.json) are hao-install.py's,
unchanged. Exit 1 on any error, as hao-install.py.
"""
import hashlib
import importlib.util
import json
from pathlib import Path
import subprocess
import os
import sys


def load(payload):
    spec = importlib.util.spec_from_file_location('hao_install', os.path.join(payload, 'hao-install.py'))
    module = importlib.util.module_from_spec(spec)
    sys.dont_write_bytecode = True
    spec.loader.exec_module(module)
    return module


def installed_root(H, system, staged):
    """(count, errors): every staged root/ file is at SYSTEM with its bytes (read through no link)."""
    n, errors = 0, []
    for rel in sorted(r for r in staged if r.startswith('root/')):
        name = rel[len('root/'):]
        try:
            have = hashlib.sha256(H.read_nofollow(H.inside(system, name))).hexdigest()
        except (OSError, H.Unsafe) as x:
            errors.append('%s (not installed from the overlays: %s)' % (name, x))
            continue
        if have != hashlib.sha256(staged.read(rel)).hexdigest():
            errors.append('%s (not the payload\'s file: the overlays install it)' % name)
        else:
            n += 1
    return n, errors


def run(system, payload):
    H = load(payload)
    admitted = H.payload_inventory(payload)
    staged = H.Staging()
    try:
        manifest, replace, record_path = H.load_payload(system, payload, admitted, staged)
        tool = None
        if os.environ.get('HAO_ASSEMBLE_STEP_TOOL'):
            sys.path.insert(0, str(Path(__file__).resolve().parent))
            from assembler_step import assembler_step_tool
            tool = assembler_step_tool()
        if tool:
            receipt = json.loads(subprocess.check_output([tool, 'recipe-step', 'runtime-files', system, payload]))
            expected = {r[len('root/'):]: admitted[r][0] for r in staged if r.startswith('root/')}
            if receipt != expected:
                raise ValueError('installed runtime file receipt differs from staged payload')
            installed, errors = len(receipt), []
        else:
            installed, errors = installed_root(H, system, staged)
        targets = []
        emb = H.embed_programs(system, manifest, staged, targets, errors)
        done, native, missing, bound, restubbed, kept_stubs = (emb[k] for k in (
            'done', 'native', 'missing', 'bound', 'restubbed', 'kept_stubs'))
        replaced = H.replace_files(system, replace, staged, targets, errors, write=False)
        aot_dirs = H.ensure_aot_dirs(system, errors, {os.path.basename(r) for r in staged
                                                      if os.path.dirname(r) == 'root/' + H.AOT_DIRS[0]})
        aot_caches = H.check_aot_caches(system, errors)
        reported = {x.split(' (')[0] for x in errors}
        cli = admitted.get('root/usr/libexec/hao', ('',))[0]
        legacy = H.legacy_stubs(system, lambda rel, d: rel == 'usr/libexec/hao' and
                                hashlib.sha256(d).hexdigest() == cli)
        errors += ['%s (%s)' % (p, why) for p, why in legacy if p not in reported]
        required = manifest.get('required', H.LEGACY_REQUIRED)
        errors += [r + ' (required, not embedded)' for r in required if r not in done]
        record = H.install_record(installed, emb, required, legacy, replaced, aot_dirs, aot_caches, errors, manifest)
        record['payload'] = H.payload_identity(payload)
        H.close_all(targets)
        H.write_record(system, record_path, record)
    finally:
        staged.close()
    print('hao: %d runtime files from the overlays; embedded %d executables; %d bind their bundle\'s Info.plist; '
          'kept %d native; %d restubbed; %d kept hao stubs of another build; %d unbound hao stubs; %d missing; '
          'replaced %s; AOT dirs %s; AOT caches %d; %d errors' % (
              installed, len(done), sum(p in done for p in bound), len(native), len(restubbed), len(kept_stubs),
              len(legacy), len(missing), replaced, aot_dirs, aot_caches['caches'], len(errors)), flush=True)
    for x in errors[:20]:
        print('hao: error:', x, flush=True)
    return 1 if errors else 0


if __name__ == '__main__':
    if len(sys.argv) != 3:
        sys.exit(__doc__)
    sys.exit(run(os.path.realpath(sys.argv[1]), os.path.realpath(sys.argv[2])))
