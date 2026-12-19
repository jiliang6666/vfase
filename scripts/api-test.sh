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
DEFAULT_USER_ID=7f1b6d8d8b8f4a49a6f7666508f0ad14
SERVICE_TZ=${SERVICE_TZ:-UTC}
TMP=$(mktemp -d)
BODY=""
STATUS=""
PID=""
HISTORY_SOURCE_PID=""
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

watched_milliseconds_from_body() {
  local label=$1 matches count value
  matches=$(printf '%s' "$BODY" | grep -o '"watched_milliseconds":[0-9][0-9]*' || true)
  count=$(printf '%s\n' "$matches" | sed '/^$/d' | wc -l | tr -d ' ')
  [ "$count" = 1 ] || fail "$label: expected exactly one watched_milliseconds, got $count; body=$BODY"
  value=${matches#*:}
  printf '%s' "$value"
}

movie_watched_milliseconds() {
  local count
  request GET "/api/v1/movies?q=ABC-123&limit=10" "$READ"
  expect_status 200 "movie watched milliseconds"
  expect_code 0 "movie watched milliseconds"
  count=$(printf '%s' "$BODY" | grep -o '"user_data":' | wc -l | tr -d ' ' || true)
  [ "$count" = 1 ] || fail "movie watched milliseconds: q=ABC-123 returned $count movies; body=$BODY"
  expect_contains "\"id\":\"$ITEM_ID\"" "movie watched milliseconds fixture"
  watched_milliseconds_from_body "movie watched milliseconds"
}

overview_watched_milliseconds() {
  request GET "/api/v1/overview?user_id=$DEFAULT_USER_ID" "$READ"
  expect_status 200 "overview watched milliseconds"
  expect_code 0 "overview watched milliseconds"
  watched_milliseconds_from_body "overview watched milliseconds"
}

expect_watched_delta() {
  local before=$1 after=$2 minimum=$3 maximum=$4 label=$5 delta
  delta=$((after - before))
  [ "$delta" -ge "$minimum" ] || fail "$label: watched delta $delta ms < $minimum ms"
  [ "$delta" -le "$maximum" ] || fail "$label: watched delta $delta ms > $maximum ms"
}

movie_user_data_json() {
  local label=$1 value
  value=$(printf '%s' "$BODY" | grep -o '"user_data":{[^}]*}' | head -1 || true)
  [ -n "$value" ] || fail "$label: user_data missing; body=$BODY"
  printf '%s' "$value"
}

expect_movie_user_data_rating() {
  local want=$1 label=$2 object actual
  object=$(movie_user_data_json "$label")
  actual=$(printf '%s' "$object" | grep -o '"rating":[0-9][0-9.]*' | head -1 | cut -d: -f2)
  [ "$actual" = "$want" ] || fail "$label: user_data rating '$actual', want '$want'; user_data=$object; body=$BODY"
}

expect_movie_user_data_unrated() {
  local label=$1 object
  object=$(movie_user_data_json "$label")
  case "$object" in
    *'"rating":'*) fail "$label: unrated user_data has rating; user_data=$object; body=$BODY" ;;
  esac
}

similar_body_normalized() {
  printf '%s' "$1" | sed -E 's/("recommendation":\{"id":")[^"]*"/\1<ignored>"/g'
}

attribution_view_json() {
  local id=$1 label=$2 value
  value=$(printf '%s' "$BODY" | grep -o "\"recommendation_id\":\"$id\"[^}]*" | head -1 || true)
  [ -n "$value" ] || fail "$label: attribution $id missing; body=$BODY"
  printf '%s' "$value"
}

body_item_ids() {
  printf '%s' "$1" | grep -o '"id":"[0-9a-f]\{32\}"' | cut -d '"' -f4 || true
}

similar_candidate_count() {
  printf '%s' "$1" | grep -o '"recommendation":' | wc -l | tr -d ' '
}

expect_similar_score_fields() {
  local label=$1 candidates field matches count value
  candidates=$(similar_candidate_count "$BODY")
  [ "$candidates" -ge 1 ] || fail "$label: no similar candidates; body=$BODY"
  for field in rating_score feedback_score; do
    matches=$(printf '%s' "$BODY" | grep -o "\"$field\":[-0-9.]*" || true)
    count=$(printf '%s\n' "$matches" | sed '/^$/d' | wc -l | tr -d ' ')
    [ "$count" = "$candidates" ] \
      || fail "$label: $field appears $count times for $candidates candidates; body=$BODY"
    for value in $matches; do
      value=${value#*:}
      awk -v score="$value" 'BEGIN { exit !(score >= 0 && score <= 1) }' \
        || fail "$label: $field '$value' outside 0-1; body=$BODY"
    done
  done
}

feedback_object_for() {
  local key=$1 value=$2 label=$3 object
  object=$(printf '%s' "$BODY" | grep -o "\"$key\":\"$value\"[^}]*" | head -1 || true)
  [ -n "$object" ] || fail "$label: $key=$value missing; body=$BODY"
  printf '%s' "$object"
}

start_scan() {
  local payload=${1:-'{}'} token=${2:-$ADMIN}
  request POST /api/v1/scan "$token" "$payload"
  expect_status 200 "scan start"
  expect_code 0 "scan start"
  expect_contains '"percent":0,' "scan starts at zero"
  TASK_ID=$(printf '%s' "$BODY" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
  [ -n "$TASK_ID" ] || fail "scan task id missing: $BODY"
}

wait_scan() {
  local attempt
  for attempt in $(seq 1 200); do
    request GET "/api/v1/scan/$TASK_ID" "$READ"
    expect_status 200 "scan status"
    case "$BODY" in
      *'"status":"succeeded"'*)
        expect_contains '"percent":100,' "successful scan reaches 100 percent"
        return 0
        ;;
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

wait_schedule_history() {
  local attempt
  for attempt in $(seq 1 100); do
    request GET /api/v1/schedules "$READ"
    expect_status 200 "schedule history poll"
    case "$BODY" in
      *'"trigger":"manual"'*'"status":"succeeded"'*) return 0 ;;
    esac
    sleep 0.05
  done
  fail "schedule history did not reach succeeded: $BODY"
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

cat > "$TMP/no-ffprobe" <<'SH'
#!/bin/sh
case "$*" in
  *format=duration*)
    work_dir=$(dirname "$0")
    : > "$work_dir/analysis-started"
    while [ ! -f "$work_dir/analysis-release" ]; do sleep 0.05; done
    printf '{"format":{"duration":"10.0"}}\n'
    exit 0
    ;;
  *frame=pts_time*) printf '0.000000\n5.000000\n'; exit 0 ;;
esac
exit 1
SH
chmod +x "$TMP/no-ffprobe"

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

stop_history_source() {
  if [ -n "$HISTORY_SOURCE_PID" ]; then
    kill "$HISTORY_SOURCE_PID" 2>/dev/null || true
    wait "$HISTORY_SOURCE_PID" 2>/dev/null || true
    HISTORY_SOURCE_PID=""
  fi
}

trap 'stop_history_source; stop_server' EXIT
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
request GET "/api/v1/tokens/$TOKEN_ID/secret" "$READ"
expect_status 403 "token secret read role"
expect_code 1103 "token secret read role"
request GET "/api/v1/tokens/$TOKEN_ID/secret" "$ADMIN"
expect_status 200 "token secret copy"
expect_code 0 "token secret copy"
expect_contains "\"token\":\"$TOKEN_SECRET\"" "token secret value"
request GET "/api/v1/tokens/missing/secret" "$ADMIN"
expect_status 404 "token secret missing"
expect_code 1200 "token secret missing"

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
request GET /api/v1/library-settings "$ADMIN"
expect_status 200 "initial library scan progress"
expect_contains '"scan_progress":{}' "initial library scan progress"
start_scan '{}'
wait_scan
expect_contains '"added":2' "initial scan added"
expect_contains '"code":0' "initial scan"
request GET /api/v1/library-settings "$ADMIN"
expect_status 200 "full library scan progress"
expect_contains "\"lib\":{\"task_id\":\"$TASK_ID\",\"status\":\"succeeded\",\"phase\":\"done\",\"processed\":2,\"total\":2,\"percent\":100" "full scan lib progress"
expect_contains "\"empty\":{\"task_id\":\"$TASK_ID\",\"status\":\"succeeded\",\"phase\":\"done\",\"processed\":0,\"total\":0,\"percent\":100" "full scan empty progress"

# 定时任务：状态、手动触发、实际扫描与持久历史
request GET /api/v1/schedules "$READ"
expect_status 200 "schedules list"
expect_code 0 "schedules list"
expect_contains '"name":"scan"' "schedules scan"
expect_contains '"name":"analysis"' "schedules analysis"
expect_contains '"history":[' "schedules history"
request POST /api/v1/schedules/missing/run "$ADMIN" '{}'
expect_status 404 "schedule unknown run"
expect_code 1200 "schedule unknown run"
request POST /api/v1/schedules/scan/run "$READ" '{}'
expect_status 403 "schedule manual read role"
expect_code 1103 "schedule manual read role"
request POST /api/v1/schedules/scan/run "$ADMIN" '{}'
expect_status 200 "schedule manual scan"
expect_code 0 "schedule manual scan"
expect_contains '"task_id":"' "schedule manual task id"
TASK_ID=$(printf '%s' "$BODY" | sed -n 's/.*"task_id":"\([^"]*\)".*/\1/p')
[ -n "$TASK_ID" ] || fail "schedule manual scan task id missing: $BODY"
wait_scan
wait_schedule_history
request GET /api/v1/schedules "$READ"
expect_status 200 "schedules after manual scan"
expect_code 0 "schedules after manual scan"
expect_contains '"trigger":"manual"' "schedule manual history trigger"
expect_contains '"status":"succeeded"' "schedule manual history status"

request GET /api/v1/settings "$ADMIN"
expect_status 200 "settings indexed counts"
expect_contains '"items":2' "settings indexed item count"
expect_contains '"types":{"Movie":2}' "settings indexed movie count"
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
for _ in $(seq 1 100); do
  [ ! -f "$TMP/analysis-started" ] || break
  sleep 0.05
done
[ -f "$TMP/analysis-started" ] || fail "analysis worker did not start"
request POST /api/v1/analysis/backfill "$ADMIN" '{}'
expect_status 200 "analysis backfill during active worker"
expect_code 0 "analysis backfill during active worker"
expect_contains '"queued":0' "active analysis does not enqueue jobs"
expect_contains '"skipped":"analysis_running"' "active analysis reports skipped backfill"
request POST /api/v1/schedules/analysis/run "$ADMIN" '{}'
expect_status 200 "scheduled backfill during active worker"
expect_code 0 "scheduled backfill during active worker"
expect_contains '正在分析视频，已跳过本次补跑' "scheduled backfill reports skipped analysis"
request GET /api/v1/schedules "$READ"
expect_status 200 "skipped analysis schedule history"
expect_contains '"last_state":"skipped"' "schedule recorded skipped analysis"

# 视频没变就不该重复分析：改 sidecar 让扫描指纹变化，补跑必须零入队。
cat > "$TMP/no-ffmpeg" <<'SH'
#!/bin/sh
case "$*" in
  *rawvideo*) dd if=/dev/zero bs=1048576 count=1 2>/dev/null ;;
  *s16le*) dd if=/dev/zero bs=32000 count=1 2>/dev/null ;;
  *) exit 1 ;;
esac
SH
chmod +x "$TMP/no-ffmpeg"
: > "$TMP/analysis-release"
PENDING=1
for _ in $(seq 1 200); do
  request GET /api/v1/analysis/status "$READ"
  PENDING=$(printf '%s' "$BODY" | sed -n 's/.*"pending":\([0-9][0-9]*\).*/\1/p')
  [ "$PENDING" = 0 ] && break
  sleep 0.1
done
[ "$PENDING" = 0 ] || fail "analysis did not finish: $BODY"
expect_contains '"ok":2' "analysis produced features"
for _ in $(seq 1 50); do
  request GET /api/v1/settings "$ADMIN"
  if [[ "$BODY" == *'"analyzed":2'* ]]; then break; fi
  sleep 0.1
done
expect_contains '"analyzed":2' "analysis features entered the index"

printf '\n<!-- fingerprint change -->\n' >> "$TMP/media/ABC-123/ABC-123.nfo"
printf '\n<!-- fingerprint change -->\n' >> "$TMP/media/DEF-456/DEF-456.nfo"
start_scan '{}'
wait_scan
request POST /api/v1/analysis/backfill "$ADMIN" '{}'
expect_status 200 "analysis backfill after scan change"
expect_code 0 "analysis backfill after scan change"
expect_contains '"queued":0' "scan change does not requeue analyzed items"
request GET /api/v1/settings "$ADMIN"
expect_contains '"analyzed":2' "analyzed count survives scan change"
mv "$TMP/no-ffmpeg" "$TMP/used-ffmpeg"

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
request GET /api/v1/library-settings "$ADMIN"
expect_status 200 "single library scan progress"
expect_contains "\"empty\":{\"task_id\":\"$TASK_ID\",\"status\":\"succeeded\",\"phase\":\"done\"" "single scan updates empty"
expect_not_contains "\"lib\":{\"task_id\":\"$TASK_ID\"" "single scan leaves lib progress unchanged"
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

request GET "/api/v1/movies?limit=1" "$READ"
expect_status 200 "movie page summary"
expect_code 0 "movie page summary"
expect_contains '"total":2' "movie page summary total"
expect_contains '"summary":{"total":2,"unplayed":2}' "movie page summary counts"
expect_contains '"limit":1' "movie page summary limit"

request GET "/api/v1/items/$ITEM_ID" "$READ"
expect_code 0 "item detail"
expect_contains '"metadata_status":"complete"' "item detail"

# 管理台影片记录：用户列表、观看记录写入、筛选与错误分支
request GET /api/v1/users "$READ"
expect_status 200 "movie users"
expect_code 0 "movie users"
expect_contains '"id":"7f1b6d8d8b8f4a49a6f7666508f0ad14"' "movie default user"
request PUT "/api/v1/movies/$ITEM_ID" "$READ" '{"played":true}'
expect_status 403 "movie update read role"
expect_code 1103 "movie update read role"
request PUT "/api/v1/movies/$ITEM_ID" "$ADMIN" '{}'
expect_status 400 "movie update empty"
expect_code 1001 "movie update empty"
request PUT "/api/v1/movies/$ITEM_ID" "$ADMIN" '{"user_id":"missing","played":true}'
expect_status 400 "movie update missing user"
expect_code 1001 "movie update missing user"
request PUT "/api/v1/movies/$ITEM_ID" "$ADMIN" '{"last_played_date":"not-a-date"}'
expect_status 400 "movie update bad date"
expect_code 1001 "movie update bad date"
request PUT "/api/v1/movies/missing" "$ADMIN" '{"played":true}'
expect_status 404 "movie update missing item"
expect_code 1200 "movie update missing item"
request PUT "/api/v1/movies/$ITEM_ID" "$ADMIN" \
  '{"playback_position_ticks":600000000,"played":false,"is_favorite":true,"play_count":3,"last_played_date":"2026-02-03T04:05:06Z"}'
expect_status 200 "movie update"
expect_code 0 "movie update"
expect_contains '"playback_position_ticks":600000000' "movie update position"
expect_contains '"play_count":3' "movie update play count"
expect_contains '"is_favorite":true' "movie update favorite"
request GET '/api/v1/movies?status=resume&limit=10' "$READ"
expect_status 200 "movie status resume filter"
expect_code 0 "movie status resume filter"
expect_contains "$ITEM_ID" "movie status resume item"
expect_contains '"resume":1' "movie status resume summary"
request GET '/api/v1/movies?favorite=true&limit=10' "$READ"
expect_status 200 "movie favorite filter"
expect_code 0 "movie favorite filter"
expect_contains "$ITEM_ID" "movie favorite item"
expect_contains '"favorites":1' "movie favorite summary"
request PUT "/api/v1/movies/$ITEM_ID" "$ADMIN" '{"played":true,"playback_position_ticks":0}'
expect_status 200 "movie played update"
expect_code 0 "movie played update"
expect_contains '"progress_pct":100' "movie played progress"
request GET '/api/v1/movies?watched=true&limit=10' "$READ"
expect_code 0 "movie watched filter"
expect_contains "$ITEM_ID" "movie watched item"
request GET '/api/v1/movies?status=watched&limit=10' "$READ"
expect_code 0 "movie status watched filter"
expect_contains "$ITEM_ID" "movie status watched item"
request GET '/api/v1/movies?status=unplayed&limit=10' "$READ"
expect_code 0 "movie status unplayed filter"
expect_not_contains "$ITEM_ID" "movie status unplayed item"
request GET '/api/v1/movies?status=invalid&limit=10' "$READ"
expect_status 400 "movie status invalid"
expect_code 1001 "movie status invalid"
request PUT "/api/v1/movies/$ITEM_ID" "$ADMIN" \
  '{"playback_position_ticks":0,"played":false,"is_favorite":false,"play_count":0,"last_played_date":""}'
expect_status 200 "movie reset default user"
expect_code 0 "movie reset default user"

# 用户评分：1–5 半星、null 清除、省略保留，并与收藏独立。
request GET '/api/v1/movies?q=ABC-123&limit=10' "$READ"
expect_status 200 "movie rating initially unrated"
expect_code 0 "movie rating initially unrated"
expect_movie_user_data_unrated "movie rating initially unrated"
while IFS= read -r invalid_rating; do
  request PUT "/api/v1/items/$ITEM_ID/user-data" "$ADMIN" "{\"rating\":$invalid_rating}"
  expect_status 400 "native rating invalid $invalid_rating"
  expect_code 1001 "native rating invalid $invalid_rating"
done <<'EOF'
0
5.5
3.25
"4"
EOF
for valid_rating in 1 5 4.5; do
  request PUT "/api/v1/items/$ITEM_ID/user-data" "$ADMIN" "{\"rating\":$valid_rating}"
  expect_status 200 "native rating $valid_rating"
  expect_code 0 "native rating $valid_rating"
  expect_contains "\"rating\":$valid_rating" "native rating $valid_rating"
done
request GET '/api/v1/movies?q=ABC-123&limit=10' "$READ"
expect_status 200 "movie rating item readback"
expect_code 0 "movie rating item readback"
expect_movie_user_data_rating 4.5 "movie rating item readback"
request PUT "/api/v1/items/$ITEM_ID/user-data" "$ADMIN" '{"play_count":0}'
expect_status 200 "native rating omitted preserve"
expect_code 0 "native rating omitted preserve"
expect_contains '"rating":4.5' "native rating omitted preserve"
request PUT "/api/v1/movies/$ITEM_ID" "$ADMIN" '{"is_favorite":true}'
expect_status 200 "movie rating favorite independent"
expect_code 0 "movie rating favorite independent"
expect_contains '"is_favorite":true' "movie rating favorite independent"
expect_movie_user_data_rating 4.5 "movie rating favorite independent"
request PUT "/api/v1/movies/$ITEM_ID" "$ADMIN" '{"is_favorite":false}'
expect_status 200 "movie rating unfavorite preserve"
expect_code 0 "movie rating unfavorite preserve"
expect_not_contains '"is_favorite":true' "movie rating unfavorite preserve"
expect_movie_user_data_rating 4.5 "movie rating unfavorite preserve"
request PUT "/api/v1/movies/$ITEM_ID" "$ADMIN" '{"rating":3.5}'
expect_status 200 "movie rating update"
expect_code 0 "movie rating update"
expect_movie_user_data_rating 3.5 "movie rating update"
request GET '/api/v1/movies?q=ABC-123&limit=10' "$READ"
expect_status 200 "movie rating update readback"
expect_code 0 "movie rating update readback"
expect_movie_user_data_rating 3.5 "movie rating update readback"
request PUT "/api/v1/items/$ITEM_ID/user-data" "$ADMIN" '{"rating":null}'
expect_status 200 "native rating null clear"
expect_code 0 "native rating null clear"
expect_not_contains '"rating":' "native rating null clear"
request GET '/api/v1/movies?q=ABC-123&limit=10' "$READ"
expect_status 200 "movie rating cleared readback"
expect_code 0 "movie rating cleared readback"
expect_movie_user_data_unrated "movie rating cleared readback"

