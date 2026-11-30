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
`server_checks` and `server_check`. It lists a check only when obs-mcp has these tools, and only for a valid,
unpaused executor with a `Ready` SSHTarget, as `server_checks` does. New operator settings `REGISTRY_PROXY` and
`OBS_MCP_PROBES`, set by the playbooks from `registry_proxy` and `obs_mcp.enabled` with `obs_mcp.server_checks`. New kind e2e `scripts/e2e-guide.sh`. Docs: `docs/admin.md`, "See the harness guide of an agent".
