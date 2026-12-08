# Changelog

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
