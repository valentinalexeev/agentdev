---
issue: 54
type: feature
section: Added
status: done
breaking: false
title: Project object with a project guide (part 1)
components: [operator, ansible, worker]
pr: 312
---
## Summary

New CRD `Project` (`agentdev.dev/v1alpha1`, short name `proj`): a named group of 1 to 20 repositories of one owner,
with `spec.forge`, `spec.repos` and `spec.guideAppend` (max. 8 KiB). Its name is a DNS label of at most 50 characters.
New optional Agent field `spec.project` names a Project in the same namespace. The operator appends the project text
to the harness guide of each agent of the project, under its own heading after the agentdev part, with control
characters removed. Docs: `docs/admin.md`, "Add a project guide for the agents of a project".

## Upgrade

1. Apply the new CRD and operator: on `kind` run the tag `operator`; on GKE run `deploy.yml`. The operator Role gets
   read access to `projects`.
2. New worker image: the loop reads up to 16000 bytes of the guide (was 8000).

## Description

An Agent without `spec.project` has the same pod and guide as before. A Project is not the deprecated
`ProjectSecret.spec.project` (one repository, now `spec.repo`, #647).
Condition `ProjectValid` on the Agent shows a project that is missing, on another forge or without the agent's
repository; the agent then runs without the project section. `guideAppend` is trusted admin configuration: only the
operator reads Projects, and no agent, chat or API role can write them (`TestNobodyWritesProjects`). Security notes:
`docs/security.md` R139. One agent on several repositories, project-scoped secrets (#644) and the UI editor follow
in later releases.