MOVIE_WATCHED_BASELINE=$(movie_watched_milliseconds)
OVERVIEW_WATCHED_BASELINE=$(overview_watched_milliseconds)
[ "$MOVIE_WATCHED_BASELINE" -eq "$OVERVIEW_WATCHED_BASELINE" ] \
  || fail "initial watched milliseconds differ: movie=$MOVIE_WATCHED_BASELINE overview=$OVERVIEW_WATCHED_BASELINE"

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

request PUT "/api/v1/items/$ITEM_ID/user-data" "$ADMIN" '{"played":true}'
expect_status 200 "recommendation seed played"
expect_code 0 "recommendation seed played"
request GET "/api/v1/recommendations?limit=10&track=false" "$READ"
expect_status 200 "recommendations list"
expect_code 0 "recommendations list"
RECOMMENDATION_SEEDS=$(printf '%s' "$BODY" | grep -o '"seed_count":[0-9]*' | head -1 | cut -d: -f2)
[ "${RECOMMENDATION_SEEDS:-0}" -ge 1 ] || fail "recommendations: seed_count=$RECOMMENDATION_SEEDS; body=$BODY"
RECOMMENDATION_CANDIDATES=$(similar_candidate_count "$BODY")
[ "$RECOMMENDATION_CANDIDATES" -ge 1 ] || fail "recommendations: no candidates; body=$BODY"
expect_contains '"seed_matches":' "recommendations seed matches"
expect_contains '"source_item_id"' "recommendations source seed"
expect_contains '"weight":0.6' "recommendations watched seed weight"
RECOMMENDATION_SEEN=$(printf '%s' "$BODY" | grep -o "\"id\":\"$ITEM_ID\"" | wc -l | tr -d ' ')
[ "$RECOMMENDATION_SEEN" = 1 ] || fail "recommendations: watched item appears $RECOMMENDATION_SEEN times; body=$BODY"
request GET "/api/v1/recommendations?limit=x" "$READ"
expect_status 400 "recommendations bad limit"
expect_code 1001 "recommendations bad limit"
request GET "/api/v1/recommendations?seed_limit=0" "$READ"
expect_status 400 "recommendations bad seed limit"
expect_code 1002 "recommendations bad seed limit"
request GET "/api/v1/recommendations?cursor=broken" "$READ"
expect_status 400 "recommendations broken cursor"
expect_code 1006 "recommendations broken cursor"
request GET "/api/v1/recommendations?user_id=missing-user" "$READ"
expect_status 400 "recommendations missing user"
expect_code 1001 "recommendations missing user"
request GET "/api/v1/recommendations?library_id=missing-lib" "$READ"
expect_status 404 "recommendations missing library"
expect_code 1700 "recommendations missing library"
request GET "/api/v1/items/$ITEM_ID/recommendations?limit=10&track=false" "$READ"
expect_status 200 "item recommendations"
expect_code 0 "item recommendations"
expect_contains '"items"' "item recommendations"
request GET "/api/v1/items/$ITEM_ID/recommendations?cursor=broken" "$READ"
expect_status 400 "item recommendations broken cursor"
expect_code 1006 "item recommendations broken cursor"
request GET "/api/v1/items/missing/recommendations" "$READ"
expect_status 404 "item recommendations missing item"
expect_code 1200 "item recommendations missing item"
request GET "/api/v1/recommendations?mode=diverse&limit=10&track=false" "$READ"
expect_status 200 "recommendations diverse"
expect_code 0 "recommendations diverse"
expect_contains '"mode":"diverse"' "recommendations diverse"
request GET "/api/v1/recommendations?limit=10&track=false&quality_weight=0.5&freshness_weight=0.5&max_per_actor=1" "$READ"
expect_status 200 "recommendations weighted"
expect_code 0 "recommendations weighted"
request PUT "/api/v1/items/$ITEM_ID/user-data" "$ADMIN" '{"rating":5}'
request GET "/api/v1/recommendations?mode=rewatch&limit=10" "$READ"
expect_status 200 "recommendations rewatch"
expect_code 0 "recommendations rewatch"
expect_contains '"mode":"rewatch"' "recommendations rewatch"
expect_contains '"total":' "recommendations rewatch"
request GET "/api/v1/recommendations?mode=watchlist&limit=10" "$READ"
expect_status 200 "recommendations watchlist"
expect_code 0 "recommendations watchlist"
expect_contains '"mode":"watchlist"' "recommendations watchlist"
request GET "/api/v1/recommendations?mode=daily&track=false" "$READ"
expect_status 200 "recommendations daily"
expect_code 0 "recommendations daily"
expect_contains '"mode":"daily"' "recommendations daily"
expect_contains '"day":"' "recommendations daily day"
DAILY_CANDIDATES=$(similar_candidate_count "$BODY")
[ "$DAILY_CANDIDATES" -ge 1 ] || fail "recommendations: daily has no candidates; body=$BODY"
DAILY_ORDER=$(printf '%s' "$BODY" | grep -o '"item_id":"[^"]*"' | tr '\n' ' ')
request GET "/api/v1/recommendations?mode=daily&track=false" "$READ"
expect_status 200 "recommendations daily repeat"
expect_code 0 "recommendations daily repeat"
DAILY_ORDER_REPEAT=$(printf '%s' "$BODY" | grep -o '"item_id":"[^"]*"' | tr '\n' ' ')
[ "$DAILY_ORDER" = "$DAILY_ORDER_REPEAT" ] \
  || fail "recommendations: daily changed within one day; body=$BODY"
request GET "/api/v1/recommendations?mode=daily&limit=0" "$READ"
expect_status 400 "recommendations daily bad limit"
expect_code 1002 "recommendations daily bad limit"
request PUT "/api/v1/items/$ITEM_ID/user-data" "$ADMIN" '{"rating":null}'
request GET "/api/v1/recommendations?mode=bogus" "$READ"
expect_status 400 "recommendations bad mode"
expect_code 1001 "recommendations bad mode"
request GET "/api/v1/recommendations?quality_weight=1.5" "$READ"
expect_status 400 "recommendations bad quality weight"
expect_code 1002 "recommendations bad quality weight"
request GET "/api/v1/recommendations?max_per_actor=99" "$READ"
expect_status 400 "recommendations bad actor limit"
expect_code 1002 "recommendations bad actor limit"
request GET "/api/v1/items/$ITEM_ID/series-recommendations?limit=10" "$READ"
expect_status 200 "item series recommendations"
expect_code 0 "item series recommendations"
expect_contains '"episodes"' "item series recommendations"
expect_contains '"titles"' "item series recommendations"
request GET "/api/v1/items/missing/series-recommendations" "$READ"
expect_status 404 "item series recommendations missing item"
expect_code 1200 "item series recommendations missing item"
request PUT "/api/v1/items/$ITEM_ID/user-data" "$ADMIN" '{"played":false}'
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
request GET '/api/v1/changes?after_revision=0' "$READ"
expect_code 0 changes_revision
expect_contains "$ITEM_ID" changes_revision
expect_contains 'next_revision' changes_revision

for kind in genres tags studios years; do
  request GET "/api/v1/$kind" "$READ"
  expect_code 0 "$kind"
  expect_contains '"items"' "$kind"
  request GET "/api/v1/$kind?library=lib&type=Movie" "$READ"
  expect_code 0 "$kind library-type filter"
  expect_contains '"items"' "$kind library-type filter"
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
request GET "/api/v1/people?person_type=Actor&limit=10" "$READ"
expect_code 0 person-type
expect_contains "\"id\":\"$PERSON_ID\"" person-type
request PUT "/api/v1/people/$PERSON_ID/metadata" "$ADMIN" \
  '{"overview":"API actor overview","birth_date":"2000-01-02","tags":["native"],"provider_ids":{"tmdb":"person-42"}}'
expect_status 200 "person metadata"
expect_code 0 person metadata
expect_contains '"overview":"API actor overview"' "person metadata overview"
expect_contains '"tags":["native"]' "person metadata tags"
expect_contains '"provider_ids":{"tmdb":"person-42"}' "person metadata provider ids"
request GET "/api/v1/people/$PERSON_ID" "$READ"
expect_status 200 "person metadata readback"
expect_code 0 "person metadata readback"
expect_contains '"birth_date":"2000-01-02"' "person metadata readback birth date"
request PUT "/api/v1/people/$PERSON_ID/user-data" "$ADMIN" '{"is_favorite":true}'
expect_status 200 "person favorite"
expect_code 0 "person favorite"
expect_contains '"is_favorite":true' "person favorite response"
request GET "/api/v1/people?person_type=Actor&favorite=true&user_id=$DEFAULT_USER_ID" "$READ"
expect_code 0 "person favorite filter"
expect_contains "\"id\":\"$PERSON_ID\"" "person favorite filter actor"

request GET "/api/v1/items?limit=10&person_id=$PERSON_ID" "$READ"
expect_code 0 person-id-alias
[ "$(item_count "$BODY")" = 1 ] || fail "person_id filter: $BODY"
request GET "/api/v1/items?limit=10&person_ids=$PERSON_ID&person_type=Actor&offset=0" "$READ"
expect_code 0 person-ids
[ "$(item_count "$BODY")" = 1 ] || fail "person_ids filter: $BODY"
request GET "/api/v1/items?limit=10&ids=$ITEM_ID&offset=0&user_id=$DEFAULT_USER_ID" "$READ"
expect_code 0 ids-offset-userdata
expect_contains "\"id\":\"$ITEM_ID\"" "ids filter item"
expect_contains '"user_data":' "ids filter user_data"
request GET "/api/v1/items?limit=10&offset=1&with_total=true" "$READ"
expect_code 0 offset-total
expect_contains '"total":2' "offset filter total"
request GET "/api/v1/items?limit=10&sort=runtime&order=desc&offset=0" "$READ"
expect_code 0 runtime-sort
request GET "/api/v1/items?limit=10&sort=random&offset=0" "$READ"
expect_code 0 random-sort
request PUT "/api/v1/items/$ITEM_ID/user-data" "$ADMIN" '{"last_played_date":"2026-02-01T00:00:00Z"}'
expect_status 200 "played sort fixture"
expect_code 0 "played sort fixture"
request GET "/api/v1/items?limit=10&sort=played&order=desc&offset=0&user_id=$DEFAULT_USER_ID" "$READ"
expect_code 0 played-sort
expect_contains "\"id\":\"$ITEM_ID\"" played-sort
request GET "/api/v1/items/$ITEM_ID?view=playback_state&user_id=$DEFAULT_USER_ID" "$READ"
expect_code 0 playback-state
expect_contains "\"id\":\"$ITEM_ID\"" playback-state
expect_contains '"library_id"' playback-state
expect_contains '"runtime_ticks"' playback-state
request GET "/api/v1/items/$ITEM_ID" "$ADMIN"
expect_code 0 can-delete
expect_contains '"can_delete":true' can-delete
request DELETE "/api/v1/items/$ITEM_ID" "$READ"
expect_status 403 "delete requires write access"
expect_code 1103 "delete requires write access"

request GET '/api/v1/items?limit=10&person=missing' "$READ"
[ "$(item_count "$BODY")" = 0 ] || fail "missing person filter: $BODY"

# 库、状态
request GET /api/v1/libraries "$READ"
expect_code 0 libraries
expect_contains '"items":2' libraries
expect_contains '"cover_mode":"latest"' "libraries cover_mode"
expect_contains '"poster":{' "libraries poster"
expect_contains '"thumb":{' "libraries thumb"
expect_contains '"source":"item"' "libraries auto cover source"
request GET '/api/v1/libraries?cover_mode=invalid' "$READ"
expect_status 400 "libraries invalid cover_mode"
expect_code 1001 "libraries invalid cover_mode"
request GET /api/v1/libraries/lib/stats "$READ"
expect_code 0 library-stats
expect_contains '"movies":2' library-stats
expect_contains '"playable_items":2' library-stats
expect_contains '"titles":2' library-stats
request GET /api/v1/status "$READ"
expect_code 0 status
expect_contains '"items":2' status
expect_contains '"playable_items":2' status
expect_contains '"titles":2' status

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

# 媒体库封面图片：读取、上传自定义封面、删除回退与错误分支
LIB_IMG_URL="$BASE/api/v1/libraries/lib/images/poster?api_key=$READ"
LIB_IMG_STATUS=$(curl -sS -D "$TMP/lib_img.headers" -o "$TMP/lib_img.out" -w '%{http_code}' "$LIB_IMG_URL")
[ "$LIB_IMG_STATUS" = 200 ] || fail "library cover HTTP $LIB_IMG_STATUS"
LIB_IMG_ETAG=$(header_value "$TMP/lib_img.headers" ETag)
[ -n "$LIB_IMG_ETAG" ] || fail "library cover etag missing"
LIB_IMG_304=$(curl -sS -o /dev/null -w '%{http_code}' -H "If-None-Match: $LIB_IMG_ETAG" "$LIB_IMG_URL")
[ "$LIB_IMG_304" = 304 ] || fail "library cover conditional HTTP $LIB_IMG_304"
request GET /api/v1/libraries/missing/images/poster "$READ"
expect_status 404 "library cover missing library"
expect_code 1700 "library cover missing library"
request GET /api/v1/libraries/lib/images/banner "$READ"
expect_status 400 "library cover invalid slot"
expect_code 1001 "library cover invalid slot"
request_file POST /api/v1/libraries/lib/images/poster "$ADMIN" image/png "$TMP/image.out"
expect_status 200 "upload library custom poster"
expect_code 0 "upload library custom poster"
expect_contains '"source":"custom_upload"' "upload library custom poster source"
request GET /api/v1/libraries "$READ"
expect_status 200 "libraries after custom upload"
expect_contains '"source":"custom_upload"' "libraries reflect custom upload"
request POST /api/v1/libraries/lib/images/poster "$ADMIN" "not-an-image" text/plain
expect_status 415 "upload library custom poster invalid media type"
expect_code 1004 "upload library custom poster invalid media type"
request DELETE /api/v1/libraries/lib/images/poster "$ADMIN"
expect_status 200 "delete library custom poster"
expect_code 0 "delete library custom poster"
expect_contains '"deleted":true' "delete library custom poster payload"
request DELETE /api/v1/libraries/lib/images/poster "$ADMIN"
expect_status 404 "delete missing library custom poster"
expect_code 1200 "delete missing library custom poster"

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
expect_contains '2024' "jellyfin filters years include 2024"
expect_contains '2025' "jellyfin filters years include 2025"
request GET "/Items?Ids=$ITEM_ID,$SECOND_ID&IncludeItemTypes=Movie&Genres=Drama&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin ids with filters"
expect_contains '"TotalRecordCount":1' "jellyfin ids with filters total"
expect_contains '"Id":"'"$ITEM_ID"'"' "jellyfin ids with filters item"
expect_not_contains '"Id":"'"$SECOND_ID"'"' "jellyfin ids with filters excludes other item"
request GET "/Items?Recursive=true&IncludeItemTypes=Movie&StartIndex=0&Limit=1&SortBy=DatePlayed&SortOrder=Descending&UserId=$USER_ID&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin date played page"
expect_contains '"TotalRecordCount":2' "jellyfin date played page total"
expect_contains '"Id":"'"$ITEM_ID"'"' "jellyfin date played page first item"
expect_not_contains '"Id":"'"$SECOND_ID"'"' "jellyfin date played page limit"
expect_contains '"UserData":' "jellyfin date played page user data"
request GET "/Items?Recursive=true&IncludeItemTypes=Movie&StartIndex=0&Limit=10&SortBy=DateCreated,SortName&SortOrder=Descending,Ascending&EnableTotalRecordCount=true&EnableUserData=true&EnableImages=true&Fields=Overview,Genres,People,Studios,ProviderIds,Tags,CanDelete&SearchTerm=ABC&ParentId=$PUBLIC_LIBRARY_ID&Genres=Drama&Years=2025&IsFavorite=false&HasOverview=true&UserId=7f1b6d8d8b8f4a49a6f7666508f0ad14&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin items"
expect_contains '"TotalRecordCount":1' "jellyfin items total"
expect_contains '"Id":"'"$ITEM_ID"'"' "jellyfin items item"
expect_contains '"CanDelete":true' "jellyfin items can delete"
request GET "/Items?Ids=$ITEM_ID&EnableImages=false&EnableUserData=false&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin light item"
expect_contains '"Id":"'"$ITEM_ID"'"' "jellyfin light item id"
expect_not_contains '"ImageTags"' "jellyfin light item omits image tags"
expect_not_contains '"UserData"' "jellyfin light item omits user data"
request GET "/Items/Latest?UserId=$USER_ID&Limit=1&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin latest"
expect_contains '"Id":"' "jellyfin latest item"
expect_contains '"DateCreated"' "jellyfin latest date"
request GET "/Items/Latest?UserId=missing&api_key=$USER_TOKEN" ""
expect_status 404 "jellyfin latest unknown user"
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
expect_contains '"/api/v1/jellyfin/history-sync"' "api docs history sync"
expect_contains '"request_content_type":"application/json"' "api docs request content type"
expect_contains '"request_headers":' "api docs request headers"
expect_contains '"parameters":' "api docs request parameters"
expect_contains '"responses":' "api docs response details"
expect_contains '"request_example":' "api docs request examples"

go build -o "$TMP/jellyfin-source" ./scripts/testdata/jellyfin_source.go
"$TMP/jellyfin-source" > "$TMP/jellyfin-source.url" 2> "$TMP/jellyfin-source.log" &
HISTORY_SOURCE_PID=$!
for attempt in $(seq 1 100); do
  [ ! -s "$TMP/jellyfin-source.url" ] || break
  sleep 0.05
