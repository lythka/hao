"""Read the native intake worker's three pinned documents at the producer seam."""
import json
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
                    require(terminal is None, 'native cache intake sent data after its terminal message')
                    if 'result' in event or 'stop' in event:
                        terminal = event
            finally:
                proc.stdin.close()
            code = proc.wait()
        require(code == 0 and terminal and 'result' in terminal,
                'native cache intake stopped: ' + str(terminal))
        files = terminal['result']['files']
        expected = {'capture-manifest.json', 'provider-inputs.json', 'run-provenance.json'}
        require(len(files) == 3 and {r['path'] for r in files} == expected and
                {p.name for p in out.iterdir()} == expected, 'native cache intake file list differs')
        pins = {}
        for row in files:
            name = row['path']
            require(not (out / name).is_symlink(), 'native cache intake output is a symlink')
            record = pin(out / name)
            require(record['sha256'] == row['sha256'] and record['size'] == row['size'],
                    'native cache intake output differs: ' + name)
            pins[name] = record
        return pins
    except BaseException:
        shutil.rmtree(out)
        raise
