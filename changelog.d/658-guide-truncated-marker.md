---
issue: 658
type: fix
section: Fixed
status: done
breaking: false
title: A cut project guide is visible to the agent and in the worker log
components: [worker, operator]
---
## Summary

When the operator cuts `Project.spec.guideAppend` at 8 KiB, or the worker loop cuts the harness guide at 16000 bytes,
the text ends with a `[guide truncated]` line at a line end, and the loop logs a warning. The loop cuts only the end
of the guide (the project section), never the security rules. The operator manifest comment now says that admins
edit Projects with kubectl.
