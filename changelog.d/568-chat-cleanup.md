---
issue: 568
type: feature
section: Added
status: done
title: Console chat session cleanup (remove ended sessions, reap stuck starts and leftover Jobs)
components: [api, ui, ansible]
---
## Summary

Console chat: the starter of an ended session, or an admin, can remove it from the list (**Remove**, **Clear ended**,
`POST /api/sessions/{id}/remove`, `POST /api/sessions/remove-ended`); a list filter All / Live / Ended. The API ends a
session whose pod is not ready after `api.chat.start_timeout_minutes` (default 5, reason `start-failed`) and deletes
the Job of an ended session after `api.chat.reap_grace_minutes` (default 2). See docs/admin.md "Chat session cleanup".
