# 视频文件管理与媒体服务（vfast）设计方案

状态：讨论稿 v0.3 · 日期：2026-12-02

**规模目标：10 万条**（全内存索引，不做冷热分层）

## 0. 已确认决策（2026-12-02）

| 决策项 | 结论 | 影响 |
|---|---|---|
| 总体方向 | **替代 Jellyfin**，最终完全接管播放 | 兼容层覆盖 AV Scrape 实际调用；未实现的 HLS/硬件转码必须显式降级 |
| 播放进度与用户数据 | **存服务端**（users.db），不写回文件 | 文件侧保持纯派生；users.db 必须纳入备份 |
| 播放能力排期 | **P2 + P3**：P2 直放，P3 转码 | 转码工作量进入总盘子，代码量上调 |
| 部署位置 | **NAS 本机**（DS918+，Container Manager） | 直放零网络往返；转码硬件加速可用 |

### 0.1 部署环境事实

| 项 | 值 | 来源 |
|---|---|---|
| 机型 | 群晖 DS918+（Intel J3455，x86_64/amd64） | DSM 升级手册 |
| 系统 | DSM 7.2.2（Xpenology），Container Manager 可用 | 同上 |
| 显卡 | 核显 i915，`/dev/dri/renderD128`、`/dev/dri/card0` | 核显验证章节 |
| 现网 Jellyfin | 容器部署，挂载 `--device /dev/dri:/dev/dri`，**使用 Intel QSV 硬转** | 同上 |
| 硬解边界 | J3455 无 AV1 硬件加速；H.264/HEVC 可 QSV | 同上 |

**直接推论**：P3 的转码实现必须支持 QSV/VAAPI。若只做软件转码，
在 J3455 上转 1080p 以上会吃满 CPU，属于相对现状的功能倒退。

### 0.2 数据库位置约束

`catalog.db` / `users.db` 必须放在 NAS 的**本地卷**（如 `/volume1/...`），
不能放在从 Mac 通过 SMB/NFS 挂载进来的目录——网络文件系统上的 SQLite 文件锁不可靠。
媒体文件本身可以来自任何挂载点，扫描器只读。

---

## 1. 目标与范围

### 1.1 要解决的问题

1. Jellyfin 的影片/演员管理太重：常驻内存大、扫描慢、接口查询慢。
2. 需要一个自建服务，扫描指定目录，识别 NFO 元数据，把变更内容增量写入数据库。
3. 对外提供高性能查询接口，供 `av_scrape` 使用。
4. 对外提供 Jellyfin 兼容接口，使现有 SwiftUI 客户端只需切换地址即可复用。
5. 远期目标：完全替代 Jellyfin，包括视频流播放和用户播放数据。

### 1.2 阶段划分

| 阶段 | 交付 | Jellyfin 角色 |
|---|---|---|
| P1 | 扫描 + NFO 解析 + 增量入库 + Jellyfin 兼容读写 API + 原生 API | 继续承担转码播放 |
| P2 | 直放流服务（HTTP Range）+ PlaybackInfo + 用户数据/会话/进度接管 + 字幕 | 承担直放播放，元数据逐步迁出 |
| P3 | 硬件转码（QSV/VAAPI）+ HLS + 用户数据迁移 + 客户端切换 + Jellyfin 下线 | 退役 |

每个阶段独立可用，不要求一次性完成。

### 1.3 非目标（明确不做）

- 视频转码（ffmpeg 封装、HLS 切片）——P2/P3 再议。
- 内嵌字幕轨提取、烧录。
- 媒体库提供器（TMDB/IMDb 等联网刮削）——NFO 是唯一元数据来源。
- DLNA/UPnP、直播电视、DVR、插件系统、移动端 App。
- 多用户复杂权限体系（当前提供稳定单用户兼容账号，保留扩展位）。

---

## 2. 总体架构

```text
┌────────────────────────────────────────────────────────────┐
│  vfast（单进程 Go 服务）                                    │
│                                                            │
│  ┌──────────────┐   ┌──────────────┐   ┌───────────────┐  │
│  │ Scanner      │   │ API          │   │ Stream        │  │
│  │ 目录遍历      │──▶│ /api/v1/*    │   │ 直放/remux    │  │
│  │ 指纹比对      │   │ /mnt/*       │   │ /transcode    │  │
│  │ sidecar 解析  │   │ /events(SSE) │   │ HLS 分片      │  │
│  │ ffprobe 抽流  │   └──────┬───────┘   └───────┬───────┘  │
│  └──────┬───────┘          │                   │          │
│         │ 唯一写者          │ 只读             │ 只读      │
│  ┌──────▼──────────────────▼───────────────────▼───────┐  │
│  │  catalog.db（派生，可重建）  │  users.db（持久）      │  │
│  └────────────────────────────────────────────────────┘  │
└───────────┬────────────────────────────────┬───────────────┘
            │ JSON-RPC over stdio             │ HTTP/JSON
            ▼                                 ▼
   av_scrape（Python 引擎）            SwiftUI 客户端
   刮削 → 写 sidecar → 触发重扫        （新增适配层，直连原生 API）
```

**核心设计原则**

1. **单一写者**：扫描器是元数据表的唯一写入者，API 对元数据只读。写并发恒为 1，
   读无锁，不引入任何锁服务或消息队列。
2. **派生与持久分离**：文件侧数据可随时重建，用户侧数据永不删除。
3. **双接口面**：原生 `/api/v1/*` 提供 vfast 契约；Jellyfin 兼容层在根路径输出原始 DTO，
   覆盖 AV Scrape 实际调用的路由。两者共享同一 catalog 索引与 `users.db` 用户数据。
4. **文件写者唯一**：文件维护接口是媒体文件的唯一写者；
   scrape 侧只写 sidecar 与图片（走它自己的流程）。
   数据库写入仍只有扫描器一条路径，文件操作完成后由扫描器校准。

---

## 3. 数据分层与存储

### 3.1 两库分离

| | catalog.db | users.db |
|---|---|---|
| 内容 | 影片、人物、类型、标签、工作室、图片、媒体流、目录指纹 | 播放进度、播放次数、收藏、已看状态 |
| 写入者 | 扫描器（唯一） | API |
| 丢失影响 | 可重建（一次全量扫描） | 不可恢复 |
| 备份 | 不需要 | 必须 |

扫描全量重建时只重建 catalog.db，users.db 不受影响。

### 3.2 catalog.db 表结构

