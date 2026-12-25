# Changelog

## 0.13.0 — 2026-12-25

- **`ws agents-update [name...]` updates the agent layer in the DevPod workspaces.** It replaces
  the shell function `agents-update` of dotfiles: `ws` downloads the released `update-all.sh` from
  the `stable` branch of ai-agents-infra through `gh` on every run and hands the terminal over to
  it. Without names it takes every workspace. It needs `gh` signed in, `devpod` and `jq`.

- **`ws` is built with Go 1.26.12, which fixes three vulnerabilities in the standard library.**
  GO-2026-7049 (HTTP/2 connections through an HTTPS proxy), GO-2026-7051 and GO-2026-7052
  (excessive CPU use) are in the `net/http` code that `ws` calls, and the `govulncheck` CI job
  failed on them. Nothing to do. To build `ws` from source, use Go 1.26.12 or newer.

## 0.12.1 — 2026-12-10

- **CI uses the latest pinned actions, and Dependabot leaves `gates.yml` alone.** setup-go 7.1.0,
  upload-artifact 7.0.2, goreleaser-action 7.3.0 and sbom-action 0.24.4. `gates.yml` belongs to
  the ai-agents-infra template, so its pins change only through `copier update`.

- **Help shows bool flags as `--flag[=true|false]`, the way pflag 1.1.0 does.** The update to
  pflag 1.1.0 (with huh 1.0.1, lipgloss 1.1.1 and golang.org/x/sys) changed how pflag writes bool
  flags, and `ws` help follows pflag row for row. Nothing to do: flags work as before, and
  `--flag=false` is the explicit form the help now points to.

- **The release config uses `archives.formats` instead of the deprecated `archives.format`.**
  `goreleaser check` no longer warns; the release archives stay the same.

- **A change to `scripts/ci/` waits for the owner's review.** The CI scripts there, the shell
  suites `scripts/check.sh` runs from it and the govulncheck allowlist are code-owned now, so an
  agent's pull request cannot weaken them and merge by itself. The Go tests stay as they were: the
  gates already stop a pull request that deletes, skips or strips one.

- **Dependabot's pull requests pass `gates` without a change note.** The repository follows the
  ai-agents-infra template v0.80.1: `gates` asks Dependabot for no note, and the next release with
  a note takes its updates. Dependabot also leaves `release.yml`, `release-pr.yml` and
  `owner-approval.yml` alone, like `gates.yml`: the template updates their pins.

## 0.12.0 — 2026-12-08

- **The isolated proxy requires the updated DevPod guards of dotfiles.** `ws` checks the guards
  against the digests it carries, so older dotfiles fail that check: update dotfiles
  (rtxnik/dotfiles#55) together with this release.

- **`ws vault` is gone, and `ws status` no longer reports on vault-ai.** The Vault integration was
  retired; `ws status` now reports on workspace-cli and dotfiles. Drop `ws vault` from your
  scripts.

- **Workspaces, the isolated proxy and the installer fail safely and recover.** Deleting a
  workspace keeps its local files when the provider fails, and restart handles an unknown status.
  The isolated proxy checks the digests of the running recipe and restores an interrupted
  replacement. Xray keeps custom routing, profile errors no longer show credentials, and the
  installer rolls back a failed upgrade.

- **A release is published only once all its files are attached.** goreleaser creates each GitHub
  release as a draft, uploads the archives, `checksums.txt`, its minisign signature and the SBOMs,
  then publishes it, as release immutability requires. Its version is now pinned to v2.20.5, so a
  newer goreleaser cannot change that order unnoticed.

- **Releases come from a release train.** Each GitHub release is titled with its tag, and its text
  is that version's section of CHANGELOG.md. The binaries, `checksums.txt`, its minisign signature
  and the SBOMs stay as before.

## 0.11.0 and earlier

The GitHub releases of this repository, from before its release train.
