"""Recover function stitching graphs from a saved Metal compiler DAG request (a type-14 request).

The request starts with the tag 'dag ' and the compiler's graph as NUL-terminated text; this reads that text, not the
original Objective-C class names. Two forms are read: a kernel graph (CoreImage's, MTLFunctionStitchingGraphSPI:
"KERNEL;", builtins, buffer addresses, textures, samplers, early returns) and a function graph (the public
MTLFunctionStitchingGraph: "INPUT(n)" arguments and one "OUTPUT(...)" node). The records are what capture-replay.m
(captureStitchingGraph) rebuilds. Only the observed grammar is supported; unknown constructs are refused.
"""
import re


class UnsupportedDAG(ValueError):
    pass


class Parser:
    token = re.compile(r'\s*([A-Za-z_][A-Za-z0-9_.$]*|[0-9]+|[{}(),:;*])')

    def __init__(self, text):
        self.tokens = []
        at = 0
        while at < len(text.rstrip()):
            match = self.token.match(text, at)
            if not match:
                raise UnsupportedDAG('unrecognized compiler DAG token at byte '+str(at))
            self.tokens.append(match[1]); at = match.end()
        self.at = 0

    def pop(self, expected=None):
        if self.at == len(self.tokens):
            raise UnsupportedDAG('truncated compiler DAG')
        value = self.tokens[self.at]; self.at += 1
        if expected is not None and value != expected:
            raise UnsupportedDAG('expected '+expected+', found '+value)
        return value

    def peek(self):
        return self.tokens[self.at] if self.at < len(self.tokens) else ''

    def expression(self):
        kind = self.pop()
        if kind == '*':
            return ('*', [self.expression()])
        if kind.isdecimal():
            return int(kind)
        if self.peek() != '(':
            return kind
        self.pop('('); arguments = []
        if self.peek() != ')':
            arguments.append(self.expression())
            while self.peek() == ',':
                self.pop(','); arguments.append(self.expression())
        self.pop(')')
        return kind, arguments

    def graphs(self):
        self.pop('DAGS'); self.pop('{')
        graphs = []
        while self.peek() != '}':
            name = self.pop(); self.pop('{')
            kernel = self.peek() == 'KERNEL'
            if kernel:
                self.pop('KERNEL'); self.pop(';')
            nodes, output = [], None
            while self.peek() != '}':
                kind = self.pop()
                if kind not in ('NODE', 'OUTPUT'):
                    raise UnsupportedDAG('expected NODE or OUTPUT, found '+kind)
                self.pop('('); node = self.pop(); self.pop(')'); self.pop(':')
                values = [self.expression()]
                while self.peek() == ',':
                    self.pop(','); values.append(self.expression())
                self.pop(';')
                if kind == 'OUTPUT':
                    if output is not None or kernel:
                        raise UnsupportedDAG('a second output, or an output in a kernel graph')
                    output = len(nodes)
                nodes.append((node, values))
            self.pop('}')
            if not kernel and output is None:
                raise UnsupportedDAG('a function graph without an output node')
            graphs.append(materialize(name, nodes, kernel, output))
        self.pop('}')
        if self.peek():
            raise UnsupportedDAG('trailing compiler DAG tokens')
        if not graphs or len({g['functionName'] for g in graphs}) != len(graphs):
            raise UnsupportedDAG('missing or ambiguous compiler graphs')
        return graphs


