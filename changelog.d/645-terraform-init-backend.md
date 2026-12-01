---
issue: 645
type: fix
section: Security
status: done
breaking: false
title: The terraform preset allows terraform init only with -backend=false
components: [operator]
pr: 646
---
## Summary

The `terraform` toolchain preset now adds the exact command `terraform init -backend=false` to the agent's allow-list (an exact-match rule, so
added flags such as `-backend=true` need approval) instead of any `terraform init`, so an agent cannot initialize a state backend without approval (R140, `docs/admin.md`).
