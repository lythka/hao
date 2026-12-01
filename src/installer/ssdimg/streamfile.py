"""Image bundles: a commit written out as the exact frame stream `ssdimg push` sends, so the Recovery's Reinstall macOS
(patches/rec-reinstall: ssdinstall -> ssdpush-agent) can install it from a USB disk without this Mac.

    ssdimg bundle OUTDIR [--rev R] [--name NAME] [--model M] [--macos-version V] [--macos-build B] [--segment-size 2G]
    ssdimg bundle OUTDIR --image FILE [--name NAME] [--finish FINISH.json] ...   a raw disk image, no repository
    ssdimg bundle-check OUTDIR        re-read everything, re-hash every data chunk

export (a commit) and export_image (a raw image file, as the installer makes one in the target's Recovery under the
kit's Python 3.12: no git, no zstd, so its data chunks are zstd frames of raw blocks) share write_bundle: one format.

On the USB disk the bundle is a folder at the top level of any volume (FAT32, exFAT, APFS or HFS+): ssdinstall
list-images finds /Volumes/*/*/IMAGE. Bundle layout (plain files, each < 4 GiB so FAT32 can hold them):
    IMAGE         key=value text: geometry, provenance, counts, sha256 of index.bin / head.bin / tail.bin
    index.bin     one 64-byte entry per frame, in stream order (ENTRY): where the frame is, what it writes, the content
                  hash. ssdinstall checks every frame header against it and uses it for the verify pass (agent 'Q')
                  and for --delta (frames sent out of order, by seeking).
    stream.NNN    the 'D' / 'Z' frames push sends, back to back, split only at frame boundaries
    head.bin      raw bytes of chunk 0 (MBR + primary GPT): ssdinstall relocates the backup GPT to the end of the
                  target itself and compares chunk 0 byte for byte afterwards
    tail.bin      raw bytes of a partial last chunk, if the image has one (compared byte for byte)
    FINISH.json   optional: what the installer does after writing the disk (tools/hao/src/waydown.py, the one finish)

Integrity chain: IMAGE (not signed) -> sha256 of index.bin -> per-frame BLAKE2b-160 of each chunk (checked by the agent
before writing, and again on the disk by the verify pass) + offset/length/size of every frame header (checked by
ssdinstall against the index before it is forwarded). Served by src/installer/netboot, the sha256 of IMAGE itself is part of
the handshake code the build Mac's user confirms, and ssdinstall refuses any other IMAGE.
The IMAGE keys are settable because pipeline/run images carry no probed facts.
"""
import hashlib
import os
import struct
import sys
import time

from .store import DEFAULT_CHUNK, StoreError, chunk_hash, human, zstd

FORMAT = "ssdstream1"
ENTRY = struct.Struct("<cBHIQQII20s12x")   # type, 0, segment, 0, segment offset, disk offset, wlen, clen, hash
assert ENTRY.size == 64
D_HDR = struct.Struct("<QI20sI")             # after 'D': off, wlen, hash, clen
Z_HDR = struct.Struct("<QI")                 # after 'Z': off, wlen
SEGMENT = 2 << 30
FINISH = "FINISH.json"                       # the finish manifest (tools/hao/src/waydown.py), when the bundle has one


def parse_size(s):
    m = {"K": 1 << 10, "M": 1 << 20, "G": 1 << 30}
    return int(float(s[:-1]) * m[s[-1].upper()]) if s[-1].upper() in m else int(s)


def export(repo, rev, out, name=None, segment=SEGMENT, keys=None, finish=None):
    """A commit of REPO (HEAD when REV is None) as the bundle OUT: every chunk the commit stores, as stored."""
    from .cli import _commit_manifest, keep_ranges, chunk_masks
    man, meta, label = _commit_manifest(repo, rev)
    size, cs, sector = meta["size"], meta["chunk_size"], meta["sector_size"]
    read = repo.reader(man, size)
    g, keep = keep_ranges(read, size, sector)
    present = sorted(set(man) | set(chunk_masks(keep, size, cs)))

    def frames():
        for i in present:
            if i in man:
                with open(repo.obj_path(man[i]), "rb") as f:
                    yield i, bytes.fromhex(man[i]), f.read()
            else:
                yield i, None, None
    commit = repo.git("rev-parse", rev or "HEAD", capture=True).strip()
    info = dict(meta.get("facts", {}), **{k: v for k, v in (keys or {}).items() if v})
    write_bundle(out, read, g, size, cs, sector, present, frames(), name or (rev or "HEAD"), rev or "HEAD", commit,
                 info, segment, finish, "zstd")


