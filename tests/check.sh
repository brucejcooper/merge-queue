#!/usr/bin/env bash
# The whole check of a change (pr.yml runs it; run it before you propose):
#   tests/check.sh
# go vet; every test, the queue's against a throwaway Forgejo of the real forge's release
# (tests/forge.sh), none of them skipped; and the package the homelab runs (nix build).
# Needs go, git, curl, python3 and nix; no C compiler.
set -euo pipefail
cd "$(dirname "$0")/.."
# Standard library only: no C, and the runner's slots have no C compiler (its first run, #4).
export CGO_ENABLED=0
work=$(mktemp -d)
trap 'kill "$(cat "$work/forge/pid" 2>/dev/null)" 2>/dev/null || true; rm -rf "$work"' EXIT
go vet ./...
export MQ_FORGE_JSON
MQ_FORGE_JSON=$(tests/forge.sh "$work/forge")
# Side by side: the queue's tests mostly wait for the forge. One after another they had grown to Go's
# ten minutes for a package (AAE t-4132), of the thirty this check has (pr.yml).
go test -count=1 -parallel 4 -timeout 20m -v ./... 2>&1 | tee "$work/test.txt" | grep -E '^(=== RUN|--- |PASS|FAIL|ok|panic)' || true
grep -qE '^(FAIL|--- FAIL|panic)' "$work/test.txt" && { echo "== a test failed"; grep -E -B2 -A20 '^--- FAIL|^panic' "$work/test.txt" | head -200; exit 1; }
grep -q '^ok' "$work/test.txt" || { echo "== the tests didn't run"; tail -50 "$work/test.txt"; exit 1; }
if grep -q -- '--- SKIP' "$work/test.txt"; then
  echo "== a test was skipped, so nothing was shown by it:"; grep -A2 -- '--- SKIP' "$work/test.txt"; exit 1
fi
echo "== $(grep -c -- '^--- PASS' "$work/test.txt") tests passed, none skipped"
nix build --no-link --print-build-logs .#default
echo "== all checked"
