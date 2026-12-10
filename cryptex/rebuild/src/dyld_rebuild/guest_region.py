"""The guest-record region of a cache family and the provider header v2 that points to it.

Guest-dependent Swift metadata records (hao-runtime graph format v2, include/hao/swmd_graph.h) ship inside the
shared-cache family. The region is one read-only reservation: a header, the UUIDs of every native image an entry
references, an index sorted by app identity (guest UUID, cdhash, hash type) and the entries. Each entry is a graph
v2 blob bound to its app only: its generator, cache and Swift UUIDs are zero, because the region, being inside the
family, binds them. libhao finds the region through the provider header in the witness runtime's data and reads only
its own app's entry. The runtime re-validates every entry and every record before using it.

Every integer is little-endian; offsets in the region are from its first byte."""
import struct

from .exports import require

PROVIDER_MAGIC = 0x315056444d535748
PROVIDER_VERSION = 3
PROVIDER_SIZE = 48
PROVIDER_V2_SIZE = 40                           # still read: families built before the miss hook
PROVIDER = struct.Struct('<QIIQQQQ')           # magic, version, size, head, region_offset, region_size, miss

REGION_MAGIC = b'HAOSWRG\0'
REGION_VERSION = 1
RECORD_VERSION = 2                              # graph v2 (include/hao/swmd_graph.h)
# Graph v3 = v2 plus parameter packs (hao-runtime docs/swift-metadata.md, "Parameter packs"): an entry holding a pack record is version 3, and so is a
# region holding such an entry; anything else stays version 2, byte for byte.
RECORD_VERSION_PACKS = 3
RECORD_VERSIONS = (RECORD_VERSION, RECORD_VERSION_PACKS)
LAYOUT_CONTRACT = 1
HEADER = struct.Struct('<8sIIIIIIQQQQ')         # 64 bytes
INDEX = struct.Struct('<16s20sIIIQQQ')          # 72 bytes
REGION_MAX = 64 << 20
ENTRY_MAX = 16 << 20
ENTRY_OBJECTS_MAX = 32768
ALIGN = 16

GRAPH_MAGIC = b'HAOSWMD\0'
GRAPH_HEADER = 192
# Graph v2 header fields an entry fixes (pack layout: magic, version, header size, then the identity block).
GUEST, GENERATOR, CACHE, SWIFT = 16, 32, 48, 64
CDHASH, HASH_TYPE, RECORDS, FILE_SIZE, PAYLOAD_HASH = 80, 100, 104, 112, 120
PROVIDER_OFFSET = 144


SIDECAR_MAGIC = b'HAOCACHE'
SIDECAR_VERSION = 1
SIDECAR = struct.Struct('<8sII16sQQ')          # magic, version, size, cache UUID, provider offset, reserved: 48 bytes
# Not named dyld_shared_cache_x86_64*: many tools take every such file for a cache file. Installed beside the cache
# by patches/golden-gate-shared-cache fold.replace_cache.
SIDECAR_NAME = 'hao-cache-provider'


def sidecar(cache_uuid, provider_offset):
    """The family sidecar beside the cache file: which cache it belongs to and where its provider header is
    (contract 3a, "Finding the provider"). libhao re-validates the header it names."""
    require(len(cache_uuid) == 16 and cache_uuid != bytes(16), 'sidecar needs the cache UUID')
    require(provider_offset and provider_offset % 8 == 0, 'provider offset missing or unaligned')
    return SIDECAR.pack(SIDECAR_MAGIC, SIDECAR_VERSION, SIDECAR.size, bytes(cache_uuid), provider_offset, 0)


def read_sidecar(data):
    """(cache UUID, provider offset) of a family sidecar; refuses anything else."""
    require(len(data) == SIDECAR.size, 'sidecar size differs')
    magic, version, size, cache_uuid, offset, reserved = SIDECAR.unpack(data)
    require((magic, version, size, reserved) == (SIDECAR_MAGIC, SIDECAR_VERSION, SIDECAR.size, 0), 'not a family sidecar')
    require(cache_uuid != bytes(16) and offset and offset % 8 == 0, 'sidecar fields invalid')
    return cache_uuid, offset


