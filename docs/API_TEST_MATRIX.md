# vfast 接口测试矩阵

状态：P1 · 更新于 2026-12-03

两层测试同时存在：

- `internal/api/*_test.go`：进程内 `httptest`，覆盖 handler、参数解析、错误码，以及分析队列、后台重载与陈旧指纹丢弃。
- `scripts/api-test.sh`：启动真实二进制，通过 HTTP 覆盖认证、扫描、查询、分页、图片、SSE、相似检索、分析状态与失败恢复。

任何新增端点或修改响应语义，都必须同时补充这两层中适用的断言。

## 认证与通用契约

| 场景 | 期望 | 覆盖 |
|---|---|---|
| 无凭据访问只读接口 | HTTP 401 / `1100` | script + unit |
| 错误 token | HTTP 401 / `1101` | script + unit |
| 只读 token 调用管理员接口 | HTTP 403 / `1103` | script + unit |
| 管理员 token 访问只读接口 | HTTP 200 | script + unit |
| 查询参数 `api_key` | HTTP 200 | script + unit |
| `X-Request-ID` 透传 | 响应头回显 | script |
| 未知路径 | HTTP 404 / `1200` | script + unit |
| 已知路径错误方法 | HTTP 405 / `1008` | script + unit |
| panic 兜底 | HTTP 500 / `1900` | unit |
| 请求体 Content-Type 非 JSON | HTTP 415 / `1004` | script + unit |
| 请求体超过 1MB | HTTP 413 / `1005` | script + unit |
| 非法 JSON | HTTP 400 / `1003` | script + unit |
| 随机令牌签发 | 明文仅返回一次，哈希落 `users.db`，可立即认证 | script + unit |
| 随机令牌权限 | 只读令牌可查询、不可管理；管理员令牌可管理 | script + unit |
| 令牌列表 | 不泄露明文/哈希，包含吊销状态 | script + unit |
| 吊销令牌 | 立即 401 / `1101`，重复吊销幂等 | script + unit |

## 媒体库与扫描

| 方法 | 路径 | 成功覆盖 | 错误覆盖 |
|---|---|---|---|
| GET | `/api/v1/libraries` | 多库列表、条目计数 | 无索引时降级为 0 |
| GET | `/api/v1/libraries/{id}/stats` | 类型计数、空库 | 库不存在 `1700` |
| GET | `/api/v1/library-settings` | 基础库、覆盖库、删除标记合并 | 未认证 `1100`、只读 `1103` |
| PUT | `/api/v1/library-settings/{id}` | 创建、更新、启停、多根目录、重启保持 | 非法 ID/根目录/嵌套 `1001`、扫描中 `1202` |
| DELETE | `/api/v1/library-settings/{id}` | 删除覆盖库与基础库、清理索引/人物/扫描历史、重启后保持删除、磁盘文件不变 | 未认证 `1100`、只读 `1103`、库不存在 `1700`、扫描中 `1202` |
| POST | `/api/v1/scan` | 全库、单库、`library_id` 别名、空库 | 只读 Key `1103`、库不存在 `1700`、非法 JSON `1003`、错误 Content-Type `1004`、超限 `1005` |
| POST | `/api/v1/scan/paths` | 新增目录/文件更新/删除同步与内存索引即时可见 | 只读 Key `1103`、空 paths `1000`、相对路径 `1001`、越界/不存在路径 `1304`、库不存在 `1700` |
| GET | `/api/v1/scan/{taskId}` | 运行中、成功、失败 | 任务不存在 `1300` |
| POST | `/api/v1/scan`（根目录不可访问） | 任务失败 `1303`，已有条目不被删除 | 恢复后重扫正常 |
| POST / GET | `/api/v1/plans` 与 `/api/v1/plans/{id}` | 临时库预览、保留源文件、查询已持久化计划 | 读写密钥 `1103`、未知计划 `1400` |
| POST | `/api/v1/plans/{id}/apply` | 应用计划、重复调用 `1415` | 冲突和未确认步骤跳过 |
| GET | `/api/v1/operations` | 按计划读取操作审计 | 无管理员权限 |

