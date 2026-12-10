#!/usr/bin/env bash
# Change notes (changes/README.md; ADR 0022 of ai-agents-infra). Each PR into main adds
# changes/<slug>.md: its CHANGELOG entry and the part of the version it raises. A release turns the
# notes on `stable` into the next VERSION and its CHANGELOG section, and deletes them; no PR edits
# VERSION or CHANGELOG.md.
# A <tree> is a commit or a tree; without one, the working tree.
#
#   scripts/notes.sh lint [<tree>]            each note is well formed (scripts/check.sh)
#   scripts/notes.sh check <base> <head>      a PR from <base> to <head> adds a note and leaves
#                                             VERSION, CHANGELOG.md and the notes on <base> alone
#                                             (gates, on each PR); NOTE_OPTIONAL=true: no note
#                                             needed (gates: Dependabot's PRs)
#   scripts/notes.sh next [<tree>]            the version the notes make; nothing without notes
#   scripts/notes.sh entries [<tree>]         the notes' entries: major bumps first, then by name
#   scripts/notes.sh apply <version> <date>   in the working tree: the section into CHANGELOG.md,
#                                             <version> into VERSION, the notes deleted
#   scripts/notes.sh section <version> [<tree>]   that section of CHANGELOG.md without its heading:
#                                             the text of the version's GitHub release
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${RELEASE_TREE:-$root}"   # another checkout, as for scripts/release.sh
export LC_ALL=C   # one order of the notes everywhere: the release PR's text is compared at merge
fail() { echo "notes: $*" >&2; exit 1; }
semver='^[0-9]+\.[0-9]+\.[0-9]+$'

# The notes of a tree, one path per line.
names() {
  if [[ -z "$1" ]]; then
    [[ -d changes ]] || return 0
    find changes -mindepth 1 -maxdepth 1 -type f -name '*.md' ! -name README.md | sort
  else
    git ls-tree --name-only "$1" -- changes/ | grep -E '^changes/[^/]+\.md$' | grep -vx changes/README.md || true
  fi
}
show() { if [[ -z "$1" ]]; then cat -- "$2"; else git cat-file blob "$1:$2"; fi; }   # tree path

# One note into n_bump and n_entry, or why not into why.
n_bump="" n_entry="" why=""
parse() {   # tree path
  local text
  n_bump="" n_entry=""
  if ! text="$(show "$1" "$2" 2>/dev/null)"; then why="$2: cannot be read"; return 1; fi
  if [[ ! "${2#changes/}" =~ ^[a-z0-9][a-z0-9._-]*\.md$ ]]; then why="$2: name it changes/<slug>.md, in lower case"; return 1; fi
  if [[ "$text" == *$'\r'* ]]; then why="$2: has Windows line ends"; return 1; fi
  if [[ "$(sed -n 1p <<<"$text")" != --- || "$(sed -n 3p <<<"$text")" != --- ]] ||
     [[ ! "$(sed -n 2p <<<"$text")" =~ ^bump:\ *(patch|minor|major)\ *$ ]]; then
    why="$2: does not start with the three lines ---, bump: patch|minor|major, --- (changes/README.md)"; return 1
  fi
  n_bump="${BASH_REMATCH[1]}"
  n_entry="$(sed '1,3d' <<<"$text" | sed '/[^[:space:]]/,$!d')"   # the front matter and blank lines after it go
  if [[ "$n_entry" != "- "* ]]; then why="$2: its entry is not one list item (- **What changed.** ...)"; return 1; fi
  # Each line after the first starts with two spaces, or is blank: a second item, or a line that
  # leaves the item, would reach CHANGELOG.md as it is (#226).
  if awk 'NR > 1 && /[^[:space:]]/ && !/^  / { bad = 1 } END { exit !bad }' <<<"$n_entry"; then
    why="$2: its entry is not one list item: each line after the first starts with two spaces (changes/README.md)"; return 1
  fi
  if grep -q '^#' <<<"$n_entry"; then why="$2: its entry has a heading; the release writes the version's heading"; return 1; fi
}

cmd_lint() {   # [tree]
  local tree="${1:-}" name other="" bad=0
  # Nothing else lives in changes/: a folder or another kind of file there is a mistake.
  if [[ -z "$tree" ]]; then
    [[ ! -d changes ]] || other="$(find changes -mindepth 1 \( -type d -o ! -name '*.md' \) -print | sort)"
  else
    other="$(git ls-tree "$tree" -- changes/ | awk -F '\t' '$1 !~ / blob / || $2 !~ /\.md$/ { print $2 }')"
  fi
  [[ -z "$other" ]] || { echo "notes: only notes (changes/<slug>.md) and README.md belong in changes/:" $other >&2; bad=1; }
  while read -r name; do
    [[ -n "$name" ]] || continue
    parse "$tree" "$name" || { echo "notes: $why" >&2; bad=1; }
  done < <(names "$tree")
  (( ! bad ))
}

cmd_next() {   # [tree]
  local tree="${1:-}" version name level=0 l ma mi pa
  version="$(show "$tree" VERSION)" || fail "no VERSION in ${tree:-the working tree}"
  [[ "$version" =~ $semver ]] || fail "VERSION '$version' is not X.Y.Z"
  while read -r name; do
    [[ -n "$name" ]] || continue
    parse "$tree" "$name" || fail "$why"
    case "$n_bump" in patch) l=1 ;; minor) l=2 ;; major) l=3 ;; esac
    (( l <= level )) || level=$l
  done < <(names "$tree")
  (( level )) || return 0
  IFS=. read -r ma mi pa <<<"$version"
  case $level in
    1) pa=$((pa + 1)) ;;
    2) mi=$((mi + 1)) pa=0 ;;
    3) ma=$((ma + 1)) mi=0 pa=0 ;;
  esac
  echo "$ma.$mi.$pa"
}

