"""The native worker's `prepare` at the producer's seam: the provider plan, the import closure and the source baselines."""
import json
from pathlib import Path
import subprocess

from .exports import require
from .run_inputs import pin


def plan_native(worker, intake, intake_pins, build, out):
    """Run the worker into OUT (made by the caller, still empty); return the plan it wrote.

    The worker checks the intake pins and every source file itself. Its result names each file with size and
    SHA-256; they are read back and compared before the plan is used.
    """
    request = {'operation': 'prepare', 'intake': str(intake), 'intake-pins': intake_pins, 'build': build, 'out': str(out)}
    with subprocess.Popen(['/bin/sh', '-c', 'exec 3>&1; exec "$1" >&2', 'cache-prepare', str(Path(worker).resolve(strict=True))],
                          stdin=subprocess.PIPE, stdout=subprocess.PIPE, cwd=out) as process:
        process.stdin.write(json.dumps(request).encode() + b'\n')
        process.stdin.flush()
        terminal = None
        try:
            for line in process.stdout:
                event = json.loads(line)
                require(terminal is None, 'native cache worker sent data after its terminal message')
                if 'result' in event or 'stop' in event:
                    terminal = event
        finally:
            process.stdin.close()
        code = process.wait()
    require(code == 0 and terminal and 'result' in terminal, 'native cache worker stopped: ' + str(terminal))
    files = {row['path']: row for row in terminal['result']['files']}
    present = {str(p.relative_to(out)) for p in out.rglob('*') if p.is_file()}
    baselines = {'source-metadata/' + n for n in (
        'selector-canonical.json', 'class-canonical.json', 'protocol-canonical.json', 'protocol-objects.json',
        'objc-baseline.json', 'swift-baseline.json', 'cached-loader-baseline.json', 'program-inventory.json',
        'source-audit.json')}
    required = {'import-closure.json', 'provider-plan.json', 'objc-transfer.json'} | baselines
    require(required <= set(files) == present and
            all(n in required or n.startswith(('producer-inputs/', 'source-metadata/program-baselines/')) for n in files),
            'native cache worker file list differs')
    for name, row in files.items():
        require(not (out / name).is_symlink(), 'native cache worker output is a symlink')
        record = pin(out / name)
        require(record['sha256'] == row['sha256'] and record['size'] == row['size'], 'native cache worker output differs: ' + name)
    return json.loads((out / 'provider-plan.json').read_text())