def family_provider(read, base, provider_offset):
    """Check a built family's provider header v2 and its region through READ(address, size), BASE the cache's
    main mapping address: the header at BASE + PROVIDER_OFFSET and, if it names one, the region parse. Returns
    (region_offset, region_size, entries)."""
    region_offset, region_size = read_provider_header(read(base + provider_offset, PROVIDER_SIZE))
    entries = 0
    if region_offset:
        entries = len(read_region(read(base + region_offset, region_size))['entries'])
    return region_offset, region_size, entries


# The region as its own file (owner 2026-12-05: guest records outside the cryptex, so adding coverage is one file, no
# cryptex rebuild): a 32-byte header binding it to one cache (its offsets name that cache's objects), then the region.
FILE_MAGIC = b'HAOREGF\0'
FILE_VERSION = 1
FILE_HEADER = struct.Struct('<8sII16s')        # magic, version, header size, cache UUID: 32 bytes


def region_file(cache_uuid, region):
    """The region file for the cache CACHE_UUID (16 bytes)."""
    require(len(cache_uuid) == 16 and cache_uuid != bytes(16), 'region file needs the cache UUID')
    read_region(region)
    return FILE_HEADER.pack(FILE_MAGIC, FILE_VERSION, FILE_HEADER.size, bytes(cache_uuid)) + region


def read_region_file(data):
    """(cache UUID, read_region view) of a region file; refuses anything else."""
    require(len(data) >= FILE_HEADER.size, 'region file truncated')
    magic, version, size, cache_uuid = FILE_HEADER.unpack_from(data)
    require((magic, version, size) == (FILE_MAGIC, FILE_VERSION, FILE_HEADER.size) and cache_uuid != bytes(16),
            'not a region file')
    return cache_uuid, read_region(data[FILE_HEADER.size:])


def fnv1a64(data, skip=None):
    """FNV-1a 64 (a corruption check, not a cryptographic one); bytes in `skip` (start, end) count as zero."""
    value = 14695981039346656037
    for i, byte in enumerate(data):
        if skip and skip[0] <= i < skip[1]:
            byte = 0
        value = ((value ^ byte) * 1099511628211) & 0xffffffffffffffff
    return value


def provider_header(region_offset=0, region_size=0):
    """The 48 bytes of a provider header v3 as the cache file holds them (head and miss hook 0: the runtime
    stores them in its own process, hao-runtime include/hao/swmd_provider.h)."""
    require(bool(region_offset) == bool(region_size), 'region offset and size are both set or both zero')
    require(region_offset % ALIGN == 0 and region_size <= REGION_MAX, 'region offset unaligned or region too large')
    return PROVIDER.pack(PROVIDER_MAGIC, PROVIDER_VERSION, PROVIDER_SIZE, 0, region_offset, region_size, 0)


def read_provider_header(data):
    """(region_offset, region_size) of a provider header v3, or v2 (a family built before the miss hook);
    refuses any other header."""
    require(len(data) >= PROVIDER_V2_SIZE, 'provider header truncated')
    magic, version, size, head, offset, length, miss = PROVIDER.unpack_from(data.ljust(PROVIDER_SIZE, b'\0'))
    require(magic == PROVIDER_MAGIC and (version, size) in ((2, PROVIDER_V2_SIZE), (PROVIDER_VERSION, PROVIDER_SIZE)),
            'not a provider header v2 or v3')
    require(len(data) >= size, 'provider header truncated')
    require(head == 0, 'provider header carries a published map')
    require(version == 2 or miss == 0, 'provider header carries a miss hook')
    require(bool(offset) == bool(length) and offset % ALIGN == 0 and length <= REGION_MAX, 'provider region fields invalid')
    return offset, length


