"""A cut cache image a developer verified when the row was pinned is not checked again: a user's Mac has no developer
tools for check.py, and the same bytes give the same record (cache-dylib-verified.json)."""
import hashlib
import importlib.machinery
import importlib.util
import json
from pathlib import Path
import tempfile
import unittest
from unittest import mock

UNIT = Path(__file__).resolve().parents[1]
loader = importlib.machinery.SourceFileLoader('tahoe_donors_verified', str(UNIT / 'make'))
spec = importlib.util.spec_from_loader(loader.name, loader)
tool = importlib.util.module_from_spec(spec); loader.exec_module(tool)


class Verified(unittest.TestCase):
    def test_known_bytes_take_their_pinned_record_and_others_none(self):
        with tempfile.TemporaryDirectory() as d:
            dylib = Path(d) / 'CoreWiFi'; dylib.write_bytes(b'cut and signed')
            table = Path(d) / 'verified.json'
            record = {'errors': [], 'fixups': 3}
            table.write_text(json.dumps({'images': {hashlib.sha256(b'cut and signed').hexdigest():
                                                    {'image': '/x', 'verification': record}}}))
            self.assertEqual(tool.verified_record(dylib, table), record)
            dylib.write_bytes(b'other bytes')
            self.assertIsNone(tool.verified_record(dylib, table))
            self.assertIsNone(tool.verified_record(dylib, Path(d) / 'missing.json'))

    def test_the_table_holds_the_pinned_rows_record(self):
        """cache-dylib-verified.json's CoreWiFi entry is the record row tahoe_native_donors (r15) carries in
        cache-images.json."""
        doc = json.loads((UNIT / 'cache-dylib-verified.json').read_text())
        self.assertIn('7d8694dd20f714e2f182afbd06296053d220fa6183355b2380dd557a0e64ef08', doc['images'])
        for entry in doc['images'].values():
            self.assertEqual(entry['verification']['errors'], [])

    def test_a_known_image_never_runs_check(self):
        with mock.patch.object(tool, 'verified_record', lambda p, table=None: {'errors': []}):
            check = mock.Mock(side_effect=AssertionError('check.py ran'))
            fake = mock.Mock(extract=lambda *a: {'cache': {}})
            with mock.patch.dict('sys.modules', {'cache_dylib': fake, 'check': mock.Mock(check=check)}), \
                    mock.patch.object(tool.subprocess, 'run'), mock.patch.object(tool.adhoc_signature, 'pin'), \
                    mock.patch.object(tool, 'CACHE_DYLIB', UNIT / 'cache-dylib'):
                record, verified = tool.extract_cache_image('/c', 'dyld_shared_cache_x86_64h', '/S/CoreWiFi', '/d')
            self.assertEqual(verified, {'errors': []})


if __name__ == '__main__':
    unittest.main()
