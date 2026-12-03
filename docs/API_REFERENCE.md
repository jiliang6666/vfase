# vfast HTTP 接口参考

本文描述当前路由实现；规划中的错误码和未来接口见 [API 契约](API.md)，测试覆盖见 [接口测试矩阵](API_TEST_MATRIX.md)。默认监听地址为 `http://127.0.0.1:8090`。

## 认证与响应

`/health` 和管理页面 `/admin`、`/admin/` 无需认证。其余接口使用 `Authorization: Bearer <token>`。只读接口也接受查询参数 `api_key`。

凭据来源有两种：`config.json` 中的引导令牌，以及管理页面通过 `/api/v1/tokens` 签发的随机令牌。随机令牌以 `vfast_` 开头，服务端只保存 SHA-256 哈希；明文只在创建响应中返回一次。吊销后立即失效，重启后仍保持吊销状态。

权限按 `read`、`write`、`admin` 递增。`read` 可查询，`write` 还可读写运行期与媒体库设置、启动扫描及分析补跑，`admin` 另外可管理访问令牌。运行期设置、媒体库设置、分析补跑和令牌管理只接受 Bearer 凭据。扫描对 `write` 同样要求 Bearer，已有的 `admin` 查询参数方式继续兼容。权限不足返回 403 / `1103`。

除图片、事件流和管理页面外，响应为 JSON：

```json
{"code":0,"data":{},"message":"ok"}
```

成功时 `code=0`；失败时使用非零业务码，HTTP 状态码反映错误类别，`message` 供人阅读。服务会返回 `X-Request-ID`，请求中提供同名头时会原样回显。

| HTTP | code | 含义 |
|---|---:|---|
| 400 | 1001 | 参数格式非法 |
| 400 | 1002 | 参数超出范围 |
| 400 | 1003 | 请求体不是合法 JSON |
| 400 | 1006 | 游标无效 |
| 401 | 1100 / 1101 | 未提供凭据 / 凭据无效 |
| 403 | 1103 | 权限不足 |
| 404 | 1200 / 1300 / 1700 | 资源 / 扫描任务 / 媒体库不存在 |
| 405 | 1008 | 已知路径的方法不允许 |
| 409 | 1202 / 1301 | 配置写入冲突 / 扫描正在进行 |
| 413 / 415 | 1005 / 1004 | 请求体过大 / Content-Type 不支持 |
| 500 | 1900 | 内部错误 |
| 501 | 1904 | 功能尚未实现 |

## 接口一览

| 方法与路径 | 权限 | 说明 |
|---|---|---|
| `GET /health` | 无 | 健康检查 |
| `GET /admin`、`GET /admin/` | 无 | 管理页面；页面调用 API 时仍需凭据 |
| `GET /api/v1/status` | read | 服务和索引状态 |
| `GET /api/v1/events` | read | SSE 事件流 |
| `GET /api/v1/libraries` | read | 媒体库列表 |
| `GET /api/v1/libraries/{id}/stats` | read | 单库条目统计 |
| `GET /api/v1/library-settings` | write 或 admin Bearer | 媒体库配置快照 |
| `PUT /api/v1/library-settings/{id}` | write 或 admin Bearer | 创建或更新单个媒体库 |
| `DELETE /api/v1/library-settings/{id}` | write 或 admin Bearer | 删除媒体库及其派生索引 |
| `POST /api/v1/scan` | write 或 admin | 启动异步扫描 |
| `GET /api/v1/scan/{taskId}` | read | 扫描任务状态 |
| `GET /api/v1/items` | read | 条目筛选、排序和游标分页 |
| `GET /api/v1/items/{id}` | read | 条目详情 |
| `GET /api/v1/items/{id}/related` | read | 条目关联人物和相似内容 |
| `GET /api/v1/items/{id}/similar` | read | 带分数与原因的相似条目 |
| `GET /api/v1/items/{id}/images/{type}` | read | 条目图片 |
| `GET /api/v1/analysis/status` | read | 特征分析与队列统计 |
| `POST /api/v1/analysis/backfill` | write 或 admin Bearer | 为缺失或过期特征持久化入队 |
| `GET /api/v1/settings` | write 或 admin Bearer | 运行期设置、调度和状态 |
| `PUT /api/v1/settings` | write 或 admin Bearer | 保存运行期设置并应用 |
| `GET /api/v1/tokens` | admin Bearer | 列出发行令牌及吊销状态 |
| `POST /api/v1/tokens` | admin Bearer | 生成随机只读、读写或管理员令牌 |
| `DELETE /api/v1/tokens/{id}` | admin Bearer | 吊销令牌；重复调用幂等 |
| `GET /api/v1/people` | read | 人物查询 |
| `GET /api/v1/people/{id}` | read | 人物详情 |
| `GET /api/v1/people/{id}/items` | read | 人物作品 |
| `GET /api/v1/people/{id}/related` | read | 人物合作关系 |
| `GET /api/v1/people/{id}/images/{type}` | read | 人物图片 |
| `GET /api/v1/genres`、`/tags`、`/studios`、`/years` | read | 聚合值及计数；后面三个路径也以 `/api/v1` 开头 |
| `GET /api/v1/changes` | read | 条目增量 |
| `GET /api/v1/incomplete` | read | 元数据不完整的条目 |
| `GET /api/v1/openapi.json` | read | 尚未实现，返回 501 / 1904 |

