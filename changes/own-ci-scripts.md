---
bump: patch
---

- **A change to `scripts/ci/` waits for the owner's review.** The CI scripts, the suites
  `scripts/check.sh` runs and the govulncheck allowlist are code-owned now, so an agent's pull
  request cannot weaken them and merge by itself.
