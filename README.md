# vfast

高性能媒体文件管理与元数据服务，用来替代 Jellyfin 的影片/演员管理部分。
单二进制、单进程、扫描器唯一写者、查询走全内存索引。

设计文档在 `docs/`：

- `docs/DESIGN.md` —— 架构、数据模型、扫描管线、播放方案
- `docs/REQUIREMENTS.md` —— 功能清单与迁移清单
- `docs/API.md` —— 统一响应、错误码、SSE 事件契约
- `docs/API_REFERENCE.md` —— 当前 HTTP 接口、参数与响应参考

## 当前进度（P1 纵切）

已实现：

- 多库 / 多根目录配置与校验（根目录不允许嵌套）
- 并行目录遍历、隐藏目录剪枝
- Jellyfin `movie.nfo` 解析与确定性写出、JSON sidecar（schema_version=1）
- 条目指纹（媒体 + sidecar + 图片的 size/mtime）与增量入库
- SQLite `catalog.db` 持久层与完整 schema（含身份合并、计划、审计表）
- 全内存查询索引：多库/类型/年份/类型标签/演员/关键词筛选，名称/年份/加入时间排序
- 基于条目 ID 的游标分页（索引重建后仍可用）
- 零模型视频相似：采样帧 pHash、低层视觉、镜头节奏、音频特征，`analysis.db` 持久化
- 相似影片（内容优先 + 标签/题材 + 低权重演员）、相似演员、复合查询
- 原生 `/api/v1/*`：条目、人物、聚合维度、变更、待补刮、图片、扫描任务
- Jellyfin 兼容根路径：覆盖 AV Scrape 实际调用的系统、用户、媒体库、条目、人物、
  图片、用户数据、收藏/已看、播放会话、直放流、计划任务、元数据写回与删除
- `users.db` 持久化兼容用户、Token、播放进度、收藏、已看、播放次数、会话与行为事件
- 管理页「接口文档」、OpenAPI 3.1 与行为统计（收藏/已看/续播/播放次数/活动会话）
- SSE 事件推送（扫描进度/结束/失败，保留最近 1000 条供重连）
- 只读、读写、管理员三种访问令牌权限
- 管理员页面签发随机访问令牌、查看列表与立即吊销；数据库只保存 SHA-256 哈希

尚未实现（按路线图排期）：

- 剧集/季/分集与多版本合并（当前一个视频文件 = 一个条目）
- sidecar 自动回写与写入记账（当前只读解析，不写 NFO）
- 文件维护计划（`/api/v1/plans`）
- HLS/remux 与硬件转码、字幕（直放与播放会话已可用）
- 图片缩放（当前按原图返回，支持 ETag/304）
- Jellyfin 数据迁移程序（P3）

## 快速开始

```bash
cd /Users/mac/codes/go/vfast
cp config.example.json config.json
# 修改 config.json 里的 roots 与 tokens
go run ./cmd/vfast -config config.json
```

首次启动后触发扫描：

```bash
curl -X POST http://127.0.0.1:8090/api/v1/scan \
  -H 'Authorization: Bearer dev-admin-token' \
  -H 'Content-Type: application/json' \
  -d '{}'
```

首次接入后补跑存量视频特征：

```bash
go run ./cmd/vfast analyze -config config.json
```

只分析指定库或限制数量：

```bash
go run ./cmd/vfast analyze -config config.json -library japan -limit 500
```

查询条目：

```bash
curl 'http://127.0.0.1:8090/api/v1/items?limit=20&sort=added&order=desc' \
  -H 'Authorization: Bearer dev-read-token'
```

## 配置

浏览器打开 `/admin`，输入读写或管理员令牌后进入「媒体库」。可新建或编辑媒体库，并通过「添加路径」把多个卷或 NAS 挂载目录归到同一个库。例如「日本」可以同时扫描 `/volume1/media/japan` 和 `/volume2/archive/japan`。填写 vfast 服务所在机器可访问的绝对目录，保存后点「扫描此库」即可更新索引。

