#!/usr/bin/env python3
"""Prepare on the build host; run only in an Intel test guest.

  python3 tests/guest/arm-app.py prepare OUT BUILD
  python3 tests/guest/arm-app.py run OUT

Every execution is bounded. Preparation executes only a standalone native ARM
reference outside any application bundle. The run step requires an unprivileged
Intel guest, never the development host or Rosetta. No installed app is changed.
"""
import hashlib
import json
import os
from pathlib import Path
import plistlib
import shutil
import signal
import struct
import subprocess
import sys


def run(args, expected=0, env=None):
    process = subprocess.Popen([str(x) for x in args], stdout=subprocess.PIPE,
                               stderr=subprocess.PIPE, text=True, env=env,
                               start_new_session=True)
    try:
        stdout, stderr = process.communicate(timeout=60)
    except subprocess.TimeoutExpired:
        os.killpg(process.pid, signal.SIGKILL)
        process.communicate()
        raise
    if process.returncode != expected:
        raise AssertionError((args, process.returncode, stdout, stderr))
    return stdout, stderr


def hashes(root):
    return {str(p.relative_to(root)): hashlib.sha256(p.read_bytes()).hexdigest()
            for p in root.rglob('*') if p.is_file()}


def prepare(out, build):
    if out.exists():
        raise SystemExit('output must be new')
    out.mkdir(parents=True)
    source = Path(__file__).with_suffix('.c')
    app = out / 'Untouched.app'
    main = app / 'Contents/MacOS/Main'
    helper = app / 'Contents/Helpers/Child.app/Contents/MacOS/Child'
    libs = app / 'Contents/Frameworks'
    for p in (main.parent, helper.parent, libs):
        p.mkdir(parents=True)
    for bundle, name in ((app, 'Main'), (helper.parents[2], 'Child')):
        (bundle / 'Contents/Info.plist').write_bytes(plistlib.dumps({
            'CFBundleExecutable': name, 'CFBundleIdentifier': 'org.hao.test.' + name,
            'CFBundlePackageType': 'APPL', 'LSBackgroundOnly': True}))
    arches = ['-arch', 'arm64', '-arch', 'x86_64']
    for name in ('Linked', 'Late'):
        lib = libs / (name + '.dylib')
        run(['clang', *arches, '-dynamiclib', '-DLIBRARY', source,
             '-install_name', '@rpath/' + lib.name, '-o', lib])
        run(['codesign', '-fs', '-', lib])
    run(['clang', *arches, '-DHELPER', source, '-o', helper])
    run(['codesign', '-fs', '-', helper.parents[2]])
    run(['clang', *arches, source, libs / 'Linked.dylib',
         '-Wl,-rpath,@executable_path/../Frameworks', '-o', main])
    run(['codesign', '-fs', '-', app])
    # All reference executable paths are outside application bundles.
    reference = out / 'reference'
    shutil.copytree(app / 'Contents/Frameworks', reference / 'Frameworks')
    (reference / 'MacOS').mkdir()
    for src, dst in ((main, reference / 'MacOS/Main'), (helper, reference / 'Child')):
        run(['lipo', src, '-thin', 'arm64', '-output', dst])
        run(['codesign', '-fs', '-', dst])
    stdout, _ = run([reference / 'MacOS/Main', reference / 'Frameworks/Late.dylib', reference / 'Child'])
    assert stdout.splitlines() == ['main=64', 'linked=64', 'late=64', 'helper=64'], stdout
    (out / 'reference.txt').write_text(stdout)
    shutil.copytree(app, out / 'Entitled.app')
    (out / 'entitlements.plist').write_bytes(plistlib.dumps({'com.apple.security.get-task-allow': True}))
    run(['codesign', '-fs', '-', '--entitlements', out / 'entitlements.plist', out / 'Entitled.app'])
    shutil.copytree(app, out / 'Hardened.app')
    run(['codesign', '-fs', '-', '-o', 'runtime', out / 'Hardened.app'])
    shutil.copytree(app, out / 'Constrained.app')
    (out / 'constraint.plist').write_bytes(plistlib.dumps({'ccat': 0, 'comp': 1, 'reqs': {}, 'vers': 1}))
    run(['codesign', '-fs', '-', '--launch-constraint-self', out / 'constraint.plist', out / 'Constrained.app'])
    shutil.copytree(app, out / 'Restricted.app')
    run(['codesign', '-fs', '-', '-o', 'restrict', out / 'Restricted.app'])
    shutil.copytree(app, out / 'Platform.app')
    # An authored ad-hoc platform-marked ARM CodeDirectory: change only CD
    # metadata, leaving its sealed executable pages intact. Never executed.
    file = out / 'Platform.app/Contents/MacOS/Main'
    data = bytearray(file.read_bytes())
    count = struct.unpack_from('>I', data, 4)[0]
    for i in range(count):
        cpu, sub, off, size, align = struct.unpack_from('>IIIII', data, 8 + 20*i)
        if cpu != 0x100000c:
            continue
        pos = off + 32
        for _ in range(struct.unpack_from('<I', data, off + 16)[0]):
            cmd, length = struct.unpack_from('<II', data, pos)
            if cmd == 0x1d:
                sig = off + struct.unpack_from('<I', data, pos + 8)[0]
                for k in range(struct.unpack_from('>I', data, sig + 8)[0]):
                    kind, relative = struct.unpack_from('>II', data, sig + 12 + 8*k)
                    if kind == 0 or 0x1000 <= kind < 0x1005:
                        data[sig + relative + 38] = 1
            pos += length
    file.write_bytes(data)
    shutil.copytree(app, out / 'Unsigned.app')
    run(['codesign', '--remove-signature', out / 'Unsigned.app/Contents/MacOS/Main'])
    shutil.copytree(app, out / 'SetID.app')
    (out / 'SetID.app/Contents/MacOS/Main').chmod(0o4755)
    shutil.copy2(main, out / 'outside')
    (out / 'Alias.app/Contents/MacOS').mkdir(parents=True)
    (out / 'Alias.app/Contents/MacOS/Main').symlink_to('../../../outside')
    (out / 'launcher').mkdir()
    for name in ('hao', 'libhao.dylib', 'libhao_identity.dylib'):
        shutil.copy2(build / name, out / 'launcher' / name)
    repo = Path(__file__).resolve().parents[2]
    run(['clang', '-arch', 'x86_64', '-I' + str(repo / 'include'),
         repo / 'tests/loader/test_app_policy.c', '-L' + str(build), '-lhao',
         '-Wl,-rpath,@executable_path/launcher', '-o', out / 'policy'])
    run(['codesign', '-fs', '-', out / 'policy'])
    run([out / 'policy', main])
    for name in ('Entitled', 'Hardened', 'Restricted', 'Constrained', 'Platform', 'Unsigned', 'SetID'):
        _, stderr = run([out / 'policy', out / (name + '.app/Contents/MacOS/Main')], expected=126)
        assert 'untouched ARM app' in stderr, stderr
        print(name, 'policy refusal PASS')
    (out / 'hashes.json').write_text(json.dumps(hashes(app), sort_keys=True))
    shutil.copy2(__file__, out / 'test.py')
    print('prepare and native ARM reference PASS')


