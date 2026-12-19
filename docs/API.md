# vfast API 契约

状态：讨论稿 v0.1 · 日期：2026-12-02
配套文档：[设计方案](DESIGN.md) · [功能清单](REQUIREMENTS.md)

---

## 1. 统一响应格式

所有接口（原生、运维、文件维护）返回同一个信封，恒定三个字段：

```json
{
  "code": 0,
  "data": { },
  "message": "ok"
}
```

| 字段 | 类型 | 说明 |
|---|---|---|
| `code` | int | `0` 表示成功，非 0 表示失败。**这是程序唯一应依赖的判定依据** |
| `data` | object \| array \| null | 业务数据。失败时通常为 `null`，但可携带结构化细节 |
| `message` | string | 人类可读描述。成功时固定为 `"ok"`；失败时是一句话说明 |

### 1.1 约定

1. **HTTP 状态码与 code 语义对齐**：code 非 0 时，HTTP 状态码取该 code 所属的
   语义类别（4xx / 5xx）。客户端做粗粒度判断用 HTTP 状态码，
   做细粒度判断用 `code`。
2. **code 是稳定契约**：一旦发布不再改变含义。废弃的 code 保留并标注，
   不复用。
3. **message 不参与逻辑判断**：文案可能调整、可能本地化。
4. **失败时 data 可携带细节**：例如 `{"path": "...", "reason": "path_escape"}`，
   便于调用方定位问题而不必解析文案。
5. **列表接口的 data 统一形状**：

```json
{
  "items": [ ],
  "next_cursor": "eyJ...",
  "total": 12345
}
```

`total` 可选：默认不计算（省一次全表计数），传 `with_total=true` 才返回。

### 1.2 部分成功

批量或长耗时操作可能"整体成功、局部失败"。此时：

```json
{
  "code": 0,
  "data": {
    "items": [ ],
    "warnings": [
      { "code": 1309, "message": "文件不可读，已跳过", "path": "/volume1/x.mkv" }
    ]
  },
  "message": "ok"
}
```

顶层 `code` 表达"请求是否被成功处理"，局部问题放在 `data.warnings`，
每条 warning 自带一个 code。调用方既能统一处理，也能逐条细看。

---

## 2. 错误码分段

| 段 | 范围 | 分类 | HTTP |
|---|---|---|---|
| 成功 | `0` | 成功 | 2xx |
| 请求 | `1000–1099` | 请求与参数 | 400 / 405 / 413 / 415 |
| 认证 | `1100–1199` | 认证与授权 | 401 / 403 |
| 资源 | `1200–1299` | 资源与状态 | 404 / 409 / 423 / 429 / 503 |
| 扫描 | `1300–1399` | 扫描与目录 | 400 / 404 / 409 / 504 |
| 文件维护 | `1400–1499` | 计划与文件操作 | 400 / 403 / 404 / 405 / 409 / 507 |
| 播放 | `1600–1699` | 播放与转码 | 404 / 406 / 409 / 429 / 503 / 504 |
| 媒体库 | `1700–1799` | 库与 sidecar | 409 / 415 / 422 / 500 |
| 存储 | `1800–1899` | 存储与备份 | 500 / 503 / 507 |
| 内部 | `1900–1999` | 内部错误 | 500 / 501 / 503 / 504 |

`1500–1599` 预留给未来的"推荐与检索"类接口。

---

## 3. 请求与参数（1000–1099）

| code | message | 含义 | HTTP |
|---|---|---|---|
| 1000 | 缺少必填参数 | 必填参数缺失或为空 | 400 |
| 1001 | 参数格式非法 | 参数存在但无法解析为期望类型 | 400 |
| 1002 | 参数超出允许范围 | 数值越界（如 limit、offset、maxWidth） | 400 |
| 1003 | 请求体不是合法 JSON | 无法解析请求体 | 400 |
| 1004 | 不支持的 Content-Type | 只接受 `application/json`（文件上传除外） | 415 |
| 1005 | 请求体过大 | 超过配置的上限 | 413 |
| 1006 | 游标无效 | 游标无法解码或格式不符 | 400 |
| 1007 | 分页参数冲突 | 同时传了互斥的分页参数 | 400 |
| 1008 | 方法不被允许 | 路径存在但方法不匹配 | 405 |
| 1009 | 批量请求超过单次上限 | 一次请求的条目数超限 | 413 |
| 1010 | 未知查询参数 | 开启了严格模式，出现未识别的参数 | 400 |
| 1011 | 版本冲突 | 请求携带的版本与当前资源版本不一致 | 412 |
| 1012 | 缺少幂等键 | 该写操作要求提供 `Idempotency-Key` | 400 |
| 1013 | 幂等键冲突 | 相同幂等键对应了不同的请求体 | 409 |

