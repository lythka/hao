"""make.py REPO OUT: the synthetic cases of patches/hao-opencore/tests/test_kc_bind.py, each written as a folder with its
inputs and with what src/kc_bind.py answered (case.json, out/, record.json), for the Go binding to be run on."""
import importlib.util, json, shutil, sys
from pathlib import Path
repo, out = Path(sys.argv[1]).resolve(), Path(sys.argv[2]).resolve()
spec = importlib.util.spec_from_file_location('t', repo/'patches/hao-opencore/tests/test_kc_bind.py')
t = importlib.util.module_from_spec(spec); sys.modules['t'] = t; spec.loader.exec_module(t)
fixture, kcbind, FOUNDATION, BINARY, KEXT, sha = t.fixture, t.kcbind, t.FOUNDATION, t.BINARY, t.KEXT, t.sha

class S(t.Synthetic):
    def runTest(self): pass

def pin_inside(stage):
    """The fixture's recipe names its two pinned files by whole paths in a temporary folder. A real recipe names them
    inside the stage: copy them there and say so in the recipe and in stage.json, before Python is asked."""
    recipe = stage/'src/kernel/kc-binder/recipes/fixture.json'
    binder, record = json.loads(recipe.read_text()), json.loads((stage/'stage.json').read_text())
    for key in ('kc_recipe', 'pv_blob'):
        source = Path(binder[key]['path'])
        if source.is_absolute():
            relative = 'fixture/'+source.name
            (stage/'fixture').mkdir(exist_ok=True)
            shutil.copyfile(source, stage/relative)
            binder[key]['path'] = relative
            record['files'][relative] = sha((stage/relative).read_bytes())
    recipe.write_text(json.dumps(binder))
    record['files']['src/kernel/kc-binder/recipes/fixture.json'] = sha(recipe.read_bytes())
    (stage/'stage.json').write_text(json.dumps(record))


def case(name, build):
    s = S(); s.setUp()
    try:
        stage, kc, row, profile, header, bound, expect = build(s)
        pin_inside(stage)
        result, o, record = s.run_kc_bind(stage, kc, row, profile, header, bound)
        d = out/name; d.mkdir(parents=True)
        shutil.copytree(stage, d/'stage'); shutil.copyfile(kc, d/'kc'); shutil.copytree(row, d/'row')
        shutil.copyfile(profile, d/'profile.json'); shutil.copyfile(header, d/'header.hpp')
        if bound: shutil.copytree(bound, d/'bound')
        if o.exists(): shutil.copytree(o, d/'out')
        if record.exists(): shutil.copyfile(record, d/'record.json')
        (d/'case.json').write_text(json.dumps(dict(returncode=result.returncode, stderr=result.stderr, expect=expect), indent=1))
        print(name, result.returncode, result.stderr.strip()[:150])
    finally:
        s.doCleanups()

def moved(s, moves=t.Synthetic_MOVES):
    kc = s.temp/'moved.kc'; kc.write_bytes(bytes(fixture.Fixture(moves=moves).data)); return kc

def equal(s): return s.staged, s.kc, s.row, s.profile, s.header, s.row_bound(s.row, s.kc), ''
def differs(s):
    import plistlib
    bound = s.row_bound(s.row, s.kc)
    config = plistlib.loads((bound/'EFI/OC/config.plist').read_bytes())
    r = config['Kernel']['Patch'][1]['Replace']; config['Kernel']['Patch'][1]['Replace'] = r[:-1]+bytes([r[-1] ^ 1])
    (bound/'EFI/OC/config.plist').write_bytes(plistlib.dumps(config))
    return s.staged, s.kc, s.row, s.profile, s.header, bound, 'config.plist differs from the recorded repairs'
def header(s):
    other = s.temp/'other.hpp'; other.write_text(s.header.read_text()+'// changed\n')
    return s.staged, s.kc, s.row, s.profile, other, s.row_bound(s.row, s.kc), 'not the one the binding profile'
