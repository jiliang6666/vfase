#!/usr/bin/env bash
# 真实 API 测试：启动实际二进制，通过 HTTP 覆盖管理页、运行期设置、媒体库设置、分析补跑、
# 扫描、查询、筛选、分页、图片条件请求、SSE、错误码与方法不允许。
# 任何断言失败都以非 0 退出。
set -euo pipefail

cd "$(dirname "$0")/.."

PORT=${PORT:-18091}
BASE="http://127.0.0.1:$PORT"
ADMIN="a-token"
READ="r-token"
SERVICE_TZ=${SERVICE_TZ:-UTC}
TMP=$(mktemp -d)
BODY=""
STATUS=""
PID=""
export TZ="$SERVICE_TZ"

fail() {
  echo "FAIL: $*" >&2
  if [ -f "$TMP/server.log" ]; then
    echo "--- server log ---" >&2
    tail -50 "$TMP/server.log" >&2
  fi
  exit 1
}

expect_status() {
  [ "$STATUS" = "$1" ] || fail "$2: HTTP $STATUS, want $1; body=$BODY"
}

expect_code() {
  case "$BODY" in
    *"\"code\":$1"*) ;;
    *) fail "$2: code != $1; body=$BODY" ;;
  esac
}

expect_contains() {
  case "$BODY" in
    *"$1"*) ;;
    *) fail "$2: missing '$1'; body=$BODY" ;;
  esac
}

expect_not_contains() {
  case "$BODY" in
    *"$1"*) fail "$2: unexpected '$1'; body=$BODY" ;;
  esac
}

expect_library_setting() {
  local id=$1 name=$2 enabled=$3 root=$4 second_root=${5:-}
  local entry roots="\"roots\":[\"$root\"]"
  expect_status 200 "library settings $id"
  expect_code 0 "library settings $id"
  expect_contains '"data":{"libraries":[' "library settings array"
  entry=$(printf '%s' "$BODY" | tr '{}' '\n' | grep -F "\"id\":\"$id\"") \
    || fail "library settings missing $id: $BODY"
  if [ -n "$second_root" ]; then
    roots="\"roots\":[\"$root\",\"$second_root\"]"
  fi
  case "$entry" in
    *"\"name\":\"$name\""*) ;;
    *) fail "library $id name should be $name: $entry" ;;
  esac
  case "$entry" in
    *"\"enabled\":$enabled"*) ;;
    *) fail "library $id enabled should be $enabled: $entry" ;;
  esac
  case "$entry" in
    *"$roots"*|*"\"roots\":[\"$second_root\",\"$root\"]"*) ;;
    *) fail "library $id roots differ from expected: $entry" ;;
  esac
}

header_value() {
  local file=$1 name=$2
  tr -d '\r' < "$file" | awk -v wanted="$(printf '%s' "$name" | tr '[:upper:]' '[:lower:]')" '
    tolower($1) == wanted ":" {
      sub(/^[^:]*:[[:space:]]*/, "")
      print
      exit
    }'
}

request() {
  local method=$1 path=$2 token=${3:-} payload=${4:-} ctype=${5:-application/json}
  local args=(-sS -X "$method" -o "$TMP/body" -w '%{http_code}')
  if [ -n "$token" ]; then
    args+=(-H "Authorization: Bearer $token")
  fi
  if [ -n "$payload" ]; then
    args+=(-H "Content-Type: $ctype" -d "$payload")
  fi
  STATUS=$(curl "${args[@]}" "$BASE$path")
  BODY=$(cat "$TMP/body")
}

request_file() {
  local method=$1 path=$2 token=$3 ctype=$4 file=$5
  local args=(-sS -X "$method" -o "$TMP/body" -w '%{http_code}')
  if [ -n "$token" ]; then
    args+=(-H "Authorization: Bearer $token")
  fi
  args+=(-H "Content-Type: $ctype" --data-binary "@$file")
  STATUS=$(curl "${args[@]}" "$BASE$path")
  BODY=$(cat "$TMP/body")
}

item_count() {
  printf '%s' "$1" | grep -o '"metadata_status"' | wc -l | tr -d ' '
}

start_scan() {
  local payload=${1:-'{}'} token=${2:-$ADMIN}
  request POST /api/v1/scan "$token" "$payload"
  expect_status 200 "scan start"
  expect_code 0 "scan start"
  TASK_ID=$(printf '%s' "$BODY" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
  [ -n "$TASK_ID" ] || fail "scan task id missing: $BODY"
}

wait_scan() {
  local attempt
  for attempt in $(seq 1 200); do
    request GET "/api/v1/scan/$TASK_ID" "$READ"
    expect_status 200 "scan status"
    case "$BODY" in
      *'"status":"succeeded"'*) return 0 ;;
      *'"status":"failed"'*) fail "scan failed: $BODY" ;;
    esac
    sleep 0.05
  done
  fail "scan timed out: $BODY"
}

wait_scan_failed() {
  local attempt
  for attempt in $(seq 1 200); do
    request GET "/api/v1/scan/$TASK_ID" "$READ"
    expect_status 200 "scan status"
    case "$BODY" in
      *'"status":"failed"'*)
        expect_contains '"code":1303' "failed scan code"
        return 0
        ;;
      *'"status":"succeeded"'*) fail "scan should have failed: $BODY" ;;
    esac
    sleep 0.05
  done
  fail "failed scan timed out: $BODY"
}

if command -v lsof >/dev/null 2>&1 && lsof -nP -iTCP:"$PORT" -sTCP:LISTEN >/dev/null 2>&1; then
  fail "port $PORT is already in use (set PORT=... to override)"
fi

mkdir -p "$TMP/media/ABC-123" "$TMP/media/DEF-456" "$TMP/empty" "$TMP/data"
printf 'video-bytes' > "$TMP/media/ABC-123/ABC-123.mkv"
cat > "$TMP/media/ABC-123/ABC-123.nfo" <<'NFO'
<?xml version="1.0" encoding="utf-8" standalone="yes"?>
<movie>
  <title>ABC-123 API 测试</title>
  <plot>简介</plot>
  <year>2025</year>
  <runtime>100</runtime>
  <studio>API Studio</studio>
  <genre>Drama</genre>
  <tag>api-tag</tag>
  <actor><name>API Actor</name><role>Lead</role><order>0</order></actor>
</movie>
NFO
printf 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==' \
  | base64 -d > "$TMP/media/ABC-123/poster.png"

printf 'video-bytes-2' > "$TMP/media/DEF-456/DEF-456.mkv"
cat > "$TMP/media/DEF-456/DEF-456.nfo" <<'NFO'
<?xml version="1.0" encoding="utf-8" standalone="yes"?>
<movie>
  <title>DEF-456 待补刮</title>
  <year>2024</year>
  <actor><name>Second Actor</name></actor>
</movie>
NFO

cat > "$TMP/config.json" <<CFG
{
  "listen": "127.0.0.1:$PORT",
  "data_dir": "$TMP/data",
  "tokens": {"read": "$READ", "admin": "$ADMIN"},
  "libraries": [
    {"id": "lib", "name": "API", "roots": ["$TMP/media"]},
    {"id": "empty", "name": "Empty", "roots": ["$TMP/empty"]}
  ],
  "sidecar": {"primary": "nfo", "emit": ["nfo"]},
  "scan": {"workers": 2},
  "analysis": {
    "auto_new": false,
    "backfill_on_start": false,
    "workers": 1,
    "ffmpeg": "$TMP/no-ffmpeg",
    "ffprobe": "$TMP/no-ffprobe"
  }
}
CFG

cat > "$TMP/settings.json" <<JSON
{
  "analysis": {
    "auto_new": false,
    "backfill_on_start": false,
    "workers": 2,
    "frames": 6,
    "width": 72,
    "height": 72,
    "timeout_seconds": 30
  },
  "similarity": {
    "visual": 0.125,
    "rhythm": 0.125,
    "audio": 0.125,
    "tag": 0.125,
    "genre": 0.125,
    "cast": 0.125,
    "series_studio": 0.125,
    "quality": 0.125
  },
  "schedules": {
    "scan": {
      "enabled": false,
      "mode": "daily",
      "interval_minutes": 1440,
      "daily_time": "03:00"
    },
    "analysis": {
      "enabled": false,
      "mode": "interval",
      "interval_minutes": 60,
      "daily_time": "04:00"
    }
  }
}
JSON
sed 's/"mode": "interval"/"mode": "hourly"/' \
  "$TMP/settings.json" > "$TMP/settings-invalid-mode.json"

