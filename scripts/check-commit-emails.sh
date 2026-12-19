#!/usr/bin/env bash
# check-commit-emails.sh RANGE: fail when a commit in RANGE has an author or
# committer address that is not on the list below. A commit with another
# address shows on GitHub as some other person's work (the 2026-12-14
# kasra@users.noreply.github.com slip), and a commit on main cannot be
# rewritten. So the check runs on each pull request, before the merge.
set -euo pipefail
range="${1:?usage: check-commit-emails.sh <range>}"
allowed='^(krasaee@gmail\.com|[0-9]+\+?github-actions\[bot\]@users\.noreply\.github\.com|github-actions\[bot\]@users\.noreply\.github\.com|noreply@github\.com)$'
bad=0
while IFS=' ' read -r sha author committer; do
  for e in "$author" "$committer"; do
    if ! [[ "$e" =~ $allowed ]]; then
      echo "commit $sha: address $e is not allowed (use: git -c user.email=krasaee@gmail.com commit)" >&2
      bad=1
    fi
  done
done < <(git log --format='%h %ae %ce' "$range")
exit "$bad"
