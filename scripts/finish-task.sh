#!/usr/bin/env bash
# finish-task.sh — see control-server/scripts/finish-task.sh for full DoD
# documentation. This is the gateway (Go) variant.
#
# Pipeline:
#   1. go vet                     (L1 commit-safe static check)
#   2. go test -race -count=1    (L1 commit-safe unit tests)
#   3. preview + confirm
#   4. commit + push
#
# This script enforces L1 only. L2 smoke / L3 e2e remain merge/release gates,
# not commit blockers. See docs/superpowers/conventions/finish-task-dod.md.

set -e

ASSUME_YES=0
if [ "$1" = "--yes" ] || [ "$1" = "-y" ]; then
    ASSUME_YES=1
    shift
fi

MSG="$1"
if [ -z "$MSG" ]; then
    echo "Usage: $0 [--yes] \"<conventional commit message>\"" >&2
    exit 1
fi

cd "$(git rev-parse --show-toplevel)"
REPO=$(basename "$(pwd)")
BRANCH=$(git branch --show-current)

echo "==> finish-task  repo=$REPO  branch=$BRANCH"

echo ""
echo "==> [1/4] static checks (L1: go vet)"
go vet ./internal/... ./cmd/...

echo ""
echo "==> [2/4] unit tests (L1: go test -race -count=1)"
go test -race -count=1 ./internal/...

echo ""
echo "==> [3/4] changes to commit (.gitignore-filtered):"
git status --short
echo ""
echo "    L2 merge-safe reminder — if this commit hits any item below,"
echo "    you may still commit + push now, but do NOT merge main before smoke:"
echo "      [ ] bug fix / behavior change?          → replay one real repro path"
echo "      [ ] upstream adapter / protocol change? → send one real request"
echo "      [ ] dispatcher / planner hot-path?      → send one chat request"
echo "      [ ] hot-reload config schema change?    → restart and verify reload"
echo ""
if [ "$ASSUME_YES" -eq 1 ]; then
    echo "    --yes set, skipping interactive confirm"
    ans=y
else
    read -p "Commit + push with this message? [y/N]
    > $MSG
" ans
fi
case "$ans" in
    y|Y) ;;
    *) echo "aborted"; exit 1 ;;
esac

echo ""
echo "==> [4/4] commit + push"
git add -A
git commit -m "$MSG"
git push
echo ""
echo "done.  branch=$BRANCH  HEAD=$(git rev-parse --short HEAD)"
