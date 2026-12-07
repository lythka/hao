"""Generic class metadata records in the shape of Apple's prespecialized classes (CLASSES.md).

A record is the allocation swift_allocateGenericClassMetadata makes (prefix, header, members, then the
pattern's extra data: metaclass object, class RO data, metaclass RO data) followed by the ivar list Swift
clones for the class. It is stored *unrealized*: the Objective-C runtime realizes it on first use in each
process, as it does Apple's 1,188 class entries in libswiftPrespecialized. Every word has a role taken
from the class descriptor and the Swift ABI (include/swift/ABI/Metadata.h); none is inferred from
its value.

Native capture (tools/swift-graph.c built with -DSWIFT_CLASS_GRAPH) dumps a completed, canonical
instantiation. Words the Objective-C runtime or the lazy namer wrote after Swift completed it (class and
metaclass caches, the realized data words, RO names) are reset to the state Swift handed to
objc_readClassPair. The descriptor, pattern and vtable layout are read here, from the cache.
"""
import struct

from .exports import Refusal, require

# hao-added generic class records in a native catalog: accepted (2026-12-07, after a test Mac ran the development
# family 440D83A1 with 0 crashes): a family may carry them, registered before return (the metadata contract, section
# 4.3; swift-class-registration.h, field offset globals written). Set False, swift_dependency_install.prepare refuses
# every class-carrying catalog again and the recorder's coverage-run stops before the builder.
NATIVE_CLASS_RECORDS_ACCEPTED = True

# A development family (never shippable) may carry them before acceptance, to validate the registration table in a
# real family and on a target: only from a development builder bundle (package-user-inputs --development-helper:
# DEVELOPMENT.json at its root) run with `make --development-class-records`, which sets this. Its build.json says
# so, and pinning, seeding, the install recipe and release-cut all refuse it.
DEVELOPMENT = None


def class_records_allowed():
    """Whether this build may install hao-added class records: accepted, or a development build."""
    return NATIVE_CLASS_RECORDS_ACCEPTED or DEVELOPMENT is not None

def superclass_edges(row, records):
    """{pointer offset: allowed reference} of the two edges a class record RECORDS[...] may have to another class
    record: its superclass slot (address point + 8) naming its superclass record without an addend, and its metaclass's
    superclass slot (the metaclass is where the record's isa, a `local` reference, points; + 8) naming that same
    superclass record plus the superclass's own metaclass offset from its address point. Empty for a record that is
    not a class, has no superclass record, or whose metaclass or the superclass's cannot be read from the rows."""
    if row.get('record_kind') != 'generic-class':
        return {}
    point = row['metadata_offset']
    slots = {p['offset']: p['ref'] for p in row.get('pointers', [])}
    superclass = slots.get(point + 8, {})
    target = records.get(superclass.get('owned'))
    if target is None or target.get('record_kind') != 'generic-class' or 'addend' in superclass:
        return {}
    isa, target_isa = slots.get(point, {}), {p['offset']: p['ref'] for p in target.get('pointers', [])}.get(
        target['metadata_offset'], {})
    edges = {point + 8: dict(owned=target['id'])}
    if 'local' in isa and 'local' in target_isa:
        edges[isa['local'] + 8] = dict(owned=target['id'], addend=target_isa['local'] - target['metadata_offset'])
    return edges


