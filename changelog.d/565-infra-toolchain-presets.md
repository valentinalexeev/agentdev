---
issue: 565
type: feature
section: Added
status: in-progress
breaking: false
title: Toolchain presets for terraform, gcloud and the AWS CLI
components: [operator, worker, ansible]
---
## Summary

Three new toolchain presets for agents: `terraform` 1.17.2, `gcloud` 594.0.1 and `awsCli` 2.42.7
(`spec.toolchain.presets`, Ansible `agents[].toolchain.presets`). Each download has a SHA-256 pinned per architecture,
checked against the vendor's signature or published value. The presets add no credentials and no agent egress host.
`setup_egress_hosts` now includes `releases.hashicorp.com` and `awscli.amazonaws.com`: add them if you override it.
The worker image installs `unzip`. The names `terraform`,
`gcloud` and `awsCli` are now reserved for these presets: a custom toolchain (#598) cannot use them. Docs: `docs/admin.md`, "Give an agent a toolchain".

## Description

Part 1 of #565. The installer gets a `zip` kind (terraform: only the binary, every zip entry checked for paths out of
the toolchain and for symlinks) and an `awscli` kind that copies the bundle's `aws/dist` and never runs `aws/install`.
gcloud uses the `tar` kind. Part 2, executor toolchains, is ADR 0010 D5: #638 after the shared store #637, both in
1.5.0.
