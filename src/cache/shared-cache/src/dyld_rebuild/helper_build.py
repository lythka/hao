"""Developer-only producers for fixed target probes; consumers use pinned rows."""
from pathlib import Path
import subprocess

ROOT = Path(__file__).resolve().parents[2]
SOURCES = {
    'objc-probe': ('objc-runtime-probe.m', ['-fobjc-arc', '-framework', 'Foundation']),
    'bind-runtime-probes': ('bind-runtime-probes.c', []),
    'swift-conformance-probe': ('swift-conformance-probe.c', []),
}


def compile_probe(name, destination):
    from .compilers import c
    source, extra = SOURCES[name]
    destination = Path(destination)
    destination.parent.mkdir(parents=True, exist_ok=True)
    if '-dynamiclib' in extra:
        extra = [*extra, '-Wl,-install_name,@rpath/' + name]
    arches = ['-arch', 'x86_64']
    subprocess.run([*c(), *arches, '-mmacosx-version-min=15.0',
                    '-O2', '-g0', '-Wall', '-Wextra', '-Werror', '-Wl,-reproducible',
                    '-ffile-prefix-map=' + str(ROOT) + '=/source', *extra,
                    str(ROOT / 'tools' / source), '-o', str(destination)], check=True)
    subprocess.run(['codesign', '--force', '--sign', '-', '--timestamp=none',
                    '--identifier', 'org.hao.' + name, str(destination)], check=True)
    subprocess.run(['codesign', '--verify', '--strict', str(destination)], check=True)
    return destination


def probe(name, destination):
    from .artifacts import helper
    result = helper(name, destination)
    return result if result is not None else compile_probe(name, destination)