## 内嵌管理页

`GET /admin` 与 `GET /admin/` 返回编译期嵌入的静态 HTML 壳，无需认证。输入读写或管理员令牌后，页面通过 `Authorization: Bearer` 请求设置、扫描和补跑接口。只有管理员可在页面中管理令牌。

响应类型为 `text/html; charset=utf-8`，并带有 `Cache-Control: no-store`、`X-Content-Type-Options: nosniff`、`X-Frame-Options: DENY`、`Referrer-Policy: no-referrer` 和仅允许同源资源的 CSP。

## 服务、库与扫描

`GET /health` 的 `data` 包含 `status`、`items`、`people`、`analyzed`、`last_scan_at`。`GET /api/v1/status` 还返回 `version`、`uptime_seconds`、`libraries`、`types` 和 `index_version`。时间戳使用 Unix 秒。

`GET /api/v1/libraries` 返回 `data.items`，每项含 `id`、`name`、`enabled`、`roots`、`items`。单库统计返回 `library_id`、`items`、`movies`、`series`、`episodes`。

### 媒体库配置

`GET /api/v1/library-settings`、`PUT /api/v1/library-settings/{id}` 和 `DELETE /api/v1/library-settings/{id}` 接受读写或管理员 Bearer，用于读取、修改和删除媒体库配置。成功响应的 `data.libraries` 是完整媒体库数组，每项包含：

- `id`：媒体库 ID，只能包含字母、数字、下划线和连字符。
- `name`：非空名称。
- `enabled`：布尔值；为 `false` 时不参与全库扫描，但配置和已有索引仍保留。
- `roots`：服务端绝对路径数组。通过 `PUT` 保存时至少填写一个目录。

`PUT` 请求体包含 `name`、`enabled`、`roots` 三个字段，路径中的 ID 是目标库 ID：

```bash
curl -X PUT 'http://127.0.0.1:8090/api/v1/library-settings/japan' \
  -H 'Authorization: Bearer <admin-token>' \
  -H 'Content-Type: application/json' \
  -d '{"name":"日本影片","enabled":true,"roots":["/srv/media/japan"]}'
```

保存成功返回与 `GET` 相同的 `data.libraries`。以下响应省略其他媒体库：

```json
{
  "code": 0,
  "data": {
    "libraries": [
      {
        "id": "japan",
        "name": "日本影片",
        "enabled": true,
        "roots": ["/srv/media/japan"]
      }
    ]
  },
  "message": "ok"
}
```

删除媒体库使用 `DELETE`：

```bash
curl -X DELETE 'http://127.0.0.1:8090/api/v1/library-settings/japan' \
  -H 'Authorization: Bearer <admin-token>'
```

删除成功返回剩余的 `data.libraries` 和 `data.deleted_items` 条目数。该操作会移除媒体库配置、`catalog.db` 中的条目与关联索引、扫描历史及对应视频特征；**不会删除磁盘上的媒体、NFO 或图片文件**。删除 `config.json` 中定义的库时，会在 `libraries.json` 写入删除标记，重启后仍保持删除状态。

