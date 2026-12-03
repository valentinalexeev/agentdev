---
issue: 563
type: fix
section: Fixed
status: done
breaking: false
title: changelog.sh release can add to a release candidate section and merges the RC sections at the final release
components: [scripts]
---
## Summary

`scripts/changelog.sh release --amend X.Y.Z-rc.N DATE` adds new fragments to an existing RC section, keeps its
hand-written text and Upgrade steps, and moves no other section. A final `release X.Y.Z` replaces the
`X.Y.Z-rc.N` sections with one section, as done by hand for 1.2.0 and 1.3.0. Docs: `docs/release.md` §6 step 2.
