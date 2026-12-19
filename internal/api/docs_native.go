package api

import (
	"fmt"
	"net/http"
)

func nativeDocError(code int, description string) apiDocResponse {
	return apiDocResponse{
		Status: codeStatus[code], ContentType: "application/json",
		Description: description,
		Example:     fmt.Sprintf(`{"code":%d,"data":null,"message":%q}`, code, codeMessages[code]),
	}
}

func nativeAPIDetails() map[string]apiDocDetail {
	details := make(map[string]apiDocDetail)
	set := func(method, path, description, example string, parameters ...apiDocParameter) {
		details[method+" "+path] = apiDocDetail{
			Parameters: parameters,
			Responses: []apiDocResponse{{
				Status: http.StatusOK, ContentType: "application/json",
				Description: description, Example: `{"code":0,"data":` + example + `,"message":"ok"}`,
			}},
		}
	}
	setBody := func(method, path, description, example, body string, requiredContentType bool, parameters ...apiDocParameter) {
		set(method, path, description, example, parameters...)
		key := method + " " + path
		detail := details[key]
		detail.RequestContentType = "application/json"
		detail.RequestExample = body
		detail.RequestHeaders = append(detail.RequestHeaders, apiDocHeader{
			Name: "Content-Type", Required: requiredContentType,
			Description: "请求体使用 JSON 编码。", Example: "application/json",
		})
		detail.Responses = append(detail.Responses,
			nativeDocError(CodeInvalidParam, "参数格式或取值不合法，实际错误信息可能包含 data.error。"),
			nativeDocError(CodeInvalidBody, "请求体不是合法 JSON 或包含不支持的字段。"),
			nativeDocError(CodeBodyTooLarge, "请求体超过接口限制。"))
		if requiredContentType {
			detail.Responses = append(detail.Responses, nativeDocError(CodeUnsupportedMedia, "请求头 Content-Type 不是 application/json。"))
		}
		details[key] = detail
	}
	addErrors := func(method, path string, errors ...apiDocResponse) {
		key := method + " " + path
		detail := details[key]
		detail.Responses = append(detail.Responses, errors...)
		details[key] = detail
	}
	query := func(name, kind, description string) apiDocParameter {
		return apiDocParameter{name, "query", kind, false, description}
	}
	path := func(name, description string) apiDocParameter {
		return apiDocParameter{name, "path", "string", true, description}
	}
	body := func(name, kind, description string, required bool) apiDocParameter {
		return apiDocParameter{name, "body", kind, required, description}
	}
	id := path("id", "目标资源 ID。")
	planResponse := `{"id":"plan-example","library":"movies","status":"ready","summary":{"steps":1,"conflicts":0,"bytes_affected":0},"steps":[{"id":"step-example","kind":"mkdir","state":"pending"}],"conflicts":[]}`
	setBody("POST", "/api/v1/plans", "保存文件维护预览。", planResponse,
		`{"library":"movies","steps":[{"kind":"mkdir","path":"organized"}]}`, true,
		body("library", "string", "源媒体库 ID。", true), body("steps", "array", "维护步骤列表。", true))
	set("GET", "/api/v1/plans/{id}", "查询计划和步骤。", planResponse, id)
	addErrors("GET", "/api/v1/plans/{id}", nativeDocError(CodePlanNotFound, "计划不存在。"))
	set("POST", "/api/v1/plans/{id}/apply", "执行已确认的计划。", `{"id":"plan-example","status":"applied"}`, id)
	addErrors("POST", "/api/v1/plans/{id}/apply",
		nativeDocError(CodePlanNotFound, "计划不存在。"), nativeDocError(CodePlanBusy, "已有操作占用媒体库。"),
		nativeDocError(CodePlanPartial, "部分步骤已执行。"))
	set("GET", "/api/v1/operations", "返回文件操作的审计记录。", `{"items":[]}`,
		query("plan_id", "string", "仅返回指定计划。"), query("limit", "integer", "返回 1–1000 条，默认 100。"))
	set("GET", "/api/v1/duplicates", "检测疑似重复影片，融合番号/元数据匹配与零模型视觉特征，并给出推荐保留项与可回收字节数。",
		`{"groups":[],"total_groups":0,"total_duplicate_items":0,"reclaimable_bytes":0,"offset":0,"limit":50}`,
		query("library", "string", "媒体库 ID，逗号分隔。"),
		query("mode", "string", "检测模式：all（默认）、visual 或 metadata。"),
		query("min_score", "number", "视觉相似度阈值 0.5–1.0，默认 0.90。"),
		query("max_phash_distance", "integer", "采样帧 pHash 汉明距离上限 0–32，默认 8。"),
		query("limit", "integer", "返回分组数量 1–200，默认 50。"),
		query("offset", "integer", "起始偏移，默认 0。"))
	addErrors("GET", "/api/v1/duplicates",
		nativeDocError(CodeLibraryNotFound, "指定的媒体库不存在。"),
		nativeDocError(CodeInvalidParam, "mode、min_score、max_phash_distance、limit 或 offset 格式非法。"),
		nativeDocError(CodeOutOfRange, "阈值或分页参数超出允许范围。"))
	setBody("POST", "/api/v1/duplicates/cleanup-plan", "为待删除的重复条目生成两阶段文件维护计划，需再调用 POST /api/v1/plans/{id}/apply 执行。",
		planResponse, `{"library":"movies","keep_item_id":"<keep-id>","delete_item_ids":["<dup-id>"]}`, true,
		body("library", "string", "目标媒体库 ID；省略时自动从待删条目推断。", false),
		body("keep_item_id", "string", "可选保留条目 ID，用于防误删校验。", false),
		body("delete_item_ids", "array", "待清理的重复条目 ID 列表，1–128 项。", true))
	addErrors("POST", "/api/v1/duplicates/cleanup-plan",
		nativeDocError(CodeMissingParam, "delete_item_ids 为空。"),
		nativeDocError(CodeNotFound, "条目不存在。"),
		nativeDocError(CodeLibraryNotFound, "媒体库不存在。"),
		nativeDocError(CodeOutOfRange, "待清理条目超过 128 项。"))
	set("GET", "/api/v1/diagnostics/storage", "返回各媒体库与根目录的磁盘总容量、剩余空间、媒体占用以及体积最大的条目排行。",
		`{"libraries":[],"total_media_bytes":0,"total_items":0,"total_media_sources":0,"largest_items":[]}`,
		query("library", "string", "可选媒体库 ID。"),
		query("top_limit", "integer", "最大条目排行数量 1–200，默认 20。"))
	addErrors("GET", "/api/v1/diagnostics/storage",
		nativeDocError(CodeLibraryNotFound, "媒体库不存在。"),
		nativeDocError(CodeInvalidParam, "top_limit 不是整数。"),
		nativeDocError(CodeOutOfRange, "top_limit 超出 1–200。"))
	set("GET", "/api/v1/diagnostics/health", "返回媒体库元数据完整度统计、孤儿媒体文件（无 sidecar）与孤儿 sidecar（无视频）。",
		`{"summary":{"total_items":0,"complete_items":0,"incomplete_items":0,"orphan_media_count":0,"orphan_sidecar_count":0,"missing_by_field":{}},"orphan_media":[],"orphan_sidecars":[]}`,
		query("library", "string", "可选媒体库 ID。"),
		query("limit", "integer", "孤儿列表返回数量 1–500，默认 50。"),
		query("include_orphan_sidecars", "boolean", "是否扫描磁盘孤儿 sidecar，默认 true。"))
	addErrors("GET", "/api/v1/diagnostics/health",
		nativeDocError(CodeLibraryNotFound, "媒体库不存在。"),
		nativeDocError(CodeInvalidParam, "limit 或 include_orphan_sidecars 格式非法。"),
		nativeDocError(CodeOutOfRange, "limit 超出 1–500。"))
	set("GET", "/api/v1/backups", "列出备份目录中的全部归档及保留策略。",
		`{"dir":"/data/backups","retain_count":7,"include_images":true,"items":[]}`)
	setBody("POST", "/api/v1/backups", "立即执行一次原子备份、完整性校验并按保留策略清理旧归档。",
		`{"id":"backup-20261212-030000-a1b2c3d4","filename":"backup-20261212-030000-a1b2c3d4.tar.gz","created_at":1760000000,"trigger":"manual","size_bytes":4096,"sha256":"<sha256>","file_count":2,"verified":true,"files":[]}`,
		`{"include_images":true,"retain_count":7}`, false,
		body("include_images", "boolean", "是否包含受管图片目录；省略时沿用设置。", false),
		body("retain_count", "integer", "保留最新份数 0–365；省略时沿用设置。", false))
	addErrors("POST", "/api/v1/backups",
		nativeDocError(CodeOutOfRange, "retain_count 超出 0–365。"),
		nativeDocError(CodeBackupTargetInvalid, "备份目标目录不可写。"),
		nativeDocError(CodeBackupVerifyFailed, "备份生成后校验失败。"),
		nativeDocError(CodeBackupFailed, "备份创建失败。"))
	set("GET", "/api/v1/backups/{id}", "返回单个备份归档的完整文件清单。",
		`{"id":"backup-20261212-030000-a1b2c3d4","filename":"backup-20261212-030000-a1b2c3d4.tar.gz","created_at":1760000000,"trigger":"manual","size_bytes":4096,"sha256":"<sha256>","file_count":2,"verified":true,"files":[]}`,
		id)
	addErrors("GET", "/api/v1/backups/{id}", nativeDocError(CodeNotFound, "备份不存在。"), nativeDocError(CodeInvalidParam, "备份 ID 非法。"))
	set("POST", "/api/v1/backups/{id}/verify", "校验归档 SHA-256、成员文件哈希与 users.db SQLite 完整性。",
		`{"id":"backup-20261212-030000-a1b2c3d4","valid":true,"archive_sha256":"<sha256>","checked_files":2,"sqlite_integrity_ok":true}`,
		id)
	addErrors("POST", "/api/v1/backups/{id}/verify", nativeDocError(CodeNotFound, "备份不存在。"),
		nativeDocError(CodeInvalidParam, "备份 ID 非法。"),
		nativeDocError(CodeBackupVerifyFailed, "归档损坏或校验失败。"))
	setBody("POST", "/api/v1/backups/{id}/restore", "先校验备份再执行预览（dry_run=true）或原子恢复（confirm=true）。",
		`{"id":"backup-20261212-030000-a1b2c3d4","dry_run":true,"verified":true,"restored_files":["users.db","settings.json"],"restart_required":true}`,
		`{"dry_run":true,"confirm":false}`, true, id,
		body("dry_run", "boolean", "为 true 时仅预览将恢复的文件，不修改磁盘。", false),
		body("confirm", "boolean", "执行实际恢复时必须为 true。", false))
	addErrors("POST", "/api/v1/backups/{id}/restore", nativeDocError(CodeNotFound, "备份不存在。"),
		nativeDocError(CodeBackupVerifyFailed, "归档校验失败，已拒绝恢复。"))
	set("DELETE", "/api/v1/backups/{id}", "删除指定备份归档。", `{"id":"backup-20261212-030000-a1b2c3d4","deleted":true}`, id)
	addErrors("DELETE", "/api/v1/backups/{id}", nativeDocError(CodeNotFound, "备份不存在。"), nativeDocError(CodeInvalidParam, "备份 ID 非法。"))
	set("GET", "/api/v1/items/{id}/subtitles", "列出条目指定媒体源的全部外挂与内嵌字幕轨及提取地址。",
		`{"item_id":"<item-id>","media_source_id":"<source-id>","items":[{"index":2,"codec":"subrip","language":"chi","is_external":false,"is_default":true,"is_forced":false,"format":"vtt","supported":true,"url":"/api/v1/items/<item-id>/subtitles/2.vtt?media_source_id=<source-id>","playlist_url":"/api/v1/items/<item-id>/subtitles/2.m3u8?media_source_id=<source-id>"}]}`,
		id, query("media_source_id", "string", "可选媒体源 ID；省略时使用默认媒体源。"))
	addErrors("GET", "/api/v1/items/{id}/subtitles",
		nativeDocError(CodeMediaNotFound, "条目不存在。"),
		nativeDocError(CodeMediaSourceMissing, "指定媒体源不存在。"),
		nativeDocError(CodeNoPlayableSource, "条目没有可播放的媒体源。"))
	setBody("POST", "/api/v1/items/{id}/subtitles", "上传外挂字幕到影片所在目录并更新条目字幕索引。",
		`{"item_id":"<item-id>","media_source_id":"<source-id>","filename":"Example.zh.srt","path":"/media/Example.zh.srt","language":"zh","format":"srt","existed":false,"index":3}`,
		`{"language":"zh","format":"srt","content":"MQowMDowMDowMSwwMDAgLS0+IDAwOjAwOjAzLDAwMApIZWxsbwo=","overwrite":false}`, true,
		id,
		body("media_source_id", "string", "可选媒体源 ID；省略时使用默认媒体源。", false),
		body("language", "string", "字幕语言标签（如 zh、zh-CN、en），默认 zh。", false),
		body("format", "string", "字幕格式：srt、vtt、ass 或 ssa，默认 srt。", false),
		body("content", "string", "Base64 编码的字幕文件内容（上限 4 MiB）。", true),
		body("overwrite", "boolean", "目标字幕已存在时是否覆盖，默认 false。", false))
	addErrors("POST", "/api/v1/items/{id}/subtitles",
		nativeDocError(CodeMediaNotFound, "条目不存在。"),
		nativeDocError(CodeMediaSourceMissing, "指定媒体源不存在。"),
		nativeDocError(CodeNoPlayableSource, "条目没有可播放的媒体源。"),
		nativeDocError(CodeInvalidParam, "字幕格式、语言标签或内容无效。"),
		nativeDocError(CodeBodyTooLarge, "字幕体积超过上限。"),
		nativeDocError(CodeForbidden, "目标路径超出媒体库根目录。"))
	userID := query("user_id", "string", "用户 ID；省略时使用默认用户。UserId 是兼容别名。")
	limit := query("limit", "integer", "返回数量；默认 50，最大 500，非正数使用默认值。")
	cursor := query("cursor", "string", "上一页返回的 next_cursor；原样传回并进行 URL 编码。")
	relationLimit := query("limit", "integer", "返回数量 1–200；默认 20。")
	notFound := nativeDocError(CodeNotFound, "目标资源不存在。")
	personalRating := body("rating", "number|null", "个人评分，1 至 5 星，每半星一档。null 清除评分，省略时保留原值。", false)

	set("GET", "/health", "服务健康状态和索引概况；last_scan_at 为 Unix 秒。", `{"status":"ok","items":0,"people":0,"analyzed":0,"last_scan_at":0}`)
	details["GET /admin"] = apiDocDetail{Responses: []apiDocResponse{{
		Status: http.StatusOK, ContentType: "text/html; charset=utf-8", Description: "返回内嵌管理页面 HTML；页面本身无需认证，页面操作 API 时需要令牌。",
	}}}
	set("GET", "/api/v1/status", "运行时间、索引规模、各条目类型数和版本；时间戳为 Unix 秒。playable_items 是可播放的视频条目数（影片与分集），titles 是影片与剧集标题数（同一剧集只计一次），因此 titles 不大于 playable_items。",
		`{"version":"0.1.0-dev","uptime_seconds":12,"items":0,"playable_items":0,"titles":0,"people":0,"libraries":0,"types":{},"analyzed":0,"index_version":1,"last_scan_at":0}`)
	set("GET", "/api/v1/metrics", "服务运行指标与性能遥测面板（F7.3）：返回请求量、错误数、状态码分布、全局与高频路由 P50/P95/P99 延迟、缩略图内存缓存命中率与 Go 运行时内存。",
		`{"uptime_seconds":12,"in_flight":1,"total_requests":100,"error_requests":0,"status_counts":{"2xx":100,"3xx":0,"4xx":0,"5xx":0},"latency_ms":{"avg":2.5,"p50":1.0,"p95":8.0,"p99":16.0},"top_routes":[],"cache":{"thumbnails":{"memory_bytes":0,"max_memory_bytes":67108864,"entries":0,"hits":0,"memory_hits":0,"disk_hits":0,"misses":0}},"index":{"items":0,"people":0,"analyzed":0,"libraries":0},"runtime":{"goroutines":12,"heap_alloc_bytes":1048576,"sys_bytes":8388608,"num_gc":2}}`)
	set("GET", "/api/v1/overview", "全库条目、影片和观看行为统计。playable_items 是可播放的视频条目数（影片与分集），titles 是影片与剧集标题数（同一剧集只计一次）。watched_milliseconds 为所选用户的影片累计观看毫秒数。playback_metrics 为服务启动以来直放、Remux、转码的协商次数和平均协商毫秒数。",
		`{"items":0,"playable_items":0,"titles":0,"movies":0,"series":0,"episodes":0,"people":0,"actors":0,"tags":0,"studios":0,"genres":0,"favorites":0,"played":0,"resume":0,"plays":0,"watched_milliseconds":0,"sessions":0,"recent_7d":0,"recent_30d":0,"with_overview":0,"with_images":0,"total_hours":0,"average_rating":0,"user_id":"<user-id>","libraries":[],"years":[],"decades":[],"top_genres":[],"top_tags":[],"top_studios":[],"top_actors":[],"ratings":[],"runtimes":[]}`, userID)
	set("GET", "/api/v1/home", "单次聚合跨库首页数据：最近新增未看、最近播放、续播列表及观看汇总统计，替代客户端按库并发拼装。",
		`{"user_id":"<user-id>","library_ids":["movies"],"type":"Movie","stats":{"total_items":10,"watched_items":3,"unwatched_items":7,"favorite_items":2,"resume_count":1},"latest_unwatched":[],"recently_played":[],"resume":[]}`,
		userID, query("library", "string", "媒体库 ID，多个值以逗号分隔；省略时统计全部库。"),
		query("type", "string", "Movie、Series、Season 或 Episode；默认 Movie。"),
		query("limit", "integer", "最近新增未看与最近播放各自返回条数 1–200，默认 56。"),
		query("resume_limit", "integer", "续播列表返回条数 1–200，默认 12。"))
	addErrors("GET", "/api/v1/home",
		nativeDocError(CodeLibraryNotFound, "指定的媒体库不存在。"),
		nativeDocError(CodeInvalidParam, "用户、类型、limit 或 resume_limit 参数非法。"),
		nativeDocError(CodeOutOfRange, "limit 或 resume_limit 超出 1–200。"))
	set("GET", "/api/v1/discovery", "单次返回跨库去重的四行发现推荐：daily（今日推荐）、diverse（换换口味）、rewatch（重温提醒）与 gems（遗珠发现），共用同一份用户画像与负反馈上下文。",
		`{"user_id":"<user-id>","library_ids":["movies"],"day":"2026-02-03","seed_count":5,"daily":[],"diverse":[],"rewatch":[],"gems":[]}`,
		query("user_id", "string", "读取谁的观看记录；省略时使用默认用户。"),
		query("library", "string", "媒体库 ID，逗号分隔；library_id 为兼容别名。"),
		query("limit", "integer", "每行返回条数 1–200，默认 16。"),
		query("min_rating", "number", "重温行评分下限 1–5，默认 4。"),
		query("shuffle_seed", "integer", "遗珠行确定性扰动种子，默认 0。"),
		query("seed_limit", "integer", "画像种子数量 1–200，默认 50。"),
		query("track", "boolean", "设为 false 时不记录曝光。"))
	addErrors("GET", "/api/v1/discovery",
		nativeDocError(CodeLibraryNotFound, "指定的媒体库不存在。"),
		nativeDocError(CodeInvalidParam, "用户或数值参数非法。"),
		nativeDocError(CodeOutOfRange, "limit、seed_limit 或权重超出范围。"))
	set("GET", "/api/v1/search", "跨可见媒体库一次检索影片与人物，按匹配度（精确 > 前缀 > 包含）排序，并附带人物在所选库范围内的影片数。",
		`{"query":"Example","library_ids":["movies"],"items":[],"total_items":0,"people":[],"total_people":0}`,
		query("q", "string", "搜索关键词（必填，非空）。"),
		query("library", "string", "媒体库 ID，多个值以逗号分隔。"),
		query("type", "string", "可选条目类型：Movie、Series、Season 或 Episode。"),
		query("person_type", "string", "可选人物职业过滤（如 Actor），逗号分隔。"),
		userID,
		query("item_limit", "integer", "条目返回上限 0–100，默认 20；movie_limit 为兼容别名。"),
		query("person_limit", "integer", "人物返回上限 0–100，默认 20；actor_limit 为兼容别名。"))
	addErrors("GET", "/api/v1/search",
		nativeDocError(CodeLibraryNotFound, "指定的媒体库不存在。"),
		nativeDocError(CodeInvalidParam, "q 为空，或用户、类型、limit 参数非法。"),
		nativeDocError(CodeOutOfRange, "item_limit 或 person_limit 超出 0–100。"))
	setBody("POST", "/api/v1/search/by-image", "零模型以图搜片：对上传的静态截图（JSON Base64 或 raw image/*）实时计算与视频分析一致的视觉特征向量和 64 位感知哈希，匹配最相似的已分析影片及帧位置。",
		`{"items":[{"item":{"id":"<item-id>","name":"Example","metadata_status":"complete"},"score":0.97,"visual_score":0.95,"phash_distance":2,"matched_frame_index":3,"frame_count":8,"estimated_fraction":0.438}],"total":1,"analyzed_candidates":100,"elapsed_ms":3}`,
		`{"image":"<base64>","library":"movies","limit":20}`, false,
		body("image", "string", "Base64（支持 data:image/...;base64, 前缀）编码的 JPEG/PNG/GIF/WebP 图片；当 Content-Type 为 image/* 时直接发送原始图片字节（解码上限 8 MiB）。", true),
		body("library", "string", "可选媒体库 ID，逗号分隔；library_id 为兼容别名。", false),
		userID,
		body("limit", "integer", "返回条数 1–200，默认 20。", false))
	addErrors("POST", "/api/v1/search/by-image",
		nativeDocError(CodeLibraryNotFound, "指定的媒体库不存在。"),
		nativeDocError(CodeUnsupportedMedia, "不支持的请求体类型。"),
		nativeDocError(CodeBodyTooLarge, "图片或请求体超过大小限制。"),
		nativeDocError(CodeInvalidParam, "图片无效、用户不存在或 limit 非法。"),
		nativeDocError(CodeOutOfRange, "limit 超出 1–200。"))
	set("GET", "/api/v1/users", "可记录观看数据的本地用户和导入用户；source 为 local 或 jellyfin。",
		`{"items":[{"id":"<user-id>","name":"vfast","source":"local"}]}`)
	set("GET", "/api/v1/movies", "影片与所选用户的数据，含总数、偏移、每条进度和筛选结果的 summary。user_data.watched_milliseconds 为该影片累计观看毫秒数；user_data.rating 为个人星级，未评分时省略。",
		`{"items":[],"total":0,"offset":0,"limit":50,"user_id":"<user-id>","summary":{"total":0}}`,
		userID, query("library", "string", "媒体库 ID；精确匹配。"),
		query("q", "string", "搜索名称、原名、类型、工作室和标签；search 是兼容别名。"),
		query("year", "integer", "影片发行年份；0 或无效值不筛选。"),
		query("genre", "string", "按类型名称筛选。"), query("studio", "string", "按工作室名称筛选。"),
		query("tag", "string", "按标签筛选。"),
		query("watched", "boolean", "已看状态；支持 true/false、1/0、yes/no、on/off。"),
		query("favorite", "boolean", "收藏状态；支持 true/false、1/0、yes/no、on/off。"),
		query("resume", "boolean", "传入任意有效布尔值即筛选有播放进度且未看完的影片。"),
		query("rating", "number", "个人星级精确筛选，多个值用逗号分隔，支持半星。"),
		query("min_rating", "number", "个人星级下限，包含边界。"),
		query("max_rating", "number", "个人星级上限，包含边界。"),
		query("sort", "string", "name、year、added、progress、play_count、rating 或 recently_played；默认 recently_played。"),
		query("order", "string", "asc 或 desc；默认名称升序，其他倒序。"),
		query("limit", "integer", "每页数量，1–200；默认 50。"), query("offset", "integer", "起始偏移，默认 0。"))
	setBody("PUT", "/api/v1/movies/{id}", "返回更新后的影片、user_data、progress_pct 和 remaining_seconds；未提交字段保持原值。",
		`{"id":"<item-id>","name":"Example","year":2025,"library_id":"library","sort_name":"","original_title":"","community_rating":0,"overview":"","runtime_ticks":0,"genres":null,"studios":null,"tags":null,"image_type":"","progress_pct":100,"remaining_seconds":0,"user_data":{"user_id":"<user-id>","item_id":"<item-id>","played":true,"updated_at":1760000000}}`,
		`{"user_id":"<user-id>","played":true,"rating":4.5}`, true, id,
		body("user_id", "string", "用户 ID；省略时使用默认用户。", false),
		body("playback_position_ticks", "integer", "播放位置，100ns 单位；0 至 7 天。", false),
		body("played", "boolean", "已看状态；true 会清零播放位置。", false),
		body("is_favorite", "boolean", "收藏状态。", false),
		body("play_count", "integer", "播放次数，0–1000000。", false),
		body("last_played_date", "string", "最近观看时间，RFC3339；空字符串清除。", false), personalRating)
	addErrors("PUT", "/api/v1/movies/{id}", notFound, nativeDocError(CodeInvalidParam, "没有有效的更新字段或字段取值非法。"))
	set("GET", "/api/v1/movies/stale", "找出长时间未观看（含入库久未播放）且与用户最爱画像匹配度较低的影片，返回亲和度分项、冷门分与可回收字节数。",
		`{"user_id":"<user-id>","profile_source":"favorites","effective_profile":"favorites","has_profile":true,"inactive_days":180,"sort":"cold_score","order":"desc","total":1,"limit":50,"offset":0,"has_more":false,"summary":{"total":1,"never_played_count":1,"reclaimable_bytes":1073741824,"profile_seed_count":5,"favorite_actor_seed_count":2},"items":[]}`,
		userID, query("library", "string", "媒体库 ID，逗号分隔。"),
		query("inactive_days", "integer", "未观看天数阈值 1–3650，默认 180。"),
		query("include_never_played", "boolean", "是否包含入库超过阈值且从未播放的影片，默认 true。"),
		query("exclude_favorites", "boolean", "是否排除已收藏影片，默认 true。"),
		query("exclude_favorite_actors", "boolean", "是否排除收藏演员参演的影片，默认 false。"),
		query("max_affinity", "number", "最爱画像亲和度上限 0–1；传入后仅返回低于等于该阈值的影片。"),
		query("profile_source", "string", "画像来源：favorites（默认）、watched、both 或 auto。"),
		query("q", "string", "按影片名称或原名筛选。"),
		query("sort", "string", "cold_score（默认）、affinity、inactive_days、size_bytes、added 或 name。"),
		query("order", "string", "asc 或 desc；affinity/added/name 默认 asc，其余默认 desc。"),
		query("limit", "integer", "每页条数 1–200，默认 50。"), query("offset", "integer", "起始偏移量，默认 0。"))
	addErrors("GET", "/api/v1/movies/stale",
		nativeDocError(CodeLibraryNotFound, "指定的媒体库不存在。"),
		nativeDocError(CodeInvalidParam, "用户、布尔、排序或数值参数格式非法。"),
		nativeDocError(CodeOutOfRange, "inactive_days、max_affinity、limit 或 offset 超出允许范围。"))
	set("GET", "/api/v1/stats/watch", "按用户与媒体库聚合观影轨迹：已看片数、累计播放、名义/实际观看时长、按月与24小时最后播放分布、演员播放榜与发行商播放榜。",
		`{"user_id":"<user-id>","tz_offset_minutes":480,"movie_count":100,"watched_movie_count":25,"favorite_movie_count":8,"total_plays":40,"nominal_duration_seconds":144000,"watched_milliseconds":7200000,"monthly_last_played":[{"month":"2026-02","movie_count":5}],"hourly_last_played":[0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,0,2,3,0],"actor_ranking":[],"publisher_ranking":[]}`,
		userID, query("library", "string", "媒体库 ID，逗号分隔。"),
		query("tz_offset", "integer", "客户端相对 UTC 的时区分钟偏移（-720 至 840），默认 0。"),
		query("limit", "integer", "演员榜与发行商榜返回上限 1–200，默认 50。"))
	addErrors("GET", "/api/v1/stats/watch",
		nativeDocError(CodeLibraryNotFound, "指定的媒体库不存在。"),
		nativeDocError(CodeInvalidParam, "用户、tz_offset 或 limit 格式非法。"),
		nativeDocError(CodeOutOfRange, "tz_offset 或 limit 超出允许范围。"))
	set("GET", "/api/v1/schedules", "每个任务的配置、运行状态和最近 20 条执行记录，server_time 为 Unix 秒。",
		`{"items":[{"name":"scan","config":{"enabled":false,"mode":"daily","interval_minutes":1440,"daily_time":"03:00"},"status":{"running":false},"history":[]}],"server_time":1760000000}`)
	set("POST", "/api/v1/schedules/{name}/run", "手动启动扫描、分析入队或立即备份；run_id、task_id 仅在可用时返回，分析入队不代表提取完成。",
		`{"run_id":1,"task_id":"<task-id>","message":"扫描已启动","code":0}`, path("name", "任务名：scan、analysis 或 backup。"))
	addErrors("POST", "/api/v1/schedules/{name}/run", notFound,
		nativeDocError(CodeConflict, "任务正在运行或当前状态不允许启动。"))
	settingsResult := `{"settings":{"analysis":{"auto_new":true,"backfill_on_start":false,"workers":1,"frames":8,"width":96,"height":96,"timeout_seconds":120},"similarity":{"visual":0.5,"rhythm":0.1,"audio":0.1,"tag":0.15,"genre":0.1,"cast":0.05,"series_studio":0.05,"quality":0.05},"schedules":{"scan":{"enabled":false,"mode":"daily","interval_minutes":1440,"daily_time":"03:00"},"analysis":{"enabled":false,"mode":"daily","interval_minutes":1440,"daily_time":"04:00"}},"playback":{"hw_accel":"auto","hardware_device":"","segment_seconds":2,"idle_timeout_seconds":120,"max_4k":1,"max_1080p":2,"max_720p":4,"max_remux":8,"allow_av1_transcode":false}},"runtime":{"analysis_available":false,"items":0,"people":0,"libraries":0,"analyzed":0,"types":{},"index_version":1,"last_scan_at":0,"playback":{"capabilities":{"available":true,"preferred_backend":"software","encoders":["libx264","libx265"]},"active":[]}},"schedules":{},"default_similarity":{"visual":0.5,"rhythm":0.1,"audio":0.1,"tag":0.15,"genre":0.1,"cast":0.05,"series_studio":0.05,"quality":0.05},"timezone":"UTC (UTC+00:00)","can_manage_tokens":true}`
	set("GET", "/api/v1/settings", "返回完整 settings、当前 runtime（含 playback 硬件转码能力与活动会话）、调度状态、默认权重、时区及是否可管理令牌。", settingsResult)
	setBody("PUT", "/api/v1/settings", "保存完整设置并返回与 GET 相同的视图；workers 完全生效需要重启，playback 策略立即生效。",
		settingsResult, `{"analysis":{"auto_new":true,"backfill_on_start":false,"workers":1,"frames":8,"width":96,"height":96,"timeout_seconds":120},"similarity":{"visual":0.5,"rhythm":0.1,"audio":0.1,"tag":0.15,"genre":0.1,"cast":0.05,"series_studio":0.05,"quality":0.05},"schedules":{"scan":{"enabled":false,"mode":"daily","interval_minutes":1440,"daily_time":"03:00"},"analysis":{"enabled":false,"mode":"daily","interval_minutes":1440,"daily_time":"04:00"}},"playback":{"hw_accel":"auto","hardware_device":"","segment_seconds":2,"idle_timeout_seconds":120,"max_4k":1,"max_1080p":2,"max_720p":4,"max_remux":8,"allow_av1_transcode":false}}`, false,
		body("analysis", "object", "完整分析设置；workers 1–16、frames 2–64、width/height 32–512、timeout_seconds 1–3600。", true),
		body("similarity", "object", "八项 0–1 权重，至少一项大于 0。", true),
		body("schedules", "object", "scan 和 analysis 两项完整配置；mode 为 interval 或 daily，间隔 5–10080 分钟，daily_time 为 HH:MM。", true),
		body("playback", "object", "可选播放与转码策略；省略时保留当前默认或已有配置。", false))
	details["GET /api/v1/events"] = apiDocDetail{
		RequestHeaders: []apiDocHeader{{Name: "Last-Event-ID", Description: "上次收到的事件 ID；服务尝试从缓存中重放之后的事件。", Example: "42"}},
		Responses: []apiDocResponse{{Status: 200, ContentType: "text/event-stream",
			Description: "持续事件流；约每 15 秒发送心跳。事件含 id、event、JSON data。",
			Example:     "id: 42\nevent: scan.progress\ndata: {\"id\":\"<task-id>\",\"status\":\"running\"}\n\n"}},
	}
	tokenItem := `{"id":"<token-id>","name":"NAS 播放器","role":"read","token_prefix":"vfast_...","can_copy":true,"created_at":1760000000}`
	set("GET", "/api/v1/tokens", "已签发令牌元数据；不返回完整令牌。revoked_at 仅吊销后出现。", `{"items":[`+tokenItem+`]}`)
	setBody("POST", "/api/v1/tokens", "返回令牌信息和生成的完整 token；明文可通过专用接口再次读取。", `{"item":`+tokenItem+`,"token":"vfast_<secret>"}`,
		`{"name":"NAS 播放器","role":"read"}`, true, body("name", "string", "令牌名称，1–64 字符。", true), body("role", "string", "read、write 或 admin。", true))
	set("GET", "/api/v1/tokens/{id}/secret", "返回可复制令牌的完整明文。", `{"token":"vfast_<secret>"}`, id)
	addErrors("GET", "/api/v1/tokens/{id}/secret", notFound,
		nativeDocError(CodeConflict, "令牌已吊销，或旧令牌没有保存可恢复的明文。"))
	set("DELETE", "/api/v1/tokens/{id}", "吊销令牌并返回更新后的 item；重复吊销保持成功。", `{"item":{"id":"<token-id>","name":"NAS 播放器","role":"read","token_prefix":"vfast_...","can_copy":true,"created_at":1760000000,"revoked_at":1760000100}}`, id)
	addErrors("DELETE", "/api/v1/tokens/{id}", notFound)
	setBody("POST", "/api/v1/jellyfin/history-sync", "已启用源用户及匹配媒体的同步统计；written 和 preserved 可同时计数同一条目。",
		`{"users":1,"matched":1,"written":1,"unchanged":0,"preserved":0,"unmatched":0,"ambiguous":0,"people_profiles_updated":1,"people_avatars_synced":1}`,
		`{"url":"http://nas:8096","api_key":"<jellyfin-api-key>","fields":["playback_progress","favorites","people_profiles"]}`, false,
		body("url", "string", "Jellyfin HTTP(S) 服务地址，可带反向代理前缀。", true),
		body("api_key", "string", "源 Jellyfin 管理 API Key，仅用于本次同步。", true),
		body("fields", "string[]", "省略同步全部；显式指定时至少选一项：user_profiles、played、playback_progress、play_count、last_played、favorites、people_profiles。仅用户资料可在扫描前同步。媒体数据写入时会保留新用户的 ID 和名称；未选字段和本地修改保持原值。", false))
	addErrors("POST", "/api/v1/jellyfin/history-sync",
		nativeDocError(CodeConflict, "已有同步、尚未扫描媒体库，或同步期间索引发生变化。"),
		nativeDocError(CodeJellyfinSource, "源服务连接、认证或源数据读取失败。"))

	set("GET", "/api/v1/libraries", "已配置媒体库、每库条目数以及按自定义优先/自动选片兜底解析出的 poster（竖图）与 thumb（横图）封面；空配置时 items 可能为 null。",
		`{"items":[{"id":"library","name":"媒体库","enabled":true,"roots":["/media"],"items":0,"types":{},"cover_mode":"latest","poster":{"url":"/api/v1/items/<item-id>/images/Primary?etag=<etag>","source":"item","item_id":"<item-id>","type":"Primary","etag":"<etag>"},"thumb":{"url":"/api/v1/items/<item-id>/images/Thumb?etag=<etag>","source":"item","item_id":"<item-id>","type":"Thumb","etag":"<etag>"}}]}`,
		query("cover_mode", "string", "可选单次覆盖自动选片策略：latest（最近入库）、top_rated（高分优先）、daily（按日确定性轮换）。"))
	addErrors("GET", "/api/v1/libraries", nativeDocError(CodeInvalidParam, "cover_mode 不合法。"))
	set("GET", "/api/v1/libraries/{id}/stats", "单库全部条目和影片、剧集、单集数量。playable_items 是可播放的视频条目数，titles 是影片与剧集标题数（同一剧集只计一次）。", `{"library_id":"library","items":0,"playable_items":0,"titles":0,"movies":0,"series":0,"episodes":0}`, id)
	addErrors("GET", "/api/v1/libraries/{id}/stats", nativeDocError(CodeLibraryNotFound, "媒体库不存在。"))
	libResult := `{"libraries":[{"id":"library","name":"媒体库","enabled":true,"roots":["/media"],"cover_mode":"latest"}]}`
	set("GET", "/api/v1/library-settings", "当前媒体库配置和最近一次扫描的进程内快照。scan_progress 以媒体库 ID 为键，包含 task_id、status、phase、processed、total、percent（0–100）和出错时的 error。status 可为 pending、running、succeeded、failed、skipped，phase 可为 discover、ingest、index、done。未扫描过的库不出现在快照中，重启会清空快照。",
		`{"libraries":[{"id":"library","name":"媒体库","enabled":true,"roots":["/media"],"cover_mode":"latest"}],"scan_progress":{"library":{"task_id":"<task-id>","status":"running","phase":"ingest","processed":12,"total":30,"percent":48}}}`)
	setBody("PUT", "/api/v1/library-settings/{id}", "保存后返回全部媒体库配置；条目索引需再次扫描更新。", libResult,
		`{"name":"媒体库","enabled":true,"roots":["/media"],"cover_mode":"latest"}`, false,
		path("id", "媒体库 ID，只允许字母、数字、下划线和连字符。"),
		body("name", "string", "非空媒体库名称。", true),
		body("enabled", "boolean", "是否参与全库扫描；更新时省略则保持原值。", false),
		body("roots", "string[]", "服务端绝对目录；至少一项，所有媒体库之间不能重复或互相嵌套。", true),
		body("cover_mode", "string", "封面自动选片策略：latest、top_rated 或 daily；更新时省略保持原值，默认 latest。", false))
	addErrors("PUT", "/api/v1/library-settings/{id}", nativeDocError(CodeConflict, "正在扫描时不能保存配置。"))
	set("DELETE", "/api/v1/library-settings/{id}", "返回剩余媒体库配置及删除的索引条目数；不会删除磁盘媒体、NFO 和图片文件。",
		`{"libraries":[],"deleted_items":10}`, id)
	libraryDelete := details["DELETE /api/v1/library-settings/{id}"]
	libraryDelete.RequestHeaders = []apiDocHeader{{
		Name: "Authorization", Required: true, Example: "Bearer <vfast-token>",
		Description: "使用 vfast 读写或管理员令牌；该接口只接受 Bearer 凭据。",
	}}
	details["DELETE /api/v1/library-settings/{id}"] = libraryDelete
	addErrors("DELETE", "/api/v1/library-settings/{id}",
		nativeDocError(CodeLibraryNotFound, "媒体库不存在。"), nativeDocError(CodeConflict, "正在扫描时不能删除媒体库。"))

	// 远程受管目录（NAS 工作目录白名单与异步文件操作）。
	fsRootsResp := `{"roots":[{"id":"downloads","name":"下载目录","path":"/volume1/downloads","kind":"workspace","exists":true}],"workspace_roots":[{"id":"downloads","name":"下载目录","path":"/volume1/downloads","exists":true}]}`
	set("GET", "/api/v1/fs/roots", "列出允许访问的 NAS 根目录（媒体库根目录 + 工作目录白名单）。", fsRootsResp)
	setBody("PUT", "/api/v1/fs/workspace-roots/{id}", "新增或更新远程工作目录白名单。", fsRootsResp,
		`{"name":"下载目录","path":"/volume1/downloads"}`, false,
		path("id", "工作目录 ID，只允许字母、数字、下划线和连字符。"),
		body("name", "string", "显示名称。", true),
		body("path", "string", "NAS 服务端绝对路径。", true))
	set("DELETE", "/api/v1/fs/workspace-roots/{id}", "从工作目录白名单移除指定目录。", fsRootsResp,
		path("id", "工作目录 ID。"))
	set("GET", "/api/v1/fs/list", "浏览或递归扫描允许根目录下的子目录与文件，附带未完成下载占位目录列表。",
		`{"path":"/volume1/downloads","root":"/volume1/downloads","parent":"","entries":[],"incomplete_dirs":[]}`,
		query("path", "string", "目标 NAS 绝对路径。"),
		query("recursive", "boolean", "是否递归扫描，默认 false。"),
		query("dirs_only", "boolean", "仅返回子目录，默认 false。"),
		query("ignore_path", "string", "递归扫描时跳过的目录绝对路径。"))
	set("GET", "/api/v1/fs/stat", "查询受管路径的元数据（存在性、大小、mtime、device/inode）。",
		`{"exists":true,"path":"/volume1/downloads/a.mp4","is_dir":false,"is_regular":true,"size":1024,"mtime":1760000000,"device":1,"inode":2}`,
		query("path", "string", "目标 NAS 绝对路径。"))
	setBody("POST", "/api/v1/fs/mkdir", "在允许根目录内递归创建目录。", `{"path":"/volume1/japan/Actor/SSIS-001","created":true}`,
		`{"path":"/volume1/japan/Actor/SSIS-001"}`, false,
		body("path", "string", "目标目录绝对路径。", true))
	set("GET", "/api/v1/fs/file", "读取受管目录内小文件（上限 50 MiB，如 NFO、封面）。", `""`,
		query("path", "string", "目标文件绝对路径。"))
	set("PUT", "/api/v1/fs/file", "原子写入受管目录内小文件（上限 50 MiB）。",
		`{"path":"/volume1/japan/Actor/SSIS-001/movie.nfo","size":512,"mtime":1760000000}`,
		query("path", "string", "目标文件绝对路径。"))
	set("PUT", "/api/v1/fs/upload", "流式分块上传文件到受管目录（支持 chunked 边下边传与原子落盘，上限 4 GiB）。",
		`{"path":"/volume1/huangguo/短剧/S01E01.mp4","size":104857600,"mtime":1760000000}`,
		query("path", "string", "目标文件绝对路径。"),
		query("overwrite", "boolean", "目标已存在时是否覆盖，默认 true。"))
	set("DELETE", "/api/v1/fs/file", "删除允许根目录内的文件或目录（禁止删除根目录本身）。",
		`{"path":"/volume1/downloads/old.nfo","deleted":true}`,
		query("path", "string", "目标绝对路径。"),
		query("recursive", "boolean", "目标为目录时是否递归删除。"))
	fsTaskResp := `{"task":{"id":"fs-0123","kind":"move","state":"queued","source":"/volume1/downloads/a.mp4","destination":"/volume1/japan/a.mp4","cross_volume":false,"bytes_copied":0,"bytes_total":1024,"percent":0,"created_at":1760000000,"updated_at":1760000000}}`
	setBody("POST", "/api/v1/fs/move", "启动异步移动任务（同卷秒移、跨卷本地直拷并推送 SSE 进度）。", fsTaskResp,
		`{"source":"/volume1/downloads/a.mp4","destination":"/volume1/japan/a.mp4","overwrite":false}`, false,
		body("source", "string", "源绝对路径。", true),
		body("destination", "string", "目标绝对路径。", true),
		body("overwrite", "boolean", "目标存在时是否覆盖，默认 false。", false))
	set("GET", "/api/v1/fs/tasks/{id}", "查询异步文件任务进度与终态。", fsTaskResp, path("id", "文件任务 ID。"))
	set("DELETE", "/api/v1/fs/tasks/{id}", "取消正在运行的异步文件任务并清理目标临时文件。", fsTaskResp, path("id", "文件任务 ID。"))
	setBody("POST", "/api/v1/fs/cover-prepare", "服务端直接复用源目录封面并完成裁剪、水印与原子提交（不经 Mac 端）。",
		`{"reused":true,"source":"/volume1/downloads/SSIS-001/fanart.jpg","target_folder":"/volume1/japan/Actor/SSIS-001","width":800,"height":538,"poster_width":378,"poster_height":538}`,
		`{"source_folders":["/volume1/downloads/SSIS-001"],"target_folder":"/volume1/japan/Actor/SSIS-001","crop_mode":"right_half","watermark_switch":true,"watermark_leak":false,"watermark_sub":true}`, false)
	setBody("POST", "/api/v1/fs/extrafanart-reuse", "服务端直接校验并复用源目录剧照，或清理目标目录无效占位图。",
		`{"reused":true,"count":4}`,
		`{"source_dir":"/volume1/downloads/SSIS-001/extrafanart","target_dir":"/volume1/japan/Actor/SSIS-001/extrafanart","count":4,"placeholder_max_size":3000}`, false)
	setBody("POST", "/api/v1/fs/cleanup", "服务端执行目录整理（arrange）、向上删空源目录（delete_source_upward）或批次收尾清理（batch_cleanup）。",
		`{"files_removed":1,"folders_removed":1,"removed_paths":[]}`,
		`{"action":"batch_cleanup","movie_folder":"/volume1/downloads","extensions":[".mp4"],"ignore_file_size_mb":100,"delete_source_switch":true,"delete_source_size_mb":100}`, false)
	setBody("POST", "/api/v1/scan", "异步扫描任务，status 初始为 running；通过扫描任务状态接口查询进展。",
		`{"id":"<task-id>","status":"running","phase":"discover","processed":0,"total":0,"percent":0,"started_at":1760000000}`,
		`{"library":"library"}`, false,
		body("library", "string", "媒体库 ID；省略或空字符串并发扫描全部启用的库。", false),
		body("library_id", "string", "library 的兼容别名；两者同时提供时优先 library。", false))
	scanDetail := details["POST /api/v1/scan"]
	scanDetail.RequestHeaders[0].Description = "请求体为空时可省略；有请求体时必须为 application/json。"
	for index := range scanDetail.Parameters {
		if scanDetail.Parameters[index].In == "body" {
			scanDetail.Parameters = append(scanDetail.Parameters[:index], scanDetail.Parameters[index+1:]...)
			break
		}
	}
	scanDetail.Responses = append(scanDetail.Responses, nativeDocError(CodeUnsupportedMedia, "有请求体时 Content-Type 不是 application/json。"))
	details["POST /api/v1/scan"] = scanDetail
	addErrors("POST", "/api/v1/scan", nativeDocError(CodeLibraryNotFound, "媒体库不存在。"), nativeDocError(CodeScanRunning, "相关媒体库已有扫描在进行。"))
	setBody("POST", "/api/v1/scan/paths", "同步扫描指定目录或文件，仅更新命中子集对应的目录索引与内存快照，适合刮削写入或单条删除后的即时增量同步。",
		`{"library_id":"movies","library_ids":["movies"],"stats":{"added":1,"updated":0,"removed":0,"skipped":0,"errors":0,"elapsed_ms":4},"changed_ids":["<item-id>"],"removed_ids":[],"items":[]}`,
		`{"library":"movies","paths":["/media/Movies/ABC-123"]}`, false,
		body("paths", "array<string>", "必填，待扫描的绝对文件或子目录路径列表，必须位于已启用媒体库根目录下。", true),
		body("library", "string", "可选，目标媒体库 ID；省略时按各路径匹配最长根目录。", false),
		body("library_id", "string", "library 的兼容别名；同时提供时优先 library。", false))
	addErrors("POST", "/api/v1/scan/paths",
		nativeDocError(CodeMissingParam, "paths 为空。"),
		nativeDocError(CodeInvalidParam, "存在空白或非绝对路径。"),
		nativeDocError(CodePathUnavailable, "路径不在媒体库根目录下或不可访问。"),
		nativeDocError(CodeLibraryNotFound, "指定的媒体库不存在。"),
		nativeDocError(CodeScanRunning, "目标媒体库已有扫描在进行。"))
	set("GET", "/api/v1/scan/{taskId}", "当前进程内的扫描状态、阶段和整体百分比（0–100）；完成时可能含 stats、warnings 或 error。",
		`{"id":"<task-id>","status":"running","phase":"discover","processed":0,"total":0,"percent":12,"started_at":1760000000}`, path("taskId", "启动扫描返回的任务 ID。"))
	addErrors("GET", "/api/v1/scan/{taskId}", nativeDocError(CodeScanNotFound, "扫描任务不存在或服务已重启。"))
	set("GET", "/api/v1/items", "条目视图数组；有下一页时返回 next_cursor，with_total=true 且总数非零时返回 total。",
		`{"items":[]}`,
		query("library", "string", "媒体库 ID，多个值用逗号分隔。"),
		query("type", "string", "Movie、Series 或 Episode；不区分大小写。"),
		query("year", "integer[]", "年份，多个值用逗号分隔，范围 0–9999。"),
		query("genre", "string", "类型名称，多个值用逗号分隔。"),
		query("tag", "string", "标签名称，多个值用逗号分隔。"),
		query("studio", "string", "工作室名称，多个值用逗号分隔。"),
		query("person", "string", "人物 ID；person_id 是兼容别名，person 优先。"),
		query("favorite_actors_only", "boolean", "设为 true 时仅返回含当前用户收藏演员参演的条目（需 user_id）。"),
		query("q", "string", "搜索名称、原名或演员名称。"),
		query("sort", "string", "name、added、year、rating、runtime、index、premiere、random、played 或 popular；默认 name。"),
		query("order", "string", "asc 或 desc；默认 asc。"),
		limit, cursor, query("with_total", "boolean", "设为 true 才计算总数；结果为零时 total 可能省略。"))
	addErrors("GET", "/api/v1/items", nativeDocError(CodeInvalidParam, "类型、年份或 limit 格式不合法。"),
		nativeDocError(CodeInvalidCursor, "分页游标无效。"))
	set("GET", "/api/v1/items/{id}", "单个条目及 metadata_status；缺少元数据时附 missing_fields。",
		`{"id":"<item-id>","library_id":"library","root_path":"/media","type":"Movie","name":"Example","path":"/media/Example.mkv","folder":"/media","fingerprint":"<fingerprint>","updated_at":1760000000,"metadata_status":"incomplete","missing_fields":["overview"]}`, id)
	addErrors("GET", "/api/v1/items/{id}", notFound)
	set("GET", "/api/v1/items/{id}/related", "返回 item、cast、similar_items 和 similar_people。", `{"item":{},"cast":[],"similar_items":[],"similar_people":[]}`, id, relationLimit)
	addErrors("GET", "/api/v1/items/{id}/related", notFound, nativeDocError(CodeInvalidParam, "limit 不是 1–200 的整数。"))
	set("GET", "/api/v1/items/{id}/similar", "item 为当前条目；items 包含候选 item、得分、播放归因对象 recommendation，以及可选重复标记和原因。",
		`{"item":{},"items":[{"item":{},"recommendation":{"id":"<recommendation-id>","source_item_id":"<seed-id>","item_id":"<item-id>","rank":1},"score":0.9,"visual_score":0.9,"rhythm_score":0.8,"audio_score":0.7,"tag_score":1,"genre_score":1,"cast_score":1,"rating_score":0.875,"feedback_score":0.62}]}`,
		id, query("library_id", "string", "只在指定媒体库内筛选和排序候选，当前条目可来自其他库；省略或为空时搜索整个索引。"),
		query("user_id", "string", "个人星级与星级筛选使用的用户；省略时使用默认用户。"),
		query("rating", "number", "按个人星级精确筛选候选，多个值用逗号分隔；启用后未评分候选会被排除。"),
		query("min_rating", "number", "候选个人星级下限，包含边界。"),
		query("max_rating", "number", "候选个人星级上限，包含边界。"),
		query("rating_weight", "number", "本次请求的星级通道权重覆盖，0–1。"),
		query("feedback_weight", "number", "本次请求的推荐反馈通道权重覆盖，0–1。"),
		query("track", "boolean", "设为 false 时不记录本次候选曝光。"),
		query("limit", "integer", "返回数量，默认 20，最大 200。"))
	addErrors("GET", "/api/v1/items/{id}/similar", notFound, nativeDocError(CodeInvalidParam, "limit 不是整数。"),
		nativeDocError(CodeLibraryNotFound, "媒体库不存在。"),
		nativeDocError(CodeOutOfRange, "权重超出 0–1。"))
	set("GET", "/api/v1/items/{id}/recommendations", "以当前条目为种子给出同类项推荐，用于影片详情页。item 为当前条目；items 是按综合得分降序排列的未看候选；默认排除已看、在看以及与当前条目近重复的条目。",
		`{"item":{"id":"<item-id>","name":"Example","metadata_status":"complete"},"items":[{"item":{"id":"<item-id>","name":"Example","metadata_status":"complete"},"recommendation":{"id":"<recommendation-id>","source_item_id":"<seed-id>","item_id":"<item-id>","rank":1},"score":0.9,"visual_score":0.9,"rhythm_score":0.8,"audio_score":0.7,"tag_score":1,"genre_score":1,"cast_score":1,"rating_score":0.875,"feedback_score":0.62,"seed_matches":1,"reasons":["题材: 动作"]}],"next_cursor":"<cursor>"}`,
		id, query("library_id", "string", "只在指定媒体库内筛选和排序候选，当前条目可来自其他库；省略或为空时搜索整个索引。"),
		query("user_id", "string", "读取谁的观看记录与个人星级；省略时使用默认用户。"),
		query("include_watched", "boolean", "设为 true 时已看与在看的条目也可作为候选。"),
		query("quality_weight", "number", "社区评分的附加权重，0–1；默认 0。"),
		query("freshness_weight", "number", "最近上架的附加权重，0–1；默认 0。"),
		query("freshness_half_life_days", "integer", "新鲜度半衰期天数 1–365，默认 30。"),
		query("max_per_actor", "integer", "单页内同一演员最多出现的次数 0–10；0 表示不限制。"),
		query("rating_weight", "number", "本次请求的星级通道权重覆盖，0–1。"),
		query("feedback_weight", "number", "本次请求的推荐反馈通道权重覆盖，0–1。"),
		query("track", "boolean", "设为 false 时不记录本次候选曝光。"),
		query("cursor", "string", "上一页的 next_cursor；省略时取第一页。"),
		query("limit", "integer", "返回数量 1–200，默认 20。"))
	addErrors("GET", "/api/v1/items/{id}/recommendations", notFound,
		nativeDocError(CodeInvalidParam, "用户不存在，limit、include_watched 或权重参数非法。"),
		nativeDocError(CodeOutOfRange, "limit、max_per_actor 超出范围或权重超出 0–1。"),
		nativeDocError(CodeLibraryNotFound, "媒体库不存在。"),
		nativeDocError(CodeInvalidCursor, "分页游标无效。"))
	set("GET", "/api/v1/items/{id}/series-recommendations", "同剧集与同系列的其它内容，用于“看完这部看那部”。item 为当前条目；episodes 是同一剧集的其它分集，按季与集号排序；titles 是同系列的其它作品，按年份与名称排序。",
		`{"item":{"id":"<item-id>","name":"Example","metadata_status":"complete"},"series":"Trilogy","episodes":[{"item":{"id":"<item-id>","name":"Example","metadata_status":"complete"},"recommendation":{"id":"<recommendation-id>","source_item_id":"<seed-id>","item_id":"<item-id>","rank":1},"score":0,"seed_matches":0,"reasons":["同系列: Trilogy"]}],"titles":[]}`,
		id, query("library_id", "string", "只在指定媒体库内挑选；省略或为空时搜索整个索引。"),
		query("user_id", "string", "读取谁的观看记录；省略时使用默认用户。"),
		query("include_watched", "boolean", "设为 true 时已看与在看的条目也会返回。"),
		query("limit", "integer", "两个列表各自的返回数量 1–200，默认 20。"))
	addErrors("GET", "/api/v1/items/{id}/series-recommendations", notFound,
		nativeDocError(CodeInvalidParam, "用户不存在，limit 或 include_watched 非法。"),
		nativeDocError(CodeOutOfRange, "limit 超出 1–200。"),
		nativeDocError(CodeLibraryNotFound, "媒体库不存在。"))
	imageResponses := []apiDocResponse{
		{Status: 200, ContentType: "image/*", Description: "图片二进制，具体媒体类型取决于文件；响应包含 ETag 和缓存头。"},
		{Status: 206, ContentType: "image/*", Description: "响应 Range 请求的部分图片字节。"},
		{Status: 304, Description: "If-None-Match 与当前 ETag 一致，没有响应体。"},
		notFound,
	}
	imageHeaders := []apiDocHeader{
		{Name: "If-None-Match", Description: "与 ETag 匹配时返回 304。", Example: `"etag"`},
		{Name: "Range", Description: "可选字节范围，满足时返回 206。", Example: "bytes=0-1023"},
	}
	details["GET /api/v1/items/{id}/images/{type}"] = apiDocDetail{
		Parameters: []apiDocParameter{id, path("type", "图片类型，例如 Primary、Backdrop；不区分大小写。"),
			query("index", "integer", "同类型图片的非负序号；省略返回第一张。"),
			query("maxWidth", "integer", "目标最大宽度 1–8192；省略或 0 返回原图。"),
			query("maxHeight", "integer", "目标最大高度 1–8192；省略或 0 返回原图。")},
		RequestHeaders: imageHeaders,
		Responses: append(imageResponses[:len(imageResponses):len(imageResponses)],
			nativeDocError(CodeInvalidParam, "图片序号或缩放尺寸不是整数。"),
			nativeDocError(CodeOutOfRange, "图片序号或缩放尺寸为负数，或尺寸超过 8192。")),
	}
	details["POST /api/v1/items/{id}/images/{type}"] = apiDocDetail{
		RequestContentType: "image/jpeg",
		RequestExampleFile: "poster.jpg",
		Parameters: []apiDocParameter{id, path("type", "图片类型，例如 Primary、Backdrop；不区分大小写。"),
			query("index", "integer", "同类型图片的非负序号，默认 0。"),
			body("原始请求体", "binary", "直接发送 JPEG、PNG 或 GIF 文件的原始字节，文件上限 20 MB；解码前校验格式、宽高与 200,000,000 像素预算。", true)},
		RequestHeaders: []apiDocHeader{{
			Name: "Content-Type", Required: true, Description: "image/jpeg、image/png 或 image/gif。", Example: "image/jpeg",
		}},
		Responses: []apiDocResponse{{
			Status: 200, ContentType: "application/json", Description: "保存成功，返回图片路径、ETag、宽高和序号。",
			Example: `{"code":0,"data":{"item_id":"<item-id>","type":"Primary","index":0,"path":"/media/poster.png","etag":"<etag>","width":320,"height":180},"message":"ok"}`,
		}, nativeDocError(CodeUnsupportedMedia, "Content-Type 不是 JPEG、PNG 或 GIF。"),
			nativeDocError(CodeInvalidParam, "图片二进制无法解码、宽高非法、像素超限或图片序号非法。"),
			nativeDocError(CodeBodyTooLarge, "图片超过 20MB。"),
			nativeDocError(CodeForbidden, "目标路径不在媒体库根目录内。"),
			notFound},
	}
	details["DELETE /api/v1/items/{id}/images/{type}"] = apiDocDetail{
		Parameters: []apiDocParameter{id, path("type", "图片类型，例如 Primary、Backdrop；不区分大小写。"),
			query("index", "integer", "同类型图片的非负序号，默认 0。")},
		Responses: []apiDocResponse{{
			Status: 200, ContentType: "application/json", Description: "删除成功，返回条目、类型、序号和路径。",
			Example: `{"code":0,"data":{"deleted":true,"item_id":"<item-id>","type":"Primary","index":0,"path":"/media/poster.png"},"message":"ok"}`,
		}, nativeDocError(CodeInvalidParam, "图片序号非法。"),
			nativeDocError(CodeForbidden, "图片路径不在媒体库根目录内。"),
			notFound},
	}
	details["GET /api/v1/libraries/{id}/images/{type}"] = apiDocDetail{
		Parameters: []apiDocParameter{id, path("type", "封面槽位：poster（或 primary）或 thumb；不区分大小写。"),
			query("cover_mode", "string", "可选单次覆盖自动选片策略：latest、top_rated、daily。"),
			query("maxWidth", "integer", "目标最大宽度 1–8192；省略或 0 返回原图。"),
			query("maxHeight", "integer", "目标最大高度 1–8192；省略或 0 返回原图。")},
		RequestHeaders: imageHeaders,
		Responses: append(imageResponses[:len(imageResponses):len(imageResponses)],
			nativeDocError(CodeLibraryNotFound, "媒体库不存在。"),
			nativeDocError(CodeInvalidParam, "封面槽位、cover_mode 或缩放尺寸非法。"),
			nativeDocError(CodeOutOfRange, "缩放尺寸为负数或超过 8192。")),
	}
	details["POST /api/v1/libraries/{id}/images/{type}"] = apiDocDetail{
		RequestContentType: "image/jpeg",
		RequestExampleFile: "poster.jpg",
		Parameters: []apiDocParameter{id, path("type", "封面槽位：poster（或 primary）或 thumb；不区分大小写。"),
			body("原始请求体", "binary", "直接发送 JPEG、PNG 或 GIF 文件的原始字节，文件上限 20 MB。", true)},
		RequestHeaders: []apiDocHeader{{
			Name: "Content-Type", Required: true, Description: "image/jpeg、image/png 或 image/gif。", Example: "image/jpeg",
		}},
		Responses: []apiDocResponse{{
			Status: 200, ContentType: "application/json", Description: "上传成功，返回媒体库自定义封面元数据。",
			Example: `{"code":0,"data":{"url":"/api/v1/libraries/library/images/poster?etag=<etag>","source":"custom_upload","type":"poster","etag":"<etag>","width":400,"height":600},"message":"ok"}`,
		}, nativeDocError(CodeLibraryNotFound, "媒体库不存在。"),
			nativeDocError(CodeUnsupportedMedia, "Content-Type 不是 JPEG、PNG 或 GIF。"),
			nativeDocError(CodeInvalidParam, "封面槽位非法或图片二进制无法解码。"),
			nativeDocError(CodeBodyTooLarge, "图片超过 20MB。")},
	}
	details["DELETE /api/v1/libraries/{id}/images/{type}"] = apiDocDetail{
		Parameters: []apiDocParameter{id, path("type", "封面槽位：poster（或 primary）或 thumb；不区分大小写。")},
		Responses: []apiDocResponse{{
			Status: 200, ContentType: "application/json", Description: "删除成功（仅删除后台上传的自定义封面，不删除根目录文件）。",
			Example: `{"code":0,"data":{"deleted":true,"library_id":"library","type":"poster"},"message":"ok"}`,
		}, nativeDocError(CodeLibraryNotFound, "媒体库不存在。"),
			nativeDocError(CodeInvalidParam, "封面槽位非法。"),
			notFound},
	}
	setBody("PUT", "/api/v1/items/{id}/metadata", "部分更新条目元数据，写回 sidecar 与 catalog 后返回更新后的条目；未提交字段保持原值。",
		`{"id":"<item-id>","name":"Example","overview":"简介","production_year":2025,"metadata_status":"complete"}`,
		`{"overview":"简介","production_year":2025,"genres":["Drama"],"provider_ids":{"tmdb":"1"}}`, true,
		id,
		body("name", "string", "标题。", false),
		body("original_title", "string", "原始标题。", false),
		body("sort_name", "string", "排序名。", false),
		body("overview", "string", "简介。", false),
		body("production_year", "integer", "发行年份 0–9999。", false),
		body("premiere_date", "string", "首播日期。", false),
		body("community_rating", "number", "评分 0–10。", false),
		body("official_rating", "string", "官方分级。", false),
		body("runtime_ticks", "integer", "片长，100ns 单位，不能为负。", false),
		body("genres", "string[]", "类型标签；提交空数组表示清空。", false),
		body("tags", "string[]", "用户标签；提交空数组表示清空。", false),
		body("studios", "string[]", "工作室；提交空数组表示清空。", false),
		body("provider_ids", "object", "外部 ID 映射；提交空对象表示清空。", false),
		body("people", "object[]", "演职人员；每项支持 person_id、name、type、role、sort_order。", false))
	addErrors("PUT", "/api/v1/items/{id}/metadata", notFound,
		nativeDocError(CodeOutOfRange, "年份、评分或片长超出范围。"))
	set("GET", "/api/v1/items/resume", "用户的续播条目，按最近观看排序；条目不存在于当前索引时跳过。",
		`{"items":[{"item":{"id":"<item-id>","name":"Example","metadata_status":"complete"},"user_data":{"user_id":"<user-id>","item_id":"<item-id>","playback_position_ticks":420000000},"progress_pct":42}],"total":1}`,
		userID, query("library", "string", "媒体库 ID，多个值以逗号分隔。"),
		query("type", "string", "Movie、Series 或 Episode；省略表示不限。"),
		query("limit", "integer", "返回数量 1–200，默认 50。"))
	addErrors("GET", "/api/v1/items/resume", nativeDocError(CodeInvalidParam, "用户、类型或 limit 非法。"),
		nativeDocError(CodeOutOfRange, "limit 超出 1–200。"))
	set("GET", "/api/v1/recommendations", "推荐列表。mode=match 按已看完与收藏的影片聚合口味画像给未看条目排序；mode=diverse 按与画像的距离推荐，用于换换口味；mode=daily 今日推荐，按日期在候选池里确定性轮换，一天之内结果不变、第二天更新，响应带 day（服务日期）与 total；mode=rewatch 列出已看完且评分高的条目；mode=watchlist 列出收藏里没看完的条目；mode=gems 遗珠发现，列出未看的高口碑、收藏演员作品与沉淀老片。默认排除已看、在看以及与种子近重复的条目。",
		`{"user_id":"<user-id>","mode":"match","seed_count":2,"seeds":[{"item":{"id":"<seed-id>","name":"Example","metadata_status":"complete"},"rating":5,"weight":0.6,"source":"watched"}],"items":[{"item":{"id":"<item-id>","name":"Example","metadata_status":"complete"},"recommendation":{"id":"<recommendation-id>","source_item_id":"<seed-id>","item_id":"<item-id>","rank":1},"score":0.9,"visual_score":0.9,"rhythm_score":0.8,"audio_score":0.7,"tag_score":1,"genre_score":1,"cast_score":1,"rating_score":0.875,"feedback_score":0.62,"seed_matches":2,"reasons":["题材: 动作"]}],"next_cursor":"<cursor>"}`,
		query("user_id", "string", "读取谁的观看记录；省略时使用默认用户。"),
		query("mode", "string", "match、diverse、daily、rewatch、watchlist 或 gems；默认 match。"),
		query("library_id", "string", "只在指定媒体库内挑选候选（逗号分隔多库，library 为兼容别名）；省略或为空时搜索整个索引。"),
		query("seed_limit", "integer", "参与口味画像的种子影片数量 1–200，默认 50。"),
		query("include_watched", "boolean", "设为 true 时已看与在看的条目也可作为候选。"),
		query("quality_weight", "number", "社区评分的附加权重，0–1；默认 0。"),
		query("freshness_weight", "number", "最近上架的附加权重，0–1；默认 0。"),
		query("freshness_half_life_days", "integer", "新鲜度半衰期天数 1–365，默认 30。"),
		query("max_per_actor", "integer", "单页内同一演员最多出现的次数 0–10；0 表示不限制。"),
		query("min_rating", "number", "重温模式的评分下限 1–5，默认 4。"),
		query("shuffle_seed", "integer", "遗珠模式（mode=gems）的可选确定性扰动种子，默认 0。"),
		query("offset", "integer", "重温、待看完、今日推荐与遗珠模式的偏移量，默认 0。"),
		query("rating_weight", "number", "本次请求的星级通道权重覆盖，0–1。"),
		query("feedback_weight", "number", "本次请求的推荐反馈通道权重覆盖，0–1。"),
		query("track", "boolean", "设为 false 时不记录本次候选曝光。"),
		query("cursor", "string", "上一页的 next_cursor；省略时取第一页。"),
		query("limit", "integer", "返回数量 1–200；今日推荐默认 16，其它模式默认 20。"))
	addErrors("GET", "/api/v1/recommendations",
		nativeDocError(CodeInvalidParam, "用户不存在，mode、limit、seed_limit、include_watched、offset 或权重参数非法。"),
		nativeDocError(CodeOutOfRange, "limit、seed_limit、max_per_actor 超出范围或权重超出 0–1。"),
		nativeDocError(CodeLibraryNotFound, "媒体库不存在。"),
		nativeDocError(CodeInvalidCursor, "分页游标无效。"))
	set("GET", "/api/v1/recommendations/attributions", "用户最近的推荐播放归因，按时间倒序。source_item_id 是推荐来源条目，item_id 是被推荐并播放的条目，rank 是该次推荐里的排序位置。",
		`{"items":[{"recommendation_id":"<recommendation-id>","source_item_id":"<seed-id>","item_id":"<item-id>","rank":1,"play_session_id":"<session-id>","at":1760000000,"rating":4.5,"user_data":{"user_id":"<user-id>","item_id":"<item-id>"}}],"total":1}`,
		query("user_id", "string", "用户 ID；省略时使用默认用户。"), query("limit", "integer", "返回数量 1–200，默认 50。"))
	addErrors("GET", "/api/v1/recommendations/attributions",
		nativeDocError(CodeInvalidParam, "用户不存在。"),
		nativeDocError(CodeOutOfRange, "limit 超出 1–200。"))
	set("GET", "/api/v1/recommendations/feedback", "推荐反馈统计。items 是候选接受率（点击/曝光，Laplace 平滑），seeds 是种子点击率。数据来自 /similar 曝光与播放归因，需先重建。",
		`{"items":[{"item_id":"<item-id>","impressions":12,"clicks":4,"score":0.357}],"seeds":[{"source_item_id":"<seed-id>","impressions":12,"clicks":4,"ctr":0.357}],"generated_at":1760000000}`,
		query("limit", "integer", "两类各返回数量 1–200，默认 50。"))
	addErrors("GET", "/api/v1/recommendations/feedback", nativeDocError(CodeOutOfRange, "limit 超出 1–200。"))
	set("POST", "/api/v1/recommendations/feedback/rebuild", "按当前曝光与归因数据重建候选接受率与种子点击率，返回重建后的统计。",
		`{"items":[{"item_id":"<item-id>","impressions":12,"clicks":4,"score":0.357}],"seeds":[{"source_item_id":"<seed-id>","impressions":12,"clicks":4,"ctr":0.357}],"generated_at":1760000000}`)
	addErrors("POST", "/api/v1/recommendations/feedback/rebuild", nativeDocError(CodeInternal, "反馈统计重建失败。"))
	dislikeItem := `{"id":"rd_01","user_id":"<user-id>","target_type":"tag","target_key":"中字","target_label":"中字","action":"downweight","weight":0.35,"created_at":1760000000,"updated_at":1760000000}`
	set("GET", "/api/v1/recommendations/dislikes", "列出当前用户在推荐中配置的屏蔽与降权规则，可选按 target_type 筛选。",
		`{"user_id":"<user-id>","items":[`+dislikeItem+`]}`,
		query("user_id", "string", "用户 ID；省略时使用默认用户。"),
		query("target_type", "string", "可选：item、person、tag 或 genre。"))
	addErrors("GET", "/api/v1/recommendations/dislikes", nativeDocError(CodeInvalidParam, "用户不存在或 target_type 非法。"))
	setBody("POST", "/api/v1/recommendations/dislikes", "新增或更新一条显式推荐负反馈规则。按影片默认 hide（隐藏），按演员/标签/类型默认 downweight（降权 0.35）。",
		`{"item":`+dislikeItem+`}`,
		`{"target_type":"tag","target_key":"中字","target_label":"中字","action":"downweight","weight":0.35}`, true,
		body("user_id", "string", "用户 ID；省略时使用默认用户。", false),
		body("target_type", "string", "item、person、tag 或 genre。", true),
		body("target_key", "string", "目标条目 ID、演员名/ID、标签或类型。", true),
		body("target_label", "string", "展示名称；省略时默认取 target_key 或条目片名。", false),
		body("action", "string", "hide 或 downweight；省略时 item 默认 hide，其余默认 downweight。", false),
		body("weight", "number", "仅 downweight 有效，范围 (0, 1)，默认 0.35。", false))
	addErrors("POST", "/api/v1/recommendations/dislikes",
		nativeDocError(CodeInvalidParam, "用户不存在或字段非法。"),
		nativeDocError(CodeOutOfRange, "weight 超出 (0, 1) 范围。"))
	set("DELETE", "/api/v1/recommendations/dislikes/{id}", "按规则 ID 撤销推荐负反馈；撤销后下一次推荐立即恢复。",
		`{"id":"rd_01","deleted":true}`, id)
	addErrors("DELETE", "/api/v1/recommendations/dislikes/{id}", notFound)
	setBody("PUT", "/api/v1/items/{id}/user-data", "部分更新条目的观看数据；未提交字段保持原值。",
		`{"user_id":"<user-id>","item_id":"<item-id>","playback_position_ticks":420000000,"played":false,"is_favorite":true,"rating":2.5,"play_count":1,"last_played_date":"2026-02-03T04:05:06Z","updated_at":1760000000}`,
		`{"playback_position_ticks":420000000,"is_favorite":true,"rating":2.5}`, true, id,
		body("user_id", "string", "用户 ID；省略时使用默认用户。", false),
		body("playback_position_ticks", "integer", "播放位置，100ns 单位；0 至 7 天。", false),
		body("played", "boolean", "已看状态。", false),
		body("is_favorite", "boolean", "收藏状态。", false),
		body("play_count", "integer", "播放次数 0–1000000。", false),
		body("last_played_date", "string", "最近观看时间，RFC3339；空字符串清除。", false), personalRating)
	addErrors("PUT", "/api/v1/items/{id}/user-data", notFound, nativeDocError(CodeInvalidParam, "没有有效的更新字段或字段取值非法。"))
	setBody("POST", "/api/v1/items/lookup", "按路径、provider IDs 或外部编码批量定位条目；支持可选 library 与 path_prefix 范围限定；保持查询顺序，未命中项放入 missing。",
		`{"items":[{"query_type":"path","query":"/media/ABC-123/ABC-123.mkv","item":{"id":"<item-id>","name":"Example","metadata_status":"complete"}}],"missing":[{"query_type":"codes","query":"NOPE"}]}`,
		`{"paths":["/media/ABC-123/ABC-123.mkv"],"provider_ids":[{"tmdb":"1"}],"codes":["ABC-123"],"library":"movies","path_prefix":"/media"}`, true,
		body("paths", "string[]", "精确路径；同时匹配媒体源路径。", false),
		body("provider_ids", "object[]", "每个对象内所有键值都匹配同一条目。", false),
		body("codes", "string[]", "不区分大小写匹配任意 provider_id 值，并回退匹配文件名主干。", false),
		body("library", "string", "可选媒体库 ID（逗号分隔），仅保留所选库内命中的条目。", false),
		body("path_prefix", "string", "可选目录路径前缀，仅保留位于该目录下的命中条目。", false))
	addErrors("POST", "/api/v1/items/lookup",
		nativeDocError(CodeLibraryNotFound, "指定的媒体库不存在。"),
		nativeDocError(CodeInvalidParam, "请求为空或字段类型非法。"),
		nativeDocError(CodeOutOfRange, "查询项超过 200 个或单项超过 1024 字符。"))
	setBody("POST", "/api/v1/items/batch-delete", "按序批量删除指定影片/分集及其媒体文件，返回每项的 deleted/failed 状态与错误码。",
		`{"deleted":1,"failed":1,"results":[{"id":"<item-id>","status":"deleted"},{"id":"missing","status":"failed","code":1200,"message":"资源不存在"}]}`,
		`{"item_ids":["<item-id>"]}`, true,
		body("item_ids", "string[]", "待删除条目 ID 列表，1–200 项。", true))
	addErrors("POST", "/api/v1/items/batch-delete",
		nativeDocError(CodeInvalidParam, "item_ids 为空或格式非法。"),
		nativeDocError(CodeOutOfRange, "item_ids 超过 200 项。"))
	setBody("POST", "/api/v1/items/tags/normalize", "按标签别名与广告屏蔽词规则批量预览（dry_run=true）或写回 sidecar 与 catalog 并刷新内存索引。",
		`{"dry_run":true,"scanned":10,"updated":2,"unchanged":8,"failed":0,"not_found":0,"results":[{"item_id":"<item-id>","name":"Example","status":"would_update","before":["中文字幕","广告"],"after":["中字"]}]}`,
		`{"library":"movies","dry_run":true,"tag_rules":{"aliases":[{"from":"中文字幕","to":"中字"}],"blocked_tags":["广告"]}}`, true,
		body("library", "string", "可选媒体库 ID，逗号分隔。", false),
		body("item_ids", "string[]", "可选限定条目 ID 列表，最多 500 项。", false),
		body("dry_run", "boolean", "为 true 时仅预览变更，不落盘写入。", false),
		body("tag_rules", "object", "标签清洗规则：aliases（from/to 或 source/target）与 blocked_tags。", true))
	addErrors("POST", "/api/v1/items/tags/normalize",
		nativeDocError(CodeLibraryNotFound, "指定的媒体库不存在。"),
		nativeDocError(CodeInvalidParam, "tag_rules 为空或字段类型非法。"),
		nativeDocError(CodeOutOfRange, "item_ids 超过 500 项。"))
	setBody("POST", "/api/v1/audit/metadata", "结合元数据完整度（overview/image/people/code/year/genre/runtime/studio）与标签归一化规则单次服务端体检，返回待处理清单与分项汇总。",
		`{"items":[{"item":{"id":"<item-id>","name":"Example","metadata_status":"complete"},"issues":["tags"],"normalized_tags":["中字"]}],"total":1,"offset":0,"limit":50,"summary":{"audited_count":100,"matched_count":1,"missing_by_field":{"tags":1}}}`,
		`{"library":"movies","issues":["overview","cover","tags"],"tag_rules":{"aliases":[{"from":"中文字幕","to":"中字"}],"blocked_tags":["广告"]},"limit":50,"offset":0}`, false,
		body("library", "string", "可选媒体库 ID，逗号分隔。", false),
		body("type", "string", "可选条目类型：Movie、Series、Season 或 Episode。", false),
		body("issues", "string[]", "可选体检维度：overview、image/cover、people/actors、code、year、genre、runtime、studio、tags。", false),
		body("tag_rules", "object", "可选标签清洗规则（aliases 与 blocked_tags）。", false),
		body("limit", "integer", "每页条数 1–500，默认 50。", false),
		body("offset", "integer", "起始偏移量，默认 0。", false))
	addErrors("POST", "/api/v1/audit/metadata",
		nativeDocError(CodeLibraryNotFound, "指定的媒体库不存在。"),
		nativeDocError(CodeInvalidParam, "type、issues 或请求字段非法。"),
		nativeDocError(CodeOutOfRange, "limit 或 offset 超出范围。"))
	smartPlaylistItem := `{"id":"sp_01","user_id":"<user-id>","name":"收藏演员高分未看","library_id":"movies","rules":{"min_rating":8,"played":false,"favorite_actors_only":true,"sort":"added","order":"desc"},"created_at":1760000000,"updated_at":1760000000}`
	set("GET", "/api/v1/smart-playlists", "列出指定用户的服务端持久化智能片单，跨终端共享。",
		`{"user_id":"<user-id>","items":[`+smartPlaylistItem+`]}`, userID)
	addErrors("GET", "/api/v1/smart-playlists", nativeDocError(CodeInvalidParam, "用户不存在。"))
	setBody("POST", "/api/v1/smart-playlists", "创建并持久化智能片单规则（支持收藏演员与三围/罩杯条件）。",
		`{"item":`+smartPlaylistItem+`}`,
		`{"name":"收藏演员高分未看","library_id":"movies","rules":{"min_rating":8,"played":false,"favorite_actors_only":true,"sort":"added","order":"desc"}}`, true,
		body("user_id", "string", "用户 ID；省略时使用默认用户。", false),
		body("name", "string", "片单名称，1–60 字符。", true),
		body("library_id", "string", "可选媒体库 ID（逗号分隔）；省略表示全部库。", false),
		body("rules", "object", "片单规则：actors、genres、tags、studios、year_from/to、min_rating、played、favorites_only、favorite_actors_only、runtime_minutes_min/max、actor_measurements、sort、order。", true))
	addErrors("POST", "/api/v1/smart-playlists",
		nativeDocError(CodeLibraryNotFound, "指定的媒体库不存在。"),
		nativeDocError(CodeInvalidParam, "名称、用户、罩杯或排序字段非法。"),
		nativeDocError(CodeOutOfRange, "年份、评分、片长、三围或条件数量超出范围。"))
	set("GET", "/api/v1/smart-playlists/{id}", "按 ID 读取智能片单详情。", `{"item":`+smartPlaylistItem+`}`, id)
	addErrors("GET", "/api/v1/smart-playlists/{id}", notFound)
	setBody("PUT", "/api/v1/smart-playlists/{id}", "更新已存在的智能片单名称、库范围与规则。",
		`{"item":`+smartPlaylistItem+`}`,
		`{"name":"重命名片单","library_id":"movies","rules":{"favorites_only":true,"sort":"popular","order":"desc"}}`, true, id,
		body("name", "string", "片单名称，1–60 字符。", true),
		body("library_id", "string", "可选媒体库 ID（逗号分隔）。", false),
		body("rules", "object", "完整智能片单规则对象。", true))
	addErrors("PUT", "/api/v1/smart-playlists/{id}", notFound,
		nativeDocError(CodeLibraryNotFound, "指定的媒体库不存在。"),
		nativeDocError(CodeInvalidParam, "名称或规则字段非法。"),
		nativeDocError(CodeOutOfRange, "规则数值或数组长度超出范围。"))
	set("DELETE", "/api/v1/smart-playlists/{id}", "按 ID 删除智能片单。", `{"id":"sp_01","deleted":true}`, id)
	addErrors("DELETE", "/api/v1/smart-playlists/{id}", notFound)
	set("GET", "/api/v1/smart-playlists/{id}/items", "按智能片单规则实时求值并返回分页影片列表（服务端直接求值收藏演员与三围/罩杯条件）。",
		`{"playlist":`+smartPlaylistItem+`,"items":[],"total":0,"offset":0,"limit":50}`,
		id, userID,
		query("sort", "string", "可选单次覆盖排序字段。"),
		query("order", "string", "可选单次覆盖排序方向：asc 或 desc。"),
		query("limit", "integer", "每页条数 1–500，默认 50。"),
		query("offset", "integer", "起始偏移量，默认 0。"))
	addErrors("GET", "/api/v1/smart-playlists/{id}/items", notFound,
		nativeDocError(CodeInvalidParam, "user_id、sort、order、limit 或 offset 非法。"),
		nativeDocError(CodeOutOfRange, "limit 或 offset 超出范围。"))
	setBody("POST", "/api/v1/playback/report", "统一处理 start、progress、ping、stop。progress 与 stop 会同步用户播放位置，并按有效进度样本累计观看时长。stop 同时终止关联转码会话。",
		`{"event":"start","play_session_id":"<session-id>"}`,
		`{"event":"start","play_session_id":"<session-id>","item_id":"<item-id>","position_ticks":0,"recommendation":{"id":"<recommendation-id>","source_item_id":"<seed-id>","item_id":"<item-id>","rank":1}}`,
		true,
		body("event", "string", "start、progress、ping 或 stop；start 需要 item_id 与 play_session_id。", true),
		body("play_session_id", "string", "播放会话 ID；除 start 校验条目外，其余事件都需要已有会话。", true),
		body("item_id", "string", "条目 ID；start 必填。", false),
		body("position_ticks", "integer", "播放位置，100ns 单位；0 至 7 天。", false),
		body("is_paused", "boolean", "是否暂停。", false),
		body("play_method", "string", "播放方式，例如 DirectPlay、DirectStream、Transcode。", false),
		body("playlist_item_id", "string", "播放列表项 ID。", false),
		body("device_id", "string", "设备 ID。", false),
		body("client", "string", "客户端名称。", false),
		body("user_id", "string", "用户 ID；省略时使用默认用户。", false),
		body("recommendation", "object", "从推荐入口播放时，在 start 中原样回传候选的 recommendation 对象。", false))
	addErrors("POST", "/api/v1/playback/report",
		nativeDocError(CodeNotFound, "条目或播放会话不存在。"),
		nativeDocError(CodeInvalidParam, "播放字段或推荐归因对象非法。"),
		nativeDocError(CodeOutOfRange, "播放位置超出允许范围。"))
	details["GET /api/v1/people/{id}/images/{type}"] = apiDocDetail{
		Parameters: []apiDocParameter{
			id,
			path("type", "兼容路由参数；当前只返回人物主图，不按 type 筛选。"),
			query("maxWidth", "integer", "目标最大宽度 1–8192；省略或 0 返回原图。"),
			query("maxHeight", "integer", "目标最大高度 1–8192；省略或 0 返回原图。"),
		},
		RequestHeaders: imageHeaders,
		Responses: append(imageResponses[:len(imageResponses):len(imageResponses)],
			nativeDocError(CodeInvalidParam, "缩放尺寸不是整数。"),
			nativeDocError(CodeOutOfRange, "缩放尺寸为负数或超过 8192。")),
	}
	setBody("POST", "/api/v1/items/{id}/prewarm", "预热条目主媒体源的 MP4 虚拟 faststart/hvc1 偏移、关键帧索引与 480px 主图缩略图，减少详情打开与首帧起播等待。",
		`{"item_id":"<item-id>","media_source_id":"<source-id>","mp4_patched_offsets":2,"faststart_ready":true,"keyframe_count":2160,"thumbnail_warmed":true,"elapsed_ms":4}`,
		`{"warm_thumbnail":true}`, false,
		id,
		body("media_source_id", "string", "指定媒体源 ID；省略时选择条目的主媒体源。", false),
		body("warm_thumbnail", "boolean", "是否同时预生成 480px Primary 缩略图，默认 true。", false))
	addErrors("POST", "/api/v1/items/{id}/prewarm",
		nativeDocError(CodeMediaNotFound, "条目不存在。"),
		nativeDocError(CodeMediaSourceMissing, "指定媒体源不存在。"),
		nativeDocError(CodeNoPlayableSource, "条目没有可播放的媒体源。"))
	set("GET", "/api/v1/items/{id}/keyframes", "返回条目主媒体源的 MP4 关键帧时间戳列表（毫秒，基于 stts/stss 解析并内存缓存），供客户端把拖动缩略图与播放器 Seek 对齐到同一关键帧。",
		`{"item_id":"<item-id>","media_source_id":"<source-id>","keyframes_ms":[0,3840],"count":2,"source":"mp4_stss"}`,
		id, query("media_source_id", "string", "指定媒体源 ID；省略时选择条目的主媒体源。"))
	addErrors("GET", "/api/v1/items/{id}/keyframes",
		nativeDocError(CodeMediaNotFound, "条目不存在。"),
		nativeDocError(CodeMediaSourceMissing, "指定媒体源不存在。"),
		nativeDocError(CodeNoPlayableSource, "条目没有可播放的媒体源。"))
	setBody("POST", "/api/v1/items/{id}/playback", "按客户端直放支持与分辨率/码率限制协商最优播放方案（direct、remux 或 transcode），返回播放 URL、音字幕轨列表与转码决策。",
		`{"mode":"remux","url":"/api/v1/items/<item-id>/master.m3u8","play_session_id":"<session-id>","direct_url":"/api/v1/items/<item-id>/stream","hls_url":"/api/v1/items/<item-id>/master.m3u8","container":"mkv","duration_ticks":0,"bitrate":0,"media_source":{},"media_sources":[],"streams":[],"subtitles":[]}`,
		`{"video_codecs":["h264","hevc"],"audio_codecs":["aac"],"allow_transcode":true}`, false,
		id,
		body("media_source_id", "string", "指定媒体源 ID；省略时选择条目的主媒体源。", false),
		body("direct_play_containers", "string[]", "客户端支持直放的容器列表。", false),
		body("enable_direct_play", "boolean", "是否允许直放，默认 true。", false),
		body("allow_transcode", "boolean", "是否允许视频转码，默认 true。", false),
		body("allow_video_stream_copy", "boolean", "是否允许视频流复制，默认 true。", false),
		body("allow_audio_stream_copy", "boolean", "是否允许音频流复制，默认 true。", false),
		body("video_codecs", "string[]", "客户端支持直放的视频编码列表。", false),
		body("audio_codecs", "string[]", "客户端支持直放的音频编码列表。", false),
		body("max_width", "integer", "最大允许宽度。", false),
		body("max_height", "integer", "最大允许高度。", false),
		body("max_bitrate", "integer", "最大允许码率（bps）。", false),
		body("audio_stream_index", "integer", "媒体源的绝对音频流序号，-1 或省略使用默认音轨。", false),
		body("subtitle_stream_index", "integer", "字幕轨序号。", false))
	addErrors("POST", "/api/v1/items/{id}/playback",
		nativeDocError(CodeMediaNotFound, "条目或媒体文件不存在。"),
		nativeDocError(CodeDirectPlayUnsupported, "没有满足客户端限制且策略允许的播放流。"),
		nativeDocError(CodeTranscoderUnavailable, "转码器不可用。"))
	details["GET /api/v1/items/{id}/stream"] = apiDocDetail{
		Parameters: []apiDocParameter{id, query("media_source_id", "string", "媒体源 ID；省略使用主媒体源。")},
		RequestHeaders: []apiDocHeader{
			{Name: "Range", Description: "可选字节范围，用于跳转和渐进式下载。", Example: "bytes=0-1023"},
			{Name: "If-Modified-Since", Description: "按源文件修改时间校验 304 缓存。", Example: "Fri, 02 Jan 2026 03:04:05 GMT"},
		},
		Responses: []apiDocResponse{
			{Status: 200, ContentType: "video/*", Description: "完整视频源文件流（支持 HEAD）。"},
			{Status: 206, ContentType: "video/*", Description: "部分视频字节（Content-Range）。"},
			{Status: 304, Description: "源文件未修改，无响应体。"},
			nativeDocError(CodeMediaNotFound, "媒体条目或源文件不存在。"),
		},
	}
	details["GET /api/v1/items/{id}/master.m3u8"] = apiDocDetail{
		Parameters: []apiDocParameter{id,
			query("media_source_id", "string", "媒体源 ID。"),
			query("play_session_id", "string", "播放会话 ID；省略时自动生成。"),
			query("video_codec", "string", "目标视频编码（如 h264/hevc）。"),
			query("audio_codec", "string", "目标音频编码（默认 aac）。"),
			query("audio_stream_index", "integer", "媒体源的绝对音频流序号，-1 或省略使用默认音轨。"),
			query("subtitle_stream_index", "integer", "首选 HLS 文本字幕流的绝对序号。"),
			query("max_width", "integer", "目标最大宽度。"),
			query("max_height", "integer", "目标最大高度。"),
			query("segment_length", "integer", "HLS 分片时长（秒）。"),
			query("allow_video_stream_copy", "boolean", "为 false 时强制重编码视频。"),
		},
		Responses: []apiDocResponse{
			{Status: 200, ContentType: "application/vnd.apple.mpegurl", Description: "HLS Master M3U8 列表。", Example: "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=4000000\n/api/v1/items/<id>/hls/<sessionId>/main.m3u8"},
			nativeDocError(CodeMediaNotFound, "媒体条目或源文件不存在。"),
			nativeDocError(CodeInvalidParam, "音频流序号非法或未指向可选音轨。"),
			nativeDocError(CodeTranscodeQuota, "并发配额已满或硬件/编码策略不允许。"),
			nativeDocError(CodeTranscoderUnavailable, "系统未检测到可用 ffmpeg。"),
		},
	}
	details["GET /api/v1/items/{id}/hls/{sessionId}/{file}"] = apiDocDetail{
		Parameters: []apiDocParameter{id, path("sessionId", "HLS 转码会话 ID。"), path("file", "main.m3u8 或 seg_XXXXX.ts。")},
		Responses: []apiDocResponse{
			{Status: 200, ContentType: "application/vnd.apple.mpegurl", Description: "main.m3u8 播放列表或 video/mp2t 切片字节。"},
			nativeDocError(CodeInvalidParam, "文件名非法。"),
			nativeDocError(CodeTranscodeNotFound, "转码会话不存在或已过期。"),
		},
	}
	set("GET", "/api/v1/playback/cache", "查看活动或闲置转码/字幕缓存及条目缩略图的总字节数。",
		`{"transcode_bytes":123456,"thumbnail_bytes":1234}`)
	set("DELETE", "/api/v1/playback/cache", "清理闲置转码/字幕缓存及条目缩略图，返回剩余字节数。活动转码会话继续运行。",
		`{"transcode_bytes":123456,"thumbnail_bytes":0}`)
	details["GET /api/v1/items/{id}/subtitles/{index}"] = apiDocDetail{
		Parameters: []apiDocParameter{id, path("index", "字幕流绝对序号。支持 .vtt（默认）、.m3u8（文本字幕的 HLS 列表）或 .sup（PGS）。"), query("media_source_id", "string", "媒体源 ID；MediaSourceId 为兼容别名。")},
		Responses: []apiDocResponse{
			{Status: 200, ContentType: "text/vtt、application/vnd.apple.mpegurl 或 application/octet-stream", Description: "WebVTT 字幕正文、文本字幕 HLS 列表或 PGS SUP。"},
			nativeDocError(CodeSubtitleNotFound, "指定序号的字幕不存在，或轨道与请求的输出格式不匹配。"),
			nativeDocError(CodeSubtitleFailed, "字幕提取或转换失败。"),
			nativeDocError(CodeTranscodeQuota, "字幕提取任务达到并发上限。"),
			nativeDocError(CodeTranscoderUnavailable, "内嵌字幕提取依赖 FFmpeg。"),
			nativeDocError(CodeInvalidParam, "字幕序号非法。"),
		},
	}
	set("GET", "/api/v1/playback/status", "查看本机 FFmpeg 可用性、硬件加速后端（qsv/vaapi/software）、编码器列表、并发配额与活动转码会话。",
		`{"capabilities":{"available":true,"device_ready":false,"preferred_backend":"software","encoders":["libx264","aac"]},"active":[],"active_sessions":0}`)
	set("GET", "/api/v1/playback/statistics", "按影片和演员汇总播放区间的观看时长。user_id 省略时统计所有用户，limit 为 1–200、默认 20。",
		`{"user_id":"<user-id>","movies":[{"id":"<item-id>","name":"Example","watched_milliseconds":12000}],"actors":[{"id":"<person-id>","name":"Alice","watched_milliseconds":12000}]}`,
		query("user_id", "string", "用户 ID；省略时统计所有用户。UserId 是兼容别名。"),
		query("limit", "integer", "返回数量 1–200，默认 20。"))
	addErrors("GET", "/api/v1/playback/statistics", nativeDocError(CodeInvalidParam, "limit 不是整数。"),
		nativeDocError(CodeOutOfRange, "limit 超出 1–200。"))
	set("GET", "/api/v1/playback/intervals", "返回播放区间明细，按开始时间倒序。user_id 与 item_id 可选过滤，limit 为 1–200、默认 50，offset 默认 0。",
		`{"items":[{"id":1,"user_id":"<user-id>","item_id":"<item-id>","play_session_id":"<session-id>","started_at_ms":1760000000000,"ended_at_ms":1760000002000,"start_position_ticks":0,"end_position_ticks":20000000,"watched_milliseconds":2000,"client":"Jellyfin","device_id":"device-1","play_method":"DirectPlay","source":"report"}],"total":1,"limit":50,"offset":0,"user_id":"<user-id>","item_id":""}`,
		query("user_id", "string", "用户 ID；省略时不过滤用户。UserId 是兼容别名。"),
		query("item_id", "string", "按条目过滤；省略表示不过滤。"),
		query("limit", "integer", "返回数量 1–200，默认 50。"), query("offset", "integer", "起始偏移，默认 0。"))
	addErrors("GET", "/api/v1/playback/intervals", nativeDocError(CodeInvalidParam, "limit 或 offset 不是整数。"),
		nativeDocError(CodeOutOfRange, "limit 超出 1–200，或 offset 为负数。"))
	set("DELETE", "/api/v1/playback/transcodes/{sessionId}", "立即停止指定转码会话并清理临时切片目录。",
		`{"stopped":true,"play_session_id":"<session-id>"}`, path("sessionId", "活动转码会话 ID。"))
	addErrors("DELETE", "/api/v1/playback/transcodes/{sessionId}", nativeDocError(CodeTranscodeNotFound, "转码会话不存在或已结束。"))
	set("GET", "/api/v1/analysis/status", "分析库启用状态和特征版本；启用时另含 queued、pending、total、ok、failed、last_analyzed_at。",
		`{"enabled":false,"feature_version":1}`)
	set("POST", "/api/v1/analysis/backfill", "返回本次成功持久化入队数量；并不代表 FFmpeg 分析已完成。", `{"queued":0}`)
	addErrors("POST", "/api/v1/analysis/backfill", nativeDocError(CodeConflict, "分析库或媒体索引不可用。"))
	set("GET", "/api/v1/people", "人物列表；默认游标分页；match_mode=fuzzy 支持简繁/日文异体/假名归一化与一处编辑距离分层排序，并支持三围与罩杯筛选。",
		`{"items":[]}`, query("q", "string", "按人物名称搜索。"),
		query("match_mode", "string", "匹配模式：contains（默认）或 fuzzy（简繁/假名/1编辑距离分层排序）。"),
		query("library", "string", "媒体库 ID，多个值以逗号分隔。"),
		query("person_type", "string", "职业过滤（如 Actor），多个值以逗号分隔。"),
		query("genre", "string", "按参演作品的类型筛选，逗号分隔。"),
		query("tag", "string", "按参演作品的标签筛选，逗号分隔。"),
		query("year", "string", "按参演作品的年份筛选，逗号分隔。"),
		query("min_bust", "number", "最小胸围（cm，>0）。"), query("max_bust", "number", "最大胸围（cm，>0）。"),
		query("min_waist", "number", "最小腰围（cm，>0）。"), query("max_waist", "number", "最大腰围（cm，>0）。"),
		query("min_hips", "number", "最小臀围（cm，>0）。"), query("max_hips", "number", "最大臀围（cm，>0）。"),
		query("cups", "string", "罩杯字母列表，逗号分隔（如 C,E,FF）。"),
		userID, query("favorite", "boolean", "按人物收藏状态筛选（需 user_id）。"), limit, cursor,
		query("offset", "integer", "仅 match_mode=fuzzy 支持的偏移量，默认 0。"))
	addErrors("GET", "/api/v1/people", nativeDocError(CodeInvalidParam, "limit、year、match_mode、cups 或 favorite 格式非法。"),
		nativeDocError(CodeOutOfRange, "三围区间或偏移量越界。"),
		nativeDocError(CodeInvalidCursor, "分页游标无效。"))
	set("GET", "/api/v1/people/rankings", "演员热度排名与标准统计接口。聚合每个演员的影片数量、已看/收藏影片数、播放次数、观看毫秒/分钟/小时、平均评分与最近观看时间，并按播放次数、观看分钟、影片数量的归一化权重计算 0–100 热度得分，支持多维筛选与分页。",
		`{"user_id":"<user-id>","weights":{"play_count":0.5,"watched_minutes":0.35,"movie_count":0.15},"sort":"score","order":"desc","total":1,"limit":20,"offset":0,"page":1,"total_pages":1,"has_more":false,"summary":{"total_actors":1,"active_actors":1,"favorite_actors":0,"total_movies":3,"total_play_count":10,"total_watched_milliseconds":5400000,"total_watched_minutes":90,"total_watched_hours":1.5},"items":[{"rank":1,"id":"<person-id>","name":"Alice","has_image":true,"is_favorite":false,"movie_count":3,"played_movie_count":2,"favorite_movie_count":1,"play_count":10,"watched_milliseconds":5400000,"watched_minutes":90,"watched_hours":1.5,"average_rating":8.5,"last_played_date":"2026-02-03T04:05:06Z","score":100,"score_breakdown":{"play_count":50,"watched_minutes":35,"movie_count":15}}]}`,
		query("user_id", "string", "用户 ID；省略时汇总所有用户。UserId 是兼容别名。"),
		query("library", "string", "媒体库 ID，多个值以逗号分隔。"),
		query("q", "string", "按演员姓名或原名模糊搜索。"),
		query("favorite", "boolean", "按演员收藏状态筛选。"),
		query("only_watched", "boolean", "设为 true 时仅返回有播放次数或观看时长的演员。"),
		query("only_unwatched", "boolean", "设为 true 时仅返回完全未观看过的演员；与 only_watched 互斥。"),
		query("min_plays", "integer", "最小播放次数下限（>= 0）。"),
		query("min_movies", "integer", "最小影片数量下限（>= 0）。"),
		query("play_count_weight", "number", "播放次数权重（>= 0，默认 0.5）；三个权重归一化后计算得分。"),
		query("watched_minutes_weight", "number", "播放分钟权重（>= 0，默认 0.35）。"),
		query("movie_count_weight", "number", "影片数量权重（>= 0，默认 0.15）。"),
		query("sort", "string", "排序字段：score（默认）、play_count、watched_minutes（兼容 watched_hours/watched_milliseconds）、movie_count、played_movie_count、favorite_movie_count、last_played 或 name。"),
		query("order", "string", "排序方向：asc 或 desc；name 默认 asc，其余默认 desc。"),
		query("limit", "integer", "每页条数 1–200，默认 20。"),
		query("offset", "integer", "起始偏移量（>= 0），与 page 互斥。"),
		query("page", "integer", "1 起始页码（>= 1），与 offset 互斥。"))
	addErrors("GET", "/api/v1/people/rankings",
		nativeDocError(CodeInvalidParam, "权重、排序、布尔或分页参数格式非法。"),
		nativeDocError(CodeOutOfRange, "limit、offset、page、min_plays、min_movies 或权重超出允许范围（含三项权重全为 0）。"),
		nativeDocError(CodePaginationConflict, "同时传入了 offset 与 page。"))
	set("GET", "/api/v1/people/stale", "找出长时间未观看且参演作品与用户最爱画像匹配度较低的演员，汇总可回收空间与原因。",
		`{"user_id":"<user-id>","profile_source":"favorites","effective_profile":"favorites","has_profile":true,"inactive_days":180,"sort":"cold_score","order":"desc","total":1,"limit":50,"offset":0,"has_more":false,"summary":{"total_actors":1,"never_played_actors":1,"total_movies":3,"reclaimable_bytes":3221225472,"profile_seed_count":5,"favorite_actor_seed_count":2},"items":[]}`,
		userID, query("library", "string", "媒体库 ID，逗号分隔。"),
		query("inactive_days", "integer", "未观看天数阈值 1–3650，默认 180。"),
		query("include_never_played", "boolean", "是否包含从未播放且最近入库超过阈值的演员，默认 true。"),
		query("exclude_favorites", "boolean", "是否排除已收藏演员，默认 true。"),
		query("exclude_with_favorite_movies", "boolean", "是否排除参演过收藏影片的演员，默认 true。"),
		query("max_affinity", "number", "最爱画像平均亲和度上限 0–1。"),
		query("profile_source", "string", "画像来源：favorites（默认）、watched、both 或 auto。"),
		query("min_movies", "integer", "最小作品数下限 1–10000，默认 1。"),
		query("q", "string", "按演员姓名或原名筛选。"),
		query("sort", "string", "cold_score（默认）、affinity、inactive_days、size_bytes、movie_count 或 name。"),
		query("order", "string", "asc 或 desc；affinity/name 默认 asc，其余默认 desc。"),
		query("limit", "integer", "每页条数 1–200，默认 50。"), query("offset", "integer", "起始偏移量，默认 0。"))
	addErrors("GET", "/api/v1/people/stale",
		nativeDocError(CodeLibraryNotFound, "指定的媒体库不存在。"),
		nativeDocError(CodeInvalidParam, "用户、布尔、排序或数值参数格式非法。"),
		nativeDocError(CodeOutOfRange, "inactive_days、max_affinity、min_movies、limit 或 offset 超出允许范围。"))
	set("GET", "/api/v1/people/{id}", "人物 ID、姓名、简介、出生日期等资料，以及可选库/用户范围的作品与观看统计 stats。",
		`{"id":"<person-id>","name":"Example","updated_at":1760000000,"stats":{"movie_count":3,"total_item_count":3,"played_movie_count":1,"favorite_movie_count":1,"play_count":2,"watched_milliseconds":600000}}`,
		id, query("library", "string", "可选媒体库 ID，逗号分隔；限定 stats 统计范围。"), userID)
	addErrors("GET", "/api/v1/people/{id}", notFound,
		nativeDocError(CodeLibraryNotFound, "指定的媒体库不存在。"),
		nativeDocError(CodeInvalidParam, "user_id 不存在。"))
	set("GET", "/api/v1/people/{id}/items", "人物资料及其参演的条目，支持按 library 过滤并返回匹配总数 total。",
		`{"person":{"id":"<person-id>","name":"Example","updated_at":0},"items":[],"total":0}`,
		id, query("library", "string", "可选媒体库 ID，逗号分隔。"), userID, query("limit", "integer", "返回数量 1–200，默认 200。"))
	addErrors("GET", "/api/v1/people/{id}/items", notFound,
		nativeDocError(CodeLibraryNotFound, "指定的媒体库不存在。"),
		nativeDocError(CodeInvalidParam, "limit 或 user_id 非法。"))
	set("GET", "/api/v1/people/{id}/related", "人物资料、作品、合作演员及相似人物；co_actors 基于全量作品统计，可选附带共同作品清单与用户收藏/播放统计。",
		`{"person":{"id":"<person-id>","name":"Example","updated_at":0},"items":[],"total_items":0,"co_actors":[],"similar_people":[]}`,
		id, query("library", "string", "可选媒体库 ID，逗号分隔。"),
		userID, query("include_shared_items", "boolean", "设为 true 时在 co_actors 中返回共同作品 shared_items。"), relationLimit)
	addErrors("GET", "/api/v1/people/{id}/related", notFound,
		nativeDocError(CodeLibraryNotFound, "指定媒体库不存在。"),
		nativeDocError(CodeInvalidParam, "limit、user_id 或 include_shared_items 参数非法。"))
	for _, dimension := range []string{"genres", "tags", "studios", "years"} {
		set("GET", "/api/v1/"+dimension, "聚合值及条目数，按数量降序排列。", `{"items":[{"value":"Example","count":1}]}`)
	}
	set("GET", "/api/v1/changes", "返回当前条目的增量；after_revision 按 change_revision 精确升序，since 为兼容的包含式 Unix 秒边界。",
		`{"items":[],"next_revision":12}`,
		query("since", "integer", "Unix 秒；按 updated_at >= since 返回，省略或 0 返回全部当前条目。"),
		query("after_revision", "integer", "上次响应的 next_revision；返回 change_revision 严格更大的条目。"))
	addErrors("GET", "/api/v1/changes",
		nativeDocError(CodeInvalidParam, "since 或 after_revision 不是合法整数。"))
	set("GET", "/api/v1/incomplete", "元数据不完整与体检条目，按命中缺失字段数量降序排列，支持按媒体库、类型与缺失维度筛选和分页。",
		`{"items":[],"total":0,"offset":0,"limit":50,"summary":{"incomplete_count":0,"missing_by_field":{}}}`,
		query("library", "string", "可选媒体库 ID，逗号分隔。"),
		query("type", "string", "条目类型：Movie、Series、Season 或 Episode。"),
		query("issue", "string", "缺失维度筛选（逗号分隔，missing 为兼容别名）：overview、image/cover、people/actors、code、production_year/year、genre、runtime、studio。"),
		query("offset", "integer", "起始偏移量，默认 0。"),
		query("limit", "integer", "返回数量 1–500，默认 50。"))
	addErrors("GET", "/api/v1/incomplete",
		nativeDocError(CodeLibraryNotFound, "指定的媒体库不存在。"),
		nativeDocError(CodeInvalidParam, "limit、offset、type 或 issue 参数非法。"),
		nativeDocError(CodeOutOfRange, "limit 或 offset 为负数。"))
	details["GET /api/v1/openapi.json"] = apiDocDetail{Responses: []apiDocResponse{{
		Status: 200, ContentType: "application/json",
		Description: "OpenAPI 3.1 JSON，包含服务信息及原生和兼容接口的 paths；不使用原生响应信封。",
		Example:     `{"openapi":"3.1.0","info":{"title":"vfast API","version":"0.1.0-dev"},"servers":[{"url":"/"}],"paths":{},"x-vfast-jellyfin-version":"10.11.0"}`,
	}}}
	set("GET", "/api/v1/api-docs", "返回生成时间、接口版本和所有 routes；每个路由包含请求、参数及响应说明。",
		`{"generated_at":"2026-01-02T03:04:05Z","jellyfin_version":"10.11.0","native_prefix":"/api/v1","compatibility_root":"/","routes":[]}`)
	return details
}
