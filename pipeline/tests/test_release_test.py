"""pipeline/release-test: the README's command against a staged release served on this Mac, and the one check after
publishing (the published SHA256SUMS is the staged one)."""
import argparse
import hashlib
import json
from pathlib import Path
import re
import runpy
import tempfile
import unittest
import urllib.error
import urllib.request

TOP = Path(__file__).resolve().parents[2]
T = runpy.run_path(str(TOP / 'pipeline' / 'release-test'))


def staged(folder):
    stage = Path(folder) / 'release'
    stage.mkdir()
    (stage / 'hao').write_text('#!/bin/sh\n')
    (stage / 'hao-v0.0.1-beta.9.tar').write_bytes(b'bundle')
    (stage / 'release.json').write_text(json.dumps({'version': 'v0.0.1-beta.9', 'bundle': {
        'file': 'hao-v0.0.1-beta.9.tar'}}))
    (stage / 'SHA256SUMS').write_text('sums\n')
    (stage / 'private.txt').write_text('not a release file')
    return stage


class Local(unittest.TestCase):
    def test_the_readme_command_against_the_staged_release(self):
        with tempfile.TemporaryDirectory() as d:
            stage = staged(d)
            image = Path(d) / 'stick.img'
            seen = {}

            def run(cmd, cwd):
                self.assertEqual(cmd[:3], ['/usr/bin/script', '-q', str(Path(d).resolve() / 'user/terminal.log')])
                command = cmd[-1]
                base = re.match(r'curl -fsSL (http://127\.0\.0\.1:\d+)/hao \| HAO_RELEASE_BASE=\1 sh -s -- ', command)
                self.assertTrue(base, command)
                self.assertIn('create-installer --model MacBookPro9,2 --image %s --cache ' % image.resolve(), command)
                for name in ('hao', 'release.json', 'SHA256SUMS', 'hao-v0.0.1-beta.9.tar'):
                    seen[name] = urllib.request.urlopen(base.group(1) + '/' + name).read()
                for other in ('private.txt', '', '../release/hao'):
                    with self.assertRaises(urllib.error.HTTPError):
                        urllib.request.urlopen(base.group(1) + '/' + other)
                image.write_bytes(b'stick')
                return argparse.Namespace(returncode=0)
            a = argparse.Namespace(stage=str(stage), image=str(image), work=None, cache=str(Path(d) / 'cache'),
                                   model='MacBookPro9,2', port=0)
            self.assertEqual(T['local'](a, run=run), 0)
            self.assertEqual(seen['hao-v0.0.1-beta.9.tar'], b'bundle')
            rec = json.loads((Path(d) / 'user/release-test.json').read_text())
            self.assertEqual((rec['rc'], rec['version']), (0, 'v0.0.1-beta.9'))
            self.assertEqual(rec['image']['sha256'], hashlib.sha256(b'stick').hexdigest())
            self.assertEqual(rec['served'], ['hao', 'release.json', 'SHA256SUMS', 'hao-v0.0.1-beta.9.tar'])
            self.assertEqual(rec['sha256sums_sha256'], hashlib.sha256(b'sums\n').hexdigest())
            self.assertTrue((Path(d) / 'stick.img.sha256').read_text().startswith(rec['image']['sha256']))


    def test_own_opencore_runs_the_composed_path_without_a_model(self):
        with tempfile.TemporaryDirectory() as d:
            stage = staged(d)
            image = Path(d) / 'stick.img'
            efi = Path(d) / 'EFI'
            commands = []

            def run(cmd, cwd):
                commands.append(cmd[-1])
                return argparse.Namespace(returncode=1)
            a = argparse.Namespace(stage=str(stage), image=str(image), work=None, cache=None, model=None,
                                   opencore=str(efi), port=0)
            self.assertEqual(T['local'](a, run=run), 1)
            self.assertIn('create-installer --opencore %s --unproven --image %s' % (efi.resolve(), image.resolve()),
                          commands[0])
            self.assertNotIn('--model', commands[0])
            a = argparse.Namespace(stage=str(stage), image=str(image), work=str(Path(d) / 'w2'), cache=None,
                                   model='MacBookPro9,2', opencore=str(efi), port=0)
            with self.assertRaises(SystemExit):
                T['local'](a, run=run)


class Published(unittest.TestCase):
    def check(self, answer):
        with tempfile.TemporaryDirectory() as d:
            stage = staged(d)
            asked = []

            def opener(url):
                asked.append(url)
                if isinstance(answer, Exception):
                    raise answer
                return answer
            rc = T['published'](argparse.Namespace(version='v0.0.1-beta.9', stage=str(stage)), opener=opener)
            self.assertEqual(asked, ['https://github.com/lythka/hao-patcher/releases/download/v0.0.1-beta.9/SHA256SUMS'])
            return rc

    def test_the_published_sums_are_the_staged_ones(self):
        self.assertEqual(self.check(b'sums\n'), 0)
        self.assertEqual(self.check(b'sums \n'), 1)
        self.assertEqual(self.check(OSError('no network')), 2)


if __name__ == '__main__':
    unittest.main()
