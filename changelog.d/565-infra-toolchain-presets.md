---
issue: 565
type: feature
section: Added
status: in-progress
breaking: false
title: Toolchain presets for terraform, gcloud and aws-cli
components: [operator, worker]
---
## Summary

`spec.toolchain.presets` of an `Agent` has three new fields: `terraform`, `gcloud` and `awsCli` (AWS CLI version 2).
The init container `toolchain` installs them like `go` and `rust`: a pinned SHA-256 per architecture, a read-only
install, and a manifest check on each start. The catalogue has no version of these presets yet. The versions and
their download hosts come in a later change, after each download is checked against the vendor's signed checksums.
Docs: `docs/admin.md`, "Give an agent a toolchain"; ADR 0010 D5.

## Description

The init container has two new install kinds. `zip` unpacks the Terraform zip into `terraform/bin`. `awscli` copies
only `aws/dist` of the AWS CLI bundle and links `bin/aws` to it with relative links; the bundle's `aws/install` script
never runs. `gcloud` uses the existing `tar` kind. Each preset accepts only its official download URL. The worker
image now has `unzip`. ADR 0010 D5 also records the owner decisions for executor toolchains, planned for 1.5.0.
