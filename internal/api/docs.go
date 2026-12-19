package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

type apiRouteSummary struct {
	Method   string `json:"method"`
	Path     string `json:"path"`
	Group    string `json:"group"`
	Summary  string `json:"summary"`
	Auth     string `json:"auth"`
	Params   string `json:"params,omitempty"`
	Request  string `json:"request,omitempty"`
	Response string `json:"response"`
	Status   string `json:"status"`
}

type apiDocParameter struct {
	Name        string `json:"name"`
	In          string `json:"in"`
	Type        string `json:"type"`
	Required    bool   `json:"required"`
	Description string `json:"description"`
}

type apiDocHeader struct {
	Name        string `json:"name"`
	Required    bool   `json:"required"`
	Description string `json:"description"`
	Example     string `json:"example,omitempty"`
}

type apiDocResponse struct {
	Status      int    `json:"status"`
	ContentType string `json:"content_type,omitempty"`
	Description string `json:"description"`
	Example     string `json:"example,omitempty"`
}

type apiDocDetail struct {
	RequestContentType string            `json:"request_content_type,omitempty"`
	RequestExample     string            `json:"request_example,omitempty"`
	RequestExampleFile string            `json:"request_example_file,omitempty"`
	Parameters         []apiDocParameter `json:"parameters"`
	RequestHeaders     []apiDocHeader    `json:"request_headers"`
	Responses          []apiDocResponse  `json:"responses"`
}

type apiRouteDoc struct {
	apiRouteSummary
	apiDocDetail
	Deprecated      bool   `json:"deprecated,omitempty"`
	Successor       string `json:"successor,omitempty"`
	DeprecationNote string `json:"deprecation_note,omitempty"`
}

type routeDeprecation struct {
	Successor string
	Note      string
}

var deprecatedNativeRoutes = map[string]routeDeprecation{
	"GET /api/v1/items/{id}/related": {
		Successor: "/api/v1/items/{id}/similar",
		Note:      "早期打包接口，不支持库过滤、个人评分与特征权重；请改用 /api/v1/items/{id}/similar、/api/v1/items/{id}/recommendations 与 /api/v1/people/{id}/related。",
	},
	"GET /api/v1/playback/statistics": {
		Successor: "/api/v1/stats/watch",
		Note:      "早期观看时长子集接口；请改用更完整且支持按库与时区聚合的 /api/v1/stats/watch。",
	},
	"GET /api/v1/movies": {
		Successor: "/api/v1/items?type=Movie",
		Note:      "仅保留用于内置管理页兼容；客户端列表查询请改用原生游标分页接口 GET /api/v1/items?type=Movie。",
	},
	"PUT /api/v1/movies/{id}": {
		Successor: "/api/v1/items/{id}/user-data",
		Note:      "仅保留用于内置管理页兼容；客户端请改用 PUT /api/v1/items/{id}/user-data 或 PUT /api/v1/items/{id}/metadata。",
	},
	"GET /api/v1/overview": {
		Successor: "/api/v1/home",
		Note:      "全库遍历聚合，仅限内置管理台仪表盘偶发加载，勿用于客户端高频轮询；客户端请改用 /api/v1/home 与 /api/v1/stats/watch。",
	},
}