go build -o "$TMP/vfast" ./cmd/vfast

start_server() {
  "$TMP/vfast" -config "$TMP/config.json" -log-level error > "$TMP/server.log" 2>&1 &
  PID=$!
  local attempt
  for attempt in $(seq 1 100); do
    if curl -sf "$BASE/health" >/dev/null; then
      return 0
    fi
    sleep 0.05
  done
  fail "server did not become ready"
}

stop_server() {
  if [ -n "${PID:-}" ]; then
    kill "$PID" 2>/dev/null || true
    wait "$PID" 2>/dev/null || true
    PID=""
  fi
}

trap stop_server EXIT
start_server

# 健康检查与认证
request GET /health
expect_status 200 health
expect_code 0 health
expect_contains '"message":"ok"' health
curl -sS -D "$TMP/health.headers" -o /dev/null -H 'X-Request-ID: interface-test' "$BASE/health"
REQUEST_ID=$(tr -d '\r' < "$TMP/health.headers" | awk 'tolower($1)=="x-request-id:"{print $2}')
[ "$REQUEST_ID" = "interface-test" ] || fail "request id echo: $REQUEST_ID"
request GET /api/v1/items
expect_status 401 "missing token"
expect_code 1100 "missing token"
request GET /api/v1/items wrong-token
expect_status 401 "invalid token"
expect_code 1101 "invalid token"
request POST /api/v1/scan "$READ" '{}'
expect_status 403 "read token cannot administer"
expect_code 1103 "read token cannot administer"
request GET /api/v1/items "$ADMIN"
expect_status 200 "admin can read"
expect_code 0 "admin can read"
request GET '/api/v1/items?api_key=r-token'
expect_status 200 "query api key"
expect_code 0 "query api key"

# 内嵌管理页：公共静态壳，不携带任何令牌，并带安全响应头
ADMIN_PAGE_STATUS=$(curl -sS -D "$TMP/admin.headers" -o "$TMP/admin.html" -w '%{http_code}' "$BASE/admin")
[ "$ADMIN_PAGE_STATUS" = 200 ] || fail "admin page HTTP $ADMIN_PAGE_STATUS"
[ "$(header_value "$TMP/admin.headers" Content-Type)" = "text/html; charset=utf-8" ] \
  || fail "admin content type: $(header_value "$TMP/admin.headers" Content-Type)"
[ "$(header_value "$TMP/admin.headers" Cache-Control)" = "no-store" ] || fail "admin cache control"
[ "$(header_value "$TMP/admin.headers" X-Content-Type-Options)" = "nosniff" ] || fail "admin nosniff"
[ "$(header_value "$TMP/admin.headers" X-Frame-Options)" = "DENY" ] || fail "admin frame policy"
case "$(header_value "$TMP/admin.headers" Content-Security-Policy)" in
  *"default-src 'self'"*) ;;
  *) fail "admin content security policy missing" ;;
esac
grep -Fq '<!doctype html>' "$TMP/admin.html" || fail "admin html shell missing"
grep -Fq '<title>vfast · 配置</title>' "$TMP/admin.html" || fail "admin title missing"
grep -Fq 'id="token"' "$TMP/admin.html" || fail "admin token field missing"
if grep -Fq "$ADMIN" "$TMP/admin.html" || grep -Fq "$READ" "$TMP/admin.html"; then
  fail "admin static shell must not embed credentials"
fi
request GET /admin/
expect_status 200 "admin page trailing slash"
expect_contains '<!doctype html>' "admin page trailing slash"

# 访问令牌：管理员签发、只读令牌认证、列表不泄露明文、吊销立即生效
request GET /api/v1/tokens
expect_status 401 "tokens missing token"
expect_code 1100 "tokens missing token"
request GET /api/v1/tokens "$READ"
expect_status 403 "tokens read token"
expect_code 1103 "tokens read token"
request GET "/api/v1/tokens?api_key=$ADMIN"
expect_status 401 "tokens query admin token"
expect_code 1100 "tokens query admin token"
request POST /api/v1/tokens "$READ" '{"name":"read-only","role":"read"}'
expect_status 403 "tokens create read token"
expect_code 1103 "tokens create read token"
request POST /api/v1/tokens "$ADMIN" '{"name":" ","role":"read"}'
expect_status 400 "tokens invalid name"
expect_code 1001 "tokens invalid name"
request POST /api/v1/tokens "$ADMIN" '{"name":"bad","role":"owner"}'
expect_status 400 "tokens invalid role"
expect_code 1001 "tokens invalid role"
request POST /api/v1/tokens "$ADMIN" not-json
expect_status 400 "tokens invalid body"
expect_code 1003 "tokens invalid body"
request POST /api/v1/tokens "$ADMIN" '{"name":"API 测试","role":"read"}'
expect_status 200 "tokens create"
expect_code 0 "tokens create"
expect_contains '"item":' "tokens create item"
expect_contains '"role":"read"' "tokens create role"
expect_contains '"token":"vfast_' "tokens create secret"
TOKEN_SECRET=$(printf '%s' "$BODY" | sed -n 's/.*"token":"\([^"]*\)".*/\1/p')
TOKEN_ID=$(printf '%s' "$BODY" | sed -n 's/.*"id":"\([0-9a-f][0-9a-f]*\)".*/\1/p')
[ -n "$TOKEN_SECRET" ] || fail "generated token secret missing: $BODY"
[ -n "$TOKEN_ID" ] || fail "generated token id missing: $BODY"
request GET /api/v1/items "$TOKEN_SECRET"
expect_status 200 "generated read token"
expect_code 0 "generated read token"
request POST /api/v1/scan "$TOKEN_SECRET" '{}'
expect_status 403 "generated read token cannot administer"
expect_code 1103 "generated read token cannot administer"
request POST /api/v1/tokens "$ADMIN" '{"name":"API 写入","role":"write"}'
expect_status 200 "tokens create write"
expect_code 0 "tokens create write"
expect_contains '"role":"write"' "tokens create write role"
expect_contains '"token":"vfast_' "tokens create write secret"
WRITE_TOKEN=$(printf '%s' "$BODY" | sed -n 's/.*"token":"\([^"]*\)".*/\1/p')
WRITE_TOKEN_ID=$(printf '%s' "$BODY" | sed -n 's/.*"id":"\([0-9a-f][0-9a-f]*\)".*/\1/p')
[ -n "$WRITE_TOKEN" ] || fail "generated write token secret missing: $BODY"
[ -n "$WRITE_TOKEN_ID" ] || fail "generated write token id missing: $BODY"
request GET /api/v1/items "$WRITE_TOKEN"
expect_status 200 "generated write token can read"
expect_code 0 "generated write token can read"
request GET "/api/v1/items?api_key=$WRITE_TOKEN"
expect_status 200 "generated write token query"
expect_code 0 "generated write token query"
request GET /api/v1/tokens "$WRITE_TOKEN"
expect_status 403 "tokens list write token"
expect_code 1103 "tokens list write token"
request POST /api/v1/tokens "$WRITE_TOKEN" '{"name":"forbidden","role":"read"}'
expect_status 403 "tokens create write token"
expect_code 1103 "tokens create write token"
request DELETE "/api/v1/tokens/$WRITE_TOKEN_ID" "$WRITE_TOKEN"
expect_status 403 "tokens revoke write token"
expect_code 1103 "tokens revoke write token"
request GET /api/v1/tokens "$ADMIN"
expect_status 200 "tokens list"
expect_code 0 "tokens list"
expect_contains "$TOKEN_ID" "tokens list id"
expect_contains 'API 测试' "tokens list name"
expect_contains "$WRITE_TOKEN_ID" "tokens list write id"
expect_contains 'API 写入' "tokens list write name"
expect_contains '"token_prefix":"vfast_' "tokens list prefix"
expect_not_contains "$TOKEN_SECRET" "tokens list secret"
expect_not_contains "$WRITE_TOKEN" "tokens list write secret"

