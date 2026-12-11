"""Prelinked kernel collections: the key, the store, the kit's copy, and darwin27-kernel's hook installing them."""
import hashlib
import json
import os
from pathlib import Path
import runpy
import shutil
import subprocess
import sys
import tempfile
import unittest

TOP = Path(__file__).resolve().parents[2]
P = runpy.run_path(str(TOP / 'pipeline' / 'prelinked_kc.py'))
FILES = P['FILES']


def sha(b):
    return hashlib.sha256(b).hexdigest()


class Store(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(); self.addCleanup(self.tmp.cleanup)
        self.d = Path(self.tmp.name)
        self.built = self.d / 'kc'; self.built.mkdir()
        for n in FILES:
            (self.built / n).write_bytes(n.encode())
        self.store = self.d / 'store'

    def share(self):
        s = self.d / 'share'
        for name in P['SOURCES']:
            f = s / 'assembly-source' / name
            f.parent.mkdir(parents=True, exist_ok=True)
            if name in ('hardware', 'tahoe-donors'):
                f.mkdir(exist_ok=True); (f / 'tool.py').write_text(name); (f / 'tests').mkdir(exist_ok=True)
                (f / 'tests' / 'test_x.py').write_text('not keyed')
            else:
                f.write_text(name)
        h = s / 'hooks' / '01-darwin27-kernel'; h.mkdir(parents=True, exist_ok=True)
        for name in P['HOOK_FILES']:
            (h / name).write_text(name)
        (h / 'inputs').mkdir(exist_ok=True); (h / 'inputs/darwin27_kernel').write_bytes(b'kernel')
        return s

    def lines(self, share):
        recipe = dict(inputs=dict(native='n', hardware='h'), oclp='fd83bda09', target='mbp92')
        return P['lines'](recipe, share, lambda item: 'row %s X' % item[4:], '01-darwin27-kernel')

    def test_key_follows_the_sources_not_their_tests(self):
        share = self.share(); lines = self.lines(share); key = P['key_of'](lines)
        self.assertIn('row darwin27_kernel X', lines); self.assertIn('row h X', lines)
        self.assertTrue(any(l.startswith('file kc-hook.sh ') for l in lines))
        (share / 'assembly-source/tahoe-donors/tests/test_x.py').write_text('changed')
        self.assertEqual(key, P['key_of'](self.lines(share)))
        (share / 'assembly-source/golden-pristine.sh').write_text('changed')
        self.assertNotEqual(key, P['key_of'](self.lines(share)))

    def test_store_then_stage_into_the_kit(self):
        share = self.share(); lines = self.lines(share); key = P['key_of'](lines)
        hook = share / 'hooks' / '01-darwin27-kernel'
        self.assertIsNone(P['stage'](self.store, key, lines, hook))          # nothing stored yet
        entry = P['store_entry'](self.store, key, lines, self.built, sha(b'kernel'), record='/r/run')
        self.assertEqual(entry['files']['SystemKernelExtensions.kc']['sha256'], sha(b'SystemKernelExtensions.kc'))
        data = P['stage'](self.store, key, lines, hook)
        self.assertEqual(data['key'], key); self.assertEqual(data['record'], '/r/run')
        self.assertEqual(data['kernel_sha256'], sha(b'kernel'))
        for n in FILES:
            self.assertEqual((hook / 'prelinked' / n).read_bytes(), n.encode())
        self.assertEqual(json.loads((hook / 'prelinked/prelinked.json').read_text())['files'], data['files'])

    def test_stage_refuses_other_lines_or_bytes(self):
        share = self.share(); lines = self.lines(share); key = P['key_of'](lines)
        P['store_entry'](self.store, key, lines, self.built, sha(b'other kernel'))
        hook = share / 'hooks' / '01-darwin27-kernel'
        with self.assertRaisesRegex(ValueError, 'linked around kernel'):
            P['stage'](self.store, key, lines, hook)
        P['store_entry'](self.store, key, lines, self.built, sha(b'kernel'))
        entry = json.loads((self.store / key / 'entry.json').read_text()); del entry['files']['SystemKernelExtensions.kc']
        (self.store / key / 'entry.json').write_text(json.dumps(entry))
        with self.assertRaisesRegex(ValueError, 'not exactly'):
            P['stage'](self.store, key, lines, hook)
        P['store_entry'](self.store, key, lines, self.built, sha(b'kernel'))
        with self.assertRaises(ValueError):
            P['stage'](self.store, key, lines + ['extra'], self.d / 'a')
        (self.store / key / 'BootKernelExtensions.kc').write_bytes(b'changed')
        b = self.d / 'b'; (b / 'inputs').mkdir(parents=True); (b / 'inputs/darwin27_kernel').write_bytes(b'kernel')
        with self.assertRaisesRegex(ValueError, 'does not match'):
            P['stage'](self.store, key, lines, b)

    def test_store_keeps_the_newest(self):
        for i in range(P['KEEP'] + 2):
            P['store_entry'](self.store, 'k%d' % i, ['l%d' % i], self.built, 'k')
            os.utime(self.store / ('k%d' % i) / 'entry.json', (1000 + i, 1000 + i))
        P['store_entry'](self.store, 'last', ['x'], self.built, 'k')
        self.assertEqual(P['KEEP'], len(list(self.store.glob('*/entry.json'))))
        self.assertTrue((self.store / 'last').is_dir())


if __name__ == '__main__':
    unittest.main()