done
[ -s "$TMP/jellyfin-source.url" ] || fail "Jellyfin source fixture failed to start"
HISTORY_SOURCE_URL=$(cat "$TMP/jellyfin-source.url")
HISTORY_SYNC=/api/v1/jellyfin/history-sync
HISTORY_PAYLOAD="{\"url\":\"$HISTORY_SOURCE_URL\",\"api_key\":\"fixture-jellyfin-key\"}"
request POST "$HISTORY_SYNC" "$WRITE_TOKEN" "$HISTORY_PAYLOAD"
expect_status 403 "history sync requires admin"
request POST "$HISTORY_SYNC" "$ADMIN" "{\"url\":\"$HISTORY_SOURCE_URL\",\"api_key\":\"rejected-key\"}"
expect_status 502 "history sync upstream rejection"
expect_code 1810 "history sync upstream rejection"
expect_not_contains 'rejected-key' "history sync redacts key"
request POST "$HISTORY_SYNC" "$ADMIN" "${HISTORY_PAYLOAD%\}},\"fields\":[]}"
expect_status 400 "history sync rejects empty selection"
expect_code 1001 "history sync empty selection"
request POST "$HISTORY_SYNC" "$ADMIN" "${HISTORY_PAYLOAD%\}},\"fields\":[\"user_profiles\"]}"
expect_status 200 "history sync profiles only"
expect_contains '"users":1' "history sync imports one user"
expect_contains '"written":0' "profile sync does not write playing data"
request GET /Users "$ADMIN"
HISTORY_USER=$(printf '%s' "$BODY" | sed -n 's/.*"Id":"\([0-9a-f]*\)","Name":"Jellyfin 测试用户".*/\1/p')
[ -n "$HISTORY_USER" ] || fail "imported user missing"
expect_contains '"LastLoginDate":"2025-01-02T03:04:05Z"' "imported profile login date"
HISTORY_DATA="/UserItems/$ITEM_ID/UserData?UserId=$HISTORY_USER"
request GET "/Users?api_key=$WRITE_TOKEN" ""
expect_status 200 "write key lists imported profile"
expect_contains "$HISTORY_USER" "write key sees imported profile"
request GET /Users "$READ"
expect_status 200 "read key lists own scope"
expect_not_contains "$HISTORY_USER" "read key cannot see imported profiles"
request POST "/Items/$ITEM_ID/PlaybackInfo?api_key=$WRITE_TOKEN" "" "{\"UserId\":\"$HISTORY_USER\"}"
expect_status 200 "write key plays as imported profile"
expect_contains "\"UserId\":\"$HISTORY_USER\"" "playback selected imported profile"
request POST "$HISTORY_DATA&api_key=$READ" "" '{"Played":true}'
expect_status 403 "read key cannot write imported user data"

expect_history() {
  request GET "$HISTORY_DATA" "$ADMIN"
  expect_status 200 "read imported user data"
  expect_contains "\"PlaybackPositionTicks\":$1" "selected playback progress"
  expect_contains "\"PlayCount\":$2" "selected play count"
  expect_contains "\"Played\":$3" "selected watched state"
  expect_contains "\"IsFavorite\":$4" "selected favorite status"
  if [ "$#" -eq 5 ]; then
    expect_contains "\"LastPlayedDate\":\"$5\"" "selected last played date"
  else
    expect_not_contains '"LastPlayedDate"' "unselected last played date"
  fi
}

sync_history_field() {
  request POST "$HISTORY_SYNC" "$ADMIN" "${HISTORY_PAYLOAD%\}},\"fields\":[\"$1\"]}"
  expect_status 200 "history sync $1"
  expect_contains '"matched":1' "history sync $1 matches media across mount paths"
  if [ "$1" = "favorites" ]; then
    expect_contains '"written":2' "history sync $1 writes movie and actor favorites"
  else
    expect_contains '"written":1' "history sync $1 writes one item"
  fi
}

expect_history 0 0 false false
sync_history_field playback_progress
expect_history 234500000 0 false false
sync_history_field play_count
expect_history 234500000 4 false false
sync_history_field favorites
expect_contains '"people_matched":1' "history sync favorites matches actor"
request POST "$HISTORY_SYNC" "$ADMIN" "${HISTORY_PAYLOAD%\}},\"fields\":[\"people_profiles\"]}"
expect_status 200 "history sync people_profiles"
expect_contains '"people_profiles_updated":1' "history sync updates actor profile"
expect_contains '"people_avatars_synced":1' "history sync downloads actor avatar"
request GET "/api/v1/people/$PERSON_ID" "$READ"
expect_status 200 "read synced actor profile"
expect_contains '"original_name":"Fixture Original"' "synced actor original name"
expect_contains '"JellyfinTag"' "synced actor tag"
request GET "/api/v1/people/$PERSON_ID/images/Primary" "$READ"
expect_status 200 "read synced actor avatar"
PERSON_RESIZE_URL="$BASE/api/v1/people/$PERSON_ID/images/Primary?maxWidth=16&api_key=$READ"
PERSON_RESIZE_STATUS=$(curl -sS -D "$TMP/person.hdr" -o "$TMP/person.jpg" -w '%{http_code}' "$PERSON_RESIZE_URL")
[ "$PERSON_RESIZE_STATUS" = 200 ] || fail "person thumbnail resize HTTP $PERSON_RESIZE_STATUS"
[ -s "$TMP/person.jpg" ] || fail "person thumbnail resize returned empty body"
PERSON_304=$(curl -sS -o /dev/null -w '%{http_code}' -H "If-None-Match: $(header_value "$TMP/person.hdr" ETag)" "$PERSON_RESIZE_URL")
[ "$PERSON_304" = 304 ] || fail "person thumbnail 304 expected 304, got $PERSON_304"
request GET "/api/v1/people/$PERSON_ID/images/Primary?maxWidth=bad" "$READ"
expect_status 400 "person image invalid maxWidth"
expect_code 1001 "person image invalid maxWidth"
expect_history 234500000 4 false true
sync_history_field played
expect_history 234500000 4 true true
sync_history_field last_played
expect_history 234500000 4 true true '2025-01-02T03:04:05Z'
request POST "$HISTORY_SYNC" "$ADMIN" "$HISTORY_PAYLOAD"
expect_status 200 "history sync legacy default repeats all fields"
expect_contains '"written":0' "history sync repeat does not add plays"
expect_contains '"unchanged":2' "history sync counts unchanged movie and actor records"
stop_history_source

request GET "/UserItems/$ITEM_ID/UserData?UserId=7f1b6d8d8b8f4a49a6f7666508f0ad14&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin user data"
expect_contains '"PlayCount":0' "jellyfin zero play count"
request POST "/UserFavoriteItems/$ITEM_ID?UserId=7f1b6d8d8b8f4a49a6f7666508f0ad14&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin favorite"
expect_contains '"IsFavorite":true' "jellyfin favorite value"
request GET "/Items?IncludeItemTypes=Movie&IsFavorite=true&UserId=$USER_ID&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin favorite filter"
expect_contains '"TotalRecordCount":1' "jellyfin favorite filter total"
expect_contains '"Id":"'"$ITEM_ID"'"' "jellyfin favorite filter item"
request DELETE "/Users/7f1b6d8d8b8f4a49a6f7666508f0ad14/FavoriteItems/$ITEM_ID?api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin legacy unfavorite"
expect_contains '"IsFavorite":false' "jellyfin unfavorite value"
request GET "/Items?IncludeItemTypes=Movie&IsFavorite=true&UserId=$USER_ID&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin favorite filter after reset"
expect_contains '"TotalRecordCount":0' "jellyfin favorite filter after reset total"
request POST "/UserPlayedItems/$ITEM_ID?UserId=7f1b6d8d8b8f4a49a6f7666508f0ad14&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin played"
expect_contains '"Played":true' "jellyfin played value"
request GET "/Items?IncludeItemTypes=Movie&IsPlayed=true&UserId=$USER_ID&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin played filter"
expect_contains '"TotalRecordCount":1' "jellyfin played filter total"
expect_contains '"Id":"'"$ITEM_ID"'"' "jellyfin played filter item"
request DELETE "/Users/7f1b6d8d8b8f4a49a6f7666508f0ad14/PlayedItems/$ITEM_ID?api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin legacy unplayed"
expect_contains '"Played":false' "jellyfin unplayed value"
request GET "/Items?IncludeItemTypes=Movie&IsPlayed=true&UserId=$USER_ID&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin played filter after reset"
expect_contains '"TotalRecordCount":0' "jellyfin played filter after reset total"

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
JELLYFIN_WATCH_BEFORE=$(movie_watched_milliseconds)
request POST "/Sessions/Playing?api_key=$USER_TOKEN" "" \
  "{\"ItemId\":\"$ITEM_ID\",\"PlaySessionId\":\"$PLAY_SESSION_ID\",\"PlaylistItemId\":\"api-viewing\",\"PositionTicks\":0,\"PlayMethod\":\"DirectPlay\"}"
expect_status 204 "jellyfin session start"
sleep 1.2
request GET "/Sessions?deviceId=api-test&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin sessions"
request POST "/Sessions/Playing/Progress?api_key=$USER_TOKEN" "" \
  "{\"ItemId\":\"$ITEM_ID\",\"PlaySessionId\":\"$PLAY_SESSION_ID\",\"PositionTicks\":10000000,\"PlayMethod\":\"DirectPlay\"}"
expect_status 204 "jellyfin session progress"
request GET "/UserItems/$ITEM_ID/UserData?UserId=7f1b6d8d8b8f4a49a6f7666508f0ad14&api_key=$USER_TOKEN" ""
expect_contains '"PlaybackPositionTicks":10000000' "jellyfin progress persisted"
expect_contains '"PlayCount":1' "jellyfin play count"
request GET "/UserItems/Resume?ParentId=$PUBLIC_LIBRARY_ID&Limit=5&UserId=7f1b6d8d8b8f4a49a6f7666508f0ad14&api_key=$USER_TOKEN" ""
expect_status 200 "jellyfin resume"
expect_contains "$ITEM_ID" "jellyfin resume item"
sleep 1.2
request POST "/Sessions/Playing/Progress?api_key=$USER_TOKEN" "" \
  "{\"ItemId\":\"$ITEM_ID\",\"PlaySessionId\":\"$PLAY_SESSION_ID\",\"PositionTicks\":20000000,\"PlayMethod\":\"DirectPlay\"}"
expect_status 204 "jellyfin second session progress"
request POST "/Sessions/Playing/Ping?PlaySessionId=$PLAY_SESSION_ID&api_key=$USER_TOKEN" ""
expect_status 204 "jellyfin session ping"
request DELETE "/Videos/ActiveEncodings?PlaySessionId=$PLAY_SESSION_ID&api_key=$USER_TOKEN" ""
expect_status 204 "jellyfin stop encoding"
request POST "/Sessions/Playing/Stopped?api_key=$USER_TOKEN" "" \
  "{\"ItemId\":\"$ITEM_ID\",\"PlaySessionId\":\"$PLAY_SESSION_ID\",\"PositionTicks\":20000000}"
expect_status 204 "jellyfin session stopped"
JELLYFIN_WATCH_AFTER=$(movie_watched_milliseconds)
expect_watched_delta "$JELLYFIN_WATCH_BEFORE" "$JELLYFIN_WATCH_AFTER" 1999 2000 "jellyfin watched milliseconds"

# 原生播放接口（无 FFmpeg 时的直放、能力查询与错误分支）
request GET /api/v1/playback/status "$READ"
expect_status 200 "native playback status"
expect_code 0 "native playback status"
expect_contains '"available":false' "native playback unavailable without ffmpeg"
request POST "/api/v1/items/$ITEM_ID/playback" "$READ" '{"direct_play_containers":["mkv"],"video_codecs":["h264"]}'
expect_status 200 "native playback negotiate direct"
expect_code 0 "native playback negotiate direct"
expect_contains '"mode":"direct"' "native playback mode direct"
NATIVE_STREAM_STATUS=$(curl -sS -H "Authorization: Bearer $READ" -H 'Range: bytes=0-1' -o "$TMP/native-stream.out" -w '%{http_code}' \
  "$BASE/api/v1/items/$ITEM_ID/stream")
[ "$NATIVE_STREAM_STATUS" = 206 ] || fail "native stream HTTP $NATIVE_STREAM_STATUS"
[ "$(cat "$TMP/native-stream.out")" = "vi" ] || fail "native stream body: $(cat "$TMP/native-stream.out")"
request POST /api/v1/items/missing-item-id/playback "$READ" '{}'
expect_status 404 "native playback missing item"
expect_code 1600 "native playback missing item"
request GET "/api/v1/items/$ITEM_ID/master.m3u8" "$READ"
expect_status 503 "native master without ffmpeg"
expect_code 1603 "native master without ffmpeg"
request GET "/api/v1/items/$ITEM_ID/subtitles/99" "$READ"
expect_status 404 "native missing subtitle"
expect_code 1610 "native missing subtitle"
request GET "/api/v1/items/$ITEM_ID/subtitles/bad" "$READ"
expect_status 400 "native invalid subtitle index"
expect_code 1001 "native invalid subtitle index"
request DELETE "/api/v1/playback/transcodes/missing-session" "$ADMIN"
expect_status 404 "native stop missing transcode"
expect_code 1604 "native stop missing transcode"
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

# 原生写入/发现接口：元数据、观看数据、续播、批量定位、播放上报与图片维护
request PUT "/api/v1/items/$ITEM_ID/metadata" "$READ" '{"overview":"native"}'
expect_status 403 "native metadata read role"
expect_code 1103 "native metadata read role"
request PUT "/api/v1/items/$ITEM_ID/metadata" "$ADMIN" '{"unknown":true}'
expect_status 400 "native metadata unknown field"
expect_code 1003 "native metadata unknown field"
request PUT "/api/v1/items/$ITEM_ID/metadata" "$ADMIN" '{"production_year":10000}'
expect_status 400 "native metadata year range"
expect_code 1002 "native metadata year range"
request PUT "/api/v1/items/$ITEM_ID/metadata" "$ADMIN" \
  '{"overview":"原生元数据写回","production_year":2025}'
expect_status 200 "native metadata write"
expect_code 0 "native metadata write"
expect_contains '"overview":"原生元数据写回"' "native metadata write body"
grep -Fq '原生元数据写回' "$TMP/media/ABC-123/ABC-123.nfo" || fail "native metadata did not update NFO"

request PUT "/api/v1/items/$ITEM_ID/user-data" "$READ" '{"played":false}'
expect_status 403 "native user data read role"
expect_code 1103 "native user data read role"
request PUT "/api/v1/items/$ITEM_ID/user-data" "$ADMIN" '{"playback_position_ticks":420000000}'
expect_status 200 "native user data update"
expect_code 0 "native user data update"
expect_contains '"playback_position_ticks":420000000' "native user data position"
request GET '/api/v1/items/resume?limit=10' "$READ"
expect_status 200 "native resume"
expect_code 0 "native resume"
expect_contains "$ITEM_ID" "native resume item"
expect_contains '"playback_position_ticks":420000000' "native resume position"
request GET '/api/v1/items/resume?limit=0' "$READ"
expect_status 400 "native resume bad limit"
expect_code 1002 "native resume bad limit"
# 已看完但残留进度的历史记录不能出现在继续观看。
request PUT "/api/v1/items/$ITEM_ID/user-data" "$ADMIN" '{"played":true}'
expect_status 200 "native resume mark played"
request PUT "/api/v1/items/$ITEM_ID/user-data" "$ADMIN" '{"playback_position_ticks":100}'
expect_status 200 "native resume residual position"
request GET '/api/v1/items/resume?limit=10' "$READ"
expect_status 200 "native resume excludes played"
expect_not_contains "$ITEM_ID" "native resume excludes played item"
request PUT "/api/v1/items/$ITEM_ID/user-data" "$ADMIN" '{"played":false,"playback_position_ticks":0}'
expect_status 200 "native user data reset"

request POST /api/v1/items/lookup "$READ" \
  "{\"paths\":[\"$TMP/media/ABC-123/ABC-123.mkv\"],\"codes\":[\"ABC-123\",\"NOPE\"]}"
expect_status 200 "native lookup"
expect_code 0 "native lookup"
expect_contains "$ITEM_ID" "native lookup item"
expect_contains '"query_type":"path"' "native lookup path"
expect_contains '"query_type":"codes"' "native lookup code"
expect_contains '"missing":[' "native lookup missing"
request POST /api/v1/items/lookup "$READ" '{}'
expect_status 400 "native lookup empty"
expect_code 1001 "native lookup empty"

request POST /api/v1/playback/report "$READ" \
  "{\"event\":\"start\",\"play_session_id\":\"native-session\",\"item_id\":\"$ITEM_ID\"}"
expect_status 403 "native playback report read role"
expect_code 1103 "native playback report read role"
NATIVE_WATCH_BEFORE=$(movie_watched_milliseconds)
request POST /api/v1/playback/report "$ADMIN" \
  "{\"event\":\"start\",\"play_session_id\":\"native-session\",\"item_id\":\"$ITEM_ID\",\"position_ticks\":0}"
expect_status 200 "native playback start"
expect_code 0 "native playback start"
expect_contains '"event":"start"' "native playback start body"
sleep 1.2
request POST /api/v1/playback/report "$ADMIN" \
  '{"event":"progress","play_session_id":"native-session","position_ticks":10000000}'
expect_status 200 "native playback progress"
expect_code 0 "native playback progress"
sleep 1.2
request POST /api/v1/playback/report "$ADMIN" \
  '{"event":"progress","play_session_id":"native-session","position_ticks":20000000}'
expect_status 200 "native playback second progress"
expect_code 0 "native playback second progress"
request POST /api/v1/playback/report "$ADMIN" \
  '{"event":"ping","play_session_id":"native-session"}'
expect_status 200 "native playback ping"
expect_code 0 "native playback ping"
request POST /api/v1/playback/report "$ADMIN" \
  '{"event":"progress","play_session_id":"missing-session","position_ticks":1}'
expect_status 404 "native playback missing session"
expect_code 1200 "native playback missing session"
request POST /api/v1/playback/report "$ADMIN" \
  '{"event":"stop","play_session_id":"native-session","position_ticks":20000000}'
expect_status 200 "native playback stop"
expect_code 0 "native playback stop"
NATIVE_WATCH_AFTER=$(movie_watched_milliseconds)
expect_watched_delta "$NATIVE_WATCH_BEFORE" "$NATIVE_WATCH_AFTER" 1999 2000 "native watched milliseconds"

# 无位置证据与明显拖动不应把服务器等待时间或大幅跳播计入观看时长。
NATIVE_NOPOSITION_BEFORE=$(movie_watched_milliseconds)
request POST /api/v1/playback/report "$ADMIN" \
  "{\"event\":\"start\",\"play_session_id\":\"native-noposition\",\"item_id\":\"$ITEM_ID\"}"
expect_status 200 "native no-position start"
expect_code 0 "native no-position start"
sleep 1.2
request POST /api/v1/playback/report "$ADMIN" \
  '{"event":"progress","play_session_id":"native-noposition","is_paused":false}'
expect_status 200 "native no-position progress"
expect_code 0 "native no-position progress"
request POST /api/v1/playback/report "$ADMIN" \
  '{"event":"stop","play_session_id":"native-noposition"}'
expect_status 200 "native no-position stop"
expect_code 0 "native no-position stop"
NATIVE_NOPOSITION_AFTER=$(movie_watched_milliseconds)
expect_watched_delta "$NATIVE_NOPOSITION_BEFORE" "$NATIVE_NOPOSITION_AFTER" 0 0 "native no-position ignored"

NATIVE_SEEK_BEFORE=$(movie_watched_milliseconds)
request POST /api/v1/playback/report "$ADMIN" \
  "{\"event\":\"start\",\"play_session_id\":\"native-seek\",\"item_id\":\"$ITEM_ID\",\"position_ticks\":500000000}"
expect_status 200 "native seek start"
expect_code 0 "native seek start"
sleep 1.2
request POST /api/v1/playback/report "$ADMIN" \
  '{"event":"progress","play_session_id":"native-seek","position_ticks":2500000000}'
expect_status 200 "native seek progress"
expect_code 0 "native seek progress"
request POST /api/v1/playback/report "$ADMIN" \
  '{"event":"stop","play_session_id":"native-seek","position_ticks":2500000000}'
expect_status 200 "native seek stop"
expect_code 0 "native seek stop"
NATIVE_SEEK_AFTER=$(movie_watched_milliseconds)
expect_watched_delta "$NATIVE_SEEK_BEFORE" "$NATIVE_SEEK_AFTER" 0 0 "native seek ignored"

