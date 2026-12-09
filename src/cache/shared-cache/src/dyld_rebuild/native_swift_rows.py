"""Optional native canonicalization before Apple's existing Swift table writer."""
from pathlib import Path
import struct
from tempfile import TemporaryDirectory

from .exports import require
from .native_intake import _invoke
from .run_inputs import pin


def canonical_input(worker, kind_index, rows, read_name, destination):
    """Write sorted SWC1 and return its size for the independent output check."""
    if not isinstance(rows, (list, tuple)):
        rows = list(rows)
    require(len(rows) <= 1_000_000, 'conformance count exceeds bound')
    with TemporaryDirectory(dir=destination.parent) as scratch:
        directory = Path(scratch)
        raw = directory/'raw'
        with raw.open('wb') as f:
            f.write(struct.pack('<III', 0x31435753, kind_index, len(rows)))
            for key, protocol, value in rows:
                require(all(type(v) is int and 0 <= v < 1 << 64 for v in (key, protocol, value)),
                        'invalid conformance word')
                f.write(struct.pack('<QQQ', key, protocol, value))
                if kind_index == 2:
                    offset, length = key & ((1 << 48) - 1), key >> 48
                    require(offset + max(length, 1) <= 1 << 36, 'foreign name extent exceeds oracle bound')
                    name = read_name(offset, length)
                    require(len(name) == length, 'truncated foreign identity')
                    f.write(name)
        output = directory/'canonical'
        _invoke(worker, output, {'operation': 'swift-conformance-rows', 'capture': str(raw.resolve()),
                                 'capture-sha256': pin(raw)['sha256'], 'out': str(output.resolve())}, {'rows.input'})
        (output/'rows.input').rename(destination)
    return len(rows)


def canonical_words(source, kind_index, count):
    """Stream canonical rows for comparison with the independent table decoder."""
    with source.open('rb') as f:
        require(f.read(12) == struct.pack('<III', 0x31435753, kind_index, count), 'bad canonical row header')
        for _ in range(count):
            words = struct.unpack('<QQQ', f.read(24))
            if kind_index == 2:
                size = words[0] >> 48
                require(len(f.read(size)) == size, 'truncated canonical foreign name')
            yield words
        require(not f.read(1), 'trailing canonical input')
