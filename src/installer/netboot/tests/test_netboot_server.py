"""netboot-server.py's boot side without root: UDP ports + 40000, interfaces stubbed, loopback and this Mac's address.

    python3.14 -I -B -m unittest discover -s src/installer/netboot/tests
"""
import importlib.util
import os
import re
import socket
import struct
import subprocess
import tempfile
import threading
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
OFS = 40000


def load(*args, srv=True):
    """A fresh copy of the module, configured with ARGS (and a new SRV folder unless srv=False)."""
    spec = importlib.util.spec_from_file_location("netboot_server", os.path.join(HERE, "netboot-server.py"))
    mod = importlib.util.module_from_spec(spec)
    with mock.patch.dict(os.environ, {"NETBOOT_PORT_OFFSET": str(OFS)}):
        spec.loader.exec_module(mod)
    mod.configure((["--srv", tempfile.mkdtemp()] if srv else []) + list(args))
    mod.log = lambda *m: None
    return mod


def launchd_listener(port):
    """bootps.plist's Listeners socket as launchd makes it (SO_REUSEADDR, 0.0.0.0), the bind that fails with 48"""
    s = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
    s.setsockopt(socket.SOL_SOCKET, socket.SO_REUSEADDR, 1)
    s.bind(("0.0.0.0", port))
    return s


class Port67(unittest.TestCase):
    """The UDP 67 sockets leave 0.0.0.0:67 to macOS's bootpd (the DHCP of VMs that use NAT)."""

    @classmethod
    def setUpClass(cls):
        cls.m = load()
        cls.lo = socket.if_nametoindex("lo0")

    def test_bind_address(self):
        self.assertEqual(self.m.dhcp_bind_ip("direct", "192.168.213.1"), "192.168.213.1")
        self.assertEqual(self.m.dhcp_bind_ip("lan", "10.0.0.4"), "0.0.0.0")

    def test_no_shared_67(self):
        self.assertNotIn(67, self.m.SHARED_PORTS)

    def test_lan_is_opt_in(self):
        self.assertFalse(self.m.A.lan)
        self.assertTrue(load("--lan").A.lan)

    def test_direct_socket_leaves_bootpd_room(self):
        # either order: this server first, bootpd's listener at a VM's start, or the other way round
        d = self.m.udp(67, self.m.dhcp_bind_ip("direct", "127.0.0.1"), self.lo)
        b = launchd_listener(67 + OFS)
        d.close()
        b.close()
        b = launchd_listener(67 + OFS)
        d = self.m.udp(67, self.m.dhcp_bind_ip("direct", "127.0.0.1"), self.lo)
        # a unicast to the direct address still reaches this server, not bootpd
        c = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        c.sendto(b"x", ("127.0.0.1", 67 + OFS))
        d.settimeout(1)
        self.assertEqual(d.recv(8), b"x")
        for s in (c, d, b):
            s.close()

    def refresh_leased(self, mod):
        """refresh() of an interface a router gave 127.0.0.1/8 (stubbed ifconfig/ipconfig)"""
        def run(*cmd):
            out = {"ifconfig": "ether 02:00:00:00:00:01\n\tstatus: active\n", "getifaddr": "127.0.0.1\n",
                   "getoption": "255.0.0.0\n"}
            key = cmd[0] if cmd[0] == "ifconfig" else cmd[1]
            return mock.Mock(returncode=0, stdout=out.get(key, ""))
        with mock.patch.object(mod, "run", run):
            n = mod.Net("lo0", True)
            n.refresh()
        return n

    def test_lan_not_served_without_flag(self):
        # the Wi-Fi with a router lease: no mode and no :67 socket, so bootpd's 0.0.0.0:67 stays free
        n = self.refresh_leased(self.m)
        self.assertIsNone(n.mode)
        self.assertIsNone(n.sock67)
        launchd_listener(67 + OFS).close()

    def test_lan_served_with_flag(self):
        m = load("--lan")
        n = self.refresh_leased(m)
        self.assertEqual(n.mode, "lan")
        self.assertEqual(n.sock67.getsockname(), ("0.0.0.0", 67 + OFS))
        n.retire_transport()

    def test_wildcard_socket_blocks_bootpd(self):
        # the cause, kept as a test: a 0.0.0.0:67 socket (interface-bound or not) makes bootpd's bind fail
        d = self.m.udp(67, "0.0.0.0", self.lo)
        with self.assertRaises(OSError) as e:
            launchd_listener(67 + OFS)
        self.assertEqual(e.exception.errno, 48)
        d.close()


