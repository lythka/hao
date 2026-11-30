"""Swift metadata that runtime entry points other than swift_getGenericMetadata make (KINDS.md).

Each kind here is uniqued by libswiftCore in a map of its own, keyed by the constructor's arguments. A prebuilt
record lives in the constructor-keyed pointer table (the table metatypes started): its first key word is the
constructor's entry address, so the kinds' keys never collide. A redirect at that entry (witness_runtime.py,
tools/swift-witness-runtime.c) serves the record before the runtime's own map, so every path that makes the kind
returns the prebuilt pointer, and catalog records that use it as an argument point at the same object.

The ABI facts are upstream Swift's (include/swift/ABI/Metadata.h, stdlib/public/runtime/Metadata.cpp); the
26B131 facts (which functions touch each map) are in KINDS.md.
"""
import struct

from .exports import require

# record_kind -> metadata kind word and the libswiftCore constructor that keys the record.
CONSTRUCTOR_KINDS = {
    'metatype': dict(metadata_kind=0x304, constructor='_swift_getMetatypeMetadata'),
    'objc-class-wrapper': dict(metadata_kind=0x305, constructor='_swift_getObjCClassMetadata'),
    'existential': dict(metadata_kind=0x303, constructor='_swift_getExistentialTypeMetadata'),
}


def kind_of(row):
    """The constructor-keyed kind of a catalog record or allocated row, or None."""
    kind = row.get('record_kind') or row.get('abi_family')
    return kind if kind in CONSTRUCTOR_KINDS else None


def constructor_keyed(row):
    return kind_of(row) is not None


def abi_tag(row):
    """The abi_family tag that allocated and installed rows carry for a constructor-keyed record."""
    kind = kind_of(row)
    return {'abi_family': kind} if kind else {}


def objc_class_wrapper(row, address, reference, refs, slide):
    """Upstream ObjCClassWrapperMetadata (Metadata.cpp, ObjCClassCacheEntry): the unknown-object value witnesses,
    kind 0x305 and the Objective-C class. The class is the whole key and fully determines the wrapper."""
    words, key = row['full_metadata'], row['key']
    require(row.get('canonical') is True and row.get('metadata_kind') == 0x305,
            'incomplete or noncanonical Objective-C class wrapper')
    require(len(words) == 4 and len(key) == 2 and words[0] == 0 and words[2] == 0x305 and words[3] == key[1],
            'Objective-C class wrapper ABI extent or class key differs')
    constructor = reference(key[0], True)
    # The class must be image-backed: a class the process made (KVO subclasses, classes built with
    # objc_allocateClassPair) has no identity another process shares.
    cls = refs.encode(key[1] - slide)
    witnesses = refs.encode(words[1] - slide)
    return dict(name=row['name'], owner=row['owner'], record_kind='objc-class-wrapper',
                key=[constructor, cls], metadata_offset=16,
                data=struct.pack('<4Q', 0, 0, 0x305, 0).hex(),
                pointers=[dict(offset=8, ref=witnesses), dict(offset=24, ref=cls)])


def existential(row, address, reference, refs, slide):
    """Upstream ExistentialTypeMetadata (Metadata.cpp, ExistentialCacheEntry): kind 0x303, flags and protocol count,
    the superclass constraint when flagged, then the protocol references in the compiler's order. The key is the
    constructor entry plus (Any ? 1 : 0) | (superclass ? 2 : 0), then the superclass, then the protocols: every
    word a cache address, as dyld's pointer table requires. A heap value-witness table is copied after the
    metadata; nothing compares a value-witness table's identity."""
    words, key = row['full_metadata'], row['key']
    require(row.get('canonical') is True and row.get('metadata_kind') == 0x303,
            'incomplete or noncanonical existential')
    require(len(words) >= 4 and words[0] == 0 and words[2] == 0x303, 'existential ABI header differs')
    flags, count = words[3] & 0xffffffff, words[3] >> 32
    superclass = bool(flags & 0x40000000)
    require(len(words) == 4 + superclass + count and 1 <= superclass + count <= 63 and
            len(key) == len(words) - 3 and words[4:] == key[1:],
            'existential ABI extent or key differs')
    constructor = reference(key[0], True)   # entry + constraint bits, still inside the constructor's text
    trailing = []
    if superclass:
        trailing.append(reference(key[1]))  # an image class or another record (a wrapper)
    # A protocol reference is image-backed; an Objective-C one keeps its tag bit as offset + 1.
    trailing += [refs.encode(p - slide) for p in key[1 + superclass:]]
    data = bytearray(struct.pack(f'<{len(words)}Q', 0, 0, 0x303, words[3], *[0] * (len(words) - 4)))
    pointers = [dict(offset=32 + 8 * i, ref=ref) for i, ref in enumerate(trailing)]
    witnesses = row.get('value_witnesses')
    if witnesses is None:
        pointers.insert(0, dict(offset=8, ref=refs.encode(words[1] - slide)))
    else:
        require(len(witnesses) in (11, 14), 'existential value-witness extent differs')
        start = len(data)
        data += struct.pack(f'<{len(witnesses)}Q', *[0 if i < 8 or i > 10 else w for i, w in enumerate(witnesses)])
        pointers.insert(0, dict(offset=8, ref=dict(local=start)))
        pointers += [dict(offset=start + 8 * i, ref=refs.encode(w - slide, executable=True))
                     for i, w in enumerate(witnesses) if i < 8 or i > 10]
    return dict(name=row['name'], owner=row['owner'], record_kind='existential',
                key=[constructor] + trailing, metadata_offset=16, data=bytes(data).hex(), pointers=pointers)


def check_installed(row, family, reader, address, base, key):
    """An installed constructor-keyed record: its kind word, and the key's objects after it (a metatype's instance
    or a wrapper's class at +8; an existential's superclass and protocols from +16)."""
    kind = kind_of(row)
    word = struct.unpack('<Q', family.read(address, 8))[0]
    if kind == 'existential':
        count = struct.unpack('<Q', family.read(address + 8, 8))[0] >> 32
        require(word == 0x303 and count + 1 <= len(key) and
                [reader.ptr(address + 16 + 8 * i) for i in range(len(key) - 1)] == [base + k for k in key[1:]],
                'installed existential differs from its key')
        return
    message = ('installed metatype instance differs from its key' if kind == 'metatype' else
               'installed Objective-C class wrapper class differs from its key')
    require(word == CONSTRUCTOR_KINDS[kind]['metadata_kind'] and reader.ptr(address + 8) == base + key[1], message)


def summary(records):
    """Counts per constructor-keyed kind, for reports."""
    counts = {}
    for row in records:
        kind = kind_of(row)
        if kind:
            counts[kind] = counts.get(kind, 0) + 1
    return counts
