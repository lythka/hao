#!/usr/bin/env python3.14
"""netboot-server.py: start a Mac's Recovery over the network and give its installer an image after a handshake.

    sudo python3.14 -I src/installer/netboot/netboot-server.py --srv SRV --images BUNDLES [--lan] [--iface enN ...]
    python3.14 -I src/installer/netboot/netboot-server.py --images BUNDLES --http-port 8090     (images only, no root)

It runs in the foreground until Ctrl-C (or SIGTERM, --max-minutes, or --once after one verified install), and is not
installed as a service. Protocol, checks and what an attacker can do: README.md in this folder.

Boot (with --srv, needs root): firmware NetBoot (hold N, or bless --netboot) -> DHCP -> BSDP -> TFTP iPXE ->
ProxyDHCP gives iPXE http://SERVER/boot.ipxe -> per-model script sanboots SRV/http/<model>/netrec.img over HTTP (a
FAT disk image: OpenCore + the Recovery, read into RAM). After ExitBootServices nothing is read from the network.
Each interface is served in the mode it is in, re-checked every 2 s (links drop with every restart of the target):
  direct  a wired interface with link and no DHCP lease (a cable straight to the target): this server is the DHCP
          server too, on its own subnet (--direct-net for the first such interface, the next /24 for the next one),
          added as an alias. Only after the link has been up --direct-after seconds without a lease: a LAN adapter's
          lease comes seconds after its link. What the MacBookPro9,2 firmware needs there: requests are read from the
          wire (BPF), because macOS never delivers the firmware's 0.0.0.0 -> 255.255.255.255 broadcasts to a socket;
          replies to it are raw frames (DHCP/ProxyDHCP to 255.255.255.255 padded to 300 bytes, BSDP to its MAC),
          because it ignores the subnet broadcast and never answers ARP; each lease gets a static ARP entry so TFTP
          and HTTP (kernel sockets) reach it. Once another DHCP server is seen on the wire the interface is never
          direct again (never a second DHCP server on a real network). Wi-Fi is never direct.
  lan     the interface has a router's lease: only with --lan. BSDP + ProxyDHCP + TFTP + HTTP; the router gives the
          addresses, this server never does. Its socket on 0.0.0.0:67 keeps macOS's bootpd from starting, so VMs on
          this Mac that use NAT (Virtualization framework, Internet Sharing) get no DHCP lease while it runs.
  UDP 67 is otherwise left to macOS: launchd binds bootpd's listener on 0.0.0.0:67 with SO_REUSEADDR only, which
  fails while any other socket holds 0.0.0.0:67. So a direct interface's :67 socket is bound to its own address.
Services: BSDP and DHCP/ProxyDHCP (UDP 67, 4011), TFTP (UDP 69, read-only SRV/tftp), syslog (UDP 514, iPXE's console,
logged as "IPXE <ip>: ..."), HTTP (TCP --http-port, read-only SRV/http, Range, no listings). BSDP is answered only
for models with SRV/http/<model>/netrec.img, so other Macs never see a NetBoot server.

Images (with --images, no root needed): every folder in BUNDLES holding an `ssdimg bundle` (IMAGE, index.bin, ...)
is offered read-only under /v1/ on the same HTTP port; the image's bytes only after the handshake, which the user of
this Mac confirms on this terminal. The target finds this server by a UDP broadcast on --find-port.

--plain (hao create-installer --netboot) shows the user's view: a few plain sentences and the handshake's question on the terminal; the
full log goes to --log only.
"""
import argparse
import errno
import fcntl
import hashlib
import ipaddress
import os
import re
import secrets
import signal
import socket
import struct
import subprocess
import sys
import threading
import time
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

IP_BOUND_IF, IP_RECVIF = 25, 20       # macOS: pin a socket to one interface / learn a datagram's interface
IP_RECVDSTADDR = 7                    # macOS: learn the address a datagram was sent to
BIOCGBLEN, BIOCSETIF, BIOCIMMEDIATE, BIOCSHDRCMPLT = 0x40044266, 0x8020426C, 0x80044270, 0x80044275
PORT_OFS = int(os.environ.get("NETBOOT_PORT_OFFSET", "0"))   # tests without root: 67/69/4011/514 + offset
BSDP_IMAGE_ID = 0x01000001            # attributes 0x0100 = kind Mac OS X, not install; index 1 (server-local)

# The handshake (README.md, "The handshake"). Changing a label changes every code: both ends must agree.
COMMIT_LABEL = b"hao-netboot commit v1\0"
CODE_LABEL = b"hao-netboot code v1\0"
FIND, HERE = "HAOFIND1", "HAOHERE1"
BUNDLE_FILE = re.compile(r"^(IMAGE|index\.bin|head\.bin|tail\.bin|stream\.\d{3}|FINISH\.json)$")
BUNDLE_ID = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._,+-]{0,99}$")
PENDING_MAX = 4                       # requests waiting for this Mac's user at once (more are refused)
PENDING_TTL = 15 * 60                 # a request not confirmed within this many seconds expires

A = None                              # parsed arguments (configure)
SRV = TFTP_ROOT = HTTP_ROOT = IMAGES = FILES = None
LOG = None
lock = threading.RLock()                # RLock: log() is called with it held
STOP = threading.Event()


def parser():
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    ap.add_argument("--srv", help="boot service: SRV/tftp (the booter) and SRV/http/<model>/netrec.img; needs root")
    ap.add_argument("--images", help="a folder of ssdimg bundles to offer after the handshake")
    ap.add_argument("--iface", action="append", help="serve only these interfaces (default: every suitable one)")
    ap.add_argument("--direct-net", default="192.168.213.1/24",
                    help="this server's address on the first direct interface (the next ones get the following /24s)")
    ap.add_argument("--http-port", type=int, default=8080)
    ap.add_argument("--find-port", type=int, default=4012, help="UDP port the target's search is answered on")
    ap.add_argument("--bind", default="0.0.0.0", help="address of the HTTP and search sockets (tests: 127.0.0.1)")
    ap.add_argument("--booter", default="snponly.efi", help="file in SRV/tftp the firmware loads")
    ap.add_argument("--max-minutes", type=int, default=0, help="stop after this many minutes (default: until stopped)")
    ap.add_argument("--once", action="store_true", help="stop after one target reports a verified install")
    ap.add_argument("--log", help="also append the log to this file")
    ap.add_argument("--direct-after", type=int, default=15,
                    help="seconds a wired link must be up without a router's lease before it is served as a direct "
                         "cable (a LAN's lease takes about 5 s; until then it is not served)")
    ap.add_argument("--verbose", action="store_true", help="also log every request and the direct cable's frames")
    ap.add_argument("--lan", action="store_true",
                    help="also serve interfaces a router gave an address (BSDP/ProxyDHCP on a LAN); holds 0.0.0.0:67, "
                         "so VMs on this Mac that use NAT get no DHCP lease while it runs")
    ap.add_argument("--files", help="a folder offered read-only under /files/ (Range), to the clients that may boot: "
                    "what the installer needs to build the image itself (hao, release.json, the downloads by sha256)")
    ap.add_argument("--plain", action="store_true",
                    help="the user's view: plain sentences on the terminal; the full log only in --log")
    ap.add_argument("--allow-mac", action="append", default=[],
                    help="on a LAN, boot only these MAC addresses (default: any Mac of a model in SRV/http)")
    return ap


def configure(argv):
    """Parse ARGV and set the module's paths and log. Separate from main so tests can load the module."""
    global A, SRV, TFTP_ROOT, HTTP_ROOT, IMAGES, LOG, FILES
    A = parser().parse_args(argv)
    FILES = os.path.abspath(A.files) if A.files else None
    A.allow_mac = {norm_mac(m) for m in A.allow_mac if norm_mac(m)}
    SRV = os.path.abspath(A.srv) if A.srv else None
    TFTP_ROOT = os.path.join(SRV, "tftp") if SRV else None
    HTTP_ROOT = os.path.join(SRV, "http") if SRV else None
    IMAGES = os.path.abspath(A.images) if A.images else None
    if A.log:
        fd = os.open(A.log, os.O_WRONLY | os.O_APPEND | os.O_CREAT | os.O_NOFOLLOW, 0o644)
        LOG = os.fdopen(fd, "a", buffering=1)
    return A


