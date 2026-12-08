# workspace-cli

ws, a Go CLI that manages DevPod workspaces, with transparent proxy support.

## Commands

- Checks: `scripts/check.sh` — `go vet`, the `scripts/ci/*_test.sh` self-tests, `go test -race` and
  `gofmt`, with the Go toolchain that `go.mod` names. The `gates` CI workflow runs the same script.
- CI only (`.github/workflows/ci.yml`): golangci-lint (`make lint`), the 30% coverage threshold,
  the output mutation harness (`make test-mutation`, `make lint-mutation`) and the proxy datapath
  jobs, which need Docker, root and kernel modules. `goreleaser.yml` and `security.yml` run apart.
- Build: `make build` makes the `ws` binary.
- Gates: `prek run --all-files` — file checks and secrets in staged changes; the commit-msg hook
  rejects AI attribution. CI runs both again and scans the pushed commits for secrets.
  After cloning, enable the hooks once: `prek install --hook-type pre-commit --hook-type commit-msg`.
  A test fixture that looks like a secret: allow that pattern narrowly in `.gitleaks.toml` (both
  scans read it); do not edit the gate files, the template manages them.

## Project decisions

- Instructions and tracker: reply to the owner in Russian, write everything in the repository in
  English. Tracker: GitHub Issues, see [tracker](docs/agents/issue-tracker.md).
- Start, delivery and cleanup: the task flow of the base layer (your user-level instructions and
  the skill `orca-worktree`). This repository changes nothing in it.
- Checks: run `scripts/check.sh` and the gates before each commit. The `gates` CI workflow is the
  required check and must pass on the PR head.
- Domain: `GLOSSARY.md` and `docs/adr/`, created by `domain-modeling` only when a term or decision is settled.
- Evidence: in the PR description — what was checked, with commands and results.

## Task workflow

1. Restate the outcome, scope and acceptance checks. Look for existing work before editing.
2. Implement within the scope. Run the affected checks. Review the diff once on three axes
   (Standards, Spec, Risk) with `code-review`, fix blocking findings in one pass, rerun the checks.
3. Deliver by the task flow of the base layer with `ship` (PR body: `pr`). Report with `recap`.

## Gotchas

- Add one line per surprise that the code does not show. Delete lines that stop being true.
- `gofmt` output differs between Go releases: a newer local Go flags files that CI's Go accepts.
  `scripts/check.sh` pins the toolchain of `go.mod`; do not reformat with a newer `gofmt`.
- The `_tooling/mcp` and `_tooling/state` paths in `internal/mcp` and `cmd/vault_*` are inside the
  sibling repository vault-ai, not this one.
