"""repair_binding_cases.py REPO OUT: runs patches/hao-opencore/tests/test_repair_binding.py and writes every call of
src/repair_binding.py's bind as a folder: its inputs (profile.json, artifact/, kc) and what it answered (case.json, and
out/ when it bound), for the Go binding to be run on."""
import importlib.util, json, shutil, sys, unittest
from pathlib import Path
repo, out = Path(sys.argv[1]).resolve(), Path(sys.argv[2]).resolve()
spec = importlib.util.spec_from_file_location('t', repo/'patches/hao-opencore/tests/test_repair_binding.py')
t = importlib.util.module_from_spec(spec); sys.modules['t'] = t; spec.loader.exec_module(t)
shutil.rmtree(out, ignore_errors=True); out.mkdir(parents=True)
original, count = t.binding.bind, [0]

def bind(profile, artifact, collection, output):
    count[0] += 1
    test = next(f.f_locals['self']._testMethodName for f in iter_frames() if isinstance(f.f_locals.get('self'), unittest.TestCase))
    d = out/('%02d-%s' % (count[0], test)); d.mkdir()
    shutil.copyfile(profile, d/'profile.json'); shutil.copytree(artifact, d/'artifact'); shutil.copyfile(collection, d/'kc')
    answer = dict(existed=output.exists(), refused=None)
    try:
        return original(profile, artifact, collection, output)
    except Exception as error:
        answer['refused'] = '%s: %s' % (type(error).__name__, error)
        raise
    finally:
        if answer['refused'] is None:
            shutil.copytree(output, d/'out')
        (d/'case.json').write_text(json.dumps(answer, indent=1))

def iter_frames():
    frame = sys._getframe(2)
    while frame:
        yield frame
        frame = frame.f_back

t.binding.bind = bind
result = unittest.TextTestRunner(verbosity=0).run(unittest.defaultTestLoader.loadTestsFromModule(t))
print('%d calls of bind, tests ok: %s' % (count[0], result.wasSuccessful()))
