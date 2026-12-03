package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"time"
)

type apiRouteDoc struct {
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

func apiDocumentation() []apiRouteDoc {
	native := []apiRouteDoc{
		{"GET", "/health", "原生", "健康检查", "无", "", "", "status、条目数、分析数、最近扫描时间", "已实现"},
		{"GET", "/admin", "原生", "管理页面", "页面内令牌", "", "", "HTML", "已实现"},
		{"GET", "/api/v1/status", "原生", "服务与索引状态", "read", "", "", "版本、运行时长、类型分布、索引版本", "已实现"},
		{"GET", "/api/v1/settings", "原生", "读取运行设置", "write Bearer", "", "", "{code,data,message} 设置视图", "已实现"},
		{"PUT", "/api/v1/settings", "原生", "保存运行设置", "write Bearer", "", "JSON 设置", "{code,data,message}", "已实现"},
		{"GET", "/api/v1/events", "原生", "SSE 事件流", "read", "", "", "text/event-stream", "已实现"},
		{"GET", "/api/v1/tokens", "原生", "列出访问令牌", "admin Bearer", "", "", "令牌元数据列表", "已实现"},
		{"POST", "/api/v1/tokens", "原生", "签发访问令牌", "admin Bearer", "", "name、role", "一次性明文令牌", "已实现"},
		{"DELETE", "/api/v1/tokens/{id}", "原生", "吊销访问令牌", "admin Bearer", "id", "", "{code,data,message}", "已实现"},
		{"GET", "/api/v1/libraries", "原生", "媒体库列表", "read", "", "", "库 ID、名称、根目录、条目数", "已实现"},
		{"GET", "/api/v1/libraries/{id}/stats", "原生", "单库统计", "read", "id", "", "总数与 Movie/Series/Episode 分布", "已实现"},
		{"GET", "/api/v1/library-settings", "原生", "读取媒体库设置", "write Bearer", "", "", "媒体库配置", "已实现"},
		{"PUT", "/api/v1/library-settings/{id}", "原生", "保存媒体库设置", "write Bearer", "id", "name、enabled、roots", "{code,data,message}", "已实现"},
		{"DELETE", "/api/v1/library-settings/{id}", "原生", "删除媒体库及派生数据", "write Bearer", "id", "", "不删除媒体文件", "已实现"},
		{"POST", "/api/v1/scan", "原生", "启动扫描", "write", "", "library 或 library_id", "扫描任务", "已实现"},
		{"GET", "/api/v1/scan/{taskId}", "原生", "扫描任务状态", "read", "taskId", "", "阶段、进度、统计与错误", "已实现"},
		{"GET", "/api/v1/items", "原生", "条目查询", "read", "library、type、year、genre、tag、studio、person、q、sort、order、limit、cursor", "", "条目列表与游标", "已实现"},
		{"GET", "/api/v1/items/{id}", "原生", "条目详情", "read", "id", "", "条目、缺失字段与完整度", "已实现"},
		{"GET", "/api/v1/items/{id}/related", "原生", "条目关联", "read", "id、limit", "", "条目、演职、相似条目与人物", "已实现"},
		{"GET", "/api/v1/items/{id}/similar", "原生", "相似条目", "read", "id、limit", "", "分数与原因", "已实现"},
		{"GET", "/api/v1/items/{id}/images/{type}", "原生", "条目图片", "read", "id、type、index", "", "图片二进制，ETag/Range", "已实现"},
		{"GET", "/api/v1/analysis/status", "原生", "特征分析状态", "read", "", "", "队列、特征与最近分析", "已实现"},
		{"POST", "/api/v1/analysis/backfill", "原生", "补跑特征分析", "write Bearer", "", "可选限制", "入队数量", "已实现"},
		{"GET", "/api/v1/people", "原生", "人物列表", "read", "q、library、limit、cursor", "", "人物分页", "已实现"},
		{"GET", "/api/v1/people/{id}", "原生", "人物详情", "read", "id", "", "人物资料", "已实现"},
		{"GET", "/api/v1/people/{id}/items", "原生", "人物作品", "read", "id、limit", "", "人物与作品", "已实现"},
		{"GET", "/api/v1/people/{id}/related", "原生", "人物关系", "read", "id、limit", "", "合作演员与相似人物", "已实现"},
		{"GET", "/api/v1/people/{id}/images/{type}", "原生", "人物图片", "read", "id、type", "", "图片二进制", "已实现"},
		{"GET", "/api/v1/genres", "原生", "类型标签聚合", "read", "", "", "取值与计数", "已实现"},
		{"GET", "/api/v1/tags", "原生", "用户标签聚合", "read", "", "", "取值与计数", "已实现"},
		{"GET", "/api/v1/studios", "原生", "工作室聚合", "read", "", "", "取值与计数", "已实现"},
		{"GET", "/api/v1/years", "原生", "年份聚合", "read", "", "", "年份与计数", "已实现"},
		{"GET", "/api/v1/changes", "原生", "增量变更", "read", "since", "", "变更条目", "已实现"},
		{"GET", "/api/v1/incomplete", "原生", "待补刮清单", "read", "limit", "", "缺字段条目", "已实现"},
		{"GET", "/api/v1/openapi.json", "原生", "OpenAPI 文档", "read", "", "", "OpenAPI 3 JSON", "已实现"},
		{"GET", "/api/v1/api-docs", "原生", "管理页接口文档", "read", "", "", "接口清单", "已实现"},
	}
	compat := []apiRouteDoc{
		{"GET", "/System/Info", "Jellyfin", "服务器信息", "read", "", "", "ServerName、Version=10.11.0", "已实现"},
		{"GET", "/System/Configuration", "Jellyfin", "旧版续播阈值", "read", "", "", "MinResumePct、MaxResumePct、MinResumeDurationSeconds", "已实现"},
		{"GET", "/Users", "Jellyfin", "用户列表", "read", "", "", "Id、Name 数组", "已实现"},
		{"GET", "/Users/Me", "Jellyfin", "当前用户", "用户 Token", "", "", "Id、Name", "已实现"},
		{"POST", "/Users/AuthenticateByName", "Jellyfin", "用户登录", "read", "", "Username、Pw", "User 与 AccessToken", "已实现"},
		{"GET", "/UserViews", "Jellyfin", "用户媒体库视图", "read", "", "", "Items、TotalRecordCount", "已实现"},
		{"GET", "/Users/{userId}/Views", "Jellyfin", "10.8 媒体库视图", "read", "userId", "", "Items、TotalRecordCount", "已实现"},
		{"GET", "/Library/MediaFolders", "Jellyfin", "无用户媒体库视图", "read", "", "", "Items、TotalRecordCount", "已实现"},
		{"GET", "/UserItems/Resume", "Jellyfin", "继续观看", "read", "ParentId、Limit、IncludeItemTypes", "", "Items、TotalRecordCount", "已实现"},
		{"GET", "/Users/{userId}/Items/Resume", "Jellyfin", "10.8 继续观看", "read", "userId、ParentId、Limit", "", "Items、TotalRecordCount", "已实现"},
		{"GET", "/Items", "Jellyfin", "条目列表与搜索", "read", "Recursive、IncludeItemTypes、StartIndex、Limit、SortBy、SortOrder、SearchTerm、ParentId、Genres、Tags、StudioIds、Years、MinCommunityRating、IsPlayed、IsFavorite、HasOverview、HasSubtitles、Ids、PersonIds、PersonTypes、Person", "", "Items、TotalRecordCount", "已实现"},
		{"GET", "/Items/Filters", "Jellyfin", "筛选选项", "read", "ParentId、IncludeItemTypes", "", "Genres、Tags、Years", "已实现"},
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
		{"GET", "/Persons/{name}/Images/{type}", "Jellyfin", "人物图片", "read", "name、type", "", "图片二进制", "已实现"},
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
		{"POST", "/Items/{id}/PlaybackInfo", "Jellyfin", "播放协商", "write", "id", "UserId、DeviceProfile、MediaSourceId", "MediaSources、PlaySessionId", "已实现"},
		{"GET", "/Videos/{id}/stream", "Jellyfin", "直放视频流", "read 或 api_key", "id、MediaSourceId、Static、Range", "", "200/206 视频字节", "已实现"},
		{"POST", "/Sessions/Playing", "Jellyfin", "开始播放", "write 或用户 Token", "", "ItemId、PlaySessionId、PlaylistItemId", "204", "已实现"},
		{"POST", "/Sessions/Playing/Progress", "Jellyfin", "播放进度", "write 或用户 Token", "", "ItemId、PositionTicks、PlaySessionId", "204", "已实现"},
		{"POST", "/Sessions/Playing/Stopped", "Jellyfin", "停止播放", "write 或用户 Token", "", "ItemId、PositionTicks、PlaySessionId", "204", "已实现"},
		{"POST", "/Sessions/Playing/Ping", "Jellyfin", "播放保活", "write 或用户 Token", "PlaySessionId", "", "204", "已实现"},
		{"GET", "/Sessions", "Jellyfin", "活动会话", "read", "deviceId、UserId", "", "用户、设备、PlaylistItemId、NowPlayingItem", "已实现"},
		{"DELETE", "/Videos/ActiveEncodings", "Jellyfin", "停止转码", "write", "DeviceId、PlaySessionId", "", "204", "已实现（直放模式无转码进程）"},
		{"GET", "/ScheduledTasks", "Jellyfin", "计划任务列表", "read", "isEnabled", "", "RefreshLibrary 任务", "已实现"},
		{"GET", "/ScheduledTasks/{id}", "Jellyfin", "计划任务状态", "read", "id", "", "State、Progress、LastExecutionResult", "已实现"},
		{"POST", "/ScheduledTasks/Running/{id}", "Jellyfin", "运行媒体库扫描", "write", "id", "", "204", "已实现"},
	}
	return append(native, compat...)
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
		item[strings.ToLower(route.Method)] = map[string]any{
			"summary":     route.Summary,
			"tags":        []string{route.Group},
			"description": route.Response,
		}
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
