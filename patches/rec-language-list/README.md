# rec-language-list

Shows the Recovery's language list as soon as it is ready instead of after a 60-second timeout. With no NVRAM
`prev-lang:kbd` (a new Mac or after an NVRAM reset), Apple's Language Chooser puts up its list but never ends its
"fake progress" on that one path, so the black progress screen stays on top until an abort timer fires. Stage
`recovery`.

## How it works
- `Language Chooser.app/Contents/MacOS/Language Chooser` becomes `lcwrap` (`src/recovery/language-list/lcwrap.c`); Apple's binary moves
  next to it as `Language Chooser.real`. The RecoveryOS agent starts the Language Chooser by its fixed path, so a
  wrapper is the hook point. `lcwrap` sets `DYLD_INSERT_LIBRARIES` to `lcfast.dylib` in the same folder (only if
  the file exists) and execs Apple's binary with the same arguments.
- `lcfast.dylib` (`src/recovery/language-list/lcfast.m`) unsets `DYLD_INSERT_LIBRARIES`, checks that both target methods have the
  expected type encodings (otherwise it changes nothing), and after
  `showLanguagePickerWindowNotifiy:withSpeechDelay:` calls Apple's `finishFakeProgressWindow`, as every other path
  does. It then hides Installer Progress so the list accepts clicks (see the source).
- `make.sh` builds both for x86_64 and signs them ad hoc.

Declared in `patch.json` `files` (paths relative to the Recovery BaseSystem's root: `lcwrap` at the Language Chooser's path, Apple's binary as `Language Chooser.real`, and `lcfast.dylib`, all whole files); [pipeline/recovery](../../pipeline/recovery) lists them ([stages/rec-files.py](../../pipeline/stages/rec-files.py)) and [stages/recovery.sh](../../pipeline/stages/recovery.sh) installs them in set order: Apple's binary moved first, then `lcwrap` and `lcfast.dylib` from make.sh's `build/`, 0755 root:wheel; [`tests/test_edits.py`](tests/test_edits.py) checks the lines it lists. No byte edits, so no real-input test.

## Verify
Reset NVRAM and boot the Recovery: the language list is clickable about 24 s after the kernel starts.
`/var/log/lcfast.log` records the call.

Declaration test:
```sh
python3.14 -I -B -m unittest discover -s patches/rec-language-list/tests
```

## Validation
NEEDS VALIDATION: the method encodings were checked against 25G241; on 25G332 `lcfast` either applies or changes
nothing, and this has not been tested in a booted Recovery.

## Revisions
- r6 2026-11-27 apply.sh is gone; pipeline/recovery installs the declared files.
- r5 2026-11-17 Every path in apply.sh is quoted: an install runs recipe scripts from the installer volume, whose name can have a space ("HAO 1"), and an unquoted path splits there. No installed byte changes.
- r4 2026-11-17 Declares its scope (`requires`, docs/requires.md): Language Chooser's methods in the Tahoe Recovery. Nothing it installs changes.
- r3 2026-11-16 Declares its pack (recovery): recipe layout format pass; nothing it installs changes.
- r2 2026-11-12 Declare the three files in the Language Chooser's folder in `patch.json` `files`; the recipe is unchanged.
- r1 2026-11-10 Initial public release.
