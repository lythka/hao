"""edits/dyld.json is the recipe's one edit: internalInstall()'s csr_check call becomes `xor eax,eax; nop dword [rax]`,
the bytes hao patch and hao-opencore look for. With HAO_DYLD=PATH (or the hao_runtime row) the engine edits a real dyld
at one site, and refuses the file it made."""
import os
from pathlib import Path
import runpy
import sys
import unittest

PATCH = Path(__file__).resolve().parents[1]
TOP = PATCH.parents[1]
sys.path.insert(0, str(TOP / 'src/host-tools/edit-engine/src'))
import engine   # noqa: E402
import spec as S   # noqa: E402

SPEC = S.load(PATCH / 'changes/dyld.json')
LP = runpy.run_path(str(TOP / 'tools/hao/src/livepatch.py'))
NEW = bytes.fromhex('31c00f1f00')   # xor eax,eax; nop dword [rax], over `call _csr_check`


def real_dyld():
    if os.environ.get('HAO_DYLD'):
        return Path(os.environ['HAO_DYLD'])
    try:
        p = Path(runpy.run_path(str(TOP / 'pipeline/lock.py'))['path'](str(TOP / 'pipeline/inputs/golden/26B131'),
                                                                        'hao_runtime')) / 'replace/dyld'
        return p if p.is_file() else None
    except (Exception, SystemExit):
        return None


class Spec(unittest.TestCase):
    def test_spec(self):
        self.assertEqual(S.validate(SPEC), [])
        e = SPEC['edits'][0]
        self.assertEqual(bytes.fromhex(e['replace']), LP['DYLD_INTERNAL_EDITED'])   # what hao patch and hao-opencore read
        self.assertEqual(bytes.fromhex(e['replace'])[9:14], NEW)
        self.assertEqual(bytes.fromhex(e['find'])[9], 0xe8)   # call rel32, the rel32 masked
        self.assertEqual(bytes.fromhex(e['mask'])[10:14], bytes(4))

    @unittest.skipUnless(real_dyld(), 'set HAO_DYLD, or have the hao_runtime row resolve')
    def test_one_call_edited_on_the_real_dyld(self):
        data = real_dyld().read_bytes()
        nosign = dict(SPEC)
        nosign.pop('sign')
        out, record = engine.apply(nosign, data, repo=str(TOP))
        self.assertEqual(len(out), len(data))
        self.assertEqual(out.count(LP['DYLD_INTERNAL_EDITED']), 1)
        at = out.index(LP['DYLD_INTERNAL_EDITED']) + 9
        self.assertEqual(out[at:at + 5], NEW)
        self.assertEqual(data[at], 0xe8)
        self.assertEqual(out[:at] + out[at + 5:], data[:at] + data[at + 5:])
        with self.assertRaisesRegex(Exception, 'already there'):
            engine.apply(nosign, out, repo=str(TOP))   # already edited: the call is gone, nothing matches


if __name__ == '__main__':
    unittest.main()
