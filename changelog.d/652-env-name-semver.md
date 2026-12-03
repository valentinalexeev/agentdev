---
issue: 652
type: fix
section: Fixed
status: done
breaking: false
title: ProjectSecrets from 1.3 with a newly reserved env name stay valid but are not injected
components: [operator, api]
---
## Summary

A mode-`env` ProjectSecret created under 1.3 whose variable name is reserved since 1.4.0 (for example `PYTHONPATH`,
`NODE_*`, `JAVA_*`, `OTEL_*`) can still be updated while its name stays the same. The operator does not inject it
into the agent; the ProjectSecret gets the condition `EnvNameReserved` (reason `ReservedEnvName`) and a Warning event.
New secrets and renamed ones must use a permitted name (CRD and API). Docs: `docs/admin.md`, "Mode env".

## Upgrade

1. After the upgrade, list the ProjectSecrets with `EnvNameReserved=True` (command in `docs/admin.md`, "Reserved
   names after an upgrade from 1.3").
2. Rename each one: delete it, add it again under a permitted name, set the value again, and change the project to
   read the new variable. Until then the agent does not get the variable.

## Description

Commit fdb0b26d (#202 review) extended the reserved list after v1.3.0. v1.3.0 reserved the prefixes `AGENTDEV_`,
`ANTHROPIC_`, `CLAUDE_`, `FORGE_`, `GIT_`, `GH_`, `GITHUB_`, `SSH_`, `KUBE_`, `KUBERNETES_` and the names `PATH`,
`HOME`, `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY`, `LD_PRELOAD`, `LD_LIBRARY_PATH`, `NODE_OPTIONS`, `BASH_ENV`, `ENV`.
Added since: the prefixes `OTEL_`, `EGRESS_`, `AGENT_`, `DIAG_`, `INFRA_`, `MERGE_`, `LD_`, `DYLD_`, `NPM_CONFIG_`,
`PIP_`, `SSL_`, `CURL_`, `REQUESTS_`, `JAVA_`, `JDK_`, `NODE_`, `PYTHON_`, `PERL_`, `RUBY_`, `BUNDLE_`, `GEM_`, and the
names `SHELL`, `USER`, `TMPDIR`, `PROMPT_COMMAND`, `PS0`-`PS4`, `IFS`, `CDPATH`, `EDITOR`, `VISUAL`, `PAGER`,
`GNUPGHOME`, `ALL_PROXY`, `PYTHONSTARTUP`, `PYTHONPATH`, `PYTHONHOME`, `PERL5OPT`, `PERL5LIB`, `RUBYOPT`, `RUBYLIB`,
`REPO`, `REVIEWER`, `READY_ISSUE`, `POLL_SECONDS`, `IDLE_SECONDS`, `MAX_CONCURRENT`, `SCALE_TO_ZERO`, `ROUTER_URL`,
`BOTBOARD_URL`, `APPROVALS`, `APPROVALS_URL`, `APPROVAL_TIMEOUT_MINUTES`, `WAKE_FILE`, `SELF_URL`, `MIRROR_DIR`,
`USAGE_REPORTS`, `WAKE_TOKEN`, `REGISTER_TOKEN`, `REDACT_DIR`, `JOB_TIMEOUT`, `MAX_BUDGET_USD`, `MAX_TURNS`.

Without this fix any update of such a stored object (even a label change) would be refused by the CRD rule after the
upgrade, a breaking change under CLAUDE.md §7. The CEL rule is now a transition rule (`optionalOldSelf`): an
unchanged name on update passes, a create or a changed name is checked against the full list. The API checks the
full list on create (it cannot change the name; rename means delete and add). The operator keeps refusing to inject
the name because reserving it is a safety measure.
