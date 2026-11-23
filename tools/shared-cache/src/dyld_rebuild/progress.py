"""Optional progress messages; they never participate in cache output or hashes."""
import json
import os
import subprocess
import time


def emit(event):
    if os.environ.get('HAO_EVENTS'):
        print('@hao ' + json.dumps(event), flush=True)


def activity(text):
    emit(dict(ev='activity', text=text))


def libraries(values, operation):
    total = len(values)
    last = time.monotonic()
    emit(dict(ev='progress', operation=operation, done=0, total=total, unit='libraries'))
    for done, value in enumerate(values, 1):
        yield value
        now = time.monotonic()
        if now - last >= 1 or done == total:
            emit(dict(ev='progress', operation=operation, done=done, total=total, unit='libraries'))
            last = now


def run_logged(command, log):
    process = subprocess.Popen(command, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    try:
        for raw in iter(process.stdout.readline, b''):
            line = raw.decode(errors='replace')
            log.write(line)
            log.flush()
            if line.startswith('@hao '):
                print(line, end='', flush=True)
        code = process.wait()
        if code:
            raise subprocess.CalledProcessError(code, command)
    except BaseException:
        if process.poll() is None:
            process.terminate()
            try:
                process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()
        raise
