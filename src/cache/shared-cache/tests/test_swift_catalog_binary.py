"""The binary Swift metadata catalog (CATALOG-FORMAT.md): lossless and deterministic conversion from the JSON, and the
reader's refusals (version, hash, truncation, malformed bodies, a JSON catalog given to the builder's reader)."""
import gzip
import hashlib
import json
import os
from pathlib import Path
import struct
import sys
import tempfile
import unittest
import zlib

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'src'))
from dyld_rebuild import swift_catalog_binary as B
from dyld_rebuild.exports import Refusal

IMAGE = dict(image='/usr/lib/swift/libswiftCore.dylib', image_uuid='54f671eeb22d3f02930c2cc027116e14',
             segment='__TEXT', section='__const', offset=0x40, executable=False)
CATALOG = dict(kind='swift-dependency-catalog', schema=4, source_cache_uuid='262fa161-f25b-34f2-b18b-c7ed4369d620',
               loads=['/usr/lib/swift/libswiftCore.dylib'],
               records=[dict(id='metadata#a', name='SaySiG', owner='/usr/lib/swift/libswiftCore.dylib',
                             key=[IMAGE, dict(owned='metadata#b')], data='00ff10' * 8, metadata_offset=16,
                             type_arguments=1, pointers=[dict(offset=8, ref=dict(local=16)),
                                                          dict(offset=24, ref=dict(IMAGE, executable=True))]),
                        dict(id='metadata#b', name='yyc', record_kind='function', key=[dict(scalar=-5)], data='',
                             metadata_offset=8, pointers=[], extra=None, weight=0.5, flags=[True, False])],
               witnesses=[dict(id='witness#c', name='w', record_kind='protocol-witness',
                               key=[IMAGE, dict(owned='metadata#a')], data='ab' * 16, metadata_offset=0,
                               pointers=[dict(offset=0, ref=dict(owned='metadata#a', addend=104))])])


def reseal(blob, plain=None, **header):
    """BLOB with header fields replaced (and, given PLAIN, a new body with a valid hash)."""
    fields = list(B.HEADER.unpack_from(blob))
    body = blob[B.HEADER.size:]
    if plain is not None:
        body = zlib.compress(plain, 9)
        fields[5], fields[6], fields[8] = len(body), len(plain), hashlib.sha256(body).digest()
    names = ['magic', 'version', 'size', 'flags', 'reserved', 'stored', 'plain_size', 'source', 'digest']
    for k, v in header.items():
        fields[names.index(k)] = v
    return B.HEADER.pack(*fields) + body


class BinaryCatalog(unittest.TestCase):
    def test_lossless_and_deterministic(self):
        blob = B.encode(CATALOG)
        self.assertEqual(blob[:8], b'HAOSWCAT')
        self.assertEqual(B.decode(blob), CATALOG)
        self.assertEqual(B.encode(json.loads(json.dumps(CATALOG, sort_keys=False))), blob)
        shuffled = dict(reversed(list(CATALOG.items())))               # key order does not matter
        self.assertEqual(B.encode(shuffled), blob)
        self.assertEqual(B.header(blob), (1, CATALOG['source_cache_uuid']))

    def test_refusals(self):
        blob = B.encode(CATALOG)
        plain = zlib.decompress(blob[B.HEADER.size:])
        bad = {
            'magic': reseal(blob, magic=b'HAOSWCAX'),
            'version 2': reseal(blob, version=2),
            'version 0': reseal(blob, version=0),
            'header size': reseal(blob, size=80),
            'flags': reseal(blob, flags=0),
            'reserved': reseal(blob, reserved=1),
            'body hash': blob[:-1] + bytes([blob[-1] ^ 1]),
            'header hash': reseal(blob, digest=bytes(32)),
            'truncated body': blob[:-10],
            'truncated header': blob[:40],
            'extended': blob + b'\0',
            'plain size': reseal(blob, plain_size=len(plain) + 1),
            'header and body caches': reseal(blob, source=bytes(16)),
            'trailing bytes': reseal(blob, plain=plain + b'\0'),
            'truncated value': reseal(blob, plain=plain[:-3]),
            'unknown tag': reseal(blob, plain=b'\x00\x00\x0f'),
            'not a catalog': reseal(B.encode(dict(CATALOG, kind='other')), plain=None),
        }
        for name, data in bad.items():
            with self.subTest(case=name), self.assertRaises(Refusal):
                B.decode(data)

    def test_the_builder_reads_only_the_binary(self):
        with tempfile.TemporaryDirectory() as tmp:
            tmp = Path(tmp)
            (tmp / 'c.json').write_text(json.dumps(CATALOG))
            with gzip.open(tmp / 'c.json.gz', 'wt') as stream:
                json.dump(CATALOG, stream)
            (tmp / 'c.bin').write_bytes(B.encode(CATALOG))
            for name in ('c.json', 'c.json.gz'):
                with self.subTest(name=name), self.assertRaises(Refusal):
                    B.load(tmp / name)
                self.assertEqual(B.load_any(tmp / name), CATALOG)       # the producer pipeline's reader
            self.assertEqual(B.load(tmp / 'c.bin'), CATALOG)
            self.assertEqual(B.main(['encode', str(tmp / 'c.json.gz'), str(tmp / 'd.bin')]), 0)
            self.assertEqual((tmp / 'd.bin').read_bytes(), (tmp / 'c.bin').read_bytes())

    @unittest.skipUnless(os.environ.get('SWIFT_CATALOG_JSON'), 'set SWIFT_CATALOG_JSON to a pinned JSON catalog')
    def test_a_pinned_catalog_round_trips(self):
        catalog = B.load_any(os.environ['SWIFT_CATALOG_JSON'])
        blob = B.encode(catalog)
        self.assertEqual(json.dumps(B.decode(blob), sort_keys=True), json.dumps(catalog, sort_keys=True))
        if os.environ.get('SWIFT_CATALOG_BIN'):
            self.assertEqual(blob, Path(os.environ['SWIFT_CATALOG_BIN']).read_bytes())


if __name__ == '__main__':
    unittest.main()
