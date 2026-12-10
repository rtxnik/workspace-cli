---
bump: patch
---

- **A change to `scripts/ci/` waits for the owner's review.** The CI scripts there, the shell
  suites `scripts/check.sh` runs from it and the govulncheck allowlist are code-owned now, so an
  agent's pull request cannot weaken them and merge by itself. The Go tests stay as they were: the
  gates already stop a pull request that deletes, skips or strips one.
