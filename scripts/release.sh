#!/usr/bin/env bash
# The release train (ADR 0022 and ADR 0031 of ai-agents-infra). Pull requests merge into main by
# themselves; a release is the owner's merge of the release pull request, which takes main into
# stable. This script writes that pull request and its check `release`, and makes the release. In
# CI the job publish runs the copy of the newest release tag, as the app synopra-release: agents can
# edit a pull request's description, but only that app can write the check, and stable takes a
# merge only once the check is there for main's newest commit. The check also carries the manifest
# of that release, and the job releases only a merge that makes the same. The job state runs
# stable's own copy, without the key. Each run also checks every release of the train against its
# record, its tag on stable and CHANGELOG.md at that tag, and makes a GitHub release that is missing
# where the release app publishes them (check_releases). The repository's settings, who publishes
# its GitHub releases and its brakes, are in .github/release.conf.
#
#   scripts/release.sh preview             the next release: origin/main merged into origin/stable
#   scripts/release.sh text <base> <head>  for merging <head> into <base>: the PR's title, the
#                                          check's title, a blank line, then the text; exit 2: they
#                                          conflict, exit 3: no change notes, nothing to release
#   scripts/release.sh ci state|publish|finalize   the jobs of .github/workflows/release.yml; nowhere else
#
# RELEASE_TREE=<checkout> works on another checkout of the repository: there the release job runs
# the scripts of the newest release tag on the candidate's tree (ADR 0022 of ai-agents-infra,
# revision H1).
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${RELEASE_TREE:-$root}"
export LC_ALL=C   # one order of files and notes on every run
fail() { echo "release: $*" >&2; exit 1; }
notes() { "$root/scripts/notes.sh" "$@"; }
api="${GITHUB_API_URL:-https://api.github.com}"
check="release"   # the check of the release app, required on stable (release-setup.sh of ai-agents-infra)

