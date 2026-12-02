---
issue: 618
type: security
section: Security
status: done
title: A sensitive-check approval stays used when its run is deleted
components: [operator]
---
## Summary

The operator marks a sensitive server-check Approval consumed (annotation `agentdev.dev/probe-consumed`, a
resourceVersion-guarded update) before it runs the check, and refuses a consumed Approval, also when the
`ExecutorRun` of its first use was deleted. The operator Role gets `update` on approvals (the spec stays immutable,
the decision is in the status subresource). See docs/security.md R132.
