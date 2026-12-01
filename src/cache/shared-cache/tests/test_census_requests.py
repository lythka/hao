import struct
import sys
import unittest
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'src'))
from dyld_rebuild.census_requests import Builder, Drop, rebased  # noqa: E402
from dyld_rebuild.exports import Refusal  # noqa: E402
from dyld_rebuild.metadata_graph import MetadataGraph  # noqa: E402

BASE = 0x7ff800000000


class Refs:
    """Sections as (start, end, image, uuid); the stock map may place an image elsewhere."""
    def __init__(self, sections):
        self.sections = sections

    def encode(self, address):
        for start, end, image, uuid in self.sections:
            if start <= address < end:
                return dict(image=image, segment='__DATA_CONST', section='__const', image_uuid=uuid,
                            offset=address - start, executable=False)
        raise Refusal('Swift reference has no image section')

    def decode(self, ref):
        for start, end, image, uuid in self.sections:
            if image == ref['image']:
                if uuid != ref['image_uuid']:
                    raise Refusal('different build')
                return start + ref['offset']
        raise KeyError(ref['image'])


class Memory:
    def __init__(self):
        self.bytes = {}

    def put(self, address, data):
        for i, b in enumerate(data):
            self.bytes[address + i] = b

    def read(self, address, size):
        return bytes(self.bytes.get(address + i, 0) for i in range(size))


class Family:
    def __init__(self):
        self.memory = Memory()
        self.read = self.memory.read
        self.main = type('Main', (), {'mappings': [type('M', (), {'address': BASE})()]})()


def descriptor(memory, address, params, kind=17):
    memory.put(address, struct.pack('<I', 0x80 | kind))
    memory.put(address + 36, struct.pack('<4H', params, params, params * 2, 0))


def metadata(memory, address, kind, descriptor_address):
    memory.put(address, struct.pack('<QQ', kind, (descriptor_address - BASE) | (3 << 40)))


class Census:
    def __init__(self, requests, slide=0):
        self.requests, self.slide = requests, slide
        self.made = {r['metadata']: i for i, r in enumerate(requests)}

    def where(self, x):
        return 'cache' if BASE <= x < BASE + 0x10000000 else 'heap'


