# golden-gate-guest-region

Installs the guest metadata region file for the shared-cache family that golden-gate-shared-cache-install builds:
`usr/lib/hao/aot/UUID.region`, UUID being that family's cache UUID (lowercase hex, no dashes). The hao runtime looks
for a region file named by the UUID of the cache a process mapped in its system AOT folders, checks that the file is
bound to that cache and its images, and admits the records for the app being launched. Apps' records therefore live
outside the cache: changing them needs no cache rebuild.

The row `swift_guest_region_26B131` is made by `pipeline/guest-region FAMILY` from the pinned family, the pinned
Swift catalog and the guest catalog rows listed in `pipeline/cache-rebuild/26B131-guests.txt`; it rewrites the row and
this recipe's declared path. Rerun it whenever the family or a guest catalog changes.

Generic class records (a guest catalog's `generic-class` rows) go into the file only when the build spec sets
`"guest_class_records": true` (`make guest-region --class-records`): an entry holding them sets graph feature bit 0,
which a runtime refuses unless it admits class records (hao-runtime with class-record admission; older runtimes then
refuse that app's whole entry). Set it only together with a pinned runtime that admits them.

The guest catalogs it is made from are private inputs (release class `private-input`): never published. The region
file ships as a harvested file (class `harvested`, `"publish": "file"`), for the MacBookPro9,2 target only
(`harvested_assets`), after release-cut has made it again from the catalogs and compared it (`pipeline/guest-region
--check`). The recipe is optional (group `app-metadata`): a build without the file skips it, and the apps keep
building those types at run time.

## Verify

- `python3.14 -I -B -m unittest discover -s patches/golden-gate-guest-region/tests`: the file is named by the pinned family.
- `pipeline/guest-region --check --build 26B131` (with the private catalogs) makes the region again and compares it.
- On the Mac, a process started with `HAO_VERBOSE=1` names the region file it read and how many records it admitted.

## Validation

No image boot is recorded for this recipe. Region files of earlier families were read on a MacBookPro9,2 through the live
cache install (2026-12-07).

## Revisions
- r4 2026-12-07 Optional (group app-metadata): the region file is a harvested release input, shipped for the
  MacBookPro9,2 only; installs the same file.
- r3 2026-12-07 Region file for family 48F35CB1 (guest provider v3; spec guest_pack_records and guest_class_records on: the pinned runtime 79175d13 reads both), the nine pinned catalogs.
- r2 2026-12-07 Region file for family 4E5F74CE (Control Center 5311 of 5535 records, MenuBarAgent 1652 of 1976).
- r1 2026-12-07 Region file for family 3CC4DDC9 (Control Center 4959 of 5488 records, MenuBarAgent 1631 of 1954).
