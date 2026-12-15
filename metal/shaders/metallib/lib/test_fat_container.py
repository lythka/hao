"""fat_container: split and join fat (0xCAFEBABE) shader containers; synthetic slices only."""
import struct
import unittest
import fat_container as fc


def fat(slices):
    return fc.join(slices)


AIR = (fc.AIR64, 0, 14, b'MTLB' + bytes(60))
NATIVE = (0x01000013, 0x53, 14, b'\xcf\xfa\xed\xfe' + bytes(28))


class FatContainer(unittest.TestCase):
    def test_round_trip_and_alignment(self):
        data = fat([NATIVE, AIR, NATIVE])
        self.assertEqual(fc.join(fc.split(data)), data)
        for i in range(3):
            offset = struct.unpack_from('>I', data, 8 + 20 * i + 8)[0]
            self.assertEqual(offset % (1 << 14), 0)
        self.assertEqual(fc.air_slices(data), [1])

    def test_replace_keeps_other_slices(self):
        data = fat([NATIVE, AIR, NATIVE])
        new = fc.replace(data, 1, b'MTLB' + b'\x01' * 100)
        before, after = fc.split(data), fc.split(new)
        self.assertEqual([s[3] for s in after], [before[0][3], b'MTLB' + b'\x01' * 100, before[2][3]])
        self.assertEqual([s[:3] for s in after], [s[:3] for s in before])

    def test_binary_archive_has_no_air_slice(self):
        self.assertEqual(fc.air_slices(fat([NATIVE, NATIVE])), [])

    def test_damaged_containers_refused(self):
        data = bytearray(fat([AIR]))
        for bad in (bytes(data[:6]), bytes(data) + b'x', b'MTLB' + bytes(data[4:])):
            with self.assertRaises(ValueError):
                fc.split(bad)
        padded = bytearray(fat([NATIVE, AIR]))
        padded[8 + 40] = 1   # nonzero padding between the table and the first slice
        with self.assertRaises(ValueError):
            fc.split(bytes(padded))


if __name__ == '__main__':
    unittest.main()
