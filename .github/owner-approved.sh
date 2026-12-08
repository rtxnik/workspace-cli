#!/usr/bin/env bash
# The last step of `gates` on a PR (.github/workflows/gates.yml). A PR whose description declares a
# weakened check, with a line of its own `Weakened checks: <what and why>` (ADR 0016 of
# ai-agents-infra), waits until the repository's owner approves its head commit on GitHub. The
# owner's approval runs `gates` again (.github/workflows/owner-approval.yml), and auto-merge then
# merges the PR. The owner's last review of the head counts, as on GitHub: changes requested after
# an approval take it back.
#   PR_BODY  PR_NUMBER  PR_HEAD  OWNER  GITHUB_REPOSITORY, and gh with a token that reads reviews
set -euo pipefail

# A here-string, not a pipe: grep -q stops at the line, and a writer cut short would pass the PR
# under pipefail (docs/lessons.md of ai-agents-infra).
grep -qiP '^[ \t>*_-]*Weakened checks[*_]*:[*_ \t]*\S' <<<"${PR_BODY:-}" || exit 0

: "${PR_NUMBER:?}" "${PR_HEAD:?}" "${OWNER:?}" "${GITHUB_REPOSITORY:?}"
states="$(gh api --paginate "repos/$GITHUB_REPOSITORY/pulls/$PR_NUMBER/reviews" --jq ".[]
  | select(.user.login == \"$OWNER\" and .commit_id == \"$PR_HEAD\")
  | select(.state == \"APPROVED\" or .state == \"CHANGES_REQUESTED\" or .state == \"DISMISSED\") | .state")"
if [[ "$(tail -n 1 <<<"$states")" == APPROVED ]]; then
  echo "owner-approved: $OWNER approved $PR_HEAD"
  exit 0
fi
echo "::error::This PR weakens a check (its description has a line Weakened checks: ...), so it waits for the owner's approval of its head on GitHub, which runs gates again. Agents: turn on auto-merge, tell the owner and stop."
exit 1