FINAL_MOVIE_WATCH=$(movie_watched_milliseconds)
FINAL_OVERVIEW_WATCH=$(overview_watched_milliseconds)
[ "$FINAL_MOVIE_WATCH" -eq "$FINAL_OVERVIEW_WATCH" ] \
  || fail "final watched milliseconds differ: movie=$FINAL_MOVIE_WATCH overview=$FINAL_OVERVIEW_WATCH"

# 播放区间统计与明细：native 与 Jellyfin 真实上报后的影片/演员归属、区间列表与参数校验。
playback_interval_count() {
  printf '%s' "$1" | grep -o '"play_session_id"' | wc -l | tr -d ' ' || true
}

playback_watched_sum() {
  printf '%s' "$1" | grep -o '"watched_milliseconds":[0-9][0-9]*' | cut -d: -f2 \
    | awk '{sum += $1} END {print sum + 0}' || true
}

request GET '/api/v1/people?q=API&limit=10' "$READ"
expect_code 0 "playback statistics actor lookup"
PLAYBACK_ACTOR_ID=$(printf '%s' "$BODY" | grep -o '"id":"[0-9a-f]\{32\}"' | head -1 | cut -d '"' -f4 || true)
[ -n "$PLAYBACK_ACTOR_ID" ] || fail "playback statistics actor id missing: $BODY"

# 省略 user_id 时统计所有用户；影片与演员归属都必须出现在统计里。
request GET "/api/v1/playback/statistics?limit=20" "$READ"
expect_status 200 "playback statistics"
expect_code 0 "playback statistics"
expect_contains '"movies":[' "playback statistics movies"
expect_contains '"actors":[' "playback statistics actors"
expect_contains "\"id\":\"$ITEM_ID\"" "playback statistics movie id"
expect_contains "\"id\":\"$PLAYBACK_ACTOR_ID\"" "playback statistics actor id"
expect_contains '"name":"API Actor"' "playback statistics actor name"
STATS_MOVIE_JSON=$(printf '%s' "$BODY" | tr '{' '\n' | grep -F "\"id\":\"$ITEM_ID\"" | head -1 || true)
STATS_MOVIE_MS=$(printf '%s' "$STATS_MOVIE_JSON" | grep -o '"watched_milliseconds":[0-9][0-9]*' | head -1 | cut -d: -f2 || true)
[ -n "$STATS_MOVIE_MS" ] || fail "playback statistics movie watched milliseconds missing: $BODY"
[ "$STATS_MOVIE_MS" -gt 0 ] || fail "playback statistics movie watched milliseconds should be positive: $STATS_MOVIE_MS"
STATS_ACTOR_JSON=$(printf '%s' "$BODY" | tr '{' '\n' | grep -F "\"id\":\"$PLAYBACK_ACTOR_ID\"" | head -1 || true)
STATS_ACTOR_MS=$(printf '%s' "$STATS_ACTOR_JSON" | grep -o '"watched_milliseconds":[0-9][0-9]*' | head -1 | cut -d: -f2 || true)
[ -n "$STATS_ACTOR_MS" ] || fail "playback statistics actor watched milliseconds missing: $BODY"
[ "$STATS_ACTOR_MS" = "$STATS_MOVIE_MS" ] \
  || fail "playback statistics actor attribution differs from movie: actor=$STATS_ACTOR_MS movie=$STATS_MOVIE_MS"

request GET "/api/v1/playback/statistics?user_id=$DEFAULT_USER_ID&limit=20" "$READ"
expect_status 200 "playback statistics user filter"
expect_code 0 "playback statistics user filter"
expect_contains "\"id\":\"$ITEM_ID\"" "playback statistics user filter movie"

request GET "/api/v1/playback/statistics?limit=0" "$READ"
expect_status 400 "playback statistics limit 0"
expect_code 1002 "playback statistics limit 0"
request GET "/api/v1/playback/statistics?limit=201" "$READ"
expect_status 400 "playback statistics limit 201"
expect_code 1002 "playback statistics limit 201"
request GET "/api/v1/playback/statistics?limit=abc" "$READ"
expect_status 400 "playback statistics limit format"
expect_code 1001 "playback statistics limit format"
request GET "/api/v1/playback/statistics" ""
expect_status 401 "playback statistics missing token"
expect_code 1100 "playback statistics missing token"
request POST "/api/v1/playback/statistics" "$ADMIN" '{}'
expect_status 405 "playback statistics method not allowed"
expect_code 1008 "playback statistics method not allowed"

# 演员热度排名与标准统计接口：播放次数、播放分钟/小时、影片数量、自定义权重、分页与错误分支。
request GET "/api/v1/people/rankings?limit=1&page=1" "$READ"
expect_status 200 "people rankings default"
expect_code 0 "people rankings default"
expect_contains "\"id\":\"$PLAYBACK_ACTOR_ID\"" "people rankings actor id"
expect_contains '"name":"API Actor"' "people rankings actor name"
expect_contains '"rank":1' "people rankings rank 1"
expect_contains '"play_count":' "people rankings play_count"
expect_contains '"watched_minutes":' "people rankings watched_minutes"
expect_contains '"watched_hours":' "people rankings watched_hours"
expect_contains '"movie_count":' "people rankings movie_count"
expect_contains '"score":' "people rankings score"
expect_contains '"summary":{' "people rankings summary"
expect_contains '"total_watched_hours":' "people rankings summary hours"
expect_contains '"page":1' "people rankings page 1"

request GET "/api/v1/people/rankings?user_id=$DEFAULT_USER_ID&play_count_weight=0.6&watched_minutes_weight=0.3&movie_count_weight=0.1&only_watched=true&limit=10" "$READ"
expect_status 200 "people rankings custom weights"
expect_code 0 "people rankings custom weights"
expect_contains '"weights":{"play_count":0.6,"watched_minutes":0.3,"movie_count":0.1}' "people rankings normalized weights"
expect_contains "\"id\":\"$PLAYBACK_ACTOR_ID\"" "people rankings custom weights actor"

request GET "/api/v1/people/rankings?limit=0" "$READ"
expect_status 400 "people rankings limit 0"
expect_code 1002 "people rankings limit 0"
request GET "/api/v1/people/rankings?offset=0&page=1" "$READ"
expect_status 400 "people rankings offset+page conflict"
expect_code 1007 "people rankings offset+page conflict"
request GET "/api/v1/people/rankings?play_count_weight=0&watched_minutes_weight=0&movie_count_weight=0" "$READ"
expect_status 400 "people rankings zero weights"
expect_code 1002 "people rankings zero weights"
request GET "/api/v1/people/rankings?play_count_weight=bad" "$READ"
expect_status 400 "people rankings invalid weight"
expect_code 1001 "people rankings invalid weight"
request GET "/api/v1/people/rankings" ""
expect_status 401 "people rankings missing token"
expect_code 1100 "people rankings missing token"
request POST "/api/v1/people/rankings" "$ADMIN" '{}'
expect_status 405 "people rankings method not allowed"
expect_code 1008 "people rankings method not allowed"

# 久未观看且低最爱画像匹配（/movies/stale、/people/stale）、观影轨迹（/stats/watch）、
# 遗珠发现（mode=gems）、体检增强（/incomplete）、人物关系与排序增强
request GET "/api/v1/movies/stale?user_id=$DEFAULT_USER_ID&inactive_days=1&profile_source=auto&limit=20" "$READ"
expect_status 200 "stale movies success"
expect_code 0 "stale movies success"
expect_contains '"profile_source":"auto"' "stale movies profile_source"
expect_contains '"reclaimable_bytes":' "stale movies summary"

request GET "/api/v1/movies/stale?inactive_days=0" "$READ"
expect_status 400 "stale movies inactive_days out of range"
expect_code 1002 "stale movies inactive_days out of range"

request GET "/api/v1/movies/stale?library=missing-lib" "$READ"
expect_status 404 "stale movies unknown library"
expect_code 1700 "stale movies unknown library"

request GET "/api/v1/movies/stale?max_affinity=1.5" "$READ"
expect_status 400 "stale movies max_affinity out of range"
expect_code 1002 "stale movies max_affinity out of range"

request GET "/api/v1/people/stale?user_id=$DEFAULT_USER_ID&inactive_days=1&profile_source=auto&limit=20" "$READ"
expect_status 200 "stale people success"
expect_code 0 "stale people success"
expect_contains '"total_actors":' "stale people summary"

request GET "/api/v1/people/stale?inactive_days=abc" "$READ"
expect_status 400 "stale people bad inactive_days"
expect_code 1001 "stale people bad inactive_days"

request GET "/api/v1/people/stale?library=missing-lib" "$READ"
expect_status 404 "stale people unknown library"
expect_code 1700 "stale people unknown library"

request GET "/api/v1/stats/watch?user_id=$DEFAULT_USER_ID&tz_offset=480&limit=10" "$READ"
expect_status 200 "watch stats success"
expect_code 0 "watch stats success"
expect_contains '"tz_offset_minutes":480' "watch stats tz_offset"
expect_contains '"monthly_last_played":' "watch stats monthly"
expect_contains '"hourly_last_played":' "watch stats hourly"
expect_contains '"publisher_ranking":' "watch stats publishers"

request GET "/api/v1/stats/watch?tz_offset=999" "$READ"
expect_status 400 "watch stats bad tz_offset"
expect_code 1002 "watch stats bad tz_offset"

request GET "/api/v1/stats/watch?library=missing-lib" "$READ"
expect_status 404 "watch stats unknown library"
expect_code 1700 "watch stats unknown library"

request GET "/api/v1/recommendations?mode=gems&user_id=$DEFAULT_USER_ID&shuffle_seed=42&limit=10&offset=0" "$READ"
expect_status 200 "recommendations gems success"
expect_code 0 "recommendations gems success"
expect_contains '"mode":"gems"' "recommendations gems mode"

request GET "/api/v1/recommendations?mode=gems&shuffle_seed=not-int" "$READ"
expect_status 400 "recommendations gems invalid shuffle_seed"
expect_code 1001 "recommendations gems invalid shuffle_seed"

request GET "/api/v1/incomplete?issue=overview,code&offset=0&limit=10" "$READ"
expect_status 200 "incomplete audit filtered success"
expect_code 0 "incomplete audit filtered success"
expect_contains '"missing_by_field":' "incomplete audit summary"

request GET "/api/v1/incomplete?issue=bogus" "$READ"
expect_status 400 "incomplete invalid issue"
expect_code 1001 "incomplete invalid issue"

request GET "/api/v1/incomplete?library=missing-lib" "$READ"
expect_status 404 "incomplete unknown library"
expect_code 1700 "incomplete unknown library"

request GET "/api/v1/items?type=Movie&sort=popular&order=desc&user_id=$DEFAULT_USER_ID&limit=10" "$READ"
expect_status 200 "items sort popular success"
expect_code 0 "items sort popular success"

request GET "/api/v1/items?type=Movie&sort=popular&limit=10" "$READ"
expect_status 400 "items sort popular requires user_id"
expect_code 1001 "items sort popular requires user_id"

request GET "/api/v1/people?genre=Drama&year=2024&limit=10" "$READ"
expect_status 200 "people filter by genre and year"
expect_code 0 "people filter by genre and year"

request GET "/api/v1/people?year=bad" "$READ"
expect_status 400 "people bad year filter"
expect_code 1001 "people bad year filter"

request GET "/api/v1/people/rankings?user_id=$DEFAULT_USER_ID&sort=favorite_movie_count&only_unwatched=false&limit=10" "$READ"
expect_status 200 "people rankings favorite_movie_count sort"
expect_code 0 "people rankings favorite_movie_count sort"

request GET "/api/v1/people/rankings?only_watched=true&only_unwatched=true" "$READ"
expect_status 400 "people rankings conflicting watch filters"
expect_code 1001 "people rankings conflicting watch filters"

request GET "/api/v1/people/$PERSON_ID/related?user_id=$DEFAULT_USER_ID&include_shared_items=true&limit=10" "$READ"
expect_status 200 "person related enhanced success"
expect_code 0 "person related enhanced success"
expect_contains '"total_items":' "person related total_items"

request GET "/api/v1/people/$PERSON_ID/related?library=missing-lib" "$READ"
expect_status 404 "person related unknown library"
expect_code 1700 "person related unknown library"

# 新增原生聚合接口：/api/v1/home、/api/v1/discovery、/api/v1/search、人物 stats、收藏演员筛选与 lookup 范围过滤
request GET "/api/v1/home?library=lib&user_id=$DEFAULT_USER_ID&limit=10&resume_limit=5" "$READ"
expect_status 200 "home ok"
expect_code 0 "home ok"
expect_contains '"latest_unwatched":[' "home latest_unwatched"
expect_contains '"recently_played":[' "home recently_played"
expect_contains '"resume":[' "home resume"
expect_contains '"stats":{' "home stats"
request GET "/api/v1/home?library=missing-lib" "$READ"
expect_status 404 "home unknown library"
expect_code 1700 "home unknown library"

request GET "/api/v1/discovery?library=lib&user_id=$DEFAULT_USER_ID&limit=5&track=false" "$READ"
expect_status 200 "discovery ok"
expect_code 0 "discovery ok"
expect_contains '"daily":[' "discovery daily"
expect_contains '"diverse":[' "discovery diverse"
expect_contains '"rewatch":[' "discovery rewatch"
expect_contains '"gems":[' "discovery gems"
request GET "/api/v1/discovery?library=missing-lib" "$READ"
expect_status 404 "discovery unknown library"
expect_code 1700 "discovery unknown library"

request GET "/api/v1/search?q=API&library=lib&user_id=$DEFAULT_USER_ID" "$READ"
expect_status 200 "search ok"
expect_code 0 "search ok"
expect_contains '"items":[' "search items"
expect_contains '"people":[' "search people"
request GET "/api/v1/search?q=" "$READ"
expect_status 400 "search empty q"
expect_code 1001 "search empty q"
request GET "/api/v1/search?q=API&library=missing-lib" "$READ"
expect_status 404 "search unknown library"
expect_code 1700 "search unknown library"

request GET "/api/v1/items?favorite_actors_only=true&user_id=$DEFAULT_USER_ID" "$READ"
expect_status 200 "items favorite_actors_only ok"
expect_code 0 "items favorite_actors_only ok"
request GET "/api/v1/items?favorite_actors_only=true" "$READ"
expect_status 400 "items favorite_actors_only missing user_id"
expect_code 1001 "items favorite_actors_only missing user_id"

request POST /api/v1/items/lookup "$READ" '{"codes":["ABC-123"],"library":"lib","path_prefix":"/"}'
expect_status 200 "lookup scoped ok"
expect_code 0 "lookup scoped ok"
request POST /api/v1/items/lookup "$READ" '{"codes":["ABC-123"],"library":"missing-lib"}'
expect_status 404 "lookup scoped unknown library"
expect_code 1700 "lookup scoped unknown library"

request GET "/api/v1/people/$PERSON_ID?library=lib&user_id=$DEFAULT_USER_ID" "$READ"
expect_status 200 "person detail stats ok"
expect_code 0 "person detail stats ok"
expect_contains '"stats":{' "person detail stats present"
request GET "/api/v1/people/$PERSON_ID?library=missing-lib" "$READ"
expect_status 404 "person detail unknown library"
expect_code 1700 "person detail unknown library"
request GET "/api/v1/people/$PERSON_ID/items?library=lib" "$READ"
expect_status 200 "person items library ok"
expect_code 0 "person items library ok"
expect_contains '"total":' "person items total present"

# P1-P2 原生接口：人物模糊匹配与三围过滤、元数据含标签规则体检、批量标签归一化、批量删除与智能片单 CRUD/求值
request GET "/api/v1/people?q=API&match_mode=fuzzy&library=lib" "$READ"
expect_status 200 "people fuzzy search ok"
expect_code 0 "people fuzzy search ok"
request GET "/api/v1/people?match_mode=invalid" "$READ"
expect_status 400 "people invalid match_mode"
expect_code 1001 "people invalid match_mode"
request GET "/api/v1/people?min_bust=90&max_bust=80" "$READ"
expect_status 400 "people invalid bust range"
expect_code 1002 "people invalid bust range"

request POST /api/v1/audit/metadata "$READ" '{"library":"lib","type":"Movie","issues":["overview","tags"],"tag_rules":{"aliases":[{"from":"Drama","to":"剧情"}],"blocked_tags":["广告"]},"limit":20,"offset":0}'
expect_status 200 "audit metadata ok"
expect_code 0 "audit metadata ok"
expect_contains '"audited_count":' "audit metadata summary"
request POST /api/v1/audit/metadata "$READ" '{"library":"missing-lib"}'
expect_status 404 "audit metadata unknown library"
expect_code 1700 "audit metadata unknown library"

request POST /api/v1/items/tags/normalize "$WRITE_TOKEN" '{"library":"lib","dry_run":true,"tag_rules":{"aliases":[{"from":"Drama","to":"剧情"}],"blocked_tags":["广告"]}}'
expect_status 200 "tags normalize dry_run ok"
expect_code 0 "tags normalize dry_run ok"
expect_contains '"dry_run":true' "tags normalize dry_run flag"
request POST /api/v1/items/tags/normalize "$READ" '{"dry_run":true,"tag_rules":{"blocked_tags":["广告"]}}'
expect_status 403 "tags normalize read forbidden"
expect_code 1103 "tags normalize read forbidden"
request POST /api/v1/items/tags/normalize "$WRITE_TOKEN" '{"tag_rules":{}}'
expect_status 400 "tags normalize empty rules"
expect_code 1001 "tags normalize empty rules"

request POST /api/v1/items/batch-delete "$WRITE_TOKEN" '{"item_ids":["nonexistent-batch-id"]}'
expect_status 200 "batch delete missing item handled"
expect_code 0 "batch delete missing item handled"
expect_contains '"failed":1' "batch delete failed count"
request POST /api/v1/items/batch-delete "$READ" '{"item_ids":["nonexistent-batch-id"]}'
expect_status 403 "batch delete read forbidden"
expect_code 1103 "batch delete read forbidden"
request POST /api/v1/items/batch-delete "$WRITE_TOKEN" '{"item_ids":[]}'
expect_status 400 "batch delete empty ids"
expect_code 1001 "batch delete empty ids"

request POST /api/v1/smart-playlists "$WRITE_TOKEN" "{\"user_id\":\"$DEFAULT_USER_ID\",\"name\":\"API 智能片单\",\"library_id\":\"lib\",\"rules\":{\"min_rating\":0,\"sort\":\"added\",\"order\":\"desc\"}}"
expect_status 200 "smart playlist create ok"
expect_code 0 "smart playlist create ok"
SP_ID=$(printf '%s' "$BODY" | sed -n 's/.*"id":"\(sp_[^"]*\)".*/\1/p')
[ -n "$SP_ID" ] || fail "smart playlist id missing: $BODY"

request GET "/api/v1/smart-playlists?user_id=$DEFAULT_USER_ID" "$READ"
expect_status 200 "smart playlist list ok"
expect_code 0 "smart playlist list ok"
expect_contains "\"id\":\"$SP_ID\"" "smart playlist in list"

request GET "/api/v1/smart-playlists/$SP_ID" "$READ"
expect_status 200 "smart playlist get ok"
expect_code 0 "smart playlist get ok"

request GET "/api/v1/smart-playlists/$SP_ID/items?limit=10&offset=0" "$READ"
expect_status 200 "smart playlist evaluate ok"
expect_code 0 "smart playlist evaluate ok"
expect_contains '"total":' "smart playlist evaluate total"

