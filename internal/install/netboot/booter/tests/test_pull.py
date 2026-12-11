"""The target pulls an image from netboot-server.py: search, list, handshake, install over HTTP into a --file target.

Runs the real server (images only, loopback, free ports, no root) and this Mac's builds of ssdinstall and
ssdpush-agent on a synthetic bundle. Without zstd 1.5.x source (SSDPUSH_ZSTD or third_party/zstd) the
agent cannot be built and the install tests skip; the protocol tests still run.

    python3.14 -I -B -m unittest discover -s src/installer/netboot/tests
"""
import hashlib
import io
import os
import queue
import random
import shutil
import socket
import struct
import subprocess
import sys
import tempfile
import threading
import time
import unittest
import urllib.error
import urllib.request
import uuid
import zlib
from contextlib import redirect_stderr, redirect_stdout

HERE = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
TOP = os.path.dirname(os.path.dirname(os.path.dirname(os.path.dirname(HERE))))
TOOLS = os.path.join(TOP, "internal", "install", "ssd")
sys.path.insert(0, TOOLS)

from ssdimg import cli, gpt, streamfile  # noqa: E402

SERVER = os.path.join(HERE, "netboot-server.py")
ZSTD = [os.environ.get("SSDPUSH_ZSTD", ""), os.path.join(TOP, "third_party/zstd")]
MODEL = "TestModel1,1"
SECTOR, CS = 512, 64 << 10
IMAGE = (16 << 20) + (32 << 10)     # the last chunk is partial
TARGET = 20 << 20                   # larger than the image: the backup GPT is relocated
TMP = SSDINSTALL = AGENT = None
SKIP = None


def free_port(kind=socket.SOCK_STREAM):
    with socket.socket(socket.AF_INET, kind) as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def gpt_image(path, size, seed, parts=((2048, 4 << 20), (12288, 6 << 20))):
    """A raw image: protective MBR, primary and backup GPT, partitions of random data (kept whole by ssdimg)."""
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
        f.seek((sectors - 33) * SECTOR)
        f.write(entries + header(sectors - 1, 1, sectors - 33))


def make_bundle(out, seed=1, name="Test image"):
    root = os.path.join(TMP, f"repo-{seed}")
    with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
        repo = cli.Repo.init(root, chunk_size=CS)
    gpt_image(repo.work, IMAGE, seed)
    m = repo.meta()
    m.update(size=IMAGE, sector_size=SECTOR)
    repo.save_meta(m)
    r = subprocess.run([sys.executable, "-I", "-B", "-c", "import sys; sys.path.insert(0, sys.argv[1]); "
                        "from ssdimg.cli import main; main(sys.argv[2:])", TOOLS, "-C", root, "commit", "-m", "t"],
                       capture_output=True, text=True)
    assert r.returncode == 0, r.stdout + r.stderr
    with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
        streamfile.export(repo, None, out, name, 1 << 20, {"model": MODEL, "macos_build": "25X1"})
    return out


def setUpModule():
    global TMP, SSDINSTALL, AGENT, SKIP
    TMP = tempfile.mkdtemp(prefix="netboot-pull-")
    SSDINSTALL = os.path.join(TMP, "bin", "ssdinstall")
    os.makedirs(os.path.dirname(SSDINSTALL))
    r = subprocess.run(["clang", "-O2", "-Wall", "-Werror", "-framework", "CoreFoundation", "-framework", "IOKit", "-o",
                        SSDINSTALL, os.path.join(TOOLS, "ssdpush", "ssdinstall.c")], capture_output=True, text=True)
    if r.returncode:
        raise RuntimeError("ssdinstall did not build:\n" + r.stderr)
    subprocess.run(["codesign", "-s", "-", "-f", SSDINSTALL], capture_output=True)
    z = next((z for z in ZSTD if z and os.path.isfile(os.path.join(z, "lib/zstd.h"))), None)
    if not z:
        SKIP = "no zstd 1.5.x source (SSDPUSH_ZSTD or third_party/zstd) to build ssdpush-agent"
    else:
        r = subprocess.run(["zsh", os.path.join(TOOLS, "ssdpush", "ssdpush-agent"), z, os.path.join(TMP, "bin")],
                           env={**os.environ, "HOST_ONLY": "1"}, capture_output=True, text=True)
        AGENT = os.path.join(TMP, "bin", "ssdpush-agent-macos")
        if r.returncode or not os.path.isfile(AGENT):
            raise RuntimeError("ssdpush-agent did not build:\n" + r.stderr[-2000:])
        subprocess.run(["codesign", "-s", "-", "-f", AGENT], capture_output=True)
    os.makedirs(os.path.join(TMP, "bundles"))
    make_bundle(os.path.join(TMP, "bundles", "test-image"), 1)


