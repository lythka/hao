"""Live progress from the actual copy path and assembler transport; no disk mutation."""
import contextlib
import importlib.util
import io
import json
import os
from pathlib import Path
import select
import subprocess
import sys
import tempfile
import unittest

STAGES = Path(__file__).resolve().parents[1] / 'stages'
spec = importlib.util.spec_from_file_location('layout_progress', STAGES / 'golden-layout.py')
layout = importlib.util.module_from_spec(spec)
spec.loader.exec_module(layout)


class CopyCounters(unittest.TestCase):
    def test_inventory_avoids_a_target_tree_walk_and_checks_identity(self):
        from unittest import mock
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            (root/'one').write_bytes(b'123')
            os.link(root/'one', root/'two')
            inventory = layout.copy_inventory(root, 'a'*64)
            with mock.patch.object(layout.os, 'walk', side_effect=AssertionError('target walk')):
                progress = layout.CopyProgress(root, inventory, 'a'*64, emit=lambda e: None)
                progress.complete('one'); progress.complete('two')
                self.assertEqual((progress.done, progress.files), (3, 2))
            with self.assertRaisesRegex(ValueError, 'image differs'):
                layout.inventory_entries(inventory, 'b'*64)
            inventory['entries']['../outside'] = [2, 1]
            with self.assertRaisesRegex(ValueError, 'path'):
                layout.inventory_entries(inventory, 'a'*64)

    @unittest.skipIf(os.geteuid() == 0, 'root enters every folder')
    def test_inventory_leaves_out_folders_the_user_cannot_enter(self):
        """Golden Gate's Data template has mode-0600 folders (dslocal nodes/Default): the build Mac's user lists them
        but cannot enter them, even with ownership off. The census leaves them out and names them; it does not stop."""
        with tempfile.TemporaryDirectory() as d:
            root = Path(d)
            (root/'open').write_bytes(b'12')
            locked = root/'nodes'/'Default'
            (locked/'computers').mkdir(parents=True)
            (locked/'users.plist').write_bytes(b'xyz')
            os.chmod(locked, 0o600)
            try:
                inventory = layout.copy_inventory(root, 'a'*64)
            finally:
                os.chmod(locked, 0o700)
            self.assertEqual(sorted(inventory['entries']), ['open'])
            self.assertEqual((inventory['files'], inventory['bytes']), (1, 2))
            self.assertEqual(inventory['unread'], ['nodes/Default'])
            layout.inventory_entries(inventory, 'a'*64)   # still a valid inventory

    def test_completed_bytes_are_unique_and_ambiguous_names_wait(self):
        with tempfile.TemporaryDirectory() as d:
            source = Path(d)
            (source / 'tree').mkdir()
            (source / 'tree' / 'one').write_bytes(b'1234')
            os.link(source / 'tree' / 'one', source / 'tree' / 'hardlink')
            # A newline filename could forge a valid ditto completion record.
            (source / 'tree' / 'evil\ncloned one').write_bytes(b'x')
            events = []
            progress = layout.CopyProgress(source, layout.copy_inventory(source, 'a'*64), 'a'*64, emit=events.append)
            progress.line('4 bytes for ./one\n', 'tree')
            self.assertEqual(progress.done, 0)
            progress.subtree('tree')
            progress.update(force=True)
            self.assertEqual(progress.done, 5)
            self.assertEqual(events[-1]['files_done'], 3)
            self.assertEqual(events[-1]['done'], events[-1]['total'])

    def test_ditto_success_counts_copy_and_symlink_without_changing_semantics(self):
        if sys.platform != 'darwin':
            self.skipTest('ditto runs on macOS')
        with tempfile.TemporaryDirectory() as d:
            source, target = Path(d) / 'source', Path(d) / 'target'
            (source / 'tree').mkdir(parents=True)
            (source / 'tree' / 'spaces in name').write_bytes(b'x' * 8192)
            (source / 'tree' / 'link').symlink_to('spaces in name')
            events = []
            progress = layout.CopyProgress(source, layout.copy_inventory(source, 'a'*64), 'a'*64, emit=events.append)
            with contextlib.redirect_stdout(io.StringIO()):
                progress.copy(source / 'tree', target, 'tree')
            progress.update(force=True)
            self.assertEqual((progress.done, progress.files), (8192, 2))
            self.assertEqual((target / 'spaces in name').read_bytes(), b'x' * 8192)
            self.assertTrue((target / 'link').is_symlink())
            self.assertEqual(events[-1]['byte_kind'], 'logical')

    def test_mismatched_byte_record_is_not_credited(self):
        with tempfile.TemporaryDirectory() as d:
            source = Path(d)
            (source / 'tree').mkdir()
            (source / 'tree' / 'one').write_bytes(b'1234')
            progress = layout.CopyProgress(source, layout.copy_inventory(source, 'a'*64), 'a'*64, emit=lambda ev: None)
            progress.line('400 bytes for ./one\n', 'tree')
            self.assertEqual(progress.done, 0)
            progress.line('4 bytes for ./one\n', 'tree')
            progress.line('4 bytes for ./one\n', 'tree')
            self.assertEqual((progress.done, progress.files), (4, 1))


class Transport(unittest.TestCase):
    def test_event_arrives_while_child_waits_for_receiver(self):
        with tempfile.TemporaryDirectory() as d:
            work = Path(d)
            gate = work / 'receiver-saw-event'
            child = "import time,pathlib; print('@hao '+%r,flush=True); p=pathlib.Path(%r)\nwhile not p.exists(): time.sleep(.02)" % (
                json.dumps(dict(ev='progress', done=1, total=2, unit='files')), str(gate))
            driver = "import runpy,pathlib,sys; g=runpy.run_path(sys.argv[1]); g['Commands'](pathlib.Path(sys.argv[2])).run([sys.executable,'-u','-c',sys.argv[3]])"
            process = subprocess.Popen([sys.executable, '-u', '-c', driver, str(STAGES / 'golden-image.py'), d, child],
                                       stdout=subprocess.PIPE, stderr=subprocess.PIPE)
            try:
                self.assertTrue(select.select([process.stdout], [], [], 10)[0], 'progress buffered until exit')
                line = process.stdout.readline()
                self.assertTrue(line.startswith(b'@hao '), line)
                self.assertIsNone(process.poll())
                gate.touch()
                stdout, stderr = process.communicate(timeout=10)
                self.assertEqual(process.returncode, 0, stderr)
                self.assertIn(line, (work / 'command-000.log').read_bytes())
            finally:
                gate.touch()
                if process.poll() is None:
                    process.kill()
                    process.wait()
