"""golden-gate-mobile-assets: its declaration unpacks mobile-assets.tar as `tar -xp --numeric-owner` did, then adds
the restricted flag as `chflags -R restricted` did; the pinned row (when the store has it) is what the removed
apply.sh checked: its SHA256SUMS hold, its INFO names 26B131, and every member is under System/Library/AssetsV2.
python3.14 -I -B -m unittest discover -s patches/golden-gate-mobile-assets/tests"""
import hashlib
import io
import json
from pathlib import Path
import runpy
import subprocess
import tarfile
import tempfile
import unittest

PATCH = Path(__file__).resolve().parents[1]
TOP = PATCH.parents[1]
PJ = json.loads((PATCH / 'patch.json').read_text())
M = runpy.run_path(str(TOP / 'pipeline' / 'materialize.py'))


def row_folder():
    """The store's mobile_assets folder, or None (fixtures only on a checkout without the store)."""
    r = subprocess.run(['python3.14', '-I', str(TOP / 'pipeline/lock.py'), 'path',
                        str(TOP / 'pipeline/inputs/golden/26B131'), 'mobile_assets'], capture_output=True, text=True)
    p = Path(r.stdout.strip()) if r.returncode == 0 else None
    return p if p and (p / 'mobile-assets.tar').is_file() else None


class Recipe(unittest.TestCase):
    def test_no_script(self):
        self.assertFalse((PATCH / 'apply.sh').exists())
        self.assertNotIn('target_step', PJ)

    def test_the_declaration_unpacks_as_tar_and_chflags_did(self):
        f, = PJ['files']
        self.assertEqual((f['path'], f['origin']['row'], f['source'], f['unpack'], f['install']),
                         ('System/Library/AssetsV2', 'mobile_assets', 'mobile-assets.tar!System/Library/AssetsV2', True,
                          {'flags': ['restricted']}))
        with tempfile.TemporaryDirectory() as d:
            with tarfile.open(Path(d, 'mobile-assets.tar'), 'w', format=tarfile.PAX_FORMAT) as t:
                for name, kind, pax, link in (
                        ('System/Library/AssetsV2', tarfile.DIRTYPE,
                         {'LIBARCHIVE.xattr.com.apple.rootless': 'TW9iaWxlQXNzZXQ'}, ''),
                        ('System/Library/AssetsV2/locks', tarfile.DIRTYPE, {}, ''),
                        ('System/Library/AssetsV2/locks/x', tarfile.REGTYPE, {'SCHILY.fflags': 'compressed'}, ''),
                        ('System/Library/AssetsV2/locks/latest', tarfile.SYMTYPE, {},
                         '/System/Library/AssetsV2/locks/x')):
                    info = tarfile.TarInfo(name); info.type = kind; info.pax_headers = pax; info.linkname = link
                    info.uid, info.mode, info.mtime = 242, 0o755, 1795051650
                    info.size = 1 if kind == tarfile.REGTYPE else 0
                    t.addfile(info, io.BytesIO(b'x') if kind == tarfile.REGTYPE else None)
            files, meta, dirs, links = M['Sources']({'mobile_assets': d}).archive_tree(
                'mobile_assets', f['path'], f['source'], f.get('install'))
        self.assertEqual(dirs['System/Library/AssetsV2']['flags'], ['restricted'])
        self.assertEqual(dirs['System/Library/AssetsV2']['xattrs'], {'com.apple.rootless': b'MobileAsset'.hex()})
        self.assertEqual(meta['System/Library/AssetsV2/locks/x']['flags'], ['compressed', 'restricted'])
        self.assertEqual(meta['System/Library/AssetsV2/locks/x']['owner'], '242:0')
        self.assertNotIn('flags', links['System/Library/AssetsV2/locks/latest'])     # chflags -R skips a link

    @unittest.skipUnless(row_folder(), 'the mobile_assets row is not in this store')
    def test_the_pinned_row_is_what_apply_sh_checked(self):
        folder = row_folder()
        for line in (folder / 'SHA256SUMS').read_text().splitlines():          # shasum -a 256 -c SHA256SUMS
            digest, name = line.split(None, 1)
            h = hashlib.sha256()
            with open(folder / name.strip(), 'rb') as stream:
                for block in iter(lambda: stream.read(1 << 20), b''):
                    h.update(block)
            self.assertEqual(h.hexdigest(), digest, name)
        info = dict(l.split(' ', 1) for l in (folder / 'INFO').read_text().splitlines() if ' ' in l)
        self.assertEqual(info['build'], '26B131')                              # requires.os: the System's build
        self.assertEqual(PJ['requires']['os'], ['26B131'])
        members = M['archive_members'](folder / 'mobile-assets.tar')
        self.assertTrue(all(n == 'System/Library/AssetsV2' or n.startswith('System/Library/AssetsV2/')
                            for n in members))


if __name__ == '__main__':
    unittest.main()
