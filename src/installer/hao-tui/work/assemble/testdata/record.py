"""Writes python-commands.json: what pipeline/stages/golden-image.py does for each scenario below, with the fakes of its
own tests (pipeline/tests/test_golden_image.py, test_golden_target.py): every command with its capture flag and
environment, and the build record. The Go assembler is given the same configuration and the same answers
(parity_test.go) and its commands are compared with these.

    python3.14 -I -B work/assemble/testdata/record.py [--check]     (from src/installer/hao-tui)
"""
import contextlib
import importlib.util
import io
import json
import os
from pathlib import Path
import subprocess
import sys
from unittest.mock import patch

HERE = Path(__file__).resolve().parent
TESTS = HERE.parents[5] / 'pipeline/tests'
OUT = HERE / 'python-commands.json'


def load(name, path):
    spec = importlib.util.spec_from_file_location(name, path)
    module = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(module)
    return module


target = load('golden_target_tests', TESTS / 'test_golden_target.py')
golden, fixture = target.golden, target.fixture
golden.UNMOUNT_WAIT = 0
LINKS = '/Library\tLibrary\n/private\tprivate\n/pkg\tpkg\n/usr/local\tusr/local\n'


def normalise(value, root):
    return target.normalise(value, root)


def observed(fake, config, root, error):
    record = json.loads((Path(config['work']) / 'build.json').read_text())
    for key in ('date', 'source_sha256', 'configuration_sha256'):
        record.pop(key)
    for row in record['steps']:
        row.pop('started')
        row.pop('seconds', None)
    record.pop('commands')
    environments = []

    def environment(value):
        value = normalise(value, root)
        if value not in environments:
            environments.append(value)
        return environments.index(value)
    rows = [dict(command=normalise(row['command'], root), capture=row['capture'],
                 environment=environment(row['environment'])) for row in fake.entries]
    return dict(commands=rows, environments=environments, record=normalise(record, root), error=normalise(error, root),
                config=normalise(config, root))


def run(config, fake, **more):
    error = None
    with patch.dict(os.environ, target.ENVIRONMENT, clear=True), contextlib.redirect_stdout(io.StringIO()):
        try:
            golden.assemble(config, fake, **more)
        except Exception as caught:
            error = type(caught).__name__ + ': ' + str(caught)
    return error


def scenario(name):
    case = fixture.GoldenImageTests('test_full_order_preserves_golden_identity_and_declared_roles')
    case.setUp()
    try:
        root = str(case.root)
        config = dict(case.config, kernel=root + '/kernel')
        disk = name.startswith('disk')
        if disk:
            del config['image']
            config.update(disk='/dev/disk70', confirm_disk='disk70', disk_identity=target.IDENTITY)
        fake = (target.DiskCommands if disk else target.RecordingCommands)(config)
        second = None
        if name == 'displaced-preboot':
            fake.displace_preboot = True
        elif name == 'hardware-failure':
            fake.fail = lambda a: config['hardware']['tool'] in a
        elif name == 'unmount-failure':
            data = str(Path(config['work']) / 'mnt/data')
            fake.fail = lambda a: a == ['diskutil', 'unmount', data]
        elif name == 'overlays':
            plan = case.root / 'overlay-plan.json'
            modes = {'darwin27-kernel': 'hook', 'golden-gate-userspace': 'hook', 'hao': 'hook', 'selectors': 'overlay',
                     'metal': 'hook', 'esp': 'overlay'}
            steps = [dict(name=n, mode=m, files=[]) for n, m in modes.items()]
            steps[2] = dict(name='hao', mode='overlay', files=[], step=dict(script='src/kc-hook.sh'))
            plan.write_text(json.dumps({'format': 1, 'steps': steps}))
            config['overlays'] = dict(plan=str(plan), files='/share/overlay-files', installer='/staged/golden-overlays.py',
                                      livepatch='/staged/livepatch.py')
        elif name == 'finish':
            config['finish'] = ['snapshot', 'firmlinks']
            base = fake.run

            def finalize(command, env=None, capture=False):
                a = list(map(str, command))
                if a[:3] == ['sh', config['pristine_script'], 'finalize']:
                    Path(a[a.index('--firmlinks-to') + 1]).write_text(LINKS)
                return base(command, env, capture)
            fake.run = finalize
        elif name == 'no-hardware':
            config['hardware'] = None
        elif name == 'opencore-post':
            config['posts'] = config['posts'] + [dict(name='hao-opencore', script='/staged/posts/oc/apply.sh', folder='/staged/posts/oc'),
                                                 dict(name='later', script='/staged/posts/later/apply.sh', folder='/staged/posts/later')]
        elif name == 'cache':
            config['hooks'] = config['hooks'][:2] + [dict(name='cache-fixture', kc_hook='/staged/cache/kc-hook.sh')] + config['hooks'][2:]
            config.update(cache_rebuild_hook='cache-fixture', cache_family='/share/cache-family', cryptex_cache='/share/cryptex-cache')
            config['environment'] = dict(config['environment'], HAO_TARGET_MODEL='MacBookPro9,2', HAO_TARGET_DATA='/kit/target-data.json')
        elif name in ('resume-boot-and-esp', 'resume-after-snapshot'):
            config.update(work=root + '/a/work', image=root + '/a/target.img')
            config['environment'] = dict(config['environment'], LOG=root + '/a/log')
            if name == 'resume-after-snapshot':
                config['posts'] = config['posts'] + [dict(name='second', script='/staged/posts/second/apply.sh', folder='/staged/posts/second'),
                                                     dict(name='third', script='/staged/posts/third/apply.sh', folder='/staged/posts/third')]
                fake.fail = lambda a: '/staged/posts/second/apply.sh' in a
            else:
                fake.fail = lambda a: a[0] == 'ditto' and a[-1].endswith('/mnt/esp')
            fake.config = config
            second = dict(config, work=root + '/b/work', image=root + '/b/target.img',
                          environment=dict(config['environment'], LOG=root + '/b/log'))
        error = run(config, fake)
        result = observed(fake, config, root, error)
        if second:
            prior = json.loads((Path(config['work']) / 'build.json').read_text())
            prior['work'] = config['work']
            fake.fail = None
            fake.config = second
            fake.entries = []
            error = run(second, fake, prior=prior, after_snapshot=name == 'resume-after-snapshot')
            second['image'] = config['image']       # the failed run's image is the one that is used
            result['resumed'] = observed(fake, second, root, error)
        return result
    finally:
        case.doCleanups()


SCENARIOS = ('full', 'displaced-preboot', 'hardware-failure', 'unmount-failure', 'overlays', 'finish', 'no-hardware',
             'opencore-post', 'cache', 'resume-boot-and-esp', 'resume-after-snapshot', 'disk')


def main():
    text = json.dumps({name: scenario(name) for name in SCENARIOS}, indent=1) + '\n'
    if sys.argv[1:] == ['--check']:
        if OUT.read_text() != text:
            print('python-commands.json is not what golden-image.py does now: record it again', file=sys.stderr)
            return 1
        return 0
    OUT.write_text(text)
    return 0


if __name__ == '__main__':
    sys.exit(main())
