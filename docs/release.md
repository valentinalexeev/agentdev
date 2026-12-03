# Release checklist (1.0.0)

For maintainers. This page lists the gates for cutting `v1.0.0` (milestone 1, tracking issue #125) and the steps to
cut any release. The versioning rules are in `CLAUDE.md` §7. The deployment side is in
[Private deployment](private-deployment.md).

Copy the checklist into the release PR description and tick each item with a link to the evidence (issue, PR, CI
run, e2e log). An unticked item blocks the release unless the owner records an accepted-risk or out-of-scope
decision on #125.

## 1. Milestone gates (#125 "Done when")

- [ ] **Deploy from a private repo:** a repo made from `examples/deployment/gcp-gke` runs `terraform apply`, then
      `infra/ansible/deploy.yml`, against an empty GCP project, with images at the release candidate tag. No fork, no
      manual patch, no shell step outside the documented procedure.
- [ ] **Workspace sign-in:** a user signs in to the UI with a Google Workspace account; members of the synced Workspace
      group are in `agentdev-admins` (#122, PR #134).
- [ ] **GitHub end to end:** an admin adds an agent for a GitHub repo in the UI; an issue assigned on GitHub becomes a
      PR through the GitHub App (#2, #55); a review reply gets a follow-up push; the owner merges.
- [ ] **Security model on GKE:** phases 1 to 3 and 5 pass the GKE e2e security checklist ([e2e-security.md](e2e-security.md), #123): forge creds only in
      the sidecar, egress allow-list (#65), credential proxy (#66, #118), executors (#69), usage limits (#93),
      approvals on the forge (#67), security events and SIEM outputs (#70, #71).
- [ ] **Docs:** `install.md`, `admin.md`, `user-guide.md`, `troubleshooting.md` and `private-deployment.md` describe
      the GKE + GitHub + Workspace path end to end, in STE (`docs/writing.md`).
- [ ] **Compatibility (ADR 0006, #178):** the `compat` CI job passes on the release commit. Also do one run with the
      real model: start the workflow `compat` by hand (input `real_model: true`). It uses the repository secret
      `COMPAT_ANTHROPIC_API_KEY`. Local run: `PREV_TAG=<previous release> scripts/e2e-compat.sh`.
- [ ] **Workstream issues:** every issue in milestone 1 is closed, or moved out with an owner decision.

## 2. GKE e2e checklist

Run on a real GKE cluster made from the template, at the release candidate images.

- [ ] Terraform `plan` on the deployment repo shows no unexpected change after the first apply.
- [ ] `ansible-playbook <agentdev>/infra/ansible/deploy.yml -e @ansible/instance.yml --check --diff` is clean, then
      the real run succeeds; a second real run reports no changes for the secret and manifest tasks.
- [ ] `kubectl -n coding-agents get pods`: `webhook-router` and every `agent-<name>-0` are `2/2 Running`.
- [ ] `kubectl -n agentdev-platform rollout status deploy/agentdev-api` succeeds; the UI loads over HTTPS.
- [ ] `curl -sI https://<host>/` gives `200` with `strict-transport-security`; `https://<host>/status` gives `404`.
- [ ] The router `/status` lists every agent (command in `AGENTS.md` step 10).
- [ ] Issue to PR to review reply to merge, on GitHub (gate 3), with the webhook (not only polling).
- [ ] `scripts/e2e-gke-security.sh` ([e2e-security.md](e2e-security.md)) has no FAIL and every MANUAL item passes, with the event visible on the Security page and at the
      SIEM output.
- [ ] Upgrade test: deploy the previous release, then upgrade to the candidate by the procedure in
      [Private deployment, "Upgrade the instance"](private-deployment.md#upgrade-the-instance). Agents keep working.
- [ ] Backup and restore test of the platform database (see
      [Private deployment, "Make a backup"](private-deployment.md#make-a-backup)).

## 3. Risk register review

- [ ] `scripts/check-risk-ids.sh` passes.
- [ ] Every risk in `docs/security.md` with severity `high` is `mitigated`, `fixed`, or has an accepted-risk decision
      by the owner (link in the register row).
- [ ] Risks added since the last release have an owner and an issue.
- [ ] `docs/security-model.md` phase status matches what #123 verified.

## 4. Images and pinning

- [ ] `images.yml` published `agentdev-worker`, `agentdev-router` and every other release image at `X.Y.Z` (no `v`),
      from the release tag commit. Nothing in the release refers to `:main` or `:latest`.
- [ ] Third-party images and charts (Postgres, authentik, ContextForge, gateway images) are pinned to a version, and
      where the manifests support it, to a digest.
- [ ] `examples/deployment/gcp-gke/terraform/main.tf` uses `ref=vX.Y.Z` and `ansible/instance.yml.example` uses
      `agentdev_ref: vX.Y.Z` and `image_tag: "X.Y.Z"`, the same version.
- [ ] The private deployment repo used for the e2e run pins the same two values.

## 5. CHANGELOG and SemVer

- [ ] Every merged behaviour change has a `changelog.d/` fragment with `status: done` (or an older line under
      `## [Unreleased]`); `breaking: true` fragments have an `## Upgrade` section. Check with
      `scripts/changelog.sh preview`.
- [ ] `1.0.0` freezes the public interface (Terraform variables and outputs, Ansible instance vars, manifest
      template variables, image entrypoints and env vars, router and listener HTTP API). After it, a breaking change
      bumps MAJOR, not MINOR. Review the interface for names you do not want to keep.
- [ ] Deprecated inputs either removed in `1.0.0` (with a **BREAKING** note) or kept for all of `1.x`.

## 6. Cut the release

Branches, tags and forward merges follow [ADR 0004](adr/0004-branching-and-release-lines.md).

1. Select the line branch. For a new minor (`X.Y.0`), branch `release/X.Y` from `main` at the scope freeze if it
   does not exist yet. For a patch (`X.Y.Z`, Z > 0), use the existing `release/X.Y`; patches never get a branch.
   Check that every lower line is merged in: `scripts/release-lines.sh check --strict release/X.Y origin/release/X.Y`.
   Then branch `chore/release-X.Y.Z` from `release/X.Y`.
   A sandboxed agent can push only to `agent/<name>/*` branches. It uses `agent/<name>/release-X.Y.Z` for the
   release PR and `agent/<name>/merge-<lower>-into-<upper>` for a forward merge (#510). The `Release lines` and
   `Changelog` checks handle these the same as `chore/release-*` and `merge/*` (`scripts/release-lines.sh kind`).
2. Write the release section from the fragments (#448): `scripts/release-lines.sh release X.Y.Z [YYYY-MM-DD]` does
   step 1 and this step. It runs `scripts/changelog.sh release X.Y.Z YYYY-MM-DD`, which moves `## [Unreleased]` and
   every `status: done` fragment in `changelog.d/` to `## [X.Y.Z] - YYYY-MM-DD`, moves `## Description` parts to
   `docs/changes/X.Y.Z/`, deletes released and dropped fragments, and commits `chore(release): vX.Y.Z`.
   Check the section and complete its `### Upgrade` part with numbered steps for an operator: what to do, whether it breaks, and
   whether images and manifests must move together (#315). A pre-release tag (`X.Y.Z-rc.N`) gets its own section with
   the same parts, so that the deployment repository can quote the steps from one place.
   To add fragments merged after a draft RC section was written (the RC PR is still open), run
   `scripts/changelog.sh release --amend X.Y.Z-rc.N [YYYY-MM-DD]`: the new entries go into the existing section, its
   hand-written text and `### Upgrade` steps stay, and no other section moves (#563). Without a date the section keeps
   its date; with a date the section gets the new date. The next RC (`rc.N+1`) gets its own
   section as usual. The final `X.Y.Z` release replaces every `X.Y.Z-rc.N` section with one section, as 1.2.0 and
   1.3.0 did: entries from all RCs and the new fragments under one set of `###` parts, and the RC `### Upgrade` steps
   under one `### Upgrade`, labelled by RC. The hand-written intro of each RC is kept in the new intro, labelled by
   RC, so nothing is lost. Then rewrite the intro and `### Upgrade` as steps from the previous
   release and add `### Upgrade from a X.Y.Z release candidate`.
   `scripts/release-lines.sh release` picks the form (#664). If the remote already has `chore/release-X.Y.Z-rc.N`
   with a draft section for that version (the RC PR is open), it checks out that branch, merges `release/X.Y` into
   it with a merge commit and runs `--amend` (the date stays unless you give one). It refuses a version that is
   already on `release/X.Y`. For a final `X.Y.Z` with RC sections it prints the reminder to rewrite the intro and
   `### Upgrade`.
   `scripts/upgrade-notes.sh <from> <to>` prints only these `### Upgrade` parts for the versions in (from, to]. It
   reads `CHANGELOG.md` at tag `v<to>` of the agentdev repository that holds the script. It works from a
   deployment repository too. `--repo <path or URL>` selects another agentdev clone. Before the tag exists, set `CHANGELOG_REF=chore/release-X.Y.Z`. Use its
   output in the GitHub release and in the upgrade PR of the deployment repository.
3. Bump the pinned examples (`ref=vX.Y.Z`, `agentdev_ref: vX.Y.Z`, `image_tag: "X.Y.Z"`). For `1.0.0`, also uncomment the #120 public entry
   point in `examples/deployment/gcp-gke/terraform/main.tf` (`public_hosts`, `cloud_armor` and `output "ingress"`),
   so the template matches `private-deployment.md`, which needs `public_hosts` and `terraform output ingress`.
4. Commit `chore(release): vX.Y.Z`, open the PR into `release/X.Y` with this checklist, and request the owner's
   review. The `Release lines` workflow fails the PR if a lower line is not merged in.
5. After the owner merges, the owner (or the bot on explicit permission) pushes the tag on that merge commit:
   `git tag vX.Y.Z <merge commit on release/X.Y> && git push origin vX.Y.Z`.
   An owner `APPROVED` review on the current head of the release PR is that permission for this one tag
   (`CLAUDE.md` §7a step 5); the bot then also merges the PR and does steps 6 to 9.
   For a patch, rename the milestone `X.Y.x` to `X.Y.Z` and open a new `X.Y.x`. Close the released milestone.
6. Check that `images.yml` publishes the images at `X.Y.Z`, then make the GitHub release with the CHANGELOG section.
7. Upgrade the reference private deployment by its normal PR flow.
8. Merge the line forward, one PR per hop up to the highest line: `scripts/release-lines.sh forward release/X.Y`.
   A sandboxed agent pushes each hop as `agent/<name>/merge-<lower>-into-<upper>` instead of `merge/...` (step 1).
9. Report on the tracking issue: tag, images, release URL, deployment PR, forward-merge PRs, what is left.