func apiDocumentation() []apiRouteDoc {
	native := []apiRouteSummary{
		{"GET", "/health", "原生", "健康检查", "无", "", "", "status、条目数、分析数、最近扫描时间", "已实现"},
		{"GET", "/admin", "原生", "管理页面", "页面内令牌", "", "", "HTML", "已实现"},
		{"GET", "/api/v1/status", "原生", "服务与索引状态", "read", "", "", "版本、运行时长、类型分布、索引版本", "已实现"},
		{"GET", "/api/v1/metrics", "原生", "服务运行指标与 P50/P95/P99 延迟遥测", "read", "", "", "请求量、状态码分布、延迟分位、Top 路由、缓存命中与 Go 运行时内存", "已实现"},
		{"GET", "/api/v1/overview", "原生", "管理台概览统计", "read", "user_id", "", "类型、人物、标签、厂商、年份、评分、时长、媒体库与行为统计", "已实现"},
		{"GET", "/api/v1/home", "原生", "首页跨库聚合", "read", "user_id、library、type、limit、resume_limit", "", "最近新增未看、最近播放、续播与观看统计", "已实现"},
		{"GET", "/api/v1/discovery", "原生", "跨库四行发现推荐", "read", "user_id、library、library_id、limit、min_rating、shuffle_seed、seed_limit、max_per_actor、quality_weight、freshness_weight、freshness_half_life_days、rating_weight、feedback_weight、track", "", "已跨行去重的 daily、diverse、rewatch 与 gems 推荐", "已实现"},
		{"GET", "/api/v1/search", "原生", "跨库全局搜索", "read", "q、library、type、person_type、user_id、item_limit、movie_limit、person_limit、actor_limit", "", "按匹配度排序的影片与人物（含库内片数）", "已实现"},
		{"POST", "/api/v1/search/by-image", "原生", "以图搜片（零模型视觉+pHash）", "read", "library、user_id、limit", `{"image":"<base64>","library":"movies","limit":20}`, "按视觉与帧感知哈希匹配的影片、相似分与匹配帧位置", "已实现"},
		{"GET", "/api/v1/users", "原生", "可记录观看数据的用户", "read", "", "", "本地与 Jellyfin 历史同步用户", "已实现"},
		{"GET", "/api/v1/movies", "原生", "影片观看记录", "read", "user_id、library、q、year、genre、studio、tag、watched、favorite、resume、rating、min_rating、max_rating、sort、order、limit、offset", "", "影片条目、用户数据、进度与汇总", "已实现"},
		{"GET", "/api/v1/movies/stale", "原生", "久未观看且低最爱画像匹配影片", "read", "user_id、library、inactive_days、include_never_played、exclude_favorites、exclude_favorite_actors、max_affinity、profile_source、q、sort、order、limit、offset", "", "长时间未观看且与最爱画像亲和度较低的影片、可回收空间与原因", "已实现"},
		{"PUT", "/api/v1/movies/{id}", "原生", "写入影片观看记录", "write Bearer", "id", "user_id、playback_position_ticks、played、is_favorite、play_count、last_played_date、rating", "更新后的影片观看记录", "已实现"},
		{"GET", "/api/v1/stats/watch", "原生", "观影轨迹统计", "read", "user_id、library、tz_offset、limit", "", "已看片数、累计播放、名义/实际时长、月度与24小时分布、演员榜与发行商榜", "已实现"},
		{"GET", "/api/v1/playback/statistics", "原生", "观看时长统计", "read", "user_id、limit", "", "影片与演员的累计观看毫秒数", "已实现"},
		{"GET", "/api/v1/playback/intervals", "原生", "观看区间明细", "read", "user_id、item_id、limit、offset", "", "逐段播放区间与匹配总数", "已实现"},
		{"GET", "/api/v1/schedules", "原生", "定时任务状态与历史", "read", "", "", "配置、下次运行、最近结果与执行历史", "已实现"},
		{"POST", "/api/v1/schedules/{name}/run", "原生", "手动触发定时任务", "admin Bearer", "name=scan|analysis|backup", "", "任务 ID、运行记录 ID 与消息", "已实现"},
		{"GET", "/api/v1/settings", "原生", "读取运行设置", "write Bearer", "", "", "{code,data,message} 设置视图", "已实现"},
		{"PUT", "/api/v1/settings", "原生", "保存运行设置", "write Bearer", "", "JSON 设置", "{code,data,message}", "已实现"},
		{"GET", "/api/v1/events", "原生", "SSE 事件流", "read", "", "", "text/event-stream", "已实现"},
		{"GET", "/api/v1/tokens", "原生", "列出访问令牌", "admin Bearer", "", "", "令牌元数据列表", "已实现"},
		{"POST", "/api/v1/tokens", "原生", "签发访问令牌", "admin Bearer", "", "name、role", "令牌元数据与完整明文", "已实现"},
		{"GET", "/api/v1/tokens/{id}/secret", "原生", "复制访问令牌", "admin Bearer", "id", "", "完整令牌明文", "已实现"},
		{"DELETE", "/api/v1/tokens/{id}", "原生", "吊销访问令牌", "admin Bearer", "id", "", "{code,data,message}", "已实现"},
		{"POST", "/api/v1/jellyfin/history-sync", "原生", "按字段同步 Jellyfin 用户与观看历史", "admin Bearer", "", `{"url":"https://jellyfin.example/jellyfin","api_key":"<JELLYFIN_API_KEY>","fields":["user_profiles","played","playback_progress","play_count","last_played","favorites"]}`, "fields 省略时同步全部；显式填写时至少选一项。返回用户数、写入、未变化、保留本地及跳过数量", "已实现"},
		{"POST", "/api/v1/plans", "原生", "预览文件维护", "admin Bearer", "", `{"library":"movies","steps":[{"kind":"mkdir","path":"organized"}]}`, "计划、步骤、冲突与受影响字节数", "已实现"},
		{"GET", "/api/v1/plans/{id}", "原生", "文件维护计划详情", "admin Bearer", "id", "", "持久化计划与执行状态", "已实现"},
		{"POST", "/api/v1/plans/{id}/apply", "原生", "确认执行文件维护", "admin Bearer", "id", "", "步骤结果与审计记录", "已实现"},
		{"GET", "/api/v1/operations", "原生", "文件维护审计", "admin Bearer", "plan_id、limit", "", "操作记录", "已实现"},
		{"GET", "/api/v1/duplicates", "原生", "疑似重复影片检测", "read", "library、mode、min_score、max_phash_distance、limit、offset", "", "重复分组、推荐保留项与可回收字节数", "已实现"},
		{"POST", "/api/v1/duplicates/cleanup-plan", "原生", "生成重复影片清理计划", "admin Bearer", "", `{"library":"movies","keep_item_id":"<keep-id>","delete_item_ids":["<dup-id>"]}`, "持久化维护计划，需再调用 apply 执行", "已实现"},
		{"GET", "/api/v1/diagnostics/storage", "原生", "磁盘占用与大文件排行", "read", "library、top_limit", "", "各库与根目录空间统计及最大条目列表", "已实现"},
		{"GET", "/api/v1/diagnostics/health", "原生", "媒体库完整度与孤儿文件体检", "read", "library、limit、include_orphan_sidecars", "", "缺失字段汇总、孤儿媒体与孤儿 sidecar 列表", "已实现"},
		{"GET", "/api/v1/backups", "原生", "备份列表", "admin Bearer", "", "", "备份目录、保留策略与归档列表", "已实现"},
		{"POST", "/api/v1/backups", "原生", "立即创建备份", "admin Bearer", "", `{"include_images":true,"retain_count":7}`, "新建并校验通过的备份摘要与清单", "已实现"},
		{"GET", "/api/v1/backups/{id}", "原生", "备份详情", "admin Bearer", "id", "", "备份归档信息及完整文件清单", "已实现"},
		{"POST", "/api/v1/backups/{id}/verify", "原生", "校验备份完整性", "admin Bearer", "id", "", "归档 SHA-256、文件校验数与 SQLite 完整性结果", "已实现"},
		{"POST", "/api/v1/backups/{id}/restore", "原生", "预览或恢复备份", "admin Bearer", "id", `{"dry_run":true,"confirm":false}`, "待恢复文件列表与是否需要重启", "已实现"},
		{"DELETE", "/api/v1/backups/{id}", "原生", "删除备份", "admin Bearer", "id", "", "删除结果", "已实现"},
		{"GET", "/api/v1/libraries", "原生", "媒体库列表", "read", "cover_mode", "", "库 ID、名称、根目录、条目数、cover_mode、poster 与 thumb 封面", "已实现"},
		{"GET", "/api/v1/libraries/{id}/stats", "原生", "单库统计", "read", "id", "", "总数与 Movie/Series/Episode 分布", "已实现"},
		{"GET", "/api/v1/libraries/{id}/images/{type}", "原生", "媒体库封面图片", "read", "id、type、cover_mode、maxWidth、maxHeight", "", "媒体库 poster/thumb 图片二进制，支持降采样、ETag/Range", "已实现"},
		{"POST", "/api/v1/libraries/{id}/images/{type}", "原生", "上传媒体库自定义封面", "write Bearer", "id、type", "原始 JPEG/PNG/GIF 字节", "上传后的媒体库封面元数据", "已实现"},
		{"DELETE", "/api/v1/libraries/{id}/images/{type}", "原生", "删除媒体库自定义封面", "write Bearer", "id、type", "", "删除结果", "已实现"},
		{"GET", "/api/v1/library-settings", "原生", "读取媒体库设置与扫描进度", "write Bearer", "", "", "媒体库配置及每库 scan_progress", "已实现"},
		{"PUT", "/api/v1/library-settings/{id}", "原生", "保存媒体库设置", "write Bearer", "id", "name、enabled、roots、cover_mode", "{code,data,message}", "已实现"},
		{"DELETE", "/api/v1/library-settings/{id}", "原生", "删除媒体库及派生数据", "write Bearer", "id", "", "不删除媒体文件", "已实现"},
		{"POST", "/api/v1/scan", "原生", "启动扫描", "write", "", "library 或 library_id", "扫描任务", "已实现"},
		{"POST", "/api/v1/scan/paths", "原生", "同步增量扫描指定路径", "write", "", `{"library":"movies","paths":["/media/Movies/ABC-123"]}`, "仅扫描指定目录或文件并同步更新内存索引，返回 stats、changed_ids、removed_ids 与 items", "已实现"},
		{"GET", "/api/v1/scan/{taskId}", "原生", "扫描任务状态", "read", "taskId", "", "阶段、进度、统计与错误", "已实现"},
		{"GET", "/api/v1/items", "原生", "条目查询", "read", "library、type、year、genre、tag、studio、person、person_ids、person_name、person_type、favorite_actors_only、q、user_id、favorite、played、sort、order、limit、cursor、offset", "", "条目列表与游标", "已实现"},
		{"GET", "/api/v1/items/{id}", "原生", "条目详情", "read", "id", "", "条目、缺失字段与完整度", "已实现"},
		{"GET", "/api/v1/items/{id}/related", "原生", "条目关联", "read", "id、limit", "", "条目、演职、相似条目与人物", "已实现"},
		{"GET", "/api/v1/items/{id}/similar", "原生", "相似条目", "read", "id、library_id、user_id、limit、rating、min_rating、max_rating、rating_weight、feedback_weight、track", "", "分数、原因与播放归因信息", "已实现"},
		{"GET", "/api/v1/items/{id}/recommendations", "原生", "同类项推荐", "read", "id、library_id、user_id、limit、cursor、include_watched、quality_weight、freshness_weight、freshness_half_life_days、max_per_actor、rating_weight、feedback_weight、track", "", "未看同类候选、得分、推荐原因与播放归因信息", "已实现"},
		{"GET", "/api/v1/items/{id}/series-recommendations", "原生", "同剧集与同系列推荐", "read", "id、library_id、user_id、limit、include_watched", "", "同剧集的其它分集与同系列的其它作品", "已实现"},
		{"GET", "/api/v1/items/{id}/images/{type}", "原生", "条目图片", "read", "id、type、index、maxWidth、maxHeight", "", "图片二进制，支持降采样、ETag/Range", "已实现"},
		{"PUT", "/api/v1/items/{id}/metadata", "原生", "写回条目元数据", "write Bearer", "id", "name、original_title、sort_name、overview、production_year、premiere_date、community_rating、official_rating、runtime_ticks、genres、tags、studios、provider_ids、people", "更新后的条目与元数据完整度", "已实现"},
		{"POST", "/api/v1/items/{id}/images/{type}", "原生", "上传条目图片", "write Bearer", "id、type、index", "原始 JPEG/PNG/GIF 字节", "图片元数据", "已实现"},
		{"DELETE", "/api/v1/items/{id}/images/{type}", "原生", "删除条目图片", "write Bearer", "id、type、index", "", "删除结果与路径", "已实现"},
		{"GET", "/api/v1/items/resume", "原生", "用户续播列表", "read", "user_id、library、type、limit", "", "条目、用户数据与进度", "已实现"},
		{"GET", "/api/v1/recommendations", "原生", "推荐列表", "read", "user_id、mode、library_id、seed_limit、include_watched、quality_weight、freshness_weight、freshness_half_life_days、max_per_actor、min_rating、shuffle_seed、offset、limit、cursor、rating_weight、feedback_weight、track", "", "口味画像种子、未看候选、得分、推荐原因，以及重温、待看完与遗珠发现清单", "已实现"},
		{"GET", "/api/v1/recommendations/attributions", "原生", "推荐播放归因", "read", "user_id、limit", "", "推荐来源、被推荐条目、排序位置与个人评分", "已实现"},
		{"GET", "/api/v1/recommendations/feedback", "原生", "推荐反馈统计", "read", "limit", "", "候选接受率与种子点击率", "已实现"},
		{"POST", "/api/v1/recommendations/feedback/rebuild", "原生", "重建推荐反馈权重", "write Bearer", "", "", "重建后的候选与种子统计", "已实现"},
		{"GET", "/api/v1/recommendations/dislikes", "原生", "推荐负反馈列表", "read", "user_id、target_type", "", "用户的屏蔽与降权规则列表", "已实现"},
		{"POST", "/api/v1/recommendations/dislikes", "原生", "新增或更新推荐负反馈", "write Bearer", "", "user_id、target_type、target_key、target_label、action、weight", "保存后的负反馈规则", "已实现"},
		{"DELETE", "/api/v1/recommendations/dislikes/{id}", "原生", "撤销推荐负反馈", "write Bearer", "id", "", "撤销结果", "已实现"},
		{"PUT", "/api/v1/items/{id}/user-data", "原生", "写入条目观看数据", "write Bearer", "id", "user_id、playback_position_ticks、played、is_favorite、play_count、last_played_date、rating", "更新后的用户数据", "已实现"},
		{"POST", "/api/v1/items/lookup", "原生", "批量定位条目", "read", "", `{"paths":["/media/Example.mkv"],"provider_ids":[{"tmdb":"1"}],"codes":["ABC-123"],"library":"movies","path_prefix":"/media"}`, "按查询顺序返回命中条目与未命中项", "已实现"},
		{"POST", "/api/v1/items/batch-delete", "原生", "批量删除条目", "write Bearer", "", `{"item_ids":["<item-id>"]}`, "成功与失败数量及逐项结果明细", "已实现"},
		{"POST", "/api/v1/items/tags/normalize", "原生", "批量标签归一化", "write Bearer", "", `{"library":"movies","dry_run":true,"tag_rules":{"aliases":[{"from":"中文字幕","to":"中字"}],"blocked_tags":["广告"]}}`, "预览或原子写回后的变更计数与逐项 diff", "已实现"},
		{"POST", "/api/v1/audit/metadata", "原生", "元数据与标签规则体检", "read", "", `{"library":"movies","issues":["overview","tags"],"tag_rules":{"aliases":[{"from":"中文字幕","to":"中字"}],"blocked_tags":["广告"]},"limit":50,"offset":0}`, "缺失字段与待清洗标签条目清单及分项汇总", "已实现"},
		{"GET", "/api/v1/smart-playlists", "原生", "智能片单列表", "read", "user_id", "", "指定用户的服务端持久化智能片单列表", "已实现"},
		{"POST", "/api/v1/smart-playlists", "原生", "创建智能片单", "write Bearer", "", `{"name":"高分未看","library_id":"movies","rules":{"min_rating":8,"played":false,"favorite_actors_only":true}}`, "保存后的智能片单", "已实现"},
		{"GET", "/api/v1/smart-playlists/{id}", "原生", "智能片单详情", "read", "id", "", "智能片单规则详情", "已实现"},
		{"PUT", "/api/v1/smart-playlists/{id}", "原生", "更新智能片单", "write Bearer", "id", `{"name":"高分未看","library_id":"movies","rules":{"min_rating":8}}`, "更新后的智能片单", "已实现"},
		{"DELETE", "/api/v1/smart-playlists/{id}", "原生", "删除智能片单", "write Bearer", "id", "", "删除结果", "已实现"},
		{"GET", "/api/v1/smart-playlists/{id}/items", "原生", "求值智能片单影片", "read", "id、user_id、sort、order、limit、offset", "", "实时求值后的影片列表与总数", "已实现"},
		{"POST", "/api/v1/playback/report", "原生", "统一播放上报", "write Bearer", "", "event=start|progress|ping|stop、play_session_id、item_id、position_ticks、is_paused、play_method、playlist_item_id、device_id、client、user_id、recommendation", "事件与会话 ID", "已实现"},
		{"POST", "/api/v1/items/{id}/playback", "原生", "播放协商", "read", "id", "media_source_id、direct_play_containers、allow_transcode、video_codecs、audio_codecs、max_width、max_height、max_bitrate", "播放方式、HLS 地址、媒体源与外挂字幕", "已实现"},
		{"POST", "/api/v1/items/{id}/prewarm", "原生", "播放与封面预热", "read", "id", "media_source_id、warm_thumbnail", "缓存 MP4 faststart/hvc1/关键帧表与 480px 主图缩略图", "已实现"},
		{"GET", "/api/v1/items/{id}/keyframes", "原生", "视频关键帧时间表", "read", "id、media_source_id", "", "MP4 stss 关键帧毫秒列表，用于精确对齐预览图与播放器定位", "已实现"},
		{"GET", "/api/v1/items/{id}/stream", "原生", "直放视频流", "read", "id、media_source_id", "", "200/206 视频字节，Range/If-Modified-Since", "已实现"},
		{"GET", "/api/v1/items/{id}/master.m3u8", "原生", "HLS 主播放列表", "read", "id、media_source_id、play_session_id、video_codec、audio_codec、audio_stream_index、subtitle_stream_index、max_width、max_height、segment_length、allow_video_stream_copy", "", "HLS Master M3U8 与媒体流", "已实现"},
		{"GET", "/api/v1/items/{id}/hls/{sessionId}/{file}", "原生", "HLS 切片与列表", "read", "id、sessionId、file", "", "main.m3u8 或 TS 切片", "已实现"},
		{"GET", "/api/v1/items/{id}/subtitles", "原生", "字幕轨列表", "read", "id、media_source_id", "", "外挂与内嵌字幕轨清单及提取地址", "已实现"},
		{"POST", "/api/v1/items/{id}/subtitles", "原生", "上传外挂字幕", "write Bearer", "id", "media_source_id、language、format、content、overwrite", "写入影片目录的字幕路径与索引信息", "已实现"},
		{"GET", "/api/v1/items/{id}/subtitles/{index}", "原生", "外挂及内嵌字幕", "read", "id、index、media_source_id", "", "文本字幕 WebVTT、字幕列表或 PGS SUP", "已实现"},
		{"GET", "/api/v1/playback/status", "原生", "转码能力与活动会话", "read", "", "", "硬件后端、编码器与活动转码列表", "已实现"},
		{"GET", "/api/v1/playback/cache", "原生", "读取播放缓存占用", "read", "", "", "转码与条目图片缩略图缓存字节数", "已实现"},
		{"DELETE", "/api/v1/playback/cache", "原生", "清理闲置播放缓存", "write Bearer", "", "", "清理后剩余字节数，保留活动转码会话", "已实现"},
		{"DELETE", "/api/v1/playback/transcodes/{sessionId}", "原生", "停止指定转码会话", "write Bearer", "sessionId", "", "stopped", "已实现"},
		{"GET", "/api/v1/analysis/status", "原生", "特征分析状态", "read", "", "", "队列、特征与最近分析", "已实现"},
		{"POST", "/api/v1/analysis/backfill", "原生", "补跑特征分析", "write Bearer", "", "", "入队数量", "已实现"},
		{"GET", "/api/v1/people", "原生", "人物列表", "read", "q、match_mode、library、person_type、genre、tag、year、min_bust、max_bust、min_waist、max_waist、min_hips、max_hips、cups、user_id、favorite、limit、cursor、offset", "", "人物分页（支持模糊匹配与三围/罩杯筛选）", "已实现"},
		{"GET", "/api/v1/people/rankings", "原生", "演员热度排名与统计", "read", "user_id、library、q、favorite、only_watched、only_unwatched、min_plays、min_movies、play_count_weight、watched_minutes_weight、movie_count_weight、sort、order、limit、offset、page", "", "演员排名、播放次数/分钟/小时、影片数量、热度得分与汇总统计", "已实现"},
		{"GET", "/api/v1/people/stale", "原生", "久未观看且低最爱画像匹配演员", "read", "user_id、library、inactive_days、include_never_played、exclude_favorites、exclude_with_favorite_movies、max_affinity、profile_source、min_movies、q、sort、order、limit、offset", "", "长时间未观看且作品与最爱画像亲和度较低的演员、可回收空间与原因", "已实现"},
		{"GET", "/api/v1/people/{id}", "原生", "人物详情与统计", "read", "id、library、user_id", "", "人物资料、可选用户数据与范围统计", "已实现"},
		{"GET", "/api/v1/people/{id}/items", "原生", "人物作品", "read", "id、library、user_id、limit", "", "人物、作品与匹配总数", "已实现"},
		{"GET", "/api/v1/people/{id}/related", "原生", "人物关系", "read", "id、library、user_id、include_shared_items、limit", "", "合作演员（支持共同作品与用户互动）及相似人物", "已实现"},
		{"GET", "/api/v1/people/{id}/images/{type}", "原生", "人物图片", "read", "id、type、maxWidth、maxHeight", "", "图片二进制，支持降采样与 ETag/304", "已实现"},
		{"GET", "/api/v1/genres", "原生", "类型标签聚合", "read", "", "", "取值与计数", "已实现"},
		{"GET", "/api/v1/tags", "原生", "用户标签聚合", "read", "", "", "取值与计数", "已实现"},
		{"GET", "/api/v1/studios", "原生", "工作室聚合", "read", "", "", "取值与计数", "已实现"},
		{"GET", "/api/v1/years", "原生", "年份聚合", "read", "", "", "年份与计数", "已实现"},
		{"GET", "/api/v1/changes", "原生", "增量变更", "read", "after_revision、since（过时）", "", "变更条目与 next_revision", "已实现"},
		{"GET", "/api/v1/incomplete", "原生", "待补刮与元数据体检清单", "read", "library、type、issue、missing、offset、limit", "", "缺字段条目、总数与缺失维度汇总", "已实现"},
		{"GET", "/api/v1/openapi.json", "原生", "OpenAPI 文档", "read", "", "", "OpenAPI 3 JSON", "已实现"},
		{"GET", "/api/v1/api-docs", "原生", "管理页接口文档", "read", "", "", "接口清单", "已实现"},
	}
	compat := []apiRouteSummary{
		{"GET", "/System/Info", "Jellyfin", "服务器信息", "read", "", "", "ServerName、Version=10.11.0", "已实现"},
		{"GET", "/System/Configuration", "Jellyfin", "旧版续播阈值", "read", "", "", "MinResumePct、MaxResumePct、MinResumeDurationSeconds", "已实现"},
		{"GET", "/Users", "Jellyfin", "用户列表", "read", "", "", "读写和管理员密钥可列兼容用户与导入用户，用户令牌仅列自己", "已实现"},
		{"POST", "/Users/New", "Jellyfin", "创建本地用户", "admin", "", `{"Name":"Example","Password":"<password>"}`, "新用户资料", "已实现"},
		{"GET", "/Users/Me", "Jellyfin", "当前用户", "write 或用户 Token", "UserId", "", "Id、Name", "已实现"},
		{"POST", "/Users/AuthenticateByName", "Jellyfin", "用户登录", "read", "", "Username、Pw", "User 与 AccessToken", "已实现"},
		{"GET", "/UserViews", "Jellyfin", "用户媒体库视图", "read", "", "", "Items、TotalRecordCount", "已实现"},
		{"GET", "/Users/{userId}/Views", "Jellyfin", "10.8 媒体库视图", "read", "userId", "", "Items、TotalRecordCount", "已实现"},
		{"GET", "/Library/MediaFolders", "Jellyfin", "无用户媒体库视图", "read", "", "", "Items、TotalRecordCount", "已实现"},
		{"GET", "/UserItems/Resume", "Jellyfin", "继续观看", "read", "ParentId、Limit、IncludeItemTypes", "", "Items、TotalRecordCount", "已实现"},
		{"GET", "/Users/{userId}/Items/Resume", "Jellyfin", "10.8 继续观看", "read", "userId、ParentId、Limit", "", "Items、TotalRecordCount", "已实现"},
		{"GET", "/Items", "Jellyfin", "条目列表与搜索", "read", "Recursive、IncludeItemTypes、StartIndex、Limit、SortBy、SortOrder、SearchTerm、ParentId、Genres、Tags、StudioIds、Years、MinCommunityRating、IsPlayed、IsFavorite、HasOverview、HasSubtitles、Ids、PersonIds、PersonTypes、Person", "", "Items、TotalRecordCount", "已实现"},
		{"GET", "/Items/Latest", "Jellyfin", "最近新增", "read", "UserId、ParentId、IncludeItemTypes、IsPlayed、Limit、GroupItems", "", "按 DateCreated 倒序；有用户时默认隐藏已看，剧集按 Series 分组", "已实现"},
		{"GET", "/Items/Filters", "Jellyfin", "筛选选项", "read", "ParentId、IncludeItemTypes", "", "Genres、Tags、Years", "已实现"},
		{"GET", "/Shows/{seriesId}/Seasons", "Jellyfin", "剧集季目录", "read", "seriesId、UserId、StartIndex、Limit", "", "Items、TotalRecordCount", "已实现"},
		{"GET", "/Shows/{seriesId}/Episodes", "Jellyfin", "分集目录", "read", "seriesId、SeasonId、Season、UserId、StartIndex、Limit", "", "Items、TotalRecordCount", "已实现"},
		{"GET", "/Items/{id}", "Jellyfin", "条目详情", "read", "id、UserId", "", "Jellyfin Item DTO", "已实现"},
		{"GET", "/Users/{userId}/Items/{id}", "Jellyfin", "10.8 用户条目详情", "read", "userId、id", "", "Jellyfin Item DTO 与 UserData", "已实现"},
		{"GET", "/Items/{id}/Similar", "Jellyfin", "相似条目", "read", "id、Limit", "", "Items、TotalRecordCount", "已实现"},
		{"GET", "/Items/{id}/Ancestors", "Jellyfin", "祖先媒体库", "read", "id", "", "CollectionFolder 数组", "已实现"},
		{"GET", "/Items/{id}/Images/{type}", "Jellyfin", "条目图片", "read", "id、type、tag、maxWidth", "", "图片二进制", "已实现"},
		{"GET", "/Items/{id}/Images/{type}/{index}", "Jellyfin", "带序号条目图片", "read", "id、type、index", "", "图片二进制", "已实现"},
		{"POST", "/Items/{id}/Images/{type}/{index}", "Jellyfin", "上传条目图片", "write", "id、type、index", "Base64 JPEG 文本", "204", "已实现"},
		{"POST", "/Items/{id}", "Jellyfin", "写回元数据", "write", "id", "完整 Jellyfin Item DTO", "204，写后立即可读", "已实现"},
		{"DELETE", "/Items/{id}", "Jellyfin", "删除条目与媒体文件", "write", "id", "", "204", "已实现"},
		{"GET", "/Persons", "Jellyfin", "人物目录", "read", "SearchTerm、PersonTypes、IsFavorite、EnableUserData", "", "Items、TotalRecordCount", "已实现"},
		{"GET", "/Persons/{name}", "Jellyfin", "人物详情", "read", "name", "", "Person DTO", "已实现"},
		{"GET", "/Persons/{name}/Images/{type}", "Jellyfin", "人物图片", "read", "name、type、maxWidth、maxHeight", "", "图片二进制，支持降采样", "已实现"},
		{"GET", "/Studios", "Jellyfin", "工作室目录", "read", "StartIndex、Limit、ParentId", "", "Items、TotalRecordCount", "已实现"},
		{"GET", "/UserItems/{itemId}/UserData", "Jellyfin", "用户数据", "read", "itemId、UserId", "", "IsFavorite、PlaybackPositionTicks、Played、PlayCount", "已实现"},
		{"POST", "/UserItems/{itemId}/UserData", "Jellyfin", "保存播放进度", "write", "itemId、UserId", "PlaybackPositionTicks、Played、LastPlayedDate、PlayCount", "完整 UserData", "已实现"},
		{"POST", "/UserFavoriteItems/{id}", "Jellyfin", "收藏", "write", "id、UserId", "", "完整 UserData", "已实现"},
		{"DELETE", "/UserFavoriteItems/{id}", "Jellyfin", "取消收藏", "write", "id、UserId", "", "完整 UserData", "已实现"},
		{"POST", "/Users/{userId}/FavoriteItems/{id}", "Jellyfin", "10.8 收藏", "write", "userId、id", "", "完整 UserData", "已实现"},
		{"DELETE", "/Users/{userId}/FavoriteItems/{id}", "Jellyfin", "10.8 取消收藏", "write", "userId、id", "", "完整 UserData", "已实现"},
		{"POST", "/UserPlayedItems/{id}", "Jellyfin", "标记已看", "write", "id、UserId", "", "Played=true、位置清零", "已实现"},
		{"DELETE", "/UserPlayedItems/{id}", "Jellyfin", "取消已看", "write", "id、UserId", "", "Played=false、位置清零", "已实现"},
		{"POST", "/Users/{userId}/PlayedItems/{id}", "Jellyfin", "10.8 标记已看", "write", "userId、id", "", "完整 UserData", "已实现"},
		{"DELETE", "/Users/{userId}/PlayedItems/{id}", "Jellyfin", "10.8 取消已看", "write", "userId、id", "", "完整 UserData", "已实现"},
		{"POST", "/Items/{id}/PlaybackInfo", "Jellyfin", "播放协商", "write", "id", "UserId、DeviceProfile、MediaSourceId、EnableDirectPlay、EnableDirectStream、EnableTranscoding、MaxStreamingBitrate", "MediaSources（含 TranscodingUrl 与 MediaStreams）、PlaySessionId", "已实现"},
		{"GET", "/Videos/{id}/stream", "Jellyfin", "直放视频流", "read 或 api_key", "id、MediaSourceId、Static、Range", "", "200/206 视频字节", "已实现"},
		{"GET", "/Videos/{id}/master.m3u8", "Jellyfin", "HLS 主播放列表", "read 或 api_key", "id、MediaSourceId、PlaySessionId、VideoCodec、AudioCodec、MaxWidth、MaxHeight、SegmentLength、AllowVideoStreamCopy", "", "HLS Master M3U8", "已实现"},
		{"GET", "/Videos/{id}/hls/{sessionId}/{file}", "Jellyfin", "HLS 播放列表与切片", "read 或 api_key", "id、sessionId、file", "", "main.m3u8 或 TS 切片", "已实现"},
		{"GET", "/Videos/{id}/{sourceId}/Subtitles/{index}/Stream.vtt", "Jellyfin", "WebVTT 字幕流", "read 或 api_key", "id、sourceId、index", "", "text/vtt 字幕", "已实现"},
		{"GET", "/Videos/{id}/{sourceId}/Subtitles/{index}/Stream.sup", "Jellyfin", "PGS 位图字幕流", "read 或 api_key", "id、sourceId、index", "", "SUP 位图字幕二进制", "已实现"},
		{"GET", "/Videos/{id}/{sourceId}/Subtitles/{index}/subtitles.m3u8", "Jellyfin", "HLS 字幕播放列表", "read 或 api_key", "id、sourceId、index", "", "HLS 字幕 M3U8", "已实现"},
		{"POST", "/Sessions/Playing", "Jellyfin", "开始播放", "write 或用户 Token", "", "ItemId、PlaySessionId、PlaylistItemId", "204", "已实现"},
		{"POST", "/Sessions/Playing/Progress", "Jellyfin", "播放进度", "write 或用户 Token", "", "ItemId、PositionTicks、PlaySessionId", "204", "已实现"},
		{"POST", "/Sessions/Playing/Stopped", "Jellyfin", "停止播放", "write 或用户 Token", "", "ItemId、PositionTicks、PlaySessionId", "204", "已实现"},
		{"POST", "/Sessions/Playing/Ping", "Jellyfin", "播放保活", "write 或用户 Token", "PlaySessionId", "", "204", "已实现"},
		{"GET", "/Sessions", "Jellyfin", "活动会话", "read", "deviceId、UserId", "", "用户、设备、PlaylistItemId、NowPlayingItem", "已实现"},
		{"DELETE", "/Videos/ActiveEncodings", "Jellyfin", "停止转码", "write", "DeviceId、PlaySessionId", "", "204", "已实现"},
		{"GET", "/ScheduledTasks", "Jellyfin", "计划任务列表", "read", "isEnabled", "", "RefreshLibrary 任务", "已实现"},
		{"GET", "/ScheduledTasks/{id}", "Jellyfin", "计划任务状态", "read", "id", "", "State、Progress、LastExecutionResult", "已实现"},
		{"POST", "/ScheduledTasks/Running/{id}", "Jellyfin", "运行媒体库扫描", "write", "id", "", "204", "已实现"},
	}
	nativeDetails, compatDetails := nativeAPIDetails(), jellyfinAPIDetails()
	routes := make([]apiRouteDoc, 0, len(native)+len(compat))
	for _, summary := range append(native, compat...) {
		key := summary.Method + " " + summary.Path
		detail := nativeDetails[key]
		if summary.Group == "Jellyfin" {
			detail = compatDetails[key]
			detail = withJellyfinCredentials(summary, detail)
		} else if strings.HasPrefix(summary.Path, "/api/v1/") {
			detail = withNativeCredentials(summary, detail)
		}
		detail.RequestHeaders = append(detail.RequestHeaders, apiDocHeader{
			Name: "X-Request-ID", Description: "可传入自己的请求标识，响应会回显。省略时由服务生成。", Example: "client-request-1",
		})
		if detail.Parameters == nil {
			detail.Parameters = []apiDocParameter{}
		}
		doc := apiRouteDoc{apiRouteSummary: summary, apiDocDetail: detail}
		if dep, ok := deprecatedNativeRoutes[key]; ok {
			doc.Deprecated = true
			doc.Successor = dep.Successor
			doc.DeprecationNote = dep.Note
		}
		routes = append(routes, doc)
	}
	return routes
}

