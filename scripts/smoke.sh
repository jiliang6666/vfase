#!/usr/bin/env bash
# 向后兼容入口：冒烟测试已升级为带断言的真实 API 测试。
set -euo pipefail

exec "$(dirname "$0")/api-test.sh" "$@"

TMP=$(mktemp -d)
mkdir -p "$TMP/media/ABC-123" "$TMP/data"
printf 'video-bytes' > "$TMP/media/ABC-123/ABC-123.mkv"
cat > "$TMP/media/ABC-123/ABC-123.nfo" <<'NFO'
<?xml version="1.0" encoding="utf-8" standalone="yes"?>
<movie>
  <title>ABC-123 冒烟测试</title>
  <plot>简介</plot>
  <year>2025</year>
  <runtime>100</runtime>
  <studio>Smoke Studio</studio>
  <genre>Drama</genre>
  <actor><name>Smoke Actor</name><role>Lead</role><order>0</order></actor>
</movie>
NFO
printf 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==' \
  | base64 -d > "$TMP/media/ABC-123/poster.png"

cat > "$TMP/config.json" <<CFG
{
  "listen": "127.0.0.1:18090",
  "data_dir": "$TMP/data",
  "tokens": {"read": "r-token", "admin": "a-token"},
  "libraries": [{"id": "smoke", "name": "Smoke", "roots": ["$TMP/media"]}],
  "sidecar": {"primary": "nfo", "emit": ["nfo"]},
  "scan": {"workers": 2}
}
CFG

go build -o "$TMP/vfast" ./cmd/vfast
"$TMP/vfast" -config "$TMP/config.json" -log-level error > "$TMP/server.log" 2>&1 &
PID=$!
trap 'kill "$PID" 2>/dev/null || true' EXIT

for _ in $(seq 1 50); do
  if curl -sf http://127.0.0.1:18090/health >/dev/null; then break; fi
  sleep 0.1
done
echo "health: $(curl -s http://127.0.0.1:18090/health)"

START=$(curl -s -X POST http://127.0.0.1:18090/api/v1/scan \
  -H 'Authorization: Bearer a-token' -H 'Content-Type: application/json' -d '{}')
echo "scan-start: $START"
TASK_ID=$(printf '%s' "$START" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')

for _ in $(seq 1 100); do
  STATUS=$(curl -s "http://127.0.0.1:18090/api/v1/scan/$TASK_ID" -H 'Authorization: Bearer r-token')
  if printf '%s' "$STATUS" | grep -q '"status":"succeeded"'; then break; fi
  if printf '%s' "$STATUS" | grep -q '"status":"failed"'; then echo "$STATUS"; exit 1; fi
  sleep 0.1
done
echo "scan-done: $STATUS"

ITEMS=$(curl -s 'http://127.0.0.1:18090/api/v1/items?limit=10' -H 'Authorization: Bearer r-token')
echo "items: $ITEMS"
ITEM_ID=$(printf '%s' "$ITEMS" | grep -o '"id":"[0-9a-f]\{32\}"' | head -1 | cut -d '"' -f4)

CODE=$(curl -s -o "$TMP/poster.out" -w '%{http_code}' \
  "http://127.0.0.1:18090/api/v1/items/$ITEM_ID/images/Primary?api_key=r-token")
ETAG=$(curl -sI "http://127.0.0.1:18090/api/v1/items/$ITEM_ID/images/Primary?api_key=r-token" \
  | tr -d '\r' | awk 'tolower($1)=="etag:"{print $2}')
CODE304=$(curl -s -o /dev/null -w '%{http_code}' -H "If-None-Match: $ETAG" \
  "http://127.0.0.1:18090/api/v1/items/$ITEM_ID/images/Primary?api_key=r-token")
echo "image: $CODE bytes=$(wc -c < "$TMP/poster.out") etag=$ETAG conditional=$CODE304"
echo "people: $(curl -s http://127.0.0.1:18090/api/v1/people -H 'Authorization: Bearer r-token')"
echo "incomplete: $(curl -s http://127.0.0.1:18090/api/v1/incomplete -H 'Authorization: Bearer r-token')"