```sql
-- 逻辑媒体库：一个库可以由多个根目录组成
CREATE TABLE libraries (
  id TEXT PRIMARY KEY,          -- 库标识，由配置生成
  name TEXT NOT NULL,
  enabled INTEGER NOT NULL DEFAULT 1,
  protected_patterns TEXT,     -- JSON 数组：禁止改动的路径模式
  cleanup_policy TEXT,         -- JSON：允许清理的文件类别
  updated_at INTEGER NOT NULL
);

-- 库与根目录的多对多关系
CREATE TABLE library_roots (
  library_id TEXT NOT NULL,
  path TEXT NOT NULL,
  position INTEGER NOT NULL,   -- 顺序，影响默认排序与展示
  PRIMARY KEY (library_id, path)
);
CREATE INDEX idx_library_roots_path ON library_roots(path);

-- 条目主表
CREATE TABLE items (
  id TEXT PRIMARY KEY,          -- 路径派生，32 hex，稳定
  library_id TEXT NOT NULL,
  root_path TEXT NOT NULL,      -- 所属根目录：用于区分同库内移动与跨库移动
  type TEXT NOT NULL,           -- Movie / Series / Episode
  name TEXT NOT NULL,
  original_title TEXT,
  sort_name TEXT,
  overview TEXT,
  production_year INTEGER,
  premiere_date TEXT,
  community_rating REAL,
  official_rating TEXT,
  runtime_ticks INTEGER,
  container TEXT,
  size_bytes INTEGER,
  path TEXT NOT NULL,
  folder TEXT NOT NULL,
  date_created TEXT,
  date_modified TEXT,
  nfo_path TEXT,
  series TEXT,
  collection_type TEXT,
  provider_ids TEXT,           -- JSON map
  tags TEXT,                   -- JSON array
  fingerprint TEXT NOT NULL,
  sidecar_state TEXT,          -- JSON：各格式 sidecar 的最后写入状态
  change_revision INTEGER NOT NULL, -- 全局单调写入序号，供"变更条目"游标
  updated_at INTEGER NOT NULL  -- unix 秒，供展示与兼容索引
);

CREATE INDEX idx_items_type       ON items(type);
CREATE INDEX idx_items_lib_type   ON items(library_id, type);
CREATE INDEX idx_items_root       ON items(root_path);
CREATE INDEX idx_items_sort       ON items(sort_name);
CREATE INDEX idx_items_year       ON items(production_year);
CREATE INDEX idx_items_updated    ON items(updated_at);
CREATE INDEX idx_items_folder     ON items(folder);

-- 人物目录
CREATE TABLE people (
  id TEXT PRIMARY KEY,          -- 归一化姓名派生
  name TEXT NOT NULL,
  original_name TEXT,
  overview TEXT,
  birth_date TEXT,
  gender TEXT,
  folder TEXT,
  image_path TEXT,
  updated_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX idx_people_name ON people(name);

-- 条目-人物关联（type 即职业：Actor/Director/Writer）
CREATE TABLE item_people (
  item_id TEXT NOT NULL,
  person_id TEXT NOT NULL,
  type TEXT NOT NULL,
  role TEXT,
  sort_order INTEGER,
  PRIMARY KEY (item_id, person_id, type)
);
CREATE INDEX idx_item_people_person ON item_people(person_id);

CREATE TABLE item_genres  (item_id TEXT, genre TEXT, PRIMARY KEY(item_id, genre));
CREATE INDEX idx_item_genres_genre ON item_genres(genre);
CREATE TABLE item_tags    (item_id TEXT, tag   TEXT, PRIMARY KEY(item_id, tag));
CREATE INDEX idx_item_tags_tag     ON item_tags(tag);
CREATE TABLE item_studios (item_id TEXT, studio TEXT, PRIMARY KEY(item_id, studio));
CREATE INDEX idx_item_studios_studio ON item_studios(studio);

CREATE TABLE media_sources (
  id TEXT PRIMARY KEY,          -- 稳定，客户端会回传
  item_id TEXT NOT NULL,
  name TEXT, container TEXT, size INTEGER, path TEXT
);

CREATE TABLE images (
  item_id TEXT, image_type TEXT, idx INTEGER,
  path TEXT NOT NULL,
  size_bytes INTEGER, mtime_ns INTEGER,
  width INTEGER, height INTEGER,
  etag TEXT NOT NULL,           -- path+size+mtime 的哈希，用于条件请求
  PRIMARY KEY(item_id, image_type, idx)
);
CREATE INDEX idx_images_item ON images(item_id);

-- 人物图片（与条目图片分开，因为来源与生命周期不同）
CREATE TABLE person_images (
  person_id TEXT NOT NULL,
  image_type TEXT NOT NULL,     -- Primary / Portrait / Fanart
  path TEXT NOT NULL,
  size_bytes INTEGER, mtime_ns INTEGER,
  width INTEGER, height INTEGER,
  etag TEXT NOT NULL,
  source TEXT,                  -- avscrape / jellyfin / nfo
  is_primary INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(person_id, image_type)
);
CREATE INDEX idx_person_images_person ON person_images(person_id);

CREATE TABLE scan_runs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  started_at INTEGER, finished_at INTEGER, stats TEXT
);

-- 变更计划（文件维护的两阶段：先规划，后执行）
CREATE TABLE plans (
  id TEXT PRIMARY KEY,
  library_id TEXT,
  status TEXT NOT NULL,        -- draft / ready / applied / failed / cancelled
  summary TEXT,                -- JSON：条目数、涉及字节数、冲突数
  created_at INTEGER NOT NULL,
  applied_at INTEGER
);

CREATE TABLE plan_steps (
  id TEXT PRIMARY KEY,
  plan_id TEXT NOT NULL,
  seq INTEGER NOT NULL,
  kind TEXT NOT NULL,          -- rename / move / cleanup / mkdir
  item_id TEXT,
  from_path TEXT,
  to_path TEXT,
  state TEXT NOT NULL,         -- pending / done / failed / skipped
  error TEXT,
  applied_at INTEGER
);
CREATE INDEX idx_plan_steps_plan ON plan_steps(plan_id, seq);

-- 文件操作审计日志
CREATE TABLE operations (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  plan_id TEXT,
  kind TEXT NOT NULL,
  item_id TEXT,
  from_path TEXT,
  to_path TEXT,
  actor TEXT,                  -- 发起方标识
  result TEXT,                 -- ok / failed / skipped
  error TEXT,
  at INTEGER NOT NULL
);
CREATE INDEX idx_operations_at ON operations(at);
```

### 3.3 users.db 表结构

```sql
CREATE TABLE auth_tokens (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  role TEXT NOT NULL CHECK (role IN ('read', 'admin')),
  token_hash TEXT NOT NULL UNIQUE,
  token_prefix TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  revoked_at INTEGER
);
CREATE INDEX idx_auth_tokens_created ON auth_tokens(created_at DESC);
CREATE INDEX idx_auth_tokens_revoked ON auth_tokens(revoked_at);

CREATE TABLE user_data (
  user_id TEXT NOT NULL,
  item_id TEXT NOT NULL,
  playback_position_ticks INTEGER,
  play_count INTEGER,
  played INTEGER,
  is_favorite INTEGER,
  last_played_date TEXT,
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (user_id, item_id)
);
```

`auth_tokens` 只保存随机令牌的 SHA-256 哈希和展示前缀，明文只在创建响应中返回一次。
未吊销令牌在启动时载入内存认证表；吊销会原子更新数据库并立即从内存移除。

### 3.4 ID 策略

| 对象 | 规则 | 理由 |
|---|---|---|
| 条目 ID | `sha1("item:" + 绝对路径)[:32]` hex | 同一文件重扫后 ID 不变，客户端的收藏/进度不丢 |
| 人物 ID | `sha1("person:" + 归一化姓名)[:32]` hex | 不同影片中的同名演员合并为一条 |
| 媒体源 ID | `sha1("source:" + 文件路径)[:32]` hex | 客户端在 PlaybackInfo 与 stream 请求间回传，必须稳定 |

全部为 32 位十六进制，满足客户端 `isGuid()` 判定（32 hex 或标准 UUID）。
这些是对外 ID；服务内部使用 `uint32` 槽位，见 §5.2.1。

### 3.5 内存查询索引（v0.3 核心变更）

### 3.5.1 为什么 SQLite 不能当查询引擎

SQLite 即使调优到极限（mmap、WAL、预编译语句、批量预取），
`/Items` 带 People/Genres/Studios/Images 的分页查询仍在 5–30ms 量级，
瓶颈在 B-tree 遍历、页拷贝和 `database/sql` 的每行边界检查。
要进入亚毫秒档，查询必须完全在内存里完成。

**重新定义职责**：

| 层 | 职责 | 不负责 |
|---|---|---|
| 内存索引 | 全部查询（列表/筛选/搜索/人物关联） | 持久化 |
| SQLite | 持久化、事务性写入、崩溃恢复 | 查询 |

### 3.5.2 布局

朴素做法（`map[string]*Item`）有指针追逐、GC 压力、缓存不友好三个问题。
本方案采用列存 + arena：

```text
items    []ItemRecord          // 连续切片，无指针
  id       [16]byte            // 内部二进制 ID
  name     uint32              // 指向字符串 arena 的偏移
  year     int16
  ...

strings  Arena                 // 全部字符串驻留在一个大 []byte 里
  offsets map[string]uint32    // 驻留去重表

postings map[uint32][]uint32   // 人物/类型/标签/工作室 ID → 条目下标列表
```

带来的性质：

- 条目定位 = 切片下标 + 二分，无哈希、无指针追踪
- 按演员筛选 = posting list 求交，10 万条约 50µs
- 字符串比较 = 偏移比较（长度 + 字节），无需解引用
- 几乎没有小对象分配 → GC 压力趋近于零 → p99.9 不被 GC 停顿打穿

### 3.5.3 读写模型

写者唯一（扫描器），读者无锁：

```text
扫描器 → 增量修改索引（唯一写路径）+ 批量写 SQLite
API    → 只读索引（无锁，无竞争）
```

索引变更按分片加锁，查询只读自己需要的分片，锁粒度与查询范围无关。

### 3.5.4 JSON 输出

**手写序列化器，不走反射**：`encoding/json` 的反射编码约 1–2µs/条，
手写约 150ns/条，一页 50 条从 ~75µs 降到 ~10µs。

**不做预序列化字节缓存**：10 万条缓存完整 DTO 需额外 ~150MB 内存，
换来的收益（10µs → 2µs）在网络往返面前无意义，属于过度设计。

### 3.5.5 内存预算（10 万条）

| 组成 | 估算 |
|---|---|
| 条目主记录（约 120B/条） | 12MB |
| 字符串 arena（去重后） | 25–40MB |
| 人物记录（2.5 万条） | 5MB |
| 关系表（25 万条 × 12B） | 3MB |
| posting 表（40 万条关联 × 4B + 开销） | 8MB |
| **合计常驻** | **60–110MB** |

DS918+ 可扩到 8GB 内存，ffmpeg 转码开销不在此列。

