"""The recorded-request suite (recorded.py): its expectations for the capture set of real HD 4000 boots and app sweeps
(tests/recorded/26B131.json, checked without the store), and the runner's out-of-process outcomes on synthetic
requests through the stand-in and a fake compiler (an ok, a refusal, an assertion). The replay of the recorded
requests themselves needs the store and Rosetta:

  python3.14 -I metal/adapter/recorded.py run metal/adapter/tests/recorded/26B131.json \\
      --captures STORE/artifacts/metal27-captures-26B131-20261201-9019fc946ec3 --view PACK_TREE --build 26C62 ...
"""
import collections
import json
import os
from pathlib import Path
import runpy
import shutil
import subprocess
import tempfile
import unittest

HERE = Path(__file__).resolve().parent
ADAPTER = HERE.parent
REC = runpy.run_path(str(ADAPTER / 'recorded.py'))
SEED = runpy.run_path(str(ADAPTER / 'replyseed.py'))
MAKE = runpy.run_path(str(ADAPTER / 'make.py'))
EXPECT = HERE / 'recorded' / '26B131.json'
PLUGIN = '/System/Library/Extensions/AppleIntelHD4000GraphicsMTLDriver.bundle/Contents/MacOS/libMTLIntelCompilerPlugin.dylib'

FAKE = r'''
#include <stdlib.h>
#include <string.h>
typedef void (^reply_t)(unsigned, const void *, size_t, const char *);
void *MTLCodeGenServiceCreate(void) { return (void *)0x1000; }
void MTLCodeGenServiceDestroy(void *s) { (void)s; }
int MTLCodeGenServiceSetPluginPath(void *s, const char *p, const void *t, size_t n) { (void)s; (void)p; (void)t; (void)n; return 0; }
void MTLCodeGenServiceBuildRequest(void *s, unsigned plugin, unsigned type, const void *d, size_t n, reply_t cb) {
  (void)s; (void)plugin; (void)type;
  if (n >= 5 && !memcmp(d, "CRASH", 5)) abort();
  if (n >= 4 && !memcmp(d, "FAIL", 4)) { cb(1, NULL, 0, "fake failure"); return; }
  cb(0, "REPLY", 5, NULL);
}
'''


def have_clang():
    return shutil.which('xcrun') and subprocess.run(['xcrun', '--find', 'clang'], capture_output=True).returncode == 0


class Expectations(unittest.TestCase):
    """tests/recorded/26B131.json: 1,933 records of 26B131 laptops (WindowServer's first boots through Setup, then
    desktop and 48 apps), 693 distinct requests."""

    @classmethod
    def setUpClass(cls):
        cls.e = json.loads(EXPECT.read_text())

    def test_the_file_is_consistent(self):
        self.assertEqual(REC['check'](self.e), [])

    def test_counts_and_outcomes(self):
        r = self.e['requests']
        self.assertEqual((self.e['capture_set']['records'], len(r)), (1933, 693))
        self.assertEqual(collections.Counter(e['type'] for e in r.values()), {1: 426, 15: 245, 14: 12, 13: 9, 10: 1})
        for build in ('26B131', '26C62'):
            got = collections.Counter(e['outcome'][build] for e in r.values())
            self.assertEqual(got, {'ok': 692, 'refused': 1}, build)
        refused = [e for e in r.values() if e['outcome']['26C62'] == 'refused']
        self.assertIn('custom_fn', refused[0]['reason']['26C62'])

    def test_every_boot_critical_request_compiles(self):
        ws = {g: e for g, e in self.e['requests'].items() if e['windowserver']}
        self.assertEqual((len(ws), sum(e['windowserver'] for e in ws.values())), (70, 75))
        for g, e in ws.items():
            self.assertEqual(set(e['outcome'].values()), {'ok'}, g)
        r30 = [e for e in ws.values() if 'WindowServer-106-00030.cap' in e['captures']]
        self.assertEqual(len(r30), 1, "QuartzCore's generic fragment shader, 81.5 s on the HD 4000")
        self.assertEqual(r30[0]['type'], 1)

    def test_the_sceneKit_vertex_requests_compile(self):
        """The 44 commonprofile_vert requests the Intel plugin asserted on (hsModule) under the replay runtime that
        lacked 3802's precompiled headers: every one compiles on both builds."""
        caps = {'c03-MTLCompilerService-1241-00052.cap'}
        hits = [e for e in self.e['requests'].values() if caps & set(e['captures'])]
        self.assertEqual(len(hits), 1)
        self.assertEqual(hits[0]['outcome'], {'26B131': 'ok', '26C62': 'ok'})

    def test_check_finds_what_is_wrong(self):
        e = json.loads(json.dumps(self.e))
        g = next(iter(e['requests']))
        e['requests'][g]['outcome']['26C62'] = 'abort'
        self.assertTrue(any('never an expected outcome' in b for b in REC['check'](e)))
        e = json.loads(json.dumps(self.e))
        del e['requests'][g]['outcome']['26B131']
        self.assertTrue(any('outcomes for' in b for b in REC['check'](e)))


