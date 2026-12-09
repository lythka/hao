"""The emit operation against the Python stage it replaces, on a made-up family and provider (no Apple bytes).

python3 ctest_emit.py WORKER: every file the worker writes must equal what tools/build-cache.py --stage family
writes from the same plan, with 1 and 4 threads, as arm64 and as x86_64; and what Python refuses, the worker refuses.
"""
import copy
import hashlib
import json
from pathlib import Path
import struct
import subprocess
import sys
import tempfile
import unittest

WORKER = Path(sys.argv.pop(1)).resolve()
ROOT = Path(__file__).resolve().parents[3] / 'cache/shared-cache'
sys.path.insert(0, str(ROOT / 'src'))
from dyld_rebuild import codesign
from dyld_rebuild.provider_layout import Provider, file_geometry, pack_fixups, place_uniform, provider_plan

BASE = 0x7ff800000000
NAME = 'dyld_shared_cache_x86_64'
GROWTH = 0x4000


def uleb(value):
    out = bytearray()
    while True:
        byte, value = value & 127, value >> 7
        out.append(byte | (128 if value else 0))
        if not value:
            return bytes(out)


def trie(rows):
    """One edge per whole name from the root; child offsets are two-byte ULEBs."""
    out = bytearray([0, len(rows)])
    root = 2 + sum(len(name) + 3 for name, _ in rows)
    nodes = bytearray()
    for name, payload in rows:
        at = root + len(nodes)
        out += name + b'\0' + bytes([(at & 127) | 128, at >> 7])
        nodes += uleb(len(payload)) + payload + b'\0'
    return bytes(out + nodes)


def segment(name, vm, vmsize, offset, filesize, maximum, initial, sections=()):
    out = struct.pack('<II16s4Q4I', 0x19, 72 + 80 * len(sections), name, vm, vmsize, offset, filesize, maximum, initial,
                      len(sections), 0)
    for sect, address, size, where, flags in sections:
        out += struct.pack('<16s16sQQ8I', sect, name, address, size, where, 0, 0, 0, flags, 0, 0, 0)
    return out


def dylib(command, name):
    size = (24 + len(name) + 1 + 7) & ~7
    return struct.pack('<6I', command, size, 24, 2, 0, 0) + name.ljust(size - 24, b'\0')


def macho(commands):
    body = b''.join(commands)
    return struct.pack('<8I', 0xfeedfacf, 0x1000007, 3, 6, len(commands), len(body), 0x85, 0) + body


def put(data, at, value):
    data[at:at + len(value)] = value


def cache_header(data, mappings):
    put(data, 0, b'dyld_v1  x86_64\0')
    count, slides = len(mappings), 568 + 32 * len(mappings)
    struct.pack_into('<II', data, 16, 568, count)
    struct.pack_into('<II', data, 312, slides, count)
    for i, (address, size, offset, maximum, initial, info, info_size) in enumerate(mappings):
        struct.pack_into('<3Q2I', data, 568 + 32 * i, address, size, offset, maximum, initial)
        struct.pack_into('<6Q2I', data, slides + 56 * i, address, size, offset, info, info_size, 0, maximum, initial)
    # What a provider subcache takes from the family's header: platform, OS version, kind, and the last 16 bytes.
    put(data, 104, bytes(range(0x11, 0x19)))
    put(data, 216, bytes(range(0x21, 0x29)))
    put(data, 364, bytes(range(0x31, 0x3d)))
    put(data, 456, bytes(range(0x41, 0x45)))
    struct.pack_into('<II8x', data, 552, 0x1000007, 3)
    struct.pack_into('<3Q', data, 224, BASE, 0x100000000, 0x1000000)
    return slides + 56 * count


