---
bump: patch
---

- **Dependabot's pull requests pass `gates` without a change note.** The repository follows the
  ai-agents-infra template v0.80.1: `gates` asks Dependabot for no note, and the next release with
  a note takes its updates. Dependabot also leaves `release.yml`, `release-pr.yml` and
  `owner-approval.yml` alone, like `gates.yml`: the template updates their pins.
