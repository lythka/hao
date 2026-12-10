"""Explicit per-build selection of native producer phases."""
import os
from pathlib import Path

PHASES = ('read-cache', 'prepare', 'emit', 'metadata', 'tables', 'bootstrap', 'package',
          'swift-conformance', 'program-inputs', 'loader-serializer', 'headers',
          'sidecars', 'write-family', 'verify', 'loaders')


def workers_for(worker, phases):
    if phases is None and worker is None:
        return {}
    if not phases or not worker:
        raise ValueError('--worker and --native-phases must be supplied together')
    names = phases.split(',') if isinstance(phases, str) else list(phases)
    if len(names) != len(set(names)):
        raise ValueError('duplicate native phase')
    for name in names:
        if name not in PHASES:
            raise ValueError('unknown native phase ' + repr(name))
    path = Path(worker).resolve()
    if not path.is_file() or not os.access(path, os.X_OK):
        raise ValueError('native worker is not an executable file: ' + str(path))
    return dict.fromkeys(names, path)


def add_options(parser):
    parser.add_argument('--worker', type=Path, help='native cache-rebuild executable')
    parser.add_argument('--native-phases', metavar='PHASE,...', help='comma-separated choices: ' + ', '.join(PHASES))