## 条目 / 人物 / 聚合

| 方法 | 路径 | 成功覆盖 | 错误覆盖 |
|---|---|---|---|
| GET | `/api/v1/items` | 库/类型/年份/类型标签/标签/工作室/人物/关键词筛选、三种排序、`with_total` | 非法 limit `1001`、非法年份 `1001`、越界年份 `1002`、非法类型 `1001`、非法游标 `1006` |
| GET | `/api/v1/items`（游标） | limit=1 连续翻页、重建索引后旧游标复用 | 重复/遗漏断言 |
| GET | `/api/v1/items/{id}` | 完整字段、`metadata_status` | 不存在 `1200` |
| GET | `/api/v1/items/{id}/related` | 条目 + 演职人员 + 相似项、合法 limit 1/200 | 不存在 `1200`、非法或越界 limit `1001` |
| GET | `/api/v1/items/{id}/similar` | 特征优先、元数据回退、分数与原因、按 `library_id` 限定候选、空库返回空数组、推荐归因对象 | 条目不存在 `1200`、媒体库不存在 `1700`、非法 limit `1001`、错误方法 `1008` |
| GET | `/api/v1/items/{id}/images/{type}` | 200、ETag/304、Range 206、Content-Type、`maxWidth` 降采样与磁盘缓存 | 类型不存在 404、index 非法/负数 400、尺寸非法 `1001`/越界 `1002`、文件丢失 404 |
| PUT | `/api/v1/items/{id}/metadata` | 部分更新、sidecar 落盘、索引热更新 | 只读 `1103`、未知字段 `1003`、年份越界 `1002`、条目不存在 `1200` |
| POST | `/api/v1/items/{id}/images/{type}` | 原始 JPEG/PNG/GIF 上传、索引更新、读取回原图 | 只读 `1103`、错误类型 `1004`、无法解码/序号非法 `1001`、超限 `1005` |
| DELETE | `/api/v1/items/{id}/images/{type}` | 删除文件与索引、成功后读取 404、重复上传恢复 | 只读 `1103`、条目/图片不存在 `1200`、路径越界 `1103` |
| GET | `/api/v1/items/resume` | 续播条目、用户数据、`progress_pct`、库/类型/limit 过滤 | 用户不存在 `1001`、limit 越界 `1002` |
| PUT | `/api/v1/items/{id}/user-data` 与 `/api/v1/movies/{id}` | 部分更新、写入半星评分、独立更新收藏、清除评分 | 只读 `1103`、空更新/非法值 `1001`、条目不存在 `1200` |
| POST | `/api/v1/items/lookup` | 路径、provider IDs、编码批量命中，保持顺序并返回 missing | 空请求/字段非法 `1001`、超过 200 项 `1002` |
| POST | `/api/v1/playback/report` | start/progress/ping/stop、推荐播放归因与去重、用户位置同步、转码触达 | 只读 `1103`、归因参数不匹配 `1001`、会话缺失 `1200`、位置越界 `1002` |
| GET | `/api/v1/recommendations/attributions` | 读取推荐播放归因、附带个人评分 | 用户不存在 `1001`、limit 越界 `1002` |
| GET / POST | `/api/v1/recommendations/feedback` 与 `/rebuild` | 曝光累加、候选接受率与种子点击率重建、排序与回读 | 重建失败 `1900`、limit 越界 `1002` |
| GET | `/api/v1/movies`（星级筛选） | `rating`/`min_rating`/`max_rating`、未评分排除、`sort=rating` | 非半星或越界 `1001` |
| GET | `/api/v1/items/{id}/similar`（星级通道） | `user_id`、`rating_weight`/`feedback_weight`、候选星级筛选、曝光记录 | 权重越界 `1002`、用户不存在 `1001` |
| GET | `/api/v1/items/{id}/subtitles/{index}` 与 Jellyfin 字幕路由 | 真实内嵌文本转 WebVTT、PGS 原样提取为 SUP、外挂转换 | 非字幕轨道 `1610`、输出格式不匹配 |
| GET | 原生和 Jellyfin HLS | 绝对音轨号映射、同会话双声道切换单声道 | 非音频轨道 `1001`、旧音轨的分片 404 |
| GET / DELETE | `/api/v1/playback/cache` | 查看磁盘占用、清除过期缓存、清理后继续读取活动分片 | 只读令牌不能清理 `1103` |
| GET | `/api/v1/overview` | 记录原生与 Jellyfin 协商次数和平均耗时 | 无协商时返回零值 |
| GET | `/api/v1/people` | 列表、关键词、分页 | 非法 limit `1001`、非法游标 `1006` |
| GET | `/api/v1/people/rankings` | 播放次数/分钟/小时、影片数量、自定义权重、汇总与分页 | 非法参数 `1001`、越界/零权重 `1002`、`offset+page` 冲突 `1007`、方法不允许 `1008`、缺令牌 `1100` |
| GET | `/api/v1/people/{id}` | 详情 | 不存在 `1200` |
| GET | `/api/v1/people/{id}/items` | 跨库作品集、合法 limit 1/200 | 人物不存在 `1200`、非法或越界 limit `1001` |
| GET | `/api/v1/people/{id}/related` | 合作演员、相似人物、合法 limit 1/200 | 不存在 `1200`、非法或越界 limit `1001` |
| GET | `/api/v1/people/{id}/images/{type}` | 原图与 `maxWidth`/`maxHeight` 降采样、`304` | 无图片/人物不存在 404、非法尺寸 `1001`/`1002` |
| POST | `/api/v1/search/by-image` | JSON Base64 与 raw `image/*` 搜片、多库过滤、越界处理 | 坏图 `1001`、超限 `1002`/`1005`、错误类型 `1004` |
| POST | `/api/v1/items/{id}/prewarm` | 空体与 JSON 参数预热、返回偏移与缩略图状态 | 不存在 `1600`、未知字段 `1003` |
| GET | `/api/v1/items/{id}/keyframes` | 返回关键帧毫秒数组或 non-MP4 `unavailable` | 不存在 `1600` |
| GET | `/api/v1/genres`、`tags`、`studios`、`years` | 取值与计数 | 无索引 500 `1900` |
| GET | `/api/v1/changes` | `after_revision` 精确增量、`since` 兼容 | 非法游标 `1001` |
| GET | `/api/v1/incomplete` | 缺失字段清单 | 非法 limit `1001` |