request PUT "/api/v1/smart-playlists/$SP_ID" "$WRITE_TOKEN" '{"name":"API 智能片单更新","library_id":"lib","rules":{"favorites_only":false,"sort":"popular","order":"desc"}}'
expect_status 200 "smart playlist update ok"
expect_code 0 "smart playlist update ok"
expect_contains 'API 智能片单更新' "smart playlist updated name"

request DELETE "/api/v1/smart-playlists/$SP_ID" "$WRITE_TOKEN"
expect_status 200 "smart playlist delete ok"
expect_code 0 "smart playlist delete ok"
expect_contains '"deleted":true' "smart playlist deleted flag"

request GET "/api/v1/smart-playlists/$SP_ID" "$READ"
expect_status 404 "smart playlist get deleted"
expect_code 1200 "smart playlist get deleted"

request POST /api/v1/smart-playlists "$WRITE_TOKEN" '{"name":"","rules":{}}'
expect_status 400 "smart playlist empty name"
expect_code 1001 "smart playlist empty name"

# 区间明细：native 与 Jellyfin 两个真实会话都应留下区间，无位置与拖动会话不应留下。
request GET "/api/v1/playback/intervals?user_id=$DEFAULT_USER_ID&item_id=$ITEM_ID&limit=50" "$READ"
expect_status 200 "playback intervals"
expect_code 0 "playback intervals"
expect_contains '"items":[' "playback intervals items"
expect_contains "\"item_id\":\"$ITEM_ID\"" "playback intervals item id"
expect_contains '"play_session_id":"native-session"' "playback intervals native session"
expect_contains '"play_session_id":"api-test-session"' "playback intervals jellyfin session"
expect_contains '"started_at_ms":' "playback intervals started_at_ms"
expect_contains '"ended_at_ms":' "playback intervals ended_at_ms"
expect_contains '"watched_milliseconds":' "playback intervals watched milliseconds"
expect_not_contains '"play_session_id":"native-noposition"' "playback intervals ignores session without position"
expect_not_contains '"play_session_id":"native-seek"' "playback intervals ignores seek session"
INTERVALS_MS=$(playback_watched_sum "$BODY")
[ "$INTERVALS_MS" -gt 0 ] || fail "playback intervals total watched milliseconds should be positive: $BODY"
[ "$INTERVALS_MS" = "$STATS_MOVIE_MS" ] \
  || fail "playback intervals total differs from statistics movie total: intervals=$INTERVALS_MS statistics=$STATS_MOVIE_MS"

request GET "/api/v1/playback/intervals?item_id=$ITEM_ID&limit=1" "$READ"
expect_status 200 "playback intervals limit"
expect_code 0 "playback intervals limit"
[ "$(playback_interval_count "$BODY")" = 1 ] \
  || fail "playback intervals limit should return a single interval: $BODY"
request GET "/api/v1/playback/intervals?item_id=$ITEM_ID&limit=50&offset=1000" "$READ"
expect_status 200 "playback intervals offset"
expect_code 0 "playback intervals offset"
[ "$(playback_interval_count "$BODY")" = 0 ] \
  || fail "playback intervals offset beyond end should be empty: $BODY"
request GET "/api/v1/playback/intervals?item_id=$SECOND_ID" "$READ"
expect_status 200 "playback intervals other item"
expect_code 0 "playback intervals other item"
[ "$(playback_interval_count "$BODY")" = 0 ] \
  || fail "playback intervals should not report unwatched item: $BODY"

request GET "/api/v1/playback/intervals?limit=0" "$READ"
expect_status 400 "playback intervals limit 0"
expect_code 1002 "playback intervals limit 0"
request GET "/api/v1/playback/intervals?limit=abc" "$READ"
expect_status 400 "playback intervals limit format"
expect_code 1001 "playback intervals limit format"
request GET "/api/v1/playback/intervals" ""
expect_status 401 "playback intervals missing token"
expect_code 1100 "playback intervals missing token"
request POST "/api/v1/playback/intervals" "$ADMIN" '{}'
expect_status 405 "playback intervals method not allowed"
expect_code 1008 "playback intervals method not allowed"

cp "$TMP/media/ABC-123/poster.png" "$TMP/native-upload.png"
request_file POST "/api/v1/items/$ITEM_ID/images/Primary?index=0" "$ADMIN" image/png \
  "$TMP/native-upload.png"
expect_status 200 "native image upload"
expect_code 0 "native image upload"
expect_contains '"type":"Primary"' "native image upload body"
NATIVE_IMAGE_STATUS=$(curl -sS -o "$TMP/native-image.out" -w '%{http_code}' \
  -H "Authorization: Bearer $READ" "$BASE/api/v1/items/$ITEM_ID/images/Primary?index=0")
[ "$NATIVE_IMAGE_STATUS" = 200 ] || fail "native image read HTTP $NATIVE_IMAGE_STATUS"
[ "$(wc -c < "$TMP/native-image.out" | tr -d ' ')" -gt 0 ] || fail "native image body empty"
request DELETE "/api/v1/items/$ITEM_ID/images/Primary?index=0" "$ADMIN" ""
expect_status 200 "native image delete"
expect_code 0 "native image delete"
expect_contains '"deleted":true' "native image delete body"
request GET "/api/v1/items/$ITEM_ID/images/Primary?index=0" "$READ"
expect_status 404 "native image deleted"
expect_code 1200 "native image deleted"
request_file POST "/api/v1/items/$ITEM_ID/images/Primary?index=0" "$ADMIN" image/png \
  "$TMP/native-upload.png"
expect_status 200 "native image restore"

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
request GET "/api/v1/tokens/$TOKEN_ID/secret" "$ADMIN"
expect_status 409 "revoked token secret"
expect_code 1202 "revoked token secret"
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
ROOT_ONE_ID=""
ROOT_TWO_ID=""
for media_name in ROOT-001 ROOT-002; do
  request GET "/api/v1/items?library=$MULTI_ID&q=$media_name" "$READ"
  expect_status 200 "multi-root query $media_name"
  expect_code 0 "multi-root query $media_name"
  [ "$(item_count "$BODY")" = 1 ] || fail "multi-root query should return $media_name: $BODY"
  expect_contains "\"name\":\"$media_name\"" "multi-root query $media_name"
  expect_contains "\"library_id\":\"$MULTI_ID\"" "multi-root query $media_name"
  case "$media_name" in
    ROOT-001) ROOT_ONE_ID=$(printf '%s' "$BODY" | grep -o '"id":"[0-9a-f]\{32\}"' | head -1 | cut -d '"' -f4) ;;
    ROOT-002) ROOT_TWO_ID=$(printf '%s' "$BODY" | grep -o '"id":"[0-9a-f]\{32\}"' | head -1 | cut -d '"' -f4) ;;
  esac
done
[ -n "$ROOT_ONE_ID" ] || fail "ROOT-001 item id missing"
[ -n "$ROOT_TWO_ID" ] || fail "ROOT-002 item id missing"

# 相似星级/反馈通道：候选得分字段、权重上下界与星级筛选参数校验。
request GET "/api/v1/items/$ITEM_ID/similar?track=false&rating_weight=0.5&feedback_weight=0.5&limit=10" "$READ"
expect_status 200 "similar rating and feedback weights"
expect_code 0 "similar rating and feedback weights"
expect_contains '"items":[' "similar rating and feedback weights items"
expect_similar_score_fields "similar rating and feedback weights"
while IFS='|' read -r query want_code; do
  request GET "/api/v1/items/$ITEM_ID/similar?track=false&$query" "$READ"
  expect_status 400 "similar rating filter $query"
  expect_code "$want_code" "similar rating filter $query"
done <<'EOF'
rating_weight=1.5|1002
rating_weight=abc|1001
rating=2.25|1001
user_id=missing|1001
EOF

# 星级筛选：种子条目不会出现在候选里，因此从 ROOT-001 查询 4.5/2.5 星候选。
request PUT "/api/v1/items/$ITEM_ID/user-data" "$ADMIN" '{"rating":4.5}'
expect_status 200 "similar rating filter high rating"
expect_code 0 "similar rating filter high rating"
request PUT "/api/v1/items/$ROOT_TWO_ID/user-data" "$ADMIN" '{"rating":2.5}'
expect_status 200 "similar rating filter low rating"
expect_code 0 "similar rating filter low rating"
request GET "/api/v1/items/$ROOT_ONE_ID/similar?track=false&min_rating=4&limit=10" "$READ"
expect_status 200 "similar min_rating"
expect_code 0 "similar min_rating"
expect_contains "\"id\":\"$ITEM_ID\"" "similar min_rating includes 4.5 stars"
expect_not_contains "\"id\":\"$ROOT_TWO_ID\"" "similar min_rating excludes 2.5 stars"
[ "$(item_count "$BODY")" = 2 ] || fail "similar min_rating should return only the 4.5 star candidate: $BODY"
request GET "/api/v1/items/$ITEM_ID/similar?track=false&rating=2.5&limit=10" "$READ"
expect_status 200 "similar exact rating"
expect_code 0 "similar exact rating"
expect_contains "\"item_id\":\"$ROOT_TWO_ID\"" "similar exact rating includes 2.5 stars"
[ "$(similar_candidate_count "$BODY")" = 1 ] || fail "similar exact rating recommendation count: $BODY"
[ "$(item_count "$BODY")" = 2 ] || fail "similar exact rating should return only the 2.5 star candidate: $BODY"

# 影片列表同样支持星级筛选与排序；未评分条目排在已评分条目之后。
request GET '/api/v1/movies?rating=4.5' "$READ"
expect_status 200 "movie exact rating filter"
expect_code 0 "movie exact rating filter"
[ "$(body_item_ids "$BODY")" = "$ITEM_ID" ] || fail "movie exact rating filter: $BODY"
request GET '/api/v1/movies?min_rating=4' "$READ"
expect_status 200 "movie min rating filter"
expect_code 0 "movie min rating filter"
[ "$(body_item_ids "$BODY")" = "$ITEM_ID" ] || fail "movie min rating filter: $BODY"
request GET '/api/v1/movies?max_rating=3' "$READ"
expect_status 200 "movie max rating filter"
expect_code 0 "movie max rating filter"
[ "$(body_item_ids "$BODY")" = "$ROOT_TWO_ID" ] || fail "movie max rating filter: $BODY"
request GET '/api/v1/movies?sort=rating' "$READ"
expect_status 200 "movie rating sort"
expect_code 0 "movie rating sort"
RATING_SORT_IDS=$(printf '%s\n%s\n%s' "$ITEM_ID" "$ROOT_TWO_ID" "$ROOT_ONE_ID")
[ "$(body_item_ids "$BODY")" = "$RATING_SORT_IDS" ] || fail "movie rating sort: $BODY"
request GET '/api/v1/movies?rating=6' "$READ"
expect_status 400 "movie rating out of range"
expect_code 1001 "movie rating out of range"

for rated_item_id in "$ITEM_ID" "$ROOT_TWO_ID"; do
  request PUT "/api/v1/items/$rated_item_id/user-data" "$ADMIN" '{"rating":null}'
  expect_status 200 "similar rating clear $rated_item_id"
  expect_code 0 "similar rating clear $rated_item_id"
  expect_not_contains '"rating":' "similar rating clear $rated_item_id"
done

# 相似条目库筛选：种子可来自其他库，候选只保留 library_id 指定的单个库。
request GET "/api/v1/items?library=$MULTI_ID&q=ROOT-001" "$READ"
expect_status 200 "similar seed lookup"
expect_code 0 "similar seed lookup"
SIMILAR_SEED_ID=$(printf '%s' "$BODY" | grep -o '"id":"[0-9a-f]\{32\}"' | head -1 | cut -d '"' -f4)
[ -n "$SIMILAR_SEED_ID" ] || fail "similar seed id missing: $BODY"

request GET "/api/v1/items/$SIMILAR_SEED_ID/similar?limit=10" "$READ"
expect_status 200 "similar without library filter"
expect_code 0 "similar without library filter"
expect_contains "\"id\":\"$ITEM_ID\"" "similar without library filter includes the lib candidate"
expect_contains '"name":"ROOT-002"' "similar without library filter includes the source library candidate"
SIMILAR_RECOMMENDATIONS=$(printf '%s' "$BODY" | grep -o '"recommendation":{[^}]*}' || true)
SIMILAR_RECOMMENDATION_COUNT=$(printf '%s\n' "$SIMILAR_RECOMMENDATIONS" | sed '/^$/d' | wc -l | tr -d ' ')
[ "$SIMILAR_RECOMMENDATION_COUNT" -ge 1 ] || fail "similar recommendations missing: $BODY"
SIMILAR_RECOMMENDATION_ID_COUNT=$(printf '%s\n' "$SIMILAR_RECOMMENDATIONS" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p' | sort -u | wc -l | tr -d ' ')
[ "$SIMILAR_RECOMMENDATION_ID_COUNT" = 1 ] || fail "similar response should share one recommendation id: $BODY"
SIMILAR_RECOMMENDATION=$(printf '%s\n' "$SIMILAR_RECOMMENDATIONS" | grep -F "\"item_id\":\"$ROOT_TWO_ID\"" | head -1 || true)
[ -n "$SIMILAR_RECOMMENDATION" ] || fail "ROOT-002 recommendation missing: $BODY"
SIMILAR_RECOMMENDATION_JSON=${SIMILAR_RECOMMENDATION#*:}
SIMILAR_RECOMMENDATION_ID=$(printf '%s' "$SIMILAR_RECOMMENDATION_JSON" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
SIMILAR_RECOMMENDATION_RANK=$(printf '%s' "$SIMILAR_RECOMMENDATION_JSON" | sed -n 's/.*"rank":\([0-9][0-9]*\).*/\1/p')
[ -n "$SIMILAR_RECOMMENDATION_ID" ] || fail "recommendation id missing: $SIMILAR_RECOMMENDATION_JSON"
case "$SIMILAR_RECOMMENDATION_RANK" in
  ''|*[!0-9]*) fail "recommendation rank invalid: $SIMILAR_RECOMMENDATION_JSON" ;;
esac
[ "$SIMILAR_RECOMMENDATION_RANK" -ge 1 ] && [ "$SIMILAR_RECOMMENDATION_RANK" -le 200 ] \
  || fail "recommendation rank out of range: $SIMILAR_RECOMMENDATION_JSON"
case "$SIMILAR_RECOMMENDATION_JSON" in
  "{\"id\":\"$SIMILAR_RECOMMENDATION_ID\",\"source_item_id\":\"$SIMILAR_SEED_ID\",\"item_id\":\"$ROOT_TWO_ID\",\"rank\":$SIMILAR_RECOMMENDATION_RANK}") ;;
  *) fail "recommendation shape mismatch: $SIMILAR_RECOMMENDATION_JSON" ;;
esac
SIMILAR_UNFILTERED=$(similar_body_normalized "$BODY")
request GET "/api/v1/items/$SIMILAR_SEED_ID/similar?limit=10&library_id=" "$READ"
expect_status 200 "similar empty library filter"
expect_code 0 "similar empty library filter"
[ "$(similar_body_normalized "$BODY")" = "$SIMILAR_UNFILTERED" ] \
  || fail "similar empty library filter should match omitted except recommendation ids: $BODY"
request GET "/api/v1/items/$SIMILAR_SEED_ID/similar?limit=10&library_id=lib" "$READ"
expect_status 200 "similar library candidate filter"
expect_code 0 "similar library candidate filter"
expect_contains "\"id\":\"$SIMILAR_SEED_ID\"" "similar library candidate filter keeps the seed in the response"
expect_contains "\"id\":\"$ITEM_ID\"" "similar library candidate filter keeps the lib candidate"
expect_not_contains '"name":"ROOT-002"' "similar library candidate filter excludes the source library candidate"
[ "$(item_count "$BODY")" = 2 ] || fail "similar library filter should return the seed and one candidate: $BODY"
request GET "/api/v1/items/$SIMILAR_SEED_ID/similar?limit=10&library_id=empty" "$READ"
expect_status 200 "similar empty candidate library"
expect_code 0 "similar empty candidate library"
expect_contains '"items":[]' "similar empty candidate library returns an empty array"
request GET "/api/v1/items/$SIMILAR_SEED_ID/similar?limit=10&library_id=missing-library" "$READ"
expect_status 404 "similar unknown library filter"
expect_code 1700 "similar unknown library filter"

# 推荐归因：将 similar 返回的 recommendation 原样用于 start；目标条目必须一致。
RECOMMENDATION_SESSION=native-recommendation
request POST /api/v1/playback/report "$ADMIN" \
  "{\"event\":\"start\",\"play_session_id\":\"$RECOMMENDATION_SESSION\",\"item_id\":\"$ITEM_ID\",\"recommendation\":$SIMILAR_RECOMMENDATION_JSON}"
expect_status 400 "native recommendation target mismatch"
expect_code 1001 "native recommendation target mismatch"
request POST /api/v1/playback/report "$ADMIN" \
  "{\"event\":\"start\",\"play_session_id\":\"$RECOMMENDATION_SESSION\",\"item_id\":\"$ROOT_TWO_ID\",\"recommendation\":$SIMILAR_RECOMMENDATION_JSON}"
expect_status 200 "native recommendation start"
expect_code 0 "native recommendation start"
expect_contains "\"event\":\"start\"" "native recommendation start event"
expect_contains "\"play_session_id\":\"$RECOMMENDATION_SESSION\"" "native recommendation start session"

# 推荐反馈统计：前面的不带 track=false similar 已记录曝光，start 已记录点击归因。
FEEDBACK_PATH=/api/v1/recommendations/feedback
request POST "$FEEDBACK_PATH/rebuild" "$READ" ''
expect_status 403 "recommendation feedback rebuild read role"
expect_code 1103 "recommendation feedback rebuild read role"
request POST "$FEEDBACK_PATH/rebuild" "$WRITE_TOKEN" ''
expect_status 200 "recommendation feedback rebuild"
expect_code 0 "recommendation feedback rebuild"
expect_contains '"items":[' "recommendation feedback rebuild items"
expect_contains '"seeds":[' "recommendation feedback rebuild seeds"
expect_contains '"generated_at":' "recommendation feedback rebuild generated_at"
REBUILD_GENERATED_AT=$(printf '%s' "$BODY" | sed -n 's/.*"generated_at":\([0-9][0-9]*\).*/\1/p')
case "$REBUILD_GENERATED_AT" in
  ''|*[!0-9]*) fail "recommendation feedback generated_at invalid: $BODY" ;;
esac
[ "$REBUILD_GENERATED_AT" -gt 0 ] || fail "recommendation feedback generated_at must be positive: $BODY"
FEEDBACK_ITEM=$(feedback_object_for item_id "$ROOT_TWO_ID" "recommendation feedback item")
case "$FEEDBACK_ITEM" in
  *'"impressions":2'*'"clicks":1'*'"score":0.5'*) ;;
  *) fail "recommendation feedback item counts mismatch: $FEEDBACK_ITEM; body=$BODY" ;;
esac
FEEDBACK_SEED=$(feedback_object_for source_item_id "$SIMILAR_SEED_ID" "recommendation feedback seed")
case "$FEEDBACK_SEED" in
  *'"impressions":5'*'"clicks":1'*) ;;
  *) fail "recommendation feedback seed counts mismatch: $FEEDBACK_SEED; body=$BODY" ;;
esac

request GET "$FEEDBACK_PATH?limit=10" "$READ"
expect_status 200 "recommendation feedback read"
expect_code 0 "recommendation feedback read"
expect_contains "\"source_item_id\":\"$SIMILAR_SEED_ID\"" "recommendation feedback read seed"
expect_contains "\"item_id\":\"$ROOT_TWO_ID\"" "recommendation feedback read item"
request GET "$FEEDBACK_PATH?limit=0" "$READ"
expect_status 400 "recommendation feedback bad limit"
expect_code 1002 "recommendation feedback bad limit"