def class_edge_violations(catalog):
    """{record id: reason} of the catalog records (and witnesses) that name a generic class record other than through
    exactly one of the two superclass edges of a class record (superclass_edges), or that carry an addend on any
    other reference (an addend, even 0, is only the metaclass superclass edge's).

    The cache runtime registers a class record only when a lookup returns that record itself (or a subclass record
    names it as superclass); any other record embedding its address (an argument of a generic value or class, a
    witness table, a tuple, a guest record) would hand Swift the class without that registration. Such records are
    left out of a catalog, with everything that depends on them, until a readiness path covers those edges (the
    metadata contract, section 4.3). The filter, the producer entry and the recorder's gate share this predicate."""
    records = {r['id']: r for r in catalog['records']}
    classes = {i for i, r in records.items() if r.get('record_kind') == 'generic-class'}
    found = {}
    for row in catalog['records'] + catalog.get('witnesses', []):
        for ref in row.get('key', []):
            if 'addend' in ref:
                found.setdefault(row['id'], 'an addend in its key')
            elif 'owned' in ref and ref['owned'] in classes:
                found.setdefault(row['id'], 'names a class record in its key')
        allowed = superclass_edges(row, records) if row['id'] in classes else {}
        for pointer in row.get('pointers', []):
            ref = pointer['ref']
            if allowed and allowed.get(pointer.get('offset')) == ref:
                continue
            if 'addend' in ref:
                found.setdefault(row['id'], 'an addend on a field that is not its metaclass superclass edge')
            elif 'owned' in ref and ref['owned'] in classes:
                found.setdefault(row['id'], 'embeds a class record other than as its superclass')
    return found


CLASS_KIND = 16
HEADER_WORDS = 10          # isa, superclass, cache[2], data, flags, size, class size, description, ivar destroyer
OBJC_CLASS_WORDS = 5       # metaclass object: isa, superclass, cache[2], data
RO_WORDS = 9               # class_ro_t: flags/start, size, ivar layout, name, methods, protocols, ivars, weak, properties
RO_META = 1
SWIFT_STABLE = 2           # SWIFT_CLASS_IS_SWIFT_MASK on Apple platforms
STATIC_SPECIALIZATION = 8 | 16   # ClassFlags IsStaticSpecialization, IsCanonicalStaticSpecialization
IVAR_ENTRY = 32            # ClassIvarEntry: offset pointer, name, type, log2 alignment, size

# TypeContextDescriptorFlags (kind-specific, the descriptor flags' high half)
_INIT_MASK = 3
_CANONICAL_PRESPECIALIZATIONS = 1 << 3
_LAYOUT_STRING = 1 << 4
_INSTANCE_PREFIX = 1 << 5
_IMMEDIATE_NEGATIVE = 1 << 12
_RESILIENT_SUPER = 1 << 13
_HAS_VTABLE = 1 << 15


def _u32(read, address):
    return struct.unpack('<I', bytes(read(address, 4)))[0]


def _u16s(read, address, count):
    return struct.unpack(f'<{count}H', bytes(read(address, 2 * count)))


def _relative(read, address):
    value = struct.unpack('<i', bytes(read(address, 4)))[0]
    return address + value if value else 0


def _c_string(read, address, limit=4096):
    text = bytearray()
    while len(text) < limit:
        chunk = bytes(read(address + len(text), 16))
        end = chunk.find(b'\0')
        if end >= 0:
            return bytes(text + chunk[:end])
        text.extend(chunk)
    raise Refusal('class ivar string is unterminated')


