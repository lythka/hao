"""The quad-runtime worker on made-up inputs: every refusal, and nothing left behind. With QUAD_RUNTIME_OCLP (the
oclp_hardware row folder) and QUAD_RUNTIME_ROW (the metal_quad_runtime_golden_gate row folder), the real run too: the
runtime is the row's and the compiler differs from OCLP's in its two bytes. Builds the worker with release/build/build (Xcode)."""
import json
import os
from pathlib import Path
import struct
import subprocess
import sys
import tempfile
import unittest

TOP = Path(__file__).resolve().parents[4]
sys.dont_write_bytecode = True
sys.path.insert(0, str(TOP / 'metal/shaders/metallib/shader-runtime-helpers'))
import build as split  # noqa: E402  (build.py's decode and encode of the split runtime)

LLVM = '13.2.1-25/System/Library/PrivateFrameworks/GPUCompiler.framework/Versions/3802/Libraries/libLLVM.dylib'
RUNTIME = 'System/Library/Extensions/AppleIntelGraphicsShared.bundle/Contents/Resources/runtime.igil64.split'
COMPILER = 'System/Library/Extensions/AppleIntelHD4000GraphicsGLDriver.bundle/Contents/MacOS/iCBE.dylib'
NE = bytes.fromhex('0d0000000241894630')
WORD = bytes.fromhex('be01000000ba01000000b9020000004531c0')


def block(n=0):
    return struct.pack('<5I', 0x0b17c0de, 0, 20, 4, 7) + b'BC\xc0\xde' + bytes(n)


def compiler(code=NE + WORD, name=b'_Convert_ACTIVE_CHANNEL_MASK'):
    """A thin Mach-O with one segment, the emitter at 0x1100 holding CODE, the next symbol at 0x1180."""
    names = b'\0' + name + b'\0_next\0'
    cmds = struct.pack('<II16sQQQQIIII', 0x19, 72, b'__TEXT', 0x1000, 0x1000, 0, 0x400, 5, 5, 0, 0)
    cmds += struct.pack('<IIIIII', 2, 24, 0x300, 2, 0x340, len(names))
    d = bytearray(0x400)
    d[:32] = struct.pack('<8I', 0xfeedfacf, 0x01000007, 3, 6, 2, len(cmds), 0, 0)
    d[32:32 + len(cmds)] = cmds
    d[0x100:0x100 + len(code)] = code
    d[0x300:0x320] = struct.pack('<IBBHQ', 1, 0x0f, 1, 0, 0x1100) + struct.pack('<IBBHQ', 2 + len(name), 0x0f, 1, 0, 0x1180)
    d[0x340:0x340 + len(names)] = names
    return bytes(d)


