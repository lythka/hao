"""Make the Python staging records for comparison with TestRealKitRecords."""
import json
from pathlib import Path
import runpy
import sys

top, assembly, share, dest = map(Path, sys.argv[1:])
gold = runpy.run_path(str(top / 'pipeline/golden-run'))
patches = runpy.run_path(str(top / 'pipeline/patches.py'))
kit = runpy.run_path(str(top / 'pipeline/kit.py'))
a = json.loads(assembly.read_bytes())
target = top / 'pipeline/targets' / (a['target'] + '.json')
skip = a.get('skip_optional', [])
optional = {'ran': {}, 'skipped': {}}
plan = patches['plan'](patches['set_path'](a['patch_set']), target, a['golden_build']+'/'+a['donor_build'],
                       skip=skip, record=optional)
patches_text = ''.join(' '.join([stage, name] + inputs) + '\n'
                       for stage, name, inputs in plan if stage != 'recovery')
assert patches_text == (share/'patches.txt').read_text()
assert dict(optional, skip_optional=skip) == json.loads((share/'optional.json').read_bytes())
assert gold['declared_files'](share) == json.loads((share/'declared.json').read_bytes())
local = '/Volumes/builder-work/job'
config = gold['guest_config'](a, share, local, overlays=True)
template = kit['template'](config, assembly.stem, gold['GUEST'], local)
assert template == json.loads((share/'kit.json').read_bytes())
dest.mkdir()
(dest/'kit.json').write_text(json.dumps(template))
