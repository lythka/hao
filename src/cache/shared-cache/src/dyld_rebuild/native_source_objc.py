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


def read_original(worker, family, capture, capture_sha256, work, *, with_tables):
    with TemporaryDirectory(dir=work) as scratch:
        out = Path(scratch) / 'source'
        kinds = ('selector', 'class', 'protocol')
        expected = {'source-objc.json'}
        if with_tables:
            expected.update(k+'.input' for k in kinds)
        request = {'operation':'objc-source', 'capture':str(Path(capture).resolve()), 'capture-sha256':capture_sha256,
                   'fixtures':int(with_tables), 'out':str(out)}
        _invoke(worker, out, request, expected)
        doc = json.loads((out/'source-objc.json').read_bytes())
        tables = {k:source_table(family, k, doc['tables'][k], (out/(k+'.input')).read_bytes())
                  for k in kinds} if with_tables else {}
        return (doc['base'], doc['root'], tuple(doc['fields']), tables,
                tuple(tuple(row) for row in doc['rows']), doc['order'])