def materialize(name, nodes, kernel=True, output=None):
    positions = {identifier: index for index, (identifier, _) in enumerate(nodes)}
    if not nodes or len(positions) != len(nodes):
        raise UnsupportedDAG('missing or duplicate compiler DAG nodes')
    records = [None] * len(nodes)

    def reference(expr):
        if not (isinstance(expr, tuple) and expr[0] == 'NODE' and len(expr[1]) == 1 and isinstance(expr[1][0],str) and expr[1][0] in positions):
            raise UnsupportedDAG('unknown compiler DAG node reference')
        return positions[expr[1][0]]

    def argument(expr):
        if not isinstance(expr, tuple):
            raise UnsupportedDAG('unsupported compiler DAG argument')
        kind, args = expr
        if kind == 'NODE':
            return reference(expr)
        dereference = kind == '*'
        if dereference:
            kind, args = args[0] if isinstance(args[0], tuple) else ('', [])
        if kind == 'BUFFER_ADDR' and len(args) == 2 and isinstance(args[1], int):
            buffer = args[0]
            if not (isinstance(buffer, tuple) and buffer[0] == 'BUFFER' and len(buffer[1]) == 2 and
                    buffer[1][0] == 'CONSTANT' and isinstance(buffer[1][1], int)):
                raise UnsupportedDAG('unsupported compiler DAG buffer address space')
            record = dict(node='buffer-address', bindIndex=buffer[1][1], byteOffset=args[1], dereference=dereference)
        elif not dereference and kind in ('TEXTURE', 'SAMPLER') and len(args) == 1 and isinstance(args[0], int):
            record = dict(node=kind.lower(), bindIndex=args[0])
        elif not dereference and kind == 'BUILTIN' and args == ['THREAD_POSITION_IN_GRID']:
            record = dict(node='thread-position-in-grid')
        elif not dereference and not kernel and kind == 'INPUT' and len(args) == 1 and isinstance(args[0], int):
            record = dict(node='input', argumentIndex=args[0])
        else:
            raise UnsupportedDAG('unsupported compiler DAG argument '+kind)
        records.append(record)
        return len(records)-1

    for index, (_, values) in enumerate(nodes):
        head, *tail = values
        dependencies, inputs = [], []
        for value in tail:
            if isinstance(value, tuple) and value[0] == '*' and isinstance(value[1][0], tuple) and value[1][0][0] == 'NODE':
                dependencies.append(reference(value[1][0]))
            else:
                inputs.append(argument(value))
        if isinstance(head, tuple) and head[0] == 'FUNCTION' and len(head[1]) == 1 and isinstance(head[1][0], str):
            records[index] = dict(node='function', nodeClass='MTLFunctionStitchingFunctionNode',
                name=head[1][0], arguments=inputs, controlDependencies=dependencies)
        elif head == 'EARLY_RETURN' and len(inputs) == 1:
            records[index] = dict(node='early-return', condition=inputs[0], controlDependencies=dependencies)
        else:
            raise UnsupportedDAG('unsupported compiler DAG operation')
    # Forward references are valid, cycles are not. Do not hand a malformed
    # dependency graph to the native runtime.
    visiting, complete = set(), set()

    def visit(index):
        if index in complete:
            return
        if index in visiting:
            raise UnsupportedDAG('cyclic compiler DAG')
        visiting.add(index)
        row = records[index]
        for child in row.get('arguments', []) + row.get('controlDependencies', []) + ([row['condition']] if 'condition' in row else []):
            visit(child)
        visiting.remove(index); complete.add(index)

    for index in range(len(nodes)):
        visit(index)
    if kernel:
        return dict(kind='stitching-graph', graphClass='MTLFunctionStitchingGraphSPI', functionName=name,
            nodes=list(range(len(nodes))), outputNode=None, attributes=[], records=records)
    return dict(kind='stitching-graph', graphClass='MTLFunctionStitchingGraph', functionName=name,
        nodes=[i for i in range(len(nodes)) if i != output], outputNode=output, attributes=[], records=records)


def recover(data):
    if not data.startswith(b' gadDAGS {') or b'\0' not in data[4:]:
        raise UnsupportedDAG('unsupported compiler DAG payload framing')
    try:
        text = data[4:data.index(b'\0', 4)].decode('utf-8')
    except UnicodeDecodeError as error:
        raise UnsupportedDAG('invalid compiler DAG text') from error
    return Parser(text).graphs()