def log(*m):
    line = time.strftime("%H:%M:%S ") + " ".join(str(x) for x in m)
    with lock:
        if not (A and A.plain):
            print(line, flush=True)
        if LOG:
            LOG.write(line + "\n")


SAID = {}


def say(key, text):
    """--plain: TEXT on the terminal, once per KEY (a later TEXT for the same KEY replaces it only when it differs);
    always in the log."""
    with lock:
        if SAID.get(key) == text:
            return
        SAID[key] = text
        if LOG:
            LOG.write(time.strftime("%H:%M:%S ") + "SAY " + text + "\n")
        if A and A.plain:
            print(text, flush=True)


def run(*cmd):
    return subprocess.run(cmd, capture_output=True, text=True)


def udp(port, bind_ip="0.0.0.0", ifindex=0, offset=True):
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    try:
        s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
        s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEPORT, 1)
        s.setsockopt(socket.SOL_SOCKET, socket.SO_BROADCAST, 1)
        if ifindex:
            s.setsockopt(socket.IPPROTO_IP, IP_BOUND_IF, ifindex)
        s.bind((bind_ip, port + (PORT_OFS if offset else 0)))
    except OSError:
        s.close()
        raise
    return s


def recv_to(sock, size):
    """(packet, client, the address it was sent to or None, arrival interface index or 0); the socket needs
    IP_RECVDSTADDR and IP_RECVIF set."""
    pkt, anc, _, src = sock.recvmsg(size, 256)
    dst, idx = None, 0
    for lvl, typ, data in anc:
        if lvl != socket.IPPROTO_IP or len(data) < 4:
            continue
        if typ == IP_RECVIF:            # struct sockaddr_dl: len, family, index (host order)
            idx = struct.unpack_from("=H", data, 2)[0]
        elif typ == IP_RECVDSTADDR:
            dst = socket.inet_ntoa(data[:4])
    return pkt, src, dst, idx


def local_addr(dst, ifindex=0):
    """(address, interface index) a reply must leave from: the address the request was sent to. The MacBookPro9,2
    firmware's TFTP ignores replies from any other address, and with several LAN interfaces a 0.0.0.0 socket's
    replies take the routed interface's address. A broadcast or unknown destination: the arrival interface's
    address. (None, 0) when there is none."""
    nets = list(NETS.values())
    if dst:
        d = ipaddress.IPv4Address(dst)
        if not (d.is_unspecified or d.is_multicast or d == ipaddress.IPv4Address("255.255.255.255")
                or any(n.bcast == dst for n in nets)):
            owner = next((n for n in nets if n.ip == dst), None)
            return dst, owner.idx if owner else 0
    n = net_for(ifindex) if ifindex else None
    return (n.ip, n.idx) if n is not None and n.ip else (None, 0)


def reply_socket(local, port=0):
    """A UDP socket bound to the reply's source address (and pinned to its interface): `local` from local_addr.
    port 0 = a new TFTP transfer ID; a fixed port shares it with the 0.0.0.0 socket (SO_REUSEPORT)."""
    ip, idx = local
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEPORT, 1)
    try:
        if idx:
            s.setsockopt(socket.IPPROTO_IP, IP_BOUND_IF, idx)
        s.bind((ip or "0.0.0.0", port + PORT_OFS if port else 0))
    except OSError as e:                # the address went away since the request: the routed one, logged
        log(f"reply socket {ip}:{port} (interface {idx}) failed: {e!r}; replying from 0.0.0.0")
        s.close()
        s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        if port:
            s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
            s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEPORT, 1)
        s.bind(("0.0.0.0", port + PORT_OFS if port else 0))
    return s


def dhcp_bind_ip(mode, ip):
    """The :67 socket's address: a direct interface's own (bootpd may hold 0.0.0.0:67 beside it), a LAN's 0.0.0.0."""
    return ip if mode == "direct" else "0.0.0.0"