控制台保存的媒体库配置写入 `data_dir/libraries.json`，即时生效并在重启后保留。同一 ID 的网页设置覆盖 `config.json` 中的基础定义。停用媒体库会停止后续扫描，已有索引会保留。

`config.example.json` 是完整示例。关键项：

| 字段 | 说明 |
|---|---|
| `listen` | HTTP 监听地址，默认只绑定回环 |
| `data_dir` | `catalog.db` 与运行时数据目录，必须放本地卷 |
| `tokens.read` | 只读凭据 |
| `tokens.admin` | 管理员凭据（设置、媒体库管理和扫描） |
| `libraries[].roots` | 绝对路径；同一库可跨卷，根目录之间不能嵌套 |
| `sidecar.primary` | 权威输入格式：`nfo` 或 `json` |
| `sidecar.emit` | 后续自动写出的格式列表 |
| `scan.workers` | 扫描解析并发度 |
| `analysis.auto_new` | 扫描发现新增/变化后自动入队分析，默认 true |
| `analysis.backfill_on_start` | 启动时补跑缺失/过期特征，默认 false |
| `analysis.workers` | 分析并发，NAS 建议 1 |
| `analysis.frames` | 每部片粗索引采样帧数，默认 8 |
| `analysis.width/height` | 采样帧尺寸，默认 96×96 |
| `analysis.ffmpeg/ffprobe` | 外部可执行文件路径 |
| `analysis.timeout_seconds` | 单条 ffmpeg/ffprobe 命令超时 |

## API

统一响应：

```json
{ "code": 0, "data": {}, "message": "ok" }
```

认证：`Authorization: Bearer <token>`，播放类取流也接受 `?api_key=<token>`。

| 方法 | 路径 | 权限 |
|---|---|---|
| GET | `/health` | 无 |
| GET | `/api/v1/status` | 只读 |
| GET | `/api/v1/libraries` | 只读 |
| GET | `/api/v1/libraries/{id}/stats` | 只读 |
| GET | `/api/v1/library-settings` | 读写或管理员 Bearer |
| PUT | `/api/v1/library-settings/{id}` | 读写或管理员 Bearer |
| DELETE | `/api/v1/library-settings/{id}` | 读写或管理员 Bearer，删除配置与派生索引 |
| POST | `/api/v1/scan` | 读写或管理员 |
| GET | `/api/v1/scan/{taskId}` | 只读 |
| GET | `/api/v1/items` | 只读 |
| GET | `/api/v1/items/{id}` | 只读 |
| GET | `/api/v1/items/{id}/related` | 只读 |
| GET | `/api/v1/items/{id}/similar` | 只读，返回分数与相似原因 |
| GET | `/api/v1/items/{id}/images/{type}` | 只读 |
| GET | `/api/v1/analysis/status` | 只读，分析任务与特征数量 |
| GET | `/api/v1/people` | 只读 |
| GET | `/api/v1/people/{id}` | 只读 |
| GET | `/api/v1/people/{id}/items` | 只读 |
| GET | `/api/v1/people/{id}/related` | 只读 |
| GET | `/api/v1/people/{id}/images/{type}` | 只读 |
| GET | `/api/v1/genres`、`tags`、`studios`、`years` | 只读 |
| GET | `/api/v1/changes?since=<unix>` | 只读 |
| GET | `/api/v1/incomplete` | 只读 |
| GET | `/api/v1/api-docs` | 只读，管理页接口文档清单 |
| GET | `/api/v1/openapi.json` | 只读，OpenAPI 3.1 |
| GET | `/api/v1/events` | 只读 |
| GET | `/api/v1/tokens` | 管理员，列出已签发令牌 |
| POST | `/api/v1/tokens` | 管理员，生成只读、读写或管理员令牌 |
| DELETE | `/api/v1/tokens/{id}` | 管理员，吊销令牌 |