校验规则：

- ID、名称、根目录或全局目录关系非法时返回 400 / `1001`；JSON 非法时返回 400 / `1003`。
- 全体媒体库的根目录必须互不重复且不能相互嵌套；该校验与 `config.json` 启动校验一致。
- 保存后立即更新运行期配置与 `GET /api/v1/libraries`。完成扫描后，条目查询会反映目录变更。
- 配置原子写入 `data_dir/libraries.json`。`config.json` 只作为基础配置：`libraries.json` 中相同 ID 覆盖基础项，新 ID 追加；删除项以 `deleted: true` 记录并在合并时移除。
- 正在扫描时写入或删除返回 409 / `1202`，且不会修改 `libraries.json`。
- 如果启动时无法读取有效的 `libraries.json`，管理接口返回 500 / `1900`，扫描也会暂停。修正配置文件后重启服务。
- 删除不存在的媒体库返回 404 / `1700`。仅停用媒体库时已有索引仍保留，且其根目录仍参与全局唯一性校验。
- 从 `roots` 移除某个根目录后再扫描该库，只为剩余根目录建立可见索引；被移除根目录下的媒体文件本身不会被删除。

`POST /api/v1/scan` 接受空请求体或 JSON。省略库标识时扫描全部启用库；`library_id` 是 `library` 的兼容别名，两者同时提供时优先 `library`。非空请求体要求 `Content-Type: application/json`，上限 1 MiB。

```bash
curl -X POST 'http://127.0.0.1:8090/api/v1/scan' \
  -H 'Authorization: Bearer <admin-token>' \
  -H 'Content-Type: application/json' \
  -d '{"library":"japan"}'
```

成功返回 HTTP 200 和任务对象，包含 `id`、`status`、`phase`、`processed`、`total`、`started_at`；结束后还可能包含 `finished_at`、`stats`、`warnings` 或 `error`。用 `GET /api/v1/scan/{taskId}` 查询。任务存在于当前进程内，重启后不保留。

## 条目与人物

`GET /api/v1/items` 支持以下查询参数：

| 参数 | 说明 |
|---|---|
| `library`、`year`、`genre`、`tag`、`studio` | 逗号分隔的多值；同一维度内取并集，不同维度间取交集 |
| `type` | `Movie`、`Series`、`Episode`，不区分大小写 |
| `person`、`person_id` | 人物 ID；同时提供时优先 `person` |
| `q` | 匹配名称、原名或演员名的关键词 |
| `sort` / `order` | `name`、`added`、`year` / `asc`、`desc`；默认 `name` / `asc` |
| `limit` | 默认 50，上限 500；超出上限会截断 |
| `cursor` | 上一页的 `next_cursor`；应进行 URL 编码并原样传回 |
| `with_total` | 为 `true` 时计算总数；当前实现使用 `omitempty`，总数为零时可能省略 `total` |

列表 `data` 包含 `items`，有下一页时包含 `next_cursor`。条目增加 `metadata_status`（`complete` 或 `incomplete`），缺少字段时附带 `missing_fields`。详情返回同一条目视图。

`GET /api/v1/items/{id}/related?limit=20` 返回 `item`、`cast`、`similar_items`、`similar_people`。`GET /api/v1/items/{id}/similar?limit=20` 返回 `item` 和 `items`；每个候选包含 `item`、`score`、`visual_score`、`rhythm_score`、`audio_score`、`tag_score`、`genre_score`、`cast_score`，以及可选的 `duplicate`、`phash_distance`、`reasons`。相似查询默认 20，最大 200；无可用特征时使用元数据回退。

`GET /api/v1/people` 接受 `q`、`library`、`limit`、`cursor`，返回人物列表、可选游标和非零总数。`GET /api/v1/people/{id}/items` 返回 `person` 和 `items`，默认最多 200 条；`GET /api/v1/people/{id}/related` 返回 `person`、`items`、`co_actors`、`similar_people`，`limit` 默认 20。

`GET /api/v1/changes?since=<unix>` 返回 `updated_at` 严格大于 `since` 的条目，按更新时间升序；省略 `since` 时为 0。`GET /api/v1/incomplete?limit=50` 返回缺失字段最多的条目。四个聚合接口返回 `data.items`，每项为 `{"value":"...","count":1}`，按计数降序排列。

