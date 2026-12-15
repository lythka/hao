"""Fat (0xCAFEBABE) shader containers: split into slices and join again with some slices replaced.

A fat metallib holds one slice per GPU: AIR libraries (MTLB, CPU type 0x01000017) beside native GPU binaries
(Mach-O, CPU type 0x01000013, Apple GPUs). Only an AIR slice can be repaired; a container with none is a binary archive
of native code for other GPUs, which 27's Metal loads as an MTLBinaryArchive with no slice for this device (the
pipeline then compiles from the library's AIR), so there is nothing to repair in it. Joining keeps the slice order,
CPU types, subtypes and alignments, and every slice not replaced byte for byte.
"""
import struct

AIR64 = 0x01000017


def split(data):
    """[(cpu, subtype, align, bytes)] of a 32-bit fat container, checked: no overlap, zero padding, nothing after."""
    if len(data) < 8 or data[:4] != b'\xca\xfe\xba\xbe':
        raise ValueError('not a fat container')
    count = struct.unpack_from('>I', data, 4)[0]
    if not 0 < count <= 100 or 8 + 20 * count > len(data):
        raise ValueError('invalid fat table')
    pos, slices = 8 + 20 * count, []
    for i in range(count):
        cpu, subtype, offset, size, align = struct.unpack_from('>5I', data, 8 + 20 * i)
        if align >= 32 or offset % (1 << align) or offset < pos or not size or offset + size > len(data):
            raise ValueError('fat slice %d out of order or range' % i)
        if any(data[pos:offset]):
            raise ValueError('nonzero fat padding')
        slices.append((cpu, subtype, align, data[offset:offset + size]))
        pos = offset + size
    if pos != len(data):
        raise ValueError('data after the last fat slice')
    return slices


def join(slices):
    """The fat container of SLICES ([(cpu, subtype, align, bytes)]), each at the next offset its alignment allows."""
    count = len(slices)
    table, body, pos = bytearray(struct.pack('>2I', 0xCAFEBABE, count)), bytearray(), 8 + 20 * count
    for cpu, subtype, align, blob in slices:
        offset = (pos + (1 << align) - 1) & ~((1 << align) - 1)
        body += bytes(offset - pos) + blob
        table += struct.pack('>5I', cpu, subtype, offset, len(blob), align)
        pos = offset + len(blob)
    return bytes(table + body)


def air_slices(data):
    """Indices of the AIR (MTLB) slices of a fat container."""
    return [i for i, (cpu, _, _, blob) in enumerate(split(data)) if cpu == AIR64 and blob[:4] == b'MTLB']


def replace(data, index, blob):
    """DATA with slice INDEX replaced by BLOB, every other slice unchanged."""
    slices = split(data)
    cpu, subtype, align, _ = slices[index]
    slices[index] = (cpu, subtype, align, blob)
    return join(slices)
