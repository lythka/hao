"""src/build metalold: Apple's macOS 13.2.1 (22D68) x86_64 Metal cut out of that IPSW's x86_64 dyld cache with this
folder's cache_dylib.py, install name MetalOld.dylib and no other change, signed ad hoc (row metalold_22d68, recipe
metal-metalold, which declares its one code edit).

OUT/MetalOld.dylib; OUT/report.json, cache_dylib's report with the cache named by its role ("cache"); OUT/check.json,
check.py's verification (no errors, or the build stops); OUT/cache.json, the sha256 of every cache file read.
"""
import hashlib
import json
from pathlib import Path
import subprocess
import sys

HERE = Path(__file__).resolve().parent
METAL = '/System/Library/Frameworks/Metal.framework/Versions/A'


def sha(path):
    h = hashlib.sha256()
    with open(path, 'rb') as f:
        for block in iter(lambda: f.read(8 << 20), b''):
            h.update(block)
    return h.hexdigest()


def build(out, ventura_cache):
    """VENTURA_CACHE: the folder holding 22D68's dyld_shared_cache_x86_64 family (ipsw download ipsw --device
    MacBookAir10,1 --build 22D68 --dyld --dyld-arch x86_64)."""
    out, cache = Path(out), Path(ventura_cache)
    dylib, report = out / 'MetalOld.dylib', out / 'report.json'
    subprocess.run([sys.executable, '-I', str(HERE / 'cache_dylib.py'), 'extract', str(cache), 'x86_64',
                    METAL + '/Metal', str(dylib), '--install-name', METAL + '/MetalOld.dylib', '--report', str(report)],
                   check=True, stdout=subprocess.DEVNULL)
    subprocess.run(['codesign', '-f', '-s', '-', str(dylib)], check=True, capture_output=True)
    record = json.loads(report.read_text())
    record['cache']['directory'] = 'cache'
    report.write_text(json.dumps(record, indent=2) + '\n')
    checked = subprocess.run([sys.executable, '-I', str(HERE / 'check.py'), str(dylib), str(report)],
                             capture_output=True, text=True)
    (out / 'check.json').write_text(checked.stdout)
    if checked.returncode:
        raise SystemExit('check.py: the MetalOld cut has errors (OUT/check.json)')
    family = sorted(p for p in cache.glob('dyld_shared_cache_x86_64*') if p.is_file())
    (out / 'cache.json').write_text(json.dumps({p.name: sha(p) for p in family}, indent=1) + '\n')