### 3.5.6 冷启动

从 SQLite 把 10 万条灌入内存索引，在 J3455 上约 1–3 秒。
若不可接受，可再加一层自研 mmap 快照（列块 + 字符串 arena + 关系数组），
启动时直接 mmap、零解析，约 10ms。

**取舍**：自研快照格式是自定义存储，崩溃恢复路径要自己写。
建议 P1 先用 SQLite 载入（1–3 秒可接受），实测后再决定是否加快照层。

### 3.6 缓存分层与内存索引

#### 3.6.1 三层结构

```text
L1  内存索引（列存）        所有查询的唯一来源
      ↑ 构建/增量更新
L2  SQLite（mmap 开启）      持久化 + 冷启动载入源 + 变更流水
      ↑ 事务写入
L3  磁盘（媒体/NFO/图片）    唯一真相
```

**读路径永远只碰 L1**。任何查询都不下沉到 L2，
避免在热路径上出现 SQL 解析与页拷贝。

**写路径是单向的**：

```text
扫描器 → 事务写 L2 → 更新/重建 L1 → 原子发布新索引
                              ↑
文件操作接口 → 改磁盘(L3) → 同步更新 L1 → 异步触发扫描校准
```

#### 3.6.2 内存索引结构清单

```text
items        []Record            条目投影，连续切片
people       []PersonRecord      人物目录
byID         map[string]uint32   公开 ID → 条目下标
byLibrary    map[string][]uint32 库 → 条目
byRoot       map[string][]uint32 根目录 → 条目
byPerson     map[string][]uint32 人物 → 条目
byGenre      map[string][]uint32
byTag        map[string][]uint32
byStudio     map[string][]uint32
bySeries     map[string][]uint32  系列 → 条目（相似影片的低权重补充）
itemPeople   CSR                 条目 → 人物（连续数组 + 偏移）
searchIndex  map[string][]uint32 token → 条目
orders       name/date/year/random  预排序下标序列
```

**CSR（Compressed Sparse Row）布局**：`itemPeople` 用一个连续 `[]uint32`
加每条目的偏移表示"这条目有哪些人物"。相比每个条目一个切片：

- 无指针、无逐条目分配 → GC 压力低
- 连续内存 → 遍历时缓存命中率高
- 10 万条目 × 3 人物 = 300k × 4B = 1.2MB

**posting list 是相似查询的基础**：某人演过的所有影片、某个系列的全部影片
都是有序下标数组，集合交并用二分 + 位图，代价与较小集合成正比。

#### 3.6.3 相似关系怎么算

不预计算 O(n²) 的条目相似度——10 万条目下不可能。
改为**按需计算 + 结果缓存**，全部基于 posting list：

| 关系 | 算法 | 代价 |
|---|---|---|
| 某人的作品 | `byPerson[p]` | O(1) |
| 合作过的演员 | 遍历该人物的条目，统计同片其他演员的出现次数 | O(作品数 × 每片人数) ≈ 1200 次 |
| 相似影片 | 有特征时按视觉 0.50、节奏 0.10、音频 0.10、标签 0.15、题材 0.10、演员 0.05、系列/工作室 0.05、质量 0.05 加权；无特征时回退共同演员 | O(n) 候选打分 |
| 相似演员 | 合作演员按共同作品数排序 | ≈ 1200 次 |

零模型视频特征（8–64 个采样帧的低层视觉、镜头节奏、音频和 pHash）写在
独立的 `analysis.db`。扫描器不在扫描事务里调用 ffmpeg：新增/变化条目只
入队，分析 worker 异步写入特征；存量数据通过 `vfast analyze` 分批回填。
有特征时优先内容相似，缺失时仍可用标签、题材和演员回退。

10 万条目的特征候选打分可在内存中实时完成；热点结果可放 LRU 缓存。

#### 3.6.4 缓存失效

| 事件 | 影响 | 处理 |
|---|---|---|
| 扫描器更新条目 | 该条目的 posting 与顺序失效 | 重建索引并原子发布 |
| 文件操作改路径 | 条目的 path/folder 失效 | 原地更新 + 异步校准扫描 |
| 用户数据变更 | 不影响 L1 | 只写 L2 的 users.db |
| 图片文件改动 | etag 失效 | 以 etag 为准，无需重建索引 |

### 3.7 图片体系

#### 3.7.1 存储原则

**服务端不存图片二进制**，只存元数据与路径。
图片二进制留在磁盘原位（媒体目录内，或 av_scrape 的演员目录）。

理由：图片体积大、访问模式是"读一次缓存很久"，
存进数据库会让备份、迁移、快照全部变重；
而按路径读取 + ETag 条件请求，浏览器与客户端的缓存命中率一样高。

#### 3.7.2 查询路径

```text
GET /api/v1/items/{id}/images/Primary?maxWidth=240
  → L1 查 Record.ImageTags["Primary"] 得到 path + etag
  → If-None-Match 命中 → 304（零字节响应）
  → 需要缩放 → 查缩略图缓存，未命中则生成并回写
  → http.ServeContent 返回文件（支持 Range、If-Modified-Since）
```

缩略图缓存两级：

| 级别 | 位置 | 容量 | 说明 |
|---|---|---|---|
| 内存 LRU | 进程内 | 64MB | 热图（首页海报、演员头像） |
| 磁盘 | `<data_dir>/thumbs/<etag>_<width>.jpg` | 无上限，可清理 | 冷图，命中即命中 |

磁盘缓存是可丢弃的派生数据，随时可清空重建。

#### 3.7.3 演员图片

演员图片由**服务完全托管**：存储位置、写入方式、版本管理都由服务负责。

```text
<data_dir>/images/people/<person_id>/primary.jpg
<data_dir>/images/people/<person_id>/fanart-1.jpg
<data_dir>/images/items/<item_id>/poster.jpg
```

```text
av_scrape 的演员目录     历史来源，迁移后不再写入
Jellyfin metadata/ 目录   迁移来源，Jellyfin 下线后消失
NFO 内 <actor><thumb>     历史兜底
```

**写入方式**：av_scrape 通过接口把图片交给服务，而不是直接写文件系统：

```text
POST /api/v1/people/{id}/images/primary   （图片二进制或 URL）
```

好处：

- **单一所有者**：只有服务写这份存储，不存在同步问题
- **原子写入**：由服务统一用临时文件 + rename，外部写入不会写坏文件
- **版本可控**：服务计算 ETag，客户端缓存能正确失效
- **来源无关**：刮削来的、迁移来的、人工上传的，走同一条路径

代价：av_scrape 从"写文件"改成"调接口"，多一次网络往返——可忽略。

**迁移来的图片**由迁移程序通过同一个上传接口写入受管存储，
保证迁移后只有一份，不留双份。

模型上支持**主图 + 备选**，覆盖迁移来的历史图片：

```text
person_images
  person_id, image_type, path, etag, source, is_primary
```

查询时取 `is_primary=1` 的那张，没有则回退到任一可用图。

来源优先级（见 §4 迁移）：

```text
1. 受管存储                  —— 服务所有，最权威
2. Jellyfin metadata 目录    —— 迁移期间的只读来源
3. NFO 内 <actor><thumb>     —— 历史兜底
```

迁移完成后，2 和 3 成为历史路径，服务继续只读直到迁移源被清理。

### 3.8 身份识别与合并

条目 ID 由路径派生，这是稳定性的来源，也是最大的风险：
**文件一改名，ID 就变了**。

```text
用户或 scrape 重命名文件
  → 路径变化 → ID 变化 → 服务看到"新条目" + "旧条目消失"
  → 播放进度、收藏、已看状态全部丢失
```

在 `av_scrape` 的场景里这不是边缘情况，而是日常操作。

#### 3.8.1 合并流程

扫描出"消失集合"与"新增集合"后做配对：

```text
候选配对（按可信度从高到低）
  1. 文件内容指纹相同        size 相同 + 前后若干 MB 的哈希相同
  2. 番号相同                归一化后完全一致（ABC-123）
  3. 标题 + 时长 + 尺寸相近   综合相似度超过阈值

配对成立 → 迁移用户数据到新 ID → 保留旧 ID 作为别名 → 记录合并事件
配对存疑 → 标记为待人工确认（API 1309/1310），不自动合并
```

**保留旧 ID 作为别名**是关键：外部已经持有这个 ID 的引用
（用户数据、订阅记录、外部链接）不会失效。

#### 3.8.2 数据结构

