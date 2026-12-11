"""A local package is read in place only when its table of contents checks (inplace.py), and ipsw-stream makes the same
payload as release/host-tools/userspace-payload/userspace-payload from the same IPSW, with real progress and nothing left of
a failed run."""
import base64
import hashlib
import io
import json
import os
from pathlib import Path
import plistlib
import subprocess
import sys
import tempfile
import unittest
import zipfile
import zlib

TOP = Path(__file__).resolve().parents[2]
sys.path.insert(0, str(TOP / 'pipeline' / 'unpack'))
import inplace  # noqa: E402

KEY = 'base64:' + base64.b64encode(bytes(range(32))).decode()


def make_zip(members):
    b = io.BytesIO()
    with zipfile.ZipFile(b, 'w', zipfile.ZIP_STORED) as z:
        for name, data in members.items():
            z.writestr(name, data)
    return b.getvalue()


def make_xar(d, files):
    """A real xar package (/usr/bin/xar, stored uncompressed) of FILES {name: bytes}."""
    src = Path(d) / 'src'; src.mkdir()
    for n, data in files.items():
        (src / n).write_bytes(data)
    pkg = Path(d) / 'p.pkg'
    subprocess.run(['/usr/bin/xar', '-c', '--compression=none', '-f', str(pkg)] + list(files), cwd=src, check=True,
                   capture_output=True)
    return pkg


@unittest.skipUnless(Path('/usr/bin/xar').exists(), 'needs /usr/bin/xar')
class PackageTOC(unittest.TestCase):
    def setUp(self):
        self.d = tempfile.TemporaryDirectory()
        self.pkg = make_xar(self.d.name, {'SharedSupport.dmg': os.urandom(100000), 'Bom': b'bom'})

    def tearDown(self):
        self.d.cleanup()

    def test_member_found_in_the_package(self):
        m = inplace.xar_member(self.pkg)
        self.assertEqual(m['length'], 100000)
        self.assertEqual(hashlib.sha1(inplace.Source(self.pkg).read_at(m['start'], m['length'])).hexdigest(), m['checksum'][1])

    def test_flipped_byte_in_a_toc_entry_is_refused(self):
        data = bytearray(self.pkg.read_bytes())
        hsize = int.from_bytes(data[4:6], 'big'); tcomp = int.from_bytes(data[8:16], 'big')
        toc = zlib.decompress(bytes(data[hsize:hsize + tcomp]))
        # change one digit of an entry (the member's length) and recompress: the TOC still parses, its SHA-1 differs
        i = toc.index(b'<length>') + len(b'<length>')
        bad = toc[:i] + (b'2' if toc[i:i + 1] != b'2' else b'3') + toc[i + 1:]
        comp = zlib.compress(bad)
        data[8:16] = len(comp).to_bytes(8, 'big'); data[16:24] = len(bad).to_bytes(8, 'big')
        tampered = bytes(data[:hsize]) + comp + bytes(data[hsize + tcomp:])
        p = Path(self.d.name) / 'bad.pkg'; p.write_bytes(tampered)
        with self.assertRaises(inplace.Refused):
            inplace.xar_member(p)

    def test_unsigned_package_is_refused(self):
        with self.assertRaises(inplace.Refused):
            inplace.check_signature(self.pkg)


FAKE_IPSW = r'''#!/bin/sh
# a stand-in for blacktop ipsw: version, `fw aea -k FILE` (the test key) and `fw aea FILE --output DIR` (decrypt)
case "$1" in
version) echo "Version: 3.1.737, BuildCommit: test"; exit 0 ;;
fw) if [ "$3" = "-k" ]; then echo "%(key)s"; exit 0; fi
    name=$(basename "$3" .aea); exec /usr/bin/aea decrypt -key-value "%(key)s" -i "$3" -o "$5/$name" ;;
esac
exit 1
'''