# 设置与分析补跑的管理端点接受 admin/write Bearer，不接受 ?api_key=
request GET /api/v1/settings
expect_status 401 "settings missing token"
expect_code 1100 "settings missing token"
request GET /api/v1/settings "$READ"
expect_status 403 "settings read token"
expect_code 1103 "settings read token"
request GET "/api/v1/settings?api_key=$ADMIN"
expect_status 401 "settings query admin token"
expect_code 1100 "settings query admin token"
request GET "/api/v1/settings?api_key=$READ"
expect_status 401 "settings query read token"
expect_code 1100 "settings query read token"
request GET "/api/v1/settings?api_key=$WRITE_TOKEN"
expect_status 401 "settings query write token"
expect_code 1100 "settings query write token"

request GET /api/v1/settings "$ADMIN"
expect_status 200 "settings get"
expect_code 0 "settings get"
expect_contains '"can_manage_tokens":true' "settings admin can manage tokens"
for field in analysis similarity schedules runtime default_similarity timezone; do
  expect_contains "\"$field\":" "settings get field $field"
done
for field in auto_new backfill_on_start workers frames width height timeout_seconds; do
  expect_contains "\"$field\":" "settings analysis field $field"
done
for field in visual rhythm audio tag genre cast series_studio quality; do
  expect_contains "\"$field\":" "settings similarity field $field"
done
for field in items analyzed feature_total feature_ok feature_failed pending; do
  expect_contains "\"$field\":" "settings runtime field $field"
done
expect_contains '"mode":"daily"' "settings schedule daily mode"
expect_contains '"interval_minutes":' "settings schedule interval"
expect_contains '"daily_time":"' "settings schedule daily time"
TIMEZONE=$(printf '%s' "$BODY" | sed -n 's/.*"timezone":"\([^"]*\)".*/\1/p')
[ -n "$TIMEZONE" ] || fail "settings timezone missing: $BODY"
case "$TIMEZONE" in
  *"$SERVICE_TZ"*) ;;
  *) fail "settings timezone '$TIMEZONE' does not identify $SERVICE_TZ" ;;
esac
[ "$(printf '%s' "$BODY" | grep -o '"schedules":' | wc -l | tr -d ' ')" -ge 2 ] \
  || fail "settings payload must contain settings schedules and runtime schedules: $BODY"
request GET /api/v1/settings "$WRITE_TOKEN"
expect_status 200 "settings get write token"
expect_code 0 "settings get write token"
expect_contains '"can_manage_tokens":false' "settings write cannot manage tokens"

request_file PUT /api/v1/settings "$READ" application/json "$TMP/settings.json"
expect_status 403 "settings put read token"
expect_code 1103 "settings put read token"
request_file PUT "/api/v1/settings?api_key=$ADMIN" "" application/json "$TMP/settings.json"
expect_status 401 "settings put query admin token"
expect_code 1100 "settings put query admin token"
request_file PUT "/api/v1/settings?api_key=$WRITE_TOKEN" "" application/json "$TMP/settings.json"
expect_status 401 "settings put query write token"
expect_code 1100 "settings put query write token"
request PUT /api/v1/settings "$ADMIN" not-json
expect_status 400 "settings invalid body"
expect_code 1003 "settings invalid body"
request_file PUT /api/v1/settings "$ADMIN" application/json "$TMP/settings-invalid-mode.json"
expect_status 400 "settings invalid mode"
expect_code 1001 "settings invalid mode"
[ ! -f "$TMP/data/settings.json" ] || fail "invalid settings must not persist"

request POST /api/v1/analysis/backfill
expect_status 401 "backfill missing token"
expect_code 1100 "backfill missing token"
request POST /api/v1/analysis/backfill "$READ" '{}'
expect_status 403 "backfill read token"
expect_code 1103 "backfill read token"
request POST "/api/v1/analysis/backfill?api_key=$ADMIN" "" '{}'
expect_status 401 "backfill query admin token"
expect_code 1100 "backfill query admin token"
request POST "/api/v1/analysis/backfill?api_key=$WRITE_TOKEN" "" '{}'
expect_status 401 "backfill query write token"
expect_code 1100 "backfill query write token"
request POST /api/v1/analysis/backfill "$ADMIN" '{}'
expect_status 200 "backfill empty database"
expect_code 0 "backfill empty database"
expect_contains '"queued":0' "backfill empty database"
request POST /api/v1/analysis/backfill "$WRITE_TOKEN" '{}'
expect_status 200 "backfill write token"
expect_code 0 "backfill write token"
expect_contains '"queued":0' "backfill write token"

request_file PUT /api/v1/settings "$ADMIN" application/json "$TMP/settings.json"
expect_status 200 "settings put"
expect_code 0 "settings put"
expect_contains '"auto_new":false' "settings put auto_new"
expect_contains '"workers":2' "settings put workers"
expect_contains '"frames":6' "settings put frames"
expect_contains '"width":72' "settings put width"
expect_contains '"height":72' "settings put height"
expect_contains '"timeout_seconds":30' "settings put timeout"
for field in visual rhythm audio tag genre cast series_studio quality; do
  expect_contains "\"$field\":0.125" "settings put weight $field"
done
expect_contains '"mode":"daily"' "settings put daily schedule"
expect_contains '"mode":"interval"' "settings put interval schedule"
expect_contains '"default_similarity":' "settings put default similarity"
TIMEZONE=$(printf '%s' "$BODY" | sed -n 's/.*"timezone":"\([^"]*\)".*/\1/p')
case "$TIMEZONE" in
  *"$SERVICE_TZ"*) ;;
  *) fail "settings put timezone '$TIMEZONE' does not identify $SERVICE_TZ" ;;
esac
request_file PUT /api/v1/settings "$WRITE_TOKEN" application/json "$TMP/settings.json"
expect_status 200 "settings put write token"
expect_code 0 "settings put write token"
expect_contains '"can_manage_tokens":false' "settings put write cannot manage tokens"

[ -f "$TMP/data/settings.json" ] || fail "settings.json was not persisted"
grep -q '"auto_new": false' "$TMP/data/settings.json" || fail "persisted auto_new"
grep -q '"workers": 2' "$TMP/data/settings.json" || fail "persisted workers"
grep -q '"frames": 6' "$TMP/data/settings.json" || fail "persisted frames"
grep -q '"mode": "interval"' "$TMP/data/settings.json" || fail "persisted schedule mode"
if stat -f '%Lp' "$TMP/data/settings.json" >/dev/null 2>&1; then
  [ "$(stat -f '%Lp' "$TMP/data/settings.json")" = 600 ] || fail "settings.json permissions"
else
  [ "$(stat -c '%a' "$TMP/data/settings.json")" = 600 ] || fail "settings.json permissions"
fi

# workers 数量按启动时设置生效；重启后仍从 data_dir/settings.json 加载
stop_server
start_server
request GET /api/v1/settings "$ADMIN"
expect_status 200 "settings after restart"
expect_code 0 "settings after restart"
expect_contains '"auto_new":false' "settings restart auto_new"
expect_contains '"workers":2' "settings restart workers"
expect_contains '"frames":6' "settings restart frames"
expect_contains '"mode":"interval"' "settings restart schedule"
request GET /api/v1/items "$TOKEN_SECRET"
expect_status 200 "generated token after restart"
expect_code 0 "generated token after restart"
request GET /api/v1/settings "$WRITE_TOKEN"
expect_status 200 "write token after restart"
expect_code 0 "write token after restart"
expect_contains '"can_manage_tokens":false' "write token after restart cannot manage tokens"

# 请求体契约：Content-Type 与大小限制
request POST /api/v1/scan "$ADMIN" '{}' 'text/plain'
expect_status 415 "unsupported content type"
expect_code 1004 "unsupported content type"
head -c 1100000 /dev/zero | tr '\0' 'a' > "$TMP/pad.txt"
{ printf '{"pad":"'; cat "$TMP/pad.txt"; printf '"}'; } > "$TMP/big.json"
request_file POST /api/v1/scan "$ADMIN" application/json "$TMP/big.json"
expect_status 413 "oversized body"
expect_code 1005 "oversized body"

