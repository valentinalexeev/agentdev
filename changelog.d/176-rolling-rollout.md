---
issues: [176, 177]
type: feature
section: Added
status: done
breaking: false
title: Rolling agent rollout with canary and health gate; platform updates safe while agents work
components: [operator, worker, api, ansible]
pr: 262
---
## Summary

Rolling agent rollout (#176). The agent pod template has a version (pod annotation `agentdev/version`, a hash of the
operator settings). On a change the canary (`ROLLOUT_CANARY`) moves first and must stay ready without a container
restart for `ROLLOUT_GATE_SECONDS` (120); then the others move, `ROLLOUT_MAX_UNAVAILABLE` (1) at a time, each drained
first (#174). A failed gate stops the rollout and the other agents keep their old template. New Agent status
`status.rollout` and printer column **Rollout** (additive). `scripts/rollout-wait.sh`; the playbook waits for the
rollout. Platform updates (#177): the operator uses leader election and the loop waits for the Claude proxy.

## Upgrade

1. Optional: set `rollout.canary`, `max_unavailable`, `gate_seconds`, `gate_timeout_minutes` (GKE) or
   `operator_rollout` (kind). Re-run the playbook. The first operator of this release starts one rollout.

## Description

A held agent keeps its old template only. The security pause (#577), the block annotation and the replica rules
apply to it as to any agent, so a rollout never keeps a paused agent running. Risk R141 in docs/security.md.
The default canary is the first agent by name that is not paused. A paused or blocked canary holds the rollout
(`Updating`) until it can run. At most all agents but one update at the same time, whatever `ROLLOUT_MAX_UNAVAILABLE`
says. The playbook (kind and GKE) stops on a rollout setting that is not valid.
