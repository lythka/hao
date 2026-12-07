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
    'function': dict(metadata_kind=0x302, constructor='_swift_getFunctionTypeMetadata'),
    'tuple': dict(metadata_kind=0x301, constructor='_swift_getTupleTypeMetadata'),
}

# 26B131's TupleCacheEntry in front of a tuple's metadata (witness_runtime.tuple_entry_prefix reads it from the
# binary): the state word (Complete = 4), one word, the embedded value-witness table, the header word.
TUPLE_ENTRY_PREFIX, TUPLE_WITNESSES = 112, 16


def labels_key(labels):
    """The runtime compares tuple labels as strings: the key holds the length and the 32-bit FNV-1a hash of the
    text (no labels and empty labels are the same key); the redirect then compares the text itself."""
    data = (labels or '').encode('latin-1')
    h = 0x811c9dc5
    for b in data:
        h = ((h ^ b) * 0x01000193) & 0xffffffff
    return [dict(scalar=len(data)), dict(scalar=h)]

FUNCTION_PARAM_FLAGS, FUNCTION_DIFFERENTIABLE, FUNCTION_GLOBAL_ACTOR, FUNCTION_EXTENDED = (
    0x02000000, 0x08000000, 0x10000000, 0x80000000)


def function_layout(flags):
    """Byte offsets from the address point of a function type's trailing objects (upstream TrailingObjects:
    parameters, u32 parameter flags, then 8-aligned differentiability kind, global actor, u32 extended flags)."""
    count = flags & 0xffff
    layout = dict(count=count, result=16, params=24)
    end = 24 + 8 * count
    if flags & FUNCTION_PARAM_FLAGS:
        layout['param_flags'] = end
        end += 4 * count
    end = (end + 7) & ~7
    if flags & FUNCTION_DIFFERENTIABLE:
        layout['differentiability'] = end
        end += 8
    if flags & FUNCTION_GLOBAL_ACTOR:
        layout['global_actor'] = end
        end += 8
    if flags & FUNCTION_EXTENDED:
        layout['extended'] = end
        end += 4
    layout['end'] = end
    return layout


def kind_of(row):
    """The constructor-keyed kind of a catalog record or allocated row, or None."""
    kind = row.get('record_kind') or row.get('abi_family')
    return kind if kind in CONSTRUCTOR_KINDS else None


def constructor_keyed(row):
    return kind_of(row) is not None


def abi_tag(row):
    """The abi_family tag that allocated and installed rows carry for a constructor-keyed record, and for a generic
    class record (a generic-table record whose replay and installed readback have class checks, CLASSES.md)."""
    kind = kind_of(row) or ('generic-class' if (row.get('record_kind') or row.get('abi_family')) == 'generic-class'
                            else None)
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


