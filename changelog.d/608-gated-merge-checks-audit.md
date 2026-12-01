---
issue: 608
type: feature
section: Changed
status: done
breaking: false
title: Gated merge needs an independent reviewer line and at least one successful check; agent merges are in the API audit log
components: [forge, api, operator, worker]
---
## Summary

A gated merge (`spec.merge.mode: gated`) now also needs a PR comment with the line `Reviewer: OK at <head sha>` by a
login of the new required field `spec.merge.reviewers` (never the agent itself). It also waits until at least one
check run or commit status on the head is `success`; a head without checks is no longer merged. The API has the
internal endpoint `POST /internal/merges/<agent>`: each gated merge is an `agent-merge` entry in the audit log
(`GET /api/audit`). See `docs/admin.md`, "Gated merge of the agent's own PRs".

## Description

Follow-ups of the #580 review (#578), with the owner decision on #608. `spec.merge` (#578) is not released yet, so
this is not a breaking change for a release. An `Agent` with `mode: gated` from a build of `main` without
`reviewers` becomes `invalid` until you add `reviewers`.

Reviewer line: the forge sidecar (`mergeReviewer`, `images/forge/merge.go`) reads the PR's issue comments from GitHub
at merge time. It counts a line `Reviewer: OK at <sha>` only when `<sha>` is the full head commit, the author is in
`MERGE_REVIEWERS` (from `spec.merge.reviewers`), the author is not the PR's author or `FORGE_USER`, and the comment
was never edited (on GitHub anyone with write access, the agent's App too, can edit another person's comment). If a
reviewer's latest line for the head is `Reviewer: changes needed at <sha>`, or no line counts, the merge waits
(HTTP 409, no security event). The operator refuses a gated `Agent` without `reviewers`, with a login that is not a
GitHub login or bot login (`name[bot]`), or with the agent's own name; the sidecar does not start without
`MERGE_REVIEWERS`. A console chat pod drops `MERGE_REVIEWERS` with the other `MERGE_*` variables.

Checks: before, a head with no check runs and no statuses passed the sidecar's check step, and only `mergeable_state`
and branch protection stopped it. Now `mergeChecks` waits (HTTP 409, no security event) until one check passed;
`neutral` and `skipped` alone do not count. A configured set of required checks is not added: branch protection
already names them, and GitHub reports them through `mergeable_state`.

Audit: the sidecar already posted each merge to `/internal/merges/<agent>`; the API had no endpoint and answered 404.
The new handler (`images/api/merges.go`) accepts a record only from a running pod of that agent and for one of its
repositories (the rule of the run log), validates every field, and writes it through `audit()`: a stdout
`AGENTDEV_AUDIT` line and an `api_audit` row. The record now names the reviewer too (optional, so a sidecar of #578
still records). The record is the sidecar's report; it never reaches a decision.
