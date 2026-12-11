"""Bundles made from a raw disk image (ssdimg bundle --image; the installer packages what it built on the drive this way).

The image is synthetic (a GPT with two non-APFS partitions of random data, kept whole as ssdimg keeps them), so no
hdiutil is needed. Checked: the zstd frames of raw blocks the Recovery's Python 3.12 writes decode with zstd; a bundle
from the image equals the bundle of the same image committed to a repository, frame for frame; FINISH.json is carried
and hashed; the Recovery's interpreter (python3.12, when this Mac has one) makes and checks the same bundle; and the
real ssdinstall + ssdpush-agent (built here, when zstd source is at SSDPUSH_ZSTD, third_party/zstd or
store/cache/zstd/zstd-1.5.7) install it into a file byte for byte.

    python3.14 -I -B -m unittest discover -s src/installer/ssdimg/tests
"""
import io
import os
import random
import shutil
import struct
import subprocess
import sys
import tempfile
import unittest
import uuid
import zlib
from contextlib import redirect_stderr, redirect_stdout
from compression import zstd

TOOLS = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
TOP = os.path.dirname(os.path.dirname(os.path.dirname(TOOLS)))
sys.path.insert(0, TOOLS)

from ssdimg import cli, gpt, streamfile, store  # noqa: E402

SECTOR, CS = 512, 64 << 10
IMAGE = (16 << 20) + (32 << 10)     # the last chunk is partial
ZSTD_SOURCES = [os.environ.get("SSDPUSH_ZSTD", ""), os.path.join(TOP, "third_party/zstd"),
                os.path.join(TOP, "store/cache/zstd/zstd-1.5.7")]


def gpt_image(path, size, seed, parts=((2048, 4 << 20), (12288, 6 << 20))):
    """A raw image: protective MBR, primary and backup GPT, partitions of random data, one all-zero 64 KiB stretch."""
    rnd = random.Random(seed)
    sectors = size // SECTOR
    entries = bytearray(128 * 128)
    types = [gpt.TYPE_EFI, gpt.TYPE_HFS]
    for k, (first, n) in enumerate(parts):
        struct.pack_into("<16s16sQQQ72s", entries, k * 128, types[k % 2].bytes_le,
                         uuid.UUID(int=rnd.getrandbits(128)).bytes_le, first, first + n // SECTOR - 1, 0,
                         f"part{k + 1}".encode("utf-16-le"))
    ecrc = zlib.crc32(entries)
    guid = uuid.UUID(int=rnd.getrandbits(128)).bytes_le

    def header(my, alt, elba):
        h = bytearray(struct.pack(gpt.HDR_FMT, b"EFI PART", 0x10000, 92, 0, 0, my, alt, 34, sectors - 34, guid,
                                  elba, 128, 128, ecrc))
        h[16:20] = struct.pack("<I", zlib.crc32(h))
        return bytes(h).ljust(SECTOR, b"\0")

    mbr = bytearray(SECTOR)
    struct.pack_into("<BBBBBBBBII", mbr, 446, 0, 0, 2, 0, 0xEE, 0xFF, 0xFF, 0xFF, 1, min(sectors - 1, 0xFFFFFFFF))
    mbr[510:512] = b"\x55\xaa"
    with open(path, "wb") as f:
        f.truncate(size)
        f.write(mbr + header(1, sectors - 1, 2) + entries)
        for first, n in parts:
            f.seek(first * SECTOR)
            f.write(rnd.randbytes(n))
        f.seek(2048 * SECTOR + (1 << 20))        # an allocated chunk that is all zero: a Z frame
        f.write(bytes(CS))
        f.seek(12288 * SECTOR + (2 << 20))       # a chunk of one repeated byte: RLE blocks
        f.write(b"\x5a" * CS)
        f.seek((sectors - 33) * SECTOR)
        f.write(entries + header(sectors - 1, 1, sectors - 33))