```sql
-- 条目别名：历史 ID → 当前 ID
CREATE TABLE item_aliases (
  alias_id TEXT PRIMARY KEY,     -- 旧的条目 ID
  item_id  TEXT NOT NULL,        -- 当前的条目 ID
  reason   TEXT NOT NULL,        -- content_hash / code / similarity / manual
  created_at INTEGER NOT NULL
);
CREATE INDEX idx_item_aliases_item ON item_aliases(item_id);

-- 合并事件（供审计与人工复核）
CREATE TABLE identity_merges (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  alias_id TEXT NOT NULL,
  item_id TEXT NOT NULL,
  reason TEXT NOT NULL,
  confidence REAL,
  created_at INTEGER NOT NULL
);
```

#### 3.8.3 合并时的用户数据处理

```text
旧 ID 的 user_data → 迁移到新 ID（若新 ID 已有数据，取"更新"的那份）
旧 ID 的别名保留在 item_aliases，查询时自动解析到当前 ID
审计日志记录一次合并，含旧 ID、新 ID、依据、置信度
```

#### 3.8.4 内容指纹

只算文件的**头部与尾部若干 MB**（而不是全文件哈希）：

- 改名后内容不变 → 指纹不变 → 强匹配
- 成本可控：一个 2GB 的文件只读 4MB
- 对多段影片，每个分段各取指纹

指纹只在"新增 + 消失"配对时计算，不进入常规扫描路径，
因此不影响扫描性能。

### 3.9 剧集、季、分集与多版本

#### 3.9.1 剧集结构

```text
剧集（Series）
  ├─ 季（Season）      —— 由 tvshow.nfo 的 <season> 或目录层级推导
  │   └─ 分集（Episode）—— episodicedetails.nfo
```

条目类型已经是 `Series` / `Episode`，需要补的是关联关系与展示语义：

```sql
CREATE TABLE series_links (
  series_id TEXT NOT NULL,
  episode_id TEXT NOT NULL,
  season_number INTEGER,
  episode_number INTEGER,
  PRIMARY KEY (series_id, episode_id)
);
CREATE INDEX idx_series_links_series ON series_links(series_id);
```

**分集识别**：`episodedetails.nfo` 提供集号；没有 NFO 时用文件名里的
`S01E02`、`- 03 -` 等模式推断，推断结果标记来源可信度。

**分集的 sidecar**：`episodedetails.nfo` 与 `tvshow.nfo` 是两个文件，
规范化模型要分开承载；写回时各自落到对应文件名。

#### 3.9.2 多版本

同一部片有多个文件版本（1080p / 4K / 高码率）时，
应当是**一个条目 + 多个媒体源**，而不是多个条目：

```text
条目 ABC-123
  ├─ media_sources[0]: 1080p.mkv  (4.2GB)
  ├─ media_sources[1]: 4K.mkv     (18GB)
  └─ images / people / genres …（共用）
```

**多版本的判定**：影片文件使用与父目录相同的名称，可追加以横杠、点、下划线或方括号分隔的版本标签。
同目录中被识别为同一剧集、同一季、同一集的分集也可共享条目。明确命名为 CD、Part 等连续片段的文件保留独立条目。
归并后的每个媒体源保留自己的时长、音视频轨和外挂字幕。

**对外接口**：条目详情返回 `media_sources[]`；
播放协商指定用哪个源（`media_source_id`）；
列表接口可用 `fields=MediaSources` 请求包含。

**收益**：进度、收藏、刮削元数据在版本间共享，
不会因为换了清晰度就丢掉观看记录。

### 3.10 启动自检与崩溃恢复

服务启动时做一次自检，处理上次异常退出留下的中间状态：

```text
1. 数据库完整性检查（PRAGMA integrity_check）
     失败 → 标记 catalog.db 损坏 → 尝试从备份恢复
     仍失败 → 重建 catalog.db（可从磁盘重扫），users.db 不动

2. 未完成的文件维护计划
     扫描 plan_steps 中 state = 'pending' 且计划已 applied 的步骤
     → 按幂等语义续跑（已完成的步骤跳过）

3. 遗留的临时文件
     清理 .vfast-tmp- 前缀的残留文件

4. 转码进程
     上次残留的 ffmpeg 子进程（服务崩溃不会自动清理）
     → 启动时按 PID 文件清理孤儿进程

5. 索引与数据库一致性
     比对索引条目数与数据库条目数
     不一致 → 以数据库为准重建索引
```

所有恢复动作写审计日志，自检结果暴露在 `/health` 与 `/api/v1/status`。

---

## 4. 扫描管线

### 4.1 流程

```text
遍历目录（并行）
  ├─ 目录 mtime 与缓存一致 → 整棵子树跳过（连 readdir 都不做）
  └─ 目录 mtime 变化 → readdir
       └─ 目录含媒体文件 → 构成"媒体单元"
            ├─ 收集媒体文件（扩展名白名单）
            ├─ 定位 NFO：movie.nfo / 同名.nfo / tvshow.nfo / episodicedetails.nfo
            ├─ 定位图片：poster/folder/fanart/thumb/landscape/banner/clearcart/discart + extrafanart/
            ├─ 计算指纹
            ├─ 指纹未变 → 跳过（不解析、不写库）
            └─ 指纹变化 → 解析 NFO + ffprobe 抽流 → 入库
```

### 4.2 目录树剪枝（扫描性能的最大杠杆）

朴素扫描对每个文件做一次 `lstat`。10 万文件 = 10 万次 stat，
NAS 机械盘冷缓存下每次约 100µs，这是物理下限，并行也只能摊薄、不能消除。

**目录级剪枝**：目录的 mtime 只在子项增删改名时变化，内容修改不影响父目录。
扫描器持久化一棵目录树状态：

```sql
CREATE TABLE dir_state (
  path TEXT PRIMARY KEY,
  mtime_ns INTEGER NOT NULL,
  item_count INTEGER NOT NULL,   -- 直接子项数（文件 + 子目录）
  scanned_at INTEGER NOT NULL
);
```

重扫时先 `stat` 目录本身：

- **mtime + 子项数都一致** → 整棵子树没有任何增删，直接跳过，不 readdir、不 stat 任何文件
- **有变化** → readdir，只对新增/改变的子项做 `lstat`

效果：增量重扫的复杂度从 O(文件数) 降到 **O(变化目录数)**。
10 万部库改一个文件，重扫从秒级降到**百毫秒级**。

**盲区**：文件内容原地替换（同名覆盖）不改变任何目录 mtime。
对媒体库这是可接受的：正片文件入职后基本不可变；
若需要严格检测，可对上一轮已知文件做周期性抽样 stat（可配置，默认关闭）。

### 4.3 指纹

```text
fingerprint = sha256(
    媒体文件路径|size|mtime_ns
  + NFO 路径|size|mtime_ns
  + 每张图片 路径|size|mtime_ns
)
```

指纹覆盖所有影响元数据的输入。任一输入变化 → 重新解析该条目。
只依赖 mtime+size，不读文件内容，因此对 NAS 友好（避免全量读盘）。

### 4.4 并发模型

- 遍历：N 个 worker（默认 8）并行处理目录，网络存储上 `readdir`/`stat` 延迟被并发摊薄。
- 解析：worker 线程内完成（纯 CPU，XML 解析极快）。
- 写库：单写者 goroutine，批量提交（默认 500 条一个事务）。
- 目录读取：`unix.Getdents` + `d_type`，避免 `os.ReadDir` 对每个条目的隐式 `lstat`。
- NFO 解析结果按 `(路径, size, mtime_ns)` 内存缓存，重扫不重复解析。

### 4.5 ffprobe

NFO 不含编解码信息，播放需要 `MediaStreams`。扫描时调用 `ffprobe` 抽一次并落库，
按文件指纹缓存；ffprobe 不可用时降级为"仅容器类型"，PlaybackInfo 标记为不支持直放。

**必须提供的字段**（客户端 `JellyfinPlaybackTrack` 依赖）：
`Index`、`Type`、`Codec`、`DisplayTitle`、`Language`、`Width`、`Height`、
`AverageFrameRate`、`RealFrameRate`；音频另需 `Channels`。

`ffprobe -show_streams -show_format -print_format json` 的原始字段名与 Jellyfin 不一致
（例如 `avg_frame_rate` 是 `"30000/1001"` 字符串），需要一个映射层，
并处理分数转 double 的除零与非法值。

### 4.6 与 scrape 的写入竞态

`av_scrape` 的 NFO 写入是原子的（临时文件 + `os.replace`），
因此 NAS 上的扫描器不会读到写了一半的 NFO。扫描器无需等待文件稳定期，
但仍需处理"文件在扫描过程中被删除"的情况（以删除为准）。

### 4.7 路径规范化

sidecar 由 macOS 上的 `av_scrape` 写入，由 Linux 上的 NAS 读取。
两边的文件名规范化规则不同，必须显式对齐：