def function_type(row, address, reference, refs, slide):
    """Upstream FunctionTypeMetadata (Metadata.cpp, FunctionCacheEntry). The key holds every field the runtime's
    FunctionCacheEntry::Key compares: the swift_getFunctionTypeMetadata entry, flags, result, parameters, each
    parameter flag word, differentiability kind, global actor and extended flags, the present ones in that order.
    Scalars are cache offsets ({'scalar': value}); a typed-throws type is never captured."""
    words = row['full_metadata']
    require(row.get('canonical') is True and row.get('metadata_kind') == 0x302,
            'incomplete or noncanonical function type')
    require(len(words) >= 5 and words[0] == 0 and words[2] == 0x302 and len(row['key']) == 1,
            'function type ABI header differs')
    flags = words[3]
    require(flags < 1 << 32, 'function type flags exceed 32 bits')
    layout = function_layout(flags)
    require(len(words) == 2 + (layout['end'] + 7) // 8, 'function type ABI extent differs')
    blob = bytearray(struct.pack(f'<{len(words)}Q', *words))
    point = 16
    def word(offset):
        return struct.unpack_from('<Q', blob, point + offset)[0]
    def u32(offset):
        return struct.unpack_from('<I', blob, point + offset)[0]
    extended = u32(layout['extended']) if 'extended' in layout else 0
    require(not extended & 1, 'typed-throws function type')
    pointers, key = [], [reference(row['key'][0], True), dict(scalar=flags)]
    edges = [layout['result']] + [layout['params'] + 8 * i for i in range(layout['count'])]
    for offset in edges:
        ref = reference(word(offset))
        pointers.append(dict(offset=point + offset, ref=ref))
        key.append(ref)
    if 'param_flags' in layout:
        key += [dict(scalar=u32(layout['param_flags'] + 4 * i)) for i in range(layout['count'])]
    if 'differentiability' in layout:
        key.append(dict(scalar=word(layout['differentiability'])))
    if 'global_actor' in layout:
        ref = reference(word(layout['global_actor']))
        pointers.append(dict(offset=point + layout['global_actor'], ref=ref))
        key.append(ref)
    if 'extended' in layout:
        key.append(dict(scalar=extended))
    require(len(key) <= 64, 'function type key exceeds the pointer-table limit')
    for p in pointers:
        struct.pack_into('<Q', blob, p['offset'], 0)
    struct.pack_into('<Q', blob, 8, 0)
    pointers.insert(0, dict(offset=8, ref=refs.encode(words[1] - slide)))
    return dict(name=row['name'], owner=row['owner'], record_kind='function', key=key, metadata_offset=16,
                data=bytes(blob).hex(), pointers=pointers)


def tuple_type(row, address, reference, refs, slide):
    """A tuple's complete 26B131 cache entry (Metadata.cpp, TupleCacheEntry): state, a word, the embedded value
    witnesses, the header word pointing at them, then kind, count, labels and (type, offset) per element, and the
    record's own copy of the label text. The key is the swift_getTupleTypeMetadata entry, the element types and the
    labels' length and hash."""
    words, point = row['full_metadata'], row.get('entry_prefix')
    require(row.get('canonical') is True and row.get('metadata_kind') == 0x301 and point == TUPLE_ENTRY_PREFIX,
            'incomplete or noncanonical tuple, or another cache entry layout')
    head = point // 8
    words = list(words)
    require(len(words) >= head + 5 and words[0] == 4 and words[head] == 0x301, 'tuple cache entry header differs')
    count = words[head + 1]
    # The word after the state is `unsigned ExtraInhabitantProvidingElement` and 4 bytes of padding (26B131
    # libswiftCore; not the newer index<<1-or-pointer form). The runtime writes it (a 32-bit store) only when the
    # tuple has extra inhabitants (the count in the high half of the value-witness flags word, words[head - 2]) and
    # reads it only then (tuple get/storeEnumTagSinglePayload, a 32-bit load used as the element index). Otherwise it
    # holds whatever the metadata allocator's memory held: never written, never read. The record keeps the index when
    # it is meaningful (it must name an element) and zero otherwise; the padding is always zero.
    # Evidence: MD-12 tuple study 2026-12-07 (disassembly of getOrInsert, doInitialization and the readers).
    element = words[1] & 0xffffffff
    if words[head - 2] >> 32:
        require(element < count, 'tuple extra-inhabitant element is not one of its elements')
        words[1] = element
    else:
        words[1] = 0
    require(1 <= count <= 60 and len(words) == head + 3 + 2 * count and len(row['key']) == 1 and
            words[head - 1] == address - point + TUPLE_WITNESSES, 'tuple ABI extent or witness placement differs')
    labels = row.get('labels')
    require((labels is None) == (words[head + 2] == 0), 'tuple labels differ from the exported text')
    text = (labels or '').encode('latin-1')
    blob = bytearray(struct.pack(f'<{len(words)}Q', *words))
    label_offset = len(blob)
    if labels is not None:
        blob += text + bytes(8 - len(text) % 8)
    pointers = [dict(offset=point - 8, ref=dict(local=TUPLE_WITNESSES))]
    pointers += [dict(offset=TUPLE_WITNESSES + 8 * i, ref=refs.encode(words[2 + i] - slide, executable=True))
                 for i in range(8)]
    if labels is not None:
        pointers.append(dict(offset=point + 16, ref=dict(local=label_offset)))
    key = [reference(row['key'][0], True)]
    for i in range(count):
        ref = reference(words[head + 3 + 2 * i])
        pointers.append(dict(offset=point + 24 + 16 * i, ref=ref))
        key.append(ref)
    key += labels_key(labels)
    for p in pointers:
        struct.pack_into('<Q', blob, p['offset'], 0)
    return dict(name=row['name'], owner=row['owner'], record_kind='tuple', key=key, metadata_offset=point,
                data=bytes(blob).hex(), pointers=pointers)


def check_installed(row, family, reader, address, base, key):
    """An installed constructor-keyed record: its kind word, and the key's objects after it (a metatype's instance
    or a wrapper's class at +8; an existential's superclass and protocols from +16)."""
    kind = kind_of(row)
    word = struct.unpack('<Q', family.read(address, 8))[0]
    if kind == 'tuple':
        count = struct.unpack('<Q', family.read(address + 8, 8))[0]
        state = struct.unpack('<Q', family.read(address - TUPLE_ENTRY_PREFIX, 8))[0]
        require(word == 0x301 and state == 4 and len(key) == 3 + count and
                reader.ptr(address - 8) == address - TUPLE_ENTRY_PREFIX + TUPLE_WITNESSES and
                [reader.ptr(address + 24 + 16 * i) for i in range(count)] == [base + k for k in key[1:1 + count]],
                'installed tuple differs from its key')
        return
    if kind == 'function':
        flags = struct.unpack('<Q', family.read(address + 8, 8))[0]
        layout = function_layout(flags)
        edges = [reader.ptr(address + layout['result'])] + [
            reader.ptr(address + layout['params'] + 8 * i) for i in range(layout['count'])]
        require(word == 0x302 and key[1] == flags and [base + k for k in key[2:2 + len(edges)]] == edges,
                'installed function type differs from its key')
        return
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
