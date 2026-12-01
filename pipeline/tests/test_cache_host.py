"""pipeline/cache_host.py and golden-run's host family build: fixtures only, no hdiutil, no producer run."""
import hashlib
import json
import os
from pathlib import Path
import runpy
import shutil
import subprocess
import sys
import tempfile
import types
import unittest
from unittest import mock

TOP = Path(__file__).resolve().parents[2]
HOST = runpy.run_path(str(TOP/'pipeline/cache_host.py'))
RUN = runpy.run_path(str(TOP/'pipeline/golden-run'))


def sha(data):
    return hashlib.sha256(data).hexdigest()


class Views(unittest.TestCase):
    def setUp(self):
        t = tempfile.TemporaryDirectory(); self.addCleanup(t.cleanup); self.root = Path(t.name)
        self.system = self.root/'view'; self.os = self.root/'os'; self.cand = self.root/'overlay'
        for d in (self.system/'usr/lib', self.os/'System/Library/dyld', self.cand/'usr/lib'):
            d.mkdir(parents=True)
        (self.system/'usr/lib/same.dylib').write_bytes(b'same')
        (self.system/'usr/lib/old.dylib').write_bytes(b'old')
        (self.cand/'usr/lib/old.dylib').write_bytes(b'new')
        (self.cand/'usr/lib/retired.dylib').write_bytes(b'retired')
        (self.os/'System/Library/dyld/cache').write_bytes(b'stock')
        self.rows = [dict(view='system', path='/usr/lib/same.dylib', sha256=sha(b'same')),
                     dict(view='system', path='/usr/lib/old.dylib', sha256=sha(b'new')),
                     dict(view='system', path='/usr/lib/retired.dylib', sha256=sha(b'retired')),
                     dict(view='os', path='/System/Library/dyld/cache', sha256=sha(b'stock'))]

    def test_rows_are_completed_from_candidates_by_sha256_only(self):
        wrong = self.root/'wrong'; (wrong/'usr/lib').mkdir(parents=True)
        (wrong/'usr/lib/old.dylib').write_bytes(b'other')
        result = HOST['complete_view'](dict(files=self.rows), self.system, self.os, [wrong, self.cand])
        self.assertEqual((result['matched'], result['missing']), (2, []))
        self.assertEqual(sorted(p['path'] for p in result['placed']), ['/usr/lib/old.dylib', '/usr/lib/retired.dylib'])
        self.assertEqual((self.system/'usr/lib/old.dylib').read_bytes(), b'new')

    def test_a_row_no_source_has_is_missing_and_os_rows_are_never_replaced(self):
        rows = self.rows + [dict(view='system', path='/usr/lib/nowhere', sha256=sha(b'x')),
                            dict(view='os', path='/System/Library/dyld/cache.01', sha256=sha(b'y'))]
        result = HOST['complete_view'](dict(files=rows), self.system, self.os, [self.cand])
        self.assertEqual(result['missing'], ['system:/usr/lib/nowhere', 'os:/System/Library/dyld/cache.01'])
        with self.assertRaises(ValueError):
            HOST['complete_view'](dict(files=[dict(view='system', path='/../x', sha256='0')]), self.system, self.os, [])

    def test_a_code_identity_row_matches_as_the_audit_allows(self):
        row = dict(view='system', path='/usr/lib/same.dylib', sha256=sha(b'signed elsewhere'), code_identity='id')
        result = HOST['complete_view'](dict(files=[row]), self.system, self.os, [], identity=lambda data: 'id')
        self.assertEqual((result['matched'], result['missing']), (1, []))

    def test_copy_tree_keeps_files_links_and_modes(self):
        src = self.root/'src'; (src/'a').mkdir(parents=True)
        (src/'a/f').write_bytes(b'f'); os.chmod(src/'a/f', 0o4555); os.symlink('a/f', src/'l')
        copies, skipped = HOST['copy_tree'](src, self.root/'dst')
        self.assertEqual((copies, skipped), (1, []))
        self.assertEqual(os.readlink(self.root/'dst/l'), 'a/f')
        self.assertEqual(os.stat(self.root/'dst/a/f').st_mode & 0o7777, 0o4755)


