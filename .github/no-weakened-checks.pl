#!/usr/bin/env perl
# A change can turn a red check green without fixing anything: it skips a test, silences a linter or
# a scanner, deletes a test file or assertions, or edits the gates. `gates` runs this on each PR:
#   perl .github/no-weakened-checks.pl <base> <head>
# Exit 1 on such a change, unless the PR description (PR_BODY) has a line of its own
# `Weakened checks: <what and why>`; then it only warns, and the owner decides at merge. Exit 2: the
# diff could not be read. It names the file, the line and the rule, never the text of the line.
# Managed by the ai-agents-infra template: change it there and run `copier update`.
use strict;
use warnings;

sub bail { print STDERR "no-weakened-checks: $_[0]\n"; exit 2 }
sub git { open(my $fh, '-|', 'git', @_) or return; local $/; my $out = <$fh> // ''; close $fh or return; $out }
bail('usage: perl .github/no-weakened-checks.pl <base> <head>') unless @ARGV == 2;
my ($base, $head) = @ARGV;
my $from = git('merge-base', $base, $head) // bail("no merge base of $base and $head (checkout with fetch-depth: 0)");
chomp $from;
my $diff = git(qw(-c core.quotePath=false diff --no-color --no-ext-diff --unified=0 -M), $from, $head)
  // bail("git diff $from $head failed");

# Added and removed lines as [file, line, text]: the file's new name (the old one once deleted), the
# line in the new or the old file.
my (@add, @rem, %deleted, %created, %changed);
my ($file, $old, $header, $o, $n) = ('', '', 0, 0, 0);
for (split /\n/, $diff) {
  if (/^diff --git /) { $header = 1 }
  elsif (/^@@ -(\d+)(?:,\d+)? \+(\d+)/) { ($o, $n, $header) = ($1, $2, 0) }
  elsif ($header) {
    if (/^--- (?:a\/)?(.*?)\t?$/) { $old = $1 }
    elsif (/^\+\+\+ (?:b\/)?(.*?)\t?$/) {
      $file = $1 eq '/dev/null' ? $old : $1; $deleted{$old} = 1 if $1 eq '/dev/null'; $created{$file} = 1 if $old eq '/dev/null';
      $changed{$file} = 1;
    }
  }
  elsif (s/^\+//) { push @add, [$file, $n++, $_] }
  elsif (s/^-//) { push @rem, [$file, $o++, $_] }
}
# A line removed in one place and added in another, re-indented or not, was moved: it counts on neither side.
my (%was, %now);
$was{s/^\s+|\s+$//gr}++ for map { $_->[2] } @rem;
$now{s/^\s+|\s+$//gr}++ for map { $_->[2] } @add;
my @new = grep { !$was{$_->[2] =~ s/^\s+|\s+$//gr} } @add;
my @gone = grep { !$now{$_->[2] =~ s/^\s+|\s+$//gr} } @rem;

my $test = qr{(?:^|/)(?:tests?|__tests__|spec)/|\.(?:test|spec)\.[^/]+$|(?:^|/)test_[^/]*\.py$|_test\.(?:py|go)$|\.bats$};
my $prose = qr{\.(?:md|mdx|markdown|rst|txt|adoc)$};
my $silence = qr{eslint-disable|oxlint-disable|biome-ignore|\@ts-(?:ignore|nocheck|expect-error)|\bnosemgrep\b|\bnolint\b
  |\#\s*(?:noqa|type:\s*ignore|pyright:\s*ignore|pylint:\s*disable|nosec\b|pragma:\s*no\s*cover)|shellcheck\s+disable
  |(?:gitleaks|betterleaks):allow|(?:trivy|tfsec):ignore|checkov:skip|zizmor:\s*ignore|(?:istanbul|c8|v8)\s+ignore}x;
my $skip = qr{\b(?:it|test|describe|context|suite|bench)(?:\.describe)?\.(?:skip\w*|only|todo|fixme)\b|\b(?:xit|xtest|xdescribe|fit|fdescribe)\s*\(
  |\@pytest\.mark\.(?:skip\w*|xfail)\b|\bpytest\.skip\s*\(|\@unittest\.skip|\bt\.Skip(?:Now|f)?\s*\(|\#\[ignore\]}x;
my $assert = qr{\bassert\w*\b|\bexpect(?:\.\w+|TypeOf)?\s*\(|\.should\b|\bt\.(?:Error|Errorf|Fatal|Fatalf|Fail|FailNow)\s*\(};
my $comment = qr{^\s*(?://|\#(?!\[)|/?\*|--|<!--)};   # a skip or an assertion in a comment does nothing
# The suites of ai-agents-infra, which runs this script from template/.github/ and whose test files
# the names above miss: the line that makes one assertion, and the helper that fails the suite.
my (%suite, %helper);
if (git('ls-tree', '--name-only', $head, '--', 'template/.github/no-weakened-checks.pl')) {
  %suite = ('scripts/smoke.sh' => qr{\bdie\b}, 'scripts/check.sh' => qr{\berr\b}, 'scripts/guard-cases.txt' => qr{^\s*(?:deny|ask)\b});
  %helper = ('scripts/smoke.sh' => qr{^\s*(?:function\s+die\b|die\s*\(\))}, 'scripts/check.sh' => qr{^\s*(?:function\s+err\b|err\s*\(\))});
}
my $asserts = sub { my ($f, $t) = @_; $t !~ $comment && ($suite{$f} ? $t =~ $suite{$f} : $f =~ $test && $t =~ $assert) };
my $exceptions = qr{(?:^|/)(?:\.(?:gitleaks|betterleaks|trivy|semgrep)ignore|\.(?:gitleaks|betterleaks)\.toml|\.trivyignore\.yaml|osv-scanner\.toml|\.zizmor\.ya?ml)$};
# The gate files; ai-agents-infra runs this script from template/.github/ and has code owners.
my $gates = qr{^(?:\.github/workflows/gates\.yml|\.pre-commit-config\.yaml|(?:template/)?\.github/no-weakened-checks\.pl|\.github/CODEOWNERS)$};
my $secrets = qr{(?:gitleaks|betterleaks):allow};
# The skills that skills/sources.txt vendors (as ai-agents-infra does) are upstream's text: a PR takes
# or leaves a pin, and scripts/check.sh holds their files to the lock. Their silencers, skips and test
# deletions do not count. The secret scan reads every file, so its allow marker does, and so does a
# scanner's ignore or allowlist file.
my @vendored;
if (git('ls-tree', '--name-only', $head, '--', 'skills/sources.txt')) {
  for (split /\n/, git('show', "$head:skills/sources.txt") // '') {
    next if /^\s*(?:#|$)/;
    my (undef, @names) = split;
    push @vendored, grep { !/^-/ } @names;   # a -<skill>/<path> word is a path left out, not a skill
  }
}
my $names = join '|', map { quotemeta } @vendored;
my $upstream = @vendored ? qr{^skills/(?:$names)/} : qr{(?!)};

my @found;   # [file, line or 0, rule, counts in a vendored skill too]
for (@new) {
  my ($f, $l, $t) = @$_;
  push @found, [$f, $l, 'silences a linter or scanner', $t =~ $secrets ? 1 : 0] if $t =~ $silence && $f !~ $prose && $f !~ $gates;
  push @found, [$f, $l, 'skips a test'] if $t !~ $comment && (($f =~ $test && ($t =~ $skip || ($f =~ /\.bats$/ && $t =~ /^\s*skip\b/)))
    || ($suite{$f} && $t =~ /^\s*exit(?:\s+0)?\s*;?\s*(?:#.*)?$/));   # a suite that stops early, all checks passed
  push @found, [$f, $l, 'adds an exception to a scanner', 1] if $f =~ $exceptions && $t =~ /\S/ && $t !~ /^\s*#/;
}
# A suite's failing helper that changes or goes: its checks may no longer fail. One finding a file,
# at the new definition when there is one.
my %redefined;
$redefined{$_->[0]} //= $_->[1] for grep { $helper{$_->[0]} && $_->[2] =~ $helper{$_->[0]} } @new;
$redefined{$_->[0]} //= 0 for grep { $helper{$_->[0]} && $_->[2] =~ $helper{$_->[0]} } @gone;
push @found, [$_, $redefined{$_}, 'changes how a suite fails'] for sort keys %redefined;
push @found, [$_, 0, 'deletes a test file'] for grep { $_ =~ $test || $suite{$_} } sort keys %deleted;
my %fewer;   # a test file that stays loses more assertions than it gains
$fewer{$_->[0]}++ for grep { !$deleted{$_->[0]} && $asserts->($_->[0], $_->[2]) } @gone;
$fewer{$_->[0]}-- for grep { $asserts->($_->[0], $_->[2]) } @new;
push @found, [$_, 0, "removes $fewer{$_} assertion(s)"] for grep { $fewer{$_} > 0 } sort keys %fewer;
# A template update: copier update moves `_commit` in the answers the repository already had.
my $update = !$created{'.copier-answers.yml'} && grep { $_->[0] eq '.copier-answers.yml' && $_->[2] =~ /^_commit:/ } @add;
unless ($update) {
  push @found, [$_, 0, 'changes the gates outside a template update'] for grep { $_ =~ $gates } sort keys %changed;
}
my $passed = grep { $_->[0] =~ $upstream && !$_->[3] } @found;
@found = grep { $_->[0] !~ $upstream || $_->[3] } @found;
print "no-weakened-checks: $passed finding(s) in vendored skills (skills/sources.txt) do not count\n" if $passed;

my ($why) = ($ENV{PR_BODY} // '') =~ /^[ \t>*_-]*Weakened checks[*_]*:[*_ \t]*(\S.*?)\s*$/mi;
my $esc = sub { $_[0] =~ s/([%\r\n:,])/sprintf('%%%02X', ord $1)/ger };
for (@found) {
  my ($f, $l, $rule) = @$_;
  if ($ENV{GITHUB_ACTIONS}) { printf "::%s file=%s%s::%s\n", $why ? 'warning' : 'error', $esc->($f), $l ? ",line=$l" : '', $rule }
  else { printf "%s%s: %s\n", $f, $l ? ":$l" : '', $rule }
}
if (!@found) { print "no-weakened-checks: none\n"; exit 0 }
if ($why) { print "no-weakened-checks: the PR description gives the reason (Weakened checks: ...); the owner decides at merge\n"; exit 0 }
print "no-weakened-checks: this PR weakens a check (above). Fix the cause. If the change must stay, add a\n",
  "line of its own to the PR description: `Weakened checks: <what and why>`; the owner decides at merge.\n";
exit 1;
