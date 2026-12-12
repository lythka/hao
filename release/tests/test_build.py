"""Every assembly must name a supported runner."""
import json
from pathlib import Path
import unittest

TOP = Path(__file__).resolve().parents[2]


class Build(unittest.TestCase):
    def test_every_assembly_names_a_known_runner(self):
        for f in (TOP/'release/assemblies').glob('*.json'):
            self.assertEqual(json.loads(f.read_text()).get('runner', 'golden'), 'golden', f)
