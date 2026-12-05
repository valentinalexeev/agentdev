---
issue: 413
type: security
section: Security
status: done
title: The console links to forge issues and pull requests only on the configured forge host
components: [ui]
---
## Summary

The console renders an issue or pull request URL from the API as a link only when it is an `http(s)` URL on the
configured forge host of the agent's forge kind. Any other value (`javascript:`, `data:`, `//host`, credentials in the
URL, another host) is shown as text. The UI reads the hosts from `/config.json` (`FORGE_GITEA_URL`, `FORGE_GITHUB_URL`;
Ansible: `forge_public_url`, else `forge_url` for `forge_kind: gitea`, and `github_url`; override `api.ui_forge_gitea_url`).

## Upgrade

1. With an external Gitea whose browser URL differs from `forge_url`, set `forge_public_url` (or
   `api.ui_forge_gitea_url`). Otherwise the issue and pull request links in the console show as text.