def _entry_identity(blob):
    """(guest UUID, cdhash, hash type) of a region entry, after checking the fields the region fixes."""
    require(len(blob) >= GRAPH_HEADER and len(blob) <= ENTRY_MAX, 'entry size outside the graph limits')
    magic, version, header_size = struct.unpack_from('<8sII', blob)
    require(magic == GRAPH_MAGIC and version in RECORD_VERSIONS and header_size == GRAPH_HEADER,
            'entry is not a graph v2 or v3 blob')
    require(blob[GENERATOR:GUEST + 64] == bytes(48), 'entry binds a generator, cache or Swift UUID')
    records, = struct.unpack_from('<I', blob, RECORDS)
    file_size, payload_hash = struct.unpack_from('<QQ', blob, FILE_SIZE)
    provider_offset, = struct.unpack_from('<Q', blob, PROVIDER_OFFSET)
    require(records <= ENTRY_OBJECTS_MAX and file_size == len(blob) and provider_offset == 0, 'entry header fields invalid')
    require(payload_hash == fnv1a64(blob, (PAYLOAD_HASH, PAYLOAD_HASH + 8)), 'entry payload hash differs')
    guest = bytes(blob[GUEST:GUEST + 16]); cdhash = bytes(blob[CDHASH:CDHASH + 20])
    hash_type, = struct.unpack_from('<I', blob, HASH_TYPE)
    require(guest != bytes(16) and cdhash != bytes(20) and hash_type, 'entry has no app identity')
    return guest, cdhash, hash_type


def entry_from_file(blob):
    """A graph v2 `.swmd` file's bytes as a region entry, for comparison and tests: the source's header is validated
    first (version, header size, file size, record limit, a complete identity block, its payload hash; NOT the graph's
    object tables, references or relocations, which admission validates in full), then the generator,
    cache and Swift UUIDs and the provider offset are cleared and the payload hash recomputed. The records are
    unchanged, which is exactly why a converted file must never go into a family build: its cache references are
    offsets into the family it was packed for. Entries in a family come only from records resolved for that family."""
    blob = bytearray(blob)
    require(len(blob) >= GRAPH_HEADER and len(blob) <= ENTRY_MAX, 'graph file size outside the graph limits')
    magic, version, header_size = struct.unpack_from('<8sII', blob)
    require((magic, version, header_size) == (GRAPH_MAGIC, RECORD_VERSION, GRAPH_HEADER), 'not a graph v2 file')
    records, = struct.unpack_from('<I', blob, RECORDS)
    file_size, payload_hash = struct.unpack_from('<QQ', blob, FILE_SIZE)
    require(records <= ENTRY_OBJECTS_MAX and file_size == len(blob), 'graph file header fields invalid')
    for start in (GUEST, GENERATOR, CACHE, SWIFT):
        require(bytes(blob[start:start + 16]) != bytes(16), 'graph file identity block incomplete')
    require(bytes(blob[CDHASH:CDHASH + 20]) != bytes(20) and struct.unpack_from('<I', blob, HASH_TYPE)[0],
            'graph file has no code identity')
    require(payload_hash == fnv1a64(blob, (PAYLOAD_HASH, PAYLOAD_HASH + 8)), 'graph file payload hash differs')
    blob[GENERATOR:GUEST + 64] = bytes(48)
    struct.pack_into('<Q', blob, PROVIDER_OFFSET, 0)
    struct.pack_into('<Q', blob, PAYLOAD_HASH, 0)
    struct.pack_into('<Q', blob, PAYLOAD_HASH, fnv1a64(blob))
    _entry_identity(blob)
    return bytes(blob)


def _align(value):
    return (value + ALIGN - 1) // ALIGN * ALIGN


