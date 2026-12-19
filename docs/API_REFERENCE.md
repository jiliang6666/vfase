# vfast HTTP 接口参考

本文描述当前路由实现；规划中的错误码和未来接口见 [API 契约](API.md)，测试覆盖见 [接口测试矩阵](API_TEST_MATRIX.md)。默认监听地址为 `http://127.0.0.1:8090`。

## 认证与响应

`/health` 和管理页面 `/admin`、`/admin/` 及各管理子页面无需认证。其余接口使用 `Authorization: Bearer <token>`。只读接口也接受查询参数 `api_key`。

凭据来源有两种：`config.json` 中的引导令牌，以及管理页面通过 `/api/v1/tokens` 签发的随机令牌。随机令牌以 `vfast_` 开头，服务端保存认证用 SHA-256 哈希，并用 `data_dir/.token-key` 加密保存可复制的完整明文。列表只返回掩码；有效令牌可通过管理员专用接口再次复制。吊销后立即失效，重启后仍保持吊销状态。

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
| `GET /api/v1/metrics` | read | 运行指标与 P50/P95/P99 延迟遥测 |
| `GET /api/v1/events` | read | SSE 事件流 |
| `GET /api/v1/libraries` | read | 媒体库列表 |
| `GET /api/v1/libraries/{id}/stats` | read | 单库条目统计 |
| `GET /api/v1/library-settings` | write 或 admin Bearer | 媒体库配置快照 |
| `PUT /api/v1/library-settings/{id}` | write 或 admin Bearer | 创建或更新单个媒体库 |
| `DELETE /api/v1/library-settings/{id}` | write 或 admin Bearer | 删除媒体库及其派生索引 |
| `POST /api/v1/scan` | write 或 admin | 启动异步扫描 |
| `POST /api/v1/scan/paths` | write 或 admin | 同步增量扫描指定目录或文件 |
| `GET /api/v1/scan/{taskId}` | read | 扫描任务状态 |
| `POST /api/v1/plans` | admin Bearer | 预览文件维护并保存计划 |
| `GET /api/v1/plans/{id}` | admin Bearer | 计划、冲突与步骤状态 |
| `POST /api/v1/plans/{id}/apply` | admin Bearer | 确认执行，重试返回已有结果 |
| `GET /api/v1/operations` | admin Bearer | 操作审计，可按 `plan_id` 筛选 |
| `GET /api/v1/items` | read | 条目筛选、排序及游标或偏移量分页 |
| `GET /api/v1/items/{id}` | read | 条目详情 |
| `DELETE /api/v1/items/{id}` | write Bearer | 删除影片或单集及其媒体文件 |
| `GET /api/v1/items/{id}/related` | read | **已过时**（请改用 `/items/{id}/similar`、`/items/{id}/recommendations`、`/people/{id}/related`）：条目关联人物和相似内容 |
| `GET /api/v1/items/{id}/similar` | read | 带分数与原因的相似条目 |
| `GET /api/v1/items/{id}/images/{type}` | read | 条目图片；支持 `maxWidth`/`maxHeight` 降采样 |
| `PUT /api/v1/items/{id}/metadata` | write Bearer | 原生条目元数据写回 sidecar 与 catalog |
| `POST /api/v1/items/{id}/images/{type}` | write Bearer | 原生图片上传 |
| `DELETE /api/v1/items/{id}/images/{type}` | write Bearer | 原生图片删除 |
| `GET /api/v1/items/resume` | read | 用户续播列表 |
| `GET /api/v1/items/{id}/user-data` | read | 读取指定用户的观看数据 |
| `PUT /api/v1/items/{id}/user-data` | write Bearer | 原生观看数据写入 |
| `POST /api/v1/items/lookup` | read | 按路径、provider IDs 或编码批量定位 |
| `POST /api/v1/playback/report` | write Bearer | 统一 start/progress/ping/stop 播放上报 |
| `GET /api/v1/playback/cache` | read | 查看转码和缩略图占用 |
| `DELETE /api/v1/playback/cache` | write Bearer | 清理闲置转码文件和缩略图 |
| `GET /api/v1/playback/statistics` | read | **已过时**（请改用 `/api/v1/stats/watch`）：播放区间按影片与演员汇总的观看时长 |
| `GET /api/v1/playback/intervals` | read | 播放区间明细，可按用户和条目过滤 |
| `GET /api/v1/movies/stale` | read | 久未观看且与最爱画像匹配度较低的影片 |
| `GET /api/v1/people/stale` | read | 久未观看且与最爱画像匹配度较低的演员 |
| `GET /api/v1/stats/watch` | read | 观影轨迹统计（月度/24小时分布、演员榜与发行商榜） |
| `GET /api/v1/home` | read | 跨库首页聚合（最近新增未看、最近播放、续播与统计） |
| `GET /api/v1/discovery` | read | 跨库去重四行发现推荐（daily/diverse/rewatch/gems） |
| `GET /api/v1/search` | read | 跨库全局搜索（按匹配度排序的影片与人物及库内片数） |
| `POST /api/v1/search/by-image` | read | 零模型以图搜片（视觉向量 + pHash） |
| `POST /api/v1/items/{id}/prewarm` | read | 播放偏移、virtual faststart 与封面缩略图预热 |
| `GET /api/v1/items/{id}/keyframes` | read | 获取 MP4 关键帧时间戳表（毫秒） |
| `POST /api/v1/audit/metadata` | read | 元数据完整度与标签清洗规则单次服务端体检 |
| `POST /api/v1/items/tags/normalize` | write Bearer | 按别名与屏蔽词规则批量预览或原子写回标签 |
| `POST /api/v1/items/batch-delete` | write Bearer | 批量删除影片/分集及媒体文件并返回逐项明细 |
| `GET/POST /api/v1/smart-playlists` | read / write Bearer | 跨端共享的智能片单列表与创建 |
| `GET/PUT/DELETE /api/v1/smart-playlists/{id}` | read / write Bearer | 智能片单详情、更新与删除 |
| `GET /api/v1/smart-playlists/{id}/items` | read | 智能片单服务端实时求值与分页（含收藏演员与三围/罩杯） |
| `GET /api/v1/analysis/status` | read | 特征分析与队列统计 |
| `POST /api/v1/analysis/backfill` | write 或 admin Bearer | 为缺失或过期特征持久化入队 |
| `GET /api/v1/settings` | write 或 admin Bearer | 运行期设置、调度和状态 |
| `PUT /api/v1/settings` | write 或 admin Bearer | 保存运行期设置并应用 |
| `GET /api/v1/tokens` | admin Bearer | 列出发行令牌及吊销状态 |
| `POST /api/v1/tokens` | admin Bearer | 生成随机只读、读写或管理员令牌 |
| `DELETE /api/v1/tokens/{id}` | admin Bearer | 吊销令牌；重复调用幂等 |
| `GET /api/v1/people` | read | 人物查询 |
| `GET /api/v1/people/rankings` | read | 演员热度排名与标准统计（支持权重与分页） |
| `GET /api/v1/people/{id}` | read | 人物详情 |
| `GET /api/v1/people/{id}/user-data` | read | 读取指定用户的人物收藏状态 |
| `PUT /api/v1/people/{id}/user-data` | write Bearer | 更新指定用户的人物收藏状态 |
| `PUT /api/v1/people/{id}/metadata` | write Bearer | 部分更新人物简介、生日、标签和外部编号 |
| `GET /api/v1/people/{id}/items` | read | 人物作品 |
| `GET /api/v1/people/{id}/related` | read | 人物合作关系 |
| `GET /api/v1/people/{id}/images/{type}` | read | 人物图片（支持 `maxWidth`/`maxHeight` 降采样） |
| `GET /api/v1/genres`、`/tags`、`/studios`、`/years` | read | 聚合值及计数；后面三个路径也以 `/api/v1` 开头 |
| `GET /api/v1/changes` | read | 条目增量（请使用 `after_revision`；旧参数 `since` 已过时） |
| `GET /api/v1/incomplete` | read | 元数据不完整的条目 |
| `GET /api/v1/api-docs` | read | 原生与 Jellyfin 接口的请求和响应详情 |
| `GET /api/v1/openapi.json` | read | OpenAPI 3.1 路由文档 |

