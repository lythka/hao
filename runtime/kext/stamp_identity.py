#!/usr/bin/env python3
"""stamp_identity.py [--print] KC [HaoExec.kext]: bind HaoExec to one kernel.

Reads the kernel identity HaoExec needs from a BootKernelExtensions.kc (the
com.apple.kernel fileset entry: LC_UUID, its LC_SYMTAB, the activator table
contents, the addresses of the kernel functions the kext calls, the exec fd's private callees and
structure offsets from exec_shell_imgact's code) and writes it
into the kext's __DATA,__hao_identity section. The kext re-verifies all of it
at load and stays inactive on any mismatch, so a kext stamped for another
kernel does nothing: it reads the kernel header only after every stamped
function gives the same slide. The activator table must be exactly
[mach, fat, shell, NULL], the layout the kext hard-codes (orig_shell =
table[2]); anything else is refused here. Pure Python: runs in the image builder
right after the collection it describes is built. --print shows the values.
Load commands are walked by hao_fat.load_commands (tools/hao_fat.py, which
ships next to this file in a payload); a malformed collection or kext is
refused with a message, not a traceback.
"""
import os
import struct
import sys

_here = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, _here if os.path.isfile(os.path.join(_here, "hao_fat.py")) else os.path.join(_here, "..", "tools"))
import hao_fat  # noqa: E402

MAGIC, VERSION = 0x494F4148, 3          # "HAOI"
# magic, version, uuid, header, printf, table, act[3], slide checks[3], then the exec fd (all zero when the
# kernel's own setuid-script descriptor code is not found): falloc_withinit, procfdtbl_releasefd, fp_drop,
# vnops, VNOP_OPEN, VNOP_CLOSE (exported, in no KPI symbol set a kext can link), and the offsets of image_params ip_vfs_context and ip_scriptvp, fileproc fp_glob, fileglob fg_flag,
# fg_ops and fg_data, proc p_fd.fd_lock, and image_params ip_vp.
LAYOUT = "<II16sQQQQQQQQQQQQQQQIIIIIIII"
SLIDE_CHECKS = ("_IOSleep", "_ml_set_interrupts_enabled", "_sysctl_register_oid")
# Exported functions the exec fd template's calls must reach (exec_fd below).
FD_EXPORTS = ("_vfs_context_proc", "_falloc_withinit", "_vnode_ref_ext", "_vnops", "_lck_mtx_lock", "_lck_mtx_unlock")
FD_CALLS = ("_VNOP_OPEN", "_VNOP_CLOSE")   # called by HaoExec through the stamp
WANT = {"_printf", "_image_activation_callbacks", *SLIDE_CHECKS}
WANT_OPTIONAL = set(FD_EXPORTS) | set(FD_CALLS)
LC_SEGMENT_64, LC_SYMTAB, LC_UUID, LC_FILESET_ENTRY = 0x19, 0x2, 0x1B, 0x80000035


def commands(buf, hoff):
    """(cmd, offset, cmdsize) of the Mach-O at HOFF: bounded, ValueError if malformed."""
    return hao_fat.load_commands(buf, "Mach-O at %#x" % hoff, hoff)


def kernel_identity(kc):
    entry = None
    for cmd, off, size in commands(kc, 0):
        if cmd == LC_FILESET_ENTRY and size >= 32:
            vm, fo, stroff = struct.unpack_from("<QQI", kc, off + 8)
            if kc[off + stroff:off + size].split(b"\0")[0] == b"com.apple.kernel":
                entry = (vm, fo)
    if not entry:
        raise SystemExit("com.apple.kernel not found in the kernel collection")
    header_vm, hoff = entry
    segs, uuid, syms = [], None, {}
    for cmd, off, size in commands(kc, hoff):
        if cmd == LC_SEGMENT_64 and size >= 72:
            vm, vs, fo, fs = struct.unpack_from("<QQQQ", kc, off + 24)
            segs.append((vm, vs, fo, fs))
        elif cmd == LC_UUID and size >= 24:
            uuid = kc[off + 8:off + 24]
        elif cmd == LC_SYMTAB and size >= 24:
            symoff, nsyms, stroff, _ = struct.unpack_from("<IIII", kc, off + 8)
            for k in range(nsyms):
                strx, ntype, _, _, value = struct.unpack_from("<IBBHQ", kc, symoff + 16 * k)
                if ntype & 0x0E == 0x0E:
                    end = kc.index(b"\0", stroff + strx)
                    name = kc[stroff + strx:end]
                    if name.decode(errors="replace") in WANT | WANT_OPTIONAL:
                        syms[name.decode()] = value
    if uuid is None or not WANT <= set(syms):
        raise SystemExit(f"kernel entry lacks LC_UUID or symbols (found {sorted(syms)})")

    def read(va, n):
        for vm, vs, fo, fs in segs:
            if vm <= va < vm + min(vs, fs):
                return kc[fo + va - vm:fo + va - vm + n]
        raise SystemExit(f"address {va:#x} not file-backed in the kernel entry")

    table = syms["_image_activation_callbacks"]
    words = struct.unpack("<4Q", read(table, 32))
    acts = words[:3]
    if 0 in acts or words[3] != 0:
        raise SystemExit("activator table is not [mach, fat, shell, NULL] "
                         f"({' '.join(hex(w) for w in words)}); HaoExec hard-codes that layout")
    checks = tuple(syms[s] for s in SLIDE_CHECKS)
    return uuid, header_vm, syms["_printf"], table, acts, checks, exec_fd(read, segs, syms, acts[2])


