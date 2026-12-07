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

## Revisions
- r3 2026-12-07 Region file for family 48F35CB1 (guest provider v3; spec guest_pack_records and guest_class_records on: the pinned runtime 79175d13 reads both), the nine pinned catalogs.
- r2 2026-12-07 Region file for family 4E5F74CE (Control Center 5311 of 5535 records, MenuBarAgent 1652 of 1976).
- r1 2026-12-07 Region file for family 3CC4DDC9 (Control Center 4959 of 5488 records, MenuBarAgent 1631 of 1954).
