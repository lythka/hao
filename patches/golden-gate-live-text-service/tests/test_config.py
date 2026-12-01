"""src/config.py on authored OpenCore configs and an authored System (no Apple file)."""
import copy
import hashlib
import importlib.util
import json
from pathlib import Path
import tempfile
import unittest

p = Path(__file__).resolve().parents[1]/'src/config.py'
s = importlib.util.spec_from_file_location('text_service_config', p)
m = importlib.util.module_from_spec(s)
s.loader.exec_module(m)
UMBRELLA = '/usr/lib/hao-live-text/LiveText.dylib'


class ConfigTests(unittest.TestCase):
    def test_only_media_removed_other_policy_unchanged_and_idempotent(self):
        source = {'NVRAM': {'Add': {m.VENDOR: {'revblock': 'gmux,media,pci', 'revpatch': 'sbvmm,f16c'},
                                    m.APPLE: {'boot-args': 'keep  revblock=pci,media,gmux tail',
                                              'csr-active-config': b'original'}},
                            'Delete': {m.VENDOR: ['other']}},
                  'Kernel': {'Add': [{'BundlePath': 'RestrictEvents.kext', 'Enabled': True}]}}
        original = copy.deepcopy(source)
        changed = m.edit(source)
        expected = copy.deepcopy(source)
        expected['NVRAM']['Add'][m.VENDOR]['revblock'] = 'gmux,pci'
        expected['NVRAM']['Add'][m.APPLE]['boot-args'] = 'keep  revblock=pci,gmux tail'
        expected['NVRAM']['Delete'][m.VENDOR].append('revblock')
        self.assertEqual(changed, expected)
        self.assertEqual(source, original)
        self.assertEqual(m.edit(changed), changed)

    def test_oclp_mbp92_config(self):
        """OCLP 3.0.0's MacBookPro9,2 config: revblock=media, revblock already in NVRAM/Delete."""
        delete = ['OCLP-Version', 'OCLP-Model', 'OCLP-Settings', 'revcpu', 'revcpuname', 'revblock', 'revpatch']
        config = {'NVRAM': {'Add': {m.VENDOR: {'revblock': 'media', 'revpatch': 'sbvmm,f16c'},
                                    m.APPLE: {'boot-args': 'keepsyms=1 -lilubetaall'}},
                            'Delete': {m.VENDOR: list(delete)}}}
        changed = m.edit(config)
        self.assertEqual(changed['NVRAM']['Add'][m.VENDOR], {'revblock': 'none', 'revpatch': 'sbvmm,f16c'})
        self.assertEqual(changed['NVRAM']['Delete'][m.VENDOR], delete)
        self.assertEqual(changed['NVRAM']['Add'][m.APPLE]['boot-args'], 'keepsyms=1 -lilubetaall')

    def test_bytes_defaults_and_ambiguous_tokens(self):
        self.assertEqual(m.without_media(b'media\0'), b'none')
        self.assertEqual(m.without_media('pci,media,media'), 'pci')
        self.assertEqual(m.without_media('none'), 'none')
        self.assertEqual(m.edit({})['NVRAM']['Add'][m.VENDOR]['revblock'], 'auto')
        with self.assertRaises(ValueError):
            m.without_media('somemedia')
        with self.assertRaises(ValueError):
            m.edit({'NVRAM': {'Add': {m.APPLE: {'boot-args': 'revblock=media revblock=pci'}}}})

    def runtime(self, system):
        runtime = system/m.RUNTIME
        runtime.mkdir(parents=True)
        want = hashlib.sha256(b'umbrella').hexdigest()
        (runtime/'build.json').write_text(json.dumps(dict(
            unit='src/metal/live-text', compiler_mode='shared', install_root='/' + m.RUNTIME, load_paths=[UMBRELLA],
            files={m.UMBRELLA: want})))
        return runtime, want

    def test_requires_the_installed_runtime(self):
        with tempfile.TemporaryDirectory() as tmp:
            system = Path(tmp).resolve()
            with self.assertRaisesRegex(ValueError, 'MISSING'):
                m.installed_runtime(system)

    def test_either_startup_library_on_disk(self):
        # OCLP's wrapper path (libhelloblur) and the opt-in Metal27 path (libHaoMetalShim), one at a time and both
        self.assertEqual(m.STARTUPS, ('usr/lib/libhelloblur.dylib', 'usr/lib/libHaoMetalShim.dylib'))
        for installed in ([m.STARTUPS[0]], [m.STARTUPS[1]], list(m.STARTUPS)):
            with self.subTest(installed=installed), tempfile.TemporaryDirectory() as tmp:
                system = Path(tmp).resolve()
                runtime, _ = self.runtime(system)
                (runtime/m.UMBRELLA).write_bytes(b'umbrella')
                (system/'usr/lib').mkdir(parents=True, exist_ok=True)
                with self.assertRaisesRegex(ValueError, 'no startup library'):
                    m.installed_runtime(system)
                for p in installed:
                    (system/p).write_bytes(b'mach-o without the load command')
                with self.assertRaisesRegex(ValueError, '/%s does not load' % installed[0]):
                    m.installed_runtime(system)
                for p in installed:
                    (system/p).write_bytes(b'header ' + UMBRELLA.encode() + b'\0 tail')
                self.assertEqual(m.installed_runtime(system), '/' + m.RUNTIME)
                (runtime/m.UMBRELLA).write_bytes(b'changed')
                with self.assertRaisesRegex(ValueError, 'differs'):
                    m.installed_runtime(system)

    def test_either_startup_library_folded_into_the_shared_cache(self):
        for startup in m.STARTUPS:
            with self.subTest(startup=startup), tempfile.TemporaryDirectory() as tmp:
                system = Path(tmp).resolve()
                _, want = self.runtime(system)
                (system/'usr/lib').mkdir(parents=True, exist_ok=True)
                with self.assertRaisesRegex(ValueError, 'neither on disk nor folded with'):
                    m.installed_runtime(system)
                record = system/m.FOLD_RECORD
                record.parent.mkdir(parents=True)
                providers = {UMBRELLA.lstrip('/'): want}
                record.write_text(json.dumps(dict(providers=providers)))
                with self.assertRaisesRegex(ValueError, 'no startup library .* is on disk or folded'):
                    m.installed_runtime(system)
                providers[startup] = '0' * 64
                record.write_text(json.dumps(dict(providers=providers)))
                self.assertEqual(m.installed_runtime(system), '/' + m.RUNTIME)
                other = next(p for p in m.STARTUPS if p != startup)
                (system/other).write_bytes(b'not loaded: the other path\'s library, left on disk by its fold')
                self.assertEqual(m.installed_runtime(system), '/' + m.RUNTIME)
                (system/other).unlink()
                providers[UMBRELLA.lstrip('/')] = '1' * 64
                record.write_text(json.dumps(dict(providers=providers)))
                with self.assertRaisesRegex(ValueError, 'folded with its manifest bytes'):
                    m.installed_runtime(system)
                del providers[startup]
                record.write_text(json.dumps(dict(providers=providers)))
                (system/startup).write_bytes(b'header ' + UMBRELLA.encode() + b'\0 tail')
                with self.assertRaisesRegex(ValueError, 'only /%s is on disk' % startup):
                    m.installed_runtime(system)

if __name__ == '__main__':
    unittest.main()