def class_members(read, descriptor):
    """Bounds and member positions of one Swift class descriptor, generic or not.

    TargetClassDescriptor: 20-byte type context, SuperclassType, negative/positive bounds, immediate members,
    fields, field offset vector offset (+40). A generic class then has TargetTypeGenericContextDescriptorHeader
    at +44 (instantiation cache, default pattern, NumParams/NumRequirements/NumKeyArguments/Flags), its
    parameters and requirements. Then the trailing objects in ABI order: resilient superclass, foreign or
    singleton metadata initialization, and the vtable header with its method descriptors. Bounds that depend
    on run time (resilient superclass, negative immediate members) and contexts with packs, values or
    conditional invertible protocols are refused.
    """
    flags = _u32(read, descriptor)
    require(flags & 31 == CLASS_KIND, 'not a class descriptor')
    kind_flags = flags >> 16
    require(not kind_flags & (_RESILIENT_SUPER | _IMMEDIATE_NEGATIVE),
            'class bounds depend on a resilient superclass')
    require(not kind_flags & _INSTANCE_PREFIX, 'class instance prefix is not in the 26B131 ABI')
    negative, positive, immediate, fields, field_offset = struct.unpack('<5I', bytes(read(descriptor + 24, 20)))
    require(negative >= 2 and positive >= HEADER_WORDS and immediate <= positive - HEADER_WORDS,
            'class metadata bounds are smaller than the class header')
    params = keys = 0
    pattern = None
    cursor = descriptor + 44
    if flags & 0x80:
        pattern = _relative(read, descriptor + 48)
        params, requirements, keys, generic_flags = _u16s(read, descriptor + 52, 4)
        require(not generic_flags, 'packs, values or conditional invertible protocols in a class context')
        require(0 < keys <= 63 and params <= keys, 'unsupported class generic key arity')
        require(all(b == 0x80 for b in bytes(read(descriptor + 60, params))), 'non-key, pack or value class parameter')
        cursor = descriptor + 60 + ((params + 3) & ~3)
        witness_keys = 0
        for i in range(requirements):
            requirement = _u32(read, cursor + 12 * i)
            if requirement & 0x80:
                require(requirement & 31 == 0, 'non-protocol class generic key requirement')
                witness_keys += 1
        require(params + witness_keys == keys, 'class generic key layout differs')
        cursor += 12 * requirements
    initialization = kind_flags & _INIT_MASK
    require(initialization != 3, 'unknown class metadata initialization kind')
    cursor += {0: 0, 1: 12, 2: 4}[initialization]
    vtable, data_slots = None, set()
    if kind_flags & _HAS_VTABLE:
        offset, size = struct.unpack('<II', bytes(read(cursor, 8)))
        require(HEADER_WORDS <= offset and offset + size <= positive, 'class vtable outside its bounds')
        vtable = (offset, size)
        for i in range(size):
            # MethodDescriptorFlags::isData: async and callee-allocated coroutine entries
            # are pointers to their descriptors, not code.
            if _u32(read, cursor + 8 + 8 * i) & 0x40:
                data_slots.add(offset + i)
    require(not field_offset or field_offset + fields <= positive, 'class field offsets outside its bounds')
    return dict(descriptor=descriptor, flags=flags, negative=negative, positive=positive, immediate=immediate,
                fields=fields, field_offset=field_offset, arguments=positive - immediate,
                type_arguments=params, keys=keys, vtable=vtable, data_slots=data_slots, pattern=pattern,
                initialization=initialization, layout_string=bool(kind_flags & _LAYOUT_STRING))


def class_layout(read, descriptor):
    """class_members of a generic class plus its pattern's extra data: metaclass object and RO data."""
    layout = class_members(read, descriptor)
    require(layout['flags'] & 0x80 and layout['pattern'], 'not a generic class descriptor')
    require(not layout['initialization'], 'generic class with singleton or foreign metadata initialization')
    pattern = layout['pattern']
    pattern_flags = _u32(read, pattern + 8)
    require(not pattern_flags & 2, 'class pattern has trailing flags')
    require(not pattern_flags & (1 << 31), 'class pattern has an immediate-members pattern')
    require(pattern_flags & 1, 'class pattern has no extra data (no Objective-C RO data)')
    ro, metaclass, meta_ro = _u16s(read, pattern + 24, 3)
    extra_offset, extra_size = _u16s(read, pattern + 36, 2)
    extra = extra_offset + extra_size
    spans = sorted(((metaclass, OBJC_CLASS_WORDS), (ro, RO_WORDS), (meta_ro, RO_WORDS)))
    require(all(a + n <= b for (a, n), (b, _) in zip(spans, spans[1:])) and spans[-1][0] + spans[-1][1] <= extra,
            'class pattern RO data and metaclass overlap or exceed the extra data')
    return dict(layout, extra=extra, ro=ro, metaclass=metaclass, meta_ro=meta_ro)