## 相似检索与分析

| 场景 | 期望 | 覆盖 |
|---|---|---|
| 相似条目 | HTTP 200 / `code=0`，返回 `item` 与 `items` | script + unit |
| 无特征回退 | 使用标签、题材、演员、系列、工作室计算相似度 | unit |
| 分析状态（启用） | HTTP 200 / `enabled:true`、`feature_version`、队列与特征统计 | script + unit |
| 分析状态（未启用） | HTTP 200 / `enabled:false`，仅返回特征版本 | unit |
| 分析状态（存储故障） | HTTP 500 / `1900` | unit |
| 入队去重与队列满 | 重复 ID 不重复入队，满队列回滚标记 | unit |
| 补跑与恢复 | 缺失/过期特征入队；持久化任务恢复 | unit |
| 单条分析成功/失败/跳过 | 成功写特征并发 `analysis.finished`；失败记录重试并发 `analysis.failed`；有效特征不重算 | unit |
| 取消与陈旧指纹 | 取消不记失败；提取期间指纹变化时丢弃结果并删除任务 | unit |
| 外部特征变化 | 统计变化触发索引重载，未变化不触发 | unit |
| `vfast analyze` | 选择/排序/limit/library/force、部分失败、全失败、取消与初始化失败 | cmd unit |

