"""The native worker's `emit` at the seam of tools/build-cache.py --stage family.

The worker writes the structural family into a private folder beside the destination; its result (file list, sizes,
SHA-256) is checked against the files before the folder takes its name, so the destination appears complete or
not at all, as the Python stage publishes it.
"""
import ctypes
import json
import os
from pathlib import Path
import tempfile

from .exports import require
from .native_intake import _invoke


def _publish(source, destination):
    # An exclusive rename (RENAME_EXCL of sys/stdio.h): a folder made meanwhile is never replaced.
    libc = ctypes.CDLL('/usr/lib/libSystem.B.dylib', use_errno=True)
    rename = libc.renamex_np
    rename.argtypes = (ctypes.c_char_p, ctypes.c_char_p, ctypes.c_uint)
    rename.restype = ctypes.c_int
    if rename(os.fsencode(source), os.fsencode(destination), 4):
        error = ctypes.get_errno()
        raise OSError(error, os.strerror(error), str(destination))


def emit_native(worker, plan, source, family, threads=None):
    """PLAN and SOURCE are pins {path, size, sha256} of the provider plan and the capture manifest; FAMILY is the
    folder to make. Returns {file name: pin} of what is in it."""
    family = Path(family)
    require(not family.exists() and not family.is_symlink(), 'output already exists')
    require(family.parent.is_dir(), 'output parent does not exist')
    # The names the result must have come from the inputs, not from the worker.
    main = Path(json.loads(Path(source['path']).read_text())['main']).name
    count = json.loads(Path(plan['path']).read_text())['main_updates']['final_cache_file_count']
    expected = {main + (f'.{i:02d}' if i else '') for i in range(count)} | {'build-report.json', 'image-records.json'}
    request = {'operation': 'emit', 'plan': plan['path'], 'plan-sha256': plan['sha256'],
               'source-manifest': source['path'], 'source-manifest-sha256': source['sha256']}
    if threads is not None:
        request['threads'] = threads
    with tempfile.TemporaryDirectory(prefix='.native-emit-', dir=family.parent) as scratch:
        stage = Path(scratch).resolve() / 'family'
        pins = _invoke(worker, stage, dict(request, out=str(stage)), expected)
        stage.chmod(0o755)
        _publish(stage, family)
    return {name: dict(record, path=str(family / name)) for name, record in pins.items()}
