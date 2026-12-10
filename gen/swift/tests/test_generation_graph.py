import sys
import unittest
from pathlib import Path

LIB = Path(__file__).resolve().parents[1] / 'lib'
sys.path.insert(0, str(LIB))
from generation_graph import plan, sources  # noqa: E402

OWNERS = {'Swift': ['/usr/lib/swift/libswiftCore.dylib'], 'SwiftUI': ['/S/SwiftUI']}


def node(kind, *children, **fields):
    return dict(kind=kind, children=list(children), **fields)


def nominal(module, name, kind='Structure'):
    return node(kind, node('Module', text=module), node('Identifier', text=name))


def bound(mangled, base, *args):
    return node('Type', node('BoundGenericStructure', node('Type', base), node('TypeList', *args)),
                mangled=mangled, display=mangled)


class SourcesTests(unittest.TestCase):
    def test_type_references_are_sources(self):
        data = dict(fields=[dict(mangled='F', properties=[dict(mangled='P')])], associated_types=[],
                    conformances=[], type_references=[dict(mangled='SaySiG', state='decoded'),
                                                       dict(state='symbolic', type='opaque')])
        rows = sources(data)
        self.assertEqual([r['source'] for r in rows],
                         ['fields/0', 'fields/0/properties/0', 'type_references/0', 'type_references/1'])
        self.assertEqual(rows[2]['name'], 'SaySiG')
        self.assertIsNone(rows[3]['name'])

    def test_prefix_and_old_inventories(self):
        data = dict(fields=[], associated_types=[], conformances=[dict(mangled='C')])
        self.assertEqual(sources(data, 'cache:/S/SwiftUI/'),
                         [dict(source='cache:/S/SwiftUI/conformances/0', name='C')])

    def test_plan_requests_concrete_instantiations_of_cache_modules(self):
        array = bound('SaySiG', nominal('Swift', 'Array'), node('Type', nominal('Swift', 'Int')))
        guest = bound('Say3App1TVG', nominal('Swift', 'Array'), node('Type', nominal('App', 'T')))
        generic = bound('SayxG', nominal('Swift', 'Array'),
                        node('Type', node('DependentGenericParamType', node('Index', index=0))))
        rows = [dict(source='type_references/0', name='SaySiG'), dict(source='type_references/1', name='Say3App1TVG'),
                dict(source='type_references/2', name='SayxG'), dict(source='type_references/3', name=None)]
        trees = {'SaySiG': dict(tree=array), 'Say3App1TVG': dict(tree=guest), 'SayxG': dict(tree=generic)}
        document, report = plan(rows, trees, OWNERS, dict(records=[dict(name='SaySiG')]))
        states = {r['name']: r for r in report['entries']}
        self.assertEqual(states['SaySiG']['state'], 'runtime_generation_candidate')
        self.assertTrue(states['SaySiG']['existing_catalog_name'])
        self.assertEqual(states['Say3App1TVG']['state'], 'requires_non_cache_image')
        self.assertEqual(states['SayxG']['state'], 'requires_generic_or_opaque_context')
        self.assertEqual(len(report['source_failures']), 1)
        self.assertEqual([r['name'] for r in document['requests'] if 'constructor' in r], ['SaySiG'])


if __name__ == '__main__':
    unittest.main()
