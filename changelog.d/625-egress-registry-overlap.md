---
issue: 625
type: security
section: Security
status: done
title: An agent's own egress hosts no longer reopen a public registry while the registry cache is on
components: [operator, ansible]
---
## Summary

While `registry_proxy` is on, the playbook refuses `agents[].egress_hosts` (and kind `kind_agents_agent_hosts`) entries
that cover a host of `registry_proxy_upstream_hosts`, and the operator drops such an entry (new env
`REGISTRY_UPSTREAM_HOSTS`), so an agent cannot bypass the registry cache. See docs/admin.md (own egress hosts).
