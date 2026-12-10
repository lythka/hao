"""Read the native source tables at the existing Objective-C producer seam."""
import json
from pathlib import Path
import struct
from tempfile import TemporaryDirectory

from .exports import require
from .native_intake import _invoke
from .objc_tables import NameEntry, ObjCTable


def source_table(family, kind, description, fixture):
    """Project the native OTW1 writer fixture back into the producer's logical types."""
    magic, code, count, count_values, strings, address, base, size = struct.unpack_from('<4sIIIQQQQ', fixture)
    require(magic == b'OTW1' and code == ('selector', 'class', 'protocol').index(kind)+1 and
            (count, count_values, address, size) == tuple(description[k] for k in ('entries','owners','address','bytes')) and
            base == family.main.mappings[0].address, 'source writer fixture identity differs')
    at = 48
    entries = []
    for _ in range(count):
        offset, length = struct.unpack_from('<II', fixture, at)
        at += 8
        name = fixture[at:at+length]
        require(length and len(name) == length and fixture[at+length:at+length+1] == b'\0', 'source fixture name differs')
        entries.append(NameEntry(name, strings+offset))
        at += length+1
    require(len(fixture)-at == 14*count_values, 'source writer fixture owner extent differs')
    order = []
    if kind != 'selector':
        group = []
        previous = None
        for index, target, owner in struct.iter_unpack('<IQH', memoryview(fixture)[at:]):
            if index != previous:
                if previous is not None:
                    entry = entries[previous]
                    entries[previous] = NameEntry(entry.name, entry.address, tuple(group))
                require(index < len(entries) and not entries[index].objects, 'source writer fixture owner order differs')
                order.append(entries[index].name)
                group = []
                previous = index
            group.append((target, owner))
        require(previous is not None and len(order) == count, 'source writer fixture misses owners')
        entry = entries[previous]
        entries[previous] = NameEntry(entry.name, entry.address, tuple(group))

    # Python callers consume bucket iteration order as well as the writer's
    # distinct owner-group order. The checked source table already records the former.
    data = bytes(family.read(address, size))
    by_address = {e.address: e for e in entries}
    capacity, offsets = description['capacity'], description['offsets']
    bucket_entries = tuple(by_address[address+offset] for offset, in
                           struct.iter_unpack('<i', memoryview(data)[offsets:offsets+4*capacity]) if offset)
    require(len(bucket_entries) == count, 'source bucket count differs')
    object_order = tuple(order) if kind != 'selector' else tuple(e.name for e in bucket_entries)
    return ObjCTable(kind, address, data, capacity, bucket_entries, object_order)


class SwiftOwnerInputs:
    """The checked table bytes, contiguous value groups and occupied descriptor slots."""

    kinds = ('type', 'metadata', 'foreign')

    def __init__(self, out, records):
        self.records = records
        self.sources = {kind: (out/f'swift-{kind}.source').read_bytes() for kind in self.kinds}
        self.groups = {kind: (out/f'swift-{kind}.groups').read_bytes() for kind in self.kinds}
        self.aux = (out/'swift-descriptor.source').read_bytes()
        self.slots = (out/'swift-descriptor.slots').read_bytes()

    def table(self, kind):
        from .swift_refs import SwiftTable, hash_header
        data, record = self.sources[kind], self.records[kind]
        head = hash_header(data)
        groups = self.groups[kind]
        require(len(data) == record['bytes'] and len(data) >= head.byte_size and
                len(groups) == 4 * record['groups'] == 4 * head.occupied,
                'native Swift source extent differs')
        values = struct.iter_unpack('<QQQ', memoryview(data)[head.byte_size:])
        rows = tuple((pos, *value) for pos, value in zip(range(head.byte_size, len(data), 24), values))
        starts = [pos for pos, in struct.iter_unpack('<I', groups)]
        chains = tuple(tuple(range(first, end, 24)) for first, end in zip(starts, starts[1:]+[len(data)]))
        return SwiftTable(kind, record['address'], head, data, rows, chains)

    def descriptor_indexes(self, mapping):
        from .swift_refs import remap_descriptor_indexes
        record = self.records['descriptors']
        counts = {k: record[k] for k in ('descriptors', 'occupied')}
        require(len(self.aux) == counts['descriptors']*2 and len(self.slots) == counts['occupied']*4,
                'native Swift descriptor extent differs')
        entries = ((slot, struct.unpack_from('<H', self.aux, slot*2)[0])
                   for slot, in struct.iter_unpack('<I', self.slots))
        return record['address'], self.aux, remap_descriptor_indexes(self.aux, entries, mapping), counts


def read_original(worker, family, capture, capture_sha256, work, *, with_tables, with_swift=False):
    with TemporaryDirectory(dir=work) as scratch:
        out = Path(scratch) / 'source'
        kinds = ('selector', 'class', 'protocol')
        expected = {'source-objc.json'}
        if with_tables:
            expected.update(k+'.input' for k in kinds)
        if with_swift:
            expected.update(f'swift-{k}.{suffix}' for k in SwiftOwnerInputs.kinds for suffix in ('groups', 'source'))
            expected.update(('swift-descriptor.slots', 'swift-descriptor.source'))
        request = {'operation':'objc-source', 'capture':str(Path(capture).resolve()), 'capture-sha256':capture_sha256,
                   'fixtures':int(with_tables), 'out':str(out)}
        if with_swift:
            request['swift-owners'] = 1
        _invoke(worker, out, request, expected)
        doc = json.loads((out/'source-objc.json').read_bytes())
        tables = {k:source_table(family, k, doc['tables'][k], (out/(k+'.input')).read_bytes())
                  for k in kinds} if with_tables else {}
        original = (doc['base'], doc['root'], tuple(doc['fields']), tables,
                tuple(tuple(row) for row in doc['rows']), doc['order'])
        return (original, SwiftOwnerInputs(out, doc['swift'])) if with_swift else original
