"""The native producer switch is explicit and scoped to the requested phases."""
import os
from pathlib import Path
import sys
from unittest import TestCase
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1] / 'src'))
from dyld_rebuild.native_phases import PHASES, workers_for


class NativeSelectionTests(TestCase):
    def test_select_each_or_leave_python(self):
        with patch.dict(os.environ, HAO_NATIVE_SWIFT_ROWS=sys.executable):
            self.assertEqual(workers_for(None, None), {})
        for phase in PHASES:
            self.assertEqual(workers_for(sys.executable, phase), {phase: Path(sys.executable).resolve()})
        self.assertEqual(set(workers_for(sys.executable, 'write-family,verify')), {'write-family', 'verify'})

    def test_incomplete_or_unknown_selection(self):
        for executable, phases in [(None, 'verify'), (sys.executable, None), (sys.executable, 'headers,'),
                                   (sys.executable, 'sidecars,sidecars'), (sys.executable, 'unknown')]:
            with self.subTest(phases=phases), self.assertRaises(ValueError):
                workers_for(executable, phases)


class FamilyPublicationTests(TestCase):
    def test_failed_readback_discards_private_family(self):
        from tempfile import TemporaryDirectory
        from dyld_rebuild.exports import Refusal
        from dyld_rebuild.producer import _destination

        with TemporaryDirectory() as root:
            dest = Path(root) / 'family'
            with self.assertRaises(Refusal), _destination(dest, True) as stage:
                stage.mkdir()
                (stage / 'member').write_bytes(b'partial')
                raise Refusal('member digest differs')
            self.assertFalse(dest.exists())
            self.assertEqual(list(Path(root).iterdir()), [])

    def test_concurrent_publisher_keeps_its_output(self):
        from tempfile import TemporaryDirectory
        from dyld_rebuild.producer import _destination

        with TemporaryDirectory() as root:
            dest = Path(root) / 'family'
            with self.assertRaises(FileExistsError), _destination(dest, True) as stage:
                stage.mkdir()
                (stage / 'member').write_bytes(b'ours')
                dest.mkdir()
                (dest / 'member').write_bytes(b'theirs')
            self.assertEqual((dest / 'member').read_bytes(), b'theirs')
