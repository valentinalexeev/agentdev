#!/usr/bin/env bash
# Release lines (ADR 0004): release/X.Y -> ... -> main -> next/X.0, each line contains every lower one.
# Usage:
#   scripts/release-lines.sh list                   print the active lines, lowest first
#   scripts/release-lines.sh check [--strict] [BASE REF]
#                                                   check every adjacent pair; with BASE and REF, also that every
#                                                   line below BASE is an ancestor of REF (release PR check)
#   scripts/release-lines.sh forward LOWER          merge LOWER into the next line up on a merge/ branch and push it
#   scripts/release-lines.sh release X.Y.Z [DATE]   release PR step (docs/release.md §6 steps 1-2): branch
#                                                   chore/release-X.Y.Z from release/X.Y, assemble changelog.d/ into
#                                                   CHANGELOG.md (scripts/changelog.sh release) and commit; not pushed.
#                                                   If $remote has chore/release-X.Y.Z with a draft X.Y.Z section (open
#                                                   RC PR), merge the line into it and run changelog.sh release --amend
#                                                   instead (#664); a final X.Y.Z prints the RC rewrite reminder
#   scripts/release-lines.sh kind BRANCH            print the PR kind of a head branch: release (chore/release-* or
#                                                   agent/<name>/release-*), merge (merge/* or agent/<name>/merge-*),
#                                                   or other (#510: a sandboxed agent pushes only to agent/<name>/*)
# Lines are read from the remote (default origin, override with REMOTE=...); forward and release fetch first and need a
# clean tree, forward DRY_RUN=1 merges locally without pushing. check exits 1 on a pending
# forward merge only with --strict; without it, it prints warnings and exits 0.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
remote="${REMOTE:-origin}"

lines() {
  local refs
  refs=$(git for-each-ref --format='%(refname:strip=3)' "refs/remotes/$remote/")
  printf '%s\n' "$refs" | grep -E '^release/[0-9]+\.[0-9]+$' | sort -t/ -k2 -V || true
  printf '%s\n' "$refs" | grep -qx main && echo main
  printf '%s\n' "$refs" | grep -E '^next/[0-9]+\.0$' | sort -t/ -k2 -V || true
}

# Keep in step with the exemption in scripts/changelog.sh pr-gate.
branch_kind() {
  if [[ "$1" =~ ^(chore/release-|agent/[^/]+/release-). ]]; then echo release
  elif [[ "$1" =~ ^(merge/|agent/[^/]+/merge-). ]]; then echo merge
  else echo other; fi
}

warn() {
  if [ -n "${GITHUB_ACTIONS:-}" ]; then echo "::warning::$*"; else echo "WARN: $*" >&2; fi
}

