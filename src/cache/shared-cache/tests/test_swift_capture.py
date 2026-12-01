"""Schema-2 runtime capture: return walks, the D template, trace summaries and the target binder (fixtures only)."""
import json
import os
from pathlib import Path
import random
import struct
import subprocess
import sys
import tempfile
import unittest

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'src'))
from dyld_rebuild.swift_runtime_graph import (capture_returns, generate_capture, summarize_capture,  # noqa: E402
                                              template_addresses, thunk_target, write_bundle)
from dyld_rebuild.x86 import Disassembler  # noqa: E402

START = 0x1000


def code_fixture():
    """A: frame, a branch to a switch, a tail jump to B; a noreturn call followed by data that holds c3 bytes."""
    mem = bytearray(b'\xcc' * 0x300)

    def put(address, data):
        mem[address - START:address - START + len(data)] = data

    def rel32(at, size, target):
        return struct.pack('<i', target - (at + size))
    put(0x1000, b'\x55\x48\x89\xe5\x85\xff\x74\x06\x5d')            # push; mov; test; je 0x100e; pop
    put(0x1009, b'\xe9' + rel32(0x1009, 5, 0x1100))                  # jmp B (tail call)
    put(0x100e, b'\x48\x8d\x05' + rel32(0x100e, 7, 0x1040))          # lea table(%rip), %rax
    put(0x1015, b'\xff\xe0')                                         # jmpq *%rax
    put(0x1017, b'\x5d\xc3')                                         # case 0: pop; ret
    put(0x1019, b'\xe8' + rel32(0x1019, 5, 0x1280) + b'\x66\x90')    # case 1: call noreturn; padding
    put(0x1020, b'\xc3' * 0x10)                                      # data (not code) with ret bytes
    put(0x1040, struct.pack('<ii', 0x1017 - 0x1040, 0x1019 - 0x1040))
    put(0x1100, b'\xc3')                                             # B
    put(0x1180, b'\x55\x48\x89\xe5\x5d\xe9' + rel32(0x1185, 5, 0x1100))   # pure thunk to B
    put(0x1200, b'\x48\x89\xfe\xe9' + rel32(0x1203, 5, 0x1180))     # shuffles a register, then jumps to the thunk
    put(0x1280, b'\xff\xe0')                                         # an indirect jump with no table
    code = dict(text=(0x1000, 0x1300), starts=[0x1000, 0x1100, 0x1180, 0x1200, 0x1280],
                data=[(0x1020, 0x1030), (0x1040, 0x1048)], tables={0x1040: [0x1017, 0x1019]})
    return (lambda a, n: bytes(mem[a - START:a - START + n])), code


def profile():
    return dict(schema=2, kind='swift-runtime-capture', cache_uuid='11111111-2222-3333-4444-555555555555',
                cache_base=0x7ff800000000, identity_address=0x7ff800000058,
                anchor=dict(path='/usr/lib/libobjc.A.dylib', segment='__TEXT', address=0x7ff800010000),
                absent=[], untraced_entries=[], scope='test',
                entries=[dict(id=1, kind='generic', symbol='swift_getGenericMetadata', address=0x7ff800001000,
                              fields=['descriptor', 'request'], sources=dict(descriptor='RDX', request='RDI'),
                              inline=[], array=['RSI', 'generic:RDX'], result='response',
                              returns=[0x7ff800001100]),
                         dict(id=2, kind='metatype', symbol='swift_getMetatypeMetadata', address=0x7ff800002000,
                              fields=[], sources={}, inline=['RDI'], array=None, result='pointer',
                              returns=[0x7ff800002040, 0x7ff800001100]),
                         dict(id=3, kind='init-class', symbol='swift_initClassMetadata2', address=0x7ff800003000,
                              fields=['descriptor'], sources=dict(descriptor='RDI'), inline=[], array=None,
                              result='subject', returns=[0x7ff800003010])])


class ReturnWalkTests(unittest.TestCase):
    def setUp(self):
        self.read, self.code = code_fixture()
        self.dis = Disassembler()

    def tearDown(self):
        self.dis.close()

    def test_tail_jumps_and_switch_tables_are_followed_and_data_is_never_probed(self):
        walk = capture_returns(self.dis, self.read, 0x1000, self.code)
        self.assertEqual(walk['returns'], [0x1018, 0x1100])
        self.assertFalse(any(0x1020 <= r < 0x1030 for r in walk['returns']))

    def test_another_entry_is_a_continuation_and_an_unknown_jump_is_reported(self):
        walk = capture_returns(self.dis, self.read, 0x1200, self.code, stops={0x1180})
        self.assertEqual((walk['returns'], walk['continues']), ([], [0x1180]))
        self.assertEqual(capture_returns(self.dis, self.read, 0x1280, self.code)['indirect'], [0x1280])
        outside = dict(self.code, text=(0x1000, 0x1100), starts=[0x1000])
        self.assertEqual(capture_returns(self.dis, self.read, 0x1000, outside)['untraced'], [0x1100])

    def test_only_a_pure_jump_thunk_moves_the_entry(self):
        self.assertEqual(thunk_target(self.dis, self.read, 0x1180, self.code), 0x1100)
        self.assertIsNone(thunk_target(self.dis, self.read, 0x1200, self.code))
        self.assertIsNone(thunk_target(self.dis, self.read, 0x1000, self.code))