| 差异 | macOS | Linux (ext4) | 处理 |
|---|---|---|---|
| Unicode 规范化 | HFS+ 用 NFD；APFS 保留原样 | 原始字节 | 比对时统一用 **NFC** 规范化 |
| 大小写敏感性 | 默认不敏感 | 敏感 | sidecar 查找用**大小写不敏感**匹配 |
| 路径分隔符 | `/` | `/` | 一致 |

**规则**：

```text
扫描时：
  目录项保留原始文件名（用于实际读写）
  查找 sidecar 时，先按原名精确匹配，
  再按 NFC 规范化 + 小写匹配作为回退
  记录命中的实际文件名，避免每轮扫描都做慢路径

条目 ID：
  用规范化后的路径派生，保证同一文件在两边得到同一个 ID
```

这项在实践中很少触发，但一旦触发就是"影片整个消失"级别的问题，
且难以复现，因此值得在索引层统一处理。

### 4.8 元数据 sidecar：NFO 与 JSON 双格式

sidecar 同时承担两个角色：**scrape 的输入**与**服务的规范化输出**。
这带来一个必须解决的自激循环问题（见 §4.7.4）。

#### 4.8.1 格式与角色

```json
{
  "sidecar": {
    "enabled": true,
    "primary": "nfo",
    "emit": ["nfo", "json"],
    "nfo":  { "filename": "movie.nfo",  "variant": "jellyfin" },
    "json": { "filename": "movie.json", "schema_version": 1 }
  }
}
```

| 角色 | 含义 |
|---|---|
| `primary` | **权威输入**：扫描时以这个格式为准（scrape 写哪个就配哪个） |
| `emit` | 需要生成的格式列表；每次刷新后按列表写出规范化副本 |

**primary 之外的格式是派生产物**，由服务从内部模型生成，
供 Jellyfin、Kodi 等外部工具读取。

**切换 primary 的语义**：切换 `primary` **不是无损操作**。
新的 primary 是权威输入，服务会以它的内容为准，旧的 primary 会被覆盖。
原因是两个文件在语义上应当一致，保留"以谁为准"的歧义只会制造分歧。
若确实需要用另一份文件的内容覆盖，执行一次显式的"重新导入"操作即可。

#### 4.8.2 内部模型是超集

内部规范化模型同时容纳 NFO 与 JSON 能表达的信息。
写出时：

- **NFO 写出**：字段不足的部分（NFO 没有的字段）静默丢弃，
  但要记录一次警告，避免静默丢数据
- **JSON 写出**：全量输出，含 NFO 无法表达的部分

JSON 因此是 NFO 的超集，可以承载扩展字段而不断言兼容。

#### 4.8.3 往返一致性（硬性要求）

```text
parse(sidecar) → 规范化模型 → write(sidecar) → 再 parse → 必须等价
```

这条不成立，扫描就会陷入"每轮都改文件"的死循环。
实现上要求：

- NFO 写出必须保留所有已知的 NFO 字段语义
- 未识别的字段在解析时保留在"扩展字段"里，写出时原样带回
- 序列化用**手写写出器**，不用反射；快且输出稳定
- 单元测试：对每种格式做 `write → parse → write` 的幂等断言

#### 4.8.4 不自激循环

服务写 sidecar 会改变文件 mtime，进而改变指纹，下一轮扫描会认为
"文件变了" → 重新解析 → 重新写入 → 无限循环。

解决方式是**内容比对 + 写入记账**：

```text
扫描时：
  读 sidecar → 解析 → 规范化 → 生成目标内容
  若 目标内容 == 磁盘内容      → 无变化，不写，只更新指纹
  若 目标内容 != 磁盘内容      → 有新信息：入库 → 写回目标内容
                                   → 记录"本次写出的 (path, mtime, size, hash)"

下一轮：
  sidecar 的 (mtime, size) 与记账一致 → 判定为自己写的，直接跳过
  不一致 → 判定为外部修改，采纳其内容
```

记账存在 `items.sidecar_state`（JSON：各格式的最后写入状态）。
这样"两个文件都被外部改过"的情况也能处理：取 mtime 较新的为准，
另一个标记为待同步，下一轮写回时被覆盖。

#### 4.8.5 写入的原子性与并发

- sidecar 写入用**临时文件 + `rename`**（同目录内，保证原子）
- 临时文件名前缀固定（如 `.vfast-tmp-`），扫描时忽略
- 保留原文件的权限位（与 NFO 写入的既有做法一致）
- 同一库的 sidecar 写入串行，避免与 scrape 的写入互相覆盖

---

## 5. 接口设计

### 5.1 接口总览：原生 API 与 Jellyfin 兼容层

服务端同时提供：

1. `/api/v1/*` 原生接口，使用 `{code,data,message}` 信封和游标分页。
2. 根路径 Jellyfin 兼容接口，使用 Jellyfin DTO、offset 分页与标准 HTTP 状态码，
   覆盖 AV Scrape 的 Swift 与 Python 实际调用面。

兼容层共享同一份扫描索引和 `users.db` 用户数据，不复制目录数据库。
兼容路由清单由 `GET /api/v1/api-docs` 与管理页「接口文档」共同展示，
OpenAPI 由 `GET /api/v1/openapi.json` 输出。

认证：请求头 `Authorization: Bearer <token>`，或查询参数 `api_key`（便于播放器直接取流）。

### 5.1.1 媒体库与扫描

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | /api/v1/libraries | 库列表，含统计 |
| POST | /api/v1/libraries | 新增库（可同时指定多个根目录） |
| PATCH | /api/v1/libraries/{id} | 改名、开关、保护与清理策略 |
| DELETE | /api/v1/libraries/{id} | 从服务移除（不动磁盘） |
| GET | /api/v1/libraries/{id}/stats | 单库统计 |
| GET | /api/v1/libraries/{id}/roots | 库的根目录列表 |
| POST | /api/v1/libraries/{id}/roots | 追加根目录 |
| DELETE | /api/v1/libraries/{id}/roots | 移除根目录（不动磁盘） |
| POST | /api/v1/scan | 触发扫描（可指定库） |
| GET | /api/v1/scan/{taskId} | 扫描进度 |

### 5.1.2 条目与人物

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | /api/v1/items | 列表，游标分页，支持全部筛选维度 |
| GET | /api/v1/items/{id} | 详情 |
| GET | /api/v1/items/{id}/images/{type} | 本地图片，支持 maxWidth 缩放 |
| GET | /api/v1/items/{id}/related | **复合查询**：条目 + 演职人员 + 相似影片 + 相似演员 |
| GET | /api/v1/items/{id}/similar | 带分数与原因的相似条目 |
| GET | /api/v1/analysis/status | 特征数量、待处理任务与失败数 |
| GET | /api/v1/people | 人物列表 |
| GET | /api/v1/people/{id} | 人物详情 |
| GET | /api/v1/people/{id}/items | 该人物的作品（跨库聚合） |
| GET | /api/v1/people/{id}/related | **复合查询**：人物 + 作品 + 合作演员 + 相似演员 |
| GET | /api/v1/people/{id}/images/{type} | 演员图片 |
| GET | /api/v1/genres、/tags、/studios、/years | 维度取值与计数 |
| GET | /api/v1/changes?since=<unix> | 增量变更条目 |
| GET | /api/v1/incomplete | 元数据不完整条目（待补刮清单） |

### 5.1.3 文件维护

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | /api/v1/plans | 创建变更计划（不执行） |
| GET | /api/v1/plans/{id} | 计划详情与冲突项 |
| POST | /api/v1/plans/{id}/apply | 确认执行（幂等） |
| GET | /api/v1/operations | 审计日志 |

### 5.1.4 播放与用户数据（P2/P3）

| 方法 | 路径 | 说明 |
|---|---|---|
| POST | /api/v1/media/{id}/playback-info | 播放协商：客户端申报能力，服务返回直放或转码方案 |
| GET | /api/v1/media/{id}/stream | 直放（HTTP Range） |
| GET | /api/v1/media/{id}/transcode | 转码流（HLS） |
| GET | /api/v1/media/{id}/subtitles/{index} | 字幕（WebVTT） |
| POST | /api/v1/media/{id}/progress | 播放进度上报 |
| GET | /api/v1/user-data?item_id= | 读取用户数据 |
| POST | /api/v1/user-data | 写入进度 / 次数 / 收藏 |

**播放协商由服务端做**，与 Jellyfin 的思路一致但契约更简单：

```text
POST /api/v1/media/{id}/playback-info
  ← { device_id, max_width, max_height,
      video_codecs: ["h264","hevc"], audio_codecs: ["aac","eac3"],
      allow_transcode: true }

  → { mode: "direct",                 // 或 "transcode"
      url: "/api/v1/media/xxx/stream",
      container: "mkv",
      streams: [ {type, codec, width, height, language, channels} ],
      duration_ticks: 72000000000 }
```

