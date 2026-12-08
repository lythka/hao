"""What the USB installer for one Mac is made of, for the hao app: the same answers `hao create-installer` works out for
itself, from the same functions, before anything is downloaded or erased.

  chosen.py RELEASE.json model|other MODEL      a Mac by its Model Identifier; other: one hao has not proven
  chosen.py RELEASE.json generic PROFILE        the generic image
  chosen.py RELEASE.json detect                 this Mac

prints one JSON object: "assembly" (its file), "target" and "set" (theirs), "skip_optional", "release" (RELEASE as this
image sees it: installer.release_view) and "record" (what stick.json says about it). A refusal is an "@hao" line and
exit 1. RELEASE was checked by the caller.
"""
import contextlib
import json
from pathlib import Path
import runpy
import sys
import types

if __name__ == '__main__':
    sys.path.insert(0, str(Path(__file__).resolve().parent))        # -I leaves it out

import builder as BUILD  # noqa: E402
from console import Stopped  # noqa: E402
import installer as INSTALLER  # noqa: E402
import macos as MAC  # noqa: E402

TOP = Path(__file__).resolve().parents[3]
UNTOUCHED = 'nothing was downloaded or written'


class Quiet:
    """A console that shows nothing: the app has its own words for all of it."""
    level = 'json'
    ok = ''

    def __getattr__(self, name):
        return lambda *a, **kw: ''


def choose(release_path, kind, name=None, host=None):
    release = json.loads(Path(release_path).read_text())
    if not release.get('installer'):
        raise Stopped('this release cannot make a USB installer', why='it has no Recovery for one', untouched=UNTOUCHED)
    c = Quiet()
    a = types.SimpleNamespace(model=name if kind in ('model', 'other') else None, profile=name if kind == 'generic' else None,
                              unproven=kind in ('other', 'detect'), assembly=None, generic_offer=None)
    if kind == 'detect':
        INSTALLER.detected(a, c, host or MAC.SystemHost())
    if not BUILD.image_profile(a):
        BUILD.mac(a)            # a Mac without a reviewed target is composed here: it names its own assembly
    if not a.assembly:
        a.assembly = INSTALLER.release_assembly(release, BUILD.image_profile(a))
    profile, path, asm, _ = BUILD.resolve(a, c, 'create-installer')
    view = INSTALLER.view_name(a, release)
    INSTALLER.check_private(release_path, UNTOUCHED)
    patches = runpy.run_path(str(TOP / 'pipeline' / 'patches.py'))
    record = dict(model=profile['model'], target=asm['target'], assembly=BUILD.assembly_ref(path),
                  golden_build=asm['golden_build'], donor_build=asm['donor_build'], hao_commit=release.get('hao_patcher'),
                  unproven=list(a.unproven_reasons or []), profile=getattr(a, 'image_profile', None))
    return dict(assembly=str(Path(path).resolve()), target=str(BUILD.target_file(asm).resolve()),
                set=str(Path(patches['set_path'](asm['patch_set'])).resolve()), skip_optional=asm.get('skip_optional', []),
                release=INSTALLER.release_view(release, view) if view else release, record=record)


def main(argv):
    if len(argv) not in (3, 4) or argv[2] not in ('model', 'other', 'generic', 'detect') or (len(argv) == 3) != (argv[2] == 'detect'):
        raise SystemExit(__doc__)
    try:
        with contextlib.redirect_stdout(sys.stderr):
            out = choose(*argv[1:])
    except Stopped as x:
        print('@hao ' + json.dumps(dict(ev='stop', what=x.what, why=x.why, cause=x.cause, untouched=x.untouched,
                                        options=x.options)), flush=True)
        return 1
    print(json.dumps(out))
    return 0


if __name__ == '__main__':
    sys.exit(main(sys.argv))