class TemplateTests(unittest.TestCase):
    def test_template_binds_by_token_and_reads_each_kind(self):
        script = generate_capture(profile(), seconds=12)
        self.assertEqual(template_addresses(script), ['7ff800000058', '7ff800000060', '7ff800001000', '7ff800001100',
                                                      '7ff800002000', '7ff800002040', '7ff800003000', '7ff800003010'])
        self.assertIn('if((this->fl&128) && (this->dk==17 || this->dk==18)) this->c=*(uint16_t*)copyin(this->d+40,2);',
                      script)
        self.assertIn('cg_arg[tid,this->sp,0]=uregs[R_RDI];', script)            # metatype's inline argument
        self.assertIn('self->cg_cnt=this->c>63?63:this->c;', script)
        self.assertIn('cg_seen[this->ks,this->r,this->f0,this->f1,this->a0]', script)   # DIF takes five keys
        self.assertIn('/cg_kind[tid,uregs[R_RSP]]/', script)
        self.assertIn('copyin(0xCACHEADDR_7ff800000058_END,8)', script)
        self.assertIn('cg_seconds>=12', script)
        self.assertEqual(script.count('pid$target::-:CACHEADDR_7ff800001100_END'), 1)   # shared return site once

    def test_summary_reads_any_record_order_and_checks_identity(self):
        uuid_words = struct.unpack('<QQ', bytes.fromhex('11111111222233334444555555555555'))
        lines = ['B\t11111111-2222-3333-4444-555555555555\t1', f'I\t{uuid_words[0]:x}\t{uuid_words[1]:x}\t2', 'P\t77',
                 'G\t1\t9\t1\t100\t7ff8000a0000\t0\t0\t2\t600000001000\t0', 'A\t9\t1\t0\t7ff8000b0000',
                 'A\t9\t1\t1\t600000002000', 'G\t2\t9\t2\t101\t0\t0\t0\t1\t600000003000\t0',
                 'A\t9\t2\t0\t600000001000', 'G\t3\t10\t1\t99\t600000004000\t0\t0\t0\t1\t0',
                 'K\t1\t5', 'T\t1\t5', 'K\t2\t1', 'T\t2\t1', 'K\t3\t1', 'T\t3\t1', 'E']
        random.Random(3).shuffle(lines)
        result = summarize_capture('\n'.join(lines), '', profile())
        self.assertTrue(result['complete'], result['errors'])
        first, second, third = result['requests']
        self.assertEqual((first['entry'], first['metadata'], first['arguments']), ('init-class', 0x600000004000, []))
        self.assertEqual((second['descriptor'], second['arguments']), (0x7ff8000a0000, [0x7ff8000b0000, 0x600000002000]))
        self.assertEqual((third['entry'], third['arguments'], third['state']), ('metatype', [0x600000001000], 0))
        self.assertEqual(result['entries']['swift_getGenericMetadata'], dict(kind='generic', calls=5, returns=5,
                                                                             results=1))
        broken = summarize_capture('\n'.join(l for l in lines if not l.startswith(('I', 'A\t9\t1\t1'))), '', profile())
        self.assertFalse(broken['complete'])
        self.assertIn('incomplete key', broken['errors'])
        self.assertTrue(any('mapped cache identity' in e for e in broken['errors']))


class FeatureTests(unittest.TestCase):
    def test_feature_counters_are_summarized_and_templated(self):
        uuid_words = struct.unpack('<QQ', bytes.fromhex('11111111222233334444555555555555'))
        p = profile()
        p.update(cache_base=0x7ff800000000, cache_end=0x7ffa00000000, features=[
            dict(id=1, name='dyld-objc-selector-table', symbol='__dyld_get_objc_selector', mode='calls',
                 address=0x7ff800009000, returns=[]),
            dict(id=10, name='objc-selector', symbol='__sel_registerName', mode='where', address=0x7ff800008000,
                 returns=[0x7ff800008040])])
        lines = ['B\t11111111-2222-3333-4444-555555555555\t1', f'I\t{uuid_words[0]:x}\t{uuid_words[1]:x}\t2',
                 'F\t1\t-1\t40', 'F\t10\t-1\t30', 'F\t10\t1\t25', 'F\t10\t2\t4', 'F\t10\t0\t1', 'E']
        result = summarize_capture('\n'.join(lines), '', p)
        self.assertTrue(result['complete'], result['errors'])
        self.assertEqual(result['features']['dyld-objc-selector-table'],
                         dict(symbol='__dyld_get_objc_selector', mode='calls', calls=40))
        self.assertEqual(result['features']['objc-selector'],
                         dict(symbol='__sel_registerName', mode='where', calls=30, null=1, cache=25, runtime=4))
        script = generate_capture(p, 5)
        self.assertIn('pid$target::-:CACHEADDR_7ff800009000_END\n{\n @cf[1,-1]=count();', script)
        self.assertIn('/cf_on[tid,uregs[R_RSP]]==10/', script)
        self.assertIn('this->v<0xCACHEADDR_7ffa00000000_END', script)
        self.assertIn('printa("F\\t%d\\t%d\\t%@d\\n",@cf)', script)