# 扫描与错误分支
request POST /api/v1/scan "$ADMIN" not-json
expect_status 400 "invalid scan body"
expect_code 1003 "invalid scan body"
request POST /api/v1/scan "$ADMIN" '{"library":"missing"}'
expect_status 404 "missing scan library"
expect_code 1700 "missing scan library"
request POST "/api/v1/scan?api_key=$WRITE_TOKEN" "" '{}'
expect_status 401 "scan query write token"
expect_code 1100 "scan query write token"
start_scan '{}'
wait_scan
expect_contains '"added":2' "initial scan added"
expect_contains '"code":0' "initial scan"
start_scan '{}' "$WRITE_TOKEN"
wait_scan
expect_contains '"skipped":2' "write token scan"
request POST "/api/v1/scan?api_key=$ADMIN" "" '{}'
expect_status 200 "scan query admin token"
expect_code 0 "scan query admin token"
TASK_ID=$(printf '%s' "$BODY" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
[ -n "$TASK_ID" ] || fail "admin query scan task id missing: $BODY"
wait_scan
expect_contains '"skipped":2' "scan query admin token compatibility"

# 补跑返回的是持久化入队数；分析后台可继续失败/重试，不依赖 ffmpeg 成功
request POST /api/v1/analysis/backfill "$ADMIN" '{}'
expect_status 200 "analysis backfill"
expect_code 0 "analysis backfill"
BACKFILL_QUEUED=$(printf '%s' "$BODY" | sed -n 's/.*"queued":\([0-9][0-9]*\).*/\1/p')
[ "$BACKFILL_QUEUED" = 2 ] || fail "backfill queued = '$BACKFILL_QUEUED', want 2; body=$BODY"
request GET /api/v1/analysis/status "$READ"
expect_status 200 "analysis backfill persisted"
expect_code 0 "analysis backfill persisted"
expect_contains '"pending":2' "analysis backfill persisted"

# 多库：查询维度、空库扫描、单库扫描别名
request GET /api/v1/libraries "$READ"
expect_code 0 libraries
expect_contains '"id":"empty"' libraries
expect_contains '"items":0' libraries
request GET '/api/v1/items?limit=10&library=empty' "$READ"
expect_code 0 empty-library-filter
[ "$(item_count "$BODY")" = 0 ] || fail "empty library filter: $BODY"
request GET /api/v1/libraries/empty/stats "$READ"
expect_code 0 empty-library-stats
expect_contains '"movies":0' empty-library-stats
start_scan '{"library":"empty"}'
wait_scan
expect_contains '"status":"succeeded"' empty-library-scan
expect_contains '"total":0' empty-library-scan
start_scan '{"library_id":"lib"}'
wait_scan
expect_contains '"skipped":2' library-alias-scan

# 条目、完整性、聚合
request GET '/api/v1/items?limit=10&with_total=true' "$READ"
expect_status 200 items
expect_code 0 items
expect_contains '"total":2' items
[ "$(item_count "$BODY")" = 2 ] || fail "items count: $BODY"
ITEM_ID=$(printf '%s' "$BODY" | grep -o '"id":"[0-9a-f]\{32\}"' | head -1 | cut -d '"' -f4)
[ -n "$ITEM_ID" ] || fail "item id missing: $BODY"

request GET "/api/v1/items/$ITEM_ID" "$READ"
expect_code 0 "item detail"
expect_contains '"metadata_status":"complete"' "item detail"
request GET "/api/v1/items/$ITEM_ID/related" "$READ"
expect_code 0 "item related"
request GET "/api/v1/items/$ITEM_ID/similar?limit=10" "$READ"
expect_status 200 "item similar"
expect_code 0 "item similar"
expect_contains '"items"' "item similar"
request GET "/api/v1/items/$ITEM_ID/similar?limit=x" "$READ"
expect_status 400 "similar bad limit"
expect_code 1001 "similar bad limit"
request GET /api/v1/items/missing/similar "$READ"
expect_status 404 "similar missing item"
expect_code 1200 "similar missing item"
request GET /api/v1/analysis/status "$READ"
expect_status 200 "analysis status"
expect_code 0 "analysis status"
expect_contains '"enabled":true' "analysis status"
expect_contains '"feature_version":1' "analysis status"
request GET /api/v1/items/missing "$READ"
expect_status 404 "missing item"
expect_code 1200 "missing item"

request GET /api/v1/incomplete "$READ"
expect_code 0 incomplete
[ "$(item_count "$BODY")" = 1 ] || fail "incomplete should contain 1 item: $BODY"
expect_contains '"metadata_status":"incomplete"' incomplete

request GET '/api/v1/changes?since=0' "$READ"
expect_code 0 changes
expect_contains "$ITEM_ID" changes

for kind in genres tags studios years; do
  request GET "/api/v1/$kind" "$READ"
  expect_code 0 "$kind"
  expect_contains '"items"' "$kind"
done
request GET /api/v1/studios "$READ"
expect_contains 'API Studio' studios

# 筛选
while IFS='|' read -r query expected; do
  request GET "/api/v1/items?limit=10&$query" "$READ"
  expect_code 0 "filter $query"
  [ "$(item_count "$BODY")" = "$expected" ] || fail "filter $query count: $BODY"
done <<'EOF'
library=lib|2
type=Movie|2
type=Series|0
year=2025|1
year=2024|1
genre=Drama|1
studio=API%20Studio|1
tag=api-tag|1
tag=missing|0
q=API-123|0
q=DEF-456|1
sort=year&order=desc|2
EOF
request GET '/api/v1/items?limit=abc' "$READ"
expect_status 400 "bad limit"
expect_code 1001 "bad limit"
request GET '/api/v1/items?year=x' "$READ"
expect_status 400 "bad year"
expect_code 1001 "bad year"
request GET '/api/v1/items?year=10000' "$READ"
expect_status 400 "out of range year"
expect_code 1002 "out of range year"
request GET '/api/v1/items?type=Bogus' "$READ"
expect_status 400 "bad type"
expect_code 1001 "bad type"
request GET '/api/v1/items?limit=10' "$READ"
expect_code 0 "items without total"
expect_not_contains '"total"' "items without total"

# 游标分页
request GET '/api/v1/items?limit=1' "$READ"
expect_code 0 "page one"
CURSOR=$(printf '%s' "$BODY" | sed -n 's/.*"next_cursor":"\([^"]*\)".*/\1/p')
[ -n "$CURSOR" ] || fail "next_cursor missing: $BODY"
FIRST_ID=$(printf '%s' "$BODY" | grep -o '"id":"[0-9a-f]\{32\}"' | head -1 | cut -d '"' -f4)
CURSOR_URL=$(printf '%s' "$CURSOR" | tr '+/' '-_' | sed 's/=/%3D/g')
request GET "/api/v1/items?limit=1&cursor=$CURSOR_URL" "$READ"
expect_code 0 "page two"
SECOND_ID=$(printf '%s' "$BODY" | grep -o '"id":"[0-9a-f]\{32\}"' | head -1 | cut -d '"' -f4)
[ -n "$SECOND_ID" ] && [ "$FIRST_ID" != "$SECOND_ID" ] || fail "cursor paging duplicated: $BODY"
request GET '/api/v1/items?cursor=bad' "$READ"
expect_status 400 "invalid cursor"
expect_code 1006 "invalid cursor"

# 索引重建/重扫后旧游标仍应可用
start_scan '{}'
wait_scan
expect_contains '"skipped":2' "rescan before cursor reuse"
request GET "/api/v1/items?limit=1&cursor=$CURSOR_URL" "$READ"
expect_code 0 "cursor after rescan"
CURSOR_REUSE_ID=$(printf '%s' "$BODY" | grep -o '"id":"[0-9a-f]\{32\}"' | head -1 | cut -d '"' -f4)
[ "$CURSOR_REUSE_ID" = "$SECOND_ID" ] || fail "cursor changed after rescan: $CURSOR_REUSE_ID != $SECOND_ID"

# 人物
request GET '/api/v1/people?limit=10' "$READ"
expect_code 0 people
[ "$(printf '%s' "$BODY" | grep -o '"total":2' | wc -l | tr -d ' ')" = 1 ] || fail "people total: $BODY"
PERSON_ID=$(printf '%s' "$BODY" | grep -o '"id":"[0-9a-f]\{32\}"' | head -1 | cut -d '"' -f4)
[ -n "$PERSON_ID" ] || fail "person id missing: $BODY"
request GET "/api/v1/people/$PERSON_ID" "$READ"
expect_code 0 person
request GET "/api/v1/people/$PERSON_ID/items" "$READ"
expect_code 0 person-items
request GET "/api/v1/people/$PERSON_ID/related" "$READ"
expect_code 0 person-related
request GET /api/v1/people/missing "$READ"
expect_status 404 "missing person"
expect_code 1200 "missing person"
request GET "/api/v1/people/$PERSON_ID/images/Primary" "$READ"
expect_status 404 "person image missing"
expect_code 1200 "person image missing"
request GET /api/v1/people/missing/images/Primary "$READ"
expect_status 404 "missing person image"
expect_code 1200 "missing person image"
request GET "/api/v1/people?q=API" "$READ"
expect_code 0 person-search
expect_contains '"total":1' person-search
request GET "/api/v1/items?limit=10&person_id=$PERSON_ID" "$READ"
expect_code 0 person-id-alias
[ "$(item_count "$BODY")" = 1 ] || fail "person_id filter: $BODY"

request GET '/api/v1/items?limit=10&person=missing' "$READ"
[ "$(item_count "$BODY")" = 0 ] || fail "missing person filter: $BODY"

# 库、状态
request GET /api/v1/libraries "$READ"
expect_code 0 libraries
expect_contains '"items":2' libraries
request GET /api/v1/libraries/lib/stats "$READ"
expect_code 0 library-stats
expect_contains '"movies":2' library-stats
request GET /api/v1/status "$READ"
expect_code 0 status
expect_contains '"items":2' status

# 图片与条件请求
IMAGE_URL="$BASE/api/v1/items/$ITEM_ID/images/Primary?api_key=$READ"
IMAGE_STATUS=$(curl -sS -o "$TMP/image.out" -w '%{http_code}' "$IMAGE_URL")
[ "$IMAGE_STATUS" = 200 ] || fail "image HTTP $IMAGE_STATUS"
[ "$(wc -c < "$TMP/image.out" | tr -d ' ')" -gt 0 ] || fail "image body empty"
curl -sS -D "$TMP/image.headers" -o /dev/null "$IMAGE_URL"
ETAG=$(tr -d '\r' < "$TMP/image.headers" | awk 'tolower($1)=="etag:"{print $2}')
[ -n "$ETAG" ] || fail "image etag missing"
IMAGE_CT=$(tr -d '\r' < "$TMP/image.headers" | awk 'tolower($1)=="content-type:"{print $2}')
case "$IMAGE_CT" in
  image/png*) ;;
  *) fail "image content type: $IMAGE_CT" ;;