def execute(out):
    translated = subprocess.run(['sysctl', '-in', 'sysctl.proc_translated'], capture_output=True, text=True, timeout=10)
    # Python itself may run as an ARM guest on the Intel test machine.
    machine = subprocess.run(['/usr/bin/uname', '-m'], capture_output=True, text=True, timeout=10)
    if os.geteuid() == 0 or machine.stdout.strip() != 'x86_64' or translated.stdout.strip() == '1':
        raise SystemExit('run requires an unprivileged Intel test guest')
    app = out / 'Untouched.app'
    main = app / 'Contents/MacOS/Main'
    helper = app / 'Contents/Helpers/Child.app/Contents/MacOS/Child'
    late = app / 'Contents/Frameworks/Late.dylib'
    hao = out / 'launcher/hao'
    before = json.loads((out / 'hashes.json').read_text())
    assert hashes(app) == before
    for mode in ([], ['--interp']):
        stdout, _ = run([hao, *mode, '--arm-app', main, late, helper])
        # Selection is per explicit launch; no inherited helper routing claim.
        assert stdout.splitlines() == ['main=64', 'linked=64', 'late=64', 'helper=86'], stdout
        stdout, _ = run([hao, *mode, '--arm-app', helper])
        assert stdout == 'helper=64\n', stdout
        print('ARM main/libraries and explicit helper PASS', mode)
    stdout, _ = run([main, late, helper])
    assert stdout.splitlines() == ['main=86', 'linked=86', 'late=86', 'helper=86'], stdout
    # Target staging may chown the uploaded tree, which clears set-ID bits.
    (out / 'SetID.app/Contents/MacOS/Main').chmod(0o4755)
    for name in ('Entitled', 'Hardened', 'Restricted', 'Constrained', 'Platform', 'Unsigned', 'SetID'):
        _, stderr = run([hao, '--allow-unsigned', '--arm-app', out / (name + '.app/Contents/MacOS/Main')], expected=126)
        assert 'untouched ARM app' in stderr or 'not code signed' in stderr, stderr
        print(name, 'refusal PASS')
    _, stderr = run([hao, '--arm-app', out / 'outside'], expected=126)
    assert 'inside an application bundle' in stderr
    _, stderr = run([hao, '--arm-app', out / 'Alias.app/Contents/MacOS/Main'], expected=126)
    assert 'inside an application bundle' in stderr
    _, stderr = run([hao, '--arm-app', out / 'Missing.app/Contents/MacOS/Main'], expected=126)
    assert 'open ' in stderr
    env = dict(os.environ, DYLD_PRINT_LIBRARIES='1')
    _, stderr = run([hao, '--arm-app', main], expected=126, env=env)
    assert 'DYLD environment overrides' in stderr
    env = dict(os.environ, HAO_EXEC_FLAGS='a')
    # A stale mode must not affect a fresh ordinary CLI launch outside a bundle.
    stdout, _ = run([hao, out / 'reference/Child'], env=env)
    assert stdout == 'helper=64\n'
    for arch in ('arm64', 'x86_64'):
        run(['codesign', '--verify', '--strict', '--deep', '-a', arch, app])
    assert hashes(app) == before
    print('unchanged original and deep signatures PASS')


if __name__ == '__main__':
    command, directory, *rest = sys.argv[1:]
    if command == 'prepare' and len(rest) == 1:
        prepare(Path(directory).resolve(), Path(rest[0]).resolve())
    elif command == 'run' and not rest:
        execute(Path(directory).resolve())
    else:
        raise SystemExit(__doc__)
