---
issue: 642
type: task
section: Fixed
status: done
title: tests/registry_cache_render.yml passes from any working directory
components: [ansible]
---
## Summary

The registry cache render test now reads `registry_proxy_upstream_hosts` from `group_vars/all.yml` itself, so it
also passes when run from the repository root (where `infra/ansible/ansible.cfg` and its inventory are not loaded).