esac
IMAGE_304=$(curl -sS -o /dev/null -w '%{http_code}' -H "If-None-Match: $ETAG" "$IMAGE_URL")
[ "$IMAGE_304" = 304 ] || fail "image conditional HTTP $IMAGE_304"
IMAGE_BAD=$(curl -sS -o /dev/null -w '%{http_code}' "$BASE/api/v1/items/$ITEM_ID/images/Primary?api_key=$READ&index=x")
[ "$IMAGE_BAD" = 400 ] || fail "image bad index HTTP $IMAGE_BAD"
IMAGE_NEG=$(curl -sS -o /dev/null -w '%{http_code}' "$BASE/api/v1/items/$ITEM_ID/images/Primary?api_key=$READ&index=-1")
[ "$IMAGE_NEG" = 400 ] || fail "image negative index HTTP $IMAGE_NEG"
IMAGE_UNKNOWN=$(curl -sS -o /dev/null -w '%{http_code}' "$BASE/api/v1/items/$ITEM_ID/images/Nope?api_key=$READ")
[ "$IMAGE_UNKNOWN" = 404 ] || fail "image unknown type HTTP $IMAGE_UNKNOWN"
RANGE_STATUS=$(curl -sS -H 'Range: bytes=0-1' -o "$TMP/range.out" -w '%{http_code}' "$IMAGE_URL")
[ "$RANGE_STATUS" = 206 ] || fail "image range HTTP $RANGE_STATUS"
[ "$(wc -c < "$TMP/range.out" | tr -d ' ')" = 2 ] || fail "image range length"

# Jellyfin 兼容层：认证、视图、条目、人物、工作室、用户数据、播放会话与计划任务。
request GET "/System/Info?api_key=$ADMIN" ""
expect_status 200 "jellyfin system info"
expect_contains '"Version":"10.11.' "jellyfin version"
request GET "/System/Configuration?api_key=$ADMIN" ""
expect_status 200 "jellyfin configuration"
expect_contains '"MinResumePct":5' "jellyfin resume policy"
request GET "/Users?IsDisabled=false&api_key=$ADMIN" ""
expect_status 200 "jellyfin users"
expect_contains '"Name":"vfast"' "jellyfin user list"
request POST "/Users/AuthenticateByName?api_key=$ADMIN" "" '{"Username":"vfast","Pw":""}'
expect_status 200 "jellyfin authenticate"
expect_contains '"AccessToken":"' "jellyfin access token"
USER_TOKEN=$(printf '%s' "$BODY" | sed -n 's/.*"AccessToken":"\([^"]*\)".*/\1/p')
[ -n "$USER_TOKEN" ] || fail "jellyfin access token missing: $BODY"
USER_ID=7f1b6d8d8b8f4a49a6f7666508f0ad14
request GET "/Users/Me?api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin me"
expect_contains '"Name":"vfast"' "jellyfin me name"
EMBY_ME_STATUS=$(curl -sS -H "X-Emby-Token: $USER_TOKEN" -o "$TMP/emby-me.json" -w '%{http_code}' "$BASE/Users/Me")
[ "$EMBY_ME_STATUS" = 200 ] || fail "jellyfin X-Emby-Token HTTP $EMBY_ME_STATUS"
grep -Fq '"Name":"vfast"' "$TMP/emby-me.json" || fail "jellyfin X-Emby-Token body: $(cat "$TMP/emby-me.json")"
request GET "/UserViews?api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin views"
expect_contains '"CollectionType":"movies"' "jellyfin views collection"
PUBLIC_LIBRARY_ID=$(printf '%s' "$BODY" | grep -o '"Id":"[0-9a-f]\{32\}"' | head -1 | cut -d '"' -f4)
[ -n "$PUBLIC_LIBRARY_ID" ] || fail "public library id missing: $BODY"
request GET "/Users/$USER_ID/Views?api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin legacy views"
request GET "/Library/MediaFolders?api_key=$ADMIN" ""
expect_status 200 "jellyfin media folders"
request GET "/Items/Filters?ParentId=$PUBLIC_LIBRARY_ID&IncludeItemTypes=Movie&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin filters"
expect_contains '"Drama"' "jellyfin filters genres"
request GET "/Items?Recursive=true&IncludeItemTypes=Movie&StartIndex=0&Limit=10&SortBy=DateCreated,SortName&SortOrder=Descending,Ascending&EnableTotalRecordCount=true&EnableUserData=true&EnableImages=true&Fields=Overview,Genres,People,Studios,ProviderIds,Tags,CanDelete&SearchTerm=ABC&ParentId=$PUBLIC_LIBRARY_ID&Genres=Drama&Years=2025&IsFavorite=false&HasOverview=true&UserId=7f1b6d8d8b8f4a49a6f7666508f0ad14&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin items"
expect_contains '"TotalRecordCount":1' "jellyfin items total"
expect_contains '"Id":"'"$ITEM_ID"'"' "jellyfin items item"
expect_contains '"CanDelete":true' "jellyfin items can delete"
request GET "/Items/$ITEM_ID?UserId=7f1b6d8d8b8f4a49a6f7666508f0ad14&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin item detail"
expect_contains '"ImageTags"' "jellyfin item images"
request GET "/Users/7f1b6d8d8b8f4a49a6f7666508f0ad14/Items/$ITEM_ID?api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin legacy item"
request GET "/Items/$ITEM_ID/Similar?Limit=10&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin similar"
request GET "/Items/$ITEM_ID/Ancestors?api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin ancestors"
expect_contains '"CollectionFolder"' "jellyfin ancestor library"
request GET "/Persons?PersonTypes=Actor&EnableImages=true&EnableUserData=true&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin persons"
expect_contains '"Name":"API Actor"' "jellyfin person list"
request GET "/Persons/API%20Actor?api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin person"
request GET "/Studios?StartIndex=0&Limit=500&ParentId=$PUBLIC_LIBRARY_ID&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin studios"
expect_contains '"Name":"API Studio"' "jellyfin studio list"
request GET "/api/v1/api-docs" "$READ" ""
expect_status 200 "api docs"
expect_contains '"group":"Jellyfin"' "api docs compatibility routes"