class Worker(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tmp = tempfile.TemporaryDirectory(prefix='quad-runtime-')
        subprocess.run([sys.executable, '-I', '-B', str(TOP / 'release/build/build'), 'quad-runtime', '--out', cls.tmp.name], check=True,
                       capture_output=True)
        cls.worker = Path(cls.tmp.name) / 'quad-runtime/quad-runtime'

    @classmethod
    def tearDownClass(cls):
        cls.tmp.cleanup()

    def run_worker(self, request):
        """The worker's messages and the files it left, for REQUEST (paths to write: bytes)."""
        out = Path(tempfile.mkdtemp(dir=self.tmp.name))
        for k, v in list(request.items()):
            if isinstance(v, bytes):
                (out.parent / (out.name + k)).write_bytes(v)
                request[k] = str(out.parent / (out.name + k))
        # its messages go to a file, not a pipe: a real run writes more than a pipe holds (1,218 helpers: 70 KB)
        with tempfile.TemporaryFile(dir=self.tmp.name) as log:
            p = subprocess.Popen([self.worker], stdin=subprocess.PIPE, stdout=subprocess.DEVNULL, stderr=log, cwd=out,
                                 env={'PATH': '/usr/bin:/bin', 'TMPDIR': str(out)})
            p.stdin.write((json.dumps(dict(request, out=str(out))) + '\n').encode())
            p.stdin.flush()
            p.wait(timeout=120)  # its input stays open until it has ended, as the app keeps it
            p.stdin.close()
            log.seek(0)
            err = log.read()
        lines = [json.loads(l) for l in err.decode().splitlines() if l.startswith('{')]
        return lines, sorted(f.name for f in out.iterdir())

    def assertStop(self, request, code, **facts):
        lines, left = self.run_worker(request)
        self.assertEqual(lines[-1], {'stop': {'code': code, 'facts': facts}}, lines[-3:])
        self.assertEqual(left, [])

    def test_refusals(self):
        good = {'llvm': '/usr/lib/libz.1.dylib', 'runtime': split.encode({'a': block()}), 'compiler': compiler()}
        self.assertStop(dict(good, more=1), 'bad-request', field='more', problem='unknown')
        self.assertStop(dict(good, llvm='libLLVM.dylib'), 'bad-request', field='llvm', problem='not-absolute')
        whole = split.encode({'a': block(), 'b': block(8)})
        for data, why in ((b'', 'missing-header'), (struct.pack('<I', 9), 'symbol-count'), (whole[:-1], 'block-range'),
                          (whole + b'\0', 'blocks-do-not-tile'), (whole.replace(b'b\0', b'a\0', 1), 'duplicate-symbol'),
                          (whole.replace(b'BC\xc0\xde', b'BC\xc0\xdf', 1), 'bitcode-wrapper'),
                          (split.encode({'air_simd_is_first': block()}), 'has-helper')):
            self.assertStop(dict(good, runtime=data), 'input-differs', file='runtime.igil64.split', reason=why)
        for data, why in ((b'\0' * 32, 'not-thin-64-bit'), (compiler(name=b'_other'), 'active-mask-emitter'),
                          (compiler(NE + NE + WORD), 'active-mask-recipe'), (compiler(NE), 'active-mask-recipe')):
            self.assertStop(dict(good, compiler=data), 'input-differs', file='iCBE.dylib', reason=why)
        self.assertStop(dict(good, llvm='/nowhere/libLLVM.dylib'), 'input-differs', file='libLLVM.dylib', reason='cannot-load')
        # the compiler above was repaired before: only an LLVM without its C functions stops it
        self.assertStop(good, 'input-differs', file='libLLVM.dylib', reason='missing-symbol', symbol='LLVMContextCreate')

    @unittest.skipUnless(os.environ.get('QUAD_RUNTIME_OCLP') and os.environ.get('QUAD_RUNTIME_ROW'), 'needs QUAD_RUNTIME_OCLP, QUAD_RUNTIME_ROW')
    def test_real(self):
        oclp = Path(os.environ['QUAD_RUNTIME_OCLP']) / 'payload'
        lines, left = self.run_worker({'llvm': str(oclp / LLVM), 'runtime': str(oclp / '11.7.10' / RUNTIME),
                                       'compiler': str(oclp / '11.7.10' / COMPILER)})
        files = {f['path']: f['sha256'] for f in lines[-1]['result']['files']}
        sums = dict(reversed(line.split('  ')) for line in (Path(os.environ['QUAD_RUNTIME_ROW']) / 'SHA256SUMS').read_text().splitlines())
        self.assertEqual(files['runtime.igil64.split'], sums[RUNTIME])
        self.assertEqual(lines[-1]['result']['counts'], {'helpers': 1218})
        self.assertEqual(left, ['iCBE.dylib', 'runtime.igil64.split'])
        out = Path(self.worker.parent.parent).glob('*/iCBE.dylib')
        made, original = next(out).read_bytes(), (oclp / '11.7.10' / COMPILER).read_bytes()
        self.assertEqual([(i, a, b) for i, (a, b) in enumerate(zip(original, made)) if a != b], [(2395772, 2, 4), (2395928, 1, 0)])


if __name__ == '__main__':
    unittest.main()