cmd_entries() {   # [tree]
  local tree="${1:-}" level name first=1
  for level in major minor patch; do
    while read -r name; do
      [[ -n "$name" ]] || continue
      parse "$tree" "$name" || fail "$why"
      [[ "$n_bump" == "$level" ]] || continue
      (( first )) || echo
      printf '%s\n' "$n_entry"; first=0
    done < <(names "$tree")
  done
}

cmd_check() {   # base head
  local from changed notes old
  from="$(git merge-base "$1" "$2")" || fail "no merge base of $1 and $2 (a checkout with fetch-depth: 0?)"
  changed="$(git diff --name-only --no-renames "$from" "$2")"
  # The PR that starts a repository's train, the one that adds changes/README.md, may set both
  # (ADR 0031 of ai-agents-infra).
  if git cat-file -e "$from:changes/README.md" 2>/dev/null && grep -qxE 'VERSION|CHANGELOG\.md' <<<"$changed"; then
    fail "this PR edits VERSION or CHANGELOG.md, which the release writes from the change notes: leave both as they are on main and describe the change in changes/<slug>.md (changes/README.md)"
  fi
  # A note on main stays as it is: a release can take it at any moment and deletes it on stable, so
  # an edit on main would conflict with the merge of stable back into main (ADR 0022 of
  # ai-agents-infra).
  old="$(git diff --name-only --no-renames --diff-filter=DMT "$from" "$2" -- changes/ |
    grep -E '^changes/[^/]+\.md$' | grep -vx changes/README.md | paste -sd, - | sed 's/,/, /g' || true)"
  [[ -z "$old" ]] ||
    fail "this PR edits or deletes $old, already on main: a release may take a note on main at any moment and delete it on stable, and an edit after that conflicts with the merge of stable back into main. Leave it as it is and describe this change in a note of its own (changes/README.md); a revert adds one too"
  notes="$(grep -E '^changes/[^/]+\.md$' <<<"$changed" | grep -vx changes/README.md || true)"
  [[ -n "$notes" || "${NOTE_OPTIONAL:-}" == true ]] ||
    fail "this PR has no change note: add changes/<slug>.md with its CHANGELOG entry and its bump (changes/README.md)"
  cmd_lint "$2"
}

cmd_apply() {   # version date
  local version="${1:-}" date="${2:-}" next section name tmp
  [[ "$version" =~ $semver && "$date" =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}$ ]] || fail "usage: notes.sh apply <X.Y.Z> <YYYY-MM-DD>"
  next="$(cmd_next)"
  [[ -n "$next" ]] || fail "no notes in changes/: nothing to release"
  [[ "$next" == "$version" ]] || fail "the notes make $next, not $version"
  [[ "$(head -1 CHANGELOG.md)" == "# Changelog" ]] || fail "CHANGELOG.md does not start with '# Changelog'"
  section="$(printf '## %s — %s\n\n%s' "$version" "$date" "$(cmd_entries)")"
  # The new section goes before the newest one; awk takes it from the environment, as it is.
  tmp="$(mktemp)"
  SECTION="$section" awk '!done && /^## / { print ENVIRON["SECTION"]; print ""; done = 1 } { print }
    END { if (!done) { print ""; print ENVIRON["SECTION"] } }' CHANGELOG.md > "$tmp"
  cat "$tmp" > CHANGELOG.md && rm -f "$tmp"
  echo "$version" > VERSION
  while read -r name; do [[ -z "$name" ]] || rm -- "$name"; done < <(names "")
}

# awk reads CHANGELOG.md to the end. One that stopped after the section broke the pipe from
# `git show` once the file outgrew the pipe's buffer, and with pipefail the release (v0.55.0, 82 KB).
cmd_section() {
  local text
  [[ "$1" =~ $semver ]] || fail "section: '$1' is not a version"
  text="$({ if [[ -n "${2:-}" ]]; then git show "$2:CHANGELOG.md"; else cat CHANGELOG.md; fi; } |
    awk -v v="$1" '/^## / { on = ($2 == v); next } on' | sed '/[^[:space:]]/,$!d')"
  [[ -n "$text" ]] || fail "CHANGELOG.md${2:+ of $2} has no section $1"
  printf '%s\n' "$text"
}

case "${1:-}" in
  lint) shift; [[ $# -le 1 ]] || fail "usage: notes.sh lint [<tree>]"; cmd_lint "$@" ;;
  check) shift; [[ $# -eq 2 ]] || fail "usage: notes.sh check <base> <head>"; cmd_check "$@" ;;
  next) shift; [[ $# -le 1 ]] || fail "usage: notes.sh next [<tree>]"; cmd_next "$@" ;;
  entries) shift; [[ $# -le 1 ]] || fail "usage: notes.sh entries [<tree>]"; cmd_entries "$@" ;;
  apply) shift; [[ $# -eq 2 ]] || fail "usage: notes.sh apply <version> <date>"; cmd_apply "$@" ;;
  section) shift; [[ $# -eq 1 || $# -eq 2 ]] || fail "usage: notes.sh section <version> [<tree>]"; cmd_section "$@" ;;
  *) fail "usage: notes.sh lint|check|next|entries|apply|section (the header of scripts/notes.sh)" ;;
esac