# The exec fd: HaoExec gives a routed process a read-only descriptor of the program the kernel ran, as XNU
# gives Rosetta the main binary's (kern_exec.c, CONFIG_ROSETTA), so that hao can load a program a sandbox lets
# the process run but not read. The steps are those of exec_shell_imgact's own setuid-script descriptor, in
# this kernel's code: falloc_withinit, then the fileglob's flag, ops and data, then under the fd lock
# procfdtbl_releasefd and fp_drop. The last two are not exported, and neither are the structures, so their
# addresses and the offsets come from that block of exec_shell_imgact, matched byte for byte below. A call
# that lands on an exported symbol must land on the one named; the private callees must begin with a frame
# prologue inside the kernel's text. Anything else, and the fd stays off (zeros): routing is unchanged.
FD_TEMPLATE = (
    "49 8b bc 24 {ctx:i32}",                  # mov rdi, [imgp + ip_vfs_context]
    "e8 {_vfs_context_proc:r32}", "48 89 c3",
    "49 8b 94 24 {ctx2:i32}", "48 8b 72 08",  # ctx again; its ucred
    "48 c7 04 24 00 00 00 00", "48 8d 4d *", "4c 8d 45 *", "48 89 c7 45 31 c9",
    "e8 {_falloc_withinit:r32}", "85 c0 0f 85 * * * *",
    "49 8b 7c 24 {ip_vp:i8}", "31 f6 31 d2", "e8 {_vnode_ref_ext:r32}",
    "85 c0 74 *", "8b 75 * 48 8b 55 * 48 89 df", "e8 {fp_free:r32}", "b8 02 00 00 00 e9 * * * *",
    "4c 8b 75 *", "49 8b 46 {fp_glob:i8}",    # fp->fp_glob
    "c7 40 {fg_flag:i8} 01 00 00 00",         # fg_flag = FREAD
    "48 8d 0d {_vnops:r32}", "48 89 48 {fg_ops:i8}",
    "4d 89 e5", "49 8b 4c 24 {ip_vp2:i8}", "48 89 48 {fg_data:i8}",
    "49 89 df", "49 81 c7 {fd_lock:i32}", "4c 89 ff", "e8 {_lck_mtx_lock:r32}",
    "44 8b 65 *", "48 89 df 44 89 e6 31 d2", "e8 {procfdtbl_releasefd:r32}",
    "48 89 df 44 89 e6 4c 89 f2 b9 01 00 00 00", "e8 {fp_drop:r32}",
    "4c 89 ff", "e8 {_lck_mtx_unlock:r32}",
)
FD_ZERO = (0,) * 14


def _template():
    """[(kind, name)]: kind 'b' with a byte value, '*' any byte, 'i8' / 'i32' / 'r32' a capture."""
    out = []
    for part in FD_TEMPLATE:
        for tok in part.split():
            if tok == "*":
                out.append(("*", None))
            elif tok.startswith("{"):
                name, kind = tok[1:-1].split(":")
                out.append((kind, name))
            else:
                out.append(("b", int(tok, 16)))
    return out


def _match(code, at, base, tmpl):
    got, i = {}, at
    for kind, val in tmpl:
        if kind == "b":
            if i >= len(code) or code[i] != val:
                return None
            i += 1
        elif kind == "*":
            i += 1
        elif kind == "i8":
            got[val] = code[i]
            i += 1
        elif kind == "i32":
            got[val] = struct.unpack_from("<I", code, i)[0]
            i += 4
        else:   # r32: relative to the end of the displacement, the end of these instructions
            got[val] = (base + i + 4 + struct.unpack_from("<i", code, i)[0]) & (2**64 - 1)
            i += 4
        if i > len(code):
            return None
    return got


