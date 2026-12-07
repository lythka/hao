"""The Swift metadata catalog as the builder reads it: a compact, versioned binary (CATALOG-FORMAT.md).

The catalog (`swift-dependency-catalog`: records and witnesses, each with its key, data bytes and pointer
relocations by portable reference) is converted deterministically from its JSON form; the conversion is lossless
(decode(encode(c)) == c) and the same JSON always gives the same bytes. The cache builder on a user's Mac reads only
this form (`load`); the JSON stays a build input of the producer's own pipeline (`load_any`).

    python3 -m dyld_rebuild.swift_catalog_binary encode CATALOG.json[.gz] OUT.bin
    python3 -m dyld_rebuild.swift_catalog_binary decode IN.bin OUT.json
"""
import gzip
import hashlib
import json
from pathlib import Path
import re
import struct
import sys
import uuid
import zlib

from .exports import Refusal, require

MAGIC = b'HAOSWCAT'
VERSION = 1
# magic, version, header size, flags, reserved, stored size, plain size, source cache UUID, SHA-256 of the stored body
HEADER = struct.Struct('<8sIIIIQQ16s32s')
FLAG_DEFLATE = 1
NULL, FALSE, TRUE, UINT, NEGATIVE, STRING, HEX, LIST, DICT, FLOAT = range(10)
HEX_KEYS = frozenset({'data'})                 # string fields carried as raw bytes (lower-case hex in the JSON)
_HEX = re.compile(r'(?:[0-9a-f]{2})*')
LIMIT = 1 << 31                                # any count or size beyond this is refused


def _varint(out, value):
    while value >= 0x80:
        out.append((value & 0x7f) | 0x80)
        value >>= 7
    out.append(value)


def encode(catalog):
    """The binary bytes of CATALOG (a dict as json.load gives it)."""
    strings, shapes, body = {}, {}, bytearray()

    def string(text):
        if text not in strings:
            strings[text] = len(strings)
        return strings[text]

    def value(v, key=None):
        if v is None:
            body.append(NULL)
        elif v is False or v is True:
            body.append(TRUE if v else FALSE)
        elif isinstance(v, int):
            body.append(UINT if v >= 0 else NEGATIVE)
            _varint(body, v if v >= 0 else -v - 1)
        elif isinstance(v, float):
            body.append(FLOAT)
            body.extend(struct.pack('<d', v))
        elif isinstance(v, str):
            if key in HEX_KEYS and _HEX.fullmatch(v):
                raw = bytes.fromhex(v)
                body.append(HEX)
                _varint(body, len(raw))
                body.extend(raw)
            else:
                body.append(STRING)
                _varint(body, string(v))
        elif isinstance(v, list):
            body.append(LIST)
            _varint(body, len(v))
            for item in v:
                value(item)
        elif isinstance(v, dict):
            names = tuple(sorted(v))
            require(all(isinstance(n, str) for n in names), 'catalog object keys must be strings')
            if names not in shapes:
                shapes[names] = (len(shapes), [string(n) for n in names])
            body.append(DICT)
            _varint(body, shapes[names][0])
            for name in names:
                value(v[name], name)
        else:
            raise Refusal(f'catalog value of type {type(v).__name__} has no binary form')

    value(catalog)
    plain = bytearray()
    _varint(plain, len(strings))
    for text in strings:                       # insertion order = first use in the sorted-key traversal
        data = text.encode()
        _varint(plain, len(data))
        plain.extend(data)
    _varint(plain, len(shapes))
    for _, indices in shapes.values():
        _varint(plain, len(indices))
        for index in indices:
            _varint(plain, index)
    plain.extend(body)
    stored = zlib.compress(bytes(plain), 9)
    source = uuid.UUID(catalog['source_cache_uuid']).bytes
    return HEADER.pack(MAGIC, VERSION, HEADER.size, FLAG_DEFLATE, 0, len(stored), len(plain), source,
                       hashlib.sha256(stored).digest()) + stored


def header(blob):
    """(version, source cache UUID string) of a binary catalog's header, checked for magic and version only; the
    body is checked by decode."""
    require(len(blob) >= HEADER.size, 'Swift catalog: truncated header')
    magic, version, size, flags, reserved, stored, plain, source, digest = HEADER.unpack_from(blob)
    require(magic == MAGIC, 'Swift catalog: not a binary catalog')
    require(version == VERSION, f'Swift catalog: version {version}, this builder reads {VERSION}')
    return version, str(uuid.UUID(bytes=source))


