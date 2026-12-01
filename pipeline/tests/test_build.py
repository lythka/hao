"""pipeline/build: an assembly picks its runner; --dry-run prints the command."""
import json, os, subprocess, sys, tempfile, unittest

TOP = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
BUILD = os.path.join(TOP, 'pipeline', 'build')


def dry(*args):
    r = subprocess.run([sys.executable, '-I', BUILD, *args, '--dry-run'], capture_output=True, text=True)
    return r.returncode, r.stdout + r.stderr


class Build(unittest.TestCase):
    def test_golden_assembly_uses_golden_run_with_its_repo(self):
        rc, out = dry('mbp92-26B131-beta-v0.0.1')
        self.assertEqual(rc, 0, out)
        self.assertIn('pipeline/golden-run %s/pipeline/assemblies/mbp92-26B131-beta-v0.0.1.json --repo %s/store/images/mbp92-26B131-beta-v0.0.1'
                      % (TOP, TOP), out)

    def test_repo_flag_overrides(self):
        rc, out = dry('generic-26B131', '--repo', '/tmp/x')
        self.assertEqual(rc, 0, out)
        self.assertIn('generic-26B131.json --repo /tmp/x', out)

    def test_every_assembly_names_a_known_runner(self):
        d = os.path.join(TOP, 'pipeline', 'assemblies')
        for f in os.listdir(d):
            if f.endswith('.json'):
                self.assertIn(json.load(open(os.path.join(d, f))).get('runner', 'golden'), ('golden',), f)

    def test_missing_repo_stops(self):
        with tempfile.NamedTemporaryFile('w', suffix='.json', delete=False) as f:
            json.dump({'schema': 1, 'target': 'mbp92', 'golden_build': 'x', 'donor_build': 'y', 'patch_set': 'z'}, f)
        try:
            rc, out = dry(f.name)
            self.assertNotEqual(rc, 0)
            self.assertIn('no image repository', out)
        finally:
            os.unlink(f.name)


if __name__ == '__main__':
    unittest.main()
