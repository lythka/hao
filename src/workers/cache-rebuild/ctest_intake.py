"""Exercise the worker protocol and real Darwin file formats with small fixtures."""
import hashlib
import json
from pathlib import Path
import plistlib
import struct
import subprocess
import sys
import tempfile
import unittest

WORKER = Path(sys.argv.pop(1))
BASE = 'dyld_shared_cache_x86_64'
MAGIC = b'dyld_v1  x86_64\0'


def macho(kind, install=None):
    name = install.encode() + b'\0' if install else b''
    length = (24 + len(name) + 7) & ~7 if name else 0
    header = struct.pack('<8I', 0xfeedfacf, 0x1000007, 3, kind, int(bool(name)), length, 0, 0)
    command = struct.pack('<6I', 13, length, 24, 0, 0, 0) + name if name else b''
    return header + command.ljust(length, b'\0')


class IntakeTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.os = self.root / 'os'
        self.system = self.root / 'system'
        self.out = self.root / 'out'
        self.out.mkdir()
        self.members = self.os / 'System/Library/dyld'
        self.members.mkdir(parents=True)
        self.header = bytearray(640)
        self.header[:16] = MAGIC
        self.header[88:104] = bytes(range(16))
        self.header[552:568] = bytes(reversed(range(16)))
        self.header[576:580] = b'.01\0'
        struct.pack_into('<II', self.header, 392, 552, 1)
        struct.pack_into('<II', self.header, 448, 608, 1)
        (self.members / BASE).write_bytes(self.header)
        child = bytearray(104)
        child[:16] = MAGIC
        child[88:104] = self.header[552:568]
        (self.members / (BASE + '.01')).write_bytes(child)
        for suffix in ('.atlas', '.map'):
            (self.members / (BASE + suffix)).write_bytes(b'sidecar')
        self.version = Path('System/Library/CoreServices/SystemVersion.plist')
        version = self.system / self.version
        version.parent.mkdir(parents=True)
        version.write_bytes(plistlib.dumps(dict(ProductBuildVersion='26B131', ProductVersion='system')))
        libdir = self.system / 'usr/lib'
        libdir.mkdir(parents=True)
        (libdir / 'dyld').write_bytes(macho(7))
        self.provider = libdir / 'example'
        self.provider.write_bytes(macho(6, '/old/example'))
        self.selection = self.root / 'select.json'
        self.selection.write_text(json.dumps(dict(providers={'test': '/usr/lib/example'})))

    def run_worker(self, **options):
        req = dict(os=str(self.os), system=str(self.system), out=str(self.out),
                   build='26B131', selection=str(self.selection))
        if options.get('operation'):
            req = {'out': str(self.out)}
        req.update(options)
        with subprocess.Popen(['/bin/sh', '-c', 'exec 3>&1; exec "$1" >&2', 'worker', WORKER],
                              stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.PIPE) as proc:
            proc.stdin.write(json.dumps(req).encode() + b'\n')
            proc.stdin.flush()
            events = [json.loads(line) for line in proc.stdout]
            code = proc.wait(timeout=10)
            self.assertEqual(events[0]['worker'], 'cache-rebuild')
            return code, events[-1]

    def start_session(self):
        return subprocess.Popen(['/bin/sh', '-c', 'exec 3>&1; exec "$1" --session >&2', 'worker', WORKER],
                                stdin=subprocess.PIPE, stdout=subprocess.PIPE)

    def send_request(self, proc, **request):
        proc.stdin.write(json.dumps(request).encode() + b'\n')
        proc.stdin.flush()
        self.assertEqual(json.loads(proc.stdout.readline())['worker'], 'cache-rebuild')

    def test_session_dispatches_sequential_requests(self):
        second = self.root / 'second'
        second.mkdir()
        requests = [(self.out, dict(operation='read-cache', threads=16, os=str(self.os),
                                    system=str(self.system), build='26B131', selection=str(self.selection))),
                    (second, dict(operation='verify', family=str(self.members)))]
        with self.start_session() as proc:
            for out, request in requests:
                self.send_request(proc, out=str(out), **request)
                progress = []
                for line in proc.stdout:
                    event = json.loads(line)
                    self.assertNotIn('stop', event)
                    if 'result' in event:
                        files = event['result']['files']
                        break
                    if 'at' in event:
                        progress.append(event)
                else:
                    self.fail('worker exited before the result')
                self.assertTrue(any(e['at'] == request['operation'] for e in progress))
                self.assertEqual({r['path'] for r in files}, {p.name for p in out.iterdir()})
                for record in files:
                    self.assertEqual(record['sha256'], hashlib.sha256((out / record['path']).read_bytes()).hexdigest())
            proc.stdin.close()
            self.assertEqual(proc.wait(timeout=10), 0)
        self.assertTrue((self.out / 'capture-manifest.json').is_file())
        self.assertTrue((second / 'family.json').is_file())

    def test_session_stops_an_active_request(self):
        capture = self.root / 'paths.json'
        capture.write_text(json.dumps({str(i): str(self.provider) for i in range(8192)}))
        with self.start_session() as proc:
            self.send_request(proc, operation='program-dependencies', out=str(self.out),
                              capture=str(capture), **{'capture-sha256': hashlib.sha256(capture.read_bytes()).hexdigest()})
            for line in proc.stdout:
                if json.loads(line).get('at') == 'program-inputs':
                    break
            else:
                self.fail('worker exited before entering the phase')
            proc.stdin.close()
            self.assertEqual(proc.wait(timeout=10), 1)
            self.assertEqual([json.loads(line) for line in proc.stdout][-1]['stop']['code'], 'stopped')
        self.assertEqual(list(self.out.iterdir()), [])

    def test_finished_family_inventory(self):
        code, result = self.run_worker(operation='verify', family=str(self.members))
        self.assertEqual(code, 0, result)
        got = json.loads((self.out / 'family.json').read_bytes())
        self.assertEqual(got['cache_uuid'], '00010203-0405-0607-0809-0a0b0c0d0e0f')
        self.assertEqual(got['files'], {p.name: hashlib.sha256(p.read_bytes()).hexdigest()
                                       for p in self.members.iterdir()})

    def test_finished_family_rejects_symlink(self):
        (self.members / (BASE + '.alias')).symlink_to(self.members / BASE)
        code, _ = self.run_worker(operation='verify', family=str(self.members))
        self.assertNotEqual(code, 0)
        self.assertEqual(list(self.out.iterdir()), [])

    def test_member_copy_preserves_existing_destination(self):
        for suffix in ('.atlas', '.map'):
            (self.members / (BASE + suffix)).unlink()
        collision = self.out / (BASE + '.01')
        collision.write_bytes(b'preexisting')
        code, _ = self.run_worker(operation='write-family', family=str(self.members))
        self.assertNotEqual(code, 0)
        self.assertEqual(list(self.out.iterdir()), [collision])
        self.assertEqual(collision.read_bytes(), b'preexisting')

    def test_source_audit_checks_each_page(self):
        sys.path.insert(0, str(Path(__file__).resolve().parents[2] / 'cache/shared-cache/src'))
        from dyld_rebuild.codesign import geometry, emit
        path = self.members / BASE
        data = bytearray(4096)
        data[:16] = MAGIC
        struct.pack_into('<II', data, 16, 568, 1)
        struct.pack_into('<QQ', data, 40, 4096, geometry(4096, 'audit-fixture')[3])
        struct.pack_into('<II', data, 312, 640, 1)
        struct.pack_into('<QQQII', data, 568, 0x10000, 4096, 0, 1, 1)
        struct.pack_into('<6QII', data, 640, 0x10000, 4096, 0, 0, 0, 0, 1, 1)
        data += emit(data, 4096, 'audit-fixture', 4096)
        capture = self.root / 'capture.json'
        def run():
            path.write_bytes(data)
            capture.write_text(json.dumps(dict(main=str(path), cache_files=1,
                files=[dict(path=str(path),size=len(data),sha256=hashlib.sha256(data).hexdigest())])))
            return self.run_worker(operation='source-audit', capture=str(capture),
                                   **{'capture-sha256': hashlib.sha256(capture.read_bytes()).hexdigest()})
        code, terminal = run()
        self.assertEqual(code, 0, terminal)
        doc = self.out / 'source-audit.json'
        self.assertEqual(json.loads(doc.read_bytes())['signatures'][0]['signature']['pages'], 1)
        doc.unlink()
        data[1024] ^= 1
        code, terminal = run()
        self.assertNotEqual(code, 0)
        self.assertEqual(terminal['stop']['facts']['reason'], 'audit-page-hash')
        self.assertFalse(doc.exists())

    def test_objc_name_pool_locations(self):
        def put(name, data):
            path = self.root / name
            path.write_text(json.dumps(data))
            return str(path)

        layout = {key: dict(address=address, reserve=8) for key, address in
                  [('selector_names', 1024), ('class_names', 2048), ('protocol_names', 4096)]}
        args = dict(operation='objc-names', allocation=put('layout', layout),
                    missing=put('missing', dict(selectors=['b', 'a'], classes=[], protocols=[])),
                    methods=put('methods', ['c', 'b']))
        code, terminal = self.run_worker(**args)
        self.assertEqual(code, 0, terminal)
        self.assertEqual((self.out / 'selectors.bin').read_bytes(), b'a\0b\0c\0')
        self.assertEqual(json.loads((self.out / 'method-offsets.json').read_bytes()), {'b': 1026, 'c': 1028})
        self.assertEqual(json.loads((self.out / 'names.json').read_bytes())['selectors'], {'a': 1024, 'b': 1026})
        for path in self.out.iterdir():
            path.unlink()
        layout['selector_names']['reserve'] = 5
        put('layout', layout)
        code, terminal = self.run_worker(**args)
        self.assertEqual((code, terminal['stop']['facts']['reason']), (1, 'objc-name-overflow'))
        self.assertFalse(list(self.out.iterdir()))

    def test_objc_package_rejects_mismatched_allocation(self):
        for key in ('tables', 'headers', 'names'):
            (self.root / key).mkdir()
        for name, doc in [('tables/report.json', {'allocation': {'sha256': 'different'}}),
                          ('headers/report.json', {}), ('names/names.json', {}), ('provider', {}), ('layout', {})]:
            (self.root / name).write_text(json.dumps(doc))
        code, terminal = self.run_worker(operation='objc-package', tables=str(self.root/'tables'),
                                        headers=str(self.root/'headers'), names=str(self.root/'names'),
                                        provider=str(self.root/'provider'), allocation=str(self.root/'layout'))
        self.assertEqual((code, terminal['stop']['facts']['reason']), (1, 'objc-package-allocation'))
        self.assertFalse(list(self.out.iterdir()))

    def test_objc_table_key_and_empty_buckets(self):
        fixture = self.root / 'selector.input'
        fixture.write_bytes(struct.pack('<4sIIIQQQQII', b'OTW1', 1, 1, 0, 0x1100, 0x1000, 0x800, 8192, 0, 1) + b'a\0')
        table = self.root / 'selector.bin'
        data = bytearray(1056 + 1 + 2 + 8)
        struct.pack_into('<5I', data, 0, 0, 2, 1, 63, 0)
        data[1057] = 33
        struct.pack_into('<i', data, 1059, 0x100)
        table.write_bytes(data)
        args = dict(operation='objc-table-check', fixture=str(fixture), table=str(table))
        code, terminal = self.run_worker(**args)
        self.assertEqual(code, 0, terminal)
        receipt = self.out / 'table-check.json'
        self.assertEqual(json.loads(receipt.read_bytes())['sha256'], hashlib.sha256(data).hexdigest())
        receipt.unlink()
        data[1058] = 33
        table.write_bytes(data)
        self.assertEqual(self.run_worker(**args)[1]['stop']['facts']['reason'], 'objc-table-empty-bucket')
        self.assertFalse(list(self.out.iterdir()))

    def test_objc_header_requires_distinct_final_loader(self):
        path = self.root / 'rows.json'
        row = dict(mh=0x800, pbl=0x1018, version=0, flags=8)
        record = dict(bootstrap=False, addresses=dict(ro=0x1000,rw=0x1100,imageinfo=0x2000), rows=[row])
        path.write_text(json.dumps(record))
        args = dict(operation='objc-headers', input=str(path))
        self.assertEqual(self.run_worker(**args)[1]['stop']['facts']['reason'], 'objc-header-loader-alias')
        row['pbl'] = 0x200
        path.write_text(json.dumps(record))
        self.assertEqual(self.run_worker(**args)[0], 0)
        self.assertEqual((self.out/'ro.bin').read_bytes(), struct.pack('<II3q', 1,24,0x800-0x1008,0x2000-0x1010,0x200-0x1018))
        self.assertEqual((self.out/'imageinfo.bin').read_bytes(), struct.pack('<II',0,8))

    def test_source_objc_requires_the_pinned_capture(self):
        path = self.root/'capture.json'
        path.write_text('{"schema":2}')
        for digest, reason in [('0'*64, 'objc-source-capture'),
                               (hashlib.sha256(path.read_bytes()).hexdigest(), 'objc-source-schema')]:
            code, terminal = self.run_worker(operation='objc-source', capture=str(path), **{'capture-sha256':digest})
            self.assertEqual((code, terminal['stop']['facts']['reason']), (1, reason))
            self.assertFalse(list(self.out.iterdir()))

    def test_native_pins_and_distinct_views(self):
        code, event = self.run_worker()
        self.assertEqual(code, 0, event)
        for row in event['result']['files']:
            b = (self.out / row['path']).read_bytes()
            self.assertEqual((len(b), hashlib.sha256(b).hexdigest()), (row['size'], row['sha256']))
        provenance = json.loads((self.out / 'run-provenance.json').read_text())
        evidence = provenance['build_evidence']
        self.assertEqual(evidence['pristine_os'], evidence['patched_system'])
        self.assertEqual(evidence['patched_system']['product_version'], 'system')
        doc = json.loads((self.out / 'provider-inputs.json').read_text())
        self.assertEqual(doc['inputs']['test']['normalization']['source_install_name'], '/old/example')

    def test_wrong_system_version(self):
        (self.system / self.version).write_bytes(plistlib.dumps(dict(ProductBuildVersion='25A1')))
        self.assertEqual(self.run_worker()[1]['stop']['facts']['reason'], 'product-build')
        self.assertFalse(list(self.out.iterdir()))

    def test_embedded_nul_in_version_fields(self):
        path = self.system / self.version
        original = path.read_bytes()
        for field in ('ProductBuildVersion', 'ProductVersion'):
            with self.subTest(field=field):
                fields = plistlib.loads(original)
                fields[field] += '\0different'
                path.write_bytes(plistlib.dumps(fields, fmt=plistlib.FMT_BINARY))
                code, terminal = self.run_worker()
                self.assertEqual(code, 1)
                self.assertEqual(terminal['stop']['facts'], {'reason': 'plist-string', 'path': str(path.resolve())})
                self.assertFalse(list(self.out.iterdir()))
                path.write_bytes(original)

    def test_absent_and_empty_product_versions(self):
        for fields, expected in [({}, None), (dict(ProductVersion=''), '')]:
            with self.subTest(expected=expected):
                for p in list(self.out.iterdir()):
                    p.unlink()
                (self.system / self.version).write_bytes(plistlib.dumps(dict(ProductBuildVersion='26B131', **fields)))
                code, msg = self.run_worker()
                self.assertEqual(code, 0, msg)
                evidence = json.loads((self.out / 'run-provenance.json').read_text())['build_evidence']
                self.assertEqual(evidence['pristine_os']['product_version'], expected)
                self.assertEqual(evidence['patched_system']['product_version'], expected)

    def test_missing_view_file_stops_without_signal(self):
        missing = self.root / 'missing-os'
        for op, extra in [
            ('read-cache', dict(os=str(missing), system=str(self.system), build='26B131', selection=str(self.selection))),
            ('rebuild', dict(os=str(missing), system=str(self.system), build='26B131', selection=str(self.selection),
                             generator='/bin/true', **{'generator-sha256': '0'*64, 'objc-writer': '/bin/true',
                                                       'swift-conformance-writer': '/bin/true'})),
        ]:
            with self.subTest(operation=op, kind='missing-os'):
                code, terminal = self.run_worker(operation=op, **extra)
                self.assertEqual(code, 1, terminal)
                self.assertEqual(terminal['stop']['code'], 'input-differs')
                self.assertEqual(terminal['stop']['facts']['reason'], 'source-path')
                self.assertFalse(list(self.out.iterdir()))
        (self.system / self.version).unlink()
        for op, extra in [
            ('read-cache', dict(os=str(self.os), system=str(self.system), build='26B131', selection=str(self.selection))),
            ('rebuild', dict(os=str(self.os), system=str(self.system), build='26B131', selection=str(self.selection),
                             generator='/bin/true', **{'generator-sha256': '0'*64, 'objc-writer': '/bin/true',
                                                       'swift-conformance-writer': '/bin/true'})),
        ]:
            with self.subTest(operation=op, kind='missing-system-version'):
                code, terminal = self.run_worker(operation=op, **extra)
                self.assertEqual(code, 1, terminal)
                self.assertEqual(terminal['stop']['code'], 'input-differs')
                self.assertEqual(terminal['stop']['facts']['reason'], 'source-path')
                self.assertFalse(list(self.out.iterdir()))

    def test_pinned_pristine_manifest(self):
        files = [dict(path=str(p), size=p.stat().st_size, sha256=hashlib.sha256(p.read_bytes()).hexdigest())
                 for p in self.members.iterdir()]
        manifest = self.root / 'identity.json'
        manifest.write_text(json.dumps(dict(schema=1, build='26B131', files=files)))
        args = {'pristine-identity': str(manifest), 'pristine-sha256': '0'*64}
        self.assertEqual(self.run_worker(**args)[1]['stop']['facts']['reason'], 'pristine-manifest-hash')
        args['pristine-sha256'] = hashlib.sha256(manifest.read_bytes()).hexdigest()
        code, msg = self.run_worker(**args)
        self.assertEqual(code, 0, msg)
        result = json.loads((self.out / 'run-provenance.json').read_text())
        self.assertEqual(result['build_evidence']['pristine_os']['sha256'], args['pristine-sha256'])

    def test_reserved_provider_key(self):
        self.selection.write_text(json.dumps(dict(providers={'cache_main': '/usr/lib/example'})))
        code, result = self.run_worker()
        self.assertEqual((code, result['stop']['facts']['reason']), (1, 'reserved-provider-key'))
        self.assertFalse(list(self.out.iterdir()))

    def test_universal_provider_from_pinned_source(self):
        thin = self.provider.read_bytes()
        external = self.root / 'external.dylib'
        prefix = struct.pack('>7I', 0xcafebabe, 1, 0x1000007, 3, 4096, len(thin), 12)
        external.write_bytes(prefix.ljust(4096, b'\0') + thin)
        self.provider.unlink()
        profile = dict(providers={'test': '/usr/lib/example'},
                       sources={'test': {'path': str(external), 'sha256': '0' * 64}})
        self.selection.write_text(json.dumps(profile))
        self.assertEqual(self.run_worker()[1]['stop']['facts']['reason'], 'provider-source-hash')
        sha = hashlib.sha256(external.read_bytes()).hexdigest()
        profile['sources']['test']['sha256'] = sha
        self.selection.write_text(json.dumps(profile))
        code, msg = self.run_worker()
        self.assertEqual(code, 0, msg)
        record = json.loads((self.out / 'provider-inputs.json').read_text())['inputs']['test']
        self.assertEqual((record['sha256'], record['slice_offset'], record['slice_sha256']),
                         (sha, 4096, hashlib.sha256(thin).hexdigest()))

    def test_subcache_and_provider_refusals(self):
        child = self.members / (BASE + '.01')
        data = child.read_bytes()
        child.write_bytes(bytes(len(data)))
        self.assertEqual(self.run_worker()[1]['stop']['facts']['reason'], 'subcache-identity')
        child.write_bytes(data)
        self.provider.write_bytes(struct.pack('>7I', 0xcafebabe, 1, 0x1000007, 3, 8, 96, 0))
        self.assertEqual(self.run_worker()[1]['stop']['facts']['reason'], 'slice-range')
        self.provider.unlink()
        self.provider.symlink_to(self.selection)
        self.assertEqual(self.run_worker()[1]['stop']['facts']['reason'], 'source-outside-view')

    def test_existing_output_survives_partial_publication(self):
        old = self.out / 'provider-inputs.json'
        old.write_bytes(b'kept')
        code, terminal = self.run_worker()
        self.assertEqual((code, terminal['stop']['code']), (1, 'cannot-write'))
        self.assertEqual(list(self.out.iterdir()), [old])
        self.assertEqual(old.read_bytes(), b'kept')


if __name__ == '__main__':
    unittest.main()