func withNativeCredentials(route apiRouteSummary, detail apiDocDetail) apiDocDetail {
	bearerOnly := strings.HasSuffix(route.Auth, " Bearer")
	header := apiDocHeader{Name: "Authorization", Required: bearerOnly, Example: "Bearer <vfast-token>"}
	switch route.Auth {
	case "admin Bearer":
		header.Description = "使用 vfast 管理员令牌。"
	case "write Bearer":
		header.Description = "使用 vfast 读写或管理员令牌。"
	case "write":
		header.Description = "使用 vfast 读写或管理员令牌。管理员可改用 api_key。"
	default:
		header.Description = "使用 vfast 只读、读写或管理员令牌，也可改用 api_key。"
	}
	detail.RequestHeaders = append([]apiDocHeader{header}, detail.RequestHeaders...)
	if !bearerOnly {
		description := "Authorization 的备选认证方式。"
		if route.Auth == "write" {
			description = "使用管理员令牌作为 Authorization 的备选方式，读写令牌须通过 Authorization 发送。"
		}
		detail.Parameters = append(detail.Parameters, apiDocParameter{"api_key", "query", "string", false, description})
	}
	detail.Responses = append(detail.Responses, nativeDocError(CodeUnauthorized, "未提供有效凭据。令牌无效时业务码为 1101。"))
	if route.Auth != "read" {
		detail.Responses = append(detail.Responses, nativeDocError(CodeForbidden, "凭据权限不足。"))
	}
	return detail
}

