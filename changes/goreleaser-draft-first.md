---
bump: patch
---

- **A release is published only once all its files are attached.** goreleaser creates each GitHub
  release as a draft, uploads the archives, `checksums.txt`, its minisign signature and the SBOMs,
  then publishes it, as release immutability requires. Its version is now pinned to v2.20.5, so a
  newer goreleaser cannot change that order unnoticed.
