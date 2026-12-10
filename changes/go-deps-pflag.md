---
bump: patch
---

- **Help shows bool flags as `--flag[=true|false]`, the way pflag 1.1.0 does.** The update to
  pflag 1.1.0 (with huh 1.0.1, lipgloss 1.1.1 and golang.org/x/sys) changed how pflag writes bool
  flags, and `ws` help follows pflag row for row. Nothing to do: flags work as before, and
  `--flag=false` is the explicit form the help now points to.
