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


def check_installed(row, family, reader, address, base, key):
    """An installed constructor-keyed record: its kind word, and the key's object (metatype instance or
    Objective-C class) in the word after it."""
    kind = kind_of(row)
    word = struct.unpack('<Q', family.read(address, 8))[0]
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