好处：客户端不再需要实现 Jellyfin 那套 codec profile 与
`TranscodingUrl` 协商逻辑，只要"申报能力、照着做"。

### 5.1.5 服务状态

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | /health | 存活、条目数、最后扫描时间 |
| GET | /api/v1/status | 详细状态与统计 |
| GET | /api/v1/openapi.json | 接口自描述 |
| GET | /api/v1/events | SSE 事件推送（扫描进度、元数据变更、计划结果） |

**所有接口统一返回 `{ code, data, message }`**，错误码表见
[API 契约](API.md)。

### 5.2 查询约定

#### 5.2.1 ID 策略

对外 ID 与内部标识分离：

| 层 | 形式 | 用途 |
|---|---|---|
| 对外 | 32 位十六进制（UUID 风格，无短横线） | 客户端可见，跨版本稳定，满足 Jellyfin 的 `isGuid()` 判定 |
| 内部 | `uint32` 槽位 + 短哈希 | 索引热路径，避免长字符串作为 map 键 |

服务层维护 `公开ID ↔ 内部槽位` 的双向映射，转换是 O(1)。
内部短哈希用于快速定位与去重，不对外暴露。

#### 5.2.2 分页

原生接口使用**游标分页**，不用 offset：

```text
GET /api/v1/items?limit=50&cursor=eyJzb3J0IjoiU29ydE5hbWUiLCJpZCI6IjAwMWwifQ
→ { "items": [...], "next_cursor": "...", "total": 12345 }
```

- 游标是不透明字符串（base64 编码排序键 + 末位 ID），客户端不应解析
- 10 万条下 offset 分页会随翻页深度线性变慢（每次都要跳过 N 条），
  游标分页是常数开销
- `total` 可选：默认不计算（省一次全表计数），
  传 `with_total=true` 时才返回

**游标必须基于条目 ID，不能基于数组下标。**
扫描器重建索引后，条目在数组里的位置会变，下标语义随之失效；
而条目 ID 由路径派生、跨重建稳定。

```text
游标内容 = base64( { sort_key, last_item_id, index_version } )
  sort_key      排序字段的值（如 SortName）
  last_item_id  上一页最后一条的条目 ID
  index_version 索引版本号，仅用于检测陈旧游标
```

翻页时用 `last_item_id` 在预排序序列中二分定位起点，
因此翻页开销与页深度无关。

`index_version` 变化时（索引被重建），游标仍然可用——
只要排序键与该条目仍然存在。若该条目已被删除，
退化为按排序键继续查找，仍能返回正确结果。
只有当排序键本身不存在时，返回 `1006 游标无效`。

#### 5.2.3 字段策略

**默认返回完整字段**，不做激进裁剪：

- 列表接口默认返回条目的全部元数据（标题、简介、年份、类型、标签、
  工作室、演员、媒体流、图片标记、外部 ID 等）
- `fields` 参数是**可选的白名单**，用于极端场景（带宽敏感、嵌入式调用），
  不是默认行为
- 详情接口返回全部内容，包括媒体流明细与文件路径

理由：新接口面向程序调用（scrape、AI 工具、未来的推荐引擎），
一次调用拿全量可以减少往返次数；裁剪带来的字节节省通常小于多一次
往返的代价。兼容层则相反——需要保持 Jellyfin 的字段语义原样。

### 5.3 运维层 `/mnt/*`

仅本机/内网可达：日志级别、缓存刷新、数据库维护、备份触发。

### 5.4 客户端兼容策略

兼容层放在服务端。客户端把服务器地址切到 vfast 即可使用现有 Jellyfin 视图模型；
原生 `/api/v1/*` 继续供脚本、迁移工具和后续原生客户端使用。

```text
现有客户端  ──Jellyfin DTO──→  vfast 兼容层  ──→  同一索引 / users.db
新脚本      ──原生信封────→  vfast /api/v1/* ──→  同一索引 / users.db
```

兼容层保留 10.8 与 10.9+ 双路径、`UserId`、`TotalRecordCount` 和媒体库 GUID 映射；
这些差异集中在兼容 handler 中，不污染原生查询代码。

**`av_scrape` 的 Python 侧同样有 Jellyfin 耦合**，需要一起切换：

| 文件 | 耦合内容 |
|---|---|
| `actor/library.py` | 读取演员目录与人物元数据 |
| `util/library.py` | 触发媒体库扫描 |
| `actor/info.py` | 演员资料写回 |

改造量不大（这几处都是薄封装），但不能漏——否则 scrape 会继续
依赖 Jellyfin，Jellyfin 就无法下线。

**过渡期的双源问题**：切换期间客户端需要同时支持"元数据来自
vfast、播放走 Jellyfin"。做法是在客户端配置里把
`metadata_host` 与 `playback_host` 分开设置，默认都指向 vfast，
过渡期把 `playback_host` 指回 Jellyfin。

---

## 6. 播放服务（P2）

### 6.1 播放三态

**关键前提**：AVPlayer 不支持 Matroska 容器。现有客户端的直放能力声明为
`directPlayContainers: ["mp4", "m4v", "mov"]`，而库里主力格式是 mkv。
因此**直放覆盖不了主力格式**，播放必须区分三种模式：

| 模式 | 触发条件 | 服务端动作 | J3455 压力 |
|---|---|---|---|
| **Direct Play** | 容器与编码都支持（mp4/m4v/mov） | `http.ServeContent` Range 直读原文件 | 零 CPU，零内存 |
| **Direct Stream（Remux）** | 编码支持、容器不支持（**mkv 主力路径**） | ffmpeg `-c copy` 换容器 + HLS 分片 | CPU 很低，I/O 全量读 |
| **Transcode** | 编码也不支持（rmvb/avi 等老编码） | ffmpeg 重新编码 + HLS | 重，限并发 |

Remux 是主力路径，不是边角情况。设计要点：

- **`-c copy` 不重编码**，只重封装，J3455 完全可以扛 1080p 甚至 4K
- **HLS 分片是必须的**：纯流式 remux 无法高效支持随机定位，
  分片 + 关键帧索引才能让拖动进度条瞬时生效
- 瓶颈从 CPU 变成 **NAS 磁盘读带宽**（整个文件都要读一遍）
- 直放路径才是"零 CPU"，remux 路径有少量 CPU 占用

#### 6.1.1 直放链路

```text
POST /api/v1/media/{id}/playback-info
  ← 客户端申报能力 { video_codecs, audio_codecs, direct_play_containers,
                   max_width, max_height, allow_transcode }
  → { mode: "direct" | "remux" | "transcode",
      url, container, streams[], duration_ticks }

GET /api/v1/media/{id}/stream            （mode = direct）
  → http.ServeContent：Range / If-Modified-Since / 断点续传原生支持

GET /api/v1/media/{id}/transcode.m3u8    （mode = remux / transcode）
  → ffmpeg 子进程输出 HLS 分片
```

不自己实现 Range 解析，是这套设计能省下最多 bug 的一个决定。

#### 6.1.2 性能数字修正

早期版本把播放性能写成"CPU 接近 0、额外内存 0"，那只对 Direct Play 成立。
按 mkv 为主力库的实际口径：

| 场景 | 早期估计 | 修正后 |
|---|---|---|
| mp4 直放 | 零 CPU | 零 CPU（不变） |
| mkv remux | — | CPU 占用低但非零；I/O 读全量文件 |
| 播放期额外内存 | 0 | 转码/分片缓冲数十 MB（受并发限制约束） |
| 首帧延迟 | ~0.3s | 直放 ~0.3s；remux 需等首个分片，~1–2s |
| 拖动进度条 | 瞬时 | 直放瞬时；remux 跳到对应分片，~0.5s |

### 6.2 字幕

P2 仅支持外挂 `.srt` / `.ass` → WebVTT 转换，端点
`/Videos/{id}/{sourceId}/Subtitles/{index}/Stream.vtt`。内嵌字幕轨先在 PlaybackInfo 中声明存在，
但暂不提供流（P3 补）。

### 6.3 用户数据迁移

切换前从 Jellyfin 的 `library.db` 导出 `UserData`（PlaybackPositionTicks / PlayCount /
Played / IsFavorite），导入 `users.db`。这是一次性脚本，必须在切换前完成。

### 6.4 转码（P4，不阻塞切换）

客户端从 `PlaybackInfo` 读取 `TranscodingUrl` 与 `SupportsTranscoding`，
协商不通过时会走转码路径。因此服务端需要提供 Jellyfin 风格的转码端点。

```text
POST /Items/{id}/PlaybackInfo
  → MediaSources[]{
      SupportsDirectPlay: true,
      SupportsTranscoding: true,
      TranscodingUrl: "/Videos/{id}/master.m3u8?...",
      MediaStreams[], RunTimeTicks, Bitrate
    }
GET /Videos/{id}/master.m3u8?VideoCodec=h264&MaxWidth=...&AudioCodec=aac&...
  → ffmpeg 子进程输出 HLS 分片
```