request GET "/UserItems/$ITEM_ID/UserData?UserId=7f1b6d8d8b8f4a49a6f7666508f0ad14&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin user data"
expect_contains '"PlayCount":0' "jellyfin zero play count"
request POST "/UserFavoriteItems/$ITEM_ID?UserId=7f1b6d8d8b8f4a49a6f7666508f0ad14&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin favorite"
expect_contains '"IsFavorite":true' "jellyfin favorite value"
request DELETE "/Users/7f1b6d8d8b8f4a49a6f7666508f0ad14/FavoriteItems/$ITEM_ID?api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin legacy unfavorite"
expect_contains '"IsFavorite":false' "jellyfin unfavorite value"
request POST "/UserPlayedItems/$ITEM_ID?UserId=7f1b6d8d8b8f4a49a6f7666508f0ad14&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin played"
expect_contains '"Played":true' "jellyfin played value"
request DELETE "/Users/7f1b6d8d8b8f4a49a6f7666508f0ad14/PlayedItems/$ITEM_ID?api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin legacy unplayed"
expect_contains '"Played":false' "jellyfin unplayed value"

request POST "/Items/$ITEM_ID/PlaybackInfo?api_key=$USER_TOKEN" "" \
  '{"UserId":"7f1b6d8d8b8f4a49a6f7666508f0ad14","DeviceProfile":{"Name":"AVScrape"}}'
expect_status 200 "jellyfin playback info"
expect_contains '"MediaSources"' "jellyfin playback sources"
expect_contains '"PlaySessionId"' "jellyfin playback session id"
MEDIA_SOURCE_ID=$(printf '%s' "$BODY" | sed -n 's/.*"MediaSources":\[{"Id":"\([^"]*\)".*/\1/p')
[ -n "$MEDIA_SOURCE_ID" ] || fail "media source id missing: $BODY"
PLAY_SESSION_ID="api-test-session"
PLAY_STATUS=$(curl -sS -H 'Range: bytes=0-1' -o "$TMP/stream.out" -w '%{http_code}' \
  "$BASE/Videos/$ITEM_ID/stream?Static=true&MediaSourceId=$MEDIA_SOURCE_ID&api_key=$READ")
[ "$PLAY_STATUS" = 206 ] || fail "jellyfin stream HTTP $PLAY_STATUS"
[ "$(cat "$TMP/stream.out")" = "vi" ] || fail "jellyfin stream body: $(cat "$TMP/stream.out")"
request POST "/Sessions/Playing?api_key=$USER_TOKEN" "" \
  "{\"ItemId\":\"$ITEM_ID\",\"PlaySessionId\":\"$PLAY_SESSION_ID\",\"PlaylistItemId\":\"api-viewing\",\"PositionTicks\":0,\"PlayMethod\":\"DirectPlay\"}"
expect_status 204 "jellyfin session start"
request GET "/Sessions?deviceId=api-test&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin sessions"
request POST "/Sessions/Playing/Progress?api_key=$USER_TOKEN" "" \
  "{\"ItemId\":\"$ITEM_ID\",\"PlaySessionId\":\"$PLAY_SESSION_ID\",\"PositionTicks\":120000000,\"PlayMethod\":\"DirectPlay\"}"
expect_status 204 "jellyfin session progress"
request GET "/UserItems/$ITEM_ID/UserData?UserId=7f1b6d8d8b8f4a49a6f7666508f0ad14&api_key=$USER_TOKEN" ""
expect_contains '"PlaybackPositionTicks":120000000' "jellyfin progress persisted"
expect_contains '"PlayCount":1' "jellyfin play count"
request GET "/UserItems/Resume?ParentId=$PUBLIC_LIBRARY_ID&Limit=5&UserId=7f1b6d8d8b8f4a49a6f7666508f0ad14&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin resume"
expect_contains "$ITEM_ID" "jellyfin resume item"
request POST "/Sessions/Playing/Ping?PlaySessionId=$PLAY_SESSION_ID&api_key=$USER_TOKEN" ""
expect_status 204 "jellyfin session ping"
request DELETE "/Videos/ActiveEncodings?PlaySessionId=$PLAY_SESSION_ID&api_key=$USER_TOKEN" ""
expect_status 204 "jellyfin stop encoding"
request POST "/Sessions/Playing/Stopped?api_key=$USER_TOKEN" "" \
  "{\"ItemId\":\"$ITEM_ID\",\"PlaySessionId\":\"$PLAY_SESSION_ID\",\"PositionTicks\":180000000}"
expect_status 204 "jellyfin session stopped"
request GET "/Sessions?deviceId=api-test&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin sessions after stop"
expect_not_contains 'api-viewing' "jellyfin stopped session removed"

request GET "/ScheduledTasks?isEnabled=true&api_key=$ADMIN" ""
expect_status 200 "jellyfin scheduled tasks"
expect_contains '"Key":"RefreshLibrary"' "jellyfin refresh task"
request GET "/ScheduledTasks/6f3d780f15134be2a63be6f39d9f4160?api_key=$ADMIN" ""
expect_status 200 "jellyfin scheduled task"
request POST "/ScheduledTasks/Running/6f3d780f15134be2a63be6f39d9f4160?api_key=$ADMIN" ""
expect_status 204 "jellyfin scheduled run"
for attempt in $(seq 1 200); do
  request GET "/ScheduledTasks/6f3d780f15134be2a63be6f39d9f4160?api_key=$ADMIN" ""
  expect_status 200 "jellyfin scheduled progress"
  case "$BODY" in
    *'"State":"Idle"'*'"Status":"Completed"'*) break ;;
  esac
  sleep 0.05
done
expect_contains '"Status":"Completed"' "jellyfin scheduled completed"

request POST "/Items/$ITEM_ID?api_key=$ADMIN" "" \
  "{\"Name\":\"ABC-123 兼容写回\",\"Overview\":\"兼容简介\",\"Tags\":[\"api-tag\"],\"Genres\":[\"Drama\"],\"Studios\":[{\"Name\":\"API Studio\"}],\"People\":[{\"Name\":\"API Actor\",\"Type\":\"Actor\",\"Role\":\"Lead\"}],\"ProviderIds\":{\"AVScrape\":\"ABC-123\"}}"
expect_status 204 "jellyfin metadata write"
request GET "/Items/$ITEM_ID?api_key=$ADMIN" ""
expect_contains '"Name":"ABC-123 兼容写回"' "jellyfin metadata read"
grep -Fq 'ABC-123 兼容写回' "$TMP/media/ABC-123/ABC-123.nfo" || fail "metadata write did not update NFO"
request POST "/Items/$ITEM_ID?api_key=$ADMIN" "" \
  "{\"Name\":\"ABC-123 API 测试\",\"Overview\":\"简介\",\"Tags\":[\"api-tag\"],\"Genres\":[\"Drama\"],\"Studios\":[{\"Name\":\"API Studio\"}],\"People\":[{\"Name\":\"API Actor\",\"Type\":\"Actor\",\"Role\":\"Lead\"}],\"ProviderIds\":{\"AVScrape\":\"ABC-123\"}}"