def exec_fd(read, segs, syms, shell):
    """The exec fd values for LAYOUT, or FD_ZERO with the reason printed."""
    if not set(FD_EXPORTS) | set(FD_CALLS) <= set(syms):
        print("stamp_identity: exec fd off: kernel lacks %s" % sorted(set(FD_EXPORTS) | set(FD_CALLS) - set(syms)))
        return FD_ZERO
    span = 0x800
    try:
        code = read(shell, span)
    except SystemExit:
        return FD_ZERO
    tmpl = _template()
    hits = [m for m in (_match(code, k, shell, tmpl) for k in range(len(code))) if m]
    if len(hits) != 1:
        print("stamp_identity: exec fd off: %d matches of the setuid-script descriptor code in exec_shell_imgact"
              % len(hits))
        return FD_ZERO
    m = hits[0]

    def text(va):
        for vm, vs, fo, fs in segs:
            if vm <= va < vm + min(vs, fs):
                return True
        return False
    for name in FD_EXPORTS:
        if m[name] != syms[name]:
            print("stamp_identity: exec fd off: %s is not the call the template names" % name)
            return FD_ZERO
    for name in ("fp_free", "procfdtbl_releasefd", "fp_drop"):
        if not text(m[name]) or read(m[name], 4) != b"\x55\x48\x89\xe5":
            print("stamp_identity: exec fd off: %s at %#x is no function entry" % (name, m[name]))
            return FD_ZERO
    if m["ctx"] != m["ctx2"] or m["ip_vp"] != m["ip_vp2"]:
        print("stamp_identity: exec fd off: the template's two reads of one field differ")
        return FD_ZERO
    # ip_scriptvp: image_params' next pointers after ip_vfs_context are ip_ndp, ip_new_thread, ip_execlabelp,
    # ip_scriptlabelp, then ip_scriptvp (bsd/sys/imgact.h). HaoExec uses it only where it holds the very
    # vnode HaoExec recorded when it routed that exec, so a different layout gives no descriptor.
    for name in FD_CALLS:
        if not text(syms[name]) or read(syms[name], 4) != b"\x55\x48\x89\xe5":
            print("stamp_identity: exec fd off: %s at %#x is no function entry" % (name, syms[name]))
            return FD_ZERO
    return (m["_falloc_withinit"], m["procfdtbl_releasefd"], m["fp_drop"], m["_vnops"],
            syms["_VNOP_OPEN"], syms["_VNOP_CLOSE"], m["ctx"], m["ctx"] + 5 * 8, m["fp_glob"], m["fg_flag"], m["fg_ops"], m["fg_data"], m["fd_lock"],
            m["ip_vp"])


def stamp(kext_binary, values):
    data = bytearray(open(kext_binary, "rb").read())
    sect = None
    for cmd, off, size in commands(data, 0):
        if cmd == LC_SEGMENT_64 and size >= 72:
            nsect = min(struct.unpack_from("<I", data, off + 64)[0], (size - 72) // 80)
            for k in range(nsect):
                so = off + 72 + 80 * k
                if data[so:so + 16].split(b"\0")[0] == b"__hao_identity":
                    size_, fo = struct.unpack_from("<QI", data, so + 40)[0], struct.unpack_from("<I", data, so + 48)[0]
                    sect = (fo, size_)
    if not sect or sect[1] < struct.calcsize(LAYOUT):
        raise SystemExit("kext has no __hao_identity section")
    magic, version = struct.unpack_from("<II", data, sect[0])
    if (magic, version) != (MAGIC, VERSION):
        raise SystemExit(f"unexpected identity block {magic:#x}/{version}")
    uuid, header, printf, table, acts, checks, fd = values
    struct.pack_into(LAYOUT, data, sect[0], MAGIC, VERSION, uuid, header, printf, table, *acts, *checks, *fd)
    open(kext_binary, "wb").write(data)


def main():
    args = sys.argv[1:]
    show = "--print" in args
    args = [a for a in args if a != "--print"]
    values = kernel_identity(open(args[0], "rb").read())
    uuid, header, printf, table, acts, checks, fd = values
    if show or len(args) == 1:
        print(f"uuid {uuid.hex()} header {header:#x} printf {printf:#x} table {table:#x} "
              f"activators {' '.join(hex(a) for a in acts)} slide checks {' '.join(hex(c) for c in checks)} "
              f"exec fd {' '.join(hex(v) for v in fd) if any(fd) else 'off'}")
    if len(args) > 1:
        stamp(args[1].rstrip("/") + "/Contents/MacOS/HaoExec", values)
        print(f"stamped {args[1]} for kernel {uuid.hex()}")


if __name__ == "__main__":
    try:
        main()
    except (ValueError, struct.error) as e:
        sys.exit("stamp_identity: malformed input: %s" % e)