# ---- interfaces ----
class Net:
    """One served interface: its mode (lan / direct / None = not served now), this server's address on it, and a BPF
    device for the wire (read: requests, foreign DHCP servers; write: raw replies)."""

    def __init__(self, name, wifi):
        self.name, self.wifi, self.slot = name, wifi, None   # slot: which /24 when direct, given at first use
        self.idx = socket.if_nametoindex(name)
        self.mode = self.ip = self.mask = self.bcast = None
        self.link = None
        self.foreign = False
        self.fd = None
        self.sock67 = None
        self.unleased_since = None          # since when the link is up without a lease (direct only after a while)
        self.generation = 0
        self.wire_lock = threading.RLock()  # serialize writes/open/retirement; readers never hold it while blocking
        m = re.search(r"ether ([0-9a-f:]+)", run("ifconfig", name).stdout)
        self.mac = bytes.fromhex(m.group(1).replace(":", "")) if m else b""

    def assign_slot(self):
        """Lowest direct /24 no present interface holds; an adapter that comes back (even under a new name) gets the
        slot it had."""
        used = {n.slot for n in NETS.values() if n is not self and n.idx and n.slot is not None}
        prev = SLOT_BY_MAC.get(self.mac)
        slot = prev if prev is not None and prev not in used else next(i for i in range(256) if i not in used)
        if self.mac:
            SLOT_BY_MAC[self.mac] = slot
        return slot

    def direct_addr(self):
        n = ipaddress.IPv4Interface(A.direct_net)
        return ipaddress.IPv4Interface(f"{n.ip + 256 * self.slot}/{n.network.prefixlen}")

    def refresh(self):
        try:
            idx = socket.if_nametoindex(self.name)
        except OSError:
            self.disappear()
            return
        if idx != self.idx:
            log(f"NET {self.name}: interface identity changed {self.idx} -> {idx}; reopening transport")
            self.retire_transport()
            self.idx = idx
        ifc = run("ifconfig", self.name).stdout
        mac = re.search(r"ether ([0-9a-f:]+)", ifc)
        if mac:
            self.mac = bytes.fromhex(mac.group(1).replace(":", ""))
        if self.mac in FOREIGN_MACS:
            self.foreign = True                 # the safety latch follows the adapter, not its name
        st = re.search(r"status: (\w+)", ifc)
        st = st.group(1) if st else "?"
        if st != self.link:
            log(f"LINK {self.name} {st}")
            self.link = st
        lease = run("ipconfig", "getpacket", self.name).returncode == 0
        if lease and self.mac not in LAN_MACS:
            LAN_MACS.add(self.mac)
            log(f"NET {self.name}: a router gave it an address: lan for good (never a DHCP server here)")
        if lease:
            ip = run("ipconfig", "getifaddr", self.name).stdout.strip()
            mask = run("ipconfig", "getoption", self.name, "subnet_mask").stdout.strip()
            self.set_mode(*(("lan", ip, mask) if ip and mask and A.lan else (None, None, None)))
        elif not self.wifi and st == "active" and not self.foreign and self.mac not in LAN_MACS:
            # Not at once: an adapter on a LAN is up seconds before the router's lease, and would be served as a
            # direct cable meanwhile. Once direct it stays direct across the target's link drops (below).
            if self.unleased_since is None:
                self.unleased_since = time.time()
            if self.mode != "direct" and time.time() - self.unleased_since < A.direct_after:
                self.set_mode(None, None, None)
                return
            if self.slot is None:
                self.slot = self.assign_slot()
            d = self.direct_addr()
            if f"inet {d.ip} " not in ifc:   # (re-)added: the alias goes with the link at every restart of the target
                run("ifconfig", self.name, "alias", str(d.ip), "netmask", str(d.netmask))
            self.set_mode("direct", str(d.ip), str(d.netmask))
        elif self.mode == "direct" and st != "active":
            pass                                # link down (target restarting): stay direct, the alias comes back
        else:
            self.set_mode(None, None, None)
        if lease or st != "active":
            self.unleased_since = None

    def disappear(self):
        """The interface is gone (adapter unplugged): drop its handles and free its /24 for whoever comes next."""
        if self.idx:
            log(f"NET {self.name}: interface gone; it is served again when it returns")
        self.retire_transport()
        self.idx = 0
        self.slot = None
        self.link = None

    def close_wire(self, fd):
        try:
            os.close(fd)
        except OSError as e:
            log(f"NET {self.name}: closing retired wire failed: {e!r}")

    def fail_wire(self, fd, generation, error):
        """A stale reader/writer cannot retire a newer descriptor with the same number."""
        with self.wire_lock:
            if generation != self.generation or fd != self.fd:
                return False
            self.fd = None
            self.generation += 1
            self.close_wire(fd)
            log(f"NET {self.name}: wire failed: {error!r}; retry on next active refresh")
            return True

    def retire_transport(self):
        # A reappearing interface can keep its name and address but get a new kernel index. Neither the old bound
        # socket nor its BPF descriptor is reusable.
        with self.wire_lock:
            self.generation += 1
            if self.sock67:
                self.sock67.close()
                self.sock67 = None
            if self.fd is not None:
                fd, self.fd = self.fd, None
                self.close_wire(fd)
            self.mode = self.ip = self.mask = self.bcast = None
            # The direct-network slot and the foreign-DHCP latch are kept.

    def set_mode(self, mode, ip, mask):
        with self.wire_lock:
            if (mode, ip) == (self.mode, self.ip):
                # A link cycle can invalidate BPF without changing name, index or address. Only the periodic
                # active-link path repairs it, never a dead reader.
                if mode == "direct" and self.fd is None and self.link == "active":
                    self.open_bpf()
                return
            self.mode, self.ip, self.mask = mode, ip, mask
            self.bcast = str(ipaddress.IPv4Network(f"{ip}/{mask}", strict=False).broadcast_address) if ip else None
            log(f"NET {self.name}: " + (f"{mode} {ip}/{mask}" + (" (DHCP server too)" if mode == "direct" else
                                                                  " (the router gives addresses)") if mode else "not served"))
            if self.sock67:
                self.sock67.close()
                self.sock67 = None
            if mode:                            # never a :67 socket on an interface not served
                try:                            # replies out of this interface from :67; on a LAN also its broadcasts
                    self.sock67 = udp(67, dhcp_bind_ip(mode, ip), self.idx)
                    threading.Thread(target=dhcp_loop, args=(self.sock67, False), daemon=True).start()
                except OSError as e:
                    log(f"NET {self.name}: socket on :67 failed: {e!r}")
            if mode == "direct" and self.fd is None:
                self.open_bpf()                 # the wire only on a direct cable: a LAN's traffic is not read
            elif mode != "direct" and self.fd is not None:
                self.generation += 1
                fd, self.fd = self.fd, None
                self.close_wire(fd)

    def open_bpf(self):
        with self.wire_lock:
            if self.fd is not None or self.mode != "direct":
                return
            for i in range(256):
                try:
                    fd = os.open(f"/dev/bpf{i}", os.O_RDWR)
                except OSError:
                    continue
                try:
                    fcntl.ioctl(fd, BIOCSETIF, struct.pack("16s16x", self.name.encode()))
                    fcntl.ioctl(fd, BIOCIMMEDIATE, struct.pack("I", 1))
                    fcntl.ioctl(fd, BIOCSHDRCMPLT, struct.pack("I", 1))  # keep our source MAC
                except OSError as e:
                    self.close_wire(fd)
                    log(f"NET {self.name}: wire setup failed: {e!r}; retry on next active refresh")
                    return
                self.fd = fd
                generation = self.generation
                threading.Thread(target=lambda: _logged(lambda: wire_loop(self, fd, generation)), daemon=True).start()
                return
            log(f"NET {self.name}: no free /dev/bpf device (not root?): no wire, no raw replies")

    def send_raw(self, payload, dport=68, dst_ip=b"\xff" * 4, dst_mac=b"\xff" * 6):
        """A reply as a raw Ethernet frame, padded to the 300-byte BOOTP minimum (see the docstring: direct)."""
        with self.wire_lock:
            if self.fd is None:
                return False
            payload = payload.ljust(300, b"\0")
            udp_ = struct.pack("!HHHH", 67, dport, 8 + len(payload), 0) + payload
            iph = struct.pack("!BBHHHBBH4s4s", 0x45, 0, 20 + len(udp_), 0, 0, 64, 17, 0, socket.inet_aton(self.ip), dst_ip)
            iph = iph[:10] + struct.pack("!H", ip_csum(iph)) + iph[12:]
            fd, generation = self.fd, self.generation
            try:
                os.write(fd, dst_mac + self.mac + b"\x08\x00" + iph + udp_)
            except OSError as e:
                if e.errno in (errno.ENXIO, errno.ENODEV, errno.ENETDOWN, errno.EBADF):
                    self.fail_wire(fd, generation, e)
                raise  # no false lease success or second transport retry for this packet
            return True

    def send_bcast(self, pkt):
        """DHCP/ProxyDHCP reply to a client without an address"""
        if self.mode == "direct" and self.send_raw(pkt):
            return "raw 255.255.255.255"
        # lan: the subnet broadcast from <ip>:67 (macOS refuses sends to 255.255.255.255 from this socket)
        self.sock67.sendto(pkt, (self.bcast, 68 + PORT_OFS))
        return self.bcast


NETS = {}
SLOT_BY_MAC = {}                       # adapter MAC -> its direct /24 slot (kept across unplug/replug)
FOREIGN_MACS = set()                   # adapters that saw another DHCP server: lan for good, whatever their name
LAN_MACS = set()                       # adapters that ever got a router lease: never direct until the server restarts
CLIENTS = {}                           # client MAC -> {ip, iface, mode, kind, time}: who asked what, for allowed_client


def candidates():
    """[(name, wifi)]: Wi-Fi and wired ports from networksetup (no Thunderbolt Bridge members, no virtual ones)"""
    out, res, port = run("networksetup", "-listallhardwareports").stdout, [], ""
    for line in out.splitlines():
        if line.startswith("Hardware Port:"):
            port = line.split(":", 1)[1].strip()
        elif line.startswith("Device:"):
            dev = line.split(":", 1)[1].strip()
            if A.iface and dev not in A.iface:
                continue
            # Thunderbolt Bridge and its member ports ("Thunderbolt 1", ...) are skipped; a Thunderbolt Ethernet
            # adapter ("Thunderbolt Ethernet Slot 1") is an ordinary wired port.
            tb_bridge = "Thunderbolt" in port and "Ethernet" not in port
            if port == "Wi-Fi" or (not tb_bridge and dev.startswith("en")):
                res.append((dev, port == "Wi-Fi"))
    return res


def refresh_nets():
    current = candidates()
    names = {name for name, _ in current}
    for name, net in list(NETS.items()):
        if name not in names and net.idx:
            net.disappear()
    for name, wifi in current:
        if name not in NETS:
            try:
                NETS[name] = Net(name, wifi)
            except OSError:
                continue
        NETS[name].refresh()


def net_for(ifindex=0, ip=None):
    for n in list(NETS.values()):
        if (ifindex and n.idx == ifindex) or (ip and n.ip and ipaddress.IPv4Address(ip) in
                                               ipaddress.IPv4Network(f"{n.ip}/{n.mask}", strict=False)):
            return n
    return None


# ---- DHCP packets ----
def parse(pkt):
    if len(pkt) < 240 or pkt[236:240] != b"\x63\x82\x53\x63":
        return None
    h = dict(op=pkt[0], htype=pkt[1], hlen=pkt[2], xid=pkt[4:8], flags=pkt[10:12], ciaddr=pkt[12:16],
             giaddr=pkt[24:28], chaddr=pkt[28:44])
    opts, i = {}, 240
    while i < len(pkt) and pkt[i] != 255:
        if pkt[i] == 0:
            i += 1
            continue
        if i + 1 >= len(pkt):
            break
        t, n = pkt[i], pkt[i + 1]
        opts[t] = opts.get(t, b"") + pkt[i + 2:i + 2 + n]
        i += 2 + n
    h["opts"] = opts
    return h


def tlv(items):
    return b"".join(bytes([t, len(v)]) + v for t, v in items)


