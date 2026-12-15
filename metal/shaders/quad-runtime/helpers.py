#!/usr/bin/env python3.14
"""helpers.py OUT: the helpers the quad-runtime worker assembles, as the C header OUT. Each is a symbol and its LLVM IR
as src/cache/metallib/lib/quad_runtime.py hands it to the legacy assembler: the quad-shuffle/*.ll files,
collective_runtime.sources() and air_runtime.sources(), with source_filename first."""
import re
import sys
from pathlib import Path

sys.dont_write_bytecode = True
METALLIB = Path(__file__).resolve().parents[3] / 'metal' / 'shaders' / 'metallib'
sys.path.insert(0, str(METALLIB / 'lib'))
import air_runtime  # noqa: E402
import collective_runtime  # noqa: E402

helpers = {}
for path in sorted((METALLIB / 'quad-shuffle').glob('*.ll')):
    text = path.read_text()
    symbol, = re.findall(r'^define .*? @(air_quad_\w+)\(', text, re.M)
    helpers[symbol] = text
helpers.update(collective_runtime.sources())
helpers.update(air_runtime.sources(set(helpers)))


def literal(text):
    out = ['"']
    for b in text.encode():
        c = chr(b)
        out.append(c if 0x20 <= b < 0x7f and c not in '"\\?' else '\\n"\n        "' if c == '\n' else '\\%03o' % b)
    return ''.join(out) + '"'


lines = ['/* Made by helpers.py from src/cache/metallib (the .ll files of quad-shuffle and lib/collective_runtime.py). */',
         'static const struct helper {', '    const char *name, *text;', '    size_t size;', '} helpers[] = {']
for symbol, text in sorted(helpers.items()):
    text = 'source_filename = "%s.ll"\n' % symbol + text
    lines.append('    {"%s",\n        %s,\n        %d},' % (symbol, literal(text), len(text.encode())))
Path(sys.argv[1]).write_text('\n'.join(lines + ['};', '']))