class FieldNameTests(unittest.TestCase):
    def test_a_field_named_like_a_row_key_is_kept_apart(self):
        uuid_words = struct.unpack('<QQ', bytes.fromhex('11111111222233334444555555555555'))
        p = profile()
        p['entries'] = [dict(id=1, kind='fixed-array', symbol='swift_getFixedArrayTypeMetadata', address=0x7ff800005000,
                             fields=['count', 'request'], sources={}, inline=['RDX'], array=None, result='response',
                             returns=[0x7ff800005040])]
        lines = ['B\t11111111-2222-3333-4444-555555555555\t1', f'I\t{uuid_words[0]:x}\t{uuid_words[1]:x}\t2',
                 'G\t1\t9\t1\t100\t4\t0\t0\t1\t600000001000\t0', 'A\t9\t1\t0\t7ff8000b0000', 'E']
        result = summarize_capture('\n'.join(lines), '', p)
        self.assertTrue(result['complete'], result['errors'])
        row = result['requests'][0]
        self.assertEqual((row['field_count'], row['count'], row['arguments']), (4, 1, [0x7ff8000b0000]))


class DriverTests(unittest.TestCase):
    def test_binder_needs_only_sh_sed_and_vmmap(self):
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            bundle = write_bundle(profile(), d / 'bundle', seconds=20)
            vmmap = d / 'vmmap'
            vmmap.write_text('#!/bin/sh\necho "__TEXT                   7ff810010000-7ff810020000 [   64K] '
                             'r-x/r-x SM=COW          /usr/lib/libobjc.A.dylib"\n')
            vmmap.chmod(0o755)
            env = dict(os.environ, SWIFTMETA_VMMAP=str(vmmap))
            subprocess.run(['/bin/sh', str(bundle / 'capture.sh'), '--process', 'ControlCenter', '--out',
                            str(d / 'out'), '--bind-only', '--seconds', '7'], check=True, env=env,
                           capture_output=True)
            bound = (d / 'out/capture.d').read_text()
            self.assertEqual((d / 'out/slide.txt').read_text(), '10000000\n')
            self.assertNotIn('CACHEADDR_', bound)
            self.assertIn('pid$target::-:7ff810001000\n', bound)
            self.assertIn('copyin(0x7ff810000058,8)', bound)
            self.assertIn('cg_seconds>=7', bound)
            self.assertEqual(json.loads((d / 'out/profile.json').read_text())['cache_uuid'], profile()['cache_uuid'])
            other = d / 'runtime.d'
            other.write_text('pid$target::-:CACHEADDR_7ff800004000_END\n{ x=1; }\n')
            subprocess.run(['/bin/sh', str(bundle / 'capture.sh'), '--bind-only', '--template', str(other),
                            '--out', str(d / 'probes')], check=True, env=env, capture_output=True)
            self.assertEqual((d / 'probes/runtime.d').read_text(), 'pid$target::-:7ff810004000\n{ x=1; }\n')
            refused = subprocess.run(['/bin/sh', str(bundle / 'capture.sh'), '--process', 'Control;Center',
                                      '--out', str(d / 'x')], env=env, capture_output=True, text=True)
            self.assertNotEqual(refused.returncode, 0)
            subprocess.run(['/bin/sh', str(bundle / 'capture.sh'), '--process', 'System Settings', '--out',
                            str(d / 'spaced'), '--bind-only'], check=True, env=env, capture_output=True)
            refused = subprocess.run(['/bin/sh', str(bundle / 'capture.sh'), '--process', 'Safari', '--open',
                                      'Safari', '--out', str(d / 'z')], env=env, capture_output=True, text=True)
            self.assertIn('--open needs --user', refused.stderr)
            refused = subprocess.run(['/bin/sh', str(bundle / 'capture.sh'), '--process', 'Safari', '--open',
                                      'Safari', '--relaunch', 'gui/501/x', '--user', '501', '--out', str(d / 'w')],
                                     env=env, capture_output=True, text=True)
            self.assertIn('not both', refused.stderr)
            refused = subprocess.run(['/bin/sh', str(bundle / 'capture.sh'), '--process', 'ControlCenter',
                                      '--hao-env', 'HAO_INTERP', '--user', '501', '--out', str(d / 'y')],
                                     env=env, capture_output=True, text=True)
            self.assertIn('not allowed', refused.stderr)


if __name__ == '__main__':
    unittest.main()
