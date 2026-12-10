"""A private pair of pipes for the sequential native calls in one mixed build."""
from contextlib import contextmanager
from contextvars import ContextVar
from pathlib import Path
import json
import os
import subprocess

from .exports import require

_current = ContextVar('cache_worker_session', default=None)


def current():
    return _current.get()


def _launch(worker, args, cwd=None):
    # FD 3 carries the existing worker protocol. exec preserves the worker PID.
    return subprocess.Popen(['/bin/sh', '-c', 'exec 3>&1; exec "$@" >&2',
                             'cache-rebuild', str(worker), *args],
                            stdin=subprocess.PIPE, stdout=subprocess.PIPE, cwd=cwd)


class Channel:
    def __init__(self, worker, requests, events, threads):
        self.worker = Path(worker).resolve(strict=True)
        self.requests = requests
        self.events = events
        self.threads = threads
        self.pins = {}

    def call(self, request, persistent):
        if persistent:
            request = dict(request, threads=self.threads)
        self.requests.write(json.dumps(request).encode() + b'\n')
        self.requests.flush()
        terminal = None
        for line in self.events:
            event = json.loads(line)
            require(terminal is None, 'native worker sent data after its result')
            if 'result' in event or 'stop' in event:
                terminal = event
                if persistent:
                    if 'result' in event:
                        counts = event['result'].get('counts', {})
                        print('native progress ' + json.dumps({'counts': counts}), flush=True)
                    break
            elif persistent and ('at' in event or 'plan' in event):
                print('native progress ' + line.decode().rstrip(), flush=True)
        require(terminal is not None and 'result' in terminal,
                'native cache worker stopped: ' + str(terminal))
        return terminal['result']['files']


@contextmanager
def session(worker, threads):
    with _launch(worker, ['--session']) as proc:
        channel = Channel(worker, proc.stdin, proc.stdout, threads)
        token = _current.set(channel)
        print(f'native session pid={proc.pid} threads={threads}', flush=True)
        try:
            yield
        finally:
            _current.reset(token)
            proc.stdin.close()
        require(proc.wait() == 0, 'native session ended unsuccessfully')


def dispatch(worker, out, request):
    channel = _current.get()
    if channel is not None:
        require(Path(worker).resolve(strict=True) == channel.worker, 'native worker changed during build')
        return channel.call(request, True)
    with _launch(worker, [], cwd=out) as proc:
        try:
            files = Channel(worker, proc.stdin, proc.stdout, None).call(request, False)
        finally:
            proc.stdin.close()
        require(proc.wait() == 0, 'native cache worker ended unsuccessfully')
    return files


def child_channel():
    """Lend the pipes only to the producer's synchronous table subprocess."""
    channel = _current.get()
    if channel is None:
        return [], ()
    fds = (channel.requests.fileno(), channel.events.fileno())
    return ['--native-channel', *map(str, fds), str(channel.threads)], fds


@contextmanager
def attached(worker, descriptors):
    if descriptors is None:
        yield
        return
    write_fd, read_fd, threads = descriptors
    with os.fdopen(write_fd, 'wb') as requests, os.fdopen(read_fd, 'rb') as events:
        token = _current.set(Channel(worker, requests, events, threads))
        try:
            yield
        finally:
            _current.reset(token)
