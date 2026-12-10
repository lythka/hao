"""The Recovery's Python is the kit's pinned row, unpacked whole at usr/local/hao/python, root:wheel, with the load
commands of its curses and line-editing libraries made weak (edits/python3.12.json): Tahoe's Recovery has none of them.
With the python_x86_64 row present (or HAO_PYTHON_X86_64=ARCHIVE) the spec is applied to the real interpreter.
python3.14 -I -B -m unittest discover -s patches/rec-python/tests"""
import json
import os
from pathlib import Path
import runpy
import struct
import sys
import tarfile
import unittest

PATCH = Path(__file__).resolve().parents[1]
TOP = PATCH.parents[1]
sys.path.insert(0, str(TOP / 'pipeline'))
sys.path.insert(0, str(TOP / 'src/host-tools/edit-engine/src'))
import patches   # noqa: E402
import engine   # noqa: E402
import spec as S   # noqa: E402

P = json.loads((PATCH / 'patch.json').read_text())
SPEC = S.load(PATCH / 'changes/python3.12.json')
WEAK = ('/usr/lib/libedit.3.dylib', '/usr/lib/libncurses.5.4.dylib', '/usr/lib/libpanel.5.4.dylib')
LC_LOAD_DYLIB, LC_LOAD_WEAK_DYLIB = 0xc, 0x80000018


def archive():
    if os.environ.get('HAO_PYTHON_X86_64'):
        return Path(os.environ['HAO_PYTHON_X86_64'])
    try:
        p = Path(runpy.run_path(str(TOP / 'pipeline/lock.py'))['path'](str(TOP / 'pipeline/inputs/common'),
                                                                        'python_x86_64'))
        return p if p.is_file() else None
    except (Exception, SystemExit):
        return None


def dylibs(data):
    """[(load command, install name)] of a thin 64-bit Mach-O."""
    out, off = [], 32
    for _ in range(struct.unpack_from('<I', data, 16)[0]):
        cmd, size = struct.unpack_from('<II', data, off)
        if cmd in (LC_LOAD_DYLIB, LC_LOAD_WEAK_DYLIB):
            name = data[off + struct.unpack_from('<I', data, off + 8)[0]:off + size].split(b'\0')[0].decode()
            out.append((cmd, name))
        off += size
    return out


class Declaration(unittest.TestCase):
    def test_declaration(self):
        self.assertEqual(patches.file_problems(str(PATCH), P), [])
        f, exe, fl = P['files']
        self.assertEqual((fl['path'], fl['origin']['row'], fl['install']['mode']), ('usr/local/hao/bin/fl', 'fl', '0755'))
        self.assertEqual((f['path'], f['origin']['row'], f['source'], f['install']['owner']),
                         ('usr/local/hao/python', 'python_x86_64', '!python', '0:0'))
        self.assertEqual((exe['path'], exe['changes'], exe['install']),
                         ('usr/local/hao/python/bin/python3.12', 'changes/python3.12.json', {'mode': '0755', 'owner': '0:0'}))
        self.assertEqual(P['inputs'], ['python_x86_64', 'fl'])

    def test_spec(self):
        self.assertEqual(S.validate(SPEC), [])
        self.assertEqual(SPEC['path'], P['files'][1]['path'])
        self.assertEqual([e['id'] for e in SPEC['edits']], ['weak-libedit', 'weak-libncurses', 'weak-libpanel'])
        for e in SPEC['edits']:     # the command word only: LC_LOAD_DYLIB (0xc) -> LC_LOAD_WEAK_DYLIB (0x80000018)
            find, new = bytes.fromhex(e['find']), bytes.fromhex(e['replace'])
            self.assertEqual((struct.unpack_from('<I', find)[0], struct.unpack_from('<I', new)[0], find[4:]),
                             (LC_LOAD_DYLIB, LC_LOAD_WEAK_DYLIB, new[4:]))

    @unittest.skipUnless(archive(), 'set HAO_PYTHON_X86_64, or have the python_x86_64 row resolve')
    def test_the_three_libraries_become_weak_in_the_real_interpreter(self):
        with tarfile.open(archive()) as t:
            data = t.extractfile('python/bin/python3.12').read()
        nosign = dict(SPEC)
        nosign.pop('sign')
        out, _ = engine.apply(nosign, data, repo=str(TOP))
        before, after = dylibs(data), dylibs(out)
        self.assertEqual([n for _, n in before], [n for _, n in after])
        self.assertTrue(all(c == LC_LOAD_DYLIB for c, _ in before))
        self.assertEqual(sorted(n for c, n in after if c == LC_LOAD_WEAK_DYLIB), sorted(WEAK))
        self.assertEqual(sum(a != b for a, b in zip(data, out)), 6)       # two bytes of each command word
        # the kit's copy is made weak by pipeline/stages/weaken-dylibs.py: the same three libraries
        names = runpy.run_path(str(TOP / 'pipeline/stages/weaken-dylibs.py'))['NAMES']
        self.assertEqual(sorted(n for n in WEAK if any(k in n for k in names)), sorted(WEAK))


if __name__ == '__main__':
    unittest.main()