def build_region(entries, native_images):
    """The region's bytes. ENTRIES: graph v2 or v3 entry blobs (guest_records.entry); NATIVE_IMAGES: the 16-byte UUIDs of every
    native image the entries reference. Deterministic: the same inputs give the same bytes in any order."""
    images = sorted(set(bytes(u) for u in native_images))
    require(all(len(u) == 16 for u in images), 'native image UUIDs are 16 bytes')
    rows = sorted((_entry_identity(b), bytes(b)) for b in entries)
    record_version = max((struct.unpack_from('<I', b, 8)[0] for _, b in rows), default=RECORD_VERSION)
    keys = [identity for identity, _ in rows]
    require(len(set(keys)) == len(keys), 'two entries for one app identity')
    images_offset = HEADER.size
    index_offset = _align(images_offset + 16 * len(images))
    cursor = _align(index_offset + INDEX.size * len(rows))
    index, body = [], bytearray()
    for (guest, cdhash, hash_type), blob in rows:
        offset = cursor + len(body)
        index.append(INDEX.pack(guest, cdhash, hash_type, 0, 0, offset, len(blob), fnv1a64(blob)))
        body += blob + bytes(_align(len(blob)) - len(blob))
    size = cursor + len(body)
    require(size <= REGION_MAX, 'guest-record region exceeds 64 MiB')
    region = bytearray(size)
    region[images_offset:images_offset + 16 * len(images)] = b''.join(images)
    region[index_offset:index_offset + INDEX.size * len(rows)] = b''.join(index)
    region[cursor:] = body
    HEADER.pack_into(region, 0, REGION_MAGIC, REGION_VERSION, record_version, HEADER.size, LAYOUT_CONTRACT,
                     len(images), len(rows), images_offset, index_offset, size, 0)
    struct.pack_into('<Q', region, 56, fnv1a64(bytes(region[:cursor]), (56, 64)))
    return bytes(region)


def read_region(data):
    """Check a region as the runtime will (contract 3a) and return its native images and entries by app identity."""
    require(len(data) >= HEADER.size, 'region truncated')
    (magic, version, record_version, header_size, layout, image_count, entry_count, images_offset, index_offset,
     size, region_hash) = HEADER.unpack_from(data)
    require(magic == REGION_MAGIC and record_version in RECORD_VERSIONS and (version, header_size, layout) ==
            (REGION_VERSION, HEADER.size, LAYOUT_CONTRACT), 'not a guest-record region this reader knows')
    require(size == len(data) and size <= REGION_MAX, 'region size differs')
    require(images_offset == HEADER.size and index_offset % ALIGN == 0 and
            images_offset + 16 * image_count <= index_offset and index_offset + INDEX.size * entry_count <= size,
            'region tables out of bounds')
    entries_start = _align(index_offset + INDEX.size * entry_count)
    require(region_hash == fnv1a64(data[:entries_start], (56, 64)), 'region hash differs')
    images = [bytes(data[images_offset + 16 * i:images_offset + 16 * i + 16]) for i in range(image_count)]
    require(images == sorted(set(images)), 'native image table not sorted and unique')
    result, previous, end = {}, None, entries_start
    for i in range(entry_count):
        guest, cdhash, hash_type, guests, reserved, offset, length, entry_hash = INDEX.unpack_from(data, index_offset + INDEX.size * i)
        key = (guest, cdhash, hash_type)
        require(previous is None or key > previous, 'index not sorted and unique')
        require(guests == 0 and reserved == 0, 'index entry lists guest images (not in region v1)')
        require(offset % ALIGN == 0 and offset >= end and length <= ENTRY_MAX and offset + length <= size,
                'entry out of bounds or overlapping')
        blob = bytes(data[offset:offset + length])
        require(fnv1a64(blob) == entry_hash, 'entry hash differs')
        require(_entry_identity(blob) == key, 'entry identity differs from its index row')
        require(struct.unpack_from('<I', blob, 8)[0] <= record_version, 'entry version above the region record version')
        result[key] = blob
        previous, end = key, offset + length
    return dict(images=images, entries=result)