def export_image(image, out, name, segment=SEGMENT, keys=None, finish=None, chunk_size=DEFAULT_CHUNK, sector=512):
    """A raw disk image file IMAGE (a build's target.img, detached) as the bundle OUT, with no image repository: the
    chunks `ssdimg capture` would keep (MBR and both GPTs, every non-APFS partition, the allocated blocks of each APFS
    container), each hashed here. This is how the installer packages what it built on the target's drive, in the
    Recovery, where only the kit's CPython runs (no git; before Python 3.14 no zstd, so data chunks are stored zstd
    frames of raw blocks: compression=none in IMAGE, about 40 GB for a full image instead of 23)."""
    from .cli import keep_ranges, chunk_masks
    from . import disk
    size = os.path.getsize(image)
    read = disk.Reader(image, align=sector, size=size)
    try:
        g, keep = keep_ranges(read, size, sector)
        present = sorted(chunk_masks(keep, size, chunk_size))
        packed = "zstd" if zstd is not None else "none"

        def frames():
            zero = bytes(chunk_size)
            for i in present:
                # a partial last chunk is hashed and sent zero-padded, as the image store keeps it; the agent
                # writes its first wlen bytes
                data = read(i * chunk_size, min(chunk_size, size - i * chunk_size)).ljust(chunk_size, b"\0")
                if data == zero:
                    yield i, None, None
                else:
                    yield i, bytes.fromhex(chunk_hash(data)), pack(data)
        write_bundle(out, read, g, size, chunk_size, sector, present, frames(), name, "image", "none",
                     {k: v for k, v in (keys or {}).items() if v}, segment, finish, packed)
    finally:
        read.close()


def pack(data):
    """DATA as one zstd frame: compressed (level 3, as the image store) where Python has zstd, else raw blocks, which
    any zstd decoder (ssdpush-agent's) reads back unchanged."""
    return zstd.compress(data, level=3) if zstd is not None else raw_frame(data)


RAW_BLOCK = 128 << 10   # zstd's largest block


def raw_frame(data):
    """A zstd frame (RFC 8878) holding DATA uncompressed: single segment, 4-byte content size, no checksum; each
    128 KiB block raw, or RLE when all its bytes are equal."""
    out = bytearray(b"\x28\xb5\x2f\xfd\xa0") + struct.pack("<I", len(data))
    blocks = [data[o:o + RAW_BLOCK] for o in range(0, len(data), RAW_BLOCK)] or [b""]
    for k, block in enumerate(blocks):
        last = 1 if k == len(blocks) - 1 else 0
        rle = len(block) > 1 and block.count(block[:1]) == len(block)
        header = last | (1 if rle else 0) << 1 | len(block) << 3
        out += header.to_bytes(3, "little") + (block[:1] if rle else block)
    return bytes(out)


def write_bundle(out, read, g, size, cs, sector, present, frames, name, rev, commit, info, segment, finish, packed):
    """The one bundle writer: FRAMES yields (chunk index, BLAKE2b-160 or None for an all-zero chunk, its zstd frame)
    in the order of PRESENT; IMAGE, index.bin, stream.NNN, head.bin, tail.bin and, when FINISH (bytes) is given,
    FINISH.json (the installer's finish manifest, tools/hao/src/waydown.py), hashed in IMAGE like the others."""
    if (g.entries_lba + g.entries_sectors) * sector > cs:
        raise StoreError("primary GPT does not fit in chunk 0")
    nchunks = (size + cs - 1) // cs
    tail = nchunks - 1 if size % cs else None
    zero_hash = bytes.fromhex(chunk_hash(bytes(cs)))
    if os.path.exists(out):
        raise StoreError(f"{out} exists")
    tmp = out + ".partial"
    os.makedirs(tmp)
    idx = open(os.path.join(tmp, "index.bin"), "wb")
    seg_no, seg_f, seg_pos = -1, None, segment
    data_bytes = wire = data_frames = n = 0
    t0 = time.time()
    for n, (i, h, blob) in enumerate(frames):
        off = i * cs
        wlen = min(cs, size - off)
        if blob is not None:
            frame = b"D" + D_HDR.pack(off, wlen, h, len(blob)) + blob
            kind, hb, clen = b"D", h, len(blob)
            data_frames += 1
        else:
            frame = b"Z" + Z_HDR.pack(off, wlen)
            kind, hb, clen = b"Z", zero_hash, 0
        if seg_pos + len(frame) > segment:
            if seg_f:
                seg_f.close()
            seg_no += 1
            seg_f, seg_pos = open(os.path.join(tmp, f"stream.{seg_no:03d}"), "wb"), 0
        idx.write(ENTRY.pack(kind, 0, seg_no, 0, seg_pos, off, wlen, clen, hb))
        seg_f.write(frame)
        seg_pos += len(frame)
        data_bytes += wlen
        wire += len(frame)
        if n % 4096 == 0:
            sys.stderr.write(f"\rbundle: {n * 100 // max(1, len(present)):3d}% ({human(wire)})")
    sys.stderr.write(f"\rbundle: 100% ({human(wire)})\n")
    if seg_f:
        seg_f.close()
    idx.close()
    with open(os.path.join(tmp, "head.bin"), "wb") as f:
        f.write(read(0, cs))
    if tail is not None and tail in present:
        with open(os.path.join(tmp, "tail.bin"), "wb") as f:
            f.write(read(tail * cs, size - tail * cs))
    if finish is not None:
        with open(os.path.join(tmp, FINISH), "wb") as f:
            f.write(finish)
    kv = [("format", FORMAT), ("name", name), ("rev", rev), ("commit", commit),
          ("size", size), ("chunk_size", cs), ("sector_size", sector), ("frames", len(present)),
          ("data_frames", data_frames), ("data_bytes", data_bytes), ("stream_bytes", wire),
          ("segments", seg_no + 1), ("tail_index", tail if tail is not None and tail in present else -1),
          ("gpt_disk_guid", str(g.disk_guid).upper()),
          ("min_target_size", g.min_disk_sectors(align=1) * sector), ("compression", packed)]
    kv += [(k, info[k]) for k in ("model", "macos_version", "macos_build", "oclp_version") if k in info]
    kv.append(("created", time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())))
    for fn in ("index.bin", "head.bin", "tail.bin", FINISH):
        p = os.path.join(tmp, fn)
        if os.path.exists(p):
            with open(p, "rb") as f:
                kv.append((f"sha256.{fn}", hashlib.sha256(f.read()).hexdigest()))
    with open(os.path.join(tmp, "IMAGE"), "w") as f:
        f.writelines(f"{k}={v}\n" for k, v in kv)
    os.rename(tmp, out)
    print(f"bundle {rev} ({commit[:7]}) -> {out}: {len(present)} frames, {human(data_bytes)} on disk, "
          f"{human(wire)} in {seg_no + 1} segment(s), {time.time() - t0:.0f}s")


