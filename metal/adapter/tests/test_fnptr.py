"""metal-adapter: function pointers on the 3802 route (src/fnptr.c, src/fnptr.m).

Native (Xcode and this host's GPUCompiler 32023, no Apple file of the target): tests/air/fnptr.metal built one function
per module, as 27's Metal hands a pipeline's linked functions to the compiler, then for each kernel a type-1 request in
27's layout (header words 22-25 the stage's name and module, 36/37 its visible functions, 40/41 its private ones,
56-byte records) through the stand-in's lowering (tests/fnptr_driver.c):
  - every linked function is linked in, no indirect call and no table intrinsic is left, each indirect call goes
    through a dispatcher whose cases are the visible functions of the call's type at index 1 + their place in the
    request's list, a table argument is a u32 buffer argument, the reply's names come in that order;
  - refusals: a function reference to a function the pipeline does not link, an address taken of a private function;
  - the lowered kernels run on this Mac's GPU (27's own compiler, tests/fnptr_gpu.m) with tables as buffers of
    indices, and give, thread by thread, the result of the function each thread chose; the same kernels with 27's own
    function pointers (linked functions, function handles, visible function tables) give the same (the control);
  - the reply trailer (fnptr_reply): the names after the kernel binary, before the threadgroup-limit trailer.
The host replay of the test program's `fnptr` and `fnptr-render` cases (fake HD 4000, OCLP's 31001 and 3802; handles,
tables, the device's answers) is in test_helper_binds.py (METAL_ADAPTER_HOSTRT, METAL_ADAPTER_BUNDLE).
"""
import os
import re
from pathlib import Path
import shutil
import struct
import subprocess
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
SRC = HERE / 'air' / 'fnptr.metal'
VISIBLE = ['twice', 'add_one', 'neg', 'iadd', 'store3']   # the requests' visible list: indices 1..5
FUNCS = {'twice': 'TWICE', 'add_one': 'ADD_ONE', 'neg': 'NEG', 'iadd': 'IADD', 'store3': 'STORE3', 'priv_fn': 'PRIV_FN', 'stp_fn': 'STP_FN'}
KERNELS = {'k_table': 'TABLE', 'k_isnull': 'ISNULL', 'k_addr': 'ADDR', 'k_void': 'VOID', 'k_direct': 'DIRECT',
           'k_mixed': 'MIXED', 'k_stp': 'STP', 'f_table': 'FRAGMENT'}
HDR27, REC = 0x128, 56


def have_tools():
    import ctypes
    if shutil.which('xcrun') is None:
        return False
    try:  # in the dyld shared cache, not on disk
        ctypes.CDLL('/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/32023/Libraries/libLLVM.dylib')
        return True
    except OSError:
        return False