## 内嵌管理页

`GET /admin`、`GET /admin/` 及 `/admin/{overview|libraries|movies|analysis|strategy|schedules|tokens|history|api-docs}` 返回同一个编译期嵌入的静态 HTML 壳，由前端按 URL 渲染对应页面。连接表单位于概览页。管理员令牌保存在浏览器本地存储，读写令牌仅保留在当前标签页的会话中。其他管理页从对应存储自动连接。只有管理员可在页面中管理令牌，所有页面动作仍通过 `Authorization: Bearer` 访问 API。

响应类型为 `text/html; charset=utf-8`，并带有 `Cache-Control: no-store`、`X-Content-Type-Options: nosniff`、`X-Frame-Options: DENY`、`Referrer-Policy: no-referrer` 和仅允许同源资源的 CSP。

在 `/admin/api-docs` 展开任一接口可查看 HTTP 方法、请求媒体类型与权限、请求头、路径参数、查询参数、请求体字段、状态码和返回结果。支持搜索参数名称、查看示例与复制 curl。`GET /api/v1/api-docs` 提供同一份结构化文档，路由详情字段包括 `request_content_type`、`request_headers`、`parameters`、`request_example` 和 `responses`。

展开接口后选择「测试接口」，可修改预填参数并沿用当前连接令牌发起同源请求。分页条数默认填 10，JSON 请求体取自文档示例，条目 ID 等依赖实际数据的路径参数需填写。HTTP 错误会显示服务的实际状态码，超时和连接失败有独立状态。耗时包含浏览器发起请求到收到响应头和读取预览的用时。文本预览最多读取 16 KiB，流式和二进制响应只测响应头。最近 50 次测量保存在当前浏览器，记录内容包含接口模板、状态和耗时。

## 管理台统计与影片记录

> 以下 `/api/v1/overview`、`GET /api/v1/movies` 与 `PUT /api/v1/movies/{id}` 仅保留用于内置 `/admin` 管理页兼容，已附加 `Deprecation: true` 响应头；外部客户端请改用 `/api/v1/home`、`/api/v1/stats/watch`、`GET /api/v1/items?type=Movie` 与 `PUT /api/v1/items/{id}/user-data`。

`GET /api/v1/overview?user_id=<id>` 返回全库规模、媒体库明细、影片年份/年代、类型、标签、厂商、演员 Top 10、评分和时长分布，以及所选用户的收藏、已看、续播、累计播放和影片累计观看时长 `watched_milliseconds`。`favorite_actors` 是所选用户收藏的演员名称列表（按名称排序），`favorite_actor_count` 为其数量；`favorite_movies` 是收藏的影片名称列表（按名称排序），`favorite_movie_count` 为其数量；两个列表最多各返回 200 个名称，计数仍是完整数量。`items` 是全部条目数，`playable_items` 是可播放的视频条目数（影片与分集，不含剧集容器），`titles` 是影片与剧集标题数（同一剧集的分集只计一次），因此 `titles` 不大于 `playable_items`。`movies` 只统计 `Movie`；`years`、`decades`、`ratings`、`runtimes` 也只统计影片；`watched_milliseconds` 只汇总所选用户 `Movie` 条目的观看时长。省略 `user_id` 时使用默认用户。

`GET /api/v1/users` 返回可写入观看记录的用户，包括本地用户和 Jellyfin 历史同步用户：

```json
{"items":[{"id":"7f1b6d8d8b8f4a49a6f7666508f0ad14","name":"vfast","source":"local"}]}
```

`GET /api/v1/movies` 支持 `user_id`、`library`、`q`、`year`、`genre`、`studio`、`tag`、`watched`、`status`、`favorite`、`resume`、`rating`、`min_rating`、`max_rating`、`sort`、`order`、`limit`、`offset`。`status` 取 `watched`（已看完）、`resume`（未看完且进度大于 0）、`unplayed`（未播放），其他值返回 400 / `1001`。响应包含分页信息、汇总和每部影片的 `user_data`、`progress_pct`、`remaining_seconds`；汇总中的 `watched`、`resume`、`unplayed`、`favorites` 分别对应当前筛选结果。`user_data.watched_milliseconds` 是所选用户在该影片上的累计观看时长。