---

## 4. 认证与授权（1100–1199）

| code | message | 含义 | HTTP |
|---|---|---|---|
| 1100 | 未提供认证凭据 | 缺少 token | 401 |
| 1101 | 凭据无效 | token 不存在或已吊销 | 401 |
| 1102 | 凭据已过期 | token 超过有效期 | 401 |
| 1103 | 权限不足 | 需要管理员权限，持有的是只读凭据 | 403 |
| 1104 | 用户名或密码错误 | 登录失败 | 401 |
| 1105 | 来源地址不被允许 | IP 不在允许列表 | 403 |
| 1106 | 请求过于频繁 | 触发限流 | 429 |
| 1107 | 账号被锁定 | 多次失败后锁定 | 403 |

---

## 5. 资源与状态（1200–1299）

| code | message | 含义 | HTTP |
|---|---|---|---|
| 1200 | 资源不存在 | 条目、人物、任务等按 ID 查不到 | 404 |
| 1201 | 资源已存在 | 同 ID / 同名资源重复创建 | 409 |
| 1202 | 当前状态不允许该操作 | 资源状态机不允许（如对已完成的计划再次执行） | 409 |
| 1203 | 资源被引用，无法删除 | 存在依赖关系 | 409 |
| 1204 | 资源已锁定 | 正被其他操作占用 | 423 |
| 1205 | 超出配额 | 存储空间、条目数、并发数超限 | 429 |
| 1206 | 依赖服务不可用 | 外部依赖（ffmpeg 等）不可用 | 503 |

---

## 6. 扫描与目录（1300–1399）

| code | message | 含义 | HTTP |
|---|---|---|---|
| 1300 | 扫描任务不存在 | task_id 查不到 | 404 |
| 1301 | 扫描已在进行中 | 同一库不允许并发扫描 | 409 |
| 1302 | 扫描已取消 | 任务被取消 | 409 |
| 1303 | 扫描失败 | 扫描过程异常终止 | 500 |
| 1304 | 目录路径不可访问 | 根目录不存在或无权限 | 400 |
| 1305 | 根目录嵌套冲突 | 新增的根目录被另一个根目录包含 | 409 |
| 1306 | 根目录重叠 | 同一路径已被登记 | 409 |
| 1307 | 扫描超时 | 超过配置的单次扫描时限 | 504 |
| 1308 | 文件不可读，已跳过 | 单个文件读取失败（出现在 warnings 中） | — |
| 1309 | 文件已被外部修改 | 扫描期间文件发生变化，本轮放弃处理 | 409 |
| 1310 | 条目身份冲突 | 疑似同一实体的两个条目无法自动合并 | 409 |
| 1311 | 媒体库为空 | 库内没有任何可识别的媒体 | 200（正常空结果） |

---

## 7. 文件维护（1400–1499）

| code | message | 含义 | HTTP |
|---|---|---|---|
| 1400 | 计划不存在 | plan_id 查不到 | 404 |
| 1401 | 计划状态不允许执行 | 计划不在可执行状态 | 409 |
| 1402 | 步骤不存在 | step_id 查不到 | 404 |
| 1403 | 步骤执行失败 | 执行过程中出错 | 500 |
| 1404 | 目标路径超出媒体库范围 | 路径穿越或软链逃逸 | 400 |
| 1405 | 目标命中保护区 | 命中 protected_patterns | 403 |
| 1406 | 目标已存在同名条目 | 命名冲突 | 409 |
| 1407 | 目标磁盘空间不足 | 跨卷移动所需空间不够 | 507 |
| 1408 | 删除被拒绝 | 目标不在允许清理的白名单内 | 403 |
| 1409 | 源文件不存在 | 操作开始前源已消失 | 404 |
| 1410 | 源文件已被修改 | 执行时源文件与计划时不一致 | 409 |
| 1411 | 跨卷移动不被允许 | 当前策略禁止跨卷 | 403 |
| 1412 | 步骤被跳过 | 该步骤因前置条件不满足而跳过（出现在步骤结果中） | — |
| 1413 | 计划部分执行 | 部分步骤成功部分失败 | 207 |
| 1414 | 文件被占用，无法操作 | 目标文件正在被播放或被其他进程占用 | 409 |
| 1415 | 计划已全部完成 | 重复执行时的幂等响应 | 200 |

