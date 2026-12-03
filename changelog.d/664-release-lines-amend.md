---
issue: 664
type: fix
section: Fixed
status: done
breaking: false
title: release-lines.sh release amends an open release candidate branch and reminds about the final RC merge
components: [scripts]
---
## Summary

`scripts/release-lines.sh release X.Y.Z-rc.N` on an open `chore/release-X.Y.Z-rc.N` branch with a draft section
merges the line into it and runs `scripts/changelog.sh release --amend` instead of failing. A version already on
the line is refused. A final `X.Y.Z` with RC sections prints the reminder to rewrite the intro and `### Upgrade`.