def field_offset_globals(read, ptr, layout):
    """[(field, address)]: the global field offset variables a generic class's completion writes.

    IRGen points the pattern RO data's ivar entry of each field whose offset does not depend on generic arguments
    at the field's global offset variable (GenClass.cpp buildIvar: ConstantDirect and NonConstantDirect access),
    and leaves it null otherwise; Swift's completion stores the computed offset into each such global when it
    differs (Metadata.cpp initGenericObjCClass). Code reaches the field through that global, not the metadata.
    `ptr(address)` reads a relocated pointer of the cache.
    """
    pattern = layout['pattern']
    extra_pattern = _relative(read, pattern + 32)
    extra_offset, extra_size = _u16s(read, pattern + 36, 2)
    require(extra_pattern and extra_offset <= layout['ro'] and layout['ro'] + RO_WORDS <= extra_offset + extra_size,
            'class RO data is not in its extra-data pattern')
    ivars = ptr(extra_pattern + 8 * (layout['ro'] - extra_offset) + 48)
    if not ivars:
        return []
    entsize, count = struct.unpack('<II', bytes(read(ivars, 8)))
    require(entsize == IVAR_ENTRY and count == layout['fields'], 'class pattern ivar list differs from the descriptor')
    found = ((i, ptr(ivars + 8 + IVAR_ENTRY * i)) for i in range(count))
    return [(i, address) for i, address in found if address]


WRITABLE_SEGMENTS = ('__DATA', '__DATA_DIRTY')    # mapped writable in every process (not __DATA_CONST, not __TEXT)


def field_offset_writes(read, ptr, layout, offsets, segment, written=None):
    """(writes, problems). A record is served Complete, so Swift never runs its completion: each field offset global
    still holding another value than the record's offset (in the cache file, as each process maps it) is a write the
    registration must make (swift-class-registration.h), [(address, offset)]. One the registration cannot make is a
    problem: outside a writable data segment (SEGMENT(address) names its segment), or, with WRITTEN (the installed
    table's {address: offset}), not listed there."""
    writes, problems = [], []
    for field, address in field_offset_globals(read, ptr, layout):
        value = struct.unpack('<Q', bytes(read(address, 8)))[0]
        if value == offsets[field]:
            continue
        where = segment(address)
        if where not in WRITABLE_SEGMENTS:
            problems.append(f'field {field} offset global {address:#x} holds {value:#x}, the record {offsets[field]:#x}, '
                            f'and lies in {where} (only Swift\'s completion, which a record skips, writes it)')
        elif written is not None and written.get(address) != offsets[field]:
            problems.append(f'field {field} offset global {address:#x} holds {value:#x}, the record {offsets[field]:#x}, '
                            'and the registration table does not set it')
        else:
            writes.append((address, offsets[field]))
    return writes, problems


def member_roles(layouts):
    """{word from the address point: role} for the members each class in the chain owns.

    A subclass's metadata holds every ancestor's members at the ancestor's offsets (Swift copies them from the
    superclass and overrides vtable slots), so roles come from each ancestor's descriptor in turn.
    """
    roles = {}
    def put(word, role):
        require(HEADER_WORDS <= word, 'class member overlaps the class header')
        require(roles.setdefault(word, role) == role, 'class members of two kinds share a word')
    for layout in layouts:
        for i in range(layout['keys']):
            put(layout['arguments'] + i, 'argument')
        if layout['vtable']:
            offset, size = layout['vtable']
            for i in range(size):
                put(offset + i, 'data' if offset + i in layout['data_slots'] else 'function')
        if layout['field_offset']:
            for i in range(layout['fields']):
                put(layout['field_offset'] + i, 'offset')
    return roles