def decode(blob):
    """The catalog dict of BLOB; Refusal for any other version, a bad hash, a truncated or malformed body."""
    _, source = header(blob)
    _, _, size, flags, reserved, stored_size, plain_size, _, digest = HEADER.unpack_from(blob)
    require(size == HEADER.size and flags == FLAG_DEFLATE and reserved == 0, 'Swift catalog: unknown header layout')
    require(len(blob) == size + stored_size, 'Swift catalog: truncated or extended body')
    stored = blob[size:]
    require(hashlib.sha256(stored).digest() == digest, 'Swift catalog: body hash differs from its header')
    require(plain_size < LIMIT, 'Swift catalog: body too large')
    try:
        plain = zlib.decompress(stored, bufsize=plain_size)
    except zlib.error as error:
        raise Refusal(f'Swift catalog: body does not inflate ({error})')
    require(len(plain) == plain_size, 'Swift catalog: body size differs from its header')
    position = 0

    def varint():
        nonlocal position
        result = shift = 0
        while True:
            require(position < len(plain) and shift < 64, 'Swift catalog: truncated number')
            byte = plain[position]
            position += 1
            result |= (byte & 0x7f) << shift
            if not byte & 0x80:
                return result
            shift += 7

    def take(size):
        nonlocal position
        require(size <= len(plain) - position, 'Swift catalog: truncated body')
        position += size
        return plain[position - size:position]

    strings = [take(varint()).decode() for _ in range(_count(varint()))]
    shapes = []
    for _ in range(_count(varint())):
        names = [varint() for _ in range(_count(varint()))]
        require(all(n < len(strings) for n in names), 'Swift catalog: shape names an unknown string')
        shapes.append([strings[n] for n in names])

    def value(depth=0):
        require(depth < 64, 'Swift catalog: nested too deeply')
        tag = take(1)[0]
        if tag == NULL:
            return None
        if tag in (FALSE, TRUE):
            return tag == TRUE
        if tag == UINT:
            return varint()
        if tag == NEGATIVE:
            return -varint() - 1
        if tag == FLOAT:
            return struct.unpack('<d', take(8))[0]
        if tag == STRING:
            index = varint()
            require(index < len(strings), 'Swift catalog: unknown string')
            return strings[index]
        if tag == HEX:
            return take(varint()).hex()
        if tag == LIST:
            return [value(depth + 1) for _ in range(_count(varint()))]
        if tag == DICT:
            index = varint()
            require(index < len(shapes), 'Swift catalog: unknown shape')
            return {name: value(depth + 1) for name in shapes[index]}
        raise Refusal(f'Swift catalog: unknown value tag {tag}')

    catalog = value()
    require(position == len(plain), 'Swift catalog: trailing bytes after the catalog')
    require(isinstance(catalog, dict) and catalog.get('kind') == 'swift-dependency-catalog' and
            isinstance(catalog.get('records'), list) and isinstance(catalog.get('witnesses'), list),
            'Swift catalog: not a dependency catalog')
    require(str(uuid.UUID(catalog.get('source_cache_uuid', '0' * 32))) == source,
            'Swift catalog: header and body name different source caches')
    return catalog


def _count(value):
    require(value < LIMIT, 'Swift catalog: count too large')
    return value


def is_binary(path):
    with open(path, 'rb') as stream:
        return stream.read(len(MAGIC)) == MAGIC


def load(path):
    """The builder's reader: the binary catalog at PATH, nothing else."""
    return decode(Path(path).read_bytes())


def load_any(path):
    """The producer pipeline's reader: a binary catalog, or its JSON (plain or gzipped)."""
    path = Path(path)
    if is_binary(path):
        return load(path)
    with (gzip.open(path, 'rt') if path.suffix == '.gz' else path.open()) as stream:
        return json.load(stream)


def main(argv):
    if len(argv) != 3 or argv[0] not in ('encode', 'decode'):
        print(__doc__, file=sys.stderr)
        return 2
    source, output = Path(argv[1]), Path(argv[2])
    if argv[0] == 'encode':
        output.write_bytes(encode(load_any(source)))
    else:
        output.write_text(json.dumps(load(source), indent=1, sort_keys=True) + '\n')
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv[1:]))
