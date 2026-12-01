"""The seed patches as a chain on a fixture Data volume: golden-gate-user-seed, then -user-template (set order), fed
by src/cache/seeds/seeds and src/cache/seeds/template from synthetic harvests. A recipe without a script (golden-gate-user-seed,
and the font, shader and icon caches between them, and -user-template) installs its declared files as the overlays
would: a file of the recipe folder, or an archive of its row unpacked (pipeline/materialize.py archive_tree), after its
preconditions and its requires.os. Runs unprivileged, so owners are checked in the artifacts (src/cache/seeds tests),
not here."""
import json
import os
import plistlib
import shutil
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

TOP = Path(__file__).resolve().parents[3]
sys.path.insert(0, str(TOP / 'src/cache/seeds/tests'))
import test_seeds  # noqa: E402  (the harvest fixture)
import test_template  # noqa: E402  (the first-login home fixture)
import runpy  # noqa: E402
MATERIALIZE = runpy.run_path(str(TOP / 'pipeline/materialize.py'))

CHAIN = ('golden-gate-user-seed', 'golden-gate-user-template')
ROWS = {'golden-gate-user-template': ('user_template_golden_gate', 'user-template')}
TEMPLATE = 'Library/User Template/Non_localized/Library'
SEED = 'Library/Application Support/PerUserSeed'
SHIMS = {'install': '#!/bin/sh\nn=\nfor a do shift; case $n$a in -o|-g) n=1;; 1*) n=;; *) set -- "$@" "$a";; esac; done\n'
                    'exec /usr/bin/install "$@"\n',
         'chown': '#!/bin/sh\nexit 0\n'}