def reply(net, req, opts, yiaddr=b"\0" * 4, sname=b"", file=b""):
    hdr = struct.pack("!BBBB4sH2s4s4s4s4s16s64s128s", 2, req["htype"], req["hlen"], 0, req["xid"], 0, req["flags"],
                      req["ciaddr"], yiaddr, socket.inet_aton(net.ip), req["giaddr"], req["chaddr"],
                      sname.ljust(64, b"\0"), file.ljust(128, b"\0"))
    body = b"".join(bytes([t, len(v)]) + v for t, v in opts) + b"\xff"
    return hdr + b"\x63\x82\x53\x63" + body


def ip_csum(h):
    t = sum(struct.unpack(f"!{len(h) // 2}H", h))
    while t >> 16:
        t = (t & 0xFFFF) + (t >> 16)
    return ~t & 0xFFFF


def mac(req):
    return ":".join(f"{b:02x}" for b in req["chaddr"][:6])


def models():
    try:
        return {d for d in os.listdir(HTTP_ROOT) if os.path.isfile(os.path.join(HTTP_ROOT, d, "netrec.img"))}
    except (FileNotFoundError, TypeError):
        return set()


def handle_bsdp(net, req):
    vci = req["opts"].get(60, b"").decode(errors="replace")
    model = vci.split("/")[2] if vci.count("/") >= 2 else "?"
    sub = {}
    raw, i = req["opts"].get(43, b""), 0
    while i + 1 < len(raw):
        sub[raw[i]] = raw[i + 2:i + 2 + raw[i + 1]]
        i += 2 + raw[i + 1]
    kind = sub.get(1, b"\0")[0]
    if model not in models():
        log(f"BSDP {['?', 'LIST', 'SELECT', 'FAILED'][kind if kind < 4 else 0]} from {mac(req)} {vci}: "
            f"no image for {model}, ignored")
        return
    ciaddr = socket.inet_ntoa(req["ciaddr"])
    if ciaddr == "0.0.0.0":
        log(f"BSDP from {mac(req)} without ciaddr, ignored")
        return
    if net.mode != "direct" and A.allow_mac and mac(req) not in A.allow_mac:
        log(f"BSDP from {mac(req)} on {net.name} ignored: not an --allow-mac address")
        return
    port = struct.unpack("!H", sub[5])[0] if len(sub.get(5, b"")) == 2 else 68
    base = [(53, b"\x05"), (54, socket.inet_aton(net.ip)), (60, b"AAPLBSDPC")]
    name = f"hao Recovery ({model})".encode()
    if kind == 1:                      # LIST: one image, also the default (what the N key boots)
        img = struct.pack("!I", BSDP_IMAGE_ID)
        v = tlv([(1, b"\x01"), (3, socket.inet_aton(net.ip)), (4, struct.pack("!H", 0x8080)), (7, img),
                 (9, img + bytes([len(name)]) + name)])
        pkt = reply(net, req, base + [(43, v)])
        what = f"LIST   {mac(req)} {ciaddr} {model} -> image {BSDP_IMAGE_ID:#010x} '{name.decode()}'"
    elif kind == 2:                    # SELECT: the booter over TFTP
        sel = sub.get(8, struct.pack("!I", BSDP_IMAGE_ID))
        root = f"http://{net.ip}:{A.http_port}/{model}/netrec.img".encode()
        v = tlv([(1, b"\x02"), (8, sel)])
        pkt = reply(net, req, base + [(17, root), (43, v)], sname=net.ip.encode(), file=A.booter.encode())
        what = f"SELECT {mac(req)} {ciaddr} {model} image {sel.hex()} -> tftp://{net.ip}/{A.booter}"
    else:
        log(f"BSDP type {kind} from {mac(req)} {model} (sub-options {sorted(sub)}): ignored")
        return
    # direct: raw to its MAC (the firmware repeats INFORM[LIST] while kernel unicasts wait on ARP)
    if not (net.mode == "direct" and net.send_raw(pkt, port, req["ciaddr"], bytes(req["chaddr"][:6]))):
        net.sock67.sendto(pkt, (ciaddr, port))
    log(f"BSDP {what} on {net.name}")
    CLIENTS[mac(req)] = {"ip": ciaddr, "iface": net.name, "mode": net.mode, "kind": "bsdp", "time": time.time()}


def lease_ip(net, req):
    """direct: one fixed address per MAC in the interface's subnet (.100-.199), never the server's own"""
    n = ipaddress.IPv4Network(f"{net.ip}/{net.mask}", strict=False)
    ip = n.network_address + 100 + req["chaddr"][5] % 100
    return str(ip if str(ip) != net.ip else ip + 1)


def handle_dhcp(net, req):
    t = req["opts"].get(53, b"\0")[0]
    if bytes(req["chaddr"][:6]) in {n.mac for n in list(NETS.values())}:
        return                         # this Mac's own DHCP client: a lease from us would latch the cable to lan
    if t == 3 and req["opts"].get(54, socket.inet_aton(net.ip)) != socket.inet_aton(net.ip):
        return                         # REQUEST for another server's offer
    ip = lease_ip(net, req)
    opts = [(53, b"\x02" if t == 1 else b"\x05"), (54, socket.inet_aton(net.ip)), (51, struct.pack("!I", 3600)),
            (1, socket.inet_aton(net.mask))]
    # static ARP entry for the lease: the firmware does not answer ARP, so BSDP, TFTP and HTTP to it wait forever
    run("arp", "-d", ip)
    r = run("arp", "-s", ip, mac(req), "ifscope", net.name)
    if r.returncode:
        log(f"ARP: static entry {ip} {mac(req)} failed: {(r.stderr or r.stdout).strip()}")
    how = net.send_bcast(reply(net, req, opts, yiaddr=socket.inet_aton(ip)))
    CLIENTS[mac(req)] = {"ip": ip, "iface": net.name, "mode": net.mode, "kind": "lease", "time": time.time()}
    log(f"DHCP {'OFFER' if t == 1 else 'ACK  '} {mac(req)} -> {ip}/{net.mask} on {net.name} via {how} "
        f"({req['opts'].get(60, b'').decode(errors='replace')})")


def handle_ipxe(net, req, src, proxy_port, local=(None, 0)):
    t = req["opts"].get(53, b"\0")[0]
    script = f"http://{net.ip}:{A.http_port}/boot.ipxe".encode()
    opts = [(53, b"\x02" if t == 1 else b"\x05"), (54, socket.inet_aton(net.ip)), (60, b"PXEClient"), (67, script)]
    if proxy_port:                     # ProxyDHCP REQUEST on 4011: iPXE has its address now, answer it directly
        with reply_socket(local if local[0] else (net.ip, net.idx), 4011) as s:   # from the address it was sent to
            s.sendto(reply(net, req, opts, file=script), src)
        log(f"PROXY ACK   {mac(req)} {src[0]} -> {script.decode()}")
        CLIENTS[mac(req)] = {"ip": src[0], "iface": net.name, "mode": net.mode, "kind": "proxy", "time": time.time()}
    elif t == 1:                       # DISCOVER: offer no address, only the boot file
        how = net.send_bcast(reply(net, req, opts, file=script))
        log(f"PROXY OFFER {mac(req)} -> {script.decode()} on {net.name} via {how}")


SHARED_PORTS = (4011, 69, 514)         # the 0.0.0.0 sockets; never 67 (bootpd's, see the docstring)
SOCK = {}                              # port -> its 0.0.0.0 socket
recent = {}                            # (xid, options, port) -> time: one answer per request, socket or wire