## 事件与服务状态

| 方法 | 路径 | 成功覆盖 | 错误覆盖 |
|---|---|---|---|
| GET | `/health` | 存活、条目数、最后扫描时间 | 无 |
| GET | `/api/v1/status` | 版本、运行时长、索引版本、类型分布 | 无索引时降级 |
| GET | `/api/v1/metrics` | 请求统计、P50/P95/P99 分位、Top 路由、缓存与内存指标 | 未认证 `1100` |
| GET | `/api/v1/events` | 实时 `scan.progress` / `scan.finished` / `user_data.changed`、`Last-Event-ID` 重放、心跳 | 未认证 `1100` |
| GET | `/api/v1/openapi.json` | OpenAPI 3.1，包含原生与 Jellyfin 兼容路径 | 未认证 `1100` |
| GET | `/api/v1/api-docs` | 原生与 Jellyfin 分组路由清单 | 未认证 `1100` |

## 访问令牌

| 方法 | 路径 | 成功覆盖 | 错误覆盖 |
|---|---|---|---|
| GET | `/api/v1/tokens` | 空列表、有效/已吊销记录、按创建时间倒序 | 未认证 `1100`、只读或读写 `1103`、仅 `api_key` 401 |
| POST | `/api/v1/tokens` | 三种令牌权限、名称去除首尾空格、明文只返回一次 | 读写 `1103`、非法名称/角色 `1001`、非法 JSON `1003`、错误 Content-Type `1004`、超限 `1005` |
| DELETE | `/api/v1/tokens/{id}` | 立即失效、重复吊销幂等、列表显示 `revoked_at` | 不存在 `1200`、未认证 `1100`、只读或读写 `1103` |
| 多接口 | 读写令牌 | 修改运行期和媒体库设置、发起扫描与分析补跑、重启后仍有效 | 写入时仅传 `api_key` 返回 `1100`；吊销后返回 `1101` |

## 已知缺口（尚未实现或未覆盖）

- 独立媒体库资源的 `POST/PATCH /api/v1/libraries` 与根目录增删。
- 特定 NAS 的硬件转码能力需要部署环境验收。
- 图片拉取已支持 `maxWidth`/`maxHeight` 缩放；人物图片仍只返回原图。
- SSE 事件里的 `item.changed`。

## Jellyfin 兼容层

`scripts/api-test.sh` 启动真实二进制并覆盖以下成功路径：

- `X-Emby-Token` / `?api_key=`、`/Users/AuthenticateByName`、`/Users/Me`
- `System/Info`、`System/Configuration`、`Users`、`UserViews`、10.8 Views、`Library/MediaFolders`
- `Items` 搜索/筛选/排序/UserId、`EnableImages`/`EnableUserData` 裁剪、详情、10.8 用户详情、Similar、Ancestors、Filters
- 剧集发现、两季浏览、同集多个版本合并与无效季 ID
- 创建和登录本地用户、读写密钥使用导入账号，以及拒绝跨账号会话写入
- `Persons`、`Persons/{name}`、`Studios`、条目图片与人物图片错误分支
- `UserData` 读取/写入、收藏/取消、已看/取消、Resume、播放次数幂等
- `PlaybackInfo`、`Videos/{id}/stream` Range 206、`Sessions/Playing`、Progress、Ping、Stopped、Sessions
- 影片多版本播放协商、选择指定版本读取视频、未知版本返回 404
- `ScheduledTasks` 列表/状态/运行/完成、`Videos/ActiveEncodings`
- `POST /Items/{id}` 元数据写回并核验 NFO、Base64 图片上传、`DELETE /Items/{id}` 真实删除临时媒体

进程内单测另覆盖：错误 Token、无 UserId 的用户筛选、非法认证体、缺失条目、
非法图片 Base64、播放会话缺失、自动图片类型、计划和用户数据存储迁移。