expect_status 204 "jellyfin metadata restore"
request POST "/Items/$ITEM_ID/Images/Primary/0?api_key=$ADMIN" "" \
  "$(base64 < "$TMP/media/ABC-123/poster.png" | tr -d '\n')" "image/jpeg"
expect_status 204 "jellyfin image upload"
IMAGE_COMPAT=$(curl -sS -o "$TMP/compat-image.out" -w '%{http_code}' \
  "$BASE/Items/$ITEM_ID/Images/Primary?api_key=$READ")
[ "$IMAGE_COMPAT" = 200 ] || fail "jellyfin image HTTP $IMAGE_COMPAT"

# SSE：先建立连接，再触发扫描，读取事件流
curl -sN --max-time 3 "$BASE/api/v1/events?api_key=$READ" > "$TMP/events.txt" &
SSE_PID=$!
sleep 0.3
start_scan '{}'
wait_scan
wait "$SSE_PID" 2>/dev/null || true
grep -q 'event: scan' "$TMP/events.txt" || fail "SSE scan event missing: $(cat "$TMP/events.txt")"
curl -sN --max-time 1 -H 'Last-Event-ID: 0' "$BASE/api/v1/events?api_key=$READ" > "$TMP/replay.txt" || true
grep -q 'event: scan' "$TMP/replay.txt" || fail "SSE replay missing: $(cat "$TMP/replay.txt")"

# 重扫应全部跳过
start_scan '{}'
wait_scan
expect_contains '"skipped":2' "rescan skipped"

# 根目录不可访问：扫描任务失败，且不得清空已有条目
mv "$TMP/media" "$TMP/media-offline"
start_scan '{}'
wait_scan_failed
expect_contains '"status":"failed"' "failed scan task"
request GET '/api/v1/items?limit=10' "$READ"
[ "$(item_count "$BODY")" = 2 ] || fail "failed scan should not remove items: $BODY"
mv "$TMP/media-offline" "$TMP/media"
start_scan '{}'
wait_scan
expect_contains '"skipped":2' "recovery scan"

# 删除媒体文件后扫描应同步移除条目
mv "$TMP/media/DEF-456/DEF-456.mkv" "$TMP/removed.mkv"
start_scan '{}'
wait_scan
expect_contains '"removed":1' "removal scan"
request GET '/api/v1/items?limit=10' "$READ"
[ "$(item_count "$BODY")" = 1 ] || fail "item not removed: $BODY"

# 契约错误分支
request POST /api/v1/items "$ADMIN"
expect_status 405 "method not allowed"
expect_code 1008 "method not allowed"
request POST "/api/v1/items/$ITEM_ID/similar" "$ADMIN"
expect_status 405 "similar method not allowed"
expect_code 1008 "similar method not allowed"
request GET /api/v1/openapi.json "$READ"
expect_status 200 "openapi"
expect_contains '"openapi":"3.1.0"' "openapi version"
expect_contains '"/Items/{id}"' "openapi compatibility paths"
request GET /no/such/route "$READ"
expect_status 404 "unknown route"
expect_code 1200 "unknown route"
request GET /api/v1/scan/missing "$READ"
expect_status 404 "missing task"
expect_code 1300 "missing task"

request DELETE "/api/v1/tokens/$TOKEN_ID" "$ADMIN"
expect_status 200 "revoke generated token"
expect_code 0 "revoke generated token"
expect_contains '"revoked_at":' "revoke generated token timestamp"
request GET /api/v1/items "$TOKEN_SECRET"
expect_status 401 "revoked token"
expect_code 1101 "revoked token"
request DELETE "/api/v1/tokens/$TOKEN_ID" "$ADMIN"
expect_status 200 "idempotent token revoke"
expect_code 0 "idempotent token revoke"

# 媒体库设置：新库的条目在原有索引断言结束后再写入。
LIBRARY_SETTINGS=/api/v1/library-settings
MULTI_ID=Multi_test-2
MULTI_PATH="$LIBRARY_SETTINGS/$MULTI_ID"
ROOT_ONE="$TMP/multi-one"
ROOT_TWO="$TMP/multi-two"
VIDEO_ONE="$ROOT_ONE/ROOT-001.mkv"
VIDEO_TWO="$ROOT_TWO/ROOT-002.mkv"
mkdir -p "$ROOT_ONE" "$ROOT_TWO"
printf 'first-root-media' > "$VIDEO_ONE"
printf 'second-root-media' > "$VIDEO_TWO"
printf '<movie><title>ROOT-001</title></movie>\n' > "$ROOT_ONE/ROOT-001.nfo"
printf '<movie><title>ROOT-002</title></movie>\n' > "$ROOT_TWO/ROOT-002.nfo"
MULTI_PAYLOAD="{\"name\":\"Multi Root\",\"enabled\":true,\"roots\":[\"$ROOT_ONE\",\"$ROOT_TWO\"]}"
cp "$TMP/config.json" "$TMP/config.original.json"

for method in GET PUT; do
  endpoint=$LIBRARY_SETTINGS
  payload=""
  if [ "$method" = PUT ]; then
    endpoint=$MULTI_PATH
    payload=$MULTI_PAYLOAD
  fi
  request "$method" "$endpoint" "" "$payload"
  expect_status 401 "library settings $method missing token"
  expect_code 1100 "library settings $method missing token"
  request "$method" "$endpoint" "$READ" "$payload"
  expect_status 403 "library settings $method read token"
  expect_code 1103 "library settings $method read token"
  request "$method" "$endpoint?api_key=$ADMIN" "" "$payload"
  expect_status 401 "library settings $method query admin token"
  expect_code 1100 "library settings $method query admin token"
  request "$method" "$endpoint?api_key=$WRITE_TOKEN" "" "$payload"
  expect_status 401 "library settings $method query write token"
  expect_code 1100 "library settings $method query write token"
done

request DELETE "$LIBRARY_SETTINGS/$MULTI_ID" "" ""
expect_status 401 "library settings delete missing token"
expect_code 1100 "library settings delete missing token"
request DELETE "$LIBRARY_SETTINGS/$MULTI_ID" "$READ" ""
expect_status 403 "library settings delete read token"
expect_code 1103 "library settings delete read token"
request DELETE "$LIBRARY_SETTINGS/$MULTI_ID?api_key=$ADMIN" "" ""
expect_status 401 "library settings delete query admin token"
expect_code 1100 "library settings delete query admin token"

request GET "$LIBRARY_SETTINGS" "$ADMIN"
expect_library_setting lib API true "$TMP/media"
expect_library_setting empty Empty true "$TMP/empty"
expect_not_contains "\"id\":\"$MULTI_ID\"" "library settings before create"
request GET "$LIBRARY_SETTINGS" "$WRITE_TOKEN"
expect_status 200 "library settings write token"
expect_code 0 "library settings write token"
expect_library_setting lib API true "$TMP/media"
expect_library_setting empty Empty true "$TMP/empty"
request PUT "$MULTI_PATH" "$ADMIN" not-json
expect_status 400 "library settings invalid JSON"
expect_code 1003 "library settings invalid JSON"
request PUT "$LIBRARY_SETTINGS/bad.id" "$ADMIN" "$MULTI_PAYLOAD"
expect_status 400 "library settings invalid ID"
expect_code 1001 "library settings invalid ID"
while IFS='|' read -r description invalid_payload; do
  request PUT "$MULTI_PATH" "$ADMIN" "$invalid_payload"
  expect_status 400 "library settings $description"
  expect_code 1001 "library settings $description"
done <<EOF
blank name|{"name":" ","enabled":true,"roots":["$ROOT_ONE"]}
missing roots|{"name":"Invalid","enabled":true,"roots":[]}
relative root|{"name":"Invalid","enabled":true,"roots":["relative"]}
duplicate root|{"name":"Invalid","enabled":true,"roots":["$TMP/media/."]}
nested root|{"name":"Invalid","enabled":true,"roots":["$TMP/media/ABC-123"]}
EOF
if [ -f "$TMP/data/libraries.json" ] && grep -Fq "$MULTI_ID" "$TMP/data/libraries.json"; then
  fail "invalid library settings must not persist"