def lan_address():
    """A non-loopback IPv4 address of this host, or None"""
    out = subprocess.run(["ifconfig"], capture_output=True, text=True).stdout
    return next((ip for ip in re.findall(r"inet (\d+\.\d+\.\d+\.\d+) ", out) if not ip.startswith("127.")), None)


class TftpSource(unittest.TestCase):
    """With several LAN interfaces a 0.0.0.0 socket's OACK leaves from the routed interface's address, not the one
    the firmware sent its RRQ to, and the firmware ignores it (RRQ tsize repeated, no transfer). The same shape on
    one host: an RRQ to this Mac's LAN address from 127.0.0.1, whose route (lo0) has another source address."""

    @classmethod
    def setUpClass(cls):
        cls.ip = lan_address()
        if cls.ip is None:
            raise unittest.SkipTest("no non-loopback IPv4 address")
        cls.m = load()
        cls.data = bytes(range(256)) * 3        # 768 B: two 512-byte blocks
        os.makedirs(cls.m.TFTP_ROOT, exist_ok=True)
        with open(os.path.join(cls.m.TFTP_ROOT, "snponly.efi"), "wb") as f:
            f.write(cls.data)
        cls.sock = cls.m.udp(69)
        threading.Thread(target=cls.m.tftp_loop, args=(cls.sock,), daemon=True).start()

    @classmethod
    def tearDownClass(cls):
        cls.sock.close()

    def client(self):
        c = socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        c.bind(("127.0.0.1", 0))
        c.settimeout(3)
        self.addCleanup(c.close)
        return c

    def test_cause_routed_source(self):
        # a 0.0.0.0 socket answers from the routed address, not the requested one
        c, s = self.client(), socket.socket(socket.AF_INET, socket.SOCK_DGRAM)
        s.bind(("0.0.0.0", 0))
        s.sendto(b"x", c.getsockname())
        s.close()
        self.assertNotEqual(c.recvfrom(16)[1][0], self.ip)

    def test_oack_and_data_from_requested_address(self):
        c = self.client()
        c.sendto(b"\0\1" + b"\0".join([b"snponly.efi", b"octet", b"tsize", b"0", b"blksize", b"512", b""]),
                 (self.ip, 69 + OFS))
        oack, peer = c.recvfrom(1024)
        self.assertEqual(peer[0], self.ip)
        self.assertEqual(oack[:2], b"\0\6")
        self.assertEqual(oack[2:].split(b"\0"), [b"blksize", b"512", b"tsize", b"768", b""])
        got, ack = b"", 0
        while True:
            c.sendto(struct.pack("!HH", 4, ack), peer)
            d, p = c.recvfrom(1024)
            self.assertEqual(p, peer)               # every block from the same address and transfer ID
            op, ack = struct.unpack("!HH", d[:4])
            self.assertEqual(op, 3)
            got += d[4:]
            if len(d) - 4 < 512:
                c.sendto(struct.pack("!HH", 4, ack), peer)
                break
        self.assertEqual(got, self.data)

    def test_error_from_requested_address(self):
        c = self.client()
        c.sendto(b"\0\1missing.efi\0octet\0", (self.ip, 69 + OFS))
        d, peer = c.recvfrom(1024)
        self.assertEqual((peer[0], d[:4]), (self.ip, b"\0\5\0\1"))

    def test_proxy_ack_socket_shares_4011(self):
        # the ProxyDHCP ACK leaves from (requested address, 4011) beside the server's 0.0.0.0:4011
        shared = self.m.udp(4011)
        try:
            with self.m.reply_socket((self.ip, 0), 4011) as s:
                self.assertEqual(s.getsockname(), (self.ip, 4011 + OFS))
        finally:
            shared.close()

    def test_local_addr(self):
        n = self.m.Net("lo0", True)
        n.ip, n.mask, n.bcast = "127.0.0.1", "255.0.0.0", "127.255.255.255"
        with mock.patch.dict(self.m.NETS, {"lo0": n}, clear=True):
            self.assertEqual(self.m.local_addr("127.0.0.1", 0), ("127.0.0.1", n.idx))
            self.assertEqual(self.m.local_addr(self.ip, n.idx), (self.ip, 0))       # a local address no Net holds
            self.assertEqual(self.m.local_addr("255.255.255.255", n.idx), ("127.0.0.1", n.idx))
            self.assertEqual(self.m.local_addr("127.255.255.255", n.idx), ("127.0.0.1", n.idx))
            self.assertEqual(self.m.local_addr(None, 0), (None, 0))


