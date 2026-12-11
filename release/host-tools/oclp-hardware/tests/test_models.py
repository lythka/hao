"""models.json, OCLP's model table as oclp-models extracts it.

Host check: the file is in oclp-models' own form (sorted keys, indent 1), every model's patch sets have their file
operations, and the MacBookPro9,2 row selects the recorded profile's patch sets. With OCLP_SOURCE (the pinned OCLP
tree), OCLP_PYTHON and OCLP_SITE (the kit's py/bin/python3.12 and site/) set, it also runs oclp-models again and
requires the same bytes."""
import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest

HERE = Path(__file__).resolve().parents[1]
MODELS = HERE / 'models.json'


class Models(unittest.TestCase):
    def test_form(self):
        t = json.loads(MODELS.read_text())
        self.assertEqual(MODELS.read_text(), json.dumps(t, indent=1, sort_keys=True) + '\n')
        for model, row in t['models'].items():
            for item in row['hardware']:
                for s in item['patchsets']:
                    self.assertIn(s, t['patchsets'], model)
            self.assertEqual(row['patchsets'], list(dict.fromkeys(s for i in row['hardware'] for s in i['patchsets'])),
                             model)

    def test_golden_row(self):
        t = json.loads(MODELS.read_text())
        golden = json.loads((HERE / 'profiles' / 'mbp92.json').read_text())
        self.assertEqual(t['models']['MacBookPro9,2']['patchsets'], golden['patchset_order'])

    @unittest.skipUnless(os.environ.get('OCLP_SOURCE') and os.environ.get('OCLP_PYTHON'),
                         'set OCLP_SOURCE, OCLP_PYTHON (and OCLP_SITE) to extract again')
    def test_extract_again(self):
        t = json.loads(MODELS.read_text())
        with tempfile.TemporaryDirectory() as d:
            out = Path(d) / 'models.json'
            cmd = [os.environ['OCLP_PYTHON'], '-I', str(HERE / 'oclp-models'), '--source', os.environ['OCLP_SOURCE'],
                   '--revision', t['source_commit'], '--out', str(out),
                   '--check-profile', str(HERE.parents[2] / 'pipeline' / 'targets' / 'mbp92.json')]
            if os.environ.get('OCLP_SITE'):
                cmd += ['--site', os.environ['OCLP_SITE']]
            subprocess.run(cmd, check=True, capture_output=True, cwd=d)
            self.assertEqual(out.read_bytes(), MODELS.read_bytes())


if __name__ == '__main__':
    unittest.main()
