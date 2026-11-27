"""edits/system-sb.json: 27.2's disk-space block after the libmalloc block, and nothing else; a system.sb that already
has the rule is left unchanged. python3.14 -I -B -m unittest discover -s patches/darwin27-sandbox-disk-space/tests

SANDBOX_SYSTEM_SB_WITHOUT=PATH (a system.sb without the rule, e.g. Tahoe 25G332's or 26A428's) and
SANDBOX_SYSTEM_SB_WITH=PATH (one with it, e.g. 26B131's) add the real files."""
import hashlib
import json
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

SPEC = S.load(PATCH / 'edits/system-sb.json')
# 26B123's system.sb is 26A428's plus exactly this block, after the libmalloc block
ANCHOR = (';;; libmalloc requirements\n'
          '(allow syscall-mig\n'
          '       (kernel-mig-routine mach_vm_reallocate\n'
          '                           vm_reallocate))\n')
RULE = ('\n'
        ';;; Disk space reporting ({,f}statfs(), getattrlist() ATTR_VOL_SPACE*)\n'
        '(allow system-info\n'
        '       (info-type "vfs.disk-space"))\n')
HEAD = '(version 1)\n\n(allow sysctl-read)\n\n'
TAIL = '\n;;; (system-graphics) - Allow access to graphics hardware.\n(define (system-graphics))\n'
HOST = Path('/System/Library/Sandbox/Profiles/system.sb')


def apply(text):
    out, record = engine.apply(SPEC, text.encode())
    return out.decode(), record


class Declaration(unittest.TestCase):
    def test_spec_is_the_27_2_block(self):
        self.assertEqual(S.validate(SPEC), [])
        args = SPEC['edits'][0]['args']
        self.assertEqual((args['after'], args['text'], args['unless_present']),
                         (ANCHOR, RULE, '(info-type "vfs.disk-space")'))

    def test_spec_and_kernel_fixes_sandbox_rule_agree(self):
        """src/disk_space_rule.py is src/kernel/fixes' `sandbox-rule` command: the same block as the spec."""
        rule = runpy.run_path(str(PATCH / 'src/disk_space_rule.py'))
        self.assertEqual((rule['ANCHOR'], rule['RULE']), (ANCHOR, RULE))
        for text in (HEAD + ANCHOR + TAIL, HEAD + ANCHOR + RULE + TAIL):
            self.assertEqual(rule['add_rule'](text), apply(text)[0])

    def test_installed_as_apples_file(self):
        f, = json.loads((PATCH / 'patch.json').read_text())['files']
        self.assertEqual((f['path'], f['edits']), (SPEC['path'], 'edits/system-sb.json'))
        self.assertEqual(f['install'], {'mode': '0644', 'owner': 'root:wheel', 'flags': ['restricted']})

    def test_inserts_after_the_libmalloc_block(self):
        out, _ = apply(HEAD + ANCHOR + TAIL)
        self.assertEqual(out, HEAD + ANCHOR + RULE + TAIL)
        self.assertIn('vm_reallocate))\n\n;;; Disk space reporting', out)
        self.assertIn('(info-type "vfs.disk-space"))\n\n;;; (system-graphics)', out)

    def test_a_file_with_the_rule_is_unchanged(self):
        text = HEAD + ANCHOR + RULE + TAIL
        out, record = apply(text)
        self.assertEqual(out, text)
        self.assertEqual(record['edits'][0].get('skipped'), 'already present in this file')

    def test_missing_or_repeated_anchor_is_refused(self):
        for text in (HEAD + TAIL, HEAD + ANCHOR + ANCHOR + TAIL):
            with self.assertRaises(Exception):
                apply(text)

    @unittest.skipUnless(os.environ.get('SANDBOX_SYSTEM_SB_WITHOUT'), 'set SANDBOX_SYSTEM_SB_WITHOUT')
    def test_real_file_without_the_rule_gains_only_the_rule(self):
        text = Path(os.environ['SANDBOX_SYSTEM_SB_WITHOUT']).read_text()
        out, record = apply(text)
        self.assertEqual(out.replace(RULE, '', 1), text)
        self.assertEqual(out.count('vfs.disk-space'), 1)
        if hashlib.sha256(text.encode()).hexdigest() in SPEC['expect']:
            self.assertEqual(record['expected'], 'match')

    @unittest.skipUnless(os.environ.get('SANDBOX_SYSTEM_SB_WITH'), 'set SANDBOX_SYSTEM_SB_WITH')
    def test_real_file_with_the_rule_is_unchanged(self):
        text = Path(os.environ['SANDBOX_SYSTEM_SB_WITH']).read_text()
        self.assertEqual(apply(text)[0], text)

    def test_host_27_2_system_sb_already_has_the_rule(self):
        if not HOST.exists() or '(info-type "vfs.disk-space")' not in HOST.read_text():
            self.skipTest('host system.sb without the 27.2 rule')
        text = HOST.read_text()
        self.assertIn(ANCHOR + RULE, text)
        self.assertEqual(apply(text)[0], text)


if __name__ == '__main__':
    unittest.main()