## 图片与事件

条目图片接口的 `type` 对应图片类型，不区分大小写；可选非负整数 `index` 指定同类型图片序号。人物图片当前只保存一张主图，路由中的 `type` 不用于筛选。找不到资源或文件时返回 404 / 1200。

图片成功响应为二进制内容，提供 `ETag`、缓存头和 Range 支持；`If-None-Match` 命中返回 304。错误响应仍是 JSON。

`GET /api/v1/events` 使用 `text/event-stream`。事件包含 `id`、`event`、JSON `data`；服务保留最近 1000 条，可用 `Last-Event-ID` 请求重放，并约每 15 秒发送心跳。当前事件包括 `scan.progress`、`scan.finished`、`scan.failed`、`analysis.finished`、`analysis.failed`。

## 分析与运行期设置

`GET /api/v1/analysis/status` 返回 `enabled` 和 `feature_version`；启用时还包含 `queued`、`pending`、`total`、`ok`、`failed`、`last_analyzed_at`。

`POST /api/v1/analysis/backfill` 为缺失、指纹变化或特征版本过期的条目持久化分析任务，返回 `data.queued`，其值是本次成功写入持久化任务表的条目数，不是瞬时内存队列长度。空库返回 `0`；入队后由后台 worker 异步处理，HTTP 成功不表示 ffmpeg 提取已完成。该端点接受读写或管理员 Bearer。

## 访问令牌

三个令牌端点都只接受管理员 Bearer，不接受 `?api_key=`。签发和列表数据保存在 `data_dir/users.db`，不会随 `catalog.db` 重建丢失。`config.json` 中的预设令牌是引导凭据，不进入该列表，也不能通过该接口吊销。

`POST /api/v1/tokens` 接收：

```json
{"name":"NAS 播放器","role":"read"}
```

`name` 为 1–64 个字符，`role` 为 `read`、`write` 或 `admin`。成功响应的 `data` 为：

```json
{
  "item": {
    "id": "32 位十六进制 ID",
    "name": "NAS 播放器",
    "role": "read",
    "token_prefix": "vfast_xxxxxxx",
    "created_at": 1760000000
  },
  "token": "vfast_...完整明文..."
}
```

`token` 只在此响应中出现一次，后续列表不会返回明文或哈希。`GET /api/v1/tokens` 返回 `data.items`，每项包含 `id`、`name`、`role`、`token_prefix`、`created_at`，吊销后还包含 `revoked_at`（Unix 秒）。记录按创建时间倒序排列。

`DELETE /api/v1/tokens/{id}` 成功返回 `data.item` 和更新后的 `revoked_at`。重复吊销同一 ID 仍返回成功；未知 ID 返回 404 / `1200`。撤销当前请求所用令牌后，该令牌的后续请求立即返回 401 / `1101`。

### 读取设置

`GET /api/v1/settings` 接受读写或管理员 Bearer。成功响应的 `data` 包含 `can_manage_tokens`，管理员连接时为 `true`，读写连接时为 `false`。其余字段如下：

- `settings`：可写设置的完整快照。
- `runtime`：当前索引与分析库状态，包括 `analysis_available`、`items`、`analyzed`、`feature_total`、`feature_ok`、`feature_failed`、`pending`。
- `schedules`：`scan` 和 `analysis` 的调度运行状态；状态项包含下次运行 `next_run_at`/`next_run_local`、上次运行 `last_run_at`/`last_run_local`、`last_result` 和 `running`。时间戳为 Unix 秒；任务未启用时 `running=false`，下次运行字段省略。
- `default_similarity`：服务内置的默认相似度权重，不受当前保存权重影响。
- `timezone`：服务计算每日计划所使用的本地时区可读值，包含时区名称和 UTC 偏移，例如 `UTC (UTC+00:00)`。