def read_image(d):
    kv = dict(l.rstrip("\n").split("=", 1) for l in open(os.path.join(d, "IMAGE")) if "=" in l)
    if kv.get("format") != FORMAT:
        raise StoreError(f"{d}: not a {FORMAT} bundle")
    return kv


def check(d):
    """Re-read the bundle: hashes of index/head/tail, every frame header against its index entry, and the
    BLAKE2b-160 of every data chunk (decompressed)."""
    kv = read_image(d)
    for k, v in kv.items():
        if k.startswith("sha256."):
            if hashlib.sha256(open(os.path.join(d, k[7:]), "rb").read()).hexdigest() != v:
                raise StoreError(f"{k[7:]}: sha256 mismatch")
    idx = open(os.path.join(d, "index.bin"), "rb").read()
    n = len(idx) // ENTRY.size
    if n != int(kv["frames"]):
        raise StoreError(f"index has {n} entries, IMAGE says {kv['frames']}")
    segs = {}
    for k in range(n):
        kind, _, seg, _, spos, off, wlen, clen, h = ENTRY.unpack_from(idx, k * ENTRY.size)
        f = segs.get(seg) or segs.setdefault(seg, open(os.path.join(d, f"stream.{seg:03d}"), "rb"))
        f.seek(spos)
        if f.read(1) != kind:
            raise StoreError(f"frame {k}: type differs from the index")
        if kind == b"D":
            o, w, hh, c = D_HDR.unpack(f.read(D_HDR.size))
            blob = f.read(c)
            if (o, w, hh, c) != (off, wlen, h, clen) or chunk_hash(unpack(blob)) != h.hex():
                raise StoreError(f"frame {k} (offset {off}): header or content differs from the index")
        else:
            if Z_HDR.unpack(f.read(Z_HDR.size)) != (off, wlen):
                raise StoreError(f"frame {k}: zero frame header differs from the index")
        if k % 4096 == 0:
            sys.stderr.write(f"\rcheck: {k * 100 // n:3d}%")
    sys.stderr.write("\rcheck: 100%\n")
    print(f"{d}: {n} frames OK ({kv['name']}, {human(int(kv['data_bytes']))})")


def unpack(blob):
    """A frame pack() made, back to its bytes: zstd where Python has it, else only raw_frame's form (raw and RLE
    blocks), which is all a bundle made without zstd holds."""
    if zstd is not None:
        return zstd.decompress(blob)
    if blob[:5] != b"\x28\xb5\x2f\xfd\xa0":
        raise StoreError("a compressed chunk: checking it needs Python 3.14 (zstd)")
    size, pos, out = struct.unpack_from("<I", blob, 5)[0], 9, bytearray()
    while True:
        header = int.from_bytes(blob[pos:pos + 3], "little")
        pos += 3
        kind, n = header >> 1 & 3, header >> 3
        if kind == 0:
            out += blob[pos:pos + n]
            pos += n
        elif kind == 1:
            out += blob[pos:pos + 1] * n
            pos += 1
        else:
            raise StoreError("a compressed chunk: checking it needs Python 3.14 (zstd)")
        if header & 1:
            break
    if len(out) != size:
        raise StoreError("chunk frame size differs from its content size")
    return bytes(out)