class SeedChainTest(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory()
        self.d = Path(self.tmp.name)
        shims = self.d / 'shims'
        shims.mkdir()
        for name, text in SHIMS.items():
            (shims / name).write_text(text)
            (shims / name).chmod(0o755)
        self.env = dict(os.environ, PATH='%s:%s' % (shims, os.environ.get('PATH', '/usr/bin:/bin:/usr/sbin:/sbin')))

    def tearDown(self):
        self.tmp.cleanup()

    def system(self, build):
        sys_root = self.d / ('sys-' + build)
        p = sys_root / 'System/Library/CoreServices'
        p.mkdir(parents=True)
        (p / 'SystemVersion.plist').write_bytes(plistlib.dumps({'ProductBuildVersion': build}))
        return sys_root

    def artifacts(self):
        h = test_seeds.Fixture(self.d)
        out = self.d / 'artifacts'
        out.mkdir()
        r = test_seeds.run(h.path, '--out', out)
        self.assertEqual(r.returncode, 0, r.stderr)
        # the template artifact names the collecting machine's build: give it the fixture's
        home = test_template.Home(self.d / 'first-login')
        r = test_template.template(home.collect(self.d / 'template-harvest.cpio'), out)
        self.assertEqual(r.returncode, 0, r.stderr)
        record = next(out.glob('user-template-*')) / 'build.json'
        record.write_text(record.read_text().replace('"build": "%s"' % json.loads(record.read_text())['build'],
                                                     '"build": "26B131"'))
        return out

    def data_volume(self):
        data = self.d / 'data'
        (data / TEMPLATE / 'Preferences').mkdir(parents=True)   # the stock template
        return data

    def apply(self, name, data, sys_root, artifacts):
        if not (TOP / 'patches' / name / 'apply.sh').exists():      # no script: its declared files, as the overlays put them
            p = json.loads((TOP / 'patches' / name / 'patch.json').read_text())
            build = plistlib.loads((sys_root / 'System/Library/CoreServices/SystemVersion.plist').read_bytes())[
                'ProductBuildVersion']
            if isinstance(p.get('requires', {}).get('os'), list) and build not in p['requires']['os']:
                return subprocess.CompletedProcess([name], 1, '', '%s: requires %s, System is %s'
                                                   % (name, p['requires']['os'], build))
            for x in p.get('preconditions', []):
                if os.path.lexists(data / x['path']) != x['present']:
                    return subprocess.CompletedProcess([name], 1, '', '%s: %s: %s' % (name, x['path'], x['why']))
            for f in p['files']:
                if f.get('unpack'):
                    row, kind = ROWS[name]
                    src = MATERIALIZE['Sources']({row: str(next(artifacts.glob(kind + '-*')))})
                    files, _, dirs, _ = src.archive_tree(row, f['path'], f['source'], f.get('install'),
                                                         f.get('exclude') or ())
                    for d in sorted(dirs):
                        (data / d).mkdir(parents=True, exist_ok=True)
                    for path, blob in files.items():
                        (data / path).parent.mkdir(parents=True, exist_ok=True)
                        (data / path).write_bytes(blob)
                    continue
                (data / f['path']).parent.mkdir(parents=True, exist_ok=True)
                shutil.copyfile(TOP / 'patches' / name / f['origin']['file'], data / f['path'])
            return subprocess.CompletedProcess([name], 0, '', '')
        folder = self.d / 'hooks' / name
        shutil.rmtree(folder, ignore_errors=True)
        shutil.copytree(TOP / 'patches' / name, folder, ignore=shutil.ignore_patterns('tests'))
        if name in ROWS:
            row, kind = ROWS[name]
            (folder / 'inputs').mkdir()
            (folder / 'inputs' / row).symlink_to(next(artifacts.glob(kind + '-*')))
        return subprocess.run(['sh', '-eu', str(folder / 'apply.sh')], capture_output=True, text=True,
                              env=dict(self.env, DATA=str(data), SYS=str(sys_root), P=str(folder)))

    def test_chain(self):
        artifacts, data, sys_root = self.artifacts(), self.data_volume(), self.system('26B131')
        for name in CHAIN:
            r = self.apply(name, data, sys_root, artifacts)
            self.assertEqual(r.returncode, 0, name + ': ' + r.stdout + r.stderr)
        seed = data / SEED
        self.assertEqual((seed / 'build').read_text(), '26B131')
        # the daemon runs seed.zsh exactly as committed
        plist = plistlib.loads((data / 'Library/LaunchDaemons/local.peruser-seed.plist').read_bytes())
        self.assertEqual(plist['ProgramArguments'][:2], ['/bin/zsh', '-c'])
        self.assertEqual(plist['ProgramArguments'][2],
                         (TOP / 'patches/golden-gate-user-seed/src/seed.zsh').read_text())
        self.assertEqual(plist['WatchPaths'], ['/private/var/db/dslocal/nodes/Default/users'])
        # the User Template: containers by the rule, chronod's cache, Reminders' store
        t = data / TEMPLATE
        self.assertEqual(sorted(p.name for p in (t / 'Containers').iterdir()),
                         ['com.apple.stocks.widget', 'com.apple.weather'])
        self.assertEqual([p for p in t.rglob('*') if p.is_symlink()], [])
        self.assertTrue((t / 'Group Containers/group.com.apple.chronod/chronod/chrono.sql').is_file())
        self.assertTrue((t / 'Group Containers/group.com.apple.reminders/Container_v1/Stores/Data-local.sqlite').is_file())
        self.assertTrue((t / 'Preferences/com.apple.chronod.plist').is_file())

    def test_template_refuses_second_run(self):
        artifacts, data, sys_root = self.artifacts(), self.data_volume(), self.system('26B131')
        self.assertEqual(self.apply('golden-gate-user-template', data, sys_root, artifacts).returncode, 0)
        r = self.apply('golden-gate-user-template', data, sys_root, artifacts)
        self.assertNotEqual(r.returncode, 0)
        self.assertIn('another recipe made them', r.stderr)          # its precondition

    @unittest.skip('the rule is a property of the pinned row: src/cache/seeds/template makes it, and '
                   'patches/golden-gate-user-template/tests checks the row; no script re-checks it')
    def test_template_refuses_rule_breach(self):
        artifacts, data, sys_root = self.artifacts(), self.data_volume(), self.system('26B131')
        art = next(artifacts.glob('user-template-*'))
        x = self.d / 'breach'
        subprocess.run(['ditto', '-x', str(art / 'user-template.cpio'), str(x)], check=True)
        m = x / TEMPLATE / 'Containers/com.apple.weather/.com.apple.containermanagerd.metadata.plist'
        d = plistlib.loads(m.read_bytes())
        d['MCMMetadataSchemaVersion'] = 44
        m.write_bytes(plistlib.dumps(d))
        (art / 'user-template.cpio').unlink()
        subprocess.run(['ditto', '-c', str(x), str(art / 'user-template.cpio')], check=True)
        r = self.apply('golden-gate-user-template', data, sys_root, artifacts)
        self.assertNotEqual(r.returncode, 0)
        self.assertIn('does not follow the template rule', r.stderr)

    def test_template_leaves_out_mail(self):
        """#47: Mail's containers are not shipped (their schema links Data/Library/Mail to ~/Library/Mail; a schema-0
        copy let Mail open its store in the container before containermanagerd's late 0 -> 44 run replaced it)."""
        artifacts, data, sys_root = self.artifacts(), self.data_volume(), self.system('26B131')
        art = next(artifacts.glob('user-template-*'))
        x = self.d / 'mail'
        subprocess.run(['ditto', '-x', str(art / 'user-template.cpio'), str(x)], check=True)
        mail = ('com.apple.mail', 'com.apple.mail.SpotlightIndexExtension', 'com.apple.MailShareExtension')
        for name in mail:
            shutil.copytree(x / TEMPLATE / 'Containers/com.apple.weather', x / TEMPLATE / 'Containers' / name)
        (art / 'user-template.cpio').unlink()
        subprocess.run(['ditto', '-c', str(x), str(art / 'user-template.cpio')], check=True)
        r = self.apply('golden-gate-user-template', data, sys_root, artifacts)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(sorted(p.name for p in (data / TEMPLATE / 'Containers').iterdir()),
                         ['com.apple.stocks.widget', 'com.apple.weather'])

    def test_wrong_build_refused(self):
        artifacts, data, sys_root = self.artifacts(), self.data_volume(), self.system('26B200')
        for name in CHAIN:                      # requires.os: the plan applies neither to another build
            r = self.apply(name, data, sys_root, artifacts)
            self.assertNotEqual(r.returncode, 0, name)
            self.assertIn('is 26B200', r.stderr)

    def test_place_chunk_leaves_out_metalfe(self):
        """chunk_body_as (place_chunk's work, run as the account) as written in seed.zsh: an old seed's com.apple.metalfe (path-bound clang module caches)
        is not placed, com.apple.metal is, and an app's existing tree is kept."""
        text = (TOP / 'patches/golden-gate-user-seed/src/seed.zsh').read_text()
        start = text.index('chunk_body_as() {')
        body = text[start:text.index('\n}\n', start) + 3]
        with tempfile.TemporaryDirectory() as d:
            d = Path(d)
            seed, cache = d / 'seed', d / 'C'
            for bundle in ('com.apple.Preview', 'com.apple.Maps'):
                (seed / 'metal' / bundle / bundle / 'com.apple.metal/0_0').mkdir(parents=True)
                (seed / 'metal' / bundle / bundle / 'com.apple.metal/0_0/functions.data').write_bytes(b'F')
            fe = seed / 'metal/com.apple.Preview/com.apple.Preview/com.apple.metalfe/3BFB57ANS780'
            fe.mkdir(parents=True)
            (fe / 'monolithic_metal-4JF842TLW74.pcm').write_bytes(b'CPCH')
            (seed / 'metal/com.apple.Preview/com.apple.metalfe').mkdir()
            (cache / 'com.apple.Maps').mkdir(parents=True)          # the app made its own tree first
            script = '\n'.join([
                'setopt null_glob', 'zmodload zsh/datetime',
                'zmodload -F zsh/files b:zf_mv b:zf_rm b:zf_mkdir b:zf_chown b:zf_chmod', 'zmodload -F zsh/stat b:zstat',
                'log() { print -r -- "$*" }', 'ms() { REPLY=0 }', 'own() { return 0 }',
                'SEED=%s; typeset -a KEPT; NB=0; NS=0' % seed, body,
                'chunk_body_as seeduser %s/ 0 com.apple.Preview com.apple.Maps' % cache,
                'print "NB=$NB NS=$NS"'])
            r = subprocess.run(['/bin/zsh', '-f', '-c', script], capture_output=True, text=True)
            self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
            self.assertIn('left out 2 com.apple.metalfe tree(s)', r.stdout)
            self.assertIn('NB=1 NS=1', r.stdout)
            placed = cache / 'com.apple.Preview'
            self.assertTrue((placed / 'com.apple.Preview/com.apple.metal/0_0/functions.data').is_file())
            self.assertEqual(list(placed.rglob('com.apple.metalfe')), [])
            self.assertEqual(list((cache / 'com.apple.Maps').iterdir()), [])
            self.assertFalse((cache / '.peruser-seed.stage').exists())
            self.assertTrue(fe.is_dir())                                  # the seed itself is untouched

    def test_seed_zsh_parses(self):
        subprocess.run(['zsh', '-n', str(TOP / 'patches/golden-gate-user-seed/src/seed.zsh')], check=True)


if __name__ == '__main__':
    unittest.main()