```json
{
  "code": 0,
  "data": {
    "settings": {
      "analysis": {
        "auto_new": true,
        "backfill_on_start": false,
        "workers": 1,
        "frames": 8,
        "width": 96,
        "height": 96,
        "timeout_seconds": 120
      },
      "similarity": {
        "visual": 0.5,
        "rhythm": 0.1,
        "audio": 0.1,
        "tag": 0.15,
        "genre": 0.1,
        "cast": 0.05,
        "series_studio": 0.05,
        "quality": 0.05
      },
      "schedules": {
        "scan": {
          "enabled": true,
          "mode": "daily",
          "interval_minutes": 1440,
          "daily_time": "03:00"
        },
        "analysis": {
          "enabled": false,
          "mode": "daily",
          "interval_minutes": 1440,
          "daily_time": "04:00"
        }
      }
    },
    "schedules": {
      "scan": {
        "next_run_at": 1790986800,
        "last_run_at": 1790900400,
        "last_result": "扫描已启动",
        "running": false
      }
    },
    "runtime": {
      "analysis_available": true,
      "items": 2,
      "analyzed": 0,
      "feature_total": 0,
      "feature_ok": 0,
      "feature_failed": 0,
      "pending": 0
    },
    "default_similarity": {
      "visual": 0.5,
      "rhythm": 0.1,
      "audio": 0.1,
      "tag": 0.15,
      "genre": 0.1,
      "cast": 0.05,
      "series_studio": 0.05,
      "quality": 0.05
    },
    "timezone": "UTC (UTC+00:00)"
  },
  "message": "ok"
}
```

### 保存设置

`PUT /api/v1/settings` 接受读写或管理员 Bearer，请求体是完整 `settings` 对象。推荐先 GET，修改所需字段后原样提交整个对象：

```bash
curl -X PUT 'http://127.0.0.1:8090/api/v1/settings' \
  -H 'Authorization: Bearer <admin-token>' \
  -H 'Content-Type: application/json' \
  --data-binary @settings.json
```

- `analysis.auto_new` 控制扫描发现新增或变化条目后是否自动入队分析；`analysis.backfill_on_start` 控制启动时是否补跑。
- `analysis.workers` 为 1–16，`frames` 为 2–64，`width`/`height` 为 32–512，`timeout_seconds` 为 1–3600。
- `similarity` 包含 `visual`、`rhythm`、`audio`、`tag`、`genre`、`cast`、`series_studio`、`quality` 八个 0–1 权重，且至少一项大于 0；相似查询使用时会归一化到总和 1。
- `schedules.scan` 和 `schedules.analysis` 均包含 `enabled`、`mode`、`interval_minutes`、`daily_time`。`mode` 只能是 `interval` 或 `daily`；`interval_minutes` 为 5–10080；`daily_time` 为 `HH:MM`。
- JSON 非法、含未知字段或有多余内容返回 400 / `1003`；模式、时间格式或数值范围非法返回 400 / `1001`。校验失败不会写入设置文件。

保存成功后，服务原子写入 `data_dir/settings.json`（权限 0600），返回与 GET 相同的 `data` 结构。运行语义：

- `workers` 数量在服务重启后完全生效；运行中保存不会改变已经启动的 worker 数量。
- `frames`、`width`、`height`、`timeout_seconds` 等采样参数只影响保存后新开始的分析任务，不会追溯重算已有特征；ffmpeg/ffprobe 路径仍由启动配置管理，不属于运行期设置。
- 变更某项定时配置后重新计算该任务的下次运行时间。`interval` 从启用或变更时刻起计，`daily` 使用服务时区解释 `daily_time`。
- 服务停机期间错过的时间点不会补触发。最近触发状态存于内存，服务重启时清空。

## Jellyfin 兼容接口

兼容接口挂在根路径，不使用原生 `{code,data,message}` 信封，直接返回 Jellyfin DTO。
认证接受 `X-Emby-Token`、`Authorization: Bearer` 与 `?api_key=`；用户登录后的 Token
与原生访问令牌都可使用。`GET /System/Info` 固定返回 `10.11.0`，从而让 AV Scrape
选择 10.9+ 路径；10.8 旧路径仍全部实现。