def kext(s):
    bound = s.row_bound(s.row, s.kc)
    (s.row/KEXT/'Contents/MacOS/IntelCommpage').write_bytes(b'other')
    return s.staged, s.kc, s.row, s.profile, s.header, bound, 'IntelCommpage.kext in the row differs'
def staged(s):
    p = s.staged/'src/kernel/kc-binder/src/kcbind.py'; p.write_text(p.read_text()+'\n# changed\n')
    return s.staged, s.kc, s.row, s.profile, s.header, s.row_bound(s.row, s.kc), 'staged kc-binder file src/kernel/kc-binder/src/kcbind.py differs'
def site(s):
    fix = fixture.Fixture(); fix.data[fixture.SEGMENTS['__TEXT'][2]+fixture.CODE['site']+0x21] = 0xb9
    kc = s.temp/'changed.kc'; kc.write_bytes(bytes(fix.data))
    return s.staged, kc, s.row, s.profile, s.header, s.row_bound(s.row, kc), 'site: bytes'
def only(s): return s.staged, moved(s, {'__KLDDATA': 0x72000}), s.row, s.profile, s.header, None, ''
def table(s): return s.staged, moved(s), s.row, s.profile, s.header, None, ''
def legacy(s):
    _, _, row, profile, header = s.recorded(fixture.Fixture(), 'legacy', table_kext=False)
    return s.staged, moved(s), row, profile, header, None, 'IntelCommpage.kext was compiled for another collection layout'
def legacy_fits(s):
    _, _, row, profile, header = s.recorded(fixture.Fixture(), 'legacy', table_kext=False)
    return s.staged, moved(s, {'__KLDDATA': 0x72000}), row, profile, header, None, ''
def code(s):
    _, _, row, profile, header = s.recorded(fixture.Fixture(), 'code', edit=lambda x: x.replace('iosurface_prefix[] = {85,', 'iosurface_prefix[] = {86,'))
    return s.staged, moved(s), row, profile, header, None, 'compiled for another collection kernel code'
def uuid(s):
    _, _, row, profile, header = s.recorded(fixture.Fixture(), 'uuid', kernel_uuid=bytes(range(0x30, 0x40)))
    return s.staged, moved(s), row, profile, header, None, 'IntelCommpage.kext table: IntelCommpage was compiled for kernel 303132'
def other_table(s):
    recipe = kcbind.Recipe(s.staged/'src/kernel/kc-binder/recipes/fixture.json', t.TOP)
    other = kcbind.Collection(moved(s).read_bytes())
    (s.row/BINARY).write_bytes(fixture.kext_binary(kcbind.table_bytes(recipe, kcbind.commpage_table(recipe, other), FOUNDATION), code=b'a'))
    profile = json.loads(s.profile.read_text()); profile['payload_files'][BINARY] = sha((s.row/BINARY).read_bytes())
    s.profile.write_text(json.dumps(profile))
    return s.staged, s.kc, s.row, s.profile, s.header, s.row_bound(s.row, s.kc), 'this BootKC gives another table than the kext holds'
def other_kernel(s, bound=True):
    kc = s.temp/'other.kc'; kc.write_bytes(bytes(fixture.Fixture(kernel_uuid=bytes(range(0x30, 0x40))).data))
    return s.staged, kc, s.row, s.profile, s.header, s.row_bound(s.row, kc) if bound else None, '' if bound else 'did not bind to this BootKC either'

shutil.rmtree(out, ignore_errors=True); out.mkdir(parents=True)
for name, build in [('binder', equal), ('bound-differs', differs), ('header-not-pinned', header), ('kext-changed', kext),
                    ('stage-changed', staged), ('site-changed', site), ('binder-only', only), ('binder-only-table', table),
                    ('legacy-other-layout', legacy), ('legacy-fits', legacy_fits), ('other-code', code), ('table-other-kernel', uuid),
                    ('table-not-this-collection', other_table), ('row', other_kernel), ('no-recipe-no-row', lambda s: other_kernel(s, False))]:
    case(name, build)
