---
issue: 643
type: task
section: Changed
status: done
breaking: false
title: ProjectSecret names the repository spec.repo and scope repo
components: [operator, api, ui, credproxy]
---
## Summary

`ProjectSecret.spec.project` is now `spec.repo` (the repository `owner/name`), and scope `project` is now scope
`repo`, in the CRD, the API (`POST /api/secrets`), the UI and the docs. "Project" now means only the Project
object (#312). Not breaking for released versions: ProjectSecret is new in 1.4.0.

## Upgrade

Only for instances that run a `main` build from after v1.3.0: apply the operator again (new CRD), then delete and
add each ProjectSecret again with `scope: repo` and `spec.repo` (the fields are immutable). The values in the store
(`agentdev-ps-<name>`) stay; set them again only if you delete them.