@unittest.skipUnless(have_clang(), 'needs Xcode')
class Runner(unittest.TestCase):
    """Each request replays in a process of its own: an assertion in a compiler ends that process only and is an
    abort, a failed compile is a refusal; compare names every difference from the suite."""

    @classmethod
    def setUpClass(cls):
        cls.tmp = Path(tempfile.mkdtemp())
        (cls.tmp / 'fake.c').write_text(FAKE)
        cls.fake = cls.tmp / 'fake.dylib'
        subprocess.run(['xcrun', 'clang', '-dynamiclib', '-O1', str(cls.tmp / 'fake.c'), '-o', str(cls.fake)], check=True)
        cls.h = cls.tmp / 'h'
        subprocess.run(['xcrun', 'clang', '-O1', '-Wno-unused-function', '-DHAO_STANDIN_SOURCE_SHA256="t"',
                        str(HERE / 'standin_harness.c'), '-o', str(cls.h)], check=True)
        subprocess.run(['codesign', '-f', '-s', '-', str(cls.h)], check=True, capture_output=True)
        (cls.tmp / 't.req7').write_bytes(MAKE['template_bytes']())

    @classmethod
    def tearDownClass(cls):
        shutil.rmtree(cls.tmp, ignore_errors=True)

    def env(self):
        return {'PATH': '/usr/bin:/bin', 'HOME': str(self.tmp), 'HAO_MTLCOMPILER_3802': str(self.fake),
                'HAO_MTLCOMPILER_31001': str(self.fake), 'HAO_LLVM_HELPER_31001': str(self.tmp / 'none.dylib'),
                'HAO_METAL_COMPAT': '0', 'HAO_DOWNGRADE_TEMPLATE': str(self.tmp / 't.req7'),
                'HAO_REPLY_STACK': 'ab' * 32, 'HAO_REPLY_CACHE': '0', 'HAO_STANDIN_TYPES': '1'}

    def test_outcomes_out_of_process(self):
        caps, groups, results = self.tmp / 'caps', {}, {}
        caps.mkdir()
        for name, body in (('ok', b'SHADER' * 20), ('refused', b'FAIL' * 20), ('abort', b'CRASH' * 20)):
            f = caps / f'{name}-1-00001.cap'
            SEED['write_cap'](f, {'type': 3, 'plugin': 0, 'seq': 1, 'pid': 1, 'process': name, 'plugin_path': PLUGIN,
                                  'target_data': b'TD', 'request': body})
            c = SEED['read_cap'](f)
            g = SEED['group_id'](c)
            groups[g] = [c]
            results[g] = SEED['replay_one'](self.h, self.env(), f, self.tmp / f'{name}.reply', timeout=60)
            self.assertEqual(results[g]['outcome'], name, results[g])
        expect = {'requests': {g: {'type': 3, 'captures': [Path(groups[g][0]['file']).name],
                                   'outcome': {'26C62': 'ok'}} for g in groups}}
        diff = REC['compare'](expect, '26C62', groups, results)
        self.assertEqual(len(diff), 2, diff)
        self.assertTrue(any('abort, expected ok' in d for d in diff))
        self.assertTrue(any('refused, expected ok: fake failure' in d for d in diff))
        extra = dict(groups, **{'f' * 64: groups[next(iter(groups))]})
        self.assertTrue(any('not in the suite' in d for d in REC['compare'](expect, '26C62', extra, results)))

    def test_classification(self):
        o = SEED['outcome']
        self.assertEqual([o(0, 0, None), o(1, 2, 'x'), o(-6, None, None), o(134, None, None), o('timeout', None, None),
                          o(1, None, None)], ['ok', 'refused', 'abort', 'abort', 'timeout', 'abort'])


if __name__ == '__main__':
    unittest.main()
