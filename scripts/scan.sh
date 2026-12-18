#!/usr/bin/env bash
set -euo pipefail

# vyview local & CI scanning harness.
# Usage:
#   scripts/scan.sh --fast [--strict]   # Fast pre-push checks (make lint)
#   scripts/scan.sh --full [--strict]   # Full sensor suite + SARIF (make scan)

MODE="fast"
STRICT=0
OUT_DIR="dist/scan"

for arg in "$@"; do
  case "$arg" in
    --fast) MODE="fast" ;;
    --full) MODE="full" ;;
    --strict) STRICT=1 ;;
    -h|--help)
      sed -n '3,7p' "$0"
      exit 0
      ;;
    *)
      echo "Unknown argument: $arg" >&2
      exit 2
      ;;
  esac
done

mkdir -p "$OUT_DIR"

declare -a NAMES=()
declare -a STATUSES=()
declare -a DETAILS=()
FAILURES=0

record() {
  local name="$1" status="$2" detail="$3"
  NAMES+=("$name")
  STATUSES+=("$status")
  DETAILS+=("$detail")
  if [[ "$status" == "FAIL" ]]; then
    FAILURES=$((FAILURES + 1))
  fi
}

missing_tool() {
  local name="$1" hint="$2"
  if [[ "$STRICT" -eq 1 ]]; then
    record "$name" "FAIL" "missing tool ($hint)"
  else
    record "$name" "SKIPPED" "not installed ($hint)"
  fi
}

run_check() {
  local name="$1"
  shift
  local log
  log="$OUT_DIR/$(printf '%s' "$name" | tr ' /' '__' | tr '[:upper:]' '[:lower:]').log"
  if "$@" >"$log" 2>&1; then
    record "$name" "PASS" "0 issues"
  else
    record "$name" "FAIL" "see $log"
    echo "--- $name FAILED ---"
    sed -n '1,40p' "$log"
  fi
}

# 1. Pro-asset tracking guard (always runs, zero external deps)
check_pro_assets() {
  local tracked
  tracked=$(git ls-files 'icons/pro/**' 'internal/demo/pro_templates/**')
  if [[ -n "$tracked" ]]; then
    echo "Forbidden Pro assets tracked in git:"
    echo "$tracked"
    return 1
  fi
}
run_check "Pro-asset guard" check_pro_assets

# 2. go vet
run_check "go vet" go vet ./...

# 3. golangci-lint (includes gosec, staticcheck, depguard, bodyclose, noctx)
if command -v golangci-lint >/dev/null 2>&1; then
  if [[ "$MODE" == "full" ]]; then
    run_check "golangci-lint" golangci-lint run \
      --output.sarif.path="$OUT_DIR/golangci-lint.sarif" \
      --output.checkstyle.path="$OUT_DIR/golangci-lint.xml" \
      ./...
  else
    run_check "golangci-lint" golangci-lint run ./...
  fi
else
  missing_tool "golangci-lint" "install golangci-lint v2"
fi

# 4. ShellCheck
if command -v shellcheck >/dev/null 2>&1; then
  run_check "ShellCheck" shellcheck -S warning scripts/install.sh scripts/scan.sh
else
  missing_tool "ShellCheck" "install shellcheck"
fi

# 5. ESLint (requires v9+ for flat config eslint.config.mjs)
eslint_bin=""
if [[ -x "./node_modules/.bin/eslint" ]]; then
  eslint_bin="./node_modules/.bin/eslint"
elif command -v eslint >/dev/null 2>&1; then
  eslint_bin="$(command -v eslint)"
fi

if [[ -n "$eslint_bin" ]]; then
  eslint_major=$("$eslint_bin" --version 2>/dev/null | sed -E 's/^v?([0-9]+).*/\1/' || echo 0)
  if [[ "${eslint_major:-0}" -ge 9 ]]; then
    run_check "ESLint" "$eslint_bin" --config eslint.config.mjs .
  else
    missing_tool "ESLint" "found v${eslint_major:-unknown}, need v9+ for eslint.config.mjs"
  fi