@unittest.skipUnless(Path('/usr/bin/aea').exists(), 'needs /usr/bin/aea')
class IPSWStream(unittest.TestCase):
    """A small IPSW: a BuildManifest naming four images for board t1ap, two of them AEA-encrypted."""

    def setUp(self):
        self.d = tempfile.TemporaryDirectory(); self.root = Path(self.d.name)
        self.tool = self.root / 'ipsw'; self.tool.write_text(FAKE_IPSW % dict(key=KEY)); self.tool.chmod(0o755)
        self.images = {'fs.dmg': os.urandom(2 << 20), 'os.dmg': os.urandom(5 << 20),
                       'app.dmg': os.urandom(300000), 'ros.dmg': os.urandom(700000)}
        members = {}
        for name in ('fs.dmg', 'os.dmg'):
            plain = self.root / name; plain.write_bytes(self.images[name])
            subprocess.run(['/usr/bin/aea', 'encrypt', '-profile', 'hkdf_sha256_aesctr_hmac__symmetric__none',
                            '-key-value', KEY, '-i', str(plain), '-o', str(self.root / (name + '.aea'))], check=True)
            members[name + '.aea'] = (self.root / (name + '.aea')).read_bytes()
        members['app.dmg'], members['ros.dmg'] = self.images['app.dmg'], self.images['ros.dmg']
        identity = dict(Info=dict(DeviceClass='t1ap', Variant='Customer Erase Install (IPSW)'), Manifest={
            'OS': dict(Info=dict(Path='fs.dmg.aea')), 'Cryptex1,SystemOS': dict(Info=dict(Path='os.dmg.aea')),
            'Cryptex1,AppOS': dict(Info=dict(Path='app.dmg')), 'Cryptex1,RosettaOS': dict(Info=dict(Path='ros.dmg'))})
        members['BuildManifest.plist'] = plistlib.dumps(dict(ProductBuildVersion='1A1', ProductVersion='1.0',
                                                             BuildIdentities=[identity]))
        members['Firmware/other.bin'] = os.urandom(5000)
        self.members = members
        self.ipsw = self.root / 'test.ipsw'; self.ipsw.write_bytes(make_zip(members))

    def tearDown(self):
        self.d.cleanup()

    def stream(self, out, *extra, env=None, tool=None):
        return subprocess.run([sys.executable, '-I', str(TOP / 'pipeline/unpack/ipsw-stream'), '--ipsw', str(self.ipsw),
                               '--board', 't1ap', '--out', str(out), '--ipsw-tool', str(tool or self.tool)] + list(extra),
                              capture_output=True, text=True, env=dict(os.environ, **(env or {})))

    def test_streamed_payload_equals_the_userspace_make(self):
        r = self.stream(self.root / 's', '--ipsw-sha256', 'ab')
        self.assertEqual(r.returncode, 0, r.stderr)
        m = subprocess.run([sys.executable, '-I', str(TOP / 'release/host-tools/userspace-payload/userspace-payload'), '--ipsw',
                            str(self.ipsw), '--board', 't1ap', '--out', str(self.root / 'm'), '--ipsw-tool',
                            str(self.tool)], capture_output=True, text=True)
        self.assertEqual(m.returncode, 0, m.stderr)
        made = sorted(p.name for p in (self.root / 'm/payload').iterdir() if p.name != 'userspace.json')
        streamed = sorted(p.name for p in (self.root / 's/payload').iterdir() if p.name != 'userspace.json')
        self.assertEqual(made, streamed)
        self.assertEqual(made, ['app.dmg', 'filesystem.dmg', 'identity.plist', 'os.dmg', 'rosetta.dmg'])
        for name in made:
            self.assertEqual((self.root / 'm/payload' / name).read_bytes(), (self.root / 's/payload' / name).read_bytes(),
                             name)
        self.assertFalse(list((self.root / 's').rglob('*.aea')))
        record = json.loads((self.root / 's/payload/userspace.json').read_text())
        self.assertEqual((record['ipsw_sha256'], record['components']['os']['sha256']),
                         ('ab', hashlib.sha256(self.images['os.dmg']).hexdigest()))

    def assert_refused(self, r, out):
        self.assertNotEqual(r.returncode, 0)
        self.assertEqual(list((out / 'payload').iterdir()), [], 'nothing unverified is left')
        self.assertEqual(json.loads((out / 'build.json').read_text())['status'], 'failed')

    def test_progress_is_what_was_read_of_the_members(self):
        r = self.stream(self.root / 'p', env=dict(HAO_EVENTS='1'))
        self.assertEqual(r.returncode, 0, r.stderr)
        events = [json.loads(l[5:]) for l in r.stdout.splitlines() if l.startswith('@hao ')]
        total = sum(len(self.members[n]) for n in ('fs.dmg.aea', 'os.dmg.aea', 'app.dmg', 'ros.dmg'))
        self.assertEqual({e['total'] for e in events}, {total})
        done = [e['done'] for e in events]
        self.assertEqual((done, done[-1]), (sorted(done), total))

    def test_a_damaged_member_is_refused(self):
        whole = self.ipsw.read_bytes()
        for member in ('ros.dmg', 'os.dmg.aea'):            # the zip's CRC-32; aea's own authentication
            with self.subTest(member=member):
                bad = bytearray(whole); bad[whole.index(self.members[member][:64]) + 100000] ^= 1
                self.ipsw.write_bytes(bad)
                out = self.root / ('flip-' + member)
                self.assert_refused(self.stream(out), out)

    def test_no_key_is_refused(self):
        tool = self.root / 'nokey'
        tool.write_text('#!/bin/sh\n[ "$1" = version ] && exec %s version\necho offline >&2; exit 1\n' % self.tool)
        tool.chmod(0o755)
        out = self.root / 'nokey-out'
        r = self.stream(out, tool=tool)
        self.assert_refused(r, out)
        self.assertIn('offline', r.stderr)

    def test_only_a_local_file_is_read(self):
        r = subprocess.run([sys.executable, '-I', str(TOP / 'pipeline/unpack/ipsw-stream'), '--ipsw',
                            'https://example.invalid/x.ipsw', '--board', 't1ap', '--out', str(self.root / 'url')],
                           capture_output=True, text=True)
        self.assertNotEqual(r.returncode, 0)
        self.assertIn('no file', r.stderr)


if __name__ == '__main__':
    unittest.main()