`user_data.watched_milliseconds` 与概览的 `watched_milliseconds` 都是毫秒整数，没有记录时返回 `0`，不会省略或返回 `null`。统计合并 native `POST /api/v1/playback/report` 与 Jellyfin `/Sessions/Playing`、`/Sessions/Playing/Progress`、`/Sessions/Playing/Stopped` 的播放上报，并按用户、条目逐段累加。只有“前一采样未暂停、位置字段存在、位移为合理前向移动”的区间才按服务器收包时间折算；允许 1 秒短抖动，超过 60 秒的缺报、明显拖动或没有位置证据的区间不计。该值只由播放上报采样产生，单独写入 `playback_position_ticks` 不会回填观看时长。逐段明细与按影片、演员的汇总见[播放区间统计与明细](#播放区间统计与明细)。

`PUT /api/v1/movies/{id}` 接受读写或管理员 Bearer，只更新显式提供的字段：

```json
{
  "user_id": "7f1b6d8d8b8f4a49a6f7666508f0ad14",
  "playback_position_ticks": 1200000000,
  "played": false,
  "is_favorite": true,
  "rating": 4.5,
  "play_count": 4,
  "last_played_date": "2026-02-03T04:05:06Z"
}
```

`playback_position_ticks` 使用 Jellyfin 的 100ns 单位；`played=true` 会清零续播位置。`last_played_date` 使用 RFC3339，空字符串可清除。未知用户、负数或超范围数值、非法时间返回 400 / `1001`，非影片或不存在条目返回 404 / `1200`。

`rating` 是当前用户的个人评分，接受 `1`、`1.5` 至 `5` 的半星档位。传 `null` 清除，省略时保留。`GET /api/v1/movies` 在 `user_data.rating` 返回已评分值，未评分时省略该字段。评分和 `is_favorite` 可分别更新，影片元数据评分仍通过 `community_rating` 读取。

星级筛选：`rating=4,4.5` 精确匹配，`min_rating`/`max_rating` 为闭区间；任一星级筛选启用后，未评分影片不再返回。`sort=rating` 按个人星级排序，未评分排在最低。

## 服务、库与扫描

`GET /health` 的 `data` 包含 `status`、`items`、`people`、`analyzed`、`last_scan_at`。`GET /api/v1/status` 还返回 `version`、`uptime_seconds`、`libraries`、`types` 和 `index_version`。时间戳使用 Unix 秒。

`GET /api/v1/libraries` 返回 `data.items`，每项含 `id`、`name`、`enabled`、`roots`、`items`。单库统计返回 `library_id`、`items`、`playable_items`、`titles`、`movies`、`series`、`episodes`。

### 媒体库配置

`GET /api/v1/library-settings`、`PUT /api/v1/library-settings/{id}` 和 `DELETE /api/v1/library-settings/{id}` 接受读写或管理员 Bearer，用于读取、修改和删除媒体库配置。`GET` 成功响应的 `data.libraries` 是完整媒体库数组，并附带进程内的 `data.scan_progress` 快照。每项包含：

- `id`：媒体库 ID，只能包含字母、数字、下划线和连字符。
- `name`：非空名称。
- `enabled`：布尔值；为 `false` 时不参与全库扫描，但配置和已有索引仍保留。
- `roots`：服务端绝对路径数组。通过 `PUT` 保存时至少填写一个目录。

`scan_progress` 以媒体库 ID 为键，记录最近一次扫描该库的阶段和结果：

```json
{
  "lib": {
    "task_id": "task-id",
    "status": "running",
    "phase": "ingest",
    "processed": 12,
    "total": 40,
    "percent": 41
  }
}
```

`status` 为 `pending`、`running`、`succeeded`、`failed` 或 `skipped`；`phase` 为 `discover`、`ingest`、`index` 或 `done`。`processed` 和 `total` 是视频数，在发现阶段可为 0。`percent` 从 0 开始，在发现、处理和更新索引阶段逐步增加，索引更新成功后达到 100。扫描失败时包含 `error`。未扫描过的库不出现在快照中；重启会清空快照。管理台在媒体库页每秒刷新此快照，并在扫描结束后自动刷新统计。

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

`POST /api/v1/scan` 接受空请求体或 JSON。省略库标识时并发扫描全部启用库，最多同时处理 4 个库。单个库失败时，其余媒体库继续扫描，成功的库会更新索引，任务整体报告失败。`library_id` 是 `library` 的兼容别名，两者同时提供时优先 `library`。非空请求体要求 `Content-Type: application/json`，上限 1 MiB。

```bash
curl -X POST 'http://127.0.0.1:8090/api/v1/scan' \
  -H 'Authorization: Bearer <admin-token>' \
  -H 'Content-Type: application/json' \
  -d '{"library":"japan"}'
```

成功返回 HTTP 200 和任务对象，包含 `id`、`status`、`phase`、`processed`、`total`、`percent`、`started_at`。全库任务的 `processed` 和 `total` 汇总各库的视频数，`percent` 是各库进度的平均值；全库任务的 `library_id` 为空，单库扫描时为该库 ID。结束后还可能包含 `finished_at`、`stats`、`warnings` 或 `error`。用 `GET /api/v1/scan/{taskId}` 查询。任务存在于当前进程内，重启后不保留。

`POST /api/v1/scan/paths` 用于指定文件或子目录的同步即时增量扫描（要求 `Content-Type: application/json`，上限 1 MiB）。请求体必填 `paths` 绝对路径数组，可选 `library` / `library_id`（省略时自动按最长前缀匹配已启用媒体库根目录）。扫描器仅遍历目标子集并直接提交 `UpsertItems` / `DeleteItems` 与增量内存索引补丁，不触发全库遍历或范围外删除；若目标已从磁盘移除但位于可访问根目录内，也会清理其既有索引记录。成功返回 `library_id`、`library_ids`、`stats`、`changed_ids`、`removed_ids`、`warnings` 与 `items`。

## 条目与人物

`GET /api/v1/items` 支持以下查询参数：

| 参数 | 说明 |
|---|---|
| `library`、`year`、`genre`、`tag`、`studio` | 逗号分隔的多值；同一维度内取并集，不同维度间取交集 |
| `type` | `Movie`、`Series`、`Season`、`Episode`，不区分大小写 |
| `person`、`person_id` | 人物 ID；同时提供时优先 `person` |
| `person_ids`、`person_name`、`person_type` | 逗号分隔的人物 ID、人物全名及职业；按 ID 或姓名筛选时默认限定演员 |
| `ids`、`parent_id` | 逗号分隔的条目 ID；剧集的直接子条目是季，季的直接子条目是集 |
| `q` | 匹配名称、原名或演员名的关键词 |
| `user_id`、`favorite`、`played`、`favorite_actors_only` | 指定用户时为当前页附加 `user_data`，可筛选收藏、已看状态及仅收藏演员参演影片 |
| `has_overview`、`has_subtitles` | 按简介或本地字幕是否存在筛选 |
| `min_rating`、`max_rating`、`min_runtime_ticks`、`max_runtime_ticks` | 按社区评分或片长范围筛选 |
| `sort` / `order` | `name`、`added`、`year`、`rating`、`runtime`、`index`、`premiere`、`random`、`played`、`popular` / `asc`、`desc`；默认 `name` / `asc`，`played` 与 `popular` 需要 `user_id` |
| `limit` | 默认 50，上限 500；超出上限会截断 |
| `cursor` | 上一页的 `next_cursor`；应进行 URL 编码并原样传回 |
| `offset` | 从零起算的页偏移量；不能与 `cursor` 同用，返回 `total` |
| `with_total` | 为 `true` 时返回总数，包括零条结果 |

列表 `data` 包含 `items`，游标分页有下一页时包含 `next_cursor`。条目视图包含 `metadata_status`，缺少字段时附带 `missing_fields`，并返回 `can_delete`。详情可传 `user_id` 读取用户数据，也可传 `view=playback_state` 只读取条目身份、媒体库 ID、片长和指定用户的观看数据。

`GET /api/v1/items/{id}/related?limit=20` 返回 `item`、`cast`、`similar_items`、`similar_people`，`limit` 为 1–200、默认 20。`GET /api/v1/items/{id}/similar?limit=20` 返回 `item` 和 `items`；每个候选包含 `item`、`score`、`visual_score`、`rhythm_score`、`audio_score`、`tag_score`、`genre_score`、`cast_score`，以及可选的 `duplicate`、`phash_distance`、`reasons`。相似查询默认 20，最大 200；无可用特征时使用元数据回退。相关接口的非法或越界 `limit` 返回 HTTP 400 / `1001`。

`/similar` 接受可选参数 `library_id`，值取自 `GET /api/v1/libraries` 返回的 `id`。指定后仅对该媒体库的候选评分、排序并应用 `limit`，原条目可以来自其他库。参数留空或省略时搜索整个索引。未知 ID 返回 HTTP 404 和 `1700`，指定库没有候选时 `data.items` 返回 `[]`。

`/similar` 还接受个人星级与推荐反馈参数：`user_id`（个人星级与筛选使用的用户，省略为默认用户）、`rating`/`min_rating`/`max_rating`（按该用户星级筛选候选，启用后未评分候选被排除）、`rating_weight`/`feedback_weight`（单次覆盖两个可选通道权重，0–1）、`track=false`（本次不记录候选曝光）。响应新增 `rating_score`（未评分 0.5 中性）与 `feedback_score`（无统计数据 0.5 中性）。两个通道默认权重为 0，排序与旧版本一致。

每个候选的 `recommendation` 对象包含 `id`、`source_item_id`、`item_id` 和从 `1` 起算的 `rank`，同一次响应的候选共用一个 `id`。从推荐入口播放时保留所选候选的对象，并在播放 `start` 上报中原样回传。

`GET /api/v1/people` 接受 `q`、`library`、`genre`、`tag`、`year`、`limit`、`cursor`、`person_type`、`user_id` 和 `favorite`，返回人物列表、可选游标和非零总数。`GET /api/v1/people/{id}` 支持可选 `library` 与 `user_id`，在返回人物资料的同时附带范围统计 `stats`（`movie_count`、`total_item_count`、`played_movie_count`、`favorite_movie_count`、`play_count`、`watched_milliseconds`、`average_rating`、`last_played_date`）。`GET /api/v1/people/{id}/items` 支持可选 `library` 与 `user_id`，返回 `person`、`items` 与 `total`，`limit` 为 1–200、默认 200。`GET /api/v1/people/{id}/related` 返回 `person`、`items`、`total_items`、`co_actors`、`similar_people`，支持 `library`、`user_id`、`include_shared_items=true` 与 `limit`（1–200、默认 20）。非法或越界 `limit` 返回 HTTP 400 / `1001`。

`GET /api/v1/people/rankings` 是标准演员热度排名与统计接口，供 AV Scrape、macOS 应用与 Direct Player 直接对接。每项附带基础资料（`overview`、`birth_date`、`gender`、`tags`、`updated_at`）以及 `movie_count`、`played_movie_count`、`favorite_movie_count`、`play_count`、`watched_milliseconds`、`watched_minutes`、`watched_hours`、`average_rating`、`last_played_date`、`is_favorite`、`has_image`，并按 `play_count_weight`（默认 `0.5`）、`watched_minutes_weight`（默认 `0.35`）、`movie_count_weight`（默认 `0.15`）归一化计算 0–100 热度得分 `score` 及 `score_breakdown`。支持 `user_id`（`UserId` 别名，省略时汇总全部用户）、`library`、`q`、`favorite`、`only_watched`、`only_unwatched`（与 `only_watched` 互斥）、`min_plays`、`min_movies`、`sort`（`score`/`play_count`/`watched_minutes`/`movie_count`/`played_movie_count`/`favorite_movie_count`/`last_played`/`name`）、`order`（`asc`/`desc`）与分页参数 `limit`（1–200，默认 20）、`offset` 或 `page`（`offset` 与 `page` 互斥，同时传入返回 `1007`；三项权重全为 0 或越界返回 `1002`）。响应顶层附带归一化 `weights`、分页元信息（`total`、`page`、`total_pages`、`has_more`）与去重汇总 `summary`。

`GET /api/v1/home` 单次聚合跨库首页数据，支持 `user_id`、`library`（逗号分隔）、`type`（默认 `Movie`）、`limit`（1–200，默认 `56`）与 `resume_limit`（1–200，默认 `12`），返回 `stats`（`total_items`、`watched_items`、`unwatched_items`、`favorite_items`、`resume_count`）、`latest_unwatched`、`recently_played` 与 `resume`。`GET /api/v1/items/resume` 同步支持逗号分隔的多库 `library` 筛选。

`GET /api/v1/discovery` 单次返回跨库去重的四行发现推荐（`daily`、`diverse`、`rewatch`、`gems`），支持 `user_id`、`library`/`library_id`（逗号分隔）、`limit`（默认 `16`）、`min_rating`、`shuffle_seed`、`seed_limit` 与 `track`。`GET /api/v1/recommendations` 同步支持逗号分隔的多库 `library` / `library_id`。

`GET /api/v1/search` 跨可见媒体库一次检索条目与人物，参数为必填 `q` 及可选 `library`（逗号分隔）、`type`、`person_type`、`user_id`、`item_limit`（`movie_limit` 别名，0–100，默认 `20`）、`person_limit`（`actor_limit` 别名，0–100，默认 `20`）；按精确 > 前缀 > 名称包含 > 元数据包含排序，人物项附带所选库范围的 `movie_count`。

`POST /api/v1/items/lookup` 除 `paths`、`provider_ids`、`codes` 外，支持可选 `library`（逗号分隔）与 `path_prefix` 范围过滤，方便远程预检快速判定重复番号。

`POST /api/v1/audit/metadata` 合并元数据缺失检查（`overview`、`image`/`cover`、`people`/`actors`、`code`、`year`、`genre`、`runtime`、`studio`）与标签清洗规则（`tag_rules: { aliases, blocked_tags }`，维度名 `tags`），单次返回命中的条目、问题列表、`normalized_tags` 与 `summary.missing_by_field`。`POST /api/v1/items/tags/normalize` 支持 `dry_run: true/false` 预览或批量写回 sidecar 与 catalog 并刷新内存索引。

`POST /api/v1/items/batch-delete` 接受 `item_ids`（1–200 项），复用单条删除的路径白名单与符号链接安全校验，返回 `deleted`、`failed` 及逐项 `results` 明细。

`GET /api/v1/people` 新增 `match_mode=fuzzy`（支持全角、片假名、日文异体与常见繁简折叠及 1 处编辑距离分层排序，附带 `movie_count` 与 `match_tier`）以及三围/罩杯筛选（`min_bust`/`max_bust`/`min_waist`/`max_waist`/`min_hips`/`max_hips`/`cups`，从人物简介与标签解析厘米值与罩杯）。

`/api/v1/smart-playlists` 提供跨终端共享的智能片单 CRUD 与服务端实时求值（`GET /api/v1/smart-playlists/{id}/items`），原生支持 `actors`、`genres`、`tags`、`studios`、`year_from`/`year_to`、`min_rating`、`played`、`favorites_only`、`favorite_actors_only`、`runtime_minutes_min`/`max`、`actor_measurements` 与排序分页。

`GET /api/v1/movies/stale` 与 `GET /api/v1/people/stale` 用于找出长时间未观看且与用户最爱画像匹配度较低的影片与演员。两者均支持 `user_id`、`library`（逗号分隔）、`inactive_days`（1–3650，默认 `180`）、`include_never_played`（默认 `true`，包含入库超过阈值且从未观看的项）、`exclude_favorites`（默认 `true`）、`max_affinity`（0–1，按最爱画像亲和度过滤）、`profile_source`（`favorites` 默认、`watched`、`both` 或 `auto`）、`q`、`sort`、`order`、`limit`（1–200，默认 `50`）与 `offset`。`/movies/stale` 另支持 `exclude_favorite_actors`（默认 `false`），`/people/stale` 另支持 `exclude_with_favorite_movies`（默认 `true`）与 `min_movies`（默认 `1`）。响应返回可回收字节数 `reclaimable_bytes`、亲和度分项 `affinity_score`、综合冷门分 `cold_score` 及可读 `reasons`。

`GET /api/v1/stats/watch` 按 `user_id`、`library`（逗号分隔）、`tz_offset`（-720–840 分钟，默认 `0`）与 `limit`（1–200，默认 `50`）聚合观影轨迹，返回 `movie_count`、`watched_movie_count`、`favorite_movie_count`、`total_plays`、`nominal_duration_seconds`、`watched_milliseconds`、`monthly_last_played`、`hourly_last_played`（24 小时数组）、`actor_ranking` 与 `publisher_ranking`。

`GET /api/v1/recommendations?mode=gems` 提供服务端“遗珠发现”清单（未看过、非收藏的高口碑、收藏演员参演与沉淀老片，叠加负反馈降权与可选 `shuffle_seed` 确定性扰动），支持 `offset` + `limit` 分页并返回 `total`。

`GET /api/v1/changes` 返回当前仍存在的条目增量与已提交的 `next_revision` 水位。新客户端应把上一次的 `next_revision` 作为 `after_revision`，它基于每次写入唯一递增的 `change_revision`，同一秒内多次更新不会漏报或重复；传入超前游标时 `next_revision` 不会倒退。旧参数 `since=<unix>` 仍兼容，语义为 `updated_at >= since`，可能重复返回同一秒的条目但不会漏报。`GET /api/v1/incomplete` 返回元数据不完整的条目，支持 `library`、`type`、`issue`/`missing`（`overview`/`image`/`cover`/`people`/`actors`/`code`/`production_year`/`year`/`genre`/`runtime`/`studio`）、`offset` 与 `limit`（默认 50），附带 `total` 与 `summary.missing_by_field`。四个聚合接口返回 `data.items`，每项为 `{"value":"...","count":1}`，按计数降序排列。

## 播放、HLS 与字幕

- `POST /api/v1/items/{id}/playback` 根据客户端容器、编码与分辨率限制协商 `direct`、`remux`（视频复制并封装为 HLS）或 `transcode`。传 `enable_direct_play: false` 可要求换封装或转码。响应包含 `mode`、`url`、`direct_url`、`hls_url`、`play_session_id`、已选的 `media_source`、可切换的 `media_sources`、`streams` 和 `subtitles`。
- `GET/HEAD /api/v1/items/{id}/stream`：直放视频源文件，支持 `Range`（206）与 `If-Modified-Since`（304）。
- `GET /api/v1/items/{id}/master.m3u8` 与 `GET /api/v1/items/{id}/hls/{sessionId}/{file}`：返回 HLS Master / VOD `main.m3u8`。H.264 使用 `seg_XXXXX.ts`；HEVC/`hvc1` 使用 fMP4 的 `init.mp4` 与 `seg_XXXXX.m4s`，以兼容 macOS AVPlayer。支持按切片序号跳转重启 FFmpeg 与 `-hls_flags temp_file` 原子写出。
- `GET /api/v1/items/{id}/subtitles/{index}`：将外挂或内嵌文本字幕转换为 WebVTT，内嵌提取结果按媒体版本和轨道缓存。`{index}.m3u8` 返回文本字幕的 HLS 列表。内嵌 PGS 以 `{index}.sup` 提取供支持位图字幕的客户端使用。Jellyfin 路径相应使用 `Stream.vtt`、`subtitles.m3u8` 和 `Stream.sup`。
- HLS 可通过 `audio_stream_index`（Jellyfin 为 `AudioStreamIndex`）指定媒体源的绝对音频流编号。切换音轨后，从返回的主列表重新加载变体流。旧变体 URL 不会读到新音轨的分片。
- `GET /api/v1/playback/status` 与 `DELETE /api/v1/playback/transcodes/{sessionId}`：查看本机硬件转码能力、当前活动会话与空闲回收配额，并支持立即停止指定转码会话。
- `GET /api/v1/playback/cache` 返回 `transcode_bytes` 和 `thumbnail_bytes`。同路径的 `DELETE` 清理闲置转码/字幕缓存目录与条目图片缩略图，保留活动转码会话，返回清理后的占用。
- `GET /api/v1/overview` 中的 `playback_metrics` 按 `direct`、`remux`、`transcode` 返回 `count` 与 `average_ms`。统计范围是服务本次启动后的成功播放协商，耗时为服务端协商时长。

### 播放区间统计与明细

播放上报写入一张独立的 `playback_watch_intervals` 表：每个已确认有效的播放区间一行，字段为 `user_id`、`item_id`、`play_session_id`、`started_at_ms`、`ended_at_ms`、`start_position_ticks`、`end_position_ticks`、`watched_milliseconds`、`client`、`device_id` 和 `play_method`。观看记录不写入用户数据表，所有统计都由这张区间表求和得到，因此影片与演员的累计时长始终来自同一份明细。

`GET /api/v1/playback/statistics?user_id=<id>&limit=20` 按观看时长汇总播放区间。`user_id` 省略时统计所有用户，`limit` 为 1–200、默认 20。响应 `data.movies` 与 `data.actors` 都是数组，每项为 `{"id":"...","name":"...","watched_milliseconds":12000}`；`movies` 是影片归属，`actors` 是条目上演员的归属。

```json
{"code":0,"data":{"movies":[{"id":"9ac1...","name":"ABC-123 API 测试","watched_milliseconds":4000}],"actors":[{"id":"2c9f...","name":"API Actor","watched_milliseconds":4000}]},"message":"ok"}
```

`GET /api/v1/playback/intervals?user_id=<id>&item_id=<id>&limit=50&offset=0` 返回区间明细。`data.items` 每项是一段播放区间，`data.total` 是本次过滤命中的区间总数；`user_id` 与 `item_id` 分别按用户和条目过滤，省略即不过滤。

```json
{"code":0,"data":{"items":[{"user_id":"7f1b...","item_id":"9ac1...","play_session_id":"native-session","started_at_ms":1767225600000,"ended_at_ms":1767225601000,"start_position_ticks":0,"end_position_ticks":10000000,"watched_milliseconds":1000,"client":"native","device_id":"api-test","play_method":"direct"}],"total":1},"message":"ok"}
```

区间数据有四点使用限制：

- 区间明细只从新版开始积累。只有区间表里的记录可以逐段查询；区间表建立之前的历史播放没有保留采样序列，无法反推成区间。
- 观看时长是保守估算。只有同时具备位置证据、前向位移合理且没有超过缺报阈值的采样才落成区间；缺少位置字段、明显拖动或长时间缺报的区间不计，单段毫秒数因此可能小于真实播放时间。
- 演员归属按合作影片重复计入。某位演员的 `watched_milliseconds` 是其参演影片区间时长之和；两位演员合演的同一部影片会在两人的统计里各记一次，把演员统计相加会把同一部影片重复计算。
- 时间戳是 UTC 毫秒。`started_at_ms` 与 `ended_at_ms` 是 Unix 纪元毫秒（UTC），既不是本地时间，也不是 Jellyfin 的 100ns tick；位置字段才使用 tick。

两个接口都是只读接口，需要 `read` 及以上权限。`limit` 格式非法返回 400 / `1001`，超出 1–200 返回 400 / `1002`。

## 图片与事件

条目图片接口的 `type` 对应图片类型，不区分大小写；可选非负整数 `index` 指定同类型图片序号。可选 `maxWidth`/`maxHeight` 指定目标边界（1–8192）；服务保持宽高比、只缩不放，并在 `data_dir/cache/images` 生成带内存 LRU 的磁盘缩略图缓存。源图本身不超过目标尺寸时直接返回原图，不触发解码；损坏或无法解码的图片、超过源图/目标像素预算的请求同样回退原图。缩放响应的 `ETag` 会包含目标尺寸，`If-None-Match` 命中仍返回 304。

人物图片当前只保存一张主图，路由中的 `type` 不用于筛选；同样支持 `maxWidth`/`maxHeight` 降采样与基于 `ETag` 的 `304` 协商。找不到资源或文件时返回 404 / 1200；尺寸格式非法返回 400 / 1001，负数或超过 8192 返回 400 / 1002。

图片成功响应为二进制内容，提供 `ETag`、缓存头和 Range 支持；`If-None-Match` 命中返回 304。错误响应仍是 JSON。

`GET /api/v1/events` 使用 `text/event-stream`。事件包含 `id`、`event`、JSON `data`；服务保留最近 1000 条，可用 `Last-Event-ID` 请求重放，并约每 15 秒发送心跳。当前事件包括 `scan.progress`、`scan.finished`、`scan.paths.finished`、`scan.failed`、`item.changed`、`user_data.changed`、`analysis.finished`、`analysis.failed`。

## 原生写入、续播与批量定位

以下接口用于让 av_scrape 逐步脱离 Jellyfin 适配层。写接口只接受 Bearer 凭据；只读接口同时支持 `?api_key=`。

`PUT /api/v1/items/{id}/metadata` 部分更新条目元数据，支持 `name`、`original_title`、`sort_name`、`overview`、`production_year`、`premiere_date`、`community_rating`、`official_rating`、`runtime_ticks`、`genres`、`tags`、`studios`、`provider_ids` 和 `people`。未知字段返回 1003；年份、评分、片长越界返回 1002。成功时先原子写 sidecar、更新 `catalog.db`，再热替换内存索引，返回更新后的条目视图。

`POST /api/v1/items/{id}/images/{type}?index=0` 接受原始 JPEG、PNG 或 GIF 字节，请求体上限 20 MiB；服务先读取图片头校验 MIME 与实际格式、宽高和 200,000,000 像素预算，再进行完整解码。按上传格式写入条目目录的约定文件名（如 `poster.jpg`、`poster.png`），校验路径必须位于媒体库根目录内，然后更新图片索引；替换为不同扩展名时会清理旧图片文件。`DELETE` 使用相同路径与参数，删除对应文件并移除索引记录；文件已不存在时仍保持幂等成功。上传成功返回图片元数据，删除成功返回 `{"deleted":true,"item_id":"...","type":"...","index":0,"path":"..."}`。

`GET /api/v1/items/resume?user_id=<id>&limit=50` 返回 `{"items":[{"item":{...},"user_data":{...},"progress_pct":42}],"total":1}`。`library` 与 `type` 可进一步过滤；`limit` 为 1–200。`PUT /api/v1/items/{id}/user-data` 接受 `user_id`、`playback_position_ticks`、`played`、`is_favorite`、`play_count`、`last_played_date`、`rating`，未提交字段保持原值，成功返回更新后的 `user_data`。个人评分规则与影片接口相同。

`POST /api/v1/items/lookup` 用于刮削前批量去重与定位：

```json
{
  "paths": ["/media/ABC-123/ABC-123.mkv"],
  "provider_ids": [{"tmdb": "12345"}],
  "codes": ["ABC-123"]
}
```

`paths` 精确匹配条目或媒体源路径；`provider_ids` 中每个对象内的全部键值必须命中同一条目；`codes` 先不区分大小写匹配任意 provider ID 值，再回退匹配文件名主干。查询项总数上限 200、单项字符串上限 1024。响应按请求顺序返回 `items`（含 `query_type`、`query`、`item`）和 `missing`（未命中项）。

`POST /api/v1/playback/report` 统一处理 `start`、`progress`、`ping`、`stop`。`start` 需要 `item_id` 与 `play_session_id`，并沿用用户播放次数统计；`progress` 更新会话、用户播放位置并触达转码保活；`ping` 只刷新会话；`stop` 停止关联转码并写入最终位置。会话缺失返回 404 / 1200，`stop` 对不存在的会话保持幂等。

`start` 可选传入 `/similar` 候选的 `recommendation`。对象内的 `item_id` 必须与本次播放条目一致，格式或条目不匹配返回 400 / `1001`。首次播放开始事件持久化该归因，同一开始事件重试沿用首次记录。普通播放省略该字段。

`GET /api/v1/recommendations/attributions?user_id=<id>&limit=50` 返回该用户最近的推荐播放归因，每项包含 `recommendation_id`、`source_item_id`、`item_id`、`rank`、`play_session_id`、`at`，以及该条目当前的 `user_data` 和个人 `rating`。用户不存在返回 400 / `1001`，`limit` 为 1–200。

`GET /api/v1/recommendations/feedback?limit=50` 返回离线统计：`items`（候选曝光、点击、Laplace 平滑接受率 `score`）与 `seeds`（种子曝光、点击、`ctr`），按曝光量倒序。`POST /api/v1/recommendations/feedback/rebuild`（读写 Bearer）从曝光表与播放归因重建聚合结果并返回。`/similar` 每次返回候选会累加曝光（`track=false` 除外）；需先重建，`feedback` 通道才会生效。

## 分析与运行期设置

`GET /api/v1/analysis/status` 返回 `enabled` 和 `feature_version`；启用时还包含 `queued`、`pending`、`total`、`ok`、`failed`、`last_analyzed_at`。

`POST /api/v1/analysis/backfill` 为缺失、媒体变化或特征版本过期的条目持久化分析任务，返回 `data.queued`，其值是本次成功写入持久化任务表的条目数。现有有效特征会保留，已排队的同指纹条目沿用原任务。后台 worker 或命令行正在分析时跳过本次补跑，返回 `{"queued":0,"skipped":"analysis_running"}`。入队后的 ffmpeg 提取在后台异步执行。该端点接受读写或管理员 Bearer。

“是否已分析”取决于主视频路径、大小、文件修改时间和特征版本。更新 sidecar、图片或字幕后仍可沿用已有特征。索引加载或补跑时，如果旧特征仍有效，且能确认当前媒体文件大小与目录记录一致、修改时间早于上次分析，就会保留该特征的提取结果和分析时间。

## 访问令牌

令牌端点都只接受管理员 Bearer，不接受 `?api_key=`。签发和列表数据保存在 `data_dir/users.db`，不会随 `catalog.db` 重建丢失。新令牌的完整明文用独立密钥加密后保存；密钥固定为 `data_dir/.token-key`，权限 `0600`。`config.json` 中的预设令牌是引导凭据，不进入该列表，也不能通过该接口吊销。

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
    "can_copy": true,
    "created_at": 1760000000
  },
  "token": "vfast_...完整明文..."
}
```

后续列表不会返回明文或哈希。`GET /api/v1/tokens` 返回 `data.items`，每项包含 `id`、`name`、`role`、`token_prefix`、`can_copy`、`created_at`，吊销后还包含 `revoked_at`（Unix 秒）。记录按创建时间倒序排列。管理页列表始终显示掩码，不会把明文写入 DOM。

`GET /api/v1/tokens/{id}/secret` 只为有效且可复制的令牌返回完整明文：

```json
{"code":0,"data":{"token":"vfast_...完整明文..."},"message":"ok"}
```

已吊销令牌返回 409 / `1202`；旧版本只保存哈希的令牌无法恢复，也返回 409 / `1202`；未知 ID 返回 404 / `1200`。

`DELETE /api/v1/tokens/{id}` 成功返回 `data.item` 和更新后的 `revoked_at`。重复吊销同一 ID 仍返回成功；未知 ID 返回 404 / `1200`。撤销当前请求所用令牌后，该令牌的后续请求立即返回 401 / `1101`。

### 读取设置

`GET /api/v1/settings` 接受读写或管理员 Bearer。成功响应的 `data` 包含 `can_manage_tokens`，管理员连接时为 `true`，读写连接时为 `false`。其余字段如下：

- `settings`：可写设置的完整快照。
- `runtime`：当前索引与分析库状态，包括 `analysis_available`、`items`、`analyzed`、`feature_total`、`feature_ok`、`feature_failed`、`pending`。
- `schedules`：`scan` 和 `analysis` 的调度运行状态；状态项包含下次运行 `next_run_at`/`next_run_local`、上次运行 `last_run_at`/`last_run_local`、`last_result`、`last_state` 和 `running`。扫描在真实任务结束后才退出 `running`；分析入队后记为 `queued`，不会伪装成分析已完成。时间戳为 Unix 秒；任务未启用时 `running=false`，下次运行字段省略。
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
- 可选 `playback` 配置：`hw_accel`（`auto`/`qsv`/`vaapi`/`software`）、`hardware_device`（渲染节点路径）、`segment_seconds`（1–10）、`idle_timeout_seconds`（15–600）、`max_4k`（1–4）、`max_1080p`（1–8）、`max_720p`（1–16）、`max_remux`（1–16）、`allow_av1_transcode`。保存后立即更新转码器策略。
- JSON 非法、含未知字段或有多余内容返回 400 / `1003`；模式、时间格式或数值范围非法返回 400 / `1001`。校验失败不会写入设置文件。

保存成功后，服务原子写入 `data_dir/settings.json`（权限 0600），返回与 GET 相同的 `data` 结构。运行语义：

- `workers` 数量在服务重启后完全生效；运行中保存不会改变已经启动的 worker 数量。
- `frames`、`width`、`height`、`timeout_seconds` 等采样参数只影响保存后新开始的分析任务，不会追溯重算已有特征；ffmpeg/ffprobe 路径仍由启动配置管理，不属于运行期设置。
- 变更某项定时配置后重新计算该任务的下次运行时间。`interval` 从启用或变更时刻起计，`daily` 使用服务时区解释 `daily_time`。
- 服务停机期间错过的时间点不会补触发。最近触发状态存于内存，服务重启时清空。

### 定时任务状态与手动触发

`GET /api/v1/schedules` 接受 read 或更高权限，返回 `scan`、`analysis` 的配置、`status` 和最近 20 条持久化执行记录。`status` 包含 `running`、`last_state`、`last_result`、`last_run_at`、`next_run_at` 及本地时间。扫描任务在扫描真正结束后才写入 `succeeded` 或 `failed`。分析任务入队后写入 `queued`，表示等待后台 worker。正在分析时触发的补跑记为 `skipped`。

`POST /api/v1/schedules/{name}/run` 只接受管理员 Bearer，`name` 为 `scan` 或 `analysis`。同一任务正在运行时返回 409 / `1202`；未知任务返回 404 / `1200`。手动执行与定时执行写入相同历史表，`trigger` 为 `manual` 或 `schedule`。

## Jellyfin 历史同步

`POST /api/v1/jellyfin/history-sync` 接受 vfast `admin` Bearer 凭据和 JSON 请求体 `{"url":"http://nas:8096","api_key":"<JELLYFIN_API_KEY>","fields":["playback_progress","favorites"]}`。`url` 可包含反向代理前缀。源 API Key 仅用于访问源服务器，随请求头传递。

省略 `fields` 时同步全部内容。显式传入时须提供至少一项，空数组、`null` 或未知选项返回 400 / `1001`。

| `fields` 值 | 同步内容 |
|---|---|
| `user_profiles` | 用户名称、最近登录、最近活动 |
| `played` | 已看状态 |
| `playback_progress` | 播放进度 |
| `play_count` | 播放次数 |
| `last_played` | 最近观看时间 |
| `favorites` | 收藏 |

仅选择 `user_profiles` 时可在扫描前同步，无需请求源媒体列表。同步影片和单集数据时须先扫描 vfast 媒体库。如果未选用户资料，vfast 仅在写入媒体记录时添加新用户的 ID 和名称，已有用户档案保持原值。vfast 通过完整路径、同类型的外部 ID，或唯一对应的文件名与标题匹配条目。再次同步时，仅更新所选字段，并保留与上次导入值不同的本地字段。

选择 `favorites` 时还会通过 Jellyfin `Persons` 接口分页拉取该用户收藏的演员，按规范化姓名匹配 vfast 演员并写入同一份用户数据（影片与演员收藏都计入 `favorites`）。成功返回 `users`、`matched`、`written`、`unchanged`、`preserved`、`unmatched`、`ambiguous`，以及演员收藏的 `people_matched`、`people_unmatched`、`people_ambiguous`。同一条目若同时写入和保留不同字段，会同时计入 `written` 和 `preserved`。源数据读取完整后才写入。正在同步或同步期间索引已更新返回 409 / `1202`，源认证、网络或数据错误返回 502 / `1810`。导入的用户可用 vfast 管理员凭据通过 `/Users` 查询，并用返回的用户 ID 查询其播放数据。同步范围是用户及每条媒体、演员的状态快照。

## 文件维护

创建计划时传入 `library` 和 `steps`。步骤支持按条目 `rename`、跨库或库内 `move`、
按清理类别 `cleanup`，以及用相对路径 `mkdir`。字段和示例见 [功能清单](REQUIREMENTS.md#52-文件维护计划与执行)。
预览保存步骤、冲突和受影响字节数。执行前重新校验源、目标和当前媒体库策略，结果写入操作审计。
重复提交已结束的计划返回 HTTP 200 和 `code: 1415`，步骤状态保留原执行结果。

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
| GET | `/Users` | 读写或管理员密钥可列出本地与导入用户。用户 Token 仅返回当前用户 |
| GET | `/Users/Me` | 用户 Token 对应的用户 |
| POST | `/Users/New` | 管理员提供 `Name`、`Password` 创建本地账号 |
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
| GET | `/Items/Latest` | 最近新增；按 `DateCreated` 倒序，有用户时默认隐藏已看，剧集按 Series 分组 |
| GET | `/Items/Filters` | Genres、Tags、Years |
| GET | `/Shows/{seriesId}/Seasons` | 季列表，支持分页 |
| GET | `/Shows/{seriesId}/Episodes` | 分集列表，可按 `SeasonId` 或季号 `Season` 筛选 |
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
`EnableImages=false` 会省略条目的 `ImageTags`、`BackdropImageTags` 和
`PrimaryImageAspectRatio`；`EnableUserData=false` 会省略 `UserData`。两项默认均为
`true`，旧客户端不传时继续返回完整 DTO。只取单个条目用于播放导航的客户端可同时
传两个 `false`，媒体源、人物和标题等基础字段仍会返回。
公共媒体库 ID 与工作室 ID 由 SHA-1 派生的 32 位十六进制表示，原生 ID 仍保留在
`/api/v1/*`。

### 播放

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | `/Items/{id}/PlaybackInfo` | 结合 `DeviceProfile` 与 `EnableDirectPlay`/`EnableDirectStream`/`EnableTranscoding` 返回 `MediaSources`（含 `MediaStreams`、`TranscodingUrl`）与非空 `PlaySessionId` |
| GET/HEAD | `/Videos/{id}/stream` | 直放媒体文件，支持 `Range` 与 206 |
| GET | `/Videos/{id}/master.m3u8` | HLS Master 播放列表，按参数分配或复用 `PlaySessionId` 转码会话 |
| GET | `/Videos/{id}/hls/{sessionId}/{file}` | 返回 `main.m3u8`；H.264 为 `seg_XXXXX.ts`，HEVC 为 `init.mp4` 与 `seg_XXXXX.m4s` |
| GET | `/Videos/{id}/{sourceId}/Subtitles/{index}/Stream.vtt` | 外挂 `.srt`/`.ass`/`.ssa`/`.vtt` 实时转 WebVTT |
| GET | `/Videos/{id}/{sourceId}/Subtitles/{index}/subtitles.m3u8` | HLS 字幕播放列表 |
| POST | `/Sessions/Playing` | 开始播放；同一 `PlaylistItemId` 只增加一次播放次数 |
| POST | `/Sessions/Playing/Progress` | 保存播放位置 |
| POST | `/Sessions/Playing/Stopped` | 结束会话并保存最终位置，同时结束对应转码 |
| POST | `/Sessions/Playing/Ping` | 会话保活（同时刷新活动转码心跳） |
| GET | `/Sessions` | 活动会话，按 `deviceId` 过滤 |
| DELETE | `/Videos/ActiveEncodings` | 按 `PlaySessionId` 或 `DeviceId` 停止活动转码，返回 204 |

支持直放、HLS Remux（`-c:v copy`）及按 `qsv` → `vaapi` → `software` 自动降级的硬件/软件 HLS 转码与外挂字幕转换，由管理员配置的分辨率并发配额与空闲回收保护。

同电影文件夹中按目录名加版本后缀命名的媒体，以及同一目录中被识别为同季同集的媒体，归成一个条目和多个 `MediaSources`。使用 `MediaSourceId` 选源，收藏与续播保存在共同的条目 ID 下。

### 自助文档

`GET /api/v1/api-docs` 返回与 `/admin` 页面「接口文档」相同的路由清单；
`GET /api/v1/openapi.json` 返回 OpenAPI 3.1 文档。两者由同一份 `apiDocumentation()`
清单生成，避免页面、OpenAPI 与实际路由漂移。
