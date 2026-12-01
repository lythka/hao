"""Merge x86_64 compact-unwind tables while retaining original personalities/LSDA.

The replacement lives in an extension of the original __TEXT segment because
dyld finds unwind metadata by the literal __TEXT,__unwind_info section name.
Function and LSDA offsets remain relative to the original Mach header.
"""
import struct


def read(data):
    version, common_off, common_count, personality_off, personality_count, index_off, index_count = struct.unpack_from('<7I', data)
    if version != 1: raise ValueError('unsupported compact-unwind version')
    common = struct.unpack_from('<%dI' % common_count, data, common_off)
    personalities = struct.unpack_from('<%dI' % personality_count, data, personality_off)
    indices = [struct.unpack_from('<3I', data, index_off + 12 * i) for i in range(index_count)]
    entries, lsdas = [], []
    for i, (base, page, lsda) in enumerate(indices[:-1]):
        kind = struct.unpack_from('<I', data, page)[0]
        if kind == 2:
            offset, count = struct.unpack_from('<HH', data, page + 4)
            entries += [struct.unpack_from('<II', data, page + offset + 8 * j) for j in range(count)]
        elif kind == 3:
            offset, count, enc_off, enc_count = struct.unpack_from('<4H', data, page + 4)
            encodings = common + struct.unpack_from('<%dI' % enc_count, data, page + enc_off)
            for j in range(count):
                word = struct.unpack_from('<I', data, page + offset + 4 * j)[0]
                entries.append((base + (word & 0xffffff), encodings[word >> 24]))
        else:
            raise ValueError('unsupported compact-unwind page')
        for off in range(lsda, indices[i + 1][2], 8):
            lsdas.append(struct.unpack_from('<II', data, off))
    return dict(personalities=personalities, entries=entries, lsdas=lsdas, end=indices[-1][0])


def merge(original, patch, shift):
    old, new = read(original), read(patch)
    if len(new['personalities']) != 1 or len(old['personalities']) != 1:
        raise ValueError('expected the shared C++ cleanup personality')
    if any(enc & 0x0f000000 == 0x04000000 for _, enc in new['entries']):
        raise ValueError('patch needs DWARF FDEs: emit compact unwind for its frames')
    # End markers prevent a preceding function's encoding spanning the gap.
    entries = old['entries'] + [(old['end'], 0)] + [(fn + shift, enc) for fn, enc in new['entries']]
    entries = sorted(dict(entries).items())
    lsdas = old['lsdas'] + [(fn + shift, lsda + shift) for fn, lsda in new['lsdas']]
    pages = [entries[i:i + 500] for i in range(0, len(entries), 500)]
    personality_off = 28
    index_off = personality_off + 4 * len(old['personalities'])
    lsda_off = index_off + 12 * (len(pages) + 1)
    page_off = lsda_off + 8 * len(lsdas)
    indices, bodies = [], bytearray()
    for page in pages:
        before = sum(fn < page[0][0] for fn, _ in lsdas)
        indices.append((page[0][0], page_off + len(bodies), lsda_off + 8 * before))
        bodies.extend(struct.pack('<IHH', 2, 8, len(page)))
        for item in page: bodies.extend(struct.pack('<II', *item))
    indices.append((new['end'] + shift, 0, page_off))
    result = bytearray(struct.pack('<7I', 1, 28, 0, personality_off,
                                   len(old['personalities']), index_off, len(indices)))
    for p in old['personalities']: result.extend(struct.pack('<I', p))
    for item in indices: result.extend(struct.pack('<3I', *item))
    for item in lsdas: result.extend(struct.pack('<II', *item))
    result.extend(bodies)
    return result
