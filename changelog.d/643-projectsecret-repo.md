---
issue: 643
type: deprecation
section: Deprecated
status: done
breaking: false
title: ProjectSecret spec.project and scope project are deprecated, use spec.repo and scope repo
components: [operator, api, ui, credproxy]
pr: 647
---
## Summary

ProjectSecret gets `spec.repo` and scope `repo`; the CRD, API, UI and docs use them. `spec.project` and scope
`project` (v1.3.0) are deprecated and keep working with the same meaning until 2.0.0, which removes them (#648). The
operator sets condition `Deprecated` and a Warning event on such objects; the API returns them as `repo` with
`deprecated` set.

## Upgrade

1. Nothing breaks: v1.3.0 ProjectSecrets stay valid unchanged.
2. To switch before 2.0.0, list them:
   `kubectl -n coding-agents get projectsecrets -o jsonpath='{range .items[?(@.spec.project)]}{.metadata.name}{"\n"}{end}'`.
3. Delete and add each one again with `scope: repo` (or `agent`) and `repo: owner/name` instead of `project`. The
   fields are immutable, so an edit in place is refused. The value in the store (`agentdev-ps-<name>`) stays.

## Description

"Project" now means only the Project object (#312). The CRD accepts exactly one of `spec.repo` and `spec.project`;
scope and field are not paired, because `repo` and `project` mean the same. The API accepts `project` and scope
`project` in requests but always writes `spec.repo` and scope `repo`.
