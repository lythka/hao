"""pipeline/stages/rec-files.py and recovery.sh's install_files: the recovery recipes' declared files become the
lines recovery.sh installs (no recipe runs a script), and install_files does what the recipes' apply.sh did, on
fixture folders (install's -o/-g shimmed: no root)."""
import json
import os
from pathlib import Path
import runpy
import shutil
import subprocess
import tempfile
import unittest

TOP = Path(__file__).resolve().parents[2]
R = runpy.run_path(str(TOP / 'pipeline/stages/rec-files.py'))
SHIM = '#!/bin/sh\nn=\nfor a do shift; case $n$a in -o|-g) n=1;; 1*) n=;; *) set -- "$@" "$a";; esac; done\n' \
       'exec /usr/bin/install "$@"\n'


def recovery_recipes():
    for pj in sorted((TOP / 'patches').glob('*/patch.json')):
        p = json.loads(pj.read_text())
        if p.get('stage') == 'recovery':
            yield pj.parent.name, p


class RecFiles(unittest.TestCase):
    def test_every_recovery_recipe_is_its_files(self):
        names = []
        for name, p in recovery_recipes():
            names.append(name)
            self.assertNotIn('target_step', p, name)
            self.assertFalse((TOP / 'patches' / name / 'apply.sh').exists(), name)
            rows = R['entries'](p)
            # EFI files (the Recovery's kexts, which OpenCore adds) are not BaseSystem files
            self.assertEqual(len(rows), len([f for f in p['files'] if 'edits' not in f
                                             and not f['path'].startswith('EFI/')]), name)
            for action, dest, src, mode in rows:
                if action in ('install', 'contents') and src.startswith('src/'):
                    self.assertTrue((TOP / 'patches' / name / src).is_file(), (name, src))
        self.assertIn('rec-language-list', names)
        lc = R['entries'](dict(recovery_recipes())['rec-language-list'])
        self.assertEqual(lc[0][0], 'move')          # Apple's binary moves first, then lcwrap takes its name

    def test_install_files_does_what_the_scripts_did(self):
        script = (TOP / 'pipeline/stages/recovery.sh').read_text()
        start = script.index('install_files() {')
        body = script[start:script.index('\n}\n', start) + 3]
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            shims = d / 'shims'; shims.mkdir(); (shims / 'install').write_text(SHIM); (shims / 'install').chmod(0o755)
            bs, sys_, rec = d / 'bs', d / 'sys', d / 'rec'
            mac = 'System/Library/CoreServices/Language Chooser.app/Contents/MacOS'
            (bs / mac).mkdir(parents=True); (bs / mac / 'Language Chooser').write_bytes(b'apple')
            (bs / 'System/Library/Extensions/Old.kext/Contents').mkdir(parents=True)
            (bs / 'System/Library/Extensions/Old.kext/Contents/stale').write_bytes(b'x')
            (bs / 'Install.app').mkdir(); (bs / 'Install.app/IA').write_bytes(b'apple ia'); (bs / 'Install.app/IA').chmod(0o711)
            (sys_ / 'System/Library/Extensions/Old.kext/Contents').mkdir(parents=True)
            (sys_ / 'System/Library/Extensions/Old.kext/Contents/Info.plist').write_bytes(b'patched')
            (rec / 'build').mkdir(parents=True); (rec / 'src').mkdir()
            (rec / 'build/lcwrap').write_bytes(b'wrap'); (rec / 'build/ia').write_bytes(b'ours')
            (rec / 'src/local.x.plist').write_bytes(b'<plist/>')
            (rec / 'files.txt').write_text('\n'.join([
                'move|%s/Language Chooser.real|%s/Language Chooser|' % (mac, mac),
                'system|System/Library/Extensions/Old.kext||',
                'install|%s/Language Chooser|build/lcwrap|0755' % mac,
                'install|usr/local/ssdtools/local.x.plist|src/local.x.plist|0644',
                'contents|Install.app/IA|build/ia|']) + '\n')
            r = subprocess.run(['/bin/sh', '-c', 'set -eu\nBS=%s; SYS=%s\n%s\ninstall_files %s' % (bs, sys_, body, rec)],
                               capture_output=True, text=True, env=dict(os.environ, PATH='%s:/usr/bin:/bin:/usr/sbin:/sbin' % shims))
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertEqual((bs / mac / 'Language Chooser.real').read_bytes(), b'apple')
            self.assertEqual((bs / mac / 'Language Chooser').read_bytes(), b'wrap')
            self.assertEqual(os.stat(bs / mac / 'Language Chooser').st_mode & 0o7777, 0o755)
            self.assertFalse((bs / 'System/Library/Extensions/Old.kext/Contents/stale').exists())
            self.assertEqual((bs / 'System/Library/Extensions/Old.kext/Contents/Info.plist').read_bytes(), b'patched')
            self.assertEqual(os.stat(bs / 'usr/local/ssdtools').st_mode & 0o7777, 0o755)
            self.assertEqual(os.stat(bs / 'usr/local/ssdtools/local.x.plist').st_mode & 0o7777, 0o644)
            self.assertEqual((bs / 'Install.app/IA').read_bytes(), b'ours')
            self.assertEqual(os.stat(bs / 'Install.app/IA').st_mode & 0o7777, 0o711)   # its mode kept
            # a replacement over a missing file, and a missing System folder, stop
            (rec / 'files.txt').write_text('contents|Install.app/Missing|build/ia|\n')
            r = subprocess.run(['/bin/sh', '-c', 'set -eu\nBS=%s; SYS=%s\n%s\ninstall_files %s' % (bs, sys_, body, rec)],
                               capture_output=True, text=True, env=dict(os.environ, PATH='%s:/usr/bin:/bin' % shims))
            self.assertNotEqual(r.returncode, 0)
            self.assertIn('no Install.app/Missing to replace', r.stdout)


if __name__ == '__main__':
    unittest.main()