# 推荐归因列表：默认用户、来源/目标、会话、时间与当前个人评分。
ATTRIBUTIONS_PATH=/api/v1/recommendations/attributions
request GET "$ATTRIBUTIONS_PATH?limit=50" "$READ"
expect_status 200 "native recommendation attribution default user"
expect_code 0 "native recommendation attribution default user"
expect_contains '"items":[' "native recommendation attribution items"
ATTRIBUTION_VIEW=$(attribution_view_json "$SIMILAR_RECOMMENDATION_ID" "native recommendation attribution default user")
case "$ATTRIBUTION_VIEW" in
  *"\"recommendation_id\":\"$SIMILAR_RECOMMENDATION_ID\""*) ;;
  *) fail "native recommendation attribution id mismatch: $ATTRIBUTION_VIEW" ;;
esac
case "$ATTRIBUTION_VIEW" in
  *"\"source_item_id\":\"$SIMILAR_SEED_ID\""*) ;;
  *) fail "native recommendation attribution source mismatch: $ATTRIBUTION_VIEW" ;;
esac
case "$ATTRIBUTION_VIEW" in
  *"\"item_id\":\"$ROOT_TWO_ID\""*) ;;
  *) fail "native recommendation attribution item mismatch: $ATTRIBUTION_VIEW" ;;
esac
case "$ATTRIBUTION_VIEW" in
  *"\"rank\":$SIMILAR_RECOMMENDATION_RANK"*) ;;
  *) fail "native recommendation attribution rank mismatch: $ATTRIBUTION_VIEW" ;;
esac
case "$ATTRIBUTION_VIEW" in
  *"\"play_session_id\":\"$RECOMMENDATION_SESSION\""*) ;;
  *) fail "native recommendation attribution session mismatch: $ATTRIBUTION_VIEW" ;;
esac
ATTRIBUTION_AT=$(printf '%s' "$ATTRIBUTION_VIEW" | sed -n 's/.*"at":\([0-9][0-9]*\).*/\1/p')
case "$ATTRIBUTION_AT" in
  ''|*[!0-9]*) fail "native recommendation attribution at invalid: $ATTRIBUTION_VIEW" ;;
esac
[ "$ATTRIBUTION_AT" -gt 0 ] || fail "native recommendation attribution at must be Unix seconds: $ATTRIBUTION_VIEW"
ATTRIBUTION_USER_DATA=$(printf '%s' "$ATTRIBUTION_VIEW" | sed -n 's/.*"user_data":\(.*\)/\1/p')
[ -n "$ATTRIBUTION_USER_DATA" ] || fail "native recommendation attribution user_data missing: $ATTRIBUTION_VIEW"
case "$ATTRIBUTION_USER_DATA" in
  *'"rating":'*) fail "native recommendation attribution unrated user_data has rating: $ATTRIBUTION_VIEW" ;;
esac

for bad_limit in 0 999; do
  request GET "$ATTRIBUTIONS_PATH?limit=$bad_limit" "$READ"
  expect_status 400 "native recommendation attribution limit $bad_limit"
  expect_code 1002 "native recommendation attribution limit $bad_limit"
done
request GET "$ATTRIBUTIONS_PATH?limit=abc" "$READ"
expect_status 400 "native recommendation attribution limit format"
expect_code 1001 "native recommendation attribution limit format"
request GET "$ATTRIBUTIONS_PATH?user_id=missing&limit=50" "$READ"
expect_status 400 "native recommendation attribution missing user"
expect_code 1001 "native recommendation attribution missing user"

request PUT "/api/v1/items/$ROOT_TWO_ID/user-data" "$ADMIN" '{"rating":4.5}'
expect_status 200 "native recommendation attribution rating set"
expect_code 0 "native recommendation attribution rating set"
request GET "$ATTRIBUTIONS_PATH?user_id=$DEFAULT_USER_ID&limit=50" "$READ"
expect_status 200 "native recommendation attribution explicit default user"
expect_code 0 "native recommendation attribution explicit default user"
ATTRIBUTION_VIEW=$(attribution_view_json "$SIMILAR_RECOMMENDATION_ID" "native recommendation attribution explicit default user")
ATTRIBUTION_USER_DATA=$(printf '%s' "$ATTRIBUTION_VIEW" | sed -n 's/.*"user_data":\(.*\)/\1/p')
case "$ATTRIBUTION_USER_DATA" in
  *'"rating":4.5'*) ;;
  *) fail "native recommendation attribution user_data.rating mismatch: $ATTRIBUTION_VIEW" ;;
esac
request PUT "/api/v1/items/$ROOT_TWO_ID/user-data" "$ADMIN" '{"rating":null}'
expect_status 200 "native recommendation attribution rating clear"
expect_code 0 "native recommendation attribution rating clear"

request POST /api/v1/playback/report "$ADMIN" \
  "{\"event\":\"stop\",\"play_session_id\":\"$RECOMMENDATION_SESSION\"}"
expect_status 200 "native recommendation stop"
expect_code 0 "native recommendation stop"
expect_contains "\"event\":\"stop\"" "native recommendation stop event"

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
request GET "/UserItems/$ITEM_ID/UserData?UserId=$HISTORY_USER" "$ADMIN"
expect_status 200 "history data survives restart"
expect_contains '"PlayCount":4' "persisted imported play count"

request POST /Users/New "$WRITE_TOKEN" '{"Name":"API Guest","Password":"local test password"}'
expect_status 403 "account creation requires administrator"
request POST /Users/New "$ADMIN" '{"Name":"API Guest","Password":"local test password"}'
expect_status 200 "create second local account"
LOCAL_USER_ID=$(printf '%s' "$BODY" | sed -n 's/.*"Id":"\([^"]*\)","Name":"API Guest".*/\1/p')
[ -n "$LOCAL_USER_ID" ] || fail "second local account id missing"
request POST /Users/AuthenticateByName "$WRITE_TOKEN" '{"Username":"API Guest","Pw":"local test password"}'
expect_status 200 "login as second local account"
LOCAL_USER_TOKEN=$(printf '%s' "$BODY" | sed -n 's/.*"AccessToken":"\([^"]*\)".*/\1/p')
[ -n "$LOCAL_USER_TOKEN" ] || fail "second local account token missing"
request GET "/Users/Me?api_key=$LOCAL_USER_TOKEN" ""
expect_status 200 "second account identity"
expect_contains "$LOCAL_USER_ID" "current user is second account"
request POST "/UserItems/$ITEM_ID/UserData?UserId=$HISTORY_USER&api_key=$LOCAL_USER_TOKEN" "" '{"IsFavorite":true}'
expect_status 401 "account session cannot update another user"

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
printf 'alternate-version-media' > "$COMPAT_ROOT/CP-001/CP-001 - 2160p.mp4"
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
expect_contains '"total":1' "two files are one movie"
request POST "/Items/$COMPAT_ITEM_ID/PlaybackInfo?api_key=$ADMIN" "" '{}'
expect_status 200 "negotiate movie versions"
expect_contains '"Name":"2160p","Container":"mp4"' "alternate media source"
COMPAT_ALT_SOURCE=$(printf '%s' "$BODY" | sed -n 's/.*"Id":"\([^"]*\)","Name":"2160p".*/\1/p')
[ -n "$COMPAT_ALT_SOURCE" ] || fail "alternate source id missing"
request GET "/Videos/$COMPAT_ITEM_ID/stream?MediaSourceId=$COMPAT_ALT_SOURCE&api_key=$READ" ""
expect_status 200 "stream alternate movie version"
[ "$BODY" = "alternate-version-media" ] || fail "stream did not use the selected version"
request GET "/Videos/$COMPAT_ITEM_ID/stream?MediaSourceId=missing&api_key=$READ" ""
expect_status 404 "unknown movie source"
request DELETE "/Items/$COMPAT_ITEM_ID?api_key=$ADMIN" ""
expect_status 204 "jellyfin item delete"
[ ! -f "$COMPAT_ROOT/CP-001/CP-001.mkv" ] || fail "jellyfin delete left media file"
[ ! -f "$COMPAT_ROOT/CP-001/CP-001 - 2160p.mp4" ] || fail "jellyfin delete left alternate version"
request GET "/Items/$COMPAT_ITEM_ID?api_key=$ADMIN" ""
expect_status 404 "jellyfin deleted item missing"

mkdir -p "$COMPAT_ROOT/Example Series/Season 01" "$COMPAT_ROOT/Example Series/Season 02"
printf '<tvshow><title>Example Series</title></tvshow>' > "$COMPAT_ROOT/Example Series/tvshow.nfo"
printf 'season-one' > "$COMPAT_ROOT/Example Series/Season 01/Series S01E01.mkv"
printf 'season-one-alt' > "$COMPAT_ROOT/Example Series/Season 01/Series S01E01 - 2160p.mp4"
printf 'season-two' > "$COMPAT_ROOT/Example Series/Season 02/Series S02E01.mkv"
start_scan "{\"library\":\"$COMPAT_LIBRARY\"}"
wait_scan
request GET "/Items?IncludeItemTypes=Series&SearchTerm=Example%20Series&api_key=$READ" ""
expect_status 200 "series list"
expect_contains '"TotalRecordCount":1' "series count"
COMPAT_SERIES=$(printf '%s' "$BODY" | sed -n 's/.*"Items":\[{"Id":"\([^"]*\)".*/\1/p')
[ -n "$COMPAT_SERIES" ] || fail "series id missing"
request GET "/Shows/$COMPAT_SERIES/Seasons?api_key=$READ" ""
expect_status 200 "season list"
expect_contains '"TotalRecordCount":2' "multiple seasons"
COMPAT_SEASON=$(printf '%s' "$BODY" | sed -n 's/.*"Items":\[{"Id":"\([^"]*\)".*/\1/p')
[ -n "$COMPAT_SEASON" ] || fail "season id missing"
request GET "/Shows/$COMPAT_SERIES/Episodes?SeasonId=$COMPAT_SEASON&api_key=$READ" ""
expect_status 200 "episode list for chosen season"
expect_contains '"TotalRecordCount":1' "two episode versions are one episode"
expect_contains '2160p' "alternate episode source"
request GET "/Shows/$COMPAT_SERIES/Episodes?SeasonId=missing&api_key=$READ" ""
expect_status 404 "unknown season"

PLAN_PAYLOAD="{\"library\":\"$COMPAT_LIBRARY\",\"steps\":[{\"kind\":\"mkdir\",\"path\":\"organized\"}]}"
request POST /api/v1/plans "$WRITE_TOKEN" "$PLAN_PAYLOAD"
expect_status 403 "file maintenance requires admin"
request POST /api/v1/plans "$ADMIN" "$PLAN_PAYLOAD"
expect_status 200 "preview file maintenance"
expect_code 0 "preview file maintenance"
expect_contains '"status":"ready"' "plan ready"
MAINTENANCE_PLAN=$(printf '%s' "$BODY" | sed -n 's/.*"data":{"id":"\([^"]*\)".*/\1/p')
[ -n "$MAINTENANCE_PLAN" ] || fail "plan id missing"
[ ! -e "$COMPAT_ROOT/organized" ] || fail "preview modified filesystem"
request GET /api/v1/plans/missing "$ADMIN"
expect_status 404 "unknown maintenance plan"
expect_code 1400 "unknown maintenance plan"
request GET "/api/v1/plans/$MAINTENANCE_PLAN" "$ADMIN"
expect_status 200 "read maintenance preview"
request POST "/api/v1/plans/$MAINTENANCE_PLAN/apply" "$ADMIN"
expect_status 200 "apply maintenance plan"
expect_code 0 "apply maintenance plan"
[ -d "$COMPAT_ROOT/organized" ] || fail "apply did not create planned directory"
request POST "/api/v1/plans/$MAINTENANCE_PLAN/apply" "$ADMIN"
expect_status 200 "maintenance apply is idempotent"
expect_code 1415 "maintenance already completed"
request GET "/api/v1/operations?plan_id=$MAINTENANCE_PLAN" "$ADMIN"
expect_status 200 "maintenance audit"
expect_contains "\"plan_id\":\"$MAINTENANCE_PLAN\"" "record maintenance operation"

request DELETE "/api/v1/library-settings/$COMPAT_LIBRARY" "$ADMIN" ""
expect_status 200 "compat delete library cleanup"

# 启用真实 ffmpeg/ffprobe，端到端验证媒体流提取、Remux HLS 切片与外挂字幕转换
if command -v ffmpeg >/dev/null 2>&1 && command -v ffprobe >/dev/null 2>&1; then
  REAL_FFMPEG=$(command -v ffmpeg)
  REAL_FFPROBE=$(command -v ffprobe)
  stop_server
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
    "ffmpeg": "$REAL_FFMPEG",
    "ffprobe": "$REAL_FFPROBE"
  }
}
CFG
  start_server

  PB_ROOT="$TMP/pb-media"
  mkdir -p "$PB_ROOT/PB-REAL"
  cat > "$PB_ROOT/PB-REAL/PB-REAL.nfo" <<'NFO'
<movie><title>PB-REAL 实测影片</title><year>2026</year><genre>Action</genre></movie>
NFO
  cat > "$PB_ROOT/PB-REAL/PB-REAL.zh.srt" <<'SRT'
1
00:00:00,400 --> 00:00:02,000
Real Subtitle Line
SRT
  cat > "$TMP/embedded.srt" <<'SRT'
