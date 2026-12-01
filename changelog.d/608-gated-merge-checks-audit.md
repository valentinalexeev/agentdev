---
issue: 608
type: feature
section: Changed
status: done
breaking: false
title: Gated merge needs an independent reviewer comment at the head and a completed check run; merges and refusals are in the API audit log
components: [forge, api, operator, worker, ansible]
---
## Summary

A gated merge (`spec.merge.mode: gated`) now also needs a PR comment by a login of the new required field
`spec.merge.reviewers` (at most 16, never the agent itself) whose body starts with exactly
`Reviewer: OK at <full head sha>`. The sidecar reads the head from GitHub again before the merge call. A head without
a successful check run is refused (skipped or neutral runs alone do not count); a pending, failed or cancelled check still blocks. The API has the internal endpoint
`POST /internal/merges/<agent>`: each gated merge and each refusal is an `agent-merge` entry in the audit log
(`GET /api/audit`). `agents[].merge` (`instance.yml`) and `kind_agents_merge` set `spec.merge` (#606). See `docs/admin.md`.

## Description

Follow-ups of the #580 review (#578), with the owner decision on #608. `spec.merge` (#578) is not in a release yet
(v1.3 has no `spec.merge`), so this is not a breaking change. An `Agent` with `mode: gated` from a build of `main`
without `reviewers` becomes `invalid` until you add `reviewers`.

Reviewer comment: the forge sidecar (`mergeReviewer`, `images/forge/merge.go`) reads the PR's issue comments from
GitHub at merge time. A comment counts only when its body starts with `Reviewer: OK at <sha>`, `<sha>` is the full
head commit, the author is in `MERGE_REVIEWERS`, the author is not the PR's author or `FORGE_USER`, and the comment
was never edited. If a reviewer's latest verdict for the head is `Reviewer: changes needed at <sha>`, or no comment
counts, the merge is refused with the reason. The operator and the playbook refuse a gated agent without
`reviewers`, with more than 16, with a login that is not a GitHub login, or with the agent's own login; the sidecar
does not start without `MERGE_REVIEWERS`. A console chat pod drops `MERGE_REVIEWERS` with the other `MERGE_*`
variables.

Checks: before, a head with no check runs passed the sidecar's check step. Now at least one check run must have
completed with success; skipped and neutral runs pass but do not count, and a commit status alone does not count.

Audit: the new handler (`images/api/merges.go`) needs the sidecar's merge audit token: a projected token of the
agent's service account with audience `agentdev-merge-audit` (10 minutes), which the operator mounts only in the forge
container of a gated agent (`MERGE_AUDIT_TOKEN_FILE`), never in the agent container; a console chat pod drops it. The
API checks it with TokenReview (new ClusterRole `agentdev-api-tokenreview`: tokenreviews create only) and takes the
agent from the token; no token, another audience (claude-proxy, credential-broker) or another agent's token is
refused. It also accepts a record only from a running pod of that agent and for one of its repositories, validates
every field, and writes it through `audit()` (`result` `ok` or `denied`) with `who.username` `agent:<name>`. The
approver and reviewer are stored as `reportedApprover` and `reportedReviewer` (`source: forge-sidecar`), never in
`who`. The record never reaches a decision.