class CensusRequestsTests(unittest.TestCase):
    def setUp(self):
        # Apple's image A in both (moved by 0x1000 in stock); provider P only in the installed family.
        self.installed, self.stock = Family(), Family()
        a_i, a_s, p_i = BASE + 0x10000, BASE + 0x11000, BASE + 0x20000
        refs_i = Refs([(a_i, a_i + 0x1000, '/A', 'aa'), (p_i, p_i + 0x1000, '/P', 'p1')])
        refs_s = Refs([(a_s, a_s + 0x1000, '/A', 'aa'), (BASE + 0x30000, BASE + 0x31000, '/P', 'p0')])
        for family, a in ((self.installed, a_i), (self.stock, a_s)):
            descriptor(family.memory, a + 0x100, 2)            # Pair<T, U>
            descriptor(family.memory, a + 0x200, 1)            # Box<T>
            descriptor(family.memory, a + 0x300, 0, kind=17)   # Int's descriptor (not generic)
            metadata(family.memory, a + 0x400, 0x200, a + 0x300)   # Int metadata
        descriptor(self.installed.memory, p_i + 0x100, 1)
        self.graph = MetadataGraph()
        self.builder = Builder(self.graph, self.installed, self.stock, refs_i, refs_s)
        self.builder.ibase, self.builder.table = BASE, {}
        self.a, self.p = a_i, p_i

    def test_rebased_strips_delta_bits(self):
        self.assertEqual(rebased(0x00000405187f2064, BASE), BASE + 0x5187f2064)
        self.assertEqual(rebased(0, BASE), 0)
        self.assertEqual(rebased((7 << 40) | 0x1234, BASE), BASE + 0x1234)

    def test_root_with_static_and_traced_arguments(self):
        heap = 0x600000001000
        requests = [dict(entry='generic', descriptor=self.a + 0x200, arguments=[self.a + 0x400, 0x7777],
                         metadata=heap),                                   # Box<Int>, a witness table after it
                    dict(entry='generic', descriptor=self.a + 0x100, arguments=[heap, self.a + 0x400, 1, 2],
                         metadata=0x600000002000)]                         # Pair<Box<Int>, Int>
        self.builder.census = Census(requests)
        root = self.builder.generic(1)
        node = self.graph.document['constructors'][root]
        self.assertEqual(node['descriptor']['image'], '/A')
        self.assertEqual(node['descriptor']['offset'], 0x100)
        self.assertEqual(len(node['arguments']), 2)                        # witness tables are not arguments
        inner = self.graph.document['constructors'][node['arguments'][0]]
        self.assertEqual(inner['operation'], 'generic')
        static = self.graph.document['constructors'][node['arguments'][1]]
        self.assertEqual((static['operation'], static['metadata']['offset']), ('reference', 0x400))
        self.assertEqual(self.builder.loads, {'/A'})

    def test_provider_and_unknown_heap_are_dropped(self):
        self.builder.census = Census([dict(entry='generic', descriptor=self.p + 0x100, arguments=[self.a + 0x400],
                                           metadata=0x600000003000)])
        with self.assertRaisesRegex(Drop, 'not in the stock cache'):
            self.builder.generic(0)
        self.builder.census = Census([dict(entry='generic', descriptor=self.a + 0x200, arguments=[0x600000009000],
                                           metadata=0x600000004000)])
        with self.assertRaisesRegex(Drop, 'not made by a traced generic request'):
            self.builder.generic(0)

    def test_table_record_argument_is_rebuilt_from_its_key(self):
        record = 0x0f000000                                    # a catalog record: no image section
        self.builder.table = {record: (self.a + 0x200 - BASE, self.a + 0x400 - BASE, 0x55)}
        self.builder.census = Census([dict(entry='generic', descriptor=self.a + 0x200,
                                           arguments=[BASE + record, 0x9], metadata=0x600000005000)])
        root = self.builder.generic(0)
        argument = self.graph.document['constructors'][self.graph.document['constructors'][root]['arguments'][0]]
        self.assertEqual(argument['operation'], 'generic')
        self.assertEqual(argument['descriptor']['offset'], 0x200)

    def test_kind_mismatch_is_dropped(self):
        self.stock.memory.put(self.a + 0x1000 + 0x400, struct.pack('<Q', 0x201))
        self.builder.census = Census([dict(entry='generic', descriptor=self.a + 0x200, arguments=[self.a + 0x400],
                                           metadata=0x600000006000)])
        with self.assertRaisesRegex(Drop, 'kind differs'):
            self.builder.generic(0)


    def test_other_kinds_are_named_for_the_worker(self):
        from dyld_rebuild.census_requests import Namer
        a = self.a
        builder = Builder(self.graph, self.installed, self.stock, self.builder.irefs, self.builder.srefs, 'all')
        builder.ibase, builder.table = BASE, {}
        names = {a + 0x400: '_$sSiN', a + 0x200: '_$s3Box1BVMn', a + 0x100: '_$s4Pair1PVMn', a + 0x500: '_$ss5ErrorMp'}
        builder.namer.symbols = {'/A': names}
        for d in (a + 0x100, a + 0x200):          # top-level descriptors: parent word 0
            self.installed.memory.put(d + 4, struct.pack('<i', 0))
        heap = 0x600000001000
        requests = [dict(entry='generic', descriptor=a + 0x200, arguments=[a + 0x400], metadata=heap),
                    dict(entry='tuple', descriptor=0, arguments=[heap, a + 0x400], metadata=heap + 0x100),
                    dict(entry='metatype', arguments=[heap + 0x100], metadata=heap + 0x200),
                    dict(entry='existential', constraint=1, arguments=[0, a + 0x500], metadata=heap + 0x300),
                    dict(entry='tuple', descriptor=0x7000, arguments=[a + 0x400, a + 0x400], metadata=heap + 0x400),
                    dict(entry='generic', descriptor=a + 0x100, arguments=[heap + 0x100, heap + 0x300, 7],
                         metadata=heap + 0x500)]
        builder.census = Census(requests)
        n = builder.namer
        self.assertEqual(n.name(heap), '3Box1BVySiG')
        self.assertEqual(n.name(heap + 0x100), '3Box1BVySiG_Sit')
        self.assertEqual(n.name(heap + 0x200), '3Box1BVySiG_Sitm')
        self.assertEqual(n.name(heap + 0x300), 's5Error_p')
        self.assertIsNone(n.name(heap + 0x400))                  # labeled tuple: labels are not in the trace
        root = builder.generic(5)
        args = self.graph.document['constructors'][root]['arguments']
        self.assertEqual([self.graph.document['constructors'][x].get('name') for x in args],
                         ['3Box1BVySiG_Sit', 's5Error_p'])


if __name__ == '__main__':
    unittest.main()
