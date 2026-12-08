---
bump: minor
---

- **The isolated proxy requires the updated DevPod guards of dotfiles.** `ws` checks the guards
  against the digests it carries, so older dotfiles fail that check: update dotfiles
  (rtxnik/dotfiles#55) together with this release.