class Compare(unittest.TestCase):
    def test_the_fold_fields_of_a_family_against_a_builder_record(self):
        import uuid
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder); family = root/'family'; family.mkdir(); config = root/'config'; config.mkdir()
            header = b'dyld_v1'.ljust(88, b'\0') + uuid.UUID(int=2).bytes
            (family/'dyld_shared_cache_x86_64').write_bytes(header)
            (family/'build.json').write_text(json.dumps(dict(revision=97, git_commit=None, git_dirty=None)))
            (family/'provider-provenance.json').write_text(json.dumps(dict(schema=1, provider_sources={
                'a': dict(install_path='/usr/lib/a.dylib', sha256='1'*64)})))
            (family/'retired-roots.txt').write_text('usr/lib/a.dylib\n')
            (config/'config.json').write_text(json.dumps(dict(cache_uuid=str(uuid.UUID(int=2)),
                                                              files={'dyld_shared_cache_x86_64': sha(header)})))
            record = dict(generator_revision=97, generator_commit=None, generator_dirty=None,
                          installed=['dyld_shared_cache_x86_64'], providers={'usr/lib/a.dylib': '1'*64}, seconds=5)
            log = root/'golden.log'
            log.write_text('STEP x\ngolden-gate-shared-cache: ' + json.dumps({k: v for k, v in record.items() if k != 'providers'}) + '\n')
            self.assertTrue(all(r[3] for r in HOST['compare'](family, config, log)))
            (root/'record.json').write_text(json.dumps(dict(record, generator_commit='abc')))
            rows = {r[0]: r[3] for r in HOST['compare'](family, config, root/'record.json')}
            self.assertEqual(rows, dict(generator_revision=True, generator_commit=False, generator_dirty=True,
                                        installed=True, providers=True))


class Job(unittest.TestCase):
    def test_skips_without_a_cryptex_entry_or_base_and_detaches_what_it_attached(self):
        with tempfile.TemporaryDirectory() as folder:
            root = Path(folder); share = root/'share'; (share/'cryptex-cache/in').mkdir(parents=True)
            calls = []
            def command(args, **kw):
                calls.append(args)
                return types.SimpleNamespace(stdout=b'')
            with self.assertRaisesRegex(HOST['Skip'], 'no cryptex cache entry'):
                HOST['job'](root/'hook', share, root/'store', root/'base', root/'w1', command, say=lambda t: None)
            entry = share/'cryptex-cache/in/k'; entry.mkdir()
            (entry/'entry.json').write_text(json.dumps(dict(app_from_payload=False)))
            with self.assertRaisesRegex(HOST['Skip'], 'no base image'):
                HOST['job'](root/'hook', share, root/'store', root/'base', root/'w2', command, say=lambda t: None)
            self.assertEqual(calls, [])
            # attached images are detached even when a later step fails
            (root/'base/work').mkdir(parents=True); (root/'base/work/disk.img').write_bytes(b'img')
            import plistlib
            def attaching(args, **kw):
                calls.append(args)
                if args[:2] == ['hdiutil', 'attach']:
                    mount = root/('m%d' % len(calls)); mount.mkdir()
                    return types.SimpleNamespace(stdout=plistlib.dumps({'system-entities': [{'mount-point': str(mount)}]}))
                if args[0] == 'cp':
                    shutil.copyfile(args[2], args[3])
                return types.SimpleNamespace(stdout=b'')
            with self.assertRaisesRegex(HOST['Skip'], 'no System and Data'):
                HOST['job'](root/'hook', share, root/'store', root/'base', root/'w3', attaching, say=lambda t: None)
            self.assertEqual([c[:2] for c in calls if c[0] == 'hdiutil'], [['hdiutil', 'attach'], ['hdiutil', 'detach']])
            self.assertIn('diskimage-class=CRawDiskImage', calls[1])