def generic_class(row, address, reference, refs, slide):
    """Export one captured class instantiation as an unrealized, relocatable record."""
    read = refs.read
    key, words = row['key'], list(row['words'])
    unslid = lambda pointer: pointer - slide
    layout = class_layout(read, unslid(key[0]))
    chain = [class_members(read, unslid(d)) for _, d in reversed(row.get('ancestors', []))] + [layout]
    # Nothing initializes an ancestor when the table serves the subclass: like Apple's entries, every Swift
    # ancestor must be complete without its accessor (no singleton or foreign metadata initialization).
    require(not any(c['initialization'] for c in chain), 'class ancestor needs run-time metadata initialization')
    # A descriptor with compiler canonical prespecializations gives the keys in its list a static identity
    # (swift_getCanonicalPrespecializedGenericMetadata inserts them on first use). The capture compares the
    # key with that list in the process and marks the node; an unmarked node is left to the runtime.
    require(not (layout['flags'] >> 16) & _CANONICAL_PRESPECIALIZATIONS or row.get('canonical_list') == 'checked',
            'class key was not compared with its compiler canonical prespecializations')
    require(len(key) == layout['keys'] + 1 and row.get('type_arguments') == layout['type_arguments'],
            'class key differs from its descriptor')
    point_bytes = row['address_point']
    require(point_bytes == 8 * layout['negative'], 'class address point differs from its descriptor')
    point = layout['negative']
    total = layout['negative'] + layout['positive'] + layout['extra']
    require(len(words) == total, 'class allocation extent differs from its descriptor and pattern')
    start = address - point_bytes
    at = lambda word: start + 8 * word
    header = words[point:point + HEADER_WORDS]
    require(header[8] == key[0], 'class description differs from its key')
    require(header[7] & 0xffffffff == 8 * (layout['negative'] + layout['positive']) and
            header[7] >> 32 == point_bytes, 'class size or address point differs from its bounds')
    require(header[1] and header[1] == row['superclass'], 'class has no superclass')
    require(header[4] & SWIFT_STABLE, 'class is not Swift-stable metadata')
    # Fields reached through global offset variables: only completion sets those, and a record skips it; the
    # registration writes the ones in writable data (swift-class-registration.h), any other refuses the class.
    offsets = [words[point + layout['field_offset'] + i] for i in range(layout['fields'] if layout['field_offset'] else 0)]
    _, problems = field_offset_writes(read, refs.ptr, layout, offsets, refs.segment)
    require(not problems, 'class ' + '; '.join(problems))
    require(not header[5] & STATIC_SPECIALIZATION, 'class is a compiler static specialization')
    extra = point + layout['positive']
    metaclass, ro, meta_ro = (extra + layout[k] for k in ('metaclass', 'ro', 'meta_ro'))
    require(header[0] == at(metaclass), 'class isa is not its own metaclass')
    pointers, local = [], set()
    def keep(word, ref):
        pointers.append(dict(offset=8 * word, ref=ref))
        local.add(word)
    def image(word, executable=False, nullable=True):
        if not words[word]:
            require(nullable, 'required class pointer is null')
            local.add(word)
            return
        keep(word, refs.encode(unslid(words[word]), executable=executable))
    def own(word, target_word, low=0):
        keep(word, dict(local=8 * target_word + low))
    empty = refs.encode(unslid(row['empty_cache']))
    # Prefix: layout string, heap destroyer, value witnesses. Swift never writes the layout-string slot of a class
    # whose descriptor has no layout string (initializeClassMetadataFromPattern; the allocator's earlier bytes stay
    # there) and nothing reads it: the record holds 0 there, as Apple's prespecialized classes do.
    for word in range(point - layout['negative'], point - 2):
        if word == point - 3 and not layout['layout_string']:
            words[word] = 0
        require(not words[word], 'class layout string or unknown prefix word')
        local.add(word)
    image(point - 2, executable=True, nullable=False)
    image(point - 1, nullable=False)
    # Header.
    own(point, metaclass)
    super_ref = reference(header[1])
    keep(point + 1, super_ref)
    keep(point + 2, empty); words[point + 3] = 0; local.add(point + 3)
    own(point + 4, ro, SWIFT_STABLE)
    local.update((point + 5, point + 6, point + 7))
    keep(point + 8, reference(header[8]))
    image(point + 9, executable=True)
    # Members.
    for word, role in member_roles(chain).items():
        index = point + word
        require(index < extra, 'class member outside the positive bounds')
        if role == 'argument':
            keep(index, reference(words[index]))
        elif role == 'offset':
            local.add(index)
        else:
            image(index, executable=role == 'function')
    for index in range(point + HEADER_WORDS, extra):
        if index not in local:
            require(not words[index], 'class member word has no ABI role')
            local.add(index)
    # Metaclass object: root metaclass, the superclass's metaclass, empty cache, its RO data.
    image(metaclass, nullable=False)
    meta_super = words[metaclass + 1]
    require(meta_super, 'metaclass has no superclass')
    if 'owned' in super_ref:
        delta = meta_super - header[1]
        require(0 < delta < 1 << 16 and delta % 8 == 0, 'superclass metaclass is outside its record')
        keep(metaclass + 1, dict(super_ref, addend=delta))
    else:
        image(metaclass + 1, nullable=False)
    keep(metaclass + 2, empty); words[metaclass + 3] = 0; local.add(metaclass + 3)
    own(metaclass + 4, meta_ro)
    # RO data: names stay null for the lazy class namer; the ivar list is relocated with the record.
    ivars = row.get('ivars') or []
    for base, meta in ((ro, False), (meta_ro, True)):
        flag = words[base] & 0xffffffff
        require(bool(flag & RO_META) == meta, 'class RO data has the wrong metaclass flag')
        local.update((base, base + 1))
        require(not words[base + 7], 'class RO data has a weak ivar layout')
        words[base + 3] = 0; local.add(base + 3)
        for field in (4, 5, 8):
            image(base + field)
        if meta:
            require(words[base + 2] == address, 'metaclass RO data does not name its class')
            own(base + 2, point)
            require(not words[base + 6], 'metaclass RO data has ivars')
            local.add(base + 6)
        else:
            require(not words[base + 2], 'class RO data has an ivar layout')
            local.add(base + 2)
            if ivars:
                require(words[base + 6] == row['ivar_list'], 'class RO ivar list differs from the capture')
                own(base + 6, total)
            else:
                require(not words[base + 6], 'class RO ivar list was not captured')
                local.add(base + 6)
        local.add(base + 7)
    for index in range(extra, total):
        if index not in local:
            require(not words[index], 'class extra data word has no ABI role')
            local.add(index)
    # Ivar list: entry offsets point at the metadata's field offset vector.
    if ivars:
        entsize, count = ivars[0] & 0xffffffff, ivars[0] >> 32
        require(entsize == IVAR_ENTRY and len(ivars) == 1 + 4 * count and count == layout['fields'],
                'class ivar list differs from the descriptor')
        vector = address + 8 * layout['field_offset']
        require(all(ivars[1 + 4 * i] == vector + 8 * i for i in range(count)),
                'class ivar offset is not its field offset slot')
        base = total
        words.extend(ivars)
        # Ivar names and type encodings are copied into the record, as Apple's prespecialized classes
        # carry their own: in the cache they can sit in coalesced strings that belong to no image section.
        strings, text = {}, bytearray()
        def copy(word):
            if not words[word]:
                local.add(word)
                return
            source = unslid(words[word])
            if source not in strings:
                strings[source] = len(text)
                text.extend(_c_string(read, source) + b'\0')
            keep(word, dict(local=8 * len(words) + strings[source]))
        for i in range(count):
            entry = base + 1 + 4 * i
            own(entry, point + layout['field_offset'] + i)
            copy(entry + 1)
            copy(entry + 2)
            local.add(entry + 3)
    else:
        text = b''
    data = bytearray(struct.pack(f'<{len(words)}Q', *words))
    for p in pointers:
        struct.pack_into('<Q', data, p['offset'], 0)
    data.extend(text + bytes(-len(text) % 8))
    return dict(name=row['name'], owner=row['owner'], record_kind='generic-class',
                key=[reference(p) for p in key], type_arguments=layout['type_arguments'],
                metadata_offset=point_bytes, data=data.hex(), pointers=pointers)


