#!/usr/bin/env bash
set -euo pipefail

# Read-only preflight gate check for the pure-Go AT-SPI backend (go-atspi-backend).
# Run from the repository root.

if [ ! -d "internal/atspi" ]; then
  echo "ERROR: run this script from the repository root (internal/atspi not found)." >&2
  exit 2
fi

fail=0

echo "=== 1. CGO files in ./internal/atspi (-tags atspi_purego) ==="
cgo_files="$(go list -tags atspi_purego -f '{{join .CgoFiles "\n"}}' ./internal/atspi)"
if [ -n "$cgo_files" ]; then
  echo "FAIL: non-empty CgoFiles under -tags atspi_purego:"
  echo "$cgo_files"
  fail=1
else
  echo "PASS: 0 CgoFiles under -tags atspi_purego."
fi

echo
echo "=== 2. !atspi_purego gated test files (informational burn-down) ==="
gated_count="$(grep -rlE '^//go:build[[:space:]]+!atspi_purego$' internal/atspi/*_test.go 2>/dev/null | wc -l | tr -d ' ')"
echo "INFO: ${gated_count} internal/atspi/*_test.go file(s) match '//go:build !atspi_purego'."

echo
echo "=== 3. Stray *.test binaries (excluding .git) ==="
stray_tests="$(find . -path './.git' -prune -o -type f -name '*.test' -print)"
if [ -n "$stray_tests" ]; then
  echo "FAIL: stray *.test binaries found:"
  echo "$stray_tests"
  fail=1
else
  echo "PASS: 0 stray *.test binaries found."
fi

echo
echo "=== 4. Author header review on newly added internal/atspi/*_go.go (non-fatal) ==="
new_go_files="$(git status --porcelain -- 'internal/atspi/*_go.go' | awk '$1 == "A" || $1 == "??" || $1 == "AM" { print $2 }')"
if [ -z "$new_go_files" ]; then
  echo "INFO: no newly added internal/atspi/*_go.go files in git status."
else
  warn_found=0
  while IFS= read -r file; do
    [ -f "$file" ] || continue
    if head -n 20 "$file" | grep -qE 'Storm Dragon|Angus Kola'; then
      echo "WARN: review author header in newly added file: $file"
      warn_found=1
    fi
  done <<< "$new_go_files"
  if [ "$warn_found" -eq 0 ]; then
    echo "PASS: no newly added internal/atspi/*_go.go files contain Storm Dragon or Angus Kola headers."
  fi
fi

echo
echo "=== Summary ==="
if [ "$fail" -ne 0 ]; then
  echo "RESULT: FAIL"
  exit 1
fi
echo "RESULT: PASS (gated_tests=${gated_count})"