def tearDownModule():
    if TMP:
        shutil.rmtree(TMP, ignore_errors=True)


class Server:
    """netboot-server.py --images DIR on loopback; this Mac's user answers from `answers` (yes/no)."""

    def __init__(self, images, *args):
        self.http, self.find = free_port(), free_port(socket.SOCK_DGRAM)
        self.p = subprocess.Popen([sys.executable, "-I", SERVER, "--images", images, "--bind", "127.0.0.1",
                                   "--http-port", str(self.http), "--find-port", str(self.find), *args],
                                  stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True,
                                  bufsize=1)
        self.lines, self.codes = [], queue.Queue()
        threading.Thread(target=self.read, daemon=True).start()
        self.url = f"http://127.0.0.1:{self.http}/"
        for _ in range(100):
            try:
                urllib.request.urlopen(self.url + "v1/images", timeout=1).read()
                return
            except OSError:
                time.sleep(0.05)
        raise RuntimeError("server did not start:\n" + "".join(self.lines))

    def read(self):
        for line in self.p.stdout:
            self.lines.append(line)
            s = line.strip()
            if len(s) == 7 and s[3] == " " and s.replace(" ", "").isdigit():
                self.codes.put(s)

    def answer(self, text):
        self.p.stdin.write(text + "\n")
        self.p.stdin.flush()

    def stop(self):
        self.p.terminate()
        try:
            self.p.wait(5)
        except subprocess.TimeoutExpired:
            self.p.kill()
            self.p.wait()
        self.p.stdin.close()
        self.p.stdout.close()


class Proxy:
    """A TCP proxy in front of the server. drop: cut the first N stream connections after `after` bytes of reply.
    edit: a function (request head, reply bytes) -> reply bytes, for the small replies."""

    def __init__(self, port, drop=0, after=0, edit=None):
        self.port, self.drop, self.after, self.edit = port, drop, after, edit
        self.dropped = 0
        self.ls = socket.socket()
        self.ls.bind(("127.0.0.1", 0))
        self.ls.listen(16)
        self.url = f"http://127.0.0.1:{self.ls.getsockname()[1]}/"
        threading.Thread(target=self.loop, daemon=True).start()

    def loop(self):
        while True:
            try:
                c, _ = self.ls.accept()
            except OSError:
                return
            threading.Thread(target=self.guarded, args=(c,), daemon=True).start()

    def guarded(self, c):
        try:
            self.one(c)
        except OSError:
            pass
        finally:
            c.close()

    def one(self, c):
        req = b""
        while b"\r\n\r\n" not in req:
            d = c.recv(65536)
            if not d:
                c.close()
                return
            req += d
        head = req.split(b"\r\n\r\n", 1)[0].decode("latin-1")
        n = next((int(l.split(":", 1)[1]) for l in head.split("\r\n") if l.lower().startswith("content-length:")), 0)
        while len(req.split(b"\r\n\r\n", 1)[1]) < n:
            req += c.recv(65536)
        with socket.create_connection(("127.0.0.1", self.port)) as s:
            self.relay(c, s, req, head)

    def relay(self, c, s, req, head):
        s.sendall(req)
        stream = "/stream." in head.split("\r\n")[0] and head.startswith("GET")
        cut = stream and self.dropped < self.drop
        if cut:
            self.dropped += 1
        if stream:
            sent = 0
            while True:
                d = s.recv(65536)
                if not d:
                    break
                if cut and sent + len(d) > self.after:
                    c.sendall(d[:self.after - sent])
                    break
                c.sendall(d)
                sent += len(d)
        else:
            data = b""
            while True:
                d = s.recv(65536)
                if not d:
                    break
                data += d
            c.sendall(self.edit(head, data) if self.edit else data)
        c.shutdown(socket.SHUT_RDWR)

    def close(self):
        self.ls.close()


def blank(path, size=TARGET):
    with open(path, "wb") as f:
        f.truncate(size)
    return path


def data(path):
    with open(path, "rb") as f:
        return f.read()


def sha(path):
    return hashlib.sha256(data(path)).hexdigest()