**硬件加速**：ffmpeg 以 QSV 优先、VAAPI 次选、软件兜底，三级回退。
容器需挂载 `--device /dev/dri:/dev/dri`（与现网 Jellyfin 容器一致）。

```text
QSV   : -hwaccel qsv -c:v h264_qsv
VAAPI : -vaapi_device /dev/dri/renderD128 -vf format=nv12,hwupload -c:v h264_vaapi
软回退: libx264
```

**4K 支持与策略**

转码目标支持到 4K（最大 3840×2160），但**直放优先是硬策略**：

```text
1. 客户端能直放（含 4K HEVC）→ Range 直读，零转码
2. 客户端不能直放但源 ≤ 1080p → QSV 转码
3. 源是 4K 且客户端不能直放 → QSV 4K 转码（最后手段）
```

原因：J3455 的 QSV 虽然能解码 HEVC 4K 10bit 并编码 H.264/H.265，
但**4K 转码吞吐很低**（量级上只有个位数帧率）。
因此：

- 4K 转码**不与直放竞争**，只有协商失败才进入
- **同时最多 1 路 4K 转码**（并发上限按分辨率分档：4K×1、1080p×2、720p×3）
- 4K 源转 H.264 输出体积会暴涨，默认输出 H.265（`hevc_qsv`），
  仅在客户端明确不支持 HEVC 时才转 H.264
- J3455 **无 AV1 硬件加速**，AV1 素材只能软解，速度不可接受——
  这类源建议直接提示"客户端不支持"，而不是硬转

**代价**：转码是整个方案里最重的一块。需要处理 ffmpeg 进程生命周期、
按需分片、会话超时回收、客户端断连清理、字幕烧录、并发转码数限制。
建议作为独立子包 `internal/transcode`，进程管理不侵入主服务。

**软件兜底只能实时处理到 720p**

容器没挂到 `/dev/dri` 时只剩软件后端。实测 J3455 上的软件转码吞吐：

| 源 | 输出 | 产出速度（媒体时间 ÷ 墙钟时间） |
|---|---|---|
| 1080p VC1 | 1080p H.264 | 0.70x（跟不上实时） |
| 1080p VC1 | 720p H.264 | 0.95x ~ 1.15x（勉强跟上） |
| 4K VP9 | 720p H.264 | 0.50x（跟不上实时） |
| 4K VP9 | 360p H.264 | 0.80x（跟不上实时） |

因此软件后端的转码输出统一压到 **1280×720**：再高播放器就得一段一段地等。
有 QSV/VAAPI 时不压，输出分辨率由客户端请求决定（客户端按能力请求 1080p）。
AV1 与 VP9 这类没有硬件解码的源，在软件后端上无法实时播放，
属于"服务端能力不足"，应提示用户开启硬件加速而不是硬转。

另有一条硬约束：**同一时刻只能有一个转码会话在跑**。实测第二个转码会话
会把主会话从 0.95x 拖到 0.78x，主播放缓冲耗尽后直接停住；
客户端不要为缩略图、定位预热另开转码会话。

### 6.4.1 备份

备份由服务内调度器执行，频率与保留策略可配置，不依赖外部 cron：

```json
{
  "backup": {
    "enabled": true,
    "schedule": "daily",              // hourly / daily / weekly / cron 表达式
    "at": "03:30",
    "retention": 7,                   // 保留份数
    "targets": ["users.db", "images/", "config.json"],
    "destination": "/volume1/backup/vfast/",
    "compress": true
  }
}
```

| 项 | 规则 |
|---|---|
| 备份内容 | `users.db`（不可再生，必须）+ 受管图片 + 配置；`catalog.db` 可选（可重建） |
| 原子性 | 打包到临时文件 → fsync → rename 到最终名 |
| 保留 | 按份数滚动删除超期的备份 |
| 结果 | 每次备份写一行审计记录（大小、耗时、成功与否） |
| 失败处理 | 失败只记录与告警，不影响服务运行；连续失败需在状态接口暴露 |

备份完成后可触发一次校验（解包检查可读性），避免产出损坏的备份。

### 6.5 部署形态

Container Manager 容器，与现网 Jellyfin 容器并存（过渡期）再接管。

```text
镜像构建（x86_64，DS918+ 原生架构）
  CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o vfast ./cmd/vfast
  → FROM scratch，约 25MB，含静态二进制

挂载
  /volume1/media      :ro     媒体目录（只读，扫描与直放）
  /volume1/docker/vfast/db  :rw   catalog.db + users.db（本地卷，非网络挂载）
  /dev/dri            :rw     仅 P3 转码需要

环境变量
  MEDIALITE_CONFIG    配置 JSON 路径
  MEDIALITE_LISTEN    监听地址，默认 :8096

交叉编译目标
  linux/amd64  （DS918+，主力）
  linux/arm64  （备用/未来换机）
```

**媒体目录需要可写挂载**：服务提供重命名、移动、清理的文件维护接口，
因此必须能写媒体目录。为了把风险关进笼子：

- 所有文件变更走"计划 → 执行"两阶段，执行前必须显式确认
- 校验路径必须在库根目录内，禁止路径穿越
- 媒体正片不可删除，只有白名单类别（字幕、样片、旧 NFO、临时文件）可清理
- 每次变更落审计日志（谁、何时、从哪到哪、结果）
- 同卷移动用 `rename`（原子）；跨卷移动走 copy → fsync → rename → 删源
- 每个变更步骤有唯一 ID，可重复执行而不出错（崩溃后可续跑）

**ffmpeg 依赖**：P2 直放不需要 ffmpeg（仅探测阶段可选）。
P3 转码需要在镜像内加入 ffmpeg 二进制（含 qsv/vaapi 支持），
镜像体积会从 ~25MB 增至 ~150MB。

---

## 7. 规模与性能估算

以下均为**估算**，标注了假设，可在实现后用同一数据集实测校准。

### 7.1 代码量

| 模块 | 估算行数（Go） | 说明 |
|---|---|---|
| config | 200 | 配置、命令行、默认值 |
| model | 200 | 领域模型与 ID 派生 |
| sidecar | 700 | NFO + JSON 双格式解析与写出、往返一致、schema 版本 |
| scanner | 700 | 并行遍历、目录剪枝、指纹、路径规范化 |
| store | 900 | SQLite 层、schema、查询构造 |
| index | 1200 | 内存列存索引、posting、相似关系、游标分页 |
| api（原生 + 运维 + SSE） | 1500 | 端点、手写 JSON 序列化、事件推送 |
| api（错误码与契约） | 300 | 统一信封、code 表、参数校验 |
| stream | 600 | Range 直放、remux 分片、图片缩放、字幕转换 |
| transcode | 1800 | ffmpeg 进程管理、HLS、QSV/VAAPI 协商、会话回收 |
| identity | 400 | 内容指纹、身份配对、用户数据迁移、别名 |
| plan（文件维护） | 800 | 计划生成、校验、执行、幂等、审计 |
| images | 500 | 受管存储、上传、缩略图缓存 |
| backup | 300 | 调度、打包、校验、保留策略 |
| series | 400 | 剧集/季/分集、多版本 |
| migrate | 300 | 从 Jellyfin library.db 导出导入用户数据 |
| userdata | 300 | 进度/收藏读写与迁移 |
| main / CLI / 日志 | 250 | |
| **实现小计** | **约 10250** | |
| 测试 | 2500 | 单测 + 接口契约测试 + 基准 + 往返幂等断言 |
| **合计** | **约 12750 行** | |

对比参照：Jellyfin 本体约百万行 C#；`av_scrape` 现有 Python 代码约 2835 个 .py 文件。

**结论：规模约为 Jellyfin 的 1/80。** 这是"替换"在工程量上真正可行的原因——
不是重写一个媒体服务器，而是只写"文件侧 + 查询 + 播放"这一段。
代码量比早期估计上调，原因是补入了身份合并、多版本、剧集、
文件维护计划、受管图片、备份调度、SSE 推送等能力。
其中转码仍是最接近"重新发明"的部分。

### 7.2 运行时体积与资源

| 项目 | Jellyfin（典型量级） | vfast（预估） |
|---|---|---|
| 部署体积 | 自包含 .NET 约 200–400MB / 容器镜像 1GB+ | 静态二进制 **18–25MB**（含纯 Go SQLite 驱动）；容器镜像 `scratch` 可 < 30MB |
| 镜像 | .NET 运行时 + 依赖 | `FROM scratch`，零依赖 |
| 运行依赖 | .NET 运行时 | **无**（静态链接，不需要 glibc） |
| 常驻内存（空闲） | 200–500MB | **25–60MB** |
| 扫描期内存峰值 | 可达 1GB+ | 60–120MB |
| 冷启动 | 10–30s | **< 200ms** |
| 数据库体积（10 万部） | library.db 约 1–2GB | catalog.db 约 **250–400MB** |
| 附加目录 | metadata/、cache/、thumbnails/、logs/ 多份 | 仅两个 .db 文件 |