条目列表参数：`library`、`type`、`year`、`genre`、`tag`、`studio`、`person`、`q`、
`sort`（name/added/year）、`order`（asc/desc）、`limit`、`cursor`、`with_total=true`。
多值参数用逗号分隔。

Jellyfin 兼容接口挂在根路径（如 `/System/Info`、`/Items`、`/Users`、`/Sessions`、
`/ScheduledTasks`），接受 `X-Emby-Token`、Bearer 或 `?api_key=`，返回 Jellyfin DTO。
完整清单和 10.8/10.9+ 双路径见 `docs/API_REFERENCE.md`，也可直接在管理页
「接口文档」中搜索并复制 curl。

## 管理页面

访问 `http://127.0.0.1:8090/admin` 并输入读写或管理员令牌。页面可以配置媒体库、自动分析、采样参数和相似度权重，也可以立即扫描或补跑。使用管理员令牌连接后，还可以在「访问令牌」中签发只读、读写或管理员令牌、查看列表和吊销凭据。明文只在生成时显示一次。「接口文档」页按原生/Jellyfin 分组展示路由、权限、参数与响应，并支持搜索和复制 curl。

扫描与补跑各自支持固定间隔或每天指定时间，默认关闭。按服务器本地时区计算，服务停机期间错过的任务不会补执行。页面显示调度器最近一次触发的结果与下次触发时间。

页面设置保存在 `data_dir/settings.json`，媒体库配置保存在 `data_dir/libraries.json`，签发令牌保存在 `data_dir/users.db`。保存设置后，权重、自动分析和调度立即生效，采样参数用于后续任务。分析并发在重启后生效。`config.json` 提供预设引导令牌以及监听地址和 FFmpeg 工具路径。预设令牌不会出现在令牌列表里。

## 开发

```bash
./scripts/test.sh    # 单元测试 + 覆盖率门槛 + race + 真实 API 测试
./scripts/api-test.sh # 只跑真实 HTTP API 测试（默认端口 18091）
go vet ./...
go build ./cmd/vfast
```

测试要求见 `AGENTS.md`：每次改动必须跑真实 API 测试，`internal` + `cmd`
总覆盖率不得低于 90%，且改动包的覆盖率不得下降。

接口测试矩阵见 [`docs/API_TEST_MATRIX.md`](docs/API_TEST_MATRIX.md)，包含每个端点的
成功/失败覆盖与已知缺口。

当前覆盖率（`go test -cover ./internal/... ./cmd/...`，2026-12-02）：

| 包 | 覆盖率 |
|---|---|
| `internal/api` | 93.3% |
| `internal/catalog` | 89.9% |
| `internal/config` | 97.9% |
| `internal/feature` | 93.6% |
| `internal/featurestore` | 93.0% |
| `internal/index` | 90.6% |
| `internal/model` | 100% |
| `internal/scanner` | 90.6% |
| `internal/settings` | 93.4% |
| `internal/sidecar` | 96.3% |
| `internal/tokenstore` | 91.3% |
| `cmd/vfast` | 94.0% |
| 合计 | 92.8% |

`cmd/vfast` 的启动、停机、配置失败、监听冲突与扫描失败路径由
`run(ctx, args, stdout, stderr)` 单测覆盖；真实二进制另由 `scripts/api-test.sh` 验证。

仓库约定：

- 扫描器是 `catalog.db` 的唯一写者；API 对元数据只读。
- 零模型特征写入独立的 `analysis.db`，丢失后可由 `vfast analyze` 重建。
- 随机令牌只在创建响应中返回明文，`users.db` 只保存 SHA-256 哈希与展示前缀。
- 对外 ID 统一为 32 位十六进制，由规范化路径（NFC）派生。
- 游标是不透明字符串，内容是 `base64({sort,key,id,version})`，不要基于数组下标翻页。
- 错误码是稳定契约，见 `docs/API.md`；新增错误码按分段追加。
