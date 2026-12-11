"""capture_dag: the compiler's stitching graph text (type-14 requests).
python3.14 -I -B -m unittest discover -s src/cache/shaders/tests

The kernel-graph tests come with the parser from the shader-cache capture work; the function-graph and request
tests cover the form 27's Metal sends for a public MTLFunctionStitchingGraph."""
from pathlib import Path
import struct
import sys
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'lib'))
import capture_dag


GRAPH = '''DAGS { kernelName { KERNEL;
NODE(first) : FUNCTION(neutral), BUILTIN(THREAD_POSITION_IN_GRID), *BUFFER_ADDR(BUFFER(CONSTANT, 0), 16);
NODE(leave) : EARLY_RETURN, NODE(first);
NODE(last) : FUNCTION(write), TEXTURE(1), SAMPLER(2), NODE(first), *NODE(leave);
} }'''

# 27's text for stitch.metal's graph (metal adapter test, case stitch): mulf(addf(a, b), c)
FUNCTION_GRAPH = '''DAGS {
stitched {
NODE(node_0) : FUNCTION(addf), INPUT(0), INPUT(1);
OUTPUT(node_output) : FUNCTION(mulf), NODE(node_0), INPUT(2);
}
}
'''


class KernelGraphs(unittest.TestCase):
    def test_recovers_kernel_and_explicit_control_flow_without_name_inference(self):
        graph = capture_dag.recover(b' gad' + GRAPH.encode() + b'\0retained binary inputs')[0]
        self.assertEqual(graph['graphClass'], 'MTLFunctionStitchingGraphSPI')
        self.assertEqual(graph['records'][1], dict(node='early-return', condition=0, controlDependencies=[]))
        self.assertEqual(graph['records'][2]['controlDependencies'], [1])
        self.assertEqual(graph['records'][2]['arguments'][-1], 0)
        self.assertEqual(graph['records'][4], dict(node='buffer-address', bindIndex=0, byteOffset=16, dereference=True))
        changed = GRAPH.replace('neutral', '_ci_early_out').replace(
            'NODE(leave) : EARLY_RETURN, NODE(first);', '').replace(', *NODE(leave)', '')
        graph = capture_dag.Parser(changed).graphs()[0]
        self.assertFalse(any(row['node'] == 'early-return' for row in graph['records']))
        self.assertTrue(all('isEarlyReturn' not in row for row in graph['records']))

    def test_unknown_and_malformed_constructs_stay_unsupported(self):
        for text in (GRAPH.replace('CONSTANT', 'DEVICE'), GRAPH.replace('EARLY_RETURN', 'UNKNOWN'),
                     GRAPH.replace('NODE(first);', 'NODE(absent);'), GRAPH.replace('NODE(first);', 'NODE(leave);'),
                     GRAPH + 'unexpected', GRAPH.replace('neutral', '"quoted"'),
                     GRAPH.replace('NODE(first);', 'NODE(NODE(first));'), GRAPH.replace('INPUT', 'x').replace(
                         'TEXTURE(1)', 'INPUT(1)')):
            with self.subTest(text=text), self.assertRaises(capture_dag.UnsupportedDAG):
                capture_dag.Parser(text).graphs()
        for data in (b' gad' + GRAPH.encode(), b'bad' + GRAPH.encode() + b'\0'):
            with self.assertRaises(capture_dag.UnsupportedDAG):
                capture_dag.recover(data)


class FunctionGraphs(unittest.TestCase):
    def test_inputs_and_output(self):
        g = capture_dag.Parser(FUNCTION_GRAPH).graphs()[0]
        self.assertEqual(g['graphClass'], 'MTLFunctionStitchingGraph')
        self.assertEqual(g['functionName'], 'stitched')
        r = g['records']
        self.assertEqual(r[g['outputNode']]['name'], 'mulf')
        self.assertEqual([r[i]['name'] for i in g['nodes']], ['addf'])
        self.assertEqual([r[a] for a in r[0]['arguments']], [dict(node='input', argumentIndex=0),
                                                             dict(node='input', argumentIndex=1)])
        self.assertEqual(r[1]['arguments'][0], 0)                       # NODE(node_0)
        self.assertEqual(r[r[1]['arguments'][1]], dict(node='input', argumentIndex=2))

    def test_output_rules(self):
        for text in (FUNCTION_GRAPH.replace('OUTPUT(node_output)', 'NODE(node_output)'),        # no output
                     FUNCTION_GRAPH.replace('NODE(node_0) :', 'OUTPUT(node_0) :'),              # two outputs
                     FUNCTION_GRAPH.replace('stitched {', 'stitched { KERNEL;')):               # output in a kernel
            with self.subTest(text=text), self.assertRaises(capture_dag.UnsupportedDAG):
                capture_dag.Parser(text).graphs()

    def test_reads_the_graph_of_a_27_request(self):
        """27's type-14 framing: the graph text, then binary records (module count, hashes, bitcode, ...)."""
        req = (b' gad' + FUNCTION_GRAPH.encode() + b'\0' + b'fmun' + struct.pack('<I', 1) + b'sahb' + bytes(32) +
               b'ctib' + struct.pack('<I', 4) + b'BC\xc0\xde' + b'smun' + struct.pack('<I', 1))
        g = capture_dag.recover(req)[0]
        self.assertEqual((g['functionName'], g['graphClass']), ('stitched', 'MTLFunctionStitchingGraph'))


if __name__ == '__main__':
    unittest.main()