数据库体积差异的来源：Jellyfin 为每个条目存大量 JSON blob（MediaStreams、Images、
Person 列表重复冗余），本方案按列拆表 + 关联表存储。

### 7.3 查询性能（10 万条基准）

目标数据集：10 万部影片，25 万条人物关联，40 万条标签关联。
查询全部由内存索引承担，不经 SQLite。

| 操作 | Jellyfin（典型观感） | vfast 目标（p99） |
|---|---|---|
| `/Items` 分页（带 People/Genres/Studios/Images） | 100–500ms | **< 0.5ms** |
| 按演员筛选 | 全表扫描，常 > 1s | **< 2ms** |
| 搜索（SearchTerm） | 数十至数百 ms | **< 1ms** |
| `/Persons` 全量分页 | 数百 ms | **< 0.5ms** |
| `/Items/Filters` | 数十至数百 ms | **< 1ms** |
| 冷扫（10 万条，机械盘） | 数分钟至十几分钟 | **10–25s** |
| 增量重扫（改 1 个文件） | 仍然全量 | **< 300ms** |
| 冷启动（SQLite 载入索引） | 10–30s | **1–3s** |
| 常驻内存 | 200–500MB | **60–110MB** |

性能差距的来源不是"Go 比 C# 快"，而是四件事：

1. **查询在内存里**——列存 + arena + posting，无 B-tree 遍历、无页拷贝、无 GC 压力。
2. **目录树剪枝**——未变动子树完全不 readdir/stat，增量复杂度 O(变化目录数)。
3. **不联网**——Jellyfin 扫描时会对每个文件探测元数据提供器；本方案只读本地 NFO。
4. **零拷贝输出**——播放走 sendfile；JSON 手写序列化。

### 7.3.1 性能验证计划

目标值是设计目标，必须实测。P1 结束后在真实库上测：

```text
基准 1：冷扫 10 万条（清空页缓存或断电重启后）
基准 2：增量重扫（touch 一个 NFO）
基准 3：/Items 分页 1 万次，记录 p50/p99/p99.9
基准 4：按演员筛选 1 万次
基准 5：常驻内存（RSS）与扫描峰值
基准 6：并发 100 请求下的 QPS 与错误率
```

任何一项不达标，按瓶颈回退到对应层优化，而不是整体推倒。

### 7.4 播放

| 场景 | Jellyfin | vfast |
|---|---|---|
| 首帧延迟（mp4 直放） | ~1s | **~0.3s** |
| 首帧延迟（mkv remux 主力路径） | ~1–2s | **~1–2s**（等首个分片，与现状持平） |
| 播放期 CPU（直放） | 0 | **0** |
| 播放期 CPU（remux，`-c copy`） | 低 | **低但非零** |
| 播放期额外内存 | 转码时 200–500MB | remux 分片缓冲数十 MB |
| 拖动进度条 | 转码模式需重起转码 | 直放瞬时；remux 跳分片 ~0.5s |
| 磁盘读带宽 | 全量读 | 全量读（remux 无法避免） |

**结论修正**：因为主力格式是 mkv 且 AVPlayer 不支持它，
"播放期 CPU 接近 0"这个早期结论只在 mp4 库成立。
真实收益是**省掉重编码**（remux 只重封装），
以及**省掉 Jellyfin 的常驻开销**——播放侧的净收益比早期估计保守。

---

## 8. 与 Jellyfin 的总体对比

| 维度 | Jellyfin | vfast |
|---|---|---|
| 常驻内存 | 200–500MB | 60–110MB（10 万条全内存索引） |
| 冷启动 | 10–30s | 1–3s（SQLite 载入索引） |
| 10 万条冷扫 | 分钟级 | 10–25s |
| 增量重扫 | 全量 | < 300ms |
| 列表查询 p99 | 100–500ms | < 0.5ms |
| 播放数据拷贝 | 用户态中转（转码时） | sendfile 零拷贝 |
| 转码 | 支持 | **不支持**（主要差距） |
| 字幕烧录 / 多字幕轨 | 支持 | 仅外挂转 VTT |
| 联网刮削 | 内置提供器 | 无（NFO 为唯一来源） |
| DLNA / 直播 TV / 插件 / 移动端 | 支持 | **无** |
| 运维复杂度 | 需 .NET 运行时，配置面大 | 单二进制，无依赖 |
| 自研维护成本 | 社区维护 | **自己维护** |

**会更好的**：资源占用、启动速度、扫描速度、查询延迟、播放首帧与拖动响应。

**会变差的**：功能覆盖面。凡是依赖转码、插件、移动端 App、DLNA、联网刮削的场景，
自建方案都是退步。这决定了 P1 阶段必须保留 Jellyfin 并存。

---

## 9. 风险

| 风险 | 影响 | 对策 |
|---|---|---|
| 自研长期维护 | Jellyfin 升级带来的兼容问题消失，但自己的 bug 要自己修 | 严格分层：兼容层薄、领域模型稳；客户端用到的端点固化成契约测试 |
| 转码质量倒退 | 软转在 J3455 上带不动 1080p+，属于功能倒退 | P3 必须实现 QSV/VAAPI，容器挂载 `/dev/dri`；软转仅作兜底 |
| 转码实现复杂度 | ffmpeg 进程管理是最大不确定性来源 | 独立子包隔离；先做直放，P3 单独排期并预留缓冲 |
| 用户数据丢失 | 播放进度被清零 | users.db 独立 + 定期备份 + 切换前从 Jellyfin 导出迁移 |
| SQLite 放在网络挂载上 | 文件锁不可靠，写阻塞或损坏 | DB 固定放本地卷；媒体目录只读挂载 |
| NFO 质量参差 | 元数据缺失 | 无 NFO 条目也入库（占位），由 scrape 补齐后重扫 |
| 兼容层漂移 | 客户端升级后接口对不上 | 把客户端用到的端点固化成契约测试 |

---

## 10. 分期路线

### P1：元数据服务（当前阶段）

按"性能优先"排序，先做能被测量的部分：

1. **内存索引**（列存 + arena + posting）：查询性能的地基，先定接口与数据结构
2. **SQLite 持久层** + schema + 迁移：只负责写入与恢复
3. **sidecar 解析器**（NFO + JSON 双格式，往返一致）
4. **并行扫描器 + 目录树剪枝 + 指纹**：扫描性能的核心
5. **sidecar 生成器**（按配置写出 NFO / JSON，写入记账防自激）
6. **原生 API**（`/api/v1/*`）：手写 JSON 序列化
7. **基准测试**：10 万条合成数据集，跑 §7.3.1 的六项基准

**产出**：文件信息分类整理完成 + 亚毫秒查询接口可用；Jellyfin 不受影响。

### P2：播放接管

由于 Jellyfin 直接下线，P2 是**切换的前置条件**，不再是可选项。

1. ffprobe 抽流 + MediaStreams 落库
2. `/api/v1/media/{id}/stream` Range 直放（sendfile 零拷贝）
3. **remux 路径（主力）**：ffmpeg `-c copy` + HLS 分片，支持随机定位
4. `/api/v1/media/{id}/playback-info` 服务端协商（direct / remux / transcode 三态）
5. 播放进度上报与 `users.db` 写入
6. 字幕外挂转 VTT
7. 受管图片存储 + 上传接口

### P3：迁移与切换

1. 迁移程序：从 Jellyfin 导出用户数据、演员资料、演员图片并导入
2. 客户端切换：元数据与播放同时指向 vfast
3. 观察 2–3 天
4. 停掉并移除 Jellyfin 容器（数据备份保留）

### P4（可选）：转码

QSV / VAAPI 硬转 + HLS。见 §6.4。不阻塞切换——
没有转码时，客户端直放不兼容的格式会失败，
届时再排期。

---

## 11. 待确认事项

已确认：替代、用户数据存服务端、P2+P3 播放、NAS 本机部署、
实现服务端 Jellyfin 兼容层、图片由服务托管、
Jellyfin 直接下线、NFO+JSON 双格式 sidecar、
转码支持 4K、备份频率与保留策略可配置、NFO 只做 Jellyfin 变体。

剩余待定：

1. **备份的落地位置**——`/volume1/backup/` 与媒体卷分开还是同卷？
   同卷省空间、跨卷更安全（媒体卷损坏时备份同时丢失）。
2. **转码最长时长**——单次会话最长允许转多久，超时如何处理。