def image_lists(data, at, images, strings):
    """Both arrays at AT and the paths at STRINGS; returns the end of the paths."""
    count = len(images)
    struct.pack_into('<II', data, 448, at, count)
    struct.pack_into('<QQ', data, 136, at + 32 * count, count)
    for i, (path, address, uuid, text_size) in enumerate(images):
        struct.pack_into('<3Q2I', data, at + 32 * i, address, 7 + i, 9 + i, strings, 1 + i)
        struct.pack_into('<16sQ2I', data, at + 32 * (count + i), uuid, address, text_size, strings)
        put(data, strings, path + b'\0')
        strings += len(path) + 1
    return strings


def sign(data, identifier, text_size):
    limit = len(data)
    struct.pack_into('<QQ', data, 40, limit, codesign.geometry(limit, identifier)[3])
    return bytes(data) + codesign.emit(data, limit, identifier, text_size)


def family(directory):
    paths = [(b'/usr/lib/libmain.dylib', BASE + 0x1000, bytes([0xc1] * 16), 0x3000),
             (b'/usr/lib/libdep.dylib', BASE + 0x21000, bytes([0xc2] * 16), 0x2000)]
    # The subcache: TEXT with the lists and one image, LINKEDIT.
    sub = bytearray(0x4000)
    end = cache_header(sub, [(BASE + 0x20000, 0x3000, 0, 5, 5, 0, 0), (BASE + 0x23000, 0x1000, 0x3000, 1, 1, 0, 0)])
    strings = image_lists(sub, end, paths, end + 128)
    struct.pack_into('<II', sub, 392, strings, 0)
    exports = trie([(b'_puts', uleb(0) + uleb(0x100)), (b'_open', uleb(0) + uleb(0x200))])
    put(sub, 0x3100, exports)
    put(sub, 0x1000, macho([
        segment(b'__TEXT', BASE + 0x21000, 0x2000, 0x1000, 0x2000, 5, 5, [(b'__text', BASE + 0x21100, 0x200, 0x1100, 0x80000400)]),
        segment(b'__LINKEDIT', BASE + 0x23000, 0x1000, 0x3000, 0x1000, 1, 1),
        dylib(0xd, b'/usr/lib/libdep.dylib'),
        struct.pack('<4I', 0x80000033, 16, 0x3100, len(exports))]))
    put(sub, 88, bytes([0x5b] * 16))
    sub = sign(sub, 'com.example.fixture.01', 0x3000)
    # The main file: TEXT, a gap the extension grows into, DATA with slide information, LINKEDIT.
    main = bytearray(0x7000)
    end = cache_header(main, [(BASE, 0x4000, 0, 5, 5, 0, 0), (BASE + 0x10000, 0x2000, 0x4000, 3, 3, 0x6400, 44),
                              (BASE + 0x14000, 0x1000, 0x6000, 1, 1, 0, 0)])
    subcaches, protected = end + 128, end + 128 + 56
    strings = image_lists(main, end, paths, protected + 16)
    struct.pack_into('<II', main, 392, subcaches, 1)
    struct.pack_into('<16sQ32s', main, subcaches, sub[88:104], 0x20000, b'.01')
    struct.pack_into('<II', main, 512, protected, 1)
    struct.pack_into('<QQ', main, protected, BASE + 0x11000, 0x1000)
    exports = trie([(b'_main_symbol', uleb(0) + uleb(0x800))])
    put(main, 0x6200, exports)
    put(main, 0x6100, struct.pack('<IBBHQ', 1, 0x0f, 1, 0, BASE + 0x1800) + b'\0_main_symbol\0')
    put(main, 0x6400, struct.pack('<6I2Q2H', 2, 4096, 40, 2, 0, 0, 0x00ffff0000000000, BASE, 0x10 // 4, 0x4000))
    put(main, 0x4010, struct.pack('<Q', 0x1800))
    put(main, 0x1000, macho([
        segment(b'__TEXT', BASE + 0x1000, 0x3000, 0x1000, 0x3000, 5, 5, [(b'__text', BASE + 0x1800, 0x100, 0x1800, 0x80000400)]),
        segment(b'__DATA', BASE + 0x10000, 0x2000, 0x4000, 0x2000, 3, 3,
                [(b'__data', BASE + 0x10000, 0x100, 0x4000, 0), (b'__bss', BASE + 0x11000, 0x100, 0, 1)]),
        segment(b'__LINKEDIT', BASE + 0x14000, 0x1000, 0x6000, 0x1000, 1, 1),
        dylib(0xd, b'/usr/lib/libmain.dylib'), dylib(0xc, b'/usr/lib/libdep.dylib'),
        struct.pack('<6I', 2, 24, 0x6100, 1, 0x6110, 14),
        struct.pack('<20I', 0xb, 80, *([0] * 18)),
        struct.pack('<4I', 0x80000033, 16, 0x6200, len(exports)),
        struct.pack('<II16s', 0x1b, 24, bytes([0xc1] * 16))]))
    put(main, 88, bytes([0x5a] * 16))
    main = sign(main, 'com.example.fixture', 0x4000)
    (directory / NAME).write_bytes(main)
    (directory / (NAME + '.01')).write_bytes(sub)


def provider():
    """A library with classic dyld info: a rebase, a bind, an interpose tuple, symbols (one with a stale section
    ordinal), function starts and a signature command that does not go into a cache."""
    data = bytearray(0x3000)
    rebase = bytes([0x11, 0x21, 0x00, 0x51, 0x30, 0x18, 0x51, 0x00])
    bind = bytes([0x11, 0x40]) + b'_puts\0' + bytes([0x51, 0x71, 0x08, 0x90, 0x40]) + b'_open\0' + bytes([0x71, 0x28, 0x90, 0x00])
    exports = trie([(b'_fix', uleb(0) + uleb(0x800))])
    put(data, 0x2000, rebase), put(data, 0x2040, bind), put(data, 0x2080, exports)
    symbols = (struct.pack('<IBBHQ', 1, 0x0f, 1, 0, 0x800) + struct.pack('<IBBHQ', 6, 0x0e, 2, 0, 0x808) +
               struct.pack('<IBBHQ', 12, 0x01, 0, 0x100, 0))
    put(data, 0x2100, symbols), put(data, 0x2140, b'\0_fix\0_hook\0_puts\0')
    put(data, 0x2180, bytes([0x80, 0x10, 0x08, 0]))
    put(data, 0x2200, b'not a signature!')
    struct.pack_into('<Q', data, 0x1000, 0x800)
    struct.pack_into('<Q', data, 0x1020, 0x808)
    put(data, 0, macho([
        segment(b'__TEXT', 0, 0x1000, 0, 0x1000, 5, 5, [(b'__text', 0x800, 0x10, 0x800, 0x80000400)]),
        segment(b'__DATA', 0x1000, 0x1000, 0x1000, 0x1000, 3, 3,
                [(b'__data', 0x1000, 0x20, 0x1000, 0), (b'__interpose', 0x1020, 0x10, 0x1020, 0x0d)]),
        segment(b'__LINKEDIT', 0x2000, 0x1000, 0x2000, 0x1000, 1, 1),
        dylib(0xd, b'/usr/lib/libfixture.dylib'), dylib(0xc, b'/usr/lib/libdep.dylib'),
        struct.pack('<12I', 0x80000022, 48, 0x2000, len(rebase), 0x2040, len(bind), 0, 0, 0, 0, 0x2080, len(exports)),
        struct.pack('<6I', 2, 24, 0x2100, 3, 0x2140, 18),
        struct.pack('<20I', 0xb, 80, *([0] * 18)),
        struct.pack('<4I', 0x26, 16, 0x2180, 4),
        struct.pack('<4I', 0x1d, 16, 0x2200, 16),
        struct.pack('<II16s', 0x1b, 24, bytes(range(0xa0, 0xb0)))]))
    return bytes(data)


def pin(path):
    data = Path(path).read_bytes()
    return dict(path=str(path), size=len(data), sha256=hashlib.sha256(data).hexdigest())


def make_plan(directory):
    """The plan as run_prepare makes it, from the same layout functions; the binds get a made-up target."""
    library = directory / 'libfixture.dylib'
    image = Provider('fixture', library.read_bytes(), '/usr/lib/libfixture.dylib')
    paths = ['/usr/lib/libmain.dylib', '/usr/lib/libdep.dylib', '/usr/lib/libfixture.dylib']
    shape = file_geometry(image, 'com.example.fixture', image_paths=paths, header_size=568)
    occupied = [(BASE, BASE + 0x4000 + GROWTH, 'text'), (BASE + 0x10000, BASE + 0x12000, 'data'),
                (BASE + 0x14000, BASE + 0x15000, 'linkedit'), (BASE + 0x20000, BASE + 0x24000, 'sub')]
    placement = place_uniform(image, shape, occupied, BASE + 0x100000, BASE + 0x10000000, 0x1000000)
    entry = provider_plan(image, shape, placement, '.02')
    entry['image_record'] = dict(key='fixture', path=paths[2], image_index=2)
    entry['input_path'] = str(library)
    for fixup in entry['pointer_fixups']:
        if fixup['kind'] == 'bind':
            fixup.pop('target_status')
            fixup.update(resolution=dict(status='resolved'), target=BASE + 0x21100, target_policy='made up')
    pack_fixups(entry)
    manifest = directory / 'capture-manifest.json'
    files = [pin(directory / NAME), pin(directory / (NAME + '.01'))]
    manifest.write_text(json.dumps(dict(schema=1, build='TEST', images=2, cache_files=2, main=str(directory / NAME),
                                        files=files), indent=2) + '\n')
    capacity = 2 + 16
    text = 0x4000 + capacity * 32
    return dict(
        schema=1, providers=[entry], inputs={row['path']: row for row in files + [pin(library)]},
        source_manifest=dict(path=str(manifest), sha256=pin(manifest)['sha256']),
        base_layout=dict(required_main_text_growth=GROWTH, images_file_offset=0x4000, image_text_file_offset=text,
                         reserved_image_capacity=capacity),
        main_updates=dict(subcache_array_offset=text + capacity * 32, subcache_array_size=2 * 56,
                          extension_end=0x4000 + GROWTH, final_subcache_count=2, final_image_count=3,
                          final_cache_file_count=3),
        preserved_nonfile_reservations=[dict(name='made up', address=BASE + 0x30000, size=0x1000)])


class EmitTests(unittest.TestCase):
    def setUp(self):
        scratch = tempfile.TemporaryDirectory()
        self.addCleanup(scratch.cleanup)
        self.root = Path(scratch.name).resolve()
        self.inputs = self.root / 'inputs'
        self.inputs.mkdir()
        family(self.inputs)
        (self.inputs / 'libfixture.dylib').write_bytes(provider())
        self.plan = make_plan(self.inputs)
        self.manifest = self.inputs / 'capture-manifest.json'
        self.runs = 0

    def write_plan(self, plan=None):
        path = self.inputs / 'provider-plan.json'
        path.write_text(json.dumps(plan or self.plan, indent=2, sort_keys=True) + '\n')
        return path

    def arguments(self, plan):
        return dict(plan=str(plan), plan_sha=pin(plan)['sha256'], manifest=str(self.manifest), manifest_sha=pin(self.manifest)['sha256'])

    def python(self, plan, **changed):
        self.runs += 1
        a = dict(self.arguments(plan), **changed)
        out = self.root / f'python-{self.runs}'
        done = subprocess.run([sys.executable, '-I', '-B', str(ROOT / 'tools/build-cache.py'), '--stage', 'family',
                               '--plan', a['plan'], '--plan-sha256', a['plan_sha'], '--output', str(out),
                               '--source-manifest', a['manifest'], '--source-manifest-sha256', a['manifest_sha']],
                              capture_output=True, text=True)
        return done, out

    def native(self, plan, threads=2, arch=None, close_early=False, **changed):
        self.runs += 1
        a = dict(self.arguments(plan), **changed)
        out = self.root / f'native-{self.runs}'
        out.mkdir()
        request = {'operation': 'emit', 'plan': a['plan'], 'plan-sha256': a['plan_sha'], 'source-manifest': a['manifest'],
                   'source-manifest-sha256': a['manifest_sha'], 'out': str(out), 'threads': threads}
        argv = (['arch', '-' + arch] if arch else []) + [str(WORKER)]
        with subprocess.Popen(['/bin/sh', '-c', 'exec 3>&1; exec "$@" >&2', 'worker', *argv], stdin=subprocess.PIPE,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE, cwd=out) as proc:
            proc.stdin.write(json.dumps(request).encode() + b'\n')
            proc.stdin.flush()
            if close_early:
                proc.stdin.close()
            events = [json.loads(line) for line in proc.stdout]
            code = proc.wait(timeout=20)
        return code, events, out

    def refused(self, plan, reason, **changed):
        """Python refuses it, the worker refuses it with REASON, and nothing is left in the folder."""
        done, out = self.python(plan, **changed)
        self.assertEqual(done.returncode, 1, done.stderr)
        self.assertIn('REFUSED', done.stderr)
        self.assertFalse(out.exists())
        code, events, out = self.native(plan, **changed)
        self.assertEqual(code, 1, events[-1])
        self.assertEqual(events[-1]['stop']['code'], 'input-differs', events[-1])
        self.assertEqual(events[-1]['stop']['facts']['reason'], reason)
        self.assertEqual(list(out.iterdir()), [])

    def test_same_files_as_python(self):
        plan = self.write_plan()
        done, reference = self.python(plan)
        self.assertEqual(done.returncode, 0, done.stderr)
        expected = {p.name: p.read_bytes() for p in reference.iterdir()}
        self.assertEqual(sorted(expected), sorted([NAME, NAME + '.01', NAME + '.02', 'build-report.json', 'image-records.json']))
        report = json.loads(expected['build-report.json'])
        # The made-up provider goes through every rewrite: a repaired symbol, an applied interpose section, a
        # removed command and pointers of both kinds.
        macho_report = report['outputs'][0]['macho']
        self.assertEqual((report['outputs'][0]['pointer_count'], macho_report['removed_commands'], macho_report['relocated_symbols'],
                          len(macho_report['repaired_symbol_sections']), len(macho_report['applied_interpose_sections'])),
                         (2, [0x1d], 2, 1, 1))
        for threads, arch in ((1, None), (4, None), (1, 'x86_64'), (4, 'x86_64')):
            with self.subTest(threads=threads, arch=arch):
                code, events, out = self.native(plan, threads=threads, arch=arch)
                self.assertEqual(code, 0, events[-1])
                self.assertEqual({p.name: p.read_bytes() for p in out.iterdir()}, expected)
                listed = {row['path']: (row['size'], row['sha256']) for row in events[-1]['result']['files']}
                self.assertEqual(listed, {name: (len(data), hashlib.sha256(data).hexdigest()) for name, data in expected.items()})
                self.assertEqual([p['id'] for p in events[1]['plan']], ['emit-read', 'emit-libraries', 'emit-write', 'emit-check'])

    def test_refusals_python_makes(self):
        plan = self.write_plan()
        self.refused(plan, 'plan-digest', plan_sha='0' * 64)
        self.refused(plan, 'source-manifest-pin', manifest_sha='0' * 64)

        def changed(edit):
            plan = copy.deepcopy(self.plan)
            edit(plan)
            return self.write_plan(plan)
        provider = lambda plan: plan['providers'][0]
        cases = {
            'slide-starts-differ': lambda p: provider(p)['placement']['mappings'][1]['slide_info']['page_starts'].__setitem__(0, 2),
            'rebase-target-differs-from-slide': lambda p: provider(p)['pointer_fixups']['rebase_rows'][0].__setitem__(5, BASE),
            'unresolved-provider-bind': lambda p: provider(p)['pointer_fixups']['bindings'][0]['resolution'].update(status='open'),
            'pointer-target-not-representable': lambda p: provider(p)['pointer_fixups']['bindings'][0].update(target=0x1000),
            'source-segment-plan-differs': lambda p: provider(p)['segments'][1]['source'].update(file_size=0x800),
            'nonuniform-section-relocation': lambda p: provider(p)['segments'][1]['sections'][0].update(new_address=1),
            'applied-interpose-differs-from-plan': lambda p: provider(p).update(interpose=[]),
            'provider-image-pool-size': lambda p: provider(p)['geometry']['image_tables'].update(used_end=1),
            'provider-slice-digest': lambda p: provider(p).update(input_sha256='0' * 64),
            'replacement-identity': lambda p: provider(p)['image_record'].update(image_index=0),
            'addition-index': lambda p: provider(p)['image_record'].update(image_index=5),
            'final-graph-count': lambda p: p['main_updates'].update(final_image_count=4),
            'main-subcache-table-overflow': lambda p: p['main_updates'].update(extension_end=0x4100),
            'main-relayout-text-table': lambda p: p['base_layout'].update(image_text_file_offset=0x4100),
            'text-extension-exceeds-gap': lambda p: p['base_layout'].update(required_main_text_growth=0x10000),
            'subcache-order': lambda p: provider(p).update(new_subcache_suffix='.03'),
            'emitted-mappings-or-reservations-overlap': lambda p: p['preserved_nonfile_reservations'][0].update(address=BASE),
            'plan-source-manifest-binding': lambda p: p['source_manifest'].update(sha256='0' * 64),
            'pinned-input-drift': lambda p: p['inputs'][str(self.inputs / 'libfixture.dylib')].update(size=1),
            'plan-schema': lambda p: p.update(schema=2),
        }
        for reason, edit in cases.items():
            with self.subTest(reason=reason):
                self.refused(changed(edit), reason)

    def test_changed_source_page(self):
        # A source byte changed and every pin made again: only the signature knows. Python reads the pages
        # against it before it relays the main file; so does the worker.
        path = self.inputs / NAME
        data = bytearray(path.read_bytes())
        data[0x5000] ^= 1
        path.write_bytes(data)
        self.plan = make_plan(self.inputs)
        self.refused(self.write_plan(), 'code-page-hash')

    def test_input_closed(self):
        # The app goes away at once: a stop and an empty folder, or the whole result when the worker was faster.
        plan = self.write_plan()
        code, events, out = self.native(plan, close_early=True)
        if code:
            self.assertEqual(events[-1]['stop']['code'], 'stopped')
            self.assertEqual(list(out.iterdir()), [])
        else:
            self.assertEqual(len(events[-1]['result']['files']), 5)

    def test_existing_file_is_kept(self):
        plan = self.write_plan()
        out = self.root / 'occupied'
        out.mkdir()
        (out / (NAME + '.02')).write_bytes(b'kept')
        request = self.arguments(plan)
        with subprocess.Popen(['/bin/sh', '-c', 'exec 3>&1; exec "$@" >&2', 'worker', str(WORKER)], stdin=subprocess.PIPE,
                              stdout=subprocess.PIPE, stderr=subprocess.PIPE, cwd=out) as proc:
            proc.stdin.write(json.dumps({'operation': 'emit', 'plan': request['plan'], 'plan-sha256': request['plan_sha'],
                                         'source-manifest': request['manifest'], 'source-manifest-sha256': request['manifest_sha'],
                                         'out': str(out)}).encode() + b'\n')
            proc.stdin.flush()
            events = [json.loads(line) for line in proc.stdout]
            code = proc.wait(timeout=20)
        self.assertEqual((code, events[-1]['stop']['code']), (1, 'cannot-write'), events[-1])
        self.assertEqual([p.name for p in out.iterdir()], [NAME + '.02'])
        self.assertEqual((out / (NAME + '.02')).read_bytes(), b'kept')


if __name__ == '__main__':
    unittest.main()
