---
bump: patch
---

- **CI uses the latest pinned actions, and Dependabot leaves `gates.yml` alone.** setup-go 7.1.0,
  upload-artifact 7.0.2, goreleaser-action 7.3.0 and sbom-action 0.24.4. `gates.yml` belongs to
  the ai-agents-infra template, so its pins change only through `copier update`.
