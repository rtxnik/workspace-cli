---
bump: patch
---

- **Workspaces, the isolated proxy and the installer fail safely and recover.** Deleting a
  workspace keeps its local files when the provider fails, and restart handles an unknown status.
  The isolated proxy checks the digests of the running recipe and restores an interrupted
  replacement. Xray keeps custom routing, profile errors no longer show credentials, and the
  installer rolls back a failed upgrade.
