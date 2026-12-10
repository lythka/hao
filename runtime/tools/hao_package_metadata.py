"""Darwin restrictions shared by local package staging tools."""
import stat
import subprocess
import hashlib


def sha256_stream(stream):
    """Hash an open file on the Python shipped with the developer tools."""
    digest = hashlib.sha256()
    for chunk in iter(lambda: stream.read(1024 * 1024), b""):
        digest.update(chunk)
    return digest.digest()


def check_file_flags(st):
    # Darwin sys/stat.h values; Python 3.9 does not expose these two names.
    restricted = getattr(stat, "SF_RESTRICTED", 0x00080000)
    datavault = getattr(stat, "UF_DATAVAULT", 0x00000080)
    protected = (restricted | stat.SF_IMMUTABLE | stat.SF_APPEND | stat.SF_NOUNLINK |
                 stat.UF_IMMUTABLE | stat.UF_APPEND | stat.UF_NOUNLINK | datavault)
    if st.st_flags & protected:
        raise ValueError("protected Darwin file flags require the original filesystem context")


def check_quarantine(source):
    for node in (source, *source.parents):
        if "com.apple.quarantine" in subprocess.check_output(["/usr/bin/xattr", str(node)], text=True).splitlines():
            raise ValueError("quarantine assessment required")
