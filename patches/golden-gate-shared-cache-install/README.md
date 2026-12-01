# Build the shared cache during installation

This recipe gives installer users the verified rebuilt cache before their first boot.

The assembler runs this recipe in two phases after the provider recipes. The build phase reads the target System,
Data and read-only OS/App cryptex views, checks the source inventory, and builds from pinned offline tools and the
Swift catalog. It refuses any output other than the expected UUID and all 36 hashes. A verified family survives a
build retry on target Data. The install phase uses the existing fold recipe before the final System snapshot.

Stock profiles continue to use the stock cache. This recipe does not enable live cache activation.

## Builder builds keep the family

A builder build (golden-run) keeps the family its build phase made and verified in `store/cache/shared-cache/KEY`
(`src/family_store.py`). KEY covers the spec (`pipeline/cache-rebuild/BUILD.json`), the source inventory and the
builder and catalog pins. The next builder build with the same key gets that family on its share. The build phase
copies it to the target's Data only after the source inventory audit. It then checks the copy exactly as a family it
built: the UUID, every pinned hash, and the producer records. A family that fails any check is discarded with a log
line, and the build phase builds it. The outcome is in the build record (`cache_family`).
`golden-run --no-cache-family` always builds.

`family_store.py seed FAMILY STORE CONFIG` stores a family that the pinned builder archive built on the host. It refuses
a family whose `build.json` names a git commit, because such a family was built from a checkout. A user's install sets
no store, so it always builds the family.

## Verify

Run the recipe tests and the pipeline assembler resume tests. Image, Recovery and hardware proofs are separate.

## Validation

Laptop 2026-11-22, a MacBookPro9,2: the dev-beta image c3c0a5b (26B131, built from 7459d3e6 with r1; profile dev-beta-v0.0.1: the beta set plus dev-access) was pushed, booted to Setup and used (Maps, System Settings, Weather, Control Center). Its QEMU first boot passed in 490 s with the shared cache rebuilt in place and checked against the release (UUID 31DA2287, 36 files). Known issues, not this recipe's: first boot is slow (load above 400 for several minutes) and Setup's Transfer pane leaves its selection ring on "From a Mac".

## Revisions
- r3 2026-11-27 Its target step is declared as doing only what the target makes (no "whole"): every file it declares is built and sealed there, so the build installs nothing for it from the overlays. Nothing it installs changes.
- r2 2026-11-22 Validated r1 on hardware (Validation). Status product: it ships in the beta release. Nothing it installs changes.

- r1 2026-11-22 Build and verify the cache on the target before installing it and sealing System.
