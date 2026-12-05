---
issue: 403
type: security
section: Security
status: done
title: Default-deny egress NetworkPolicy for the management API
components: [api, ansible]
---
## Summary

The API pod gets a default-deny egress NetworkPolicy, on by default (`api.egress_policy`): DNS, the API server,
`platform-db`, authentik, `claude-proxy`, the console chat pods and an in-cluster Gitea, plus the public hosts in the
instance values (OIDC issuer, forge or GitHub API, `security.siem.*`, Web Push hosts, Secret Manager). On GKE with
FQDN policies the hosts are named; otherwise public addresses on their ports. kind, GKE and render mode
(`api_egress` objects). docs/admin.md "API egress", docs/security.md R142.

## Upgrade

1. If the API calls a host that is not in `instance.yml` (for example a SIEM address only in the Secret Manager
   secret `sm_security_siem`), add it as `api.egress_extra: ["host:port"]` before you upgrade. Otherwise the API
   cannot reach it.
2. GitOps (render mode): set `platform.kube_api_ips` (`terraform output platform`). The render fails without it
   while the policy is on.
