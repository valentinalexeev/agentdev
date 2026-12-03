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
operator settings). On a change the canary (`ROLLOUT_CANARY`, default the first agent by name; never a paused or blocked agent; a stopped scale-to-zero agent is started for the gate, goes back to the idle path after a passed gate, and after a failed or timed-out gate returns to its previous template and 0 replicas, a running job drained first; with none eligible the rollout holds with `NoCanary`; the canary is sticky during its gate, recorded in `status.rollout.canary`, and a pause or block mid-gate holds the rollout with `CanaryPaused`) moves first and must
stay ready without a container restart for `ROLLOUT_GATE_SECONDS` (120); then the others move, `ROLLOUT_MAX_UNAVAILABLE`
(1, capped at the number of agents minus one) at a time, each drained first (#174). A failed gate stops the rollout and the other agents keep their old template.
New Agent status `status.rollout` and printer column **Rollout** (additive). `scripts/rollout-wait.sh`; the playbook
waits for the rollout. Platform updates (#177): the operator uses leader election and the loop waits for the Claude proxy.

## Upgrade

1. Optional: set `rollout.canary`, `max_unavailable`, `gate_seconds`, `gate_timeout_minutes` (GKE) or
   `operator_rollout` (kind). The playbook refuses values out of range. Re-run the playbook. The first operator of this release starts one rollout.

## Description

A held agent keeps its old template only. The security pause (#577), the block annotation and the replica rules
apply to it as to any agent, so a rollout never keeps a paused agent running. Risk R141 in docs/security.md.