def check_record(read, ptr, metadata, *, empty_cache, descriptor=None, segment=None, written=None):
    """Readback of an installed class record: the unrealized form Objective-C realizes lazily.

    `read(address, size)` gives bytes and `ptr(address)` a relocated pointer of the cache being checked. A field offset
    global that does not hold the record's offset must lie in writable data (SEGMENT(address): its segment, when known)
    and be set by the registration table (WRITTEN: {address: offset}; none when not given).
    Returns a list of problems (empty when the record has Apple's prespecialized-class shape).
    """
    problems = []
    def check(condition, message):
        if not condition:
            problems.append(message)
    q = ptr
    words = [q(metadata + 8 * i) for i in range(HEADER_WORDS)]
    description = words[8]
    check(descriptor is None or description == descriptor, 'description differs from the key')
    try:
        layout = class_layout(read, description)
    except Refusal as error:
        return [f'descriptor: {error}']
    point = 8 * layout['negative']
    check(words[7] & 0xffffffff == 8 * (layout['negative'] + layout['positive']) and words[7] >> 32 == point,
          'class size or address point differs from the descriptor')
    extra = metadata + 8 * layout['positive']
    metaclass, ro, meta_ro = (extra + 8 * layout[k] for k in ('metaclass', 'ro', 'meta_ro'))
    check(words[0] == metaclass, 'isa is not the record metaclass')
    check(not words[5] & STATIC_SPECIALIZATION, 'class flags mark a static specialization')
    check(words[1] != 0, 'no superclass')
    check(words[2] == empty_cache and words[3] == 0, 'class cache is not the empty cache')
    check(words[4] == ro | SWIFT_STABLE, 'class data is not its RO data with the Swift bit (realized or foreign)')
    check(not q(metadata - point) if layout['negative'] >= 3 else True, 'layout string present')
    meta = [q(metaclass + 8 * i) for i in range(OBJC_CLASS_WORDS)]
    check(meta[2] == empty_cache and meta[3] == 0, 'metaclass cache is not the empty cache')
    check(meta[4] == meta_ro, 'metaclass data is not its RO data')
    superclass = words[1]
    if superclass:
        try:
            check(meta[1] == q(superclass), "metaclass superclass is not the superclass's metaclass")
            check(meta[0] == q(q(superclass)), "metaclass isa is not the superclass's root metaclass")
        except Exception as error:  # an unmapped superclass is reported, not raised
            problems.append(f'superclass unreadable: {error}')
    for base, is_meta in ((ro, False), (meta_ro, True)):
        flags = _u32(read, base)
        check(bool(flags & RO_META) == is_meta, 'RO metaclass flag differs')
        check(q(base + 24) == 0, 'RO name is set (lazy naming expects null)')
        check(q(base + 56) == 0, 'RO weak ivar layout is set')
        if is_meta:
            check(q(base + 16) == metadata, 'metaclass RO data does not name its class')
            check(q(base + 48) == 0, 'metaclass RO data has ivars')
        else:
            check(q(base + 16) == 0, 'class RO data has an ivar layout')
            size = struct.unpack('<I', bytes(read(base + 8, 4)))[0]
            check(size == _u32(read, metadata + 48), 'RO instance size differs from the metadata')
            ivars = q(base + 48)
            if ivars:
                entsize, count = struct.unpack('<II', bytes(read(ivars, 8)))
                check(entsize == IVAR_ENTRY and count == layout['fields'], 'ivar list differs from the descriptor')
                vector = metadata + 8 * layout['field_offset']
                for i in range(count if entsize == IVAR_ENTRY else 0):
                    check(q(ivars + 8 + IVAR_ENTRY * i) == vector + 8 * i,
                          'ivar offset is not its field offset slot')
    if layout['field_offset']:
        offsets = [struct.unpack('<Q', bytes(read(metadata + 8 * (layout['field_offset'] + i), 8)))[0]
                   for i in range(layout['fields'])]
        try:
            problems.extend(field_offset_writes(read, ptr, layout, offsets, segment or (lambda a: '__DATA'),
                                                written if written is not None else {})[1])
        except Refusal as error:
            problems.append(f'field offset globals: {error}')
    return problems