def handle_packet(net, pkt, src, proxy_port, via, local=(None, 0)):
    req = parse(pkt)
    if not req or req["op"] != 1 or net is None or not net.mode:
        return
    o = req["opts"]
    t = o.get(53, b"\0")[0]
    bsdp = t == 8 and o.get(60, b"").startswith(b"AAPLBSDPC/")
    ipxe = b"iPXE" in o.get(77, b"")
    dhcp = net.mode == "direct" and not proxy_port and t in (1, 3)
    if not (bsdp or ipxe or dhcp):
        return                         # a LAN's other machines: not ours, not logged
    # The same request seen twice (socket and wire): same xid AND same options. Not xid + type: the MacBookPro9,2
    # firmware sends BSDP LIST and SELECT with one xid, both INFORMs.
    key = (req["xid"], pkt[240:], proxy_port)
    with lock:
        if time.time() - recent.get(key, 0) < 2:
            return
        recent[key] = time.time()
    if A.verbose and net.mode == "direct":
        log(f"DHCP in  {mac(req)} type {t:02x} flags {req['flags'].hex()} port {4011 if proxy_port else 67} "
            f"vci {o.get(60, b'').decode(errors='replace')!r} from {src[0]} on {net.name} ({via})")
    try:
        if bsdp and not proxy_port:
            handle_bsdp(net, req)
            return
        if dhcp:                       # direct: every DISCOVER/REQUEST (the firmware's carries no vendor class)
            handle_dhcp(net, req)
        if ipxe and t in (1, 3):
            handle_ipxe(net, req, src, proxy_port, local)
    except Exception as e:
        log("DHCP error:", repr(e))


def dhcp_loop(sock, proxy_port=False):
    sock.setsockopt(socket.IPPROTO_IP, IP_RECVIF, 1)
    sock.setsockopt(socket.IPPROTO_IP, IP_RECVDSTADDR, 1)
    while True:
        try:
            pkt, src, dst, idx = recv_to(sock, 4096)
        except OSError:
            return                             # closed: the interface changed mode
        handle_packet(net_for(idx, src[0]), pkt, src, proxy_port, "socket", local_addr(dst, idx))


# ---- wire (BPF): requests the kernel does not deliver, foreign DHCP servers, a log of the direct cable ----
def wire_loop(net, fd, generation):
    with net.wire_lock:
        if generation != net.generation or fd != net.fd:
            return
        try:
            blen = struct.unpack("I", fcntl.ioctl(fd, BIOCGBLEN, struct.pack("I", 0)))[0]
        except OSError as e:
            net.fail_wire(fd, generation, e)
            return
    seen, quiet, t_last = {}, {}, time.time()
    while generation == net.generation and fd == net.fd:
        try:
            buf, off = os.read(fd, blen), 0
        except OSError as e:
            if e.errno == errno.EINTR:
                continue
            net.fail_wire(fd, generation, e)
            return
        if not buf:
            net.fail_wire(fd, generation, "end of wire input")
            return
        while off + 18 <= len(buf):
            if generation != net.generation or fd != net.fd:
                return
            caplen, datalen, hdrlen = struct.unpack_from("IIH", buf, off + 8)
            f = buf[off + hdrlen:off + hdrlen + caplen]
            off += (hdrlen + caplen + 3) & ~3
            if len(f) < 34 or f[6:12] == net.mac:
                continue
            et, d = struct.unpack("!H", f[12:14])[0], f[14:]
            if et == 0x0800 and d[9] == 17 and len(d) >= 28:
                ihl = (d[0] & 15) * 4
                sp, dp = struct.unpack("!HH", d[ihl:ihl + 4])
                if sp == 67 and dp == 68 and not net.foreign:
                    net.foreign = True         # another DHCP server: a real network, never answer DHCP here
                    FOREIGN_MACS.add(net.mac)
                    log(f"NET {net.name}: DHCP server {':'.join(f'{b:02x}' for b in f[6:12])} seen on the wire: lan only")
                    if net.mode == "direct":
                        run("ifconfig", net.name, "-alias", net.ip)
                        net.set_mode(None, None, None)
                        return
                if dp in (67, 4011) and net.mode:
                    handle_packet(net, d[ihl + 8:], (socket.inet_ntoa(d[12:16]), sp), dp == 4011, "wire",
                                  local_addr(socket.inet_ntoa(d[16:20]), net.idx))
            if net.mode != "direct" or not A.verbose:
                continue                       # frames are logged with --verbose, and never a LAN's
            src = ":".join(f"{b:02x}" for b in f[6:12])
            n = seen[src] = seen.get(src, 0) + 1
            if n <= 12:
                if et == 0x0806:
                    what = f"ARP {'who-has' if d[7] == 1 else 'reply'} {socket.inet_ntoa(d[24:28])} from {socket.inet_ntoa(d[14:18])}"
                elif et == 0x0800:
                    ihl = (d[0] & 15) * 4
                    what = f"IPv4 {socket.inet_ntoa(d[12:16])} -> {socket.inet_ntoa(d[16:20])} proto {d[9]}"
                    if d[9] in (6, 17):
                        what += " ports %d->%d" % struct.unpack("!HH", d[ihl:ihl + 4])
                else:
                    what = f"ethertype {et:#06x} len {datalen}"
                log(f"WIRE {net.name} {src} {what}")
            else:
                quiet[src] = quiet.get(src, 0) + 1
        if quiet and time.time() - t_last > 30:
            log(f"WIRE {net.name} (more) " + ", ".join(f"{k}: {v} frames" for k, v in quiet.items()))
            quiet.clear()
            t_last = time.time()


# ---- who may fetch boot files ----
ARP_CACHE = {}                         # client ip -> (mac or None, how, time)
REFUSED = {}                           # client ip -> time of the last refusal logged (one line per minute per client)


def norm_mac(s):
    """arp prints 2:0:0:a:b:c (no leading zeros): 02:00:00:0a:0b:0c, or None"""
    p = s.lower().split(":")
    return ":".join(x.zfill(2) for x in p) if len(p) == 6 and all(re.fullmatch(r"[0-9a-f]{1,2}", x) for x in p) else None


def client_mac(ip):
    """(mac, how) for a client address: the ARP table first (what the kernel will deliver our replies to), else the
    address the client gave in its own BSDP/ProxyDHCP request (CLIENTS). Cached 30 s per address."""
    t = time.time()
    hit = ARP_CACHE.get(ip)
    if hit and t - hit[2] < 30:
        return hit[0], hit[1]
    m = re.search(r" at ([0-9A-Fa-f:]+) on ", run("arp", "-n", ip).stdout or "")
    mac_, how = (norm_mac(m.group(1)), "arp") if m else (None, "")
    if not mac_:
        seen = sorted((v.get("time", 0), k) for k, v in list(CLIENTS.items()) if v.get("ip") == ip)
        mac_, how = (seen[-1][1], "request") if seen else (None, "no arp entry, no request")
    ARP_CACHE[ip] = (mac_, how, t)
    return mac_, how


def allowed_client(ip, what):
    """TFTP and HTTP boot files go to this Mac itself, to anything on a direct cable, and on a LAN to anyone unless
    --allow-mac names the MACs that may boot. The interface is judged by the CLIENT address (where replies are
    routed), never by the address the request was sent to. A MAC can be spoofed by anyone on that LAN: this raises
    the bar, it is not authentication (the image itself is behind the handshake)."""
    try:
        addr = ipaddress.IPv4Address(ip)
    except ValueError:
        return False
    nets = list(NETS.values())
    if addr.is_loopback or any(n.ip == ip for n in nets):
        return True
    net = net_for(ip=ip)
    if net is not None and net.mode == "direct":
        return True
    if net is None:
        why = "not on a served network"
    elif not A.allow_mac:
        return True
    else:
        mac_, how = client_mac(ip)
        if mac_ and mac_ in A.allow_mac:
            return True
        why = f"MAC {mac_} ({how}) is not an --allow-mac address" if mac_ else f"MAC unknown ({how})"
    t = time.time()
    if t - REFUSED.get(ip, 0) >= 60:
        REFUSED[ip] = t
        log(f"REFUSED {what} from {ip} on {net.name if net else '?'}: {why} (more from it within 60 s not logged)")
    return False


# ---- TFTP (RFC 1350 + 2347/2348/2349) ----
def tftp_send(client, path, options, local=(None, 0)):
    with reply_socket(local) as s:      # the new transfer ID on the address the RRQ was sent to
        s.settimeout(1.0)
        tftp_blocks(s, client, path, options)