class HostThread(unittest.TestCase):
    def setUp(self):
        t = tempfile.TemporaryDirectory(); self.addCleanup(t.cleanup); self.root = Path(t.name)
        self.share = self.root/'share'; (self.share/'cache-family/in').mkdir(parents=True)
        self.store = self.root/'store'
        self.tool = (self.share/'hooks/03-cache', None)

    def start(self, run_job, record=None, base='/base'):
        record = record or dict(key='K', staged=[])
        with mock.patch.dict(RUN['start_host_family'].__globals__, cache_family_tool=lambda r, s: self.tool,
                             staged_system_image=lambda s: self.root/'fs.dmg'), \
             mock.patch.dict(RUN['DISK'], check=lambda *a: None):
            thread = RUN['start_host_family'](dict(cache_rebuild_hook='cache'), self.share, self.store, record,
                                              base, self.root/'work', None, run_job=run_job)
            if thread: thread.join()
        return record

    def test_a_stored_entry_or_no_base_needs_no_host_build(self):
        self.assertIsNone(RUN['start_host_family']({}, self.share, self.store, dict(key='K', staged=['K']), '/b', '/w', None))
        record = dict(key='K', staged=[])
        self.assertIsNone(RUN['start_host_family']({}, self.share, self.store, record, None, '/w', None))
        self.assertEqual(record['host']['outcome'], 'skipped')

    def test_the_host_family_is_staged_for_the_guest_and_the_marker_cleared(self):
        seen = []
        def run_job(hook, share, store, base, work, command, golden_system=None):
            seen.append((share/'cache-family/in/HOST-PENDING').is_file())
            (store/'K').mkdir(parents=True); (store/'K/entry.json').write_text('{}')
            return dict(key='K', seconds=1.0)
        record = self.start(run_job)
        self.assertEqual(seen, [True])
        self.assertEqual(record['host']['outcome'], 'stored')
        self.assertTrue((self.share/'cache-family/in/K/entry.json').is_file())
        self.assertFalse((self.share/'cache-family/in/HOST-PENDING').exists())

    def test_a_failure_or_skip_leaves_the_build_to_the_guest(self):
        def fails(*a, **k): raise RuntimeError('producer failed')
        def skips(*a, **k): raise RUN['HOST_CACHE']['Skip']('3 inventory files are in no source')
        def other_key(*a, **k): return dict(key='other', seconds=1)
        for job, outcome in ((fails, 'failed'), (skips, 'skipped'), (other_key, 'failed')):
            record = self.start(job)
            self.assertEqual(record['host']['outcome'], outcome)
            self.assertFalse((self.share/'cache-family/in/HOST-PENDING').exists())
            self.assertFalse((self.share/'cache-family/in/K').exists())


class GuestWait(unittest.TestCase):
    def test_the_build_phase_waits_for_the_host_then_builds_if_it_never_comes(self):
        sys.path.insert(0, str(TOP/'patches/golden-gate-shared-cache-install/src'))
        import family_store as F
        with tempfile.TemporaryDirectory() as folder:
            store = F.Store(Path(folder), 'K', say=lambda t: None); (Path(folder)/'in').mkdir()
            self.assertIsNone(store.wait_for_host())
            marker = Path(folder)/'in'/F.PENDING
            # the host finishes after two polls
            marker.write_text('x'); now = [0]; polls = []
            def sleep(seconds):
                now[0] += seconds; polls.append(seconds)
                if len(polls) == 2: marker.unlink()
            self.assertEqual(store.wait_for_host(poll=15, sleep=sleep, clock=lambda: now[0]), 30)
            # the host never finishes: the wait ends at the limit and the family is built (a miss)
            marker.write_text('x'); now = [0]
            def tick(seconds): now[0] += seconds
            self.assertGreaterEqual(store.wait_for_host(limit=600, sleep=tick, clock=lambda: now[0]), 600)
            self.assertTrue(marker.exists())


if __name__ == '__main__':
    unittest.main()