cmd="${1:-list}"
shift || true
case "$cmd" in
  list)
    lines
    ;;
  check)
    strict=0
    if [ "${1:-}" = "--strict" ]; then strict=1; shift; fi
    base="${1:-}" ref="${2:-}"
    L=()
    while IFS= read -r l; do L+=("$l"); done < <(lines) # no mapfile: macOS ships bash 3.2
    rc=0
    for ((i = 0; i + 1 < ${#L[@]}; i++)); do
      lo="${L[i]}" hi="${L[i + 1]}"
      # with BASE, only the pairs up to BASE matter: a pending hop above it must not block a release PR
      if [ -n "$base" ] && [ "$lo" = "$base" ]; then break; fi
      if git merge-base --is-ancestor "$remote/$lo" "$remote/$hi"; then
        echo "ok   $lo is in $hi"
      else
        warn "pending forward merge: $lo -> $hi (scripts/release-lines.sh forward $lo)"
        rc=1
      fi
    done
    if [ -n "$base" ]; then
      [ -n "$ref" ] || { echo "check: BASE needs REF" >&2; exit 64; }
      printf '%s\n' "${L[@]}" | grep -qx "$base" || { echo "check: '$base' is not a line" >&2; exit 64; }
      for l in "${L[@]}"; do
        [ "$l" = "$base" ] && break
        if git merge-base --is-ancestor "$remote/$l" "$ref"; then
          echo "ok   $l is in $ref"
        else
          warn "$ref (into $base) does not contain $l: merge the lower lines forward first"
          rc=1
        fi
      done
    fi
    if [ "$strict" = 1 ]; then exit "$rc"; fi
    ;;
  forward)
    lo="${1:?usage: forward LOWER}"
    if ! git diff --quiet || ! git diff --cached --quiet; then
      echo "forward: working tree is not clean" >&2
      exit 1
    fi
    git fetch --prune "$remote"
    L=()
    while IFS= read -r l; do L+=("$l"); done < <(lines)
    hi=""
    for ((i = 0; i + 1 < ${#L[@]}; i++)); do
      if [ "${L[i]}" = "$lo" ]; then hi="${L[i + 1]}"; fi
    done
    [ -n "$hi" ] || { echo "no line above '$lo' (lines: ${L[*]})" >&2; exit 1; }
    if git merge-base --is-ancestor "$remote/$lo" "$remote/$hi"; then
      echo "$lo is already in $hi, nothing to do"
      exit 0
    fi
    branch="merge/${lo//\//-}-into-${hi//\//-}"
    git checkout -B "$branch" "$remote/$hi"
    if ! git merge --no-ff --no-edit -m "chore(merge): $lo into $hi" "$remote/$lo"; then
      echo "conflict: resolve on $branch, commit, push, and open the PR into $hi (owner approval needed)" >&2
      exit 2
    fi
    if [ -n "${DRY_RUN:-}" ]; then
      echo "DRY_RUN: merged locally on $branch, not pushed"
      exit 0
    fi
    git push -u "$remote" "$branch"
    echo "open a PR $branch -> $hi; a conflict-free hop with green CI may be merged by the bot (ADR 0004)"
    ;;
  release)
    ver="${1:?usage: release X.Y.Z [DATE]}" date_arg="${2:-}" date="${2:-$(date -u +%F)}"
    [[ "$ver" =~ ^([0-9]+)\.([0-9]+)\.([0-9]+)(-[0-9A-Za-z.-]+)?$ ]] || { echo "release: '$ver' is not X.Y.Z[-pre]" >&2; exit 64; }
    line="release/${BASH_REMATCH[1]}.${BASH_REMATCH[2]}"
    branch="chore/release-$ver"
    if ! git diff --quiet || ! git diff --cached --quiet; then
      echo "release: working tree is not clean" >&2
      exit 1
    fi
    git fetch --prune "$remote"
    git rev-parse -q --verify "refs/remotes/$remote/$line" >/dev/null || {
      echo "release: $line does not exist; cutting a line is an owner decision (CLAUDE.md §7a)" >&2; exit 1; }
    "$0" check --strict "$line" "$remote/$line"
    has_section() { git show "$1:CHANGELOG.md" 2>/dev/null | grep -qF "## [$ver]"; }
    if has_section "$remote/$line"; then
      echo "release: $line already has a section for $ver (released); pick the next version" >&2
      exit 1
    fi
    if git rev-parse -q --verify "refs/remotes/$remote/$branch" >/dev/null && has_section "$remote/$branch"; then
      # an open release PR with a draft section (#664): add the fragments merged since, keep its hand-written text.
      # Merge the line in first (merge commits only, never rebase or force push a pushed branch).
      git checkout -B "$branch" "$remote/$branch"
      git merge --no-ff --no-edit -m "chore(merge): $line into $branch" "$remote/$line" || {
        echo "release: conflict merging $line into $branch; resolve, commit, then run this again" >&2; exit 2; }
      if [ -n "$date_arg" ]; then scripts/changelog.sh release --amend "$ver" "$date_arg"
      else scripts/changelog.sh release --amend "$ver"; fi
      git add -A CHANGELOG.md changelog.d docs/changes
      if git diff --cached --quiet; then
        echo "release: no new fragments for $ver; $branch unchanged"
        exit 0
      fi
      git commit -m "chore(release): v$ver, add new fragments" -m "Added by scripts/changelog.sh release --amend (#563, #664)."
      echo "next: check the new entries and ### Upgrade of $ver, push $branch (no force push)"
      exit 0
    fi
    git checkout -B "$branch" "$remote/$line"
    rcs=""
    if [ -z "${BASH_REMATCH[4]:-}" ]; then
      rcs=$(grep -oE "^## \[$ver-rc\.[0-9]+\]" CHANGELOG.md | sed -E 's/^## \[(.*)\]/\1/' | tr '\n' ' ' || true)
    fi
    scripts/changelog.sh release "$ver" "$date"
    git add -A CHANGELOG.md changelog.d docs/changes
    git commit -m "chore(release): v$ver" -m "Assembled from changelog.d/ by scripts/changelog.sh release (#448)."
    if [ -n "$rcs" ]; then
      echo "next: the RC sections (${rcs% }) are merged into $ver. Rewrite its intro (the RC intros are kept under"
      echo "      their labels as material) and ### Upgrade for an upgrade from the previous release, and add"
      echo "      'Upgrade from a $ver release candidate' (docs/release.md §6 step 2)"
    fi
    echo "next: bump the pinned examples (docs/release.md §6 step 3), amend, push, open the PR into $line"
    ;;
  kind)
    branch_kind "${1:?usage: kind BRANCH}"
    ;;
  *)
    sed -n '2,20p' "$0" >&2
    exit 64
    ;;
esac