def tftp_blocks(s, client, path, options):
    size = os.path.getsize(path)
    blksize = min(max(int(options.get("blksize", 512)), 8), 65464) if "blksize" in options else 512

    def xfer(pkt, want):
        for _ in range(6):
            s.sendto(pkt, client)
            try:
                while True:
                    d, peer = s.recvfrom(1024)
                    if peer != client:
                        continue
                    op, n = struct.unpack("!HH", d[:4])
                    if op == 4 and n == want:
                        return True
                    if op == 5:
                        return False
            except socket.timeout:
                continue
        return False
    acked = {k: str(v) for k, v in (("blksize", blksize), ("tsize", size)) if k in options}
    if "timeout" in options:
        acked["timeout"] = options["timeout"]
    t0 = time.time()
    # the firmware's first request only asks the size (tsize) and answers the OACK with an error: normal
    if acked and not xfer(b"\x00\x06" + b"".join(k.encode() + b"\0" + v.encode() + b"\0" for k, v in acked.items()), 0):
        log(f"TFTP {client[0]} {os.path.relpath(path, TFTP_ROOT)}: size query answered ({acked})")
        return
    with open(path, "rb") as f:
        blk = 1
        while True:
            data = f.read(blksize)
            if not xfer(struct.pack("!HH", 3, blk & 0xFFFF) + data, blk & 0xFFFF):
                log(f"TFTP {client[0]} {path}: aborted at block {blk}")
                return
            if len(data) < blksize:
                break
            blk += 1
    log(f"TFTP {client[0]} {os.path.relpath(path, TFTP_ROOT)}: {size} B in {time.time() - t0:.1f}s (blksize {blksize})")
    say("start", "The MacBook Pro is starting from this Mac.")


def tftp_error(local, client, code, text):
    with reply_socket(local) as s:
        s.sendto(struct.pack("!HH", 5, code) + text + b"\0", client)


def tftp_loop(sock):
    sock.setsockopt(socket.IPPROTO_IP, IP_RECVIF, 1)
    sock.setsockopt(socket.IPPROTO_IP, IP_RECVDSTADDR, 1)
    while True:
        try:
            d, client, dst, idx = recv_to(sock, 1024)
        except OSError:
            return                             # closed
        local = local_addr(dst, idx)
        if len(d) < 4 or struct.unpack("!H", d[:2])[0] != 1:
            continue
        parts = d[2:].split(b"\0")
        name = parts[0].decode(errors="replace").replace("\\", "/").lstrip("/")
        options = {parts[i].decode().lower(): parts[i + 1].decode() for i in range(2, len(parts) - 1, 2) if parts[i]}
        path = os.path.normpath(os.path.join(TFTP_ROOT, name))
        if not path.startswith(TFTP_ROOT + os.sep) or not os.path.isfile(path):
            tftp_error(local, client, 1, b"File not found")
            log(f"TFTP {client[0]} {name}: not found")
            continue
        if not allowed_client(client[0], f"TFTP {name}"):
            tftp_error(local, client, 2, b"Access violation")
            continue
        log(f"TFTP RRQ {client[0]} {name} {options} to {dst} (reply from {local[0] or 'the routed address'})")
        threading.Thread(target=lambda: _logged(lambda: tftp_send(client, path, options, local)), daemon=True).start()


# ---- syslog: iPXE's console ----
def syslog_loop(sock):
    while True:
        d, src = sock.recvfrom(2048)
        msg = re.sub(r"^<\d+>", "", d.decode(errors="replace")).strip()
        if msg:
            log(f"IPXE {src[0]}: {msg}")


# ---- boot scripts: SRV/http files win; otherwise these ----
TOP_SCRIPT = """#!ipxe
chain http://@SERVER@/${smbios/product:uristring}/boot.ipxe || goto nomodel
:nomodel
echo hao-netboot: ${net0/mac} ${ip}: no Recovery for ${smbios/product} on this server, back to the firmware in 30 s
sleep 30
exit 1
"""
MODEL_SCRIPT = """#!ipxe
sanboot --no-describe http://@SERVER@/@MODEL@/netrec.img || goto failed
:failed
echo hao-netboot: sanboot of @MODEL@ from @SERVER@ failed, back to the firmware in 30 s
sleep 30
exit 1
"""


def boot_script(rel):
    """The generated script for REL (boot.ipxe or MODEL/boot.ipxe), or None."""
    if rel == "boot.ipxe":
        return TOP_SCRIPT
    model, _, name = rel.partition("/")
    if name == "boot.ipxe" and model in models():
        return MODEL_SCRIPT.replace("@MODEL@", urllib.parse.quote(model, safe=""))
    return None


# ---- images: the bundles, the handshake and its sessions ----
def sas(digest, target_nonce, server_nonce):
    """The six-digit code both screens show (README.md, "The handshake")."""
    h = hashlib.sha256(CODE_LABEL + digest + target_nonce + server_nonce).digest()
    n = int.from_bytes(h[:8], "big") % 1_000_000
    return f"{n // 1000:03d} {n % 1000:03d}"


def commitment(server_nonce):
    return hashlib.sha256(COMMIT_LABEL + server_nonce).hexdigest()


def read_kv(data):
    return dict(l.split("=", 1) for l in data.decode("utf-8", "replace").splitlines() if "=" in l)


def bundles():
    """{id: (folder, IMAGE key/values, sha256 of IMAGE)} for every bundle folder in IMAGES, read now."""
    out = {}
    try:
        names = sorted(os.listdir(IMAGES)) if IMAGES else []
    except OSError:
        return out
    for name in names:
        p = os.path.join(IMAGES, name, "IMAGE")
        if not os.path.isfile(p):
            continue
        if not BUNDLE_ID.match(name):
            log(f"IMAGES {name!r}: not offered (a folder name of letters, digits and . _ , + - only)")
            continue
        try:
            with open(p, "rb") as f:
                data = f.read(1 << 16)
        except OSError:
            continue
        kv = read_kv(data)
        if kv.get("format") != "ssdstream1":
            continue
        out[name] = (os.path.join(IMAGES, name), kv, hashlib.sha256(data).digest())
    return out


class Session:
    def __init__(self, client, model, image, folder, digest):
        self.id = secrets.token_hex(16)
        self.client, self.model, self.image, self.folder, self.digest = client, model, image, folder, digest
        self.server_nonce = secrets.token_bytes(32)
        self.target_nonce = None
        self.code = None
        self.state = "new"            # new -> waiting -> confirmed | refused | expired; confirmed -> done
        self.created = time.time()
        self.sent = 0


SESSIONS = {}                         # id -> Session
QUEUE = []                            # sessions waiting for this Mac's user, oldest first
OPERATOR = threading.Condition(lock)


def expire():
    """Under lock: unconfirmed requests older than PENDING_TTL are expired."""
    t = time.time()
    for s in list(SESSIONS.values()):
        if s.state in ("new", "waiting") and t - s.created > PENDING_TTL:
            s.state = "expired"
            if s in QUEUE:
                QUEUE.remove(s)
            log(f"REQUEST {s.id[:8]} from {s.client}: expired, not confirmed within {PENDING_TTL // 60} min")


def new_session(client, model, image):
    bs = bundles()
    if image not in bs:
        return None, "no such image"
    folder, kv, digest = bs[image]
    if kv.get("model") and model != kv["model"]:
        return None, f"image {image} is for {kv['model']}, not {model}"
    with lock:
        expire()
        for s in SESSIONS.values():          # one open request per target address: a new one replaces it
            if s.client == client and s.state in ("new", "waiting"):
                s.state = "refused"
                if s in QUEUE:
                    QUEUE.remove(s)
        if sum(1 for s in SESSIONS.values() if s.state in ("new", "waiting")) >= PENDING_MAX:
            return None, "too many open requests"
        s = Session(client, model, image, folder, digest)
        SESSIONS[s.id] = s
    return s, None


def take_nonce(sid, nonce, client):
    with lock:
        s = SESSIONS.get(sid)
        if s is None or s.state != "new" or s.client != client:
            return None
        s.target_nonce = nonce
        s.code = sas(s.digest, nonce, s.server_nonce)
        s.state = "waiting"
        QUEUE.append(s)
        OPERATOR.notify_all()
    return s