### 系统、用户与媒体库

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/System/Info` | 服务器名称、版本、库与条目数量 |
| GET | `/System/Configuration` | 10.8 续播阈值：5% / 90% / 300 秒 |
| GET | `/Users` | 启用的兼容用户列表 |
| GET | `/Users/Me` | 用户 Token 对应的用户 |
| POST | `/Users/AuthenticateByName` | 本地兼容账号登录，返回用户 Token |
| GET | `/UserViews` | 用户可见媒体库 |
| GET | `/Users/{userId}/Views` | 10.8 媒体库视图 |
| GET | `/Library/MediaFolders` | 无用户媒体库视图 |
| GET | `/ScheduledTasks` | 稳定的 `RefreshLibrary` 任务 |
| GET | `/ScheduledTasks/{id}` | 扫描状态与最近结果 |
| POST | `/ScheduledTasks/Running/{id}` | 启动扫描，成功返回 204 |

### 条目、人物、图片与用户数据

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/Items` | 搜索、筛选、排序、offset 分页、按 ID 取详情 |
| GET | `/Items/Filters` | Genres、Tags、Years |
| GET | `/Items/{id}` | 条目详情 |
| GET | `/Users/{userId}/Items/{id}` | 10.8 用户条目详情 |
| GET | `/Items/{id}/Similar` | 相似条目 |
| GET | `/Items/{id}/Ancestors` | 虚拟媒体库祖先 |
| GET | `/Items/{id}/Images/{type}` | 条目图片 |
| GET | `/Items/{id}/Images/{type}/{index}` | 带序号图片，如 `Backdrop/0` |
| POST | `/Items/{id}/Images/{type}/{index}` | Base64 图片上传，成功 204 |
| POST | `/Items/{id}` | 完整 Item DTO 元数据写回，成功 204 |
| DELETE | `/Items/{id}` | 删除媒体文件、派生条目与特征，成功 204 |
| GET | `/Persons` | 人物目录 |
| GET | `/Persons/{name}` | 人物详情 |
| GET | `/Persons/{name}/Images/{type}` | 人物图片 |
| GET | `/Studios` | 工作室目录，ID 为稳定 32 位十六进制 |
| GET | `/UserItems/{id}/UserData` | 读取用户数据 |
| POST | `/UserItems/{id}/UserData` | 保存进度、已看、收藏、次数 |
| POST/DELETE | `/UserFavoriteItems/{id}` | 现代收藏路径 |
| POST/DELETE | `/Users/{userId}/FavoriteItems/{id}` | 10.8 收藏路径 |
| POST/DELETE | `/UserPlayedItems/{id}` | 现代已看路径 |
| POST/DELETE | `/Users/{userId}/PlayedItems/{id}` | 10.8 已看路径 |

`Items` 支持 AV Scrape 发送的参数：`Recursive`、`IncludeItemTypes`、`StartIndex`、
`Limit`、`SortBy`、`SortOrder`、`SearchTerm`、`ParentId`、`Genres`、`Tags`、
`StudioIds`、`Years`、`MinCommunityRating`、`IsPlayed`、`IsFavorite`、`HasOverview`、
`HasSubtitles`、`Ids`、`PersonIds`、`PersonTypes` 与 `Person`。
公共媒体库 ID 与工作室 ID 由 SHA-1 派生的 32 位十六进制表示，原生 ID 仍保留在
`/api/v1/*`。

### 播放

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | `/Items/{id}/PlaybackInfo` | 返回 MediaSources、MediaStreams 与非空 PlaySessionId |
| GET/HEAD | `/Videos/{id}/stream` | 直放媒体文件，支持 Range 与 206 |
| POST | `/Sessions/Playing` | 开始播放；同一 PlaylistItemId 只增加一次播放次数 |
| POST | `/Sessions/Playing/Progress` | 保存播放位置 |
| POST | `/Sessions/Playing/Stopped` | 结束会话并保存最终位置 |
| POST | `/Sessions/Playing/Ping` | 会话保活 |
| GET | `/Sessions` | 活动会话，按 deviceId 过滤 |
| DELETE | `/Videos/ActiveEncodings` | 直放模式无转码进程，返回 204 |

当前兼容层提供直放与完整用户数据/会话语义；HLS 与硬件转码尚未实现，
`PlaybackInfo` 不会伪造 `TranscodingUrl`。

### 自助文档

`GET /api/v1/api-docs` 返回与 `/admin` 页面「接口文档」相同的路由清单；
`GET /api/v1/openapi.json` 返回 OpenAPI 3.1 文档。两者由同一份 `apiDocumentation()`
清单生成，避免页面、OpenAPI 与实际路由漂移。
