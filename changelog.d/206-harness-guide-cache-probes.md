---
issue: 206
type: feature
section: Added
status: done
title: The harness guide names the registry cache and the server checks
components: [operator, ansible]
pr: 298
---
## Summary

The harness guide names the registry cache when `registry_proxy` is `cluster` or `artifact_registry` (#203). It
lists the server checks of the executors of the agent's repository (#205), at most 20 lines, with the obs-mcp tools
`server_checks` and `server_check`. New operator setting `REGISTRY_PROXY`, set by the playbooks from
`registry_proxy`. New kind e2e `scripts/e2e-guide.sh`. Docs: `docs/admin.md`, "See the harness guide of an agent".