def announce(s):
    log(f"REQUEST {s.id[:8]} from {s.client} ({s.model}) for image {s.image!r} "
        f"(IMAGE sha256 {s.digest.hex()[:16]}...)")
    if A.plain:
        name = s.model if s.model != "MacBookPro9,2" else "The MacBook Pro"
        print(f"\n  {name} asks for macOS 27. Its screen shows a code. If the code is\n\n        {s.code}\n\n"
              "  type yes and press Return (anything else: type no): ", end="", flush=True)
        return
    print(f"\n  The Mac at {s.client} asks for {s.image!r}. Its screen must show the code\n\n"
          f"        {s.code}\n\n  Type yes to send the image if it does, or no to refuse: ", end="", flush=True)


def operator_loop(stream):
    """This Mac's user answers the oldest waiting request: yes or no on this terminal (stdin)."""
    shown = None
    while not STOP.is_set():
        with lock:
            expire()
            head = QUEUE[0] if QUEUE else None
        if head is None:
            with OPERATOR:
                OPERATOR.wait(1)
            continue
        if head is not shown:
            announce(head)
            shown = head
        line = stream.readline()
        if not line:                          # no terminal: nothing can be confirmed
            log("stdin closed: requests can no longer be confirmed")
            return
        answer = line.strip().lower()
        with lock:
            if head.state != "waiting":
                shown = None
                continue
            if answer in ("yes", "y"):
                head.state = "confirmed"
            elif answer in ("no", "n"):
                head.state = "refused"
            else:
                print("  yes or no: ", end="", flush=True)
                continue
            QUEUE.remove(head)
        shown = None
        log(f"REQUEST {head.id[:8]} from {head.client}: {head.state} by this Mac's user")


def http_body(kv):
    return "".join(f"{k}={v}\n" for k, v in kv.items()).encode()


# ---- HTTP: boot files (Range), scripts, and the images ----
stats = {}


