"""Protocol and AIR refusal checks using synthetic modules and the Python container oracle."""
import hashlib
import json
import os
from pathlib import Path
import stat
import subprocess
import sys
import tempfile
import unittest

worker, llvm_as = map(Path, sys.argv[1:])
sys.argv[1:] = []
sys.path.insert(0, str(Path(__file__).resolve().parents[2] / 'cache/metallib/lib'))
import mtlb
from test_mtlb import fixture

BARRIER = '''source_filename = "fixture"
declare void @air.wg.barrier(i32, i32, i32)
define void @a() {
  call void @air.wg.barrier(i32 2, i32 5, i32 1)
  ret void
}
'''


class WorkerTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.addCleanup(self.tmp.cleanup)
        self.root = Path(self.tmp.name)
        self.source = self.root / 'input.metallib'
        self.out = self.root / 'out'
        self.out.mkdir()

    def assemble(self, ir, alias=True, to=None):
        if alias:
            ir += "\n@b = alias void (), void ()* @a\n"
        air = subprocess.run([llvm_as, '-opaque-pointers=0', '-o', '-', '-'],
                             input=ir.encode(), capture_output=True, check=True).stdout
        (to or self.source).write_bytes(mtlb.splice(fixture(), {'a': air}))

    def library(self, profile='legacy-sync', path='fixture.metallib', source=None):
        return dict(source=str(source or self.source), path=path, profile=profile)

    def invoke(self, profile='legacy-sync', **fields):
        request = dict(libraries=[self.library(profile)], out=str(self.out), threads=4)
        request.update(fields)
        # The child shell assigns descriptor 3 before exec. Keep stdin open until it reports a result.
        with (self.root / 'events').open('wb') as log:
            p = subprocess.Popen(['/bin/sh', '-c', 'exec 3>&1; exec "$1" >&2', 'run', str(worker)],
                                 stdin=subprocess.PIPE, stdout=log, stderr=subprocess.PIPE)
            with p.stdin, p.stderr:
                p.stdin.write(json.dumps(request).encode() + b'\n')
                p.stdin.flush()
                code = p.wait(timeout=20)
                diagnostics = p.stderr.read()
        messages = [json.loads(line) for line in (self.root / 'events').read_bytes().splitlines()]
        self.assertEqual(messages[0]['worker'], 'shader-repair', diagnostics)
        return code, messages

    def test_shared_module_and_trailer(self):
        self.assemble(BARRIER)
        code, msgs = self.invoke()
        self.assertEqual(code, 0, msgs)
        self.assertEqual(msgs[-1]['result']['counts']['functions'], 2)
        path = self.out / 'fixture.metallib'
        data = path.read_bytes()
        self.assertEqual(stat.S_IMODE(path.stat().st_mode), 0o644)
        self.assertEqual(msgs[-1]['result']['files'][0]['sha256'], hashlib.sha256(data).hexdigest())
        lib = mtlb.check(data)
        self.assertEqual(lib['fns'][0]['hash'], lib['fns'][1]['hash'])
        self.assertNotEqual(data, self.source.read_bytes())
        self.assertEqual(data[lib['trailers'][0]['offset']:], b'tail')
        self.source.write_bytes(data)
        path.unlink()
        self.assertEqual(self.invoke()[0], 0)
        self.assertEqual(data, path.read_bytes())

    def test_sync_order_and_escaped_reference(self):
        for ir in [BARRIER.replace('i32 5, i32 1', 'i32 2, i32 1'),
                   BARRIER + '@escaped = global void (i32, i32, i32)* @air.wg.barrier\n']:
            self.assemble(ir)
            code, msgs = self.invoke()
            self.assertNotEqual(code, 0)
            self.assertEqual(msgs[-1]['stop']['facts']['function'], 'a')
            self.assertEqual(list(self.out.iterdir()), [])

    def test_sync_declared_types(self):
        shapes = [
            ('void', 'air.wg.barrier', 'float, i32'),
            ('void', 'air.wg.barrier', 'i32, i32, ...'),
            ('i32', 'air.wg.barrier', 'i32, i32, i32'),
            ('i32', 'air.atomic.local.load.i32', 'i32 addrspace(1)*, i32, i32, i1'),
            ('i32', 'air.atomic.global.load.i32', 'i64 addrspace(1)*, i32, i32, i32, i1'),
            ('i32', 'air.atomic.global.add.u.i32', 'i32 addrspace(1)*, float, i32, i32, i32, i1'),
            ('i32', 'air.atomic.global.cmpxchg.weak.i32',
             'i32 addrspace(1)*, i64*, i32, i32, i32, i32, i32, i1'),
        ]
        for ret, name, args in shapes:
            with self.subTest(name=name, args=args):
                self.assemble(f'declare {ret} @{name}({args})\ndefine void @a() {{ ret void }}')
                code, msgs = self.invoke()
                self.assertNotEqual(code, 0)
                self.assertEqual(msgs[-1]['stop'], {
                    'code': 'input-differs',
                    'facts': {'library': 'fixture.metallib', 'function': 'a', 'reason': 'sync-signature'},
                })
                self.assertEqual(list(self.out.iterdir()), [])

    def test_shared_entries_need_definitions(self):
        for ir, name in [(BARRIER.replace('@a()', '@different()'), 'a'), (BARRIER, 'b')]:
            self.assemble(ir, alias=False)
            code, msgs = self.invoke()
            self.assertNotEqual(code, 0)
            self.assertEqual(msgs[-1]['stop']['facts']['reason'], 'missing-export')
            self.assertEqual(msgs[-1]['stop']['facts']['function'], name)
            self.assertEqual(list(self.out.iterdir()), [])

    def test_offset_casts_follow_llvm_bit_width(self):
        for expression, expected in [
            ('zext i1 true to i32', 1), ('sext i1 true to i32', -1),
            ('trunc i64 4294967301 to i32', 5),
        ]:
            with self.subTest(expression=expression):
                self.assemble(f'''declare {{ <4 x float>, i8 }} @air.sample_texture_2d.v4f32(i32, i32, i32, i32, <2 x i32>)
define void @a() {{ ret void }}
define void @dilateFlow({{ <4 x float>, i8 }}* %out) {{
  %x = {expression}
  %coord = insertelement <2 x i32> zeroinitializer, i32 %x, i32 0
  %s = call {{ <4 x float>, i8 }} @air.sample_texture_2d.v4f32(i32 0, i32 0, i32 0, i32 0, <2 x i32> %coord)
  store {{ <4 x float>, i8 }} %s, {{ <4 x float>, i8 }}* %out
  ret void
}}
''')
                code, msgs = self.invoke(profile='golden-gate')
                self.assertEqual(code, 0, msgs)
                path = self.out / 'fixture.metallib'
                data = path.read_bytes()
                lib = mtlb.check(data)
                air = mtlb.bitcode(data, lib, lib['fns'][0])
                result = subprocess.run([llvm_as.with_name('llvm-dis'), '-opaque-pointers=0', '-o', '-', '-'],
                                        input=air, capture_output=True, check=True)
                self.assertIn(f'<i32 {expected}, i32 0>'.encode(), result.stdout)
                path.unlink()

    def test_inserted_values_are_named_after_their_instruction(self):
        # A loaded device pointer is compared with null: once by name, once by number,
        # and %valid.bits.q is taken. The entry block is %0, so the second load is %1.
        self.assemble('''define void @a() { ret void }
define i1 @compare(i8 addrspace(1)** %slot, i8 addrspace(1)** %other) {
  %valid.bits.q = add i32 0, 0
  %q = load i8 addrspace(1)*, i8 addrspace(1)** %slot
  %1 = load i8 addrspace(1)*, i8 addrspace(1)** %other
  %a = icmp eq i8 addrspace(1)* %q, null
  %b = icmp ne i8 addrspace(1)* %1, null
  %c = and i1 %a, %b
  ret i1 %c
}
''')
        code, msgs = self.invoke(profile='golden-gate')
        self.assertEqual(code, 0, msgs)
        data = (self.out / 'fixture.metallib').read_bytes()
        lib = mtlb.check(data)
        air = bytes(mtlb.bitcode(data, lib, lib['fns'][0]))
        tool = lambda name, stdin: subprocess.run(
            [llvm_as.with_name(name), '-opaque-pointers=0', '-o', '-', '-'],
            input=stdin, capture_output=True, check=True).stdout
        text = tool('llvm-dis', air)
        for line in ['%valid.address.q = bitcast i8 addrspace(1)** %slot to i64*',
                     '%valid.bits.q.1 = load i64, i64* %valid.address.q',
                     '%q = inttoptr i64 %valid.bits.q.1 to i8 addrspace(1)*',
                     '%validq = icmp ne i64 %valid.bits.q.1, 0',
                     '%valid.address.1 = bitcast i8 addrspace(1)** %other to i64*',
                     '%valid.bits.1 = load i64, i64* %valid.address.1',
                     '%1 = inttoptr i64 %valid.bits.1 to i8 addrspace(1)*',
                     '%valid1 = icmp ne i64 %valid.bits.1, 0',
                     '%a = xor i1 %validq, true',
                     '%b = xor i1 %valid1, false']:
            self.assertIn(b'  ' + line.encode(), text)
        # The bytes are the ones llvm-as writes for this assembly.
        self.assertEqual(air, tool('llvm-as', text))

    def test_corruption_and_invalid_requests(self):
        self.assemble(BARRIER)
        original = self.source.read_bytes()
        base = mtlb.parse(original)['hdr'][7]
        self.source.write_bytes(original[:base] + bytes([original[base] ^ 1]) + original[base+1:])
        self.assertEqual(self.invoke()[1][-1]['stop']['facts'],
                         {'library': 'fixture.metallib', 'function': 'a', 'reason': 'bitcode-hash'})
        for fields in [dict(threads=-1), dict(profile='unknown'), dict(extra=1), dict(libraries=[]),
                       dict(libraries=[dict(self.library(), extra=1)]),
                       *[dict(libraries=[self.library(path=p)]) for p in ['', '/abs', '../x', 'a//b', 'a/./b']],
                       dict(libraries=[self.library(), self.library()])]:
            self.assertEqual(self.invoke(**fields)[1][-1]['stop']['code'], 'bad-request', fields)
        self.assertEqual(list(self.out.iterdir()), [])

    def test_disconnected_event_reader(self):
        self.assemble(BARRIER)
        with subprocess.Popen(['/bin/sh', '-c', 'exec 3>&1; exec "$1" >&2', 'run', str(worker)],
                              stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE) as p:
            self.assertEqual(json.loads(p.stdout.readline())['worker'], 'shader-repair')
            p.stdout.close()
            request = dict(libraries=[self.library()], out=str(self.out))
            p.stdin.write(json.dumps(request).encode() + b'\n')
            p.stdin.flush()
            self.assertEqual(p.wait(timeout=10), 1)
        self.assertEqual(list(self.out.iterdir()), [])

    def test_existing_output(self):
        self.assemble(BARRIER)
        existing = self.out / 'fixture.metallib'
        existing.write_bytes(b'existing')
        self.assertEqual(self.invoke()[1][-1]['stop']['code'], 'cannot-write')
        self.assertEqual(existing.read_bytes(), b'existing')
        self.assertEqual(list(self.out.iterdir()), [existing])


    def test_libraries_in_folders(self):
        # Several libraries, each with its own profile, into folders the worker makes 0755 whatever the umask.
        self.assemble(BARRIER)
        paths = ['A.framework/Versions/A/Resources/default.metallib', 'A.framework/Versions/A/Resources/more/B.metallib']
        old = os.umask(0o077)
        try:
            code, msgs = self.invoke(libraries=[self.library('legacy-sync', paths[0]), self.library('golden-gate', paths[1])])
        finally:
            os.umask(old)
        self.assertEqual(code, 0, msgs)
        result = msgs[-1]['result']
        self.assertEqual([f['path'] for f in result['files']], paths)
        self.assertEqual(result['counts'], {'functions': 4, 'libraries': 2})
        self.assertEqual({m['at']: m.get('total') for m in msgs if 'at' in m and 'total' in m}, {'repair': 4})
        self.assertLessEqual({m['item'] for m in msgs if 'item' in m}, {'A'})  # by framework
        for f in result['files']:
            data = (self.out / f['path']).read_bytes()
            self.assertEqual(f['sha256'], hashlib.sha256(data).hexdigest())
            self.assertEqual(stat.S_IMODE((self.out / f['path']).stat().st_mode), 0o644)
        for d in ['A.framework', 'A.framework/Versions/A/Resources', 'A.framework/Versions/A/Resources/more']:
            self.assertEqual(stat.S_IMODE((self.out / d).stat().st_mode), 0o755, d)

    def test_a_stop_leaves_nothing(self):
        # The second library is refused after the first was written: the first goes again, with its folders.
        self.assemble(BARRIER)
        broken = self.root / 'broken.metallib'
        self.assemble(BARRIER.replace('i32 5, i32 1', 'i32 2, i32 1'), to=broken)
        code, msgs = self.invoke(libraries=[self.library(path='A.framework/Resources/default.metallib'),
                                            self.library(path='B.framework/Resources/default.metallib', source=broken)])
        self.assertNotEqual(code, 0)
        self.assertEqual(msgs[-1]['stop']['facts'], {'library': 'B', 'function': 'a', 'reason': 'sync-order'})
        self.assertEqual(list(self.out.iterdir()), [])

    def test_a_missing_source_stops_before_anything_is_written(self):
        self.assemble(BARRIER)
        code, msgs = self.invoke(libraries=[self.library(), self.library(path='other.metallib', source=self.root / 'none')])
        self.assertNotEqual(code, 0)
        self.assertEqual(msgs[-1]['stop']['facts']['reason'], 'source-read')
        self.assertEqual(list(self.out.iterdir()), [])


if __name__ == '__main__':
    unittest.main()