---

## 8. 播放与转码（1600–1699）

| code | message | 含义 | HTTP |
|---|---|---|---|
| 1600 | 媒体不存在 | 条目 ID 查不到 | 404 |
| 1601 | 媒体源不存在 | MediaSourceId 查不到 | 404 |
| 1602 | 没有可播放的媒体源 | 条目存在但无媒体文件 | 409 |
| 1603 | 转码器不可用 | ffmpeg 未安装或不可执行 | 503 |
| 1604 | 转码会话不存在 | session_id 查不到 | 404 |
| 1605 | 转码并发已达上限 | 同时转码数超限 | 429 |
| 1606 | 转码失败 | ffmpeg 异常退出 | 500 |
| 1607 | 转码超时 | 超过单次转码时长上限 | 504 |
| 1608 | 客户端能力不足且不允许转码 | 协商失败且客户端声明 allow_transcode=false | 406 |
| 1609 | 硬件加速不可用 | `/dev/dri` 不可访问或不含 QSV/VAAPI | 503 |
| 1610 | 字幕轨不存在 | 字幕索引越界 | 404 |
| 1611 | 字幕转换失败 | SRT/ASS 转 WebVTT 出错 | 500 |
| 1612 | Range 请求不合法 | Range 头无法满足 | 416 |
| 1613 | 播放会话已结束 | 会话被回收 | 404 |
| 1614 | 直放不受支持 | 容器与编码组合无法直放，且未生成转码 | 406 |

---

## 9. 媒体库与 sidecar（1700–1799）

| code | message | 含义 | HTTP |
|---|---|---|---|
| 1700 | 媒体库不存在 | library_id 查不到 | 404 |
| 1701 | 媒体库已存在 | 同名或同路径的库已登记 | 409 |
| 1702 | 根目录不存在 | 从库中移除一个未登记的根目录 | 404 |
| 1703 | sidecar 解析失败 | XML/JSON 无法解析 | 422 |
| 1704 | sidecar 格式不支持 | 扩展名不是受支持的格式 | 415 |
| 1705 | sidecar 版本不支持 | schema_version 超出支持范围 | 422 |
| 1706 | sidecar 往返不一致 | 规范化后语义发生变化（写入前被拦截） | 500 |
| 1707 | 未配置权威格式 | primary 未设置 | 500 |
| 1708 | sidecar 写入失败 | 磁盘写入错误 | 500 |
| 1709 | sidecar 缺少必要字段 | 主键性字段缺失（如 title） | 422 |

---

## 10. 存储与备份（1800–1899）

| code | message | 含义 | HTTP |
|---|---|---|---|
| 1800 | 数据库不可用 | 无法打开或连接 | 503 |
| 1801 | 数据库忙 | 写锁等待超时 | 503 |
| 1802 | 数据库损坏 | 完整性检查失败 | 500 |
| 1803 | 数据库版本不支持 | 需要执行 schema 迁移 | 500 |
| 1804 | 磁盘空间不足 | 写入时空间耗尽 | 507 |
| 1805 | 存储写入失败 | IO 错误 | 500 |
| 1806 | 备份失败 | 备份任务出错 | 500 |
| 1807 | 备份目标不可写 | 目标目录不存在或无权限 | 500 |
| 1808 | 校验失败 | 备份产出后校验未通过 | 500 |
| 1810 | 读取 Jellyfin 历史失败 | 外部服务不可达、认证失败或返回数据无效 | 502 |

---

## 11. 内部错误（1900–1999）