class Base(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.mkdtemp(dir=TMP)
        self.addCleanup(shutil.rmtree, self.dir, True)

    def server(self, images=None, *args):
        s = Server(images or os.path.join(TMP, "bundles"), *args)
        self.addCleanup(s.stop)
        return s

    def ssdinstall(self, *args, timeout=120):
        return subprocess.run([SSDINSTALL, *args], capture_output=True, text=True, timeout=timeout,
                              stdin=subprocess.DEVNULL)

    def install(self, url, target, server, answer="yes", on_code=None, *extra):
        """ssdinstall install URL TARGET --file --yes; when it prints its CODE, this Mac's user types ANSWER."""
        p = subprocess.Popen([SSDINSTALL, "install", url, target, "--file", "--yes", "--agent", AGENT, "--model",
                              MODEL, "--confirm-timeout", "60", *extra], stdout=subprocess.PIPE,
                             stderr=subprocess.STDOUT, text=True, stdin=subprocess.DEVNULL)
        out, code = [], None
        for line in p.stdout:
            out.append(line)
            if line.startswith("CODE "):
                code = line.split(None, 1)[1].strip()
                if on_code:
                    on_code()
                shown = server.codes.get(timeout=20)
                self.assertEqual(shown, code, "both screens show the same code")
                server.answer(answer)
        p.wait(120)
        p.stdout.close()
        return p.returncode, "".join(out), code


class Protocol(Base):
    """Search, list and the handshake's refusals; no agent needed."""

    def test_find_server_on_loopback(self):
        s = self.server()
        r = self.ssdinstall("find-servers", "--to", "127.0.0.1", "--find-port", str(s.find), "--model", MODEL,
                            "--wait", "1")
        self.assertEqual(r.returncode, 0, r.stdout + r.stderr)
        self.assertIn(f"SERVER\t{s.url}\tname=", r.stdout)

    def test_find_not_answered_for_another_model(self):
        s = self.server()
        r = self.ssdinstall("find-servers", "--to", "127.0.0.1", "--find-port", str(s.find), "--model", "Other1,1",
                            "--wait", "1")
        self.assertEqual((r.returncode, r.stdout), (1, ""))

    def test_list_from_server_and_found(self):
        s = self.server()
        r = self.ssdinstall("list-images", "--server", s.url, "--model", MODEL)
        line = r.stdout.splitlines()[0].split("\t")
        self.assertEqual(line[0], f"{s.url}v1/images/test-image")
        self.assertIn("name=Test image", line)
        self.assertIn(f"model={MODEL}", line)
        self.assertIn("source=network", line)
        r = self.ssdinstall("list-images", "--find", "--to", "127.0.0.1", "--find-port", str(s.find), "--model", MODEL,
                            "--wait", "1")
        self.assertTrue(r.stdout.startswith(f"{s.url}v1/images/test-image\t"), r.stdout + r.stderr)
        self.assertEqual(self.ssdinstall("list-images", "--server", s.url, "--model", "Other1,1").stdout, "")

    def post(self, url, body):
        req = urllib.request.Request(url, data=body.encode(), method="POST")
        with urllib.request.urlopen(req, timeout=5) as r:
            return dict(l.split("=", 1) for l in r.read().decode().splitlines())

    def test_no_image_bytes_before_confirmation(self):
        s = self.server()
        a = self.post(s.url + "v1/request", f"model={MODEL}\nimage=test-image\n")
        self.assertEqual(len(a["commit"]), 64)
        for name in ("IMAGE", "index.bin", "head.bin", "stream.000"):
            self.assertEqual(status(f"{s.url}v1/session/{a['session']}/{name}"), 403, name)
        b = self.post(s.url + "v1/nonce", f"session={a['session']}\nnonce={'11' * 32}\n")
        ns = bytes.fromhex(b["reveal"])
        self.assertEqual(hashlib.sha256(b"hao-netboot commit v1\0" + ns).hexdigest(), a["commit"])
        self.assertEqual(s.codes.get(timeout=10), sas(bytes.fromhex(a["digest"]), b"\x11" * 32, ns))
        # still waiting for this Mac's user; the number is taken once
        self.assertEqual(status(f"{s.url}v1/session/{a['session']}/index.bin"), 403)
        self.assertEqual(status(s.url + "v1/nonce", f"session={a['session']}\nnonce={'22' * 32}\n"), 409)

    def test_pull_reads_everything_and_writes_nothing(self):
        s = self.server()
        p = subprocess.Popen([SSDINSTALL, "pull", f"{s.url}v1/images/test-image", "--model", MODEL], text=True,
                             stdout=subprocess.PIPE, stderr=subprocess.STDOUT, stdin=subprocess.DEVNULL)
        out = []
        for line in p.stdout:
            out.append(line)
            if line.startswith("CODE "):
                self.assertEqual(s.codes.get(timeout=20), line.split(None, 1)[1].strip())
                s.answer("yes")
        p.wait(60)
        p.stdout.close()
        out = "".join(out)
        self.assertEqual(p.returncode, 0, out)
        frames = streamfile.read_image(os.path.join(TMP, "bundles", "test-image"))["frames"]
        self.assertRegex(out, rf"DONE pull_seconds=[\d.]+ pull_mbps=\d+ bytes=\d+ frames={frames} cpu=")
        time.sleep(0.3)
        self.assertTrue(any("pull only" in l for l in s.lines), "".join(s.lines))

    def test_one_list_volumes_then_servers(self):
        """list-images --all: the installer's one source list, a bundle folder (source=volume) then the server's."""
        s = self.server()
        r = self.ssdinstall("list-images", "--all", os.path.join(TMP, "bundles", "test-image"), "--to", "127.0.0.1",
                            "--find-port", str(s.find), "--model", MODEL, "--wait", "1")
        lines = [l.split("\t") for l in r.stdout.splitlines()]
        self.assertEqual(len(lines), 2, r.stdout + r.stderr)
        self.assertTrue(lines[0][0].endswith("/test-image") and lines[0][-1] == "source=volume", lines[0])
        self.assertEqual(lines[1][0], f"{s.url}v1/images/test-image")
        self.assertIn("source=network", lines[1])

    def test_plain_view(self):
        """--plain (create-installer --netboot): no log lines on the terminal, the question in plain words, the log in --log."""
        log = os.path.join(self.dir, "server.log")
        s = self.server(None, "--plain", "--log", log)
        a = self.post(s.url + "v1/request", f"model={MODEL}\nimage=test-image\n")
        b = self.post(s.url + "v1/nonce", f"session={a['session']}\nnonce={'55' * 32}\n")
        code = s.codes.get(timeout=10)
        self.assertEqual(code, sas(bytes.fromhex(a["digest"]), b"\x55" * 32, bytes.fromhex(b["reveal"])))
        s.answer("yes")
        time.sleep(0.3)
        text = "".join(s.lines)
        self.assertIn(f"{MODEL} asks for macOS 27. Its screen shows a code.", text)
        self.assertNotRegex(text, r"(?m)^\d\d:\d\d:\d\d ")
        with open(log) as f:
            self.assertIn("REQUEST", f.read())

    def test_files_read_only(self):
        """--files (create-installer --netboot without an image): the installer's own files, read-only, with Range;
        the search is answered for any model then; nothing hidden, no listing, no way out of the folder."""
        files = os.path.join(self.dir, "files")
        cache = os.path.join(self.dir, "cache", "sha256")
        os.makedirs(cache)
        os.makedirs(os.path.join(files, "mirror"))
        with open(os.path.join(cache, "ab" * 32), "wb") as f:
            f.write(b"0123456789")
        os.symlink(cache, os.path.join(files, "mirror", "sha256"))
        with open(os.path.join(files, "release.json"), "w") as f:
            f.write("{}")
        with open(os.path.join(files, ".hidden"), "w") as f:
            f.write("x")
        empty = os.path.join(self.dir, "images")
        os.makedirs(empty)
        s = self.server(empty, "--files", files)
        req = urllib.request.Request(f"{s.url}files/mirror/sha256/{'ab' * 32}", headers={"Range": "bytes=2-4"})
        with urllib.request.urlopen(req, timeout=5) as r:
            self.assertEqual((r.status, r.read()), (206, b"234"))
        self.assertEqual(status(f"{s.url}files/release.json"), 200)
        for bad in ("files/.hidden", "files/", "files/mirror", "files/../netboot-server.py", "files/mirror/%2e%2e/x"):
            self.assertEqual(status(s.url + bad), 404, bad)
        self.assertEqual(status(s.url + "files/release.json", "x=1"), 405)
        r = self.ssdinstall("find-servers", "--to", "127.0.0.1", "--find-port", str(s.find), "--model", "Other1,1",
                            "--wait", "1")
        self.assertIn(f"SERVER\t{s.url}\t", r.stdout)

    def test_request_for_another_model_refused(self):
        s = self.server()
        self.assertEqual(status(s.url + "v1/request", "model=Other1,1\nimage=test-image\n"), 409)


def status(url, body=None):
    req = urllib.request.Request(url, data=body.encode() if body else None, method="POST" if body else "GET")
    try:
        with urllib.request.urlopen(req, timeout=5) as r:
            return r.status
    except urllib.error.HTTPError as e:
        e.close()
        return e.code


def sas(digest, nt, ns):
    h = hashlib.sha256(b"hao-netboot code v1\0" + digest + nt + ns).digest()
    n = int.from_bytes(h[:8], "big") % 1_000_000
    return f"{n // 1000:03d} {n % 1000:03d}"


class Install(Base):
    """Installs into --file targets: from HTTP exactly as from the folder."""

    @classmethod
    def setUpClass(cls):
        if SKIP:
            raise unittest.SkipTest(SKIP)
        cls.ref = os.path.join(TMP, "from-folder.img")
        blank(cls.ref)
        r = subprocess.run([SSDINSTALL, "install", os.path.join(TMP, "bundles", "test-image"), cls.ref, "--file",
                            "--yes", "--agent", AGENT], capture_output=True, text=True, timeout=120)
        assert r.returncode == 0 and "INFO verify:" in r.stdout, r.stdout + r.stderr
        cls.ref_sha = sha(cls.ref)

    def test_http_install_equals_folder_install(self):
        s = self.server()
        t = blank(os.path.join(self.dir, "t.img"))
        rc, out, code = self.install(f"{s.url}v1/images/test-image", t, s)
        self.assertEqual(rc, 0, out)
        self.assertIn("INFO verify:", out)
        self.assertIn("source=network", out)
        self.assertEqual(sha(t), self.ref_sha)
        time.sleep(0.3)
        self.assertTrue(any("INSTALL" in l and "verified" in l for l in s.lines), "".join(s.lines))

    def test_dropped_connections_resume(self):
        s = self.server()
        p = Proxy(s.http, drop=3, after=300_000)
        self.addCleanup(p.close)
        t = blank(os.path.join(self.dir, "t.img"))
        rc, out, _ = self.install(f"{p.url}v1/images/test-image", t, s)
        self.assertEqual(rc, 0, out)
        self.assertEqual(p.dropped, 3)
        self.assertEqual(out.count("INFO network: connection lost"), 3, out)
        self.assertEqual(sha(t), self.ref_sha)

    def test_refused_on_the_build_mac(self):
        s = self.server()
        t = blank(os.path.join(self.dir, "t.img"))
        rc, out, _ = self.install(f"{s.url}v1/images/test-image", t, s, answer="no")
        self.assertNotEqual(rc, 0)
        self.assertIn("ERROR the build Mac refused the request", out)
        self.assertEqual(data(t), bytes(TARGET))

    def test_bundle_changed_after_handshake_refused(self):
        images = os.path.join(self.dir, "images")
        shutil.copytree(os.path.join(TMP, "bundles"), images)
        s = self.server(images)
        t = blank(os.path.join(self.dir, "t.img"))
        other = make_bundle(os.path.join(self.dir, "other"), 2)

        def swap():                         # after the code, before the user's yes: another image in its place
            dst = os.path.join(images, "test-image")
            shutil.rmtree(dst)
            shutil.copytree(other, dst)
        rc, out, _ = self.install(f"{s.url}v1/images/test-image", t, s, on_code=swap)
        self.assertNotEqual(rc, 0)
        self.assertIn("is not the one the code", out)
        self.assertEqual(data(t), bytes(TARGET))

    def test_wrong_code_refused(self):
        """A server (or a machine in between) whose answers do not give the code the target showed."""
        for field in ("digest", "reveal"):
            with self.subTest(field=field):
                s = self.server()

                def edit(head, data, field=field):
                    top, _, body = data.partition(b"\r\n\r\n")
                    lines = body.split(b"\n")
                    for i, l in enumerate(lines):
                        if l.startswith(field.encode() + b"="):
                            k = len(field) + 1
                            lines[i] = l[:k] + (b"1" if l[k:k + 1] == b"0" else b"0") + l[k + 1:]
                    return top + b"\r\n\r\n" + b"\n".join(lines)
                p = Proxy(s.http, edit=edit)
                self.addCleanup(p.close)
                t = blank(os.path.join(self.dir, f"t-{field}.img"))
                if field == "digest":       # the target shows another code; this Mac's user (wrongly) says yes
                    rc, out, code = self.install_any(p.url, t, s)
                    self.assertIn("is not the one the code", out)
                else:
                    r = self.ssdinstall("install", f"{p.url}v1/images/test-image", t, "--file", "--yes", "--agent",
                                        AGENT, "--model", MODEL)
                    rc, out = r.returncode, r.stdout
                    self.assertIn("does not match what it committed to", out)
                self.assertNotEqual(rc, 0)
                self.assertEqual(data(t), bytes(TARGET))

    def install_any(self, base, t, s):
        """As install(), but the codes on the two screens differ (an edited answer): this Mac's user says yes."""
        p = subprocess.Popen([SSDINSTALL, "install", f"{base}v1/images/test-image", t, "--file", "--yes", "--agent",
                              AGENT, "--model", MODEL, "--confirm-timeout", "60"], stdout=subprocess.PIPE,
                             stderr=subprocess.STDOUT, text=True, stdin=subprocess.DEVNULL)
        out, code = [], None
        for line in p.stdout:
            out.append(line)
            if line.startswith("CODE "):
                code = line.split(None, 1)[1].strip()
                self.assertNotEqual(s.codes.get(timeout=20), code)
                s.answer("yes")
        p.wait(60)
        p.stdout.close()
        return p.returncode, "".join(out), code

    def test_ask_erase_waits_for_the_name(self):
        """Without --yes nothing is written until the target's user gives the target's name (the app's sheet)."""
        t = blank(os.path.join(self.dir, "t.img"))
        r = subprocess.run([SSDINSTALL, "install", os.path.join(TMP, "bundles", "test-image"), t, "--file",
                            "--agent", AGENT], capture_output=True, text=True, timeout=60, input="no\n")
        self.assertNotEqual(r.returncode, 0)
        self.assertIn(f"ASK erase {t}\n", r.stdout)
        self.assertIn("ERROR aborted", r.stdout)
        self.assertEqual(data(t), bytes(TARGET))
        r = subprocess.run([SSDINSTALL, "install", os.path.join(TMP, "bundles", "test-image"), t, "--file",
                            "--agent", AGENT], capture_output=True, text=True, timeout=60, input=t + "\n")
        self.assertEqual(r.returncode, 0, r.stdout)
        self.assertEqual(sha(t), self.ref_sha)


if __name__ == "__main__":
    unittest.main()


class WayDownFromServer(Base):
    """The installer's way down (tools/hao waydown.py) pulls a server's image: ssdinstall's handshake, its CODE line as
    a write.output event, and the image's FINISH.json saved (--meta-out) and checked against the IMAGE the code was
    computed from, for the finish."""

    def test_finish_manifest_comes_with_the_image(self):
        if SKIP:
            self.skipTest(SKIP)
        sys.path.insert(0, os.path.join(TOP, "tools", "hao", "src"))
        import console_ui as CON
        import waydown as WD
        images = os.path.join(self.dir, "images")
        os.makedirs(images)
        m = WD.manifest({"model": MODEL, "target": "test"}, {"schema": 1})
        root = os.path.join(self.dir, "repo")
        with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
            repo = cli.Repo.init(root, chunk_size=CS)
        gpt_image(repo.work, IMAGE, 7)
        meta = repo.meta(); meta.update(size=IMAGE, sector_size=SECTOR); repo.save_meta(meta)
        r = subprocess.run([sys.executable, "-I", "-B", "-c", "import sys; sys.path.insert(0, sys.argv[1]); "
                            "from ssdimg.cli import main; main(sys.argv[2:])", TOOLS, "-C", root, "commit", "-m", "t"],
                           capture_output=True, text=True)
        self.assertEqual(r.returncode, 0, r.stderr)
        with redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
            streamfile.export(repo, None, os.path.join(images, "with-finish"), "With finish", 1 << 20,
                              {"model": MODEL}, WD.encode(m))
        s = self.server(images)
        threading.Thread(target=lambda: s.answer("yes") if s.codes.get(timeout=30) else None, daemon=True).start()
        target = blank(os.path.join(self.dir, "t.img"))
        out = os.path.join(self.dir, "meta")
        os.makedirs(out)
        c = CON.Console("json", out=io.StringIO())
        WD.write(c, SSDINSTALL, f"{s.url}v1/images/with-finish", None, meta_out=out, target=target,
                 extra=["--file", "--agent", AGENT, "--model", MODEL, "--confirm-timeout", "60"])
        self.assertTrue(any(e["ev"] == "write.output" and e["text"].startswith("CODE ") for e in c.events))
        self.assertEqual(WD.read(out), m)                      # checked against the IMAGE the code was computed from
        self.assertTrue(any(e["ev"] == "write.progress" and e["phase"] == "verify" for e in c.events))
