#!/usr/bin/env bash
# 完整验证入口：单元测试 + 覆盖率门槛 + race + 真实 API 测试。
set -euo pipefail

cd "$(dirname "$0")/.."

COVER=$(mktemp)
echo "== vet and format =="
go vet ./...
UNFORMATTED=$(gofmt -l .)
if [ -n "$UNFORMATTED" ]; then
  echo "gofmt required for:" >&2
  echo "$UNFORMATTED" >&2
  exit 1
fi

echo "== unit tests with coverage =="
go test -count=1 -coverprofile="$COVER" ./internal/... ./cmd/...
go tool cover -func="$COVER" | tail -1

TOTAL=$(go tool cover -func="$COVER" | tail -1 | awk '{print $3}' | tr -d '%')
if awk -v total="$TOTAL" 'BEGIN { exit !(total < 90) }'; then
  echo "coverage ${TOTAL}% is below the 90% threshold" >&2
  exit 1
fi

echo "== race tests =="
go test -race -count=1 ./internal/... ./cmd/...

if command -v node >/dev/null 2>&1; then
  echo "== admin page tests =="
  node --test internal/api/web/admin.test.cjs
fi

echo "== live API tests =="
./scripts/api-test.sh

echo "all checks passed"