| code | message | 含义 | HTTP |
|---|---|---|---|
| 1900 | 内部错误 | 未归类的服务端错误 | 500 |
| 1901 | 未预期的异常 | panic 被兜底捕获 | 500 |
| 1902 | 操作超时 | 通用超时 | 504 |
| 1903 | 依赖不可用 | 内部依赖故障 | 503 |
| 1904 | 功能尚未实现 | 占位端点 | 501 |
| 1905 | 接口已废弃 | 保留但不再使用 | 410 |

---

## 12. 认证方式

```text
Authorization: Bearer <token>
```

也接受查询参数 `api_key`（便于播放器、ffmpeg 直接取流）。

Jellyfin 兼容根路径额外接受 `X-Emby-Token`，并接受
`/Users/AuthenticateByName` 签发的用户 Token。兼容接口返回 Jellyfin 原始 DTO，
不套用 `{code,data,message}` 信封；完整路由见
[`API_REFERENCE.md`](API_REFERENCE.md#jellyfin-兼容接口)。

令牌权限：

| 凭据 | 权限 |
|---|---|
| 只读 `read` | 查询类接口 |
| 读写 `write` | 只读权限，以及媒体库、运行期设置、扫描和分析补跑 |
| 管理员 `admin` | 读写权限，以及访问令牌的签发、查询和吊销 |

凭据通过管理接口签发与吊销；吊销立即生效（内存中的凭据表 + 持久化）。

当前管理接口：

| 方法 | 路径 | 权限 | 说明 |
|---|---|---|---|
| GET | `/api/v1/tokens` | admin Bearer | 列出已签发令牌（不含明文和哈希） |
| POST | `/api/v1/tokens` | admin Bearer | 生成 256 位随机令牌并返回完整明文 |
| GET | `/api/v1/tokens/{id}/secret` | admin Bearer | 按需读取有效令牌的完整明文，用于管理页复制 |
| DELETE | `/api/v1/tokens/{id}` | admin Bearer | 立即吊销；重复调用幂等 |
| DELETE | `/api/v1/library-settings/{id}` | write 或 admin Bearer | 删除媒体库及派生索引，保留磁盘文件 |
| GET | `/api/v1/api-docs` | read | 返回原生与兼容接口的 HTTP 方法、请求头、参数、媒体类型、响应状态码和示例 |
| GET | `/api/v1/openapi.json` | read | OpenAPI 3.1 文档 |

签发令牌没有有效期，可长期使用；完整明文使用本地 `0600` 密钥加密后保存在
`users.db`，列表只返回 `can_copy` 和掩码前缀。只有仍有效的新令牌能通过
`GET /api/v1/tokens/{id}/secret` 再次复制；已吊销令牌返回 `1202`，旧版本仅保存哈希的
令牌无法恢复明文，返回 `1202` 并提示重新签发。`config.json` 中的预设令牌是引导凭据，
不进入管理列表。`1102` 保留给未来的过期策略。

---

## 13. 事件推送（Server-Sent Events）

`GET /api/v1/events` 保持长连接，事件类型：

| 事件 | data | 触发时机 |
|---|---|---|
| `scan.progress` | `{ task_id, library_id, phase, processed, total, percent }` | 扫描进行中，`percent` 为 0–100 的整体进度；全库扫描的 `library_id` 为空 |
| `scan.finished` | `{ task_id, library_id, added, updated, removed, skipped, elapsed_ms }` | 扫描结束 |
| `scan.failed` | `{ task_id, code, message }` | 扫描失败 |
| `item.changed` | `{ item_id, kind }` | 条目元数据变化 |
| `plan.progress` | `{ plan_id, done, total }` | 文件维护执行中 |
| `plan.finished` | `{ plan_id, code, succeeded, failed, skipped }` | 文件维护结束 |

事件里的 `code` 与本表同一套语义。

断线重连由客户端用 `Last-Event-ID` 恢复；服务端保留最近 1000 条事件用于重放。

---

## 14. 相似检索

`GET /api/v1/items/{id}/similar?limit=20` 返回按内容优先排序的相似条目。
`limit` 默认 20，最大 200；非法值返回 `1001`，条目不存在返回 `1200`。

可传 `library_id` 指定一个候选媒体库，例如 `GET /api/v1/items/{id}/similar?library_id=movies&limit=20`。服务端仅在该库内选取和排序候选，原条目可以来自其他库。省略 `library_id` 或传空值时搜索整个索引。媒体库不存在时返回 HTTP 404 和错误码 `1700`。指定库没有候选时，`data.items` 为 `[]`。

```json
{
  "code": 0,
  "data": {
    "item": { "id": "..." },
    "items": [
      {
        "item": { "id": "..." },
        "recommendation": {
          "id": "<recommendation-id>",
          "source_item_id": "<seed-id>",
          "item_id": "<item-id>",
          "rank": 1
        },
        "score": 0.82,
        "visual_score": 0.94,
        "rhythm_score": 0.71,
        "audio_score": 0.63,
        "tag_score": 0.55,
        "genre_score": 0.48,
        "cast_score": 0.12,
        "duplicate": false,
        "reasons": ["标签: outdoor", "同系列"]
      }
    ]
  },
  "message": "ok"
}
```

分数是候选集内各通道百分位加权后的结果，不应跨不同查询直接比较。
`duplicate=true` 表示采样帧 pHash 命中近重复，优先排在普通相似之前。

从推荐入口开始播放时，把所选候选的 `recommendation` 原样加入 `POST /api/v1/playback/report` 的 `start` 请求。服务端随首次播放事件记录推荐来源和排序位置。同一次推荐响应中的候选共用 `recommendation.id`。

`GET /api/v1/analysis/status` 返回分析库状态：

```json
{
  "code": 0,
  "data": {
    "enabled": true,
    "feature_version": 1,
    "queued": 0,
    "pending": 12,
    "total": 8400,
    "ok": 8390,
    "failed": 10,
    "last_analyzed_at": 1760000000
  },
  "message": "ok"
}
```

事件流新增：

| 事件 | data | 触发时机 |
|---|---|---|
| `analysis.finished` | `{ item_id }` | 单条视频特征写入成功 |
| `analysis.failed` | `{ item_id, error }` | 单条视频特征提取失败 |

---

## 15. 个人评分与推荐归因

个人评分按用户保存，值为 `1`、`1.5` 至 `5` 的半星档位：

```http
PUT /api/v1/items/{id}/user-data
{"rating": 4.5}
```

`PUT /api/v1/movies/{id}` 接受同样的 `rating` 字段。传 `null` 清除评分，省略时保留原值。评分与 `is_favorite` 相互独立；影片自身的元数据评分仍读 `community_rating`。`GET /api/v1/movies` 在 `user_data.rating` 返回已评分值，未评分时省略该字段。

推荐归因：`GET /api/v1/items/{id}/similar` 的每个候选带一个 `recommendation` 对象（`id`、`source_item_id`、`item_id`、`rank`）。客户端从推荐入口播放时，把所选候选的 `recommendation` 原样放进播放 `start` 上报：

```json
{
  "event": "start",
  "play_session_id": "...",
  "item_id": "<被推荐的条目>",
  "recommendation": {
    "id": "<recommendation-id>",
    "source_item_id": "<种子条目>",
    "item_id": "<被推荐的条目>",
    "rank": 1
  }
}
```

`recommendation.item_id` 必须与本次播放条目一致，否则返回 400 / `1001`。归因与首次播放事件在同一事务落库，同一播放开始事件重试沿用首次记录。

`GET /api/v1/recommendations/attributions?user_id=<id>&limit=50` 可读取归因记录，每项含 `source_item_id`、`item_id`、`rank`、`at` 以及该条目的当前 `user_data` 与个人 `rating`。

### 星级通道与反馈权重

`/api/v1/items/{id}/similar` 支持两个默认关闭的可选通道：

- `rating`：当前用户个人星级，映射为 `(rating-1)/4`，未评分取中性 `0.5`。
- `feedback`：离线统计的候选接受率，没有数据时取中性 `0.5`。

权重写在运行设置的 `similarity.rating` / `similarity.feedback`（0–1），也可用查询参数 `rating_weight` / `feedback_weight` 单次覆盖。默认两者为 0，排序与旧版本完全一致。`user_id` 决定读取谁的星级；`rating`、`min_rating`、`max_rating` 可按星级筛选候选，启用后未评分候选被排除。

反馈数据链路：`/similar` 每次返回候选会累加曝光；播放 `start` 携带 `recommendation` 记录点击归因。调用 `POST /api/v1/recommendations/feedback/rebuild` 后生成候选接受率与种子点击率，`GET /api/v1/recommendations/feedback` 可读取。两者都使用 Laplace 平滑 `(clicks+1)/(impressions+2)`，避免小样本直接给出极端权重。


---

## 16. 推荐列表

推荐有两条线：按单个条目给出同类项（影片详情页），以及按用户的观看画像给出推荐（首页 / 观看记录分析）。两者都用运行设置 `similarity` 里的权重打分，都分页，都默认排除已看与在看的条目。

### 16.1 按条目推荐

`GET /api/v1/items/{id}/recommendations?limit=20`

以该条目为种子聚合口味，给同类候选排序。

| 参数 | 说明 |
|---|---|
| `user_id` | 读取谁的观看记录与个人星级；省略时使用默认用户。用户不存在返回 `1001`。 |
| `library_id` | 只在该媒体库内挑选候选；省略时搜索整个索引。媒体库不存在返回 `1700`。 |
| `include_watched` | 设为 `true` 时已看与在看的条目也可作为候选。 |
| `limit` | 单页返回数量 1–200，默认 20。 |
| `cursor` | 上一页的 `next_cursor`；游标无效返回 `1006`。 |
| `rating_weight` / `feedback_weight` | 单次覆盖星级、反馈通道权重，0–1。 |
| `track` | 设为 `false` 时不记录本次曝光。 |

条目不存在返回 `1200`。

```json
{
  "code": 0,
  "data": {
    "item": { "id": "..." },
    "items": [
      {
        "item": { "id": "..." },
        "recommendation": {
          "id": "<recommendation-id>",
          "source_item_id": "<当前条目>",
          "item_id": "<被推荐的条目>",
          "rank": 1
        },
        "score": 0.82,
        "visual_score": 0.94,
        "rhythm_score": 0.71,
        "audio_score": 0.63,
        "tag_score": 0.55,
        "genre_score": 0.48,
        "cast_score": 0.12,
        "rating_score": 0.5,
        "feedback_score": 0.5,
        "seed_matches": 1,
        "reasons": ["题材: 动作", "口味匹配已看影片: 1"]
      }
    ],
    "next_cursor": "<opaque-cursor>"
  },
  "message": "ok"
}
```

### 16.2 按观看画像推荐

`GET /api/v1/recommendations?limit=20`

把该用户已看完与收藏的影片聚合成口味画像，再给未看条目排序。

| 参数 | 说明 |
|---|---|
| `user_id` | 读取谁的观看记录；省略时使用默认用户。用户不存在返回 `1001`。 |
| `library_id` | 只在该媒体库内挑选候选；省略时搜索整个索引。媒体库不存在返回 `1700`。 |
| `seed_limit` | 参与画像的种子影片数量 1–200，默认 50。 |
| `include_watched` | 设为 `true` 时已看与在看的条目也可作为候选。 |
| `limit` | 单页返回数量 1–200，默认 20；`mode=daily` 时默认 16。 |
| `cursor` | 上一页的 `next_cursor`；游标无效返回 `1006`。 |
| `rating_weight` / `feedback_weight` | 单次覆盖星级、反馈通道权重，0–1。 |
| `track` | 设为 `false` 时不记录本次曝光。 |

```json
{
  "code": 0,
  "data": {
    "user_id": "...",
    "seed_count": 12,
    "seeds": [
      { "item": { "id": "..." }, "rating": 5, "weight": 0.6, "source": "watched" },
      { "item": { "id": "..." }, "weight": 1, "source": "favorite" }
    ],
    "items": [
      {
        "item": { "id": "..." },
        "recommendation": {
          "id": "<recommendation-id>",
          "source_item_id": "<与该候选最接近的已看影片>",
          "item_id": "<被推荐的条目>",
          "rank": 1
        },
        "score": 0.83,
        "seed_matches": 7,
        "reasons": ["题材: 动作", "共同演员: 张三", "口味匹配已看影片: 7"]
      }
    ],
    "next_cursor": "<opaque-cursor>"
  },
  "message": "ok"
}
```

### 16.3 推荐模式

`GET /api/v1/recommendations` 用 `mode` 切换场景：

| mode | 场景 | 说明 |
|---|---|---|
| `match`（默认） | 同口味 | 按已看完与收藏的影片聚合画像，给未看条目排序 |
| `diverse` | 换换口味 | 按与画像的**距离**排序，最不相关的排前面，避免推荐单一；此时 `score` 表示与口味的距离，越大越不相关 |
| `daily` | 今日推荐 | 在同口味候选池里按日期做确定性轮换：一天之内结果不变，第二天自动换一批 |
| `rewatch` | 重温提醒 | 已看完且评分高的条目；评分优先取个人星级，没有时用社区评分折算到 1–5，默认下限 `min_rating=4` |
| `watchlist` | 待看完 | 收藏里还没看完的条目，按观看进度降序，最近更新的靠前 |

`rewatch` 与 `watchlist` 用 `offset` + `limit` 分页，响应带 `total`；`match` 与 `diverse` 用游标分页，响应带 `next_cursor`。`daily` 用 `offset` + `limit` 分页，响应带 `total` 与 `day`。`rewatch` 与 `watchlist` 没有推荐来源条目，条目不带 `recommendation` 对象。

`diverse` 模式复用同一套画像打分：画像得分取反后作为距离，因此"完全不相关"的内容排在最前。口碑与新鲜度加权在两种模式下都生效，可以避免推出一批没有评分的新条目。

#### 今日推荐

`mode=daily` 服务“今日推荐”一行：默认返回 16 条，同一天多次请求得到同一批条目，第二天自动更新。

- 候选池先按口味画像排序，取前 32 条作为当天的名单；轮换偏移量由日期决定，因此不同日期会给出不同的顺序与组合。
- 当天的名单会落盘缓存（`recommendation_daily_cache`），当天又看了新影片或索引重建都不会重新洗牌；只有当天看掉的条目会被剔除。
- `limit` 默认 16（其它模式默认 20），只决定返回多少条，不会改变当天的名单；当天最多 32 条，用 `offset` + `limit` 可以继续往后取。
- 响应里的 `day` 是服务端的日期（`YYYY-MM-DD`），按服务进程所在时区计算；`total` 是当天剩余的条目总数。

```json
{
  "code": 0,
  "data": {
    "user_id": "...",
    "mode": "daily",
    "day": "2026-03-01",
    "seed_count": 12,
    "seeds": [{ "item": { "id": "..." }, "weight": 0.6, "source": "watched" }],
    "items": [
      {
        "item": { "id": "..." },
        "recommendation": {
          "id": "<recommendation-id>",
          "source_item_id": "<seed-id>",
          "item_id": "<item-id>",
          "rank": 1
        },
        "score": 0.83,
        "seed_matches": 7,
        "reasons": ["题材: 动作", "口味匹配已看影片: 7"]
      }
    ],
    "total": 32
  },
  "message": "ok"
}
```

### 16.4 系列续作

`GET /api/v1/items/{id}/series-recommendations?limit=20`

"看完这部看那部"：返回同一剧集的其它分集与同系列的其它作品。

```json
{
  "code": 0,
  "data": {
    "item": { "id": "..." },
    "series": "Trilogy",
    "episodes": [
      {
        "item": { "id": "..." },
        "recommendation": {
          "id": "<recommendation-id>",
          "source_item_id": "<当前条目>",
          "item_id": "<被推荐的条目>",
          "rank": 1
        },
        "reasons": ["同系列: Trilogy"]
      }
    ],
    "titles": []
  },
  "message": "ok"
}
```

分集按季号、集号排序（没有季号与集号的条目排在最前）；同系列作品按年份与名称排序。默认排除用户已看与在看的条目，`include_watched=true` 可放开；`library_id` 限制媒体库，`limit` 分别限制两个列表的条数。

### 16.5 口碑、新鲜度与多样性

同口味的两个推荐接口都支持：

| 参数 | 说明 |
|---|---|
| `quality_weight` | 社区评分（`community_rating`）的附加权重，0–1，默认 0 |
| `freshness_weight` | 最近上架的附加权重，0–1，默认 0 |
| `freshness_half_life_days` | 新鲜度半衰期天数 1–365，默认 30 |
| `max_per_actor` | 单页内同一演员最多出现几次，0–10，默认 0（不限制） |

综合得分按 `(画像得分 + quality_weight × 口碑 + freshness_weight × 新鲜度) / (1 + quality_weight + freshness_weight)` 计算，因此始终落在 0–1，权重越大越偏向口碑与新片。

新鲜度按上架时间的半衰期衰减：上架 30 天得 0.5，60 天得 0.25；没有上架时间的条目按 0 计。

`max_per_actor` 用于打散：某演员在一页里出现的次数达到上限后，该演员的其它候选会被跳过，用后面的候选补满页面。上限按页计算，因此下一页会重新计数。

### 16.6 打分口径

两条线共用同一套打分，和 `/api/v1/items/{id}/similar` 也一致：

- 种子按权重聚合成口味画像：视觉、节奏、音频通道取种子向量的加权平均；标签、题材、演员、系列、工作室按“出现在多少比例的种子里”计权，稀有演员与稀有题材权重更高。
- 候选先逐通道打分，再转成候选集内百分位，最后按运行设置 `similarity` 的权重合成 `score`；各通道得分含义与 `/similar` 相同，分数是候选集内的相对值。
- 星级通道用用户的个人评分，权重来自 `similarity.rating`；反馈通道用离线统计的候选接受率，权重来自 `similarity.feedback`。

种子权重：最爱（收藏）为 1，已看完为 0.6，两者同时命中时取 1；个人评分再按 `(rating-1)/4` 折算到 0.5–1 的系数，与基础权重相乘。`seeds[].source` 是 `watched`、`favorite` 或 `both`。`seed_matches` 是与该候选口味重合的种子数量，用于同分排序。

候选排除规则：种子本身始终排除；已看完的条目默认排除，在看的条目默认排除（`include_watched=true` 可放开）；与任一种子采样帧 pHash 近重复的条目同样排除，避免把看过的内容再推一次。

### 16.7 分页

两个接口都返回 `next_cursor`，没有更多结果时该字段省略。把游标原样回传即可取下一页；游标绑定用户、种子、排除集合与权重，一旦这些变化或索引重建，游标立即失效并返回 `1006`，此时应从第一页重新开始。

候选同样带 `recommendation` 对象，可直接放进 `POST /api/v1/playback/report` 的 `start` 上报，走与 `/similar` 相同的归因链路；`source_item_id` 是推荐来源条目（按条目推荐时是当前条目，按画像推荐时是与该候选最接近的已看影片）。

---

## 17. 已过时接口与替代方案

以下接口或查询参数已存在更高性能或能力更完整的替代方案，响应会附带 RFC 9745 `Deprecation: true` 与 RFC 8288 `Link: <successor>; rel="successor-version"` 响应头，并在 `/api/v1/api-docs` 与 `/api/v1/openapi.json` 中标明 `deprecated: true`。兼容期间不会删除既有路由，但新客户端应直接接入替代接口：

| 过时接口 / 参数 | 推荐替代 | 说明 |
|---|---|---|
| `GET /api/v1/items/{id}/related` | `GET /api/v1/items/{id}/similar`、`GET /api/v1/items/{id}/recommendations`、`GET /api/v1/people/{id}/related` | 早期静态打包接口，不支持库过滤、个人评分与零模型特征权重 |
| `GET /api/v1/playback/statistics` | `GET /api/v1/stats/watch` | 早期观看时长子集接口；`/stats/watch` 一次返回完整分布与榜单并支持按库与时区聚合 |
| `GET /api/v1/changes?since=<unix>` | `GET /api/v1/changes?after_revision=<rev>` | `since` 仅精确到秒且可能重复返回同秒条目；`after_revision` 为精确无重复游标 |
| `GET /api/v1/movies` | `GET /api/v1/items?type=Movie` | 仅保留用于内置 `/admin` 页面兼容；客户端请使用原生游标分页接口 |
| `PUT /api/v1/movies/{id}` | `PUT /api/v1/items/{id}/user-data`、`PUT /api/v1/items/{id}/metadata` | 仅保留用于内置 `/admin` 页面兼容；客户端请使用原生用户数据/元数据写入接口 |
| `GET /api/v1/overview` | `GET /api/v1/home`、`GET /api/v1/stats/watch` | 全库遍历聚合，仅限内置 `/admin` 仪表盘偶发加载，勿用于客户端高频轮询 |