def request(name, module, visible=(), private=()):
    """A type-1 request in 27's layout with NAME's MODULE and the linked functions [(name, bitcode)]."""
    body = bytearray(HDR27)
    def put(b, align=8):
        while len(body) % align:
            body.append(0)
        at = len(body); body.extend(b); return at
    nm = name.encode() + b'\0'
    no = put(nm, 1)
    mo = put(module)
    tables = []
    for lst in (visible, private):
        recs = []
        for n, bc in lst:
            recs.append((put(n.encode() + b'\0', 1), len(n) + 1, put(bc), len(bc)))
        tables.append(recs)
    words = [0] * (HDR27 // 4)
    words[0], words[2], words[55] = 0x86000000, HDR27, 1
    words[22], words[23], words[24], words[25] = no, len(nm), mo, len(module)
    for k, recs in zip((36, 40), tables):
        if not recs:
            continue
        at = put(b'\0' * (REC * len(recs)))
        for j, (o, l, bo, bl) in enumerate(recs):
            struct.pack_into('<6I', body, at + REC * j, o, l, bo, bl, o + l, 0)
        words[k], words[k + 1] = len(recs), at
    struct.pack_into(f'<{len(words)}I', body, 0, *words)
    return bytes(body)


@unittest.skipUnless(have_tools(), 'needs Xcode and the host GPUCompiler 32023')
class Lowering(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = Path(tempfile.mkdtemp(prefix='fnptr-'))
        cls.drv = cls.tmp / 'fnptr_driver'
        subprocess.run(['xcrun', 'clang', '-O1', '-Wall', '-Wno-unused-function', str(HERE / 'fnptr_driver.c'),
                        '-o', str(cls.drv)], check=True)
        cls.air = {}
        for n, d in {**{k: f'FN_{v}' for k, v in FUNCS.items()}, **{k: f'K_{v}' for k, v in KERNELS.items()}}.items():
            out = cls.tmp / f'{n}.air'
            subprocess.run(['xcrun', 'metal', '-c', f'-D{d}', str(SRC), '-o', str(out)], check=True)
            cls.air[n] = out.read_bytes()
        cls.tools = Path(subprocess.run(['xcrun', '-find', 'metal'], capture_output=True, text=True,
                                        check=True).stdout.strip()).parent
        cls.lowered = {}
        for k in KERNELS:
            req = request(k, cls.air[k], [(n, cls.air[n]) for n in VISIBLE], [('priv_fn', cls.air['priv_fn']), ('stp_fn', cls.air['stp_fn'])])
            (cls.tmp / f'{k}.req1').write_bytes(req)
            r = cls.lower(cls.tmp / f'{k}.req1', cls.tmp / f'{k}.low.air')
            assert r.returncode == 0, (k, r.returncode, r.stdout, r.stderr)
            cls.lowered[k] = cls.tmp / f'{k}.low.air'

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    @classmethod
    def lower(cls, req, out):
        return subprocess.run([str(cls.drv), 'lower', str(req), str(out)], capture_output=True, text=True)

    def text(self, k):
        return subprocess.run([str(self.tools / 'air-opt'), '-S', str(self.lowered[k]), '-o', '-'], capture_output=True,
                              text=True, check=True).stdout

    def test_no_indirect_call_or_table_intrinsic_is_left(self):
        for k in KERNELS:
            t = self.text(k)
            self.assertNotIn('visible_function_table(', t, k)
            self.assertNotIn('MTL_VISIBLE_FN_REF', t, k)
            self.assertNotIn('!air.visible_function_references', t, k)
            for line in t.splitlines():
                if ' call ' in line and '@' not in line.split(' call ', 1)[1].split('(', 1)[0]:
                    self.fail(f'{k}: indirect call left: {line.strip()}')

    def test_dispatcher_cases_are_the_visible_functions_of_the_call_type(self):
        t = self.text('k_mixed')
        # float(float): twice 1, add_one 2, neg 3; int(int): iadd 4; void(float*, float) store3 5: no call of that type
        self.assertIn('switch i64 %0', t)
        cases = {}
        for block in t.split('define internal ')[1:]:
            if not block.startswith(('float @__metal27_fnptr_dispatch', 'i32 @__metal27_fnptr_dispatch')):
                continue
            labels = dict((l.split()[1].rstrip(','), l.split('label %')[1].strip()) for l in block.splitlines()
                          if l.strip().startswith('i64 '))
            calls = {}
            for part in block.split('\n\n'):
                head = part.strip().split(':', 1)[0]
                if '@' in part and 'call' in part:
                    calls[head] = part.split('call ', 1)[1].split('@', 1)[1].split('(', 1)[0]
            cases[block.split('@', 1)[1].split('(', 1)[0]] = {int(v): calls.get(l) for v, l in labels.items()}
        self.assertEqual(sorted(cases.values(), key=len), [{4: 'iadd'}, {1: 'twice', 2: 'add_one', 3: 'neg'}])

    def test_table_argument_is_a_u32_buffer(self):
        t = self.text('k_table')
        self.assertIn('%struct._visible_function_table_t = type { i32 }', t)
        self.assertNotIn('"air.visible_function_table"', t)
        self.assertRegex(t, r'!\{i32 1, !"air.buffer", !"air.location_index", i32 1, i32 1, !"air.read", '
                            r'!"air.address_space", i32 1, !"air.arg_type_size", i32 4, !"air.arg_type_align_size", '
                            r'i32 4, !"air.arg_type_name", !"uint", !"air.arg_name", !"t"\}')

    def test_linked_functions_are_internal_and_names_in_request_order(self):
        t = self.text('k_direct')
        self.assertIn('define internal float @priv_fn(', t)
        self.assertNotIn('declare float @priv_fn', t)
        names = (self.tmp / 'k_direct.low.air.names').read_bytes().split(b'\0')[:-1]
        self.assertEqual([n.decode() for n in names], VISIBLE)

    def test_a_call_across_struct_versions_is_direct(self):
        # the record's struct types stay apart from the kernel's (Ext has another body); the call is direct, with its
        # pointer argument cast, not a call through a cast of the function
        t = self.text('k_stp')
        self.assertRegex(t, r'call float @stp_fn\(%struct\.Stp\.\d+\* ')
        self.assertNotRegex(t, r'bitcast \(float \(%struct\.Stp[^)]*\)\* @stp_fn')

    def test_refusals(self):
        # a reference to a function the pipeline does not link
        req = request('k_addr', self.air['k_addr'], [(n, self.air[n]) for n in ('twice', 'add_one')])
        (self.tmp / 'r1.req1').write_bytes(req)
        r = self.lower(self.tmp / 'r1.req1', self.tmp / 'r1.air')
        self.assertEqual(r.returncode, 5)
        self.assertEqual(r.stdout.strip(), 'unresolved visible function reference: neg')
        # an address taken of a function linked only as private
        req = request('k_addr', self.air['k_addr'], [(n, self.air[n]) for n in ('twice', 'add_one')],
                      [('neg', self.air['neg'])])
        (self.tmp / 'r2.req1').write_bytes(req)
        r = self.lower(self.tmp / 'r2.req1', self.tmp / 'r2.air')
        self.assertEqual(r.returncode, 5)
        self.assertIn('neg is used as a function pointer but is not a visible linked function', r.stdout)

    def test_the_stage_keeps_its_target_and_version(self):
        """A function built for another target (here the stage is built for macOS 13, the function for 27): the
        linker would take the function's triple; the stage keeps its own, and one AIR version."""
        old = self.tmp / 'k_direct-13.air'
        subprocess.run(['xcrun', 'metal', '-c', '-mmacos-version-min=13.0', '-DK_DIRECT', str(SRC), '-o', str(old)], check=True)
        (self.tmp / 'v13.req1').write_bytes(request('k_direct', old.read_bytes(), [], [('priv_fn', self.air['priv_fn'])]))
        self.assertEqual(self.lower(self.tmp / 'v13.req1', self.tmp / 'v13.air').returncode, 0)
        t, own = self.print_module(self.tmp / 'v13.air'), self.print_module(old)
        triple = next(l for l in own.splitlines() if l.startswith('target triple'))
        self.assertIn('macosx13.0.0', triple)
        self.assertIn(triple, t.splitlines())
        for lst in ('air.version', 'air.language_version', 'air.source_file_name', 'llvm.ident'):
            self.assertRegex(t, rf'\n!{re.escape(lst)} = !\{{![0-9]+\}}\n', lst)

    def test_a_reference_the_stage_does_not_list_is_null(self):
        """A function the stage names but does not list among the references it needs (!air.visible_function_references)
        and the pipeline does not link is the null function (RenderBox's stitched fragments name such a function);
        one it lists is Metal's unresolved reference (test_refusals)."""
        ll = subprocess.run(['xcrun', 'metal', '-S', '-emit-llvm', '-DK_ADDR', str(SRC), '-o', '-'], capture_output=True,
                            text=True, check=True).stdout
        neg = next(l.split(' = ', 1)[0] for l in ll.splitlines() if l.startswith('!') and '!"air.visible_function_reference"' in l
                   and '!"neg"' in l)
        lines = []
        for l in ll.splitlines():
            if l.startswith('!air.visible_function_references = '):
                l = l.replace(f'{neg}, ', '').replace(f', {neg}}}', '}').replace(f'{{{neg}}}', '{}')
            lines.append(l)
        (self.tmp / 'unlisted.ll').write_text('\n'.join(lines) + '\n')
        subprocess.run(['xcrun', 'metal-as', str(self.tmp / 'unlisted.ll'), '-o', str(self.tmp / 'unlisted.air')], check=True)
        req = request('k_addr', (self.tmp / 'unlisted.air').read_bytes(), [(n, self.air[n]) for n in ('twice', 'add_one')])
        (self.tmp / 'unlisted.req1').write_bytes(req)
        r = self.lower(self.tmp / 'unlisted.req1', self.tmp / 'unlisted.low.air')
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn('neg not linked and not listed among the stage\'s references: null', r.stderr)
        self.assertIn('1 null reference(s)', r.stderr)

    def print_module(self, path):
        """The module's text by this host's 32023 LLVM (any AIR version; air-opt checks the version against the target)."""
        import ctypes
        L = ctypes.CDLL('/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/32023/Libraries/libLLVM.dylib')
        L.LLVMContextCreate.restype = ctypes.c_void_p
        L.LLVMCreateMemoryBufferWithMemoryRangeCopy.restype = ctypes.c_void_p
        L.LLVMCreateMemoryBufferWithMemoryRangeCopy.argtypes = [ctypes.c_char_p, ctypes.c_size_t, ctypes.c_char_p]
        L.LLVMParseBitcodeInContext2.argtypes = [ctypes.c_void_p, ctypes.c_void_p, ctypes.POINTER(ctypes.c_void_p)]
        L.LLVMPrintModuleToString.restype = ctypes.c_void_p
        L.LLVMPrintModuleToString.argtypes = [ctypes.c_void_p]
        d = path.read_bytes()
        if d[:4] == b'\xde\xc0\x17\x0b':
            o, n = struct.unpack_from('<II', d, 8)
            d = d[o:o + n]
        m = ctypes.c_void_p()
        buf = L.LLVMCreateMemoryBufferWithMemoryRangeCopy(d, len(d), b'm')
        self.assertEqual(L.LLVMParseBitcodeInContext2(L.LLVMContextCreate(), buf, ctypes.byref(m)), 0)
        return ctypes.string_at(L.LLVMPrintModuleToString(m)).decode()

    def test_nothing_to_do_is_left_alone(self):
        (self.tmp / 'plain.req1').write_bytes(request('twice', self.air['twice']))
        self.assertEqual(self.lower(self.tmp / 'plain.req1', self.tmp / 'plain.air').returncode, 3)

    def test_reply_trailer_before_the_limit_trailer(self):
        binary = bytes(range(40))
        reply = struct.pack('<QQQ', 1, 0, len(binary)) + binary
        (self.tmp / 'reply').write_bytes(reply)
        subprocess.run([str(self.drv), 'reply', str(self.tmp / 'reply'), str(self.tmp / 'reply2'), 'twice', 'add_one'],
                       check=True)
        out = (self.tmp / 'reply2').read_bytes()
        count, typ, size = struct.unpack_from('<QQQ', out)
        self.assertEqual((count, typ), (1, 0))
        sec = out[24:24 + size]
        self.assertEqual(sec[:40], binary)
        tl, n = struct.unpack_from('<II', sec, size - 8)
        self.assertEqual((sec[size - 16:size - 8], n, tl), (b'HAOFNIDX', 2, size - 40))
        self.assertEqual(sec[40:40 + 14], b'twice\0add_one\0')

    @unittest.skipUnless(os.uname().machine == 'arm64', 'runs on this Mac\'s GPU')
    def test_on_this_gpu_lowered_and_native(self):
        gpu = self.tmp / 'fnptr_gpu'
        subprocess.run(['xcrun', 'clang', '-O1', '-fobjc-arc', '-framework', 'Foundation', '-framework', 'Metal',
                        str(HERE / 'fnptr_gpu.m'), '-o', str(gpu)], check=True)
        kernels = [k for k in KERNELS if k.startswith('k_')]
        low = self.tmp / 'lowered.metallib'
        subprocess.run(['xcrun', 'metallib', *(str(self.lowered[k]) for k in kernels), '-o', str(low)], check=True)
        r = subprocess.run([str(gpu), 'lowered', str(low)], capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertEqual(r.stdout.count(' PASS '), 8, r.stdout)
        klib, flib = self.tmp / 'kernels.metallib', self.tmp / 'functions.metallib'
        for k in kernels:
            (self.tmp / f'{k}.k.air').write_bytes(self.air[k])
        subprocess.run(['xcrun', 'metallib', *(str(self.tmp / f'{k}.k.air') for k in kernels), '-o', str(klib)], check=True)
        subprocess.run(['xcrun', 'metallib', *(str(self.tmp / f'{n}.air') for n in FUNCS), '-o', str(flib)], check=True)
        r = subprocess.run([str(gpu), 'native', str(klib), str(flib)], capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertEqual(r.stdout.count(' PASS '), 8, r.stdout)


if __name__ == '__main__':
    unittest.main()