1
00:00:00,300 --> 00:00:02,100
Embedded Subtitle Line
SRT
  printf '\120\107\000\001\137\220\000\001\137\220\200\000\000' > "$TMP/embedded.sup"
  "$REAL_FFMPEG" -y -v error \
    -f lavfi -i testsrc=size=320x180:rate=24:duration=2.5 \
    -f lavfi -i sine=frequency=440:sample_rate=44100:duration=2.5 \
    -f lavfi -i sine=frequency=880:sample_rate=44100:duration=2.5 \
    -i "$TMP/embedded.srt" -f sup -i "$TMP/embedded.sup" -map 0:v -map 1:a -map 2:a -map 3:s -map 4:s \
    -c:v libx264 -pix_fmt yuv420p -c:a aac -ac:a:1 2 -c:s:0 srt -c:s:1 copy \
    "$PB_ROOT/PB-REAL/PB-REAL.mkv"
  "$REAL_FFMPEG" -y -v error -f lavfi -i color=c=red:size=320x180 -frames:v 1 \
    "$PB_ROOT/PB-REAL/poster.png"

  request PUT /api/v1/library-settings/pb-real "$ADMIN" \
    "{\"name\":\"PB Real\",\"enabled\":true,\"roots\":[\"$PB_ROOT\"]}"
  expect_status 200 "pb-real library create"
  start_scan '{"library":"pb-real"}'
  wait_scan

  request GET "/api/v1/items?library=pb-real" "$READ"
  expect_status 200 "pb-real items"
  expect_contains '"codec":"h264"' "pb-real ffprobe video codec"
  expect_contains '"is_external":true' "pb-real external subtitle"
  PB_ITEM_ID=$(printf '%s' "$BODY" | grep -o '"id":"[0-9a-f]\{32\}"' | head -1 | cut -d '"' -f4)
  [ -n "$PB_ITEM_ID" ] || fail "pb-real item id missing: $BODY"

  THUMB_URL="$BASE/api/v1/items/$PB_ITEM_ID/images/Primary?maxWidth=64&api_key=$READ"
  THUMB_STATUS=$(curl -sS -D "$TMP/thumb.headers" -o "$TMP/thumb.jpg" -w '%{http_code}' "$THUMB_URL")
  [ "$THUMB_STATUS" = 200 ] || fail "thumbnail HTTP $THUMB_STATUS"
  THUMB_CT=$(tr -d '\r' < "$TMP/thumb.headers" | awk 'tolower($1)=="content-type:"{print $2}')
  case "$THUMB_CT" in
    image/jpeg*) ;;
    *) fail "thumbnail content type: $THUMB_CT" ;;
  esac
  THUMB_WIDTH=$("$REAL_FFPROBE" -v error -select_streams v:0 -show_entries stream=width \
    -of csv=p=0 "$TMP/thumb.jpg")
  [ "$THUMB_WIDTH" = 64 ] || fail "thumbnail width = $THUMB_WIDTH, want 64"
  THUMB_ETAG=$(tr -d '\r' < "$TMP/thumb.headers" | awk 'tolower($1)=="etag:"{print $2}')
  [ -n "$THUMB_ETAG" ] || fail "thumbnail etag missing"
  THUMB_304=$(curl -sS -o /dev/null -w '%{http_code}' -H "If-None-Match: $THUMB_ETAG" "$THUMB_URL")
  [ "$THUMB_304" = 304 ] || fail "thumbnail conditional HTTP $THUMB_304"
  request GET "/api/v1/items/$PB_ITEM_ID/images/Primary?maxWidth=x" "$READ"
  expect_status 400 "thumbnail bad width"
  expect_code 1001 "thumbnail bad width"
  request GET "/api/v1/items/$PB_ITEM_ID/images/Primary?maxHeight=9000" "$READ"
  expect_status 400 "thumbnail out of range"
  expect_code 1002 "thumbnail out of range"

  request GET /api/v1/playback/status "$READ"
  expect_status 200 "pb-real playback status"
  expect_contains '"available":true' "pb-real ffmpeg available"

  request POST "/api/v1/items/$PB_ITEM_ID/playback" "$READ" \
    '{"enable_direct_play":false,"allow_transcode":false}'
  expect_status 406 "native playback disables direct play"
  expect_code 1608 "native playback disables direct play"
  request POST "/api/v1/items/$PB_ITEM_ID/playback" "$READ" \
    '{"enable_direct_play":false,"direct_play_containers":["mp4"],"video_codecs":["h264"],"audio_codecs":["aac"],"audio_stream_index":2}'
  expect_status 200 "pb-real native playback remux"
  expect_contains '"mode":"remux"' "pb-real remux mode"
  expect_contains '"media_sources":[' "native playback lists source choices"
  expect_contains 'audio_stream_index=2' "native playback carries selected track into HLS"
  PB_SUB_URL=$(printf '%s' "$BODY" | grep -o "/api/v1/items/$PB_ITEM_ID/subtitles/5[^\" ]*" | head -1 | sed 's/\\u0026/\&/g')
  [ -n "$PB_SUB_URL" ] || fail "pb-real native subtitle url missing: $BODY"
  SUB_STATUS=$(curl -sS -H "Authorization: Bearer $READ" -o "$TMP/native.vtt" -w '%{http_code}' "$BASE$PB_SUB_URL")
  [ "$SUB_STATUS" = 200 ] || fail "native vtt HTTP $SUB_STATUS"
  grep -q 'WEBVTT' "$TMP/native.vtt" || fail "native vtt missing WEBVTT header"
  grep -q 'Real Subtitle Line' "$TMP/native.vtt" || fail "native vtt missing text"
  request GET "/api/v1/items/$PB_ITEM_ID/subtitles/3" "$READ"
  expect_status 200 "native embedded subtitle extraction"
  expect_contains 'WEBVTT' "native embedded subtitle header"
  expect_contains 'Embedded Subtitle Line' "native embedded subtitle text"
  NATIVE_SUP_STATUS=$(curl -sS -H "Authorization: Bearer $READ" -o "$TMP/native.sup" \
    -w '%{http_code}' "$BASE/api/v1/items/$PB_ITEM_ID/subtitles/4.sup")
  [ "$NATIVE_SUP_STATUS" = 200 ] || fail "native SUP HTTP $NATIVE_SUP_STATUS"
  [ "$(head -c 2 "$TMP/native.sup")" = PG ] || fail "native SUP signature missing"
  request GET "/api/v1/items/$PB_ITEM_ID/subtitles/2" "$READ"
  expect_status 404 "audio index cannot be used as subtitle"
  expect_code 1610 "audio index cannot be used as subtitle"
  request GET "/api/v1/items/$PB_ITEM_ID/master.m3u8?audio_stream_index=3" "$READ"
  expect_status 400 "subtitle index cannot be used as audio"
  expect_code 1001 "subtitle index cannot be used as audio"

  request POST "/Items/$PB_ITEM_ID/PlaybackInfo?api_key=$USER_TOKEN" "" \
    '{"EnableDirectPlay":false,"EnableDirectStream":true,"EnableTranscoding":true,"AudioStreamIndex":2,"DeviceProfile":{"DirectPlayProfiles":[{"Container":"mp4","Type":"Video","VideoCodec":"h264","AudioCodec":"aac"}]}}'
  expect_status 200 "pb-real jellyfin playbackinfo"
  expect_contains '"TranscodingUrl"' "pb-real transcoding url"
  PB_SESSION=$(printf '%s' "$BODY" | sed -n 's/.*"PlaySessionId":"\([^"]*\)".*/\1/p')
  PB_MASTER=$(printf '%s' "$BODY" | sed -n 's/.*"TranscodingUrl":"\([^"]*\)".*/\1/p' | sed 's/\\u0026/\&/g')
  [ -n "$PB_SESSION" ] && [ -n "$PB_MASTER" ] || fail "pb-real playbackinfo fields missing: $BODY"
  MASTER_STATUS=$(curl -sS -o "$TMP/master.m3u8" -w '%{http_code}' "$BASE$PB_MASTER&api_key=$READ")
  [ "$MASTER_STATUS" = 200 ] || fail "jellyfin master.m3u8 HTTP $MASTER_STATUS"
  PB_MAIN=$(grep '/main.m3u8' "$TMP/master.m3u8" | head -1 | tr -d '\r')
  [ -n "$PB_MAIN" ] || fail "master.m3u8 missing main.m3u8: $(cat "$TMP/master.m3u8")"
  MAIN_STATUS=$(curl -sS -o "$TMP/main.m3u8" -w '%{http_code}' "$BASE$PB_MAIN")
  [ "$MAIN_STATUS" = 200 ] || fail "jellyfin main.m3u8 HTTP $MAIN_STATUS"
  grep -q 'seg_00000.ts' "$TMP/main.m3u8" || fail "main.m3u8 missing seg_00000.ts"
  PB_SEG_URL=$(printf '%s' "$PB_MAIN" | sed 's/main\.m3u8/seg_00000.ts/')
  SEG_STATUS=$(curl -sS -o "$TMP/seg0.ts" -w '%{http_code}' "$BASE$PB_SEG_URL")
  [ "$SEG_STATUS" = 200 ] || fail "jellyfin seg_00000.ts HTTP $SEG_STATUS"
  [ -s "$TMP/seg0.ts" ] || fail "jellyfin seg_00000.ts is empty"
  PB_CHANNELS=$("$REAL_FFPROBE" -v error -select_streams a:0 -show_entries stream=channels \
    -of csv=p=0 "$TMP/seg0.ts" | awk '/^[0-9]+/{print $1; exit}')
  [ "$PB_CHANNELS" = 2 ] || fail "selected audio track has $PB_CHANNELS channels, expected stereo"

  PB_SUB_VTT=$(printf '%s' "$BODY" | grep -o "/Videos/$PB_ITEM_ID/[^\" ]*/Subtitles/3/Stream.vtt" | head -1)
  [ -n "$PB_SUB_VTT" ] || fail "pb-real jellyfin subtitle url missing: $BODY"
  JF_VTT_STATUS=$(curl -sS -o "$TMP/jf.vtt" -w '%{http_code}' "$BASE$PB_SUB_VTT?api_key=$READ")
  [ "$JF_VTT_STATUS" = 200 ] || fail "jellyfin Stream.vtt HTTP $JF_VTT_STATUS"
  grep -q 'Embedded Subtitle Line' "$TMP/jf.vtt" || fail "jellyfin vtt missing embedded text"
  PB_SUP_URL=$(printf '%s' "$PB_SUB_VTT" | sed 's@/3/Stream.vtt@/4/Stream.sup@')
  JF_SUP_STATUS=$(curl -sS -o "$TMP/jf.sup" -w '%{http_code}' "$BASE$PB_SUP_URL?api_key=$READ")
  [ "$JF_SUP_STATUS" = 200 ] || fail "jellyfin Stream.sup HTTP $JF_SUP_STATUS"
  cmp -s "$TMP/native.sup" "$TMP/jf.sup" || fail "jellyfin SUP differs from native extraction"
  request GET "${PB_SUB_VTT%.vtt}.sup?api_key=$READ" ""
  expect_status 404 "jellyfin SUP requires PGS track"

  request GET /api/v1/overview "$READ"
  expect_code 0 "playback metrics"
  expect_contains '"remux":{"count":2,"average_ms":' "two successful remux negotiations"
  request DELETE /api/v1/playback/cache "$READ"
  expect_status 403 "read token cannot clear cache"
  expect_code 1103 "read token cannot clear cache"
  STALE_DIR="$TMP/data/transcode/stale-aaaaaaaa"
  mkdir -p "$STALE_DIR"
  cp "$TMP/seg0.ts" "$STALE_DIR/seg_00000.ts"
  request GET /api/v1/playback/cache "$READ"
  expect_status 200 "playback cache usage"
  expect_not_contains '"thumbnail_bytes":0' "thumbnail disk usage"
  expect_not_contains '"transcode_bytes":0' "transcode disk usage"
  expect_not_contains '"trickplay_bytes":' "trickplay disk usage removed"
  request DELETE /api/v1/playback/cache "$ADMIN"
  expect_status 200 "playback cache cleanup"
  expect_contains '"thumbnail_bytes":0' "thumbnail cache cleared"
  expect_not_contains '"transcode_bytes":0' "active transcode cache retained"
  [ ! -e "$STALE_DIR" ] || fail "inactive transcode cache was retained"
  SEG_AFTER_CLEAN=$(curl -sS -o "$TMP/seg-after-clean.ts" -w '%{http_code}' "$BASE$PB_SEG_URL")
  [ "$SEG_AFTER_CLEAN" = 200 ] || fail "active segment after cache cleanup HTTP $SEG_AFTER_CLEAN"
  cmp -s "$TMP/seg0.ts" "$TMP/seg-after-clean.ts" || fail "active segment changed during cache cleanup"

  PB_SWITCH=$(printf '%s' "$PB_MASTER" | sed 's/AudioStreamIndex=2/AudioStreamIndex=1/')
  [ "$PB_SWITCH" != "$PB_MASTER" ] || fail "jellyfin master audio selection param missing"
  request GET "$PB_SWITCH&api_key=$READ" ""
  expect_status 200 "switch audio on existing play session"
  PB_SWITCH_MAIN=$(printf '%s\n' "$BODY" | awk '/\/main\.m3u8/ {print; exit}')
  [ -n "$PB_SWITCH_MAIN" ] && [ "$PB_SWITCH_MAIN" != "$PB_MAIN" ] || fail "audio switch reused the old media playlist"
  request GET "$PB_SEG_URL" ""
  expect_status 404 "old audio generation expired"
  PB_SWITCH_SEG=$(printf '%s' "$PB_SWITCH_MAIN" | sed 's/main\.m3u8/seg_00000.ts/')
  SWITCH_STATUS=$(curl -sS -o "$TMP/seg-mono.ts" -w '%{http_code}' "$BASE$PB_SWITCH_SEG")
  [ "$SWITCH_STATUS" = 200 ] || fail "switched segment HTTP $SWITCH_STATUS"
  SWITCH_CHANNELS=$("$REAL_FFPROBE" -v error -select_streams a:0 -show_entries stream=channels \
    -of csv=p=0 "$TMP/seg-mono.ts" | awk '/^[0-9]+/{print $1; exit}')
  [ "$SWITCH_CHANNELS" = 1 ] || fail "switched track has $SWITCH_CHANNELS channels, expected mono"

  request GET /api/v1/playback/status "$READ"
  expect_status 200 "pb-real active status"
  expect_contains "$PB_SESSION" "pb-real active session listed"
  request DELETE "/api/v1/playback/transcodes/$PB_SESSION" "$ADMIN"
  expect_status 200 "pb-real stop transcode"
  expect_contains '"stopped":true' "pb-real stop transcode flag"
  request DELETE "/api/v1/playback/transcodes/$PB_SESSION" "$ADMIN"
  expect_status 404 "pb-real stop stopped transcode"
  expect_code 1604 "pb-real stop stopped transcode"

  request DELETE /api/v1/library-settings/pb-real "$ADMIN" ""
  expect_status 200 "pb-real library cleanup"
fi

# 重复检测、磁盘与媒体库体检、字幕列表与自动备份原生接口。
mkdir -p "$TMP/diag/SSIS-888-A" "$TMP/diag/SSIS-888-B" "$TMP/diag/OrphanNFO"
printf 'video-dup-hq-payload' > "$TMP/diag/SSIS-888-A/SSIS-888.mp4"
printf '<movie><title>SSIS-888 HQ</title><year>2025</year></movie>' > "$TMP/diag/SSIS-888-A/movie.nfo"
printf 'video-dup' > "$TMP/diag/SSIS-888-B/SSIS-888.mp4"
printf '<movie><title>SSIS-888 LQ</title><year>2025</year></movie>' > "$TMP/diag/SSIS-888-B/movie.nfo"
printf '<movie><title>Ghost</title></movie>' > "$TMP/diag/OrphanNFO/movie.nfo"
request PUT /api/v1/library-settings/diag-live "$ADMIN" "{\"name\":\"Diag Live\",\"enabled\":true,\"roots\":[\"$TMP/diag\"]}"
expect_status 200 "diag-live library create"
start_scan '{"library":"diag-live"}' "$ADMIN"
wait_scan

request GET '/api/v1/duplicates?library=diag-live&mode=metadata' "$READ"
expect_status 200 "duplicates list"
expect_code 0 "duplicates list"
expect_contains '"total_groups":1' "duplicates found 1 group"
request GET '/api/v1/duplicates?mode=invalid' "$READ"
expect_status 400 "duplicates invalid mode"
expect_code 1001 "duplicates invalid mode"

request POST /api/v1/duplicates/cleanup-plan "$READ" '{"delete_item_ids":["x"]}'
expect_status 403 "duplicates cleanup-plan read forbidden"
expect_code 1103 "duplicates cleanup-plan read forbidden"
request POST /api/v1/duplicates/cleanup-plan "$ADMIN" '{"delete_item_ids":[]}'
expect_status 400 "duplicates cleanup-plan empty list"
expect_code 1000 "duplicates cleanup-plan empty list"

request GET '/api/v1/diagnostics/storage?library=diag-live' "$READ"
expect_status 200 "diagnostics storage"
expect_code 0 "diagnostics storage"
expect_contains '"largest_items":' "diagnostics storage largest_items"
request GET '/api/v1/diagnostics/storage?library=missing-lib' "$READ"
expect_status 404 "diagnostics storage unknown library"
expect_code 1700 "diagnostics storage unknown library"

request GET '/api/v1/diagnostics/health?library=diag-live' "$READ"
expect_status 200 "diagnostics health"
expect_code 0 "diagnostics health"
expect_contains '"orphan_sidecar_count":1' "diagnostics health orphan_sidecar_count"
request GET '/api/v1/diagnostics/health?limit=0' "$READ"
expect_status 400 "diagnostics health invalid limit"
expect_code 1002 "diagnostics health invalid limit"

request GET '/api/v1/items?library=diag-live&limit=1' "$READ"
expect_status 200 "fetch live item for subtitles"
LIVE_ITEM_ID=$(printf '%s' "$BODY" | grep -o '"id":"[^"]*"' | head -1 | sed 's/"id":"//;s/"//')
[ -n "$LIVE_ITEM_ID" ] || fail "live item id missing: $BODY"

request GET "/api/v1/items/$LIVE_ITEM_ID/subtitles" "$READ"
expect_status 200 "native subtitles list"
expect_code 0 "native subtitles list"
expect_contains '"items":' "native subtitles items"
request GET /api/v1/items/nonexistent-item/subtitles "$READ"
expect_status 404 "native subtitles missing item"
expect_code 1600 "native subtitles missing item"

request POST "/api/v1/items/$LIVE_ITEM_ID/subtitles" "$ADMIN" '{"language":"zh","format":"srt","content":"MQowMDowMDowMSwwMDAgLS0+IDAwOjAwOjAzLDAwMApIZWxsbwo="}'
expect_status 200 "native subtitle upload"
expect_code 0 "native subtitle upload"
expect_contains '"filename":' "native subtitle upload filename"
request POST "/api/v1/items/$LIVE_ITEM_ID/subtitles" "$ADMIN" '{"language":"zh","format":"exe","content":"MQ=="}'
expect_status 400 "native subtitle upload invalid format"
expect_code 1001 "native subtitle upload invalid format"

request GET /api/v1/trickplay/status "$READ"
expect_status 404 "trickplay status removed"
expect_code 1200 "trickplay status removed"
request POST /api/v1/trickplay/backfill "$ADMIN" '{"limit":1}'
expect_status 404 "trickplay backfill removed"
expect_code 1200 "trickplay backfill removed"
request GET "/api/v1/items/$LIVE_ITEM_ID/trickplay" "$READ"
expect_status 404 "item trickplay removed"
expect_code 1200 "item trickplay removed"

request DELETE /api/v1/library-settings/diag-live "$ADMIN" ""
expect_status 200 "diag-live library cleanup"

