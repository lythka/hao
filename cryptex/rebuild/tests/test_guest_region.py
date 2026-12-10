from pathlib import Path
import struct
import sys
import unittest
sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'src'))
from dyld_rebuild import guest_region as gr
from dyld_rebuild.exports import Refusal


def graph_file(guest, cdhash=b'\x11' * 20, records=1, payload=b'\xab' * 40):
    """A graph v2 `.swmd` file as the packer writes it (identity block filled, provider offset set)."""
    header = struct.pack('<8sII', b'HAOSWMD\0', 2, 192)
    header += guest + b'\x22' * 16 + b'\x33' * 16 + b'\x44' * 16
    header += struct.pack('<20sIIIQQ', cdhash, 2, records, 0, 192 + len(payload), 0)
    header += struct.pack('<4I6Q', 0, 0, 0, 0, 0x1234, 192, 192, 192, 192, 192)
    blob = bytearray(header + payload)
    struct.pack_into('<Q', blob, 120, gr.fnv1a64(blob))
    return bytes(blob)


A, B = b'\xaa' * 16, b'\xbb' * 16
IMAGES = [b'\x02' * 16, b'\x01' * 16]


class GuestRegionTests(unittest.TestCase):
    def setUp(self):
        self.a = gr.entry_from_file(graph_file(A))
        self.b = gr.entry_from_file(graph_file(B, payload=b'\xcd' * 72))
        self.region = gr.build_region([self.b, self.a], IMAGES)

    def test_entry_drops_runtime_cache_and_swift_binding_only(self):
        source = graph_file(A)
        self.assertEqual(self.a[16:32], A)
        self.assertEqual(self.a[32:80], bytes(48))
        self.assertEqual(struct.unpack_from('<Q', self.a, 144)[0], 0)
        self.assertEqual(self.a[192:], source[192:])         # the records are unchanged

    def test_source_validated_before_conversion(self):
        source = bytearray(graph_file(A))
        cases = {}
        bad = bytearray(source); bad[200] ^= 1; cases['payload hash'] = bad
        bad = bytearray(source); struct.pack_into('<Q', bad, 112, len(source) + 8); cases['header fields'] = bad
        bad = bytearray(source); bad[32:48] = bytes(16); cases['identity block'] = bad
        bad = bytearray(source); bad[80:100] = bytes(20); cases['code identity'] = bad
        bad = bytearray(source); struct.pack_into('<I', bad, 8, 1); cases['not a graph v2'] = bad
        for reason, blob in cases.items():
            if reason != 'payload hash':          # every other edit re-hashed, so only the named check refuses
                struct.pack_into('<Q', blob, 120, 0); struct.pack_into('<Q', blob, 120, gr.fnv1a64(blob))
            with self.subTest(reason=reason), self.assertRaisesRegex(Refusal, reason):
                gr.entry_from_file(bytes(blob))
        # The converted entry carries its own, recomputed payload hash.
        entry = gr.entry_from_file(bytes(source))
        self.assertNotEqual(entry[120:128], source[120:128])
        self.assertEqual(struct.unpack_from('<Q', entry, 120)[0], gr.fnv1a64(entry, (120, 128)))

    def test_round_trip_and_determinism(self):
        view = gr.read_region(self.region)
        self.assertEqual(view['images'], sorted(IMAGES))
        self.assertEqual(view['entries'][(A, b'\x11' * 20, 2)], self.a)
        self.assertEqual(view['entries'][(B, b'\x11' * 20, 2)], self.b)
        self.assertEqual(gr.build_region([self.a, self.b], list(reversed(IMAGES))), self.region)
        for key, blob in view['entries'].items():
            offset = self.region.index(blob)
            self.assertEqual(offset % 16, 0)

    def test_provider_header_v3(self):
        data = gr.provider_header(0x10000, len(self.region))
        self.assertEqual(len(data), 48)
        self.assertEqual(gr.read_provider_header(data), (0x10000, len(self.region)))
        self.assertEqual(gr.read_provider_header(gr.provider_header()), (0, 0))
        # A version 2 family (40 bytes, no miss hook) is still read.
        v2 = struct.pack('<QIIQQQ', gr.PROVIDER_MAGIC, 2, 40, 0, 0x10000, len(self.region))
        self.assertEqual(gr.read_provider_header(v2), (0x10000, len(self.region)))
        v1 = struct.pack('<QIIQ', gr.PROVIDER_MAGIC, 1, 24, 0) + bytes(24)
        hooked = data[:40] + struct.pack('<Q', 0x1000)
        for bad in (v1, data[:39], data[:47], bytearray(data[:16]) + struct.pack('<Q', 8) + data[24:], hooked,
                    struct.pack('<QIIQQQ', gr.PROVIDER_MAGIC, 3, 40, 0, 0, 0)):
            with self.subTest(bad=bytes(bad)[:16]), self.assertRaises(Refusal):
                gr.read_provider_header(bytes(bad))
        for args in ((8, 64), (0x10000, 0), (0, 64), (0x10000, gr.REGION_MAX + 16)):
            with self.subTest(args=args), self.assertRaises(Refusal):
                gr.provider_header(*args)

    def test_build_refusals(self):
        with self.assertRaisesRegex(Refusal, 'two entries'):
            gr.build_region([self.a, self.a], IMAGES)
        bound = bytearray(self.a); bound[40] = 1
        struct.pack_into('<Q', bound, 120, 0); struct.pack_into('<Q', bound, 120, gr.fnv1a64(bound))
        with self.assertRaisesRegex(Refusal, 'binds a generator'):
            gr.build_region([bytes(bound)], IMAGES)
        with self.assertRaisesRegex(Refusal, 'payload hash'):
            gr.build_region([self.a[:-1] + b'\0'], IMAGES)
        with self.assertRaises(Refusal):
            gr.build_region([self.a], [b'\x01' * 15])

    def corrupt(self, offset, value, fmt='<Q', rehash=True):
        data = bytearray(self.region)
        struct.pack_into(fmt, data, offset, value)
        if rehash:
            header = gr.HEADER.unpack_from(data)
            start = (header[8] + gr.INDEX.size * header[6] + 15) // 16 * 16
            struct.pack_into('<Q', data, 56, gr.fnv1a64(bytes(data[:start]), (56, 64)))
        return bytes(data)

    def swapped_index(self, index):
        """The two index rows exchanged (each still names its own entry): only the order is wrong."""
        data = bytearray(self.region)
        row = gr.INDEX.size
        data[index:index + 2 * row] = data[index + row:index + 2 * row] + data[index:index + row]
        header = gr.HEADER.unpack_from(data)
        start = (header[8] + row * header[6] + 15) // 16 * 16
        struct.pack_into('<Q', data, 56, gr.fnv1a64(bytes(data[:start]), (56, 64)))
        return bytes(data)

    def test_read_refusals(self):
        header = gr.HEADER.unpack_from(self.region)
        index = header[8]
        cases = {
            'magic': self.corrupt(0, 0, '<Q'),
            'version': self.corrupt(8, 2, '<I'),
            'record version': self.corrupt(12, 4, '<I'),
            'size': self.region + bytes(16),
            'hash': self.corrupt(56, 1, rehash=False),
            'image order': self.corrupt(64, 0xff, '<B'),
            'index order': self.swapped_index(index),
            'guest images': self.corrupt(index + 40, 1, '<I'),
            'unaligned entry': self.corrupt(index + 48, gr.INDEX.unpack_from(self.region, index)[5] + 8),
            'entry beyond region': self.corrupt(index + 56, len(self.region)),
            'overlap': self.corrupt(index + gr.INDEX.size + 48, gr.INDEX.unpack_from(self.region, index)[5]),
            'entry hash': self.corrupt(index + 64, 1),
        }
        # A version 3 region (parameter packs) is read; its entries may be version 2 or 3, never above it.
        three = self.corrupt(12, 3, '<I')
        self.assertEqual(len(gr.read_region(three)['entries']), len(gr.read_region(self.region)['entries']))
        reasons = {'magic': 'reader knows', 'version': 'reader knows', 'record version': 'reader knows',
                   'size': 'size differs', 'hash': 'region hash', 'image order': 'image table',
                   'index order': 'not sorted', 'guest images': 'guest images', 'unaligned entry': 'out of bounds',
                   'entry beyond region': 'out of bounds', 'overlap': 'overlapping', 'entry hash': 'entry hash'}
        for name, data in cases.items():
            with self.subTest(case=name), self.assertRaisesRegex(Refusal, reasons[name]):
                gr.read_region(data)
        body = bytearray(self.region)
        first = gr.INDEX.unpack_from(self.region, index)[5]
        body[first + 192] ^= 1                                  # a record byte: entry hash catches it
        with self.assertRaisesRegex(Refusal, 'entry hash'):
            gr.read_region(bytes(body))

    def test_sidecar(self):
        uuid = bytes(range(1, 17))
        data = gr.sidecar(uuid, 0x7f169000)
        self.assertEqual(len(data), 48)
        self.assertEqual(gr.read_sidecar(data), (uuid, 0x7f169000))
        bad = {'magic': b'HAOCACHX' + data[8:], 'version': data[:8] + struct.pack('<I', 2) + data[12:],
               'reserved': data[:40] + struct.pack('<Q', 1), 'size': data[:47], 'uuid': data[:16] + bytes(16) + data[32:],
               'offset': data[:32] + struct.pack('<Q', 4) + data[40:]}
        for name, value in bad.items():
            with self.subTest(case=name), self.assertRaises(Refusal):
                gr.read_sidecar(value)
        for args in ((bytes(16), 8), (uuid, 0), (uuid, 12)):
            with self.subTest(args=args), self.assertRaises(Refusal):
                gr.sidecar(*args)

    def test_family_provider_reads_header_and_region(self):
        base, provider, region_at = 0x10000, 0x200, 0x1000
        memory = bytearray(0x2000)
        memory[provider:provider + gr.PROVIDER_SIZE] = gr.provider_header(region_at, len(self.region))
        memory[region_at:region_at + len(self.region)] = self.region
        read = lambda address, size: bytes(memory[address - base:address - base + size])
        self.assertEqual(gr.family_provider(read, base, provider), (region_at, len(self.region), 2))
        memory[provider + 8] = 1                                  # a version 1 header is not a v2 family
        with self.assertRaises(Refusal):
            gr.family_provider(read, base, provider)

    def test_region_file_binds_one_cache(self):
        cache = bytes(range(16, 32))
        data = gr.region_file(cache, self.region)
        self.assertEqual(len(data), 32 + len(self.region))
        uuid, view = gr.read_region_file(data)
        self.assertEqual((uuid, len(view['entries'])), (cache, 2))
        for bad in (b'HAOREGX\0' + data[8:], data[:8] + struct.pack('<I', 2) + data[12:], data[:16] + bytes(16) + data[32:],
                    data[:40]):
            with self.assertRaises(Refusal):
                gr.read_region_file(bad)
        with self.assertRaises(Refusal):
            gr.region_file(bytes(16), self.region)

    def test_empty_region(self):
        region = gr.build_region([], [])
        self.assertEqual(gr.read_region(region), dict(images=[], entries={}))


if __name__ == '__main__':
    unittest.main()