class DirectWait(unittest.TestCase):
    """A LAN adapter must not be served as a direct cable (alias, DHCP server) in the seconds before its router's
    lease: a wired link without a lease is direct only after --direct-after seconds."""

    def test_wait_then_direct(self):
        m = load()
        calls = []

        def run(*cmd):
            calls.append(cmd)
            if cmd[0] == "ifconfig":
                return mock.Mock(returncode=0, stdout="ether 02:00:00:00:00:02\n\tstatus: active\n")
            return mock.Mock(returncode=1, stdout="")            # ipconfig getpacket: no lease
        with mock.patch.object(m, "run", run):
            n = m.Net("lo0", False)
            n.refresh()
            self.assertIsNone(n.mode)
            self.assertFalse([c for c in calls if "alias" in c])
            n.unleased_since -= m.A.direct_after + 1
            n.refresh()
            self.assertEqual(n.mode, "direct")
            self.assertEqual(n.ip, "192.168.213.1")
            self.assertTrue([c for c in calls if "alias" in c])
            n.retire_transport()


class LanClients(unittest.TestCase):
    """On a LAN, boot files go to anyone unless --allow-mac names who may boot; a direct cable and this Mac always."""

    def net(self, m, mode):
        n = m.Net("lo0", False)
        n.mode, n.ip, n.mask = mode, "10.9.8.1", "255.255.255.0"
        return n

    def test_lan_open_without_allow_list(self):
        m = load("--lan")
        with mock.patch.dict(m.NETS, {"lo0": self.net(m, "lan")}, clear=True):
            self.assertTrue(m.allowed_client("10.9.8.50", "x"))
            self.assertFalse(m.allowed_client("10.1.1.1", "x"))     # not on a served network

    def test_allow_list(self):
        m = load("--lan", "--allow-mac", "2:0:0:A:b:C")
        self.assertEqual(m.A.allow_mac, {"02:00:00:0a:0b:0c"})
        with mock.patch.dict(m.NETS, {"lo0": self.net(m, "lan")}, clear=True), \
                mock.patch.object(m, "client_mac", lambda ip: ("02:00:00:0a:0b:0c" if ip.endswith(".50") else
                                                               "02:00:00:00:00:09", "arp")):
            self.assertTrue(m.allowed_client("10.9.8.50", "x"))
            self.assertFalse(m.allowed_client("10.9.8.51", "x"))

    def test_direct_always(self):
        m = load("--allow-mac", "02:00:00:00:00:01")
        with mock.patch.dict(m.NETS, {"lo0": self.net(m, "direct")}, clear=True):
            self.assertTrue(m.allowed_client("10.9.8.77", "x"))
            self.assertTrue(m.allowed_client("127.0.0.1", "x"))


class BootScripts(unittest.TestCase):
    def test_generated_scripts(self):
        m = load()
        self.assertIn("${smbios/product:uristring}/boot.ipxe", m.boot_script("boot.ipxe"))
        self.assertIsNone(m.boot_script("MacBookPro9,2/boot.ipxe"))          # no netrec.img: no script
        os.makedirs(os.path.join(m.HTTP_ROOT, "MacBookPro9,2"))
        open(os.path.join(m.HTTP_ROOT, "MacBookPro9,2", "netrec.img"), "wb").close()
        s = m.boot_script("MacBookPro9,2/boot.ipxe")
        self.assertIn("sanboot --no-describe http://@SERVER@/MacBookPro9%2C2/netrec.img", s)
        self.assertEqual(m.models(), {"MacBookPro9,2"})

    def test_code(self):
        m = load(srv=False)
        self.assertRegex(m.sas(b"\1" * 32, b"\2" * 32, b"\3" * 32), r"^\d{3} \d{3}$")
        self.assertNotEqual(m.sas(b"\1" * 32, b"\2" * 32, b"\3" * 32), m.sas(b"\4" * 32, b"\2" * 32, b"\3" * 32))


if __name__ == "__main__":
    unittest.main()
