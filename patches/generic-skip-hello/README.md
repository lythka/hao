# generic-skip-hello

The generic model has no Metal device (software graphics). Language Chooser's first-boot **hello** draws only through
Metal, so on such a machine the first Setup screen stays black: the pointer moves, keys and clicks do nothing, and the
language list never appears. This recipe makes Language Chooser skip hello and show its language list.

## What it changes (Data volume)

- `Library/LaunchDaemons/local.hao.skip-hello.plist` (root 644): at every boot it runs
  `touch /private/tmp/.skipHello`.

`+[LCAUtilities shouldSkipHello]` in Language Chooser (26B131) is `[NSFileManager fileExistsAtPath:@"/tmp/.skipHello"]`;
Apple's own `writeOutShouldSkipHello` makes the same file. OCLP's legacy Metal wrapper reaches the same answer by
swizzling that method (see [golden-gate-hello](../golden-gate-hello/README.md), which undoes the swizzle for the HD
4000). The generic image has no OCLP Metal wrapper, so the marker file is the way in.

The file is declared in `patch.json` (`src/local.hao.skip-hello.plist`, root:wheel 0644). `pipeline/materialize.py`
puts it in the overlays, and the image build installs it at the recipe's turn in set order, checked by sha256. The
recipe has no script. Pack `generic`: only images for machines without their own GPU target carry it.

## Why

QEMU first boot of the generic image (26B131, std VGA, software compositor): Language Chooser became frontmost and
logged `Bookend languages` (hello's start), then never `Client specifying background data` or `Starting animation`
(the next hello steps on a MacBookPro9,2 with Metal). The screen stayed black with a live arrow pointer for 20 min;
a click, Return and Space changed nothing; QEMU NAT networking (DEP answered) changed nothing.

## Verify

- `python3.14 -I -B -m unittest discover -s patches/generic-skip-hello/tests`: the daemon file and the declaration.
- A first boot of the generic image with NVRAM `prev-lang:kbd` cleared shows Language Chooser's language list.

## Validation

No boot of an image with this recipe is recorded.