func withJellyfinCredentials(route apiRouteSummary, detail apiDocDetail) apiDocDetail {
	credentials := "提供满足接口权限的令牌。三种认证方式任选其一，优先检查 X-Emby-Token。"
	if route.Auth == "write 或用户 Token" {
		credentials = "使用读写令牌、管理员令牌或 /Users/AuthenticateByName 返回的用户令牌。三种认证方式任选其一，优先检查 X-Emby-Token。"
	}
	detail.RequestHeaders = append([]apiDocHeader{
		{Name: "X-Emby-Token", Description: credentials, Example: "<access-token>"},
		{Name: "Authorization", Description: "X-Emby-Token 的备选认证方式。", Example: "Bearer <access-token>"},
	}, detail.RequestHeaders...)
	if detail.RequestContentType != "" {
		detail.RequestHeaders = append(detail.RequestHeaders, apiDocHeader{
			Name: "Content-Type", Description: "按该类型编码请求体。", Example: detail.RequestContentType,
		})
	}
	detail.Parameters = append(detail.Parameters, apiDocParameter{"api_key", "query", "string", false, "两种认证请求头均未提供时使用的令牌。"})
	detail.Responses = append(detail.Responses, apiDocResponse{
		Status: 401, ContentType: "application/json", Description: "未提供令牌或令牌无效；部分接口也会在用户不存在时返回 401。",
		Example: `{"Message":"missing access token","StatusCode":401}`,
	})
	if route.Auth != "read" {
		detail.Responses = append(detail.Responses, apiDocResponse{
			Status: 403, ContentType: "application/json", Description: "令牌权限不足。",
			Example: `{"Message":"access denied","StatusCode":403}`,
		})
	}
	return detail
}