def frames(bundle):
    """[(kind, disk offset, write length, hash, content)] of a bundle, in stream order."""
    idx = open(os.path.join(bundle, "index.bin"), "rb").read()
    out = []
    for k in range(len(idx) // streamfile.ENTRY.size):
        kind, _, seg, _, spos, off, wlen, clen, h = streamfile.ENTRY.unpack_from(idx, k * streamfile.ENTRY.size)
        with open(os.path.join(bundle, f"stream.{seg:03d}"), "rb") as f:
            f.seek(spos)
            assert f.read(1) == kind
            if kind == b"D":
                f.read(streamfile.D_HDR.size)
                out.append((kind, off, wlen, h, zstd.decompress(f.read(clen))))
            else:
                out.append((kind, off, wlen, h, None))
    return out


def quiet(fn, *a, **k):
    with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
        return fn(*a, **k)


class RawFrames(unittest.TestCase):
    def test_raw_frames_decode_with_zstd(self):
        rnd = random.Random(7)
        for data in (rnd.randbytes(CS), b"\0" * 5 + rnd.randbytes(300000), b"\x11" * (256 << 10), b"x", rnd.randbytes(131072)):
            frame = streamfile.raw_frame(data)
            self.assertEqual(zstd.decompress(frame), data)
            self.assertEqual(streamfile.unpack(frame), data)
        self.assertLess(len(streamfile.raw_frame(b"\x11" * (256 << 10))), 32)     # RLE blocks


class FromImage(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.mkdtemp(prefix="ssdimg-image-bundle-")
        self.addCleanup(shutil.rmtree, self.tmp, True)
        self.image = os.path.join(self.tmp, "target.img")
        gpt_image(self.image, IMAGE, 3)

    def bundle(self, name, without_zstd=False, finish=None):
        out = os.path.join(self.tmp, name)
        saved = streamfile.zstd
        if without_zstd:
            streamfile.zstd = None
        try:
            quiet(streamfile.export_image, self.image, out, "Test", 1 << 20, {"model": "TestModel1,1"}, finish,
                  chunk_size=CS)
        finally:
            streamfile.zstd = saved
        return out

    def test_equals_the_bundle_of_the_committed_image(self):
        root = os.path.join(self.tmp, "repo")
        repo = quiet(cli.Repo.init, root, chunk_size=CS)
        shutil.copyfile(self.image, repo.work)
        m = repo.meta()
        m.update(size=IMAGE, sector_size=SECTOR)
        repo.save_meta(m)
        r = subprocess.run([sys.executable, "-I", "-B", "-c", "import sys; sys.path.insert(0, sys.argv[1]); "
                            "from ssdimg.cli import main; main(sys.argv[2:])", TOOLS, "-C", root, "commit", "-m", "t"],
                           capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stderr)
        committed = os.path.join(self.tmp, "committed")
        quiet(streamfile.export, repo, None, committed, "Test", 1 << 20, {"model": "TestModel1,1"})
        for made in (self.bundle("compressed"), self.bundle("raw", without_zstd=True)):
            self.assertEqual(frames(made), frames(committed))
            quiet(streamfile.check, made)
            a, b = streamfile.read_image(made), streamfile.read_image(committed)
            for key in ("size", "chunk_size", "frames", "data_frames", "data_bytes", "min_target_size", "gpt_disk_guid",
                        "sha256.head.bin", "sha256.tail.bin", "model"):
                self.assertEqual(a[key], b[key], key)
        self.assertEqual(streamfile.read_image(os.path.join(self.tmp, "raw"))["compression"], "none")
        kinds = [f[0] for f in frames(committed)]
        self.assertIn(b"Z", kinds)

    def test_finish_manifest_is_carried_and_hashed(self):
        out = self.bundle("finish", without_zstd=True, finish=b'{"schema": 1}\n')
        self.assertEqual(open(os.path.join(out, "FINISH.json"), "rb").read(), b'{"schema": 1}\n')
        self.assertIn("sha256.FINISH.json", streamfile.read_image(out))
        quiet(streamfile.check, out)
        with open(os.path.join(out, "FINISH.json"), "ab") as f:
            f.write(b" ")
        with self.assertRaises(store.StoreError):
            quiet(streamfile.check, out)

    def test_cli_bundle_image(self):
        out = os.path.join(self.tmp, "cli")
        fin = os.path.join(self.tmp, "f.json")
        open(fin, "w").write("{}\n")
        r = subprocess.run([sys.executable, "-I", "-B", "-c", "import sys; sys.path.insert(0, sys.argv[1]); "
                            "from ssdimg.cli import main; main(sys.argv[2:])", TOOLS, "bundle", out, "--image",
                            self.image, "--finish", fin, "--model", "M1,1"], capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(streamfile.read_image(out)["model"], "M1,1")
        self.assertTrue(os.path.isfile(os.path.join(out, "FINISH.json")))

    @unittest.skipUnless(shutil.which("python3.12"), "no python3.12 here (the kit's CPython in the target's Recovery)")
    def test_the_recovery_python_makes_and_checks_it(self):
        out = os.path.join(self.tmp, "py312")
        r = subprocess.run([shutil.which("python3.12"), "-I", "-B", "-c",
                            "import sys; sys.path.insert(0, sys.argv[1]); from ssdimg import streamfile as s; "
                            "s.export_image(sys.argv[2], sys.argv[3], 'T', 1 << 20, None, b'{}', chunk_size=65536); "
                            "s.check(sys.argv[3])", TOOLS, self.image, out], capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stderr)
        self.assertEqual(streamfile.read_image(out)["compression"], "none")
        self.assertEqual(frames(out), frames(self.bundle("here", without_zstd=True)))


class InstallsWithTheWriter(unittest.TestCase):
    """ssdinstall + ssdpush-agent (this Mac's builds) write the Recovery-made bundle into a file, verify pass included."""

    def test_install_into_a_file(self):
        src = next((z for z in ZSTD_SOURCES if z and os.path.isfile(os.path.join(z, "lib/zstd.h"))), None)
        if not src or not shutil.which("clang"):
            self.skipTest("no zstd source or clang to build ssdinstall and ssdpush-agent")
        tmp = tempfile.mkdtemp(prefix="ssdimg-image-install-")
        self.addCleanup(shutil.rmtree, tmp, True)
        bin_ = os.path.join(tmp, "bin")
        os.makedirs(bin_)
        tool = os.path.join(bin_, "ssdinstall")
        r = subprocess.run(["clang", "-O2", "-Wall", "-framework", "CoreFoundation", "-framework", "IOKit", "-o", tool,
                            os.path.join(TOOLS, "ssdpush", "ssdinstall.c")], capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stderr)
        r = subprocess.run(["zsh", os.path.join(TOOLS, "ssdpush", "ssdpush-agent"), src, bin_],
                           env={**os.environ, "HOST_ONLY": "1"}, capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stderr[-2000:])
        for b in (tool, os.path.join(bin_, "ssdpush-agent-macos")):
            subprocess.run(["codesign", "-s", "-", "-f", b], capture_output=True)
        image = os.path.join(tmp, "target.img")
        gpt_image(image, IMAGE, 5)
        bundle = os.path.join(tmp, "bundle")
        saved, streamfile.zstd = streamfile.zstd, None
        try:
            quiet(streamfile.export_image, image, bundle, "T", 1 << 20, None, b"{}", chunk_size=CS)
        finally:
            streamfile.zstd = saved
        disk = os.path.join(tmp, "disk.img")
        with open(disk, "wb") as f:
            f.truncate(IMAGE)
        r = subprocess.run([tool, "install", bundle, disk, "--file", "--yes"], capture_output=True, text=True,
                           timeout=300)
        self.assertEqual(r.returncode, 0, r.stdout[-2000:] + r.stderr[-2000:])
        self.assertIn("STEP verify", r.stdout)
        self.assertEqual(open(disk, "rb").read(), open(image, "rb").read())


if __name__ == "__main__":
    unittest.main()
