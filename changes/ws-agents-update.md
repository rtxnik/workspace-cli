---
bump: minor
---

- **`ws agents-update [name...]` updates the agent layer in the DevPod workspaces.** It replaces
  the shell function `agents-update` of dotfiles: `ws` downloads the released `update-all.sh` from
  the `stable` branch of ai-agents-infra through `gh` on every run and hands the terminal over to
  it. Without names it takes every workspace. It needs `gh` signed in, `devpod` and `jq`.
