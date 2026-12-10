# Change notes

This repository releases by a release train
([ADR 0022](https://github.com/rtxnik/ai-agents-infra/blob/main/docs/adr/0022-the-release-train.md)
and [ADR 0031](https://github.com/rtxnik/ai-agents-infra/blob/main/docs/adr/0031-the-release-train-in-stamped-repositories.md)
of ai-agents-infra): a pull request into `main` merges by itself once its checks pass, and the
owner's merge of the release pull request into `stable` is a release.

Each pull request into `main` adds a note here, `changes/<slug>.md`, best named after its branch.
The note is the change's entry for [CHANGELOG.md](../CHANGELOG.md) and names the part of the
version it raises:

```markdown
---
bump: minor
---

- **What changed, for the people who use this repository.** Why, and what to do now, if anything;
  lines after the first indented by two spaces.
```

- `bump`: `patch` for a fix, `minor` for something new, also for a change that breaks what its
  users do today: its entry says what to do. `major` only on the owner's word.
- The entry is one list item in the CHANGELOG's style, with no headings: the release writes the
  version's heading.

No pull request edits `VERSION`, `CHANGELOG.md` or a note already on `main`, and `gates` fails one
that does: a release may take a note at any moment and deletes it on `stable`, so an edit on `main`
would conflict with the merge back. A PR that changes what such a note says, or reverts its
change, adds a note of its own. A release raises the version by the largest bump among the notes
on `stable`, writes their entries into CHANGELOG.md under the new version and deletes them.
`scripts/notes.sh lint` checks the notes; `scripts/release.sh preview` shows the next release.

Dependabot's pull requests carry no note, and `gates` asks them for none: the next release with a
note takes them. A dependency update that users need now gets its release through a pull request
with a note of its own (`bump: patch`).

Managed by the ai-agents-infra template: change it there and run `copier update`.