# The repository's settings, from the tree of these scripts: in the release job, the release tag's.
# publisher: app, the release job makes each GitHub release, or workflow, a workflow of the
# repository makes it on the tag's push. brakes: what keeps agents in check. The release names each
# of these files that it changes, so the owner reads those diffs first, and lists every other
# changed file apart. A file belongs to the first class that names it; a name that ends in / names
# every file in that folder.
conf="$root/.github/release.conf"
[[ -f "$conf" ]] || fail "no $conf, the settings of the release train (ADR 0031 of ai-agents-infra)"
publisher="$(sed -n 's/^publisher=//p' "$conf")"
[[ "$publisher" == app || "$publisher" == workflow ]] || fail "$conf: publisher is '$publisher', not app or workflow"
mapfile -t brakes < <(sed -n 's/^brake=//p' "$conf")
(( ${#brakes[@]} )) || fail "$conf has no line brake=<class>|<names>"

repo_slug() {   # owner/name, as GitHub spells it in CI
  local u
  if [[ -n "${GITHUB_REPOSITORY:-}" ]]; then echo "$GITHUB_REPOSITORY"; return; fi
  u="$(git remote get-url origin)"; u="${u%.git}"; echo "${u#*github.com[:/]}"
}

# What the merge of <head> into <base> releases, which the owner's merge makes: into the caller's
# base head tree last version entries changed. Exit 2: they conflict; 3: no change notes.
facts() {   # base head
  base="$(git rev-parse -q --verify "$1^{commit}")" || { echo "release: no commit $1" >&2; return 1; }
  head="$(git rev-parse -q --verify "$2^{commit}")" || { echo "release: no commit $2" >&2; return 1; }
  ! git merge-base --is-ancestor "$head" "$base" || return 3   # <base> has all of it already
  tree="$(git merge-tree --write-tree --no-messages "$base" "$head" 2>/dev/null)" || return 2
  last="$(git cat-file blob "$base:VERSION")" || return 1
  git rev-parse -q --verify "refs/tags/v$last^{commit}" >/dev/null ||
    { echo "release: no tag v$last, the release $1 is on (git fetch --tags)" >&2; return 1; }
  version="$(notes next "$tree")" || return 1
  [[ -n "$version" ]] || return 3
  entries="$(notes entries "$tree")" || return 1
  # -z: each name as it is. Without it git quotes a name with unusual characters, and no name of
  # the brakes matches a quoted name.
  changed="$(git diff --name-only -z --no-renames "v$last" "$tree" | tr '\0' '\n'; exit "${PIPESTATUS[0]}")" || return 1
}

# The manifest of that release, which the check `release` carries: the job releases a merge only
# when it makes the same (merged_release), so the owner's merge releases what the owner read.
manifest() {   # base head
  local base head tree last version entries changed
  facts "$1" "$2" || return
  printf 'manifest: base=%s head=%s version=%s digest=%s\n' "$base" "$head" "$version" \
    "$(printf '%s\n%s\n' "$entries" "$changed" | sha256sum | cut -d' ' -f1)"
}

# GitHub takes at most 65,536 characters for a pull request's description and 65,535 for a check's
# summary, and one release can change thousands of files (#219). So each list names its first $cap
# items and counts the rest, which the link to the diff shows; names so long that the lists would
# pass $lists bytes leave the counts alone. The changes come whole, as many as fit in $room bytes
# with the rest of the text; the others stay in changes/ until the release.
cap=50 lists=40000 room=60000
add() { local s; printf -v s "$@"; text+="$s"; }   # printf onto the text that render writes
fit() {   # room: the change notes' entries on stdin, whole and in order while they fit, then how many more
  awk -v room="$1" '
    function put() { if (!more && used + length(e) <= room) { printf "%s", e; used += length(e) } else if (e != "") more++; e = "" }
    /^- / { put() }
    { e = e $0 "\n" }
    END { put(); if (more) printf "- and %d more, in `changes/` on `main`\n", more }'
}

# Every word comes from git: the merge of <head> into <base>, its change notes, the pull requests
# it brings and the files it changes since the release <base> is on. What git says comes first;
# the change notes, which agents write, come last.
render() {   # base head
  local base head tree last version entries changed i j f p list="" names="" others="" n=0 merged m count text="" tail
  local -a ps=() pat=() class=() hits=() k=()
  facts "$1" "$2" || return
  for i in "${!brakes[@]}"; do
    read -ra ps <<<"${brakes[i]#*|}"
    for j in "${ps[@]}"; do pat+=("$j"); class+=("$i"); done
  done
  while IFS= read -r f; do
    [[ -n "$f" ]] || continue
    for j in "${!pat[@]}"; do
      p="${pat[j]}"
      if [[ "$f" == "$p" || ( "$p" == */ && "$f" == "$p"* ) ]]; then
        i="${class[j]}"; k[i]=$(( ${k[i]:-0} + 1 ))
        (( k[i] > cap )) || hits[i]+="${hits[i]:+, }\`$f\`"
        continue 2
      fi
    done
    [[ "$f" =~ ^changes/[^/]+\.md$ ]] || { n=$((n + 1)); (( n > cap )) || others+="- \`$f\`"$'\n'; }   # a note is in Changes
  done <<<"$changed"
  (( n <= cap )) || others+="- and $((n - cap)) more"$'\n'
  for i in "${!brakes[@]}"; do
    [[ -n "${hits[i]:-}" ]] || continue
    (( k[i] <= cap )) || hits[i]+=", and $((k[i] - cap)) more"
    list+="- **${brakes[i]%%|*}:** ${hits[i]}"$'\n'; names+="${names:+, }${brakes[i]%%|*}"
  done
  # Their subjects, which agents write: a < goes as &lt;, so none opens HTML that hides the rest.
  merged="$(git log --first-parent --format=%s "v$last..$head" | grep -vxE 'chore\(release\): merge v[0-9.]+ into main' |
    sed -e 's/</\&lt;/g' -e 's/^/- /' || true)"
  m="$(grep -c . <<<"$merged" || true)"
  (( m <= cap )) || merged="$(head -n "$cap" <<<"$merged")"$'\n'"- and $((m - cap)) more"
  if (( ${#list} + ${#merged} + ${#others} > lists )); then   # names too long to list: the counts alone
    list=""
    for i in "${!brakes[@]}"; do (( ! ${k[i]:-0} )) || list+="- **${brakes[i]%%|*}:** ${k[i]} file(s)"$'\n'; done
    merged="${merged:+- $m pull request(s)}" others="- $n file(s)"$'\n'
  fi
  add 'Release v%s\n' "$version"
  if [[ -n "$names" ]]; then add 'v%s; brakes change: %s\n\n' "$version" "$names"; else add 'v%s; no brakes change\n\n' "$version"; fi
  add 'Merge this pull request to release **v%s**. The release job then writes its CHANGELOG section and tags it.\n\n' "$version"
  if [[ -n "$list" ]]; then
    add '### Brakes\n\nThese files of the brakes change since v%s; read their diffs first:\n\n%s\n' "$last" "$list"
  else
    add '### Brakes\n\nNo file of the brakes changes since v%s.\n\n' "$last"
  fi
  if [[ -n "$merged" ]]; then
    add '### Merged pull requests\n\nOn `main` since v%s:\n\n%s\n\n' "$last" "$merged"
  else
    add '### Merged pull requests\n\nNone on `main` since v%s.\n\n' "$last"
  fi
  if (( n )); then
    count="$n files"; (( n > 1 )) || count="1 file"
    add '### Other changed files\n\n<details>\n<summary>%s outside the brakes</summary>\n\n%s\n</details>\n\n' "$count" "$others"
  else
    add '### Other changed files\n\nNone since v%s.\n\n' "$last"
  fi
  add '### Changes\n\n'
  printf -v tail -- '\n\n---\n\nWritten by `scripts/release.sh` for `main` at `%s` merged into `stable` at `%s` ([the diff since v%s](https://github.com/%s/compare/v%s...%s)). The check **%s** of this pull request carries the same text, and only the release app can write it: where the two differ, the check is right.\n' \
    "${head:0:12}" "${base:0:12}" "$last" "$(repo_slug)" "$last" "$head" "$check"
  printf '%s%s%s' "$text" "$(fit $((room - ${#text} - ${#tail})) <<<"$entries")" "$tail"
}

cmd_preview() {
  local out rc=0
  git fetch -q --tags origin '+refs/heads/main:refs/remotes/origin/main' '+refs/heads/stable:refs/remotes/origin/stable' 2>/dev/null ||
    fail "cannot fetch main and stable from origin (no stable yet? release-setup.sh of ai-agents-infra)"
  out="$(render origin/stable origin/main)" || rc=$?
  case $rc in
    0) printf '%s\n' "$out" ;;
    2) fail "main does not merge into stable cleanly" ;;
    3) echo "release: main has no change notes that stable lacks: nothing to release" ;;
    *) exit "$rc" ;;
  esac
}

# ---- CI: .github/workflows/release.yml, as the app synopra-release ---------------------------------

b64url() { openssl base64 -A | tr '+/' '-_' | tr -d '='; }
call() {   # method path bearer [json]: GitHub's answer; fails on an HTTP error
  local out code
  out="$(curl -sS --max-time 30 -X "$1" -H 'Accept: application/vnd.github+json' -H 'X-GitHub-Api-Version: 2022-11-28' \
    -H @<(printf 'Authorization: Bearer %s\n' "$3") ${4:+--data "$4"} -w '\n%{http_code}' "$api$2")" || return 1
  code="${out##*$'\n'}"; printf '%s\n' "${out%$'\n'*}"
  [[ "$code" == 2* ]]
}

# A token of the release app for this repository alone, into GH_TOKEN; git fetches and pushes with
# it, and commits and tags as the app's bot. The key reaches openssl through a pipe, never a file.
app_login() {
  local now head claims sig jwt out inst slug id perms
  [[ "${GITHUB_ACTIONS:-}" == true ]] || fail "'ci' runs only in .github/workflows/release.yml"
  [[ "${RELEASE_APP_ID:-}" =~ ^[0-9]+$ ]] || fail "the environment release has no variable RELEASE_APP_ID (release-setup.sh of ai-agents-infra)"
  [[ -n "${RELEASE_APP_KEY:-}" ]] || fail "the environment release has no secret RELEASE_APP_KEY (docs/services.md of ai-agents-infra, Release app)"
  now="$(date +%s)"
  head="$(printf '%s' '{"alg":"RS256","typ":"JWT"}' | b64url)"
  claims="$(printf '{"iat":%s,"exp":%s,"iss":%s}' "$((now - 60))" "$((now + 540))" "$RELEASE_APP_ID" | b64url)"
  sig="$(printf '%s.%s' "$head" "$claims" | openssl dgst -sha256 -sign <(printf '%s\n' "$RELEASE_APP_KEY" | tr -d '\r') 2>/dev/null | b64url)" || sig=""
  [[ -n "$sig" ]] || fail "openssl cannot sign with RELEASE_APP_KEY: paste the whole .pem file into the secret"
  jwt="$head.$claims.$sig"
  out="$(call GET "/repos/$GITHUB_REPOSITORY/installation" "$jwt")" ||
    fail "the app RELEASE_APP_ID is not installed on $GITHUB_REPOSITORY, or RELEASE_APP_KEY is not its key: $out"
  inst="$(jq -r .id <<<"$out")"
  slug="$(call GET /app "$jwt" | jq -r .slug)" || fail "GitHub does not show the app RELEASE_APP_ID"
  # Each step asks for what it does alone (RELEASE_TOKEN_PERMISSIONS, as GitHub names them).
  perms="$(jq -c . <<<"${RELEASE_TOKEN_PERMISSIONS:-null}")" || fail "RELEASE_TOKEN_PERMISSIONS is no JSON"
  out="$(call POST "/app/installations/$inst/access_tokens" "$jwt" "$(jq -nc --arg r "${GITHUB_REPOSITORY#*/}" --argjson p "$perms" \
    '{repositories: [$r]} + (if $p == null then {} else {permissions: $p} end)')")" ||
    fail "no token for the app's installation $inst: $out"
  GH_TOKEN="$(jq -r .token <<<"$out")"; export GH_TOKEN
  echo "::add-mask::$GH_TOKEN"
  id="$(gh api "users/$slug%5Bbot%5D" --jq .id)"
  bot="${slug}[bot]"
  export GIT_AUTHOR_NAME="$bot" GIT_AUTHOR_EMAIL="${id}+${slug}[bot]@users.noreply.github.com"
  export GIT_COMMITTER_NAME="$GIT_AUTHOR_NAME" GIT_COMMITTER_EMAIL="$GIT_AUTHOR_EMAIL"
  git_auth
}

# git fetches and pushes with GH_TOKEN: the checkout kept no credentials (persist-credentials: false).
git_auth() {
  export GIT_CONFIG_COUNT=2 GIT_CONFIG_KEY_0=credential.helper GIT_CONFIG_VALUE_0='' GIT_CONFIG_KEY_1=credential.helper
  # shellcheck disable=SC2016 # git's helper expands it when it runs
  export GIT_CONFIG_VALUE_1='!f() { test "$1" = get && echo username=x-access-token && echo "password=$GH_TOKEN"; }; f'
}

fetch() { git fetch -q --tags origin '+refs/heads/main:refs/remotes/origin/main' '+refs/heads/stable:refs/remotes/origin/stable'; }
normal() { tr -d '\r' | sed -e 's/[[:space:]]*$//'; }

# The release pull request that <sha> merged, as JSON in pr. Exit 1: GitHub did not answer; 2: <sha>
# is no merge of a release pull request, as stable is before its first release (release-setup.sh).
why="" pr="" p1="" p2=""
release_pr() {   # sha
  local sha="$1" more
  why="" pr=""
  read -r p1 p2 more < <(git rev-list --parents -n 1 "$sha" | cut -d' ' -f2-) || true
  if [[ -z "${p2:-}" || -n "${more:-}" ]]; then why="${sha:0:12} on stable is not a merge of two commits"; return 2; fi
  pr="$(gh api "repos/$GITHUB_REPOSITORY/commits/$sha/pulls" --jq "[.[] | select(.merge_commit_sha == \"$sha\"
    and .base.ref == \"stable\" and .head.ref == \"main\" and .head.repo.full_name == \"$GITHUB_REPOSITORY\")] | first // empty")" ||
    { why="GitHub did not say which pull request ${sha:0:12} merged"; return 1; }
  if [[ -z "$pr" ]]; then why="${sha:0:12} on stable is not the merge of a release pull request"; return 2; fi
}

# Is <sha> the owner's merge of a release pull request, exactly as its check described it? Only
# then is it a release: GitHub's merge is the one git makes, and the manifest of the check is the
# one this merge makes, so neither a move of stable nor other scripts changed what the owner read.
# Exit 1: a merge of a release pull request that is not one (why in why, also as a comment on it,
# once), or GitHub did not answer; 2: no merge of a release pull request at all.
merged_release() {   # sha
  local sha="$1" n got want said
  release_pr "$sha" || return
  n="$(jq -r .number <<<"$pr")"
  got="$(gh api "repos/$GITHUB_REPOSITORY/commits/$p2/check-runs?check_name=$check&app_id=$RELEASE_APP_ID&filter=latest" \
    --jq '[.check_runs[] | select(.conclusion == "success")] | if length == 0 then "none" else (first | .output.text // "") end')" ||
    { why="GitHub did not show the checks of ${p2:0:12}"; return 1; }
  if [[ "$got" == none ]]; then
    why="main's commit ${p2:0:12}, which #$n merged, has no passed check $check of the release app"
  elif [[ "$(git rev-parse "$sha^{tree}")" != "$(git merge-tree --write-tree --no-messages "$p1" "$p2" 2>/dev/null)" ]]; then
    why="GitHub's merge of #$n is not the merge git makes of ${p2:0:12} into ${p1:0:12}, which its check describes"
  elif ! want="$(manifest "$p1" "$p2")"; then
    why="cannot work out what the merge of ${p2:0:12} into ${p1:0:12} releases"; return 1
  elif [[ "$(normal <<<"$got")" != "$want" ]]; then
    why="its check \`$check\` describes another release than this merge makes: $(differs "$got" "$want")"
  else
    echo "release: #$n merged the release its check describes, $want"
    return 0
  fi
  said="$(gh api "repos/$GITHUB_REPOSITORY/issues/$n/comments?per_page=100" \
    --jq "[.[] | select(.user.login == \"$bot\" and (.body | startswith(\"Not released: \")))] | length")" || said=0
  (( said )) || gh api "repos/$GITHUB_REPOSITORY/issues/$n/comments" \
    -f body="Not released: $why. A fresh release pull request follows the next merge into main; merge that one." >/dev/null || true
  return 1
}

# What the manifest of a check says otherwise than the one a merge makes, in words.
differs() {   # check merge
  local k a b out=""
  [[ "$1" == "manifest: "* ]] || { echo "the check carries no manifest, so scripts older than the release tag's wrote it"; return; }
  for k in base head version digest; do
    a="$(sed -nE "s/.* $k=([^ ]+).*/\1/p" <<<"$1")" b="$(sed -nE "s/.* $k=([^ ]+).*/\1/p" <<<"$2")"
    [[ "$a" == "$b" ]] || out+="${out:+; }$k ${a:0:12} in the check, ${b:0:12} in the merge"
  done
  echo "${out:-another manifest}"
}

# stable's newest commit into main, until main has it; retried while PRs merge into main meanwhile.
back_merge() {   # tip version
  local try
  for try in 1 2 3 4 5; do
    git fetch -q origin '+refs/heads/main:refs/remotes/origin/main'
    ! git merge-base --is-ancestor "$1" origin/main || return 0
    git checkout -q --detach origin/main
    if ! git merge -q --no-ff -m "chore(release): merge v$2 into main" "$1"; then
      git merge --abort || true
      why="stable (${1:0:12}) does not merge into main cleanly: the README of ai-agents-infra, Releases, When a release stops halfway"; return 1
    fi
    if git push -q origin HEAD:refs/heads/main; then echo "release: merged stable into main"; return 0; fi
    sleep $((try * 3))
  done
  why="the merge of stable into main did not reach main in five tries"; return 1
}

# The release pull request and its check, for main as it is now; closed when main has nothing to
# release.
pull_request() {
  local text rc=0 open title summary body base head now pin
  fetch
  base="$(git rev-parse origin/stable)" head="$(git rev-parse origin/main)"
  open="$(gh api "repos/$GITHUB_REPOSITORY/pulls?state=open&base=stable&head=${GITHUB_REPOSITORY%%/*}:main" --jq '.[0].number // empty')"
  text="$(render "$base" "$head")" || rc=$?
  case $rc in
    0) ;;
    3) if [[ -n "$open" ]]; then
         gh pr close "$open" -R "$GITHUB_REPOSITORY" --comment "Closed: main has no change notes that stable lacks, so there is nothing to release."
       fi
       return 0 ;;
    2) fail "main does not merge into stable cleanly, so the release pull request cannot be merged (the README of ai-agents-infra, Releases)" ;;
    *) fail "cannot write the release pull request" ;;
  esac
  title="$(sed -n 1p <<<"$text")" summary="$(sed -n 2p <<<"$text")" body="$(sed 1,3d <<<"$text")"
  pin="$(manifest "$base" "$head")" || fail "cannot write the manifest of the release"
  if [[ -z "$open" ]]; then
    if ! open="$(gh api "repos/$GITHUB_REPOSITORY/pulls" -f title="$title" -f head=main -f base=stable -f body="$body" --jq .number)"; then
      # Another run opened it meanwhile: GitHub keeps one open pull request from main into stable.
      open="$(gh api "repos/$GITHUB_REPOSITORY/pulls?state=open&base=stable&head=${GITHUB_REPOSITORY%%/*}:main" --jq '.[0].number // empty')"
      [[ -n "$open" ]] || fail "cannot open the release pull request"
    else
      echo "release: opened #$open"
    fi
  fi
  now="$(gh api "repos/$GITHUB_REPOSITORY/pulls/$open" --jq '.title + "\n" + (.body // "")')"
  if [[ "$(normal <<<"$now")" != "$(printf '%s\n%s' "$title" "$body" | normal)" ]]; then
    gh api -X PATCH "repos/$GITHUB_REPOSITORY/pulls/$open" -f title="$title" -f body="$body" >/dev/null
  fi
  # The check: the same text, and the manifest as its details, on main's newest commit, once.
  now="$(gh api "repos/$GITHUB_REPOSITORY/commits/$head/check-runs?check_name=$check&app_id=$RELEASE_APP_ID&filter=latest" \
    --jq '[.check_runs[] | select(.conclusion == "success") | .output.title + "\n" + (.output.summary // "") + "\n" + (.output.text // "")] | first // ""')"
  if [[ "$(normal <<<"$now")" != "$(printf '%s\n%s\n%s' "$summary" "$body" "$pin" | normal)" ]]; then
    jq -n --arg n "$check" --arg h "$head" --arg t "$summary" --arg s "$body" --arg m "$pin" \
      '{name: $n, head_sha: $h, status: "completed", conclusion: "success", output: {title: $t, summary: $s, text: $m}}' |
      gh api "repos/$GITHUB_REPOSITORY/check-runs" --input - >/dev/null
    echo "release: #$open and its check describe main at ${head:0:12}: $summary"
  fi
}

# After a release, or whenever a run finds one half done: the tag, and stable merged into main; the
# GitHub release follows in check_releases. Failed holds whether a part failed, and why says which;
# stuck, that stable is in a state no run mends, so the run checks the releases and stops there.
failed=0 stuck=0
release_done() {
  local tip version tagged
  fetch
  tip="$(git rev-parse origin/stable)"
  version="$(git cat-file blob "$tip:VERSION")"
  tagged="$(git rev-parse -q --verify "refs/tags/v$version^{commit}" || true)"
  if [[ -z "$tagged" ]]; then
    if [[ "$(git log -1 --format=%s "$tip")" != "chore(release): v$version" ]]; then
      failed=1 stuck=1; why="${why:+$why; }stable is at ${tip:0:12} with VERSION $version, which is neither tagged nor a release commit"
      return 0
    fi
    git tag -a "v$version" -m "v$version" "$tip"
    git push -q origin "refs/tags/v$version"
    tagged="$tip"; echo "release: tagged ${tip:0:12} as v$version"
  fi
  if ! git merge-base --is-ancestor "$tagged" "$tip"; then
    failed=1 stuck=1; why="${why:+$why; }tag v$version (${tagged:0:12}) is not on stable"; return 0
  fi
  # Only a release goes back into main: a commit on stable that is not one is not the owner's word.
  if [[ "$tagged" == "$tip" ]]; then back_merge "$tip" "$version" || failed=1; fi
}

# The release tags of the train, oldest first: the vX.Y.Z tags that the release app made, the one
# writer of tags once release-setup.sh of ai-agents-infra has run. Tags from before the train are
# not.
train_tags() {
  git for-each-ref --format='%(taggername)%09%(refname:short)' refs/tags |
    awk -F'\t' -v b="$bot" '$1 == b && $2 ~ /^v[0-9]+\.[0-9]+\.[0-9]+$/ { print $2 }' | sort -V
}

# Every release of the train against its record (ADR 0022 of ai-agents-infra): the tag on a release
# commit of stable and merged into main, and a GitHub release made from the tag's CHANGELOG section
# by its publisher: the release app, or with publisher=workflow the repository's workflow on the
# tag's push, as github-actions[bot]. Any writer of contents can make or change a GitHub release, so
# this finds such a release; it cannot prevent one. A missing GitHub release the release app makes,
# for a tag on stable alone; the workflow's may still be on its way for the newest tag, missing or a
# draft, until a run of the tag's push fails. Each other difference goes into the job summary, and
# the run fails at its end until there is none. The release pull request still follows: a step that
# failed on every run would hold it (v0.55.0).
check_releases() {
  local list tags first newest tag author v rel section runs off="" n by="$bot" owner="${GITHUB_REPOSITORY%%/*}"
  [[ "$publisher" == app ]] || by="github-actions[bot]"
  list="$(gh api --paginate "repos/$GITHUB_REPOSITORY/releases?per_page=100" --jq \
    '.[] | {tag: .tag_name, author: .author.login, name: (.name // ""), body: (.body // ""), draft, prerelease}' | jq -sc .)" ||
    { failed=1; why="${why:+$why; }GitHub did not list the GitHub releases"; return 0; }
  tags="$(train_tags)"; first="$(head -n 1 <<<"$tags")"; newest="$(tail -n 1 <<<"$tags")"
  while IFS= read -r tag; do
    [[ -n "$tag" ]] || continue
    v="${tag#v}"
    if [[ "$(git log -1 --format=%s "$tag^{commit}")" != "chore(release): $tag" ]] ||
       ! git merge-base --is-ancestor "$tag^{commit}" origin/stable; then
      off+="- \`$tag\`: the tag is not on a release commit of \`stable\`"$'\n'; continue
    fi
    git merge-base --is-ancestor "$tag^{commit}" origin/main || off+="- \`$tag\`: not merged into \`main\`"$'\n'
    if ! section="$(notes section "$v" "$tag")"; then
      off+="- \`$tag\`: CHANGELOG.md at the tag has no section $v"$'\n'; continue
    fi
    rel="$(jq -c --arg t "$tag" 'first(.[] | select(.tag == $t)) // empty' <<<"$list")"
    if [[ "$publisher" == workflow && "$tag" == "$newest" && ( -z "$rel" || "$(jq -r .draft <<<"$rel")" == true ) ]]; then
      # On its way, unless a run of the tag's push failed (#223). Only the job's own token, RUNS_TOKEN,
      # may list the runs: the release app has no actions: read. Unlisted runs leave it unknown, so
      # the run fails until GitHub lists them.
      if ! runs="$(GH_TOKEN="${RUNS_TOKEN:-}" gh api "repos/$GITHUB_REPOSITORY/actions/runs?event=push&head_sha=$(git rev-parse "$tag^{commit}")" \
          --jq "[.workflow_runs[] | select(.head_branch == \"$tag\" and .status == \"completed\" and .conclusion != \"success\"
            and .conclusion != \"skipped\" and .conclusion != \"neutral\") | .html_url] | join(\" \")")"; then
        off+="- \`$tag\`: no published GitHub release, and GitHub did not list the runs of its tag (the log)"$'\n'; continue
      fi
      if [[ -n "$runs" ]]; then
        off+="- \`$tag\`: no published GitHub release, and the run of its tag failed: $runs"$'\n'; continue
      fi
      echo "release: $tag has no published GitHub release yet: the workflow on its tag publishes it"; continue
    fi
    if [[ -z "$rel" && "$publisher" == workflow ]]; then
      off+="- \`$tag\`: no GitHub release, which the workflow on its tag publishes (the log of its run)"$'\n'; continue
    fi
    if [[ -z "$rel" ]]; then
      printf '%s\n' "$section" > "$RUNNER_TEMP/release-notes.md"
      if gh release create "$tag" -R "$GITHUB_REPOSITORY" --verify-tag --title "$tag" --notes-file "$RUNNER_TEMP/release-notes.md" </dev/null; then
        echo "release: made the GitHub release $tag"
      else
        off+="- \`$tag\`: no GitHub release, and making one failed (the log)"$'\n'
      fi
      continue
    fi
    author="$(jq -r .author <<<"$rel")"
    [[ "$author" == "$by" || ( "$tag" == "$first" && "$author" == "$owner" ) ]] ||
      off+="- \`$tag\`: the GitHub release is by $author, not by $by"$'\n'
    [[ "$(jq -r '"\(.name) \(.draft) \(.prerelease)"' <<<"$rel")" == "$tag false false" ]] ||
      off+="- \`$tag\`: the GitHub release is not titled $tag, or is a draft or a pre-release"$'\n'
    [[ "$(jq -r .body <<<"$rel" | normal)" == "$(normal <<<"$section")" ]] ||
      off+="- \`$tag\`: the text of the GitHub release is not the tag's CHANGELOG section"$'\n'
  done <<<"$tags"
  # Any other GitHub release: one of a tag from before the train, by the owner or by a workflow of
  # the repository, is the repository's history and stays.
  while IFS=$'\t' read -r tag author; do
    if [[ -z "$tag" ]] || grep -qxF -- "$tag" <<<"$tags"; then continue; fi
    if git rev-parse -q --verify "refs/tags/$tag" >/dev/null && [[ "$author" == "$owner" || "$author" == "github-actions[bot]" ]]; then
      continue
    fi
    off+="- \`$tag\`: a GitHub release of no release of the train"$'\n'
  done < <(jq -r '.[] | [.tag, .author] | @tsv' <<<"$list")
  [[ -n "$off" ]] || return 0
  printf '### Releases that differ from their record\n\nThe record of a release is its tag on `stable` and CHANGELOG.md at that tag; the GitHub release is a copy (ADR 0022 of ai-agents-infra, whose README, Releases, says what to do).\n\n%s' "$off" \
    >> "${GITHUB_STEP_SUMMARY:-/dev/null}"
  sed 's/^- /release: /' <<<"${off%$'\n'}" >&2
  n="$(grep -c . <<<"$off")"
  failed=1; why="${why:+$why; }$n difference(s) between the releases and their record: the job summary lists them"
}

# What a run left undone, every release against its record, then the release pull request for main
# as it is now, unless stable is stuck.
finalize() {
  release_done
  check_releases
  (( stuck )) || pull_request
  (( ! failed )) || fail "$why"
}

# Job state, without the key and with the workflow's own token: is this run's commit a release to
# test? Stable's newest commit, with change notes, merged from main by a release pull request. The
# release job checks the rest with the key (merged_release) before it publishes.
ci_state() {
  local version rc=0
  [[ "${GITHUB_ACTIONS:-}" == true ]] || fail "'ci' runs only in .github/workflows/release.yml"
  [[ -n "${GH_TOKEN:-}" ]] || fail "job state has no GH_TOKEN, the workflow's own token"
  git_auth; fetch
  version="$(notes next "$GITHUB_SHA")"
  if [[ -n "$version" && "$GITHUB_SHA" == "$(git rev-parse origin/stable)" ]]; then
    release_pr "$GITHUB_SHA" || rc=$?
    if (( rc == 0 )); then
      echo "publish=true" >> "$GITHUB_OUTPUT"
      echo "release: ${GITHUB_SHA:0:12} merged the release pull request #$(jq -r .number <<<"$pr"): gates, then v$version"
      return 0
    fi
    (( rc != 1 )) || fail "$why"
  fi
  echo "publish=false" >> "$GITHUB_OUTPUT"
  echo "release: ${GITHUB_SHA:0:12} on stable is no release${why:+: $why}"
}

# Step publish: VERSION, CHANGELOG and the deleted notes as one commit on stable, then the tag and
# the merge into main; the next step makes the GitHub release and brings the release pull request.
ci_publish() {
  local version
  app_login; fetch
  if [[ "$GITHUB_SHA" != "$(git rev-parse origin/stable)" ]]; then
    echo "release: stable moved on from ${GITHUB_SHA:0:12}; the run for its newest commit takes it"; return 0
  fi
  merged_release "$GITHUB_SHA" || fail "nothing released: $why"
  version="$(notes next "$GITHUB_SHA")"
  [[ -n "$version" ]] || fail "${GITHUB_SHA:0:12} has no change notes"
  ! git rev-parse -q --verify "refs/tags/v$version" >/dev/null || fail "tag v$version exists already"
  [[ "$(git rev-parse HEAD)" == "$GITHUB_SHA" && -z "$(git status --porcelain)" ]] || fail "the checkout is not a clean ${GITHUB_SHA:0:12}"
  notes apply "$version" "$(date -u +%F)"
  git add -A -- VERSION CHANGELOG.md changes
  git commit -q -m "chore(release): v$version"
  git push -q origin HEAD:refs/heads/stable
  echo "release: v$version is $(git rev-parse --short=12 HEAD) on stable"
  release_done
  (( ! failed )) || fail "$why"
}

case "${1:-}" in
  preview) [[ $# -eq 1 ]] || fail "usage: release.sh preview"; cmd_preview ;;
  text) [[ $# -eq 3 ]] || fail "usage: release.sh text <base> <head>"; render "$2" "$3" ;;
  ci) case "${2:-}" in
        state) ci_state ;;
        publish) ci_publish ;;
        finalize) app_login; finalize ;;
        *) fail "usage: release.sh ci state|publish|finalize" ;;
      esac ;;
  *) fail "unknown arguments '$*': use preview, text <base> <head>, or ci state|publish|finalize (the header of scripts/release.sh)" ;;
esac
