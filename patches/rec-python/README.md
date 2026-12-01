# rec-python

Puts the pinned x86_64 CPython (row `python_x86_64`, the kit's own Python) into the installer's Recovery at
`/usr/local/hao/python`, so hao's finish, the installer screens' backend (`tools/hao/src/waydown.py`) and
`hao build-image` run in the Recovery even with no installer drive attached (the NetBoot Recovery). Installed from the
recovery pack's overlay like every recovery recipe's files; the BaseSystem is grown to hold it
(`installer-boot/prepare --grow`). Stage `recovery`.

## Verify
`python3.14 -I -B -m unittest discover -s patches/rec-python/tests`.
