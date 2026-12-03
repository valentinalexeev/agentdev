#!/usr/bin/env bash
# Test for scripts/release-lines.sh release (#664): first RC, --amend of an open RC branch, final release reminder.
# Uses a throwaway git repo and bare remote. Run: bash scripts/test/release-lines-release-test.sh
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
fail=0
check() { if [ "$2" = "$3" ]; then echo "PASS $1"; else echo "FAIL $1: expected '$2', got '$3'"; fail=1; fi; }
has() { case "$3" in *"$2"*) echo "PASS $1" ;; *) echo "FAIL $1: no '$2' in: $3"; fail=1 ;; esac; }

export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@t GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@t
unset CHANGELOG_FILE CHANGELOG_DIR CHANGES_DIR
git init -q --bare "$tmp/remote.git"
git init -q -b main "$tmp/w"
cd "$tmp/w"
mkdir -p scripts changelog.d docs/changes
cp "$here/../release-lines.sh" "$here/../changelog.sh" "$here/../changelog.py" scripts/
cp "$here/../../changelog.d/_template.md" changelog.d/ 2>/dev/null || true
cp "$here/../../changelog.d/README.md" changelog.d/ 2>/dev/null || true
printf '# Changelog\n\n## [Unreleased]\n\n## [1.0.0] - 2026-01-01\n\n### Added\n- Old (#1).\n' > CHANGELOG.md
frag() { # issue title
  printf -- '---\nissue: %s\ntype: feature\nsection: Added\nstatus: done\nbreaking: false\ntitle: %s\ncomponents: [scripts]\n---\n## Summary\n\n%s.\n' "$1" "$2" "$2" > "changelog.d/$1-x.md"
}
frag 10 "First feature"
git add -A && git commit -qm init
git remote add origin "$tmp/remote.git"
git push -q origin main main:release/1.1 2>/dev/null

# 1. first RC: a new section
out=$(scripts/release-lines.sh release 1.1.0-rc.1 2026-02-01 2>&1)
check "rc.1: section written" 1 "$(grep -c '^## \[1.1.0-rc.1\] - 2026-02-01' CHANGELOG.md)"
check "rc.1: commit" "chore(release): v1.1.0-rc.1" "$(git log -1 --format=%s)"
# hand-written Upgrade step, then push the draft RC branch
printf '%s\n' '/^## \[1.1.0-rc.1\]/a' '' 'Hand intro.' '.' w q | ed -s CHANGELOG.md
git commit -qam "docs: hand intro" && git push -q origin chore/release-1.1.0-rc.1 2>/dev/null

# 2. a fragment lands on the line after the draft; release again amends
git checkout -q -B tmp origin/release/1.1 && frag 11 "Late feature" && git add -A && git commit -qm late
git push -q origin tmp:release/1.1 2>/dev/null && git checkout -q main
out=$(scripts/release-lines.sh release 1.1.0-rc.1 2>&1) && rc=0 || rc=$?
check "amend: exit 0" 0 "$rc"
check "amend: on the RC branch" chore/release-1.1.0-rc.1 "$(git rev-parse --abbrev-ref HEAD)"
check "amend: one section" 1 "$(grep -c '^## \[1.1.0-rc.1\]' CHANGELOG.md)"
check "amend: date kept" 1 "$(grep -c '^## \[1.1.0-rc.1\] - 2026-02-01' CHANGELOG.md)"
check "amend: hand intro kept" 1 "$(grep -c '^Hand intro.' CHANGELOG.md)"
has "amend: late entry added" "Late feature (#11)" "$(cat CHANGELOG.md)"
check "amend: fragment removed" "" "$(ls changelog.d | grep '^11-' || true)"
check "amend: line merged (merge commit)" 2 "$(git log -1 --format=%p HEAD~1 | wc -w | tr -d ' ')"
git push -q origin chore/release-1.1.0-rc.1 2>/dev/null
out=$(scripts/release-lines.sh release 1.1.0-rc.1 2>&1)
has "amend: nothing new" "no new fragments" "$out"

# 3. once the RC is on the line, the final release merges the RC sections and prints the reminder
git push -q origin chore/release-1.1.0-rc.1:release/1.1 2>/dev/null
out=$(scripts/release-lines.sh release 1.1.0 2026-03-01 2>&1)
check "final: rc section gone" 0 "$(grep -c '^## \[1.1.0-rc.1\]' CHANGELOG.md || true)"
check "final: section" 1 "$(grep -c '^## \[1.1.0\] - 2026-03-01' CHANGELOG.md)"
has "final: reminder" "Upgrade from a 1.1.0 release candidate" "$out"
has "final: reminder names rcs" "(1.1.0-rc.1)" "$out"

# 4. a version already on the line is refused
git push -q origin chore/release-1.1.0:release/1.1 2>/dev/null; git checkout -q main
scripts/release-lines.sh release 1.1.0 >/dev/null 2>&1 && rc=0 || rc=$?
check "released version refused" 1 "$rc"
exit "$fail"