func (s *Server) handleAPIDocs(w http.ResponseWriter, r *http.Request) {
	respondOK(w, map[string]any{
		"generated_at":       time.Now().UTC().Format(time.RFC3339),
		"jellyfin_version":   jellyfinVersion,
		"native_prefix":      "/api/v1",
		"compatibility_root": "/",
		"routes":             apiDocumentation(),
	})
}

func (s *Server) handleOpenAPI(w http.ResponseWriter, r *http.Request) {
	paths := make(map[string]map[string]any)
	for _, route := range apiDocumentation() {
		if strings.HasPrefix(route.Path, "/admin") || route.Path == "/health" {
			continue
		}
		item := paths[route.Path]
		if item == nil {
			item = make(map[string]any)
			paths[route.Path] = item
		}
		op := map[string]any{
			"summary":     route.Summary,
			"tags":        []string{route.Group},
			"description": route.Response,
		}
		if route.Deprecated {
			op["deprecated"] = true
			op["x-vfast-successor"] = route.Successor
			if route.DeprecationNote != "" {
				op["x-vfast-deprecation-note"] = route.DeprecationNote
			}
		}
		item[strings.ToLower(route.Method)] = op
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"openapi": "3.1.0",
		"info": map[string]any{
			"title": "vfast API", "version": Version,
			"description": "vfast 原生接口与 AV Scrape 使用的 Jellyfin 兼容接口。",
		},
		"servers":                  []map[string]string{{"url": "/"}},
		"paths":                    paths,
		"x-vfast-jellyfin-version": jellyfinVersion,
	})
}
