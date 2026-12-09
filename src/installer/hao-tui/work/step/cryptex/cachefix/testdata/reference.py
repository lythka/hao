"""The recipe's own repairs of the x86_64 family in DIR, as cryptex.py build_os_image makes them. Writes OUT.json:
each planner's plan, the record, the files re-signed, the Swift check and the sha256 of every file afterwards.
  reference.py HOOK DIR ARM64E_DIR OUT.json"""
import hashlib, json, os, sys, time
from pathlib import Path
hook, directory, reference, out = sys.argv[1], Path(sys.argv[2]), Path(sys.argv[3]), sys.argv[4]
sys.path.insert(0, hook)
import cryptex, swift_refs, prespecialization
from cryptex import (plan_cache_family, endpoint_plan, routine_plan, model_gates_plan, matrix_plan, audio_plan,
                     codeid_plan, apply_edits, resign_file)
t = time.time()
plans, record = {}, {}
def keep(name, plan):
    plans[name] = {Path(p).name: [[o, b.hex(), a.hex(), r] for o, b, a, r in c] for p, c in plan.items()}
    print(name, round(time.time() - t, 1), flush=True)
    return plan
merged = {}
for name, plan in (('trackpad', lambda: plan_cache_family(directory)), ('endpoint', lambda: endpoint_plan(directory)),
                   ('routine', lambda: routine_plan(directory)), ('matrix', lambda: matrix_plan(directory)),
                   ('audio', lambda: audio_plan(directory)), ('gates', lambda: model_gates_plan(directory)),
                   ('swift', lambda: swift_refs.plan_cache_family(directory, reference))):
    for path, changes in keep(name, plan()).items():
        merged.setdefault(Path(path), []).extend(changes)
carrier, record['code_identity_carrier'] = codeid_plan(directory, Path(hook)/'inputs/codeid_carrier')
for path, changes in keep('carrier', carrier).items():
    merged.setdefault(Path(path), []).extend(changes)
for path, changes in keep('prespecialization', prespecialization.plan_cache_family(directory)).items():
    merged.setdefault(Path(path), []).extend(changes)
resigned = []
for cache in sorted(directory.glob('dyld_shared_cache_x86_64*')):
    if cache.suffix in ('.map', '.atlas') or cache.is_symlink():
        continue
    if cache in merged:
        apply_edits(cache, merged[cache])
    if resign_file(cache, force=cache in merged):
        resigned.append(cache.name)
print('resigned', round(time.time() - t, 1), flush=True)
images, totals, issues = swift_refs.verify(directory, 'x86_64')
print('verified', round(time.time() - t, 1), flush=True)
def sha(p):
    with open(p, 'rb') as s:
        return hashlib.file_digest(s, 'sha256').hexdigest()
json.dump(dict(plans=plans, record=record, resigned=resigned, swift=dict(images=images, **totals, bad=len(issues)),
               issues=issues[:20], image_paths=prespecialization.image_paths(directory),
               files={p.name: sha(p) for p in sorted(directory.glob('dyld_shared_cache_x86_64*'))}), open(out, 'w'), indent=1)