class H(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def send_text(self, status, data=b"", ctype="text/plain; charset=utf-8"):
        self.send_response(status)
        self.send_header("Content-Type", ctype)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(data)

    def form(self):
        n = int(self.headers.get("Content-Length") or 0)
        if n > 4096:
            return None
        return read_kv(self.rfile.read(n)) if n else {}

    def do_HEAD(self):
        self.route()

    def do_GET(self):
        self.route()

    def do_POST(self):
        self.route()

    def route(self):
        url = urllib.parse.urlsplit(self.path)
        if url.path.startswith("/v1/"):
            if IMAGES is None:
                return self.send_text(404)
            try:
                return self.images(url)
            except (BrokenPipeError, ConnectionResetError):
                return
        if self.command == "POST":
            return self.send_text(405)
        if url.path.startswith("/files/"):
            return self.release_file(url.path[len("/files/"):])
        self.boot_file(url.path)

    # -- --files: read-only, the clients that may boot; no listings, no hidden names, no way out of the folder
    def release_file(self, rel):
        rel = urllib.parse.unquote(rel)
        parts = rel.split("/")
        if FILES is None or not rel or any(not x or x.startswith(".") for x in parts):
            return self.send_text(404)
        if not allowed_client(self.client_address[0], f"HTTP {self.command} /files/{rel}"):
            return self.send_text(403)
        p = os.path.join(FILES, *parts)
        if not os.path.isfile(p):
            log(f"HTTP {self.client_address[0]} {self.command} /files/{rel}: 404")
            return self.send_text(404)
        self.send_range(p, "files/" + rel)

    # -- images (README.md: "Messages") --
    def images(self, url):
        client = self.client_address[0]
        parts = url.path.split("/")[2:]
        q = urllib.parse.parse_qs(url.query)
        if parts == ["images"] and self.command == "GET":
            model = q.get("model", [""])[0]
            lines = []
            for bid, (_, kv, digest) in bundles().items():
                if model and kv.get("model") and kv["model"] != model:
                    continue
                keys = ("name", "model", "macos_version", "macos_build", "size", "data_bytes", "stream_bytes",
                        "created", "commit")
                lines.append("\t".join([f"id={bid}"] + [f"{k}={kv.get(k, '')}" for k in keys]
                                       + [f"digest={digest.hex()}"]))
            return self.send_text(200, "".join(l + "\n" for l in lines).encode())
        if parts == ["request"] and self.command == "POST":
            f = self.form() or {}
            s, why = new_session(client, f.get("model", ""), f.get("image", ""))
            if s is None:
                log(f"REQUEST from {client} for {f.get('image')!r} refused: {why}")
                return self.send_text(409, http_body({"error": why}))
            log(f"REQUEST {s.id[:8]} from {client} ({s.model}) for {s.image!r}: commitment sent")
            return self.send_text(200, http_body({"session": s.id, "digest": s.digest.hex(),
                                                  "commit": commitment(s.server_nonce)}))
        if parts == ["nonce"] and self.command == "POST":
            f = self.form() or {}
            try:
                nonce = bytes.fromhex(f.get("nonce", ""))
            except ValueError:
                nonce = b""
            s = take_nonce(f.get("session", ""), nonce, client) if len(nonce) == 32 else None
            if s is None:
                return self.send_text(409, http_body({"error": "no such request, or its number was already sent"}))
            return self.send_text(200, http_body({"reveal": s.server_nonce.hex()}))
        if len(parts) >= 2 and parts[0] == "session":
            with lock:
                expire()
                s = SESSIONS.get(parts[1])
            if s is None or s.client != client:
                return self.send_text(404)
            if len(parts) == 2 and self.command == "GET":
                deadline = time.time() + min(float(q.get("wait", ["0"])[0] or 0), 25)
                while s.state == "waiting" and time.time() < deadline and not STOP.is_set():
                    time.sleep(0.2)
                return self.send_text(200, http_body({"state": s.state}))
            if len(parts) == 3 and parts[2] == "done" and self.command == "POST":
                f = self.form() or {}
                ok = f.get("ok") == "1" and s.state == "confirmed"
                log(f"INSTALL {s.id[:8]} on {client}: " + (f"verified, {f.get('seconds', '?')} s" if ok else
                                                          f"failed: {f.get('error', '?')}"))
                say("done", "macOS 27 is installed on the MacBook Pro and checked." if ok else
                    f"The install on the MacBook Pro stopped: {f.get('error', 'no reason given')}. Its screen says "
                    "what to do; this Mac keeps serving, so it can try again.")
                if ok:
                    s.state = "done"
                    if A.once:
                        log("--once: one verified install, stopping")
                        STOP.set()
                return self.send_text(200, http_body({"state": s.state}))
            if len(parts) == 3 and BUNDLE_FILE.match(parts[2]) and self.command in ("GET", "HEAD"):
                if s.state not in ("confirmed", "done"):
                    return self.send_text(403, http_body({"error": "not confirmed on the server"}))
                p = os.path.join(s.folder, parts[2])
                if not os.path.isfile(p):
                    return self.send_text(404)
                return self.send_range(p, f"{s.image}/{parts[2]}", s)
        return self.send_text(404)

    # -- boot files --
    def boot_file(self, path):
        if HTTP_ROOT is None:
            return self.send_text(404)
        if not allowed_client(self.client_address[0], f"HTTP {self.command} {path}"):
            return self.send_text(403)
        rel = urllib.parse.unquote(path).lstrip("/")
        p = os.path.normpath(os.path.join(HTTP_ROOT, rel))
        inside = p.startswith(HTTP_ROOT + os.sep)
        here = self.connection.getsockname()[0]
        if inside and rel.endswith(".ipxe"):  # scripts: @SERVER@ -> the address this request came in on, :port
            if os.path.isfile(p):
                with open(p, "rb") as f:
                    data = f.read()
            else:
                gen = boot_script(rel)
                data = gen.encode() if gen else None
            if data is None:
                log(f"HTTP {self.client_address[0]} {self.command} {path}: 404")
                return self.send_text(404)
            data = data.replace(b"@SERVER@", f"{here}:{A.http_port}".encode())
            log(f"HTTP {self.client_address[0]} {self.command} {rel} (script, server {here})")
            return self.send_text(200, data)
        if not inside or not os.path.isfile(p):
            log(f"HTTP {self.client_address[0]} {self.command} {path}: 404")
            return self.send_text(404)
        self.send_range(p, os.path.relpath(p, HTTP_ROOT))

    def send_range(self, p, rel, session=None):
        size = os.path.getsize(p)
        start, end, status = 0, size - 1, 200
        m = re.match(r"bytes=(\d*)-(\d*)$", self.headers.get("Range", ""))
        if m and (m.group(1) or m.group(2)):
            if m.group(1):
                start = int(m.group(1))
                end = int(m.group(2)) if m.group(2) else size - 1
            else:
                start = max(0, size - int(m.group(2)))
            end = min(end, size - 1)
            status = 206
            if start > end:
                self.send_response(416)
                self.send_header("Content-Range", f"bytes */{size}")
                self.send_header("Content-Length", "0")
                self.end_headers()
                return
        self.send_response(status)
        self.send_header("Content-Length", str(end - start + 1))
        self.send_header("Accept-Ranges", "bytes")
        if status == 206:
            self.send_header("Content-Range", f"bytes {start}-{end}/{size}")
        self.end_headers()
        if status == 200 or A.verbose:
            log(f"HTTP {self.client_address[0]} {self.command} {rel} {status} {start}-{end}/{size}")
        if self.command == "HEAD":
            return
        n = end - start + 1
        self.wfile.flush()
        with open(p, "rb") as f:
            sent = 0
            while sent < n:                   # sendfile: the kernel copies, so this end stays light
                k = self.connection.sendfile(f, start + sent, min(n - sent, 64 << 20))
                if not k:
                    break
                sent += k
        with lock:
            st = stats.setdefault(rel, [0, 0, time.time()])
            st[0] += 1
            st[1] += sent
            if session is not None:
                session.sent += sent


def progress():
    """--plain: how far the Recovery's download and the image's transfer are, from what this server sent."""
    with lock:
        snap = {k: list(v) for k, v in stats.items()}
        sessions = [s for s in SESSIONS.values() if s.state in ("confirmed", "done") and s.sent]
    for k, (n, b, t0) in snap.items():
        if k.endswith("/netrec.img") and HTTP_ROOT:
            try:
                size = os.path.getsize(os.path.join(HTTP_ROOT, k))
            except OSError:
                continue
            pct = min(100, b * 100 // max(size, 1)) // 10 * 10
            say("recovery", f"Sending the installer to the MacBook Pro: {pct} %")
    for s in sessions:
        total = sum(os.path.getsize(os.path.join(s.folder, f)) for f in os.listdir(s.folder)
                    if BUNDLE_FILE.match(f)) or 1
        pct = min(100, s.sent * 100 // total) // 5 * 5
        say("image", f"Sending macOS 27 to the MacBook Pro: {pct} % ({s.sent / 1e9:.1f} of {total / 1e9:.1f} GB)"
            + ("; it now checks what it wrote" if pct >= 100 else ""))


def stats_loop():
    last = {}
    while not STOP.is_set():
        time.sleep(5)
        if A.plain:
            _logged(progress)
        with lock:
            snap = {k: list(v) for k, v in stats.items()}
        for k, (n, b, t0) in snap.items():
            if last.get(k) != b:
                log(f"HTTP {k}: {n} requests, {b / 1e6:.0f} MB so far, {b / 1e6 / max(time.time() - t0, 0.1):.0f} MB/s avg")
                last[k] = b


# ---- the target's search ----
def find_loop(sock):
    """FIND MODEL NONCE from a target -> HERE NONCE URL NAME, from the address the target's packets reach us on."""
    host = socket.gethostname().split(".")[0]
    while not STOP.is_set():
        try:
            d, src = sock.recvfrom(512)
        except OSError:
            return
        f = d.decode("ascii", "replace").split()
        if len(f) < 3 or f[0] != FIND or not re.fullmatch(r"[0-9a-f]{16,64}", f[2]):
            continue
        model = f[1]
        if FILES is None and not any(not kv.get("model") or kv["model"] == model for _, kv, _ in bundles().values()):
            if A.verbose:
                log(f"FIND from {src[0]} ({model}): no image for it, not answered")
            continue
        with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as probe:   # our address on the target's route
            try:
                probe.connect(src)
                here = probe.getsockname()[0]
            except OSError:
                continue
        if A.bind not in ("0.0.0.0", here):
            here = A.bind
        msg = f"{HERE} {f[2]} http://{here}:{A.http_port}/ {host}"
        try:
            sock.sendto(msg.encode(), src)
        except OSError as e:
            log(f"FIND from {src[0]}: reply failed: {e!r}")
            continue
        log(f"FIND from {src[0]} ({model}): answered http://{here}:{A.http_port}/")
        say("found", "The MacBook Pro's installer found this Mac.")


def _logged(fn):
    try:
        fn()
    except Exception as e:
        log(f"thread failed: {e!r}")


def serve(stdin=None):
    """Start every service the arguments ask for; return the HTTP server (tests stop it with STOP.set())."""
    boot = SRV is not None
    if boot:
        os.makedirs(TFTP_ROOT, exist_ok=True)
        os.makedirs(HTTP_ROOT, exist_ok=True)
        if not os.path.isfile(os.path.join(TFTP_ROOT, A.booter)):
            raise SystemExit(f"netboot-server: missing {TFTP_ROOT}/{A.booter} (the iPXE booter: ipxe/build-ipxe.sh)")
        for port in SHARED_PORTS:
            SOCK[port] = udp(port)
        for port, fn in ((4011, lambda s: dhcp_loop(s, True)), (69, tftp_loop), (514, syslog_loop)):
            threading.Thread(target=lambda f=fn, s=SOCK[port]: _logged(lambda: f(s)), daemon=True).start()
    if IMAGES is not None:
        if not os.path.isdir(IMAGES):
            raise SystemExit(f"netboot-server: {IMAGES} is not a folder")
        fs = udp(A.find_port, A.bind, offset=False)
        SOCK["find"] = fs
        threading.Thread(target=lambda: _logged(lambda: find_loop(fs)), daemon=True).start()
        threading.Thread(target=lambda: _logged(lambda: operator_loop(stdin or sys.stdin)), daemon=True).start()
    httpd = ThreadingHTTPServer((A.bind, A.http_port), H)
    httpd.daemon_threads = True
    threading.Thread(target=httpd.serve_forever, daemon=True).start()
    threading.Thread(target=stats_loop, daemon=True).start()
    return httpd


def main(argv=None):
    configure(sys.argv[1:] if argv is None else argv)
    if SRV is None and IMAGES is None:
        raise SystemExit("netboot-server: nothing to serve: give --srv (boot) and/or --images (bundles)")
    if FILES is not None and not os.path.isdir(FILES):
        raise SystemExit(f"netboot-server: {FILES} is not a folder")
    for sig in (signal.SIGINT, signal.SIGTERM):
        signal.signal(sig, lambda *_: STOP.set())
    httpd = serve()
    log(f"netboot-server: http :{httpd.server_address[1]}"
        + (f", booter {A.booter}, Recovery for {sorted(models()) or 'no model'}, interfaces "
           f"{'/'.join(A.iface) if A.iface else 'all wired'}" if SRV else ", no boot service (no --srv)")
        + (f", images {sorted(bundles()) or 'none'} (search on UDP {A.find_port})" if IMAGES else ""))
    if SRV and A.lan:
        log("--lan: this server holds 0.0.0.0:67 while it runs, so VMs on this Mac that use NAT get no DHCP lease; "
            "on the LAN it never gives addresses (the router does)")
    elif SRV:
        log("direct cable only: a wired port with link and no router is served after "
            f"{A.direct_after} s; add --lan to also serve a network with a router")
    log("serving until Ctrl-C" + (f" or {A.max_minutes} min" if A.max_minutes else "")
        + (" or one verified install (--once)" if A.once else ""))
    t_end = time.time() + A.max_minutes * 60 if A.max_minutes > 0 else float("inf")
    while time.time() < t_end and not STOP.is_set():
        if SRV:
            _logged(refresh_nets)
        STOP.wait(2)
    STOP.set()
    for n in NETS.values():                    # leave no alias behind
        if n.mode == "direct":
            run("ifconfig", n.name, "-alias", n.ip)
    log("stopping")
    httpd.shutdown()
    os._exit(0)


if __name__ == "__main__":
    main()
