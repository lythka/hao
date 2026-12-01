"""Progress stays cumulative while multiple IPSW members are spooled and images written."""
import contextlib
import hashlib
import io
import json
import os
from pathlib import Path
import runpy
import tempfile
import unittest
from unittest import mock
import zipfile

TOP = Path(__file__).resolve().parents[2]


class StreamProgress(unittest.TestCase):
    def test_spool_and_image_phases_share_one_total(self):
        module = runpy.run_path(str(TOP/'pipeline/unpack/ipsw-stream'))
        namespace = module['progress'].__globals__
        namespace['PROGRESS_TOTAL'], namespace['PROGRESS_DONE'] = 34, 0
        class Pins:
            def open(self, archive, name):
                return archive.open(name)
        output = io.StringIO()
        with tempfile.TemporaryDirectory() as folder, mock.patch.dict(os.environ, HAO_EVENTS='1'), \
             contextlib.redirect_stdout(output), zipfile.ZipFile(io.BytesIO(), 'w') as archive:
            for index, (source_size, image_size) in enumerate(((5,10),(7,12))):
                name = str(index)+'.aea'
                archive.writestr(name, b'a'*source_size)
                module['spool'](archive, Pins(), name, Path(folder)/name)
                data = b'b'*image_size
                module['write_image'](io.BytesIO(data), Path(folder)/(str(index)+'.dmg'),
                                      dict(size=image_size,sha256=hashlib.sha256(data).hexdigest()), str(index))
        events = [json.loads(line[5:]) for line in output.getvalue().splitlines()]
        self.assertEqual([e['done'] for e in events], [5,15,22,34])
        self.assertEqual({e['total'] for e in events}, {34})
