# rec-python

Puts the pinned x86_64 CPython (row `python_x86_64`, the kit's own Python) into the installer's Recovery at
`/usr/local/hao/python`, so hao's finish, the installer screens' backend (`tools/hao/src/waydown.py`) and
`hao build-image` run in the Recovery even with no installer drive attached (the NetBoot Recovery). Installed from the
recovery pack's overlay like every recovery recipe's files; the BaseSystem is grown to hold it
(`installer-boot/prepare --grow`). Stage `recovery`.

`edits/python3.12.json` makes the interpreter's load commands of libedit, libncurses and libpanel weak
(LC_LOAD_WEAK_DYLIB) and signs it ad hoc: Tahoe's Recovery has none of those libraries, and dyld stopped python3.12
before it ran ("Library not loaded: /usr/lib/libpanel.5.4.dylib"). Only the readline and curses modules use them. The
kit's copy gets the same change from `pipeline/stages/weaken-dylibs.py`.

## Verify
`python3.14 -I -B -m unittest discover -s patches/rec-python/tests`.

## Validation

Host tests only: no hardware boot is recorded for this recipe.