request GET /api/v1/backups "$READ"
expect_status 403 "backups read forbidden"
expect_code 1103 "backups read forbidden"
request GET /api/v1/backups "$ADMIN"
expect_status 200 "backups list"
expect_code 0 "backups list"
expect_contains '"items":' "backups list items"
request POST /api/v1/backups "$ADMIN" '{"retain_count":999}'
expect_status 400 "backups retain out of range"
expect_code 1002 "backups retain out of range"
request POST /api/v1/backups "$ADMIN" '{"include_images":true,"retain_count":5}'
expect_status 200 "backups create"
expect_code 0 "backups create"
expect_contains '"verified":true' "backups create verified"
BACKUP_ID=$(printf '%s' "$BODY" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
[ -n "$BACKUP_ID" ] || fail "backup id missing: $BODY"

request GET "/api/v1/backups/$BACKUP_ID" "$ADMIN"
expect_status 200 "backups get"
expect_code 0 "backups get"
request GET /api/v1/backups/invalid-id "$ADMIN"
expect_status 400 "backups get invalid id"
expect_code 1001 "backups get invalid id"

request POST "/api/v1/backups/$BACKUP_ID/verify" "$ADMIN" '{}'
expect_status 200 "backups verify"
expect_code 0 "backups verify"
expect_contains '"valid":true' "backups verify valid"
request POST /api/v1/backups/backup-20261212-000000-00000000/verify "$ADMIN" '{}'
expect_status 404 "backups verify missing"
expect_code 1200 "backups verify missing"

request POST "/api/v1/backups/$BACKUP_ID/restore" "$ADMIN" '{"dry_run":false,"confirm":false}'
expect_status 400 "backups restore requires confirm"
expect_code 1001 "backups restore requires confirm"
request POST "/api/v1/backups/$BACKUP_ID/restore" "$ADMIN" '{"dry_run":true}'
expect_status 200 "backups restore dry_run"
expect_code 0 "backups restore dry_run"
expect_contains '"dry_run":true' "backups restore dry_run flag"

request POST /api/v1/schedules/backup/run "$ADMIN" '{}'
expect_status 200 "backup schedule manual run"
expect_code 0 "backup schedule manual run"

request DELETE "/api/v1/backups/$BACKUP_ID" "$ADMIN"
expect_status 200 "backups delete"
expect_code 0 "backups delete"
expect_contains '"deleted":true' "backups delete flag"
request DELETE "/api/v1/backups/$BACKUP_ID" "$ADMIN"
expect_status 404 "backups delete missing"
expect_code 1200 "backups delete missing"

# 显式推荐负反馈（不感兴趣 / 降权 / 撤销）
request GET /api/v1/recommendations/dislikes "$READ"
expect_status 200 "recommendation dislikes list"
expect_code 0 "recommendation dislikes list"
expect_contains '"items":' "recommendation dislikes items"
request GET '/api/v1/recommendations/dislikes?target_type=invalid' "$READ"
expect_status 400 "recommendation dislikes invalid target_type"
expect_code 1001 "recommendation dislikes invalid target_type"
request POST /api/v1/recommendations/dislikes "$READ" "{\"target_type\":\"item\",\"target_key\":\"$ITEM_ID\"}"
expect_status 403 "recommendation dislikes read forbidden"
expect_code 1103 "recommendation dislikes read forbidden"
request POST /api/v1/recommendations/dislikes "$WRITE_TOKEN" '{"target_type":"tag","target_key":"drama","action":"downweight","weight":1.5}'
expect_status 400 "recommendation dislikes weight out of range"
expect_code 1002 "recommendation dislikes weight out of range"
request POST /api/v1/recommendations/dislikes "$WRITE_TOKEN" "{\"target_type\":\"item\",\"target_key\":\"$ITEM_ID\"}"
expect_status 200 "recommendation dislikes create item hide"
expect_code 0 "recommendation dislikes create item hide"
expect_contains '"action":"hide"' "recommendation dislikes item default hide"
DISLIKE_ID=$(printf '%s' "$BODY" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
[ -n "$DISLIKE_ID" ] || fail "dislike id missing: $BODY"
request POST /api/v1/recommendations/dislikes "$WRITE_TOKEN" '{"target_type":"tag","target_key":"Drama","target_label":"剧情"}'
expect_status 200 "recommendation dislikes create tag downweight"
expect_code 0 "recommendation dislikes create tag downweight"
expect_contains '"action":"downweight"' "recommendation dislikes tag default downweight"
TAG_DISLIKE_ID=$(printf '%s' "$BODY" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
[ -n "$TAG_DISLIKE_ID" ] || fail "tag dislike id missing: $BODY"
request DELETE "/api/v1/recommendations/dislikes/$DISLIKE_ID" "$WRITE_TOKEN"
expect_status 200 "recommendation dislikes delete"
expect_code 0 "recommendation dislikes delete"
expect_contains '"deleted":true' "recommendation dislikes deleted"
request DELETE "/api/v1/recommendations/dislikes/$DISLIKE_ID" "$WRITE_TOKEN"
expect_status 404 "recommendation dislikes delete missing"
expect_code 1200 "recommendation dislikes delete missing"
request DELETE "/api/v1/recommendations/dislikes/$TAG_DISLIKE_ID" "$WRITE_TOKEN"
expect_status 200 "recommendation dislikes cleanup tag"
expect_code 0 "recommendation dislikes cleanup tag"

# 远程受管目录（/api/v1/fs/*）：白名单工作目录、防越界、列表/读写、异步移动、服务端封面裁剪复用、清理
FS_DL_DIR="$TMP/fs-downloads"
FS_OUT_DIR="$TMP/fs-output"
mkdir -p "$FS_DL_DIR/SSIS-900" "$FS_OUT_DIR"
printf 'remote-video-bytes' > "$FS_DL_DIR/SSIS-900/SSIS-900.mp4"

request GET /api/v1/fs/roots "$READ"
expect_status 403 "fs roots read forbidden"
expect_code 1103 "fs roots read forbidden"

request PUT /api/v1/fs/workspace-roots/downloads "$WRITE_TOKEN" "{\"name\":\"下载目录\",\"path\":\"$FS_DL_DIR\"}"
expect_status 200 "fs workspace root put downloads"
expect_code 0 "fs workspace root put downloads"
expect_contains '"id":"downloads"' "fs workspace root downloads listed"

request PUT /api/v1/fs/workspace-roots/output "$WRITE_TOKEN" "{\"name\":\"输出目录\",\"path\":\"$FS_OUT_DIR\"}"
expect_status 200 "fs workspace root put output"
expect_code 0 "fs workspace root put output"

request PUT /api/v1/fs/workspace-roots/bad "$WRITE_TOKEN" '{"name":"root","path":"/"}'
expect_status 400 "fs workspace root reject root dir"
expect_code 1001 "fs workspace root reject root dir"

request GET "/api/v1/fs/list?path=%2Fetc" "$WRITE_TOKEN"
expect_status 400 "fs list outside whitelist rejected"
expect_code 1404 "fs list outside whitelist rejected"

request GET "/api/v1/fs/list?path=$FS_DL_DIR&recursive=true" "$WRITE_TOKEN"
expect_status 200 "fs list recursive"
expect_code 0 "fs list recursive"
expect_contains 'SSIS-900.mp4' "fs list contains video"

request POST /api/v1/fs/mkdir "$WRITE_TOKEN" "{\"path\":\"$FS_OUT_DIR/ActorZ/SSIS-900\"}"
expect_status 200 "fs mkdir"
expect_code 0 "fs mkdir"

printf '<movie><sorttitle>SSIS-900</sorttitle></movie>' > "$TMP/fs-sample.nfo"
request_file PUT "/api/v1/fs/file?path=$FS_OUT_DIR/ActorZ/SSIS-900/movie.nfo" "$WRITE_TOKEN" "application/xml" "$TMP/fs-sample.nfo"
expect_status 200 "fs file put"
expect_code 0 "fs file put"

request GET "/api/v1/fs/file?path=$FS_OUT_DIR/ActorZ/SSIS-900/movie.nfo" "$WRITE_TOKEN"
expect_status 200 "fs file get"
expect_contains 'SSIS-900' "fs file get body"

printf 'streamed-upload-payload-0123456789' > "$TMP/fs-upload.bin"
request_file PUT "/api/v1/fs/upload?path=$FS_OUT_DIR/ActorZ/SSIS-900/streamed.bin" "$WRITE_TOKEN" "application/octet-stream" "$TMP/fs-upload.bin"
expect_status 200 "fs upload put"
expect_code 0 "fs upload put"
[ "$(cat "$FS_OUT_DIR/ActorZ/SSIS-900/streamed.bin")" = "streamed-upload-payload-0123456789" ] || fail "fs upload content mismatch"

request_file PUT "/api/v1/fs/upload?path=$FS_OUT_DIR/ActorZ/SSIS-900/streamed.bin&overwrite=false" "$WRITE_TOKEN" "application/octet-stream" "$TMP/fs-upload.bin"
expect_status 409 "fs upload overwrite false collision"
expect_code 1406 "fs upload overwrite false collision"

request_file PUT "/api/v1/fs/upload?path=/etc/vfast-nope.bin" "$WRITE_TOKEN" "application/octet-stream" "$TMP/fs-upload.bin"
expect_status 400 "fs upload outside whitelist"
expect_code 1404 "fs upload outside whitelist"

request DELETE "/api/v1/fs/file?path=$FS_OUT_DIR/ActorZ/SSIS-900/streamed.bin" "$WRITE_TOKEN"
expect_status 200 "fs upload cleanup"
expect_code 0 "fs upload cleanup"

request POST /api/v1/fs/move "$WRITE_TOKEN" "{\"source\":\"$FS_DL_DIR/SSIS-900/SSIS-900.mp4\",\"destination\":\"$FS_OUT_DIR/ActorZ/SSIS-900/SSIS-900.mp4\",\"overwrite\":false}"
expect_status 200 "fs async move start"
expect_code 0 "fs async move start"
FS_TASK_ID=$(printf '%s' "$BODY" | sed -n 's/.*"id":"\([^"]*\)".*/\1/p')
[ -n "$FS_TASK_ID" ] || fail "fs move task id missing: $BODY"

FS_MOVED=0
for _ in 1 2 3 4 5 6 7 8 9 10 11 12 13 14 15 16 17 18 19 20; do
  request GET "/api/v1/fs/tasks/$FS_TASK_ID" "$WRITE_TOKEN"
  expect_status 200 "fs task poll"
  expect_code 0 "fs task poll"
  case "$BODY" in
    *'"state":"succeeded"'*) FS_MOVED=1; break ;;
    *'"state":"failed"'*) fail "fs move task failed: $BODY" ;;
  esac
  sleep 0.1
done
[ "$FS_MOVED" = "1" ] || fail "fs move task did not succeed: $BODY"
[ -f "$FS_OUT_DIR/ActorZ/SSIS-900/SSIS-900.mp4" ] || fail "fs moved file missing"
[ ! -f "$FS_DL_DIR/SSIS-900/SSIS-900.mp4" ] || fail "fs source file should be gone"

request POST /api/v1/fs/cover-prepare "$WRITE_TOKEN" "{\"source_folders\":[\"$FS_DL_DIR/SSIS-900\"],\"target_folder\":\"$FS_OUT_DIR/ActorZ/SSIS-900\",\"crop_mode\":\"right_half\"}"
expect_status 200 "fs cover-prepare none"
expect_code 0 "fs cover-prepare none"
expect_contains '"reused":false' "fs cover-prepare reused false"

request POST /api/v1/fs/cleanup "$WRITE_TOKEN" "{\"action\":\"delete_source_upward\",\"source_path\":\"$FS_DL_DIR/SSIS-900/SSIS-900.mp4\",\"target_path\":\"$FS_OUT_DIR/ActorZ/SSIS-900/SSIS-900.mp4\",\"movie_folder\":\"$FS_DL_DIR\",\"success_folder\":\"$FS_OUT_DIR\",\"extensions\":[\".mp4\"],\"delete_source_size_mb\":100}"
expect_status 200 "fs cleanup delete_source_upward"
expect_code 0 "fs cleanup delete_source_upward"
[ ! -d "$FS_DL_DIR/SSIS-900" ] || fail "fs empty source folder should be removed"

request DELETE /api/v1/fs/workspace-roots/downloads "$WRITE_TOKEN"
expect_status 200 "fs workspace root delete downloads"
expect_code 0 "fs workspace root delete downloads"
request DELETE /api/v1/fs/workspace-roots/output "$WRITE_TOKEN"
expect_status 200 "fs workspace root delete output"
expect_code 0 "fs workspace root delete output"

# Wave 2: 定向路径增量扫描契约与实时内存索引同步
PATHSCAN_ROOT="$TMP/pathscan"
mkdir -p "$PATHSCAN_ROOT"
request PUT /api/v1/library-settings/path-scan-live "$ADMIN" "{\"name\":\"Path Scan Live\",\"enabled\":true,\"roots\":[\"$PATHSCAN_ROOT\"]}"
expect_status 200 "pathscan library create"
expect_code 0 "pathscan library create"

request POST /api/v1/scan/paths "$READ" "{\"paths\":[\"$PATHSCAN_ROOT\"]}"
expect_status 403 "scan paths read forbidden"
expect_code 1103 "scan paths read forbidden"
request POST /api/v1/scan/paths "$ADMIN" '{"paths":[]}'
expect_status 400 "scan paths empty"
expect_code 1000 "scan paths empty"
request POST /api/v1/scan/paths "$ADMIN" '{"paths":["relative/movie"]}'
expect_status 400 "scan paths relative"
expect_code 1001 "scan paths relative"
request POST /api/v1/scan/paths "$ADMIN" "{\"library\":\"missing\",\"paths\":[\"$PATHSCAN_ROOT\"]}"
expect_status 404 "scan paths missing library"
expect_code 1700 "scan paths missing library"
request POST /api/v1/scan/paths "$ADMIN" "{\"paths\":[\"$TMP/outside\"]}"
expect_status 400 "scan paths outside root"
expect_code 1304 "scan paths outside root"
request POST /api/v1/scan/paths "$ADMIN" "{\"paths\":[\"$PATHSCAN_ROOT/NO-SUCH-DIR\"]}"
expect_status 400 "scan paths unknown missing dir"
expect_code 1304 "scan paths unknown missing dir"

mkdir -p "$PATHSCAN_ROOT/PATH-NEW"
printf 'path-scan-video' > "$PATHSCAN_ROOT/PATH-NEW/PATH-NEW.mkv"
cat > "$PATHSCAN_ROOT/PATH-NEW/PATH-NEW.nfo" <<'NFO'
<movie>
  <title>Path Scan Movie</title>
</movie>
NFO
request POST /api/v1/scan/paths "$WRITE_TOKEN" "{\"paths\":[\"$PATHSCAN_ROOT/PATH-NEW\"]}"
expect_status 200 "scan paths add"
expect_code 0 "scan paths add"
expect_contains '"library_id":"path-scan-live"' "scan paths resolved library"
expect_contains '"added":1' "scan paths added count"
expect_contains '"Path Scan Movie"' "scan paths returned item"
request GET '/api/v1/items?q=Path%20Scan%20Movie' "$READ"
expect_status 200 "scan paths item searchable"
expect_contains '"Path Scan Movie"' "scan paths item immediately indexed"

cat > "$PATHSCAN_ROOT/PATH-NEW/PATH-NEW.nfo" <<'NFO'
<movie>
  <title>Path Scan Revised</title>
</movie>
NFO
request POST /api/v1/scan/paths "$WRITE_TOKEN" "{\"library\":\"path-scan-live\",\"paths\":[\"$PATHSCAN_ROOT/PATH-NEW/PATH-NEW.nfo\"]}"
expect_status 200 "scan paths update sidecar"
expect_code 0 "scan paths update sidecar"
expect_contains '"updated":1' "scan paths updated count"
expect_contains '"Path Scan Revised"' "scan paths updated title"

rm -rf "$PATHSCAN_ROOT/PATH-NEW"
request POST /api/v1/scan/paths "$ADMIN" "{\"library_id\":\"path-scan-live\",\"paths\":[\"$PATHSCAN_ROOT/PATH-NEW\"]}"
expect_status 200 "scan paths delete sync"
expect_code 0 "scan paths delete sync"
expect_contains '"removed":1' "scan paths removed count"
request GET '/api/v1/items?q=Path%20Scan%20Revised' "$READ"
expect_status 200 "scan paths deleted check"
if printf '%s' "$BODY" | grep -q 'Path Scan Revised'; then
  fail "scan paths deleted item still indexed: $BODY"
fi

request DELETE /api/v1/library-settings/path-scan-live "$ADMIN" ""
expect_status 200 "pathscan library cleanup"

request DELETE "/api/v1/tokens/$WRITE_TOKEN_ID" "$ADMIN"
expect_status 200 "revoke write token"
expect_code 0 "revoke write token"
expect_contains '"revoked_at":' "revoke write token timestamp"
request GET /api/v1/items "$WRITE_TOKEN"
expect_status 401 "revoked write token"
expect_code 1101 "revoked write token"

# Deprecation headers & OpenAPI/api-docs metadata assertions.
for dep_case in \
  "/api/v1/items/$ITEM_ID/related|/api/v1/items/{id}/similar" \
  "/api/v1/playback/statistics|/api/v1/stats/watch" \
  "/api/v1/movies|/api/v1/items?type=Movie" \
  "/api/v1/overview|/api/v1/home" \
  "/api/v1/changes?since=1|/api/v1/changes?after_revision=0"; do
  dep_path=${dep_case%|*}
  dep_succ=${dep_case#*|}
  curl -sS -D "$TMP/dep.hdr" -o "$TMP/dep.body" -H "Authorization: Bearer $READ" "$BASE$dep_path"
  [ "$(header_value "$TMP/dep.hdr" deprecation)" = "true" ] || fail "deprecated header missing for $dep_path"
  dep_link=$(header_value "$TMP/dep.hdr" link)
  case "$dep_link" in
    *"<$dep_succ>; rel=\"successor-version\""*) ;;
    *) fail "successor link mismatch for $dep_path: $dep_link" ;;
  esac
done

curl -sS -D "$TMP/modern-changes.hdr" -o "$TMP/modern-changes.body" -H "Authorization: Bearer $READ" "$BASE/api/v1/changes?after_revision=0"
[ -z "$(header_value "$TMP/modern-changes.hdr" deprecation)" ] || fail "modern changes?after_revision=0 must not emit Deprecation header"

request GET /api/v1/openapi.json "$READ"
expect_status 200 "openapi deprecation check"
expect_contains '"deprecated":true' "openapi deprecated flag"
expect_contains '"x-vfast-successor":"/api/v1/stats/watch"' "openapi successor stats/watch"

request GET /api/v1/api-docs "$READ"
expect_status 200 "api-docs deprecation check"
expect_contains '"deprecated":true' "api-docs deprecated flag"
expect_contains '"successor":"/api/v1/items/{id}/similar"' "api-docs successor similar"

# Wave 1 性能特性断言：只读接口版本化 ETag 304、池化 gzip 压缩与 h2c
HOME_STATUS=$(curl -sS -D "$TMP/home-etag.hdr" -o "$TMP/home-etag.body" -w '%{http_code}' -H "Authorization: Bearer $READ" "$BASE/api/v1/home")
[ "$HOME_STATUS" = 200 ] || fail "home ETag initial HTTP $HOME_STATUS"
HOME_ETAG=$(header_value "$TMP/home-etag.hdr" ETag)
[ -n "$HOME_ETAG" ] || fail "home ETag missing"
HOME_304=$(curl -sS -o /dev/null -w '%{http_code}' -H "Authorization: Bearer $READ" -H "If-None-Match: $HOME_ETAG" "$BASE/api/v1/home")
[ "$HOME_304" = 304 ] || fail "home conditional ETag expected 304, got $HOME_304"

GZIP_STATUS=$(curl -sS -D "$TMP/gzip.hdr" -o "$TMP/gzip.body" -w '%{http_code}' -H "Authorization: Bearer $READ" -H 'Accept-Encoding: gzip' "$BASE/api/v1/openapi.json")
[ "$GZIP_STATUS" = 200 ] || fail "gzip openapi HTTP $GZIP_STATUS"
[ "$(header_value "$TMP/gzip.hdr" Content-Encoding)" = "gzip" ] || fail "openapi missing gzip Content-Encoding"
gzip -dc "$TMP/gzip.body" | grep -q '"openapi"' || fail "gzip openapi decompression failed"

if curl --help all 2>/dev/null | grep -q -- '--http2-prior-knowledge'; then
  H2C_STATUS=$(curl -sS --http2-prior-knowledge -o /dev/null -w '%{http_code}' "$BASE/health")
  [ "$H2C_STATUS" = 200 ] || fail "h2c health HTTP $H2C_STATUS"
fi

# Wave 3 真实 HTTP 接口验证：播放与封面预热、零模型以图搜片、SSE user_data.changed 与性能遥测
mkdir -p "$TMP/wave3-live/WV-001"
printf 'wave3-media-bytes' > "$TMP/wave3-live/WV-001/WV-001.mkv"
cp "$TMP/media/ABC-123/poster.png" "$TMP/wave3-live/WV-001/poster.png"
cat > "$TMP/wave3-live/WV-001/WV-001.nfo" <<'NFO'
<movie><title>Wave 3 实测影片</title><year>2026</year></movie>
NFO
request PUT /api/v1/library-settings/wave3-live "$ADMIN" \
  "{\"name\":\"Wave3 Live\",\"enabled\":true,\"roots\":[\"$TMP/wave3-live\"]}"
expect_status 200 "wave3 library create"
start_scan '{"library":"wave3-live"}'
wait_scan
request GET "/api/v1/items?library=wave3-live&limit=1" "$READ"
expect_status 200 "wave3 items"
WAVE3_ITEM_ID=$(printf '%s' "$BODY" | grep -o '"id":"[0-9a-f]\{32\}"' | head -1 | cut -d '"' -f4)
[ -n "$WAVE3_ITEM_ID" ] || fail "wave3 item id missing: $BODY"

request POST "/api/v1/items/$WAVE3_ITEM_ID/prewarm" "$READ" ""
expect_status 200 "prewarm item"
expect_code 0 "prewarm item"
expect_contains '"thumbnail_warmed":true' "prewarm response field"
request POST /api/v1/items/missing-item/prewarm "$READ" ""
expect_status 404 "prewarm missing item"
expect_code 1600 "prewarm missing item"

request GET "/api/v1/items/$WAVE3_ITEM_ID/keyframes" "$READ"
expect_status 200 "item keyframes"
expect_code 0 "item keyframes"
expect_contains '"keyframes_ms":' "item keyframes array"
request GET /api/v1/items/missing-item/keyframes "$READ"
expect_status 404 "item keyframes missing"
expect_code 1600 "item keyframes missing"

BY_IMG_FILE="$TMP/wave3-live/WV-001/poster.png"
BY_IMG_CT="image/png"
if [ -s "$TMP/thumb.jpg" ]; then
  BY_IMG_FILE="$TMP/thumb.jpg"
  BY_IMG_CT="image/jpeg"
fi
SEARCH_IMG_STATUS=$(curl -sS -o "$TMP/by-img.json" -w '%{http_code}' \
  -H "Authorization: Bearer $READ" -H "Content-Type: $BY_IMG_CT" \
  --data-binary @"$BY_IMG_FILE" "$BASE/api/v1/search/by-image?limit=5")
[ "$SEARCH_IMG_STATUS" = 200 ] || fail "search/by-image raw image HTTP $SEARCH_IMG_STATUS"
grep -q '"analyzed_candidates":' "$TMP/by-img.json" || fail "search/by-image missing analyzed_candidates: $(cat "$TMP/by-img.json")"
request POST /api/v1/search/by-image "$READ" '{"image":"aGVsbG8="}'
expect_status 400 "search/by-image invalid image"
expect_code 1001 "search/by-image invalid image"

curl -sS -N --max-time 3 -H "Authorization: Bearer $READ" "$BASE/api/v1/events" > "$TMP/sse-ud.log" 2>/dev/null &
SSE_PID=$!
sleep 0.3
request PUT "/api/v1/items/$WAVE3_ITEM_ID/user-data" "$ADMIN" '{"is_favorite":true}'
expect_status 200 "user-data update for SSE"
wait "$SSE_PID" || true
grep -q 'event: user_data.changed' "$TMP/sse-ud.log" || fail "SSE missing user_data.changed: $(cat "$TMP/sse-ud.log")"

request DELETE /api/v1/library-settings/wave3-live "$ADMIN" ""
expect_status 200 "wave3 library cleanup"

request GET /api/v1/metrics "$READ"
expect_status 200 "metrics endpoint"
expect_code 0 "metrics endpoint"
expect_contains '"total_requests":' "metrics total_requests"
expect_contains '"p95":' "metrics p95"
expect_contains '"thumbnails":' "metrics thumbnails stats"

echo "API tests passed (port $PORT, admin page/settings/library-settings/backfill/tokens, write token auth, scans, SSE, ETag, cursor, gzip, h2c)"