fi

request PUT "$MULTI_PATH" "$ADMIN" "$MULTI_PAYLOAD"
expect_library_setting "$MULTI_ID" "Multi Root" true "$ROOT_ONE" "$ROOT_TWO"
expect_library_setting lib API true "$TMP/media"
expect_library_setting empty Empty true "$TMP/empty"
[ -f "$TMP/data/libraries.json" ] || fail "libraries.json was not persisted"
request GET /api/v1/libraries "$READ"
expect_status 200 "created library read view"
expect_code 0 "created library read view"
expect_contains "\"id\":\"$MULTI_ID\"" "created library hot apply"
request GET "$LIBRARY_SETTINGS" "$ADMIN"
expect_library_setting "$MULTI_ID" "Multi Root" true "$ROOT_ONE" "$ROOT_TWO"

start_scan "{\"library\":\"$MULTI_ID\"}"
expect_contains "\"library_id\":\"$MULTI_ID\"" "multi-root scan target"
wait_scan
expect_contains '"added":2' "multi-root scan added"

request GET "/api/v1/items?library=$MULTI_ID&with_total=true" "$READ"
expect_status 200 "multi-root query"
expect_code 0 "multi-root query"
[ "$(item_count "$BODY")" = 2 ] || fail "multi-root query should return two items: $BODY"
for media_name in ROOT-001 ROOT-002; do
  request GET "/api/v1/items?library=$MULTI_ID&q=$media_name" "$READ"
  expect_status 200 "multi-root query $media_name"
  expect_code 0 "multi-root query $media_name"
  [ "$(item_count "$BODY")" = 1 ] || fail "multi-root query should return $media_name: $BODY"
  expect_contains "\"name\":\"$media_name\"" "multi-root query $media_name"
  expect_contains "\"library_id\":\"$MULTI_ID\"" "multi-root query $media_name"
done

request PUT "$MULTI_PATH" "$ADMIN" "{\"name\":\"One Root\",\"enabled\":true,\"roots\":[\"$ROOT_ONE\"]}"
expect_library_setting "$MULTI_ID" "One Root" true "$ROOT_ONE"
start_scan "{\"library\":\"$MULTI_ID\"}"
wait_scan
expect_contains '"removed":1' "removed-root scan"
request GET "/api/v1/items?library=$MULTI_ID" "$READ"
expect_status 200 "removed-root query"
expect_code 0 "removed-root query"
[ "$(item_count "$BODY")" = 1 ] || fail "removed-root query should return one item: $BODY"
expect_contains '"name":"ROOT-001"' "removed-root query"
expect_not_contains 'ROOT-002' "removed-root query"
[ "$(cat "$VIDEO_TWO")" = "second-root-media" ] || fail "removed root media must stay on disk"

request PUT "$LIBRARY_SETTINGS/empty" "$WRITE_TOKEN" \
  "{\"name\":\"Disabled Empty\",\"enabled\":false,\"roots\":[\"$TMP/empty\"]}"
expect_library_setting empty "Disabled Empty" false "$TMP/empty"
cmp -s "$TMP/config.original.json" "$TMP/config.json" || fail "library settings must not modify config.json"
stop_server
start_server
request GET "$LIBRARY_SETTINGS" "$ADMIN"
expect_library_setting "$MULTI_ID" "One Root" true "$ROOT_ONE"
expect_library_setting empty "Disabled Empty" false "$TMP/empty"
expect_library_setting lib API true "$TMP/media"
request GET "$LIBRARY_SETTINGS" "$WRITE_TOKEN"
expect_status 200 "write token library settings after restart"
expect_code 0 "write token library settings after restart"
expect_library_setting empty "Disabled Empty" false "$TMP/empty"
start_scan "{\"library\":\"$MULTI_ID\"}"
wait_scan
expect_contains '"total":1' "multi-root configuration after restart"

request DELETE "$MULTI_PATH" "$WRITE_TOKEN" ""
expect_status 200 "library settings delete"
expect_code 0 "library settings delete"
expect_contains '"deleted_items":1' "library settings delete item count"
expect_not_contains "\"id\":\"$MULTI_ID\"" "library settings delete removes library"
request GET "/api/v1/items?library=$MULTI_ID" "$READ"
expect_status 200 "deleted library query"
expect_code 0 "deleted library query"
[ "$(item_count "$BODY")" = 0 ] || fail "deleted library items remain: $BODY"
[ "$(cat "$VIDEO_ONE")" = "first-root-media" ] || fail "deleted library media must stay on disk"

stop_server
start_server
request GET "$LIBRARY_SETTINGS" "$ADMIN"
expect_status 200 "library settings after delete restart"
expect_code 0 "library settings after delete restart"
expect_not_contains "\"id\":\"$MULTI_ID\"" "deleted library tombstone after restart"
expect_library_setting lib API true "$TMP/media"

request DELETE "$LIBRARY_SETTINGS/lib" "$ADMIN" ""
expect_status 200 "delete base library"
expect_code 0 "delete base library"
expect_contains '"deleted_items":1' "delete base library item count"
expect_not_contains '"id":"lib"' "delete base library removes library"
request GET /api/v1/items "$READ"
expect_status 200 "items after base library delete"
expect_code 0 "items after base library delete"
[ "$(item_count "$BODY")" = 0 ] || fail "base library items remain: $BODY"
[ "$(cat "$TMP/media/ABC-123/ABC-123.mkv")" = "video-bytes" ] || fail "base library media must stay on disk"

# 单条删除必须真实移除媒体文件，并在下一次查询中消失。
COMPAT_LIBRARY=compat-delete
COMPAT_ROOT="$TMP/compat-delete"
mkdir -p "$COMPAT_ROOT/CP-001"
printf 'compat-delete-media' > "$COMPAT_ROOT/CP-001/CP-001.mkv"
cat > "$COMPAT_ROOT/CP-001/CP-001.nfo" <<'NFO'
<movie><title>CP-001 Compat Delete</title><year>2026</year></movie>
NFO
request PUT "/api/v1/library-settings/$COMPAT_LIBRARY" "$ADMIN" \
  "{\"name\":\"Compat Delete\",\"enabled\":true,\"roots\":[\"$COMPAT_ROOT\"]}"
expect_status 200 "compat delete library create"
expect_code 0 "compat delete library create"
start_scan "{\"library\":\"$COMPAT_LIBRARY\"}"
wait_scan
request GET "/api/v1/items?library=$COMPAT_LIBRARY&with_total=true" "$READ"
expect_status 200 "compat delete item list"
COMPAT_ITEM_ID=$(printf '%s' "$BODY" | grep -o '"id":"[0-9a-f]\{32\}"' | head -1 | cut -d '"' -f4)
[ -n "$COMPAT_ITEM_ID" ] || fail "compat delete item id missing: $BODY"
request DELETE "/Items/$COMPAT_ITEM_ID?api_key=$ADMIN" ""
expect_status 204 "jellyfin item delete"
[ ! -f "$COMPAT_ROOT/CP-001/CP-001.mkv" ] || fail "jellyfin delete left media file"
request GET "/Items/$COMPAT_ITEM_ID?api_key=$ADMIN" ""
expect_status 404 "jellyfin deleted item missing"
request DELETE "/api/v1/library-settings/$COMPAT_LIBRARY" "$ADMIN" ""
expect_status 200 "compat delete library cleanup"

request DELETE "/api/v1/tokens/$WRITE_TOKEN_ID" "$ADMIN"
expect_status 200 "revoke write token"
expect_code 0 "revoke write token"
expect_contains '"revoked_at":' "revoke write token timestamp"
request GET /api/v1/items "$WRITE_TOKEN"
expect_status 401 "revoked write token"
expect_code 1101 "revoked write token"

echo "API tests passed (port $PORT, admin page/settings/library-settings/backfill/tokens, write token auth, scans, SSE, ETag, cursor)"