else
  missing_tool "ESLint" "install eslint v9+"
fi

# 6. actionlint
if command -v actionlint >/dev/null 2>&1; then
  run_check "actionlint" actionlint
else
  missing_tool "actionlint" "install actionlint"
fi

# 7. gitleaks
if command -v gitleaks >/dev/null 2>&1; then
  if [[ "$MODE" == "full" ]]; then
    run_check "gitleaks" gitleaks detect --no-git --config .gitleaks.toml \
      --report-format sarif --report-path "$OUT_DIR/gitleaks.sarif"
  else
    run_check "gitleaks" gitleaks detect --no-git --config .gitleaks.toml
  fi
else
  missing_tool "gitleaks" "install gitleaks"
fi

if [[ "$MODE" == "full" ]]; then
  # 8. Go race detector + coverage
  run_check "go test -race" go test -race -coverprofile="$OUT_DIR/coverage.out" ./...

  # 9. govulncheck (pinned in go.mod tool block)
  run_govulncheck() {
    go tool govulncheck -format sarif ./... >"$OUT_DIR/govulncheck.sarif"
    go tool govulncheck ./...
  }
  run_check "govulncheck" run_govulncheck

  # 10. npm audit
  run_check "npm audit" npm audit --audit-level=high

  # 11. Semgrep CE + vyview custom rules
  if command -v semgrep >/dev/null 2>&1; then
    run_check "Semgrep" semgrep scan \
      --config p/golang \
      --config p/javascript \
      --config p/owasp-top-ten \
      --config p/github-actions \
      --config .semgrep/vyview.yaml \
      --sarif --output "$OUT_DIR/semgrep.sarif" \
      --error
  else
    missing_tool "Semgrep" "install semgrep"
  fi

  # 12. zizmor (GitHub Actions security audit)
  if command -v zizmor >/dev/null 2>&1; then
    run_zizmor() {
      zizmor --format sarif .github/workflows >"$OUT_DIR/zizmor.sarif"
    }
    run_check "zizmor" run_zizmor
  else
    missing_tool "zizmor" "install zizmor"
  fi

  # 13. osv-scanner
  if command -v osv-scanner >/dev/null 2>&1; then
    run_check "osv-scanner" osv-scanner scan \
      --lockfile go.mod --lockfile package-lock.json \
      --format sarif --output "$OUT_DIR/osv.sarif"
  else
    missing_tool "osv-scanner" "install osv-scanner"
  fi

  # 14. CodeRabbit CLI (non-blocking on rate-limit, matching sister repo)
  if command -v coderabbit >/dev/null 2>&1; then
    cr_log="$OUT_DIR/coderabbit.log"
    if coderabbit review --plain --type uncommitted >"$cr_log" 2>&1; then
      record "CodeRabbit CLI" "PASS" "see $cr_log"
    elif grep -qiE 'rate limit|too many requests|quota|not authenticated|login' "$cr_log"; then
      record "CodeRabbit CLI" "SKIPPED" "rate-limited or unauthenticated (see $cr_log)"
    else
      record "CodeRabbit CLI" "FAIL" "see $cr_log"
      echo "--- CodeRabbit CLI FAILED ---"
      sed -n '1,40p' "$cr_log"
    fi
  else
    record "CodeRabbit CLI" "SKIPPED" "not installed"
  fi
fi

echo
echo "=== vyview scan summary ($MODE) ==="
printf "%-18s %-8s %s\n" "Sensor" "Status" "Detail"
printf "%-18s %-8s %s\n" "------" "------" "------"
for i in "${!NAMES[@]}"; do
  printf "%-18s %-8s %s\n" "${NAMES[$i]}" "${STATUSES[$i]}" "${DETAILS[$i]}"
done

if [[ "$FAILURES" -gt 0 ]]; then
  echo
  echo "$FAILURES sensor(s) failed."
  exit 1
fi
