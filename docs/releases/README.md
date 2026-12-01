# Release records

One file per version, `vX.Y.Z.md`, written when the version is cut and kept for good. It is the release's proof: the
owner's hardware walkthrough of the published release, not a flag on a recipe. `pipeline/release-cut` reads its
header and refuses to cut a version again from another commit, or at all once it is withdrawn
([Versioning](../versioning.md)).

```markdown
# vX.Y.Z

- **Status**: testing
- **Commit**: `FULL COMMIT`
- **release.json**: `SHA256`
- **SHA256SUMS**: `SHA256`

## Walkthrough

Date, the Mac (model only), the stick image's sha256, each step of the install from the published page and what was
seen, and the result.
```

**Status** is one of `testing` (published as a prerelease, not yet announced), `announced DATE` (marked latest after
the walkthrough) or `withdrawn: WHY` (failed; never announced and never cut again). The last three header lines name
what was cut; the published `SHA256SUMS` must be the one recorded here (`pipeline/release-test published`).
