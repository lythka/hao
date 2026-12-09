"""Read verified worker results at the optional native producer seams."""
import json
import os
from pathlib import Path
import shutil
import subprocess

from .exports import require
from .run_inputs import pin


def prepare_native(worker, os_root, system, build, output, selection):
    out = Path(output).resolve()
    roots = [Path(p).resolve(strict=True) for p in (os_root, system)]
    require(not any(out.is_relative_to(root) for root in roots), 'intake output is inside a source view')
    request = dict(os=str(roots[0]), system=str(roots[1]), build=build,
                   selection=str(Path(selection).resolve(strict=True)), out=str(out))
    return _invoke(worker, out, request, {'capture-manifest.json', 'provider-inputs.json', 'run-provenance.json'})


def audit_native(worker, capture, output):
    """Independently verify the original cache pages and slide chains."""
    from tempfile import TemporaryDirectory
    with TemporaryDirectory(dir=output) as scratch:
        out = Path(scratch) / 'audit'
        request = {'operation': 'source-audit', 'capture': capture['path'],
                   'capture-sha256': capture['sha256'], 'out': str(out)}
        _invoke(worker, out, request, {'source-audit.json'})
        (out / 'source-audit.json').rename(output / 'source-audit.json')


def package_native(worker, tables, headers, names, provider, allocation, output):
    """Package checked metadata reports and refuse overlapping ranges."""
    from tempfile import TemporaryDirectory
    require(not output.exists(), 'ObjC package destination exists')
    with TemporaryDirectory(dir=output.parent) as scratch:
        out = Path(scratch) / 'package'
        request = dict(operation='objc-package', tables=str(tables), headers=str(headers), names=str(names),
                       provider=str(provider), allocation=str(allocation), out=str(out))
        _invoke(worker, out, request, {'recipe.json'})
        os.link(out / 'recipe.json', output)


def native_names(worker, allocation, missing, methods, out):
    """Return selector/class/protocol pools and the offsets needed by method lists."""
    from tempfile import TemporaryDirectory
    with TemporaryDirectory(dir=out.parent) as scratch:
        method_file = Path(scratch) / 'method-types.json'
        method_file.write_text(json.dumps(methods))
        req = dict(operation='objc-names', allocation=str(allocation), missing=str(missing),
                   methods=str(method_file), out=str(out))
        _invoke(worker, out, req, {'selectors.bin','classes.bin','protocols.bin','names.json','method-offsets.json'})
        offsets = out / 'method-offsets.json'
        values = json.loads(offsets.read_bytes())
        offsets.unlink()
        return json.loads((out / 'names.json').read_bytes()), values


def _invoke(worker, out, request, expected):
    executable = Path(worker).resolve(strict=True)
    out.mkdir(mode=0o700)
    try:
        with subprocess.Popen(['/bin/sh', '-c', 'exec 3>&1; exec "$1" >&2', 'cache-intake', str(executable)],
                              stdin=subprocess.PIPE, stdout=subprocess.PIPE, cwd=out) as proc:
            proc.stdin.write(json.dumps(request).encode() + b'\n')
            proc.stdin.flush()
            terminal = None
            try:
                for line in proc.stdout:
                    event = json.loads(line)
                    require(terminal is None, 'native cache worker sent data after its terminal message')
                    if 'result' in event or 'stop' in event:
                        terminal = event
            finally:
                proc.stdin.close()
            code = proc.wait()
        require(code == 0 and terminal and 'result' in terminal,
                'native cache worker stopped: ' + str(terminal))
        files = terminal['result']['files']
        require(len(files) == len(expected) and {r['path'] for r in files} == expected and
                {p.name for p in out.iterdir()} == expected, 'native cache worker file list differs')
        pins = {}
        for row in files:
            name = row['path']
            require(not (out / name).is_symlink(), 'native cache worker output is a symlink')
            record = pin(out / name)
            require(record['sha256'] == row['sha256'] and record['size'] == row['size'],
                    'native cache worker output differs: ' + name)
            pins[name] = record
        return pins
    except BaseException:
        shutil.rmtree(out)
        raise
