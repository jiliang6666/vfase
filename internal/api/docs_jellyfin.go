package api

import "fmt"

func jellyfinAPIDetails() map[string]apiDocDetail {
	const jsonType = "application/json"

	path := func(name, kind, description string) apiDocParameter {
		return apiDocParameter{Name: name, In: "path", Type: kind, Required: true, Description: description}
	}
	query := func(name, kind, description string) apiDocParameter {
		return apiDocParameter{Name: name, In: "query", Type: kind, Description: description}
	}
	body := func(name, kind string, required bool, description string) apiDocParameter {
		return apiDocParameter{Name: name, In: "body", Type: kind, Required: required, Description: description}
	}
	response := func(status int, contentType, description, example string) apiDocResponse {
		return apiDocResponse{Status: status, ContentType: contentType, Description: description, Example: example}
	}
	success := func(description, example string) apiDocResponse {
		return response(200, jsonType, description, example)
	}
	noContent := func(description string) apiDocResponse {
		return response(204, "", description+"。响应无正文。", "")
	}
	failure := func(status int, description, message string) apiDocResponse {
		return response(status, jsonType, description, fmt.Sprintf(`{"Message":%q,"StatusCode":%d}`, message, status))
	}
	detail := func(parameters []apiDocParameter, responses ...apiDocResponse) apiDocDetail {
		return apiDocDetail{Parameters: parameters, Responses: responses}
	}
	payload := func(contentType, example string, parameters []apiDocParameter, responses ...apiDocResponse) apiDocDetail {
		return apiDocDetail{
			RequestContentType: contentType,
			RequestExample:     example,
			Parameters:         parameters,
			Responses:          responses,
		}
	}

	itemID := path("id", "string", "影片、剧集或单集 ID。")
	itemOrPersonID := path("id", "string", "媒体条目或人物 ID。")
	userPath := path("userId", "string", "用户 ID。")
	userQuery := query("UserId", "string", "目标用户 ID。省略时使用令牌绑定的用户，再回退到默认用户。")
	parentID := query("ParentId", "string", "通过媒体库视图获取的兼容库 ID。")
	itemTypes := query("IncludeItemTypes", "string (CSV)", "逗号分隔的条目类型，例如 Movie,Episode。")
	startIndex := query("StartIndex", "integer", "分页偏移，从 0 开始，默认 0。")
	limitAll := query("Limit", "integer", "分页条数，默认返回全部匹配项。传入非正数时使用 112。")
	personName := path("name", "string", "人物姓名或 ID。姓名需要进行 URL 编码。")
	imageType := path("type", "string", "图片类型，例如 Primary 或 Backdrop。人物图片返回其主图。")
	imageIndex := path("index", "integer", "从 0 开始的图片序号。")
	taskID := path("id", "string", "从 GET /ScheduledTasks 返回的 RefreshLibrary 任务 ID。")
	unknownItem := failure(404, "条目不存在。", "item not found")
	indexUnavailable := failure(503, "媒体索引不可用。", "index unavailable")
	userStoreUnavailable := failure(503, "用户数据库不可用。", "user store unavailable")
	userDataFailure := failure(500, "读取或保存用户数据失败。", "failed to read user data")

	const itemExample = `{"Id":"movie-id","Name":"示例影片","Type":"Movie","ProductionYear":2025,"CanDelete":true}`
	const personExample = `{"Id":"person-id","Name":"示例演员","Type":"Person","CanDelete":false}`
	const libraryExample = `{"Id":"library-id","Name":"电影","Type":"CollectionFolder","CollectionType":"movies","CanDelete":false}`
	const userExample = `{"Id":"user-id","Name":"示例用户","HasPassword":false}`
	const userDataExample = `{"IsFavorite":true,"PlaybackPositionTicks":120000000,"Played":false,"PlayCount":3,"LastPlayedDate":"2026-01-02T03:04:05Z"}`
	const taskExample = `{"Id":"6f3d780f15134be2a63be6f39d9f4160","Key":"RefreshLibrary","Name":"扫描媒体库","State":"Idle","LastExecutionResult":{"StartTimeUtc":"2026-01-02T03:04:05Z","Status":"Completed","EndTimeUtc":"2026-01-02T03:04:15Z"}}`
	itemResult := success("条目或人物对象。媒体条目可包含元数据、图片标签、媒体源和 UserData。", itemExample)
	itemPage := func(description, example string) apiDocResponse {
		return success(description+"。Items 为本页列表，TotalRecordCount 为计数。", `{"Items":[`+example+`],"TotalRecordCount":1}`)
	}
	viewsResult := itemPage("启用的媒体库视图。使用库 Id 作为条目筛选的 ParentId", libraryExample)
	itemsResult := itemPage("媒体或人物列表。媒体条目可包含简介、年份、图片标签、媒体源和 UserData", itemExample)
	userDataResult := success("用户数据，包括收藏、播放进度、是否已看、播放次数及最近观看时间。", userDataExample)
	resumeLimit := query("Limit", "integer", "最多返回的续播条目，默认 12。")
	imageHeaders := []apiDocHeader{
		{Name: "If-None-Match", Example: `"image-etag"`, Description: "传入上一次返回的 ETag 进行缓存校验。"},
		{Name: "If-Modified-Since", Example: "Fri, 02 Jan 2026 03:04:05 GMT", Description: "按文件最近修改时间校验缓存。"},
		{Name: "Range", Example: "bytes=0-1023", Description: "只读取指定字节范围。"},
	}
	imageResponses := []apiDocResponse{
		response(200, "image/*", "完整图片字节，格式取决于文件。携带 ETag，缓存有效期一天。", ""),
		response(206, "image/*", "部分图片字节。单范围响应包含 Content-Range。", ""),
		response(304, "", "缓存校验命中，响应无正文。", ""),
		response(404, jsonType, "图片、条目或人物不存在。由原生图片处理器返回时使用 code/data/message 信封。", `{"code":1200,"data":null,"message":"资源不存在"}`),
		response(416, "text/plain", "请求的字节范围无法满足。", ""),
	}
	image := func(parameters ...apiDocParameter) apiDocDetail {
		return apiDocDetail{Parameters: parameters, RequestHeaders: imageHeaders, Responses: imageResponses}
	}
	itemImage := image(itemOrPersonID, imageType, query("index", "integer", "指定图片序号，省略时取首张同类型图片。"))
	indexedImage := image(itemOrPersonID, imageType, imageIndex)
	invalidImageIndex := response(400, jsonType, "图片序号格式错误或小于 0。错误使用原生 code/data/message 信封。", `{"code":1001,"data":null,"message":"参数格式非法"}`)
	itemImage.Responses = append(append([]apiDocResponse(nil), itemImage.Responses...), invalidImageIndex)
	indexedImage.Responses = append(append([]apiDocResponse(nil), indexedImage.Responses...), invalidImageIndex)

	position := body("PositionTicks", "integer", false, "播放位置，1 秒等于 10000000 ticks，省略时为 0。")
	playSession := body("PlaySessionId", "string", true, "PlaybackInfo 返回的播放会话 ID。")
	playMethod := body("PlayMethod", "string", false, "播放方式，例如 DirectPlay。")
	paused := body("IsPaused", "boolean", false, "暂停状态，默认 false。")
	badPlayback := failure(400, "播放报告 JSON 无效或缺少必需字段。", "invalid playback report")
	noSession := failure(404, "找不到目标会话。", "playback session not found")
	sessionStart := payload(jsonType, `{"ItemId":"movie-id","PlaySessionId":"session-id","PlaylistItemId":"playlist-item-id","PositionTicks":0,"PlayMethod":"DirectPlay"}`,
		[]apiDocParameter{userQuery, query("DeviceId", "string", "设备标识。未从 Authorization 元数据读取到设备 ID 时使用此值。"),
			body("ItemId", "string", true, "要播放的条目 ID。"), playSession,
			body("PlaylistItemId", "string", false, "播放列表项 ID，用于播放次数去重。"), position, playMethod, paused},
		noContent("记录开始播放"), badPlayback, unknownItem, userStoreUnavailable)
	sessionStart.RequestHeaders = []apiDocHeader{
		{Name: "Authorization", Example: `Client="AV Scrape", DeviceId="device-id"`, Description: "可选客户端及设备元数据。使用此形式时另传 X-Emby-Token 或 api_key 完成认证。"},
	}

	docs := map[string]apiDocDetail{
		"GET /System/Info": detail(nil, success("兼容服务器标识、名称、版本、系统状态、库数和条目数。",
			`{"ServerName":"vfast","Version":"`+jellyfinVersion+`","Id":"2b4d13a8b8174ba2af8cd38d4adc5f6c","OperatingSystem":"Linux","SystemUpdateLevel":"Release","HasPendingRestart":false,"SupportsLibraryMonitor":true,"LibraryCount":1,"ItemCount":42}`)),
		"GET /System/Configuration": detail(nil, success("兼容客户端采用的续播百分比和最短时长阈值。",
			`{"MinResumePct":5,"MaxResumePct":90,"MinResumeDurationSeconds":300}`)),
		"GET /Users": detail(nil, success("用户对象数组。读写和管理员密钥可列出本地及导入用户。用户令牌仅返回当前用户。",
			`[`+userExample+`]`), userStoreUnavailable),
		"GET /Users/Me": detail([]apiDocParameter{userQuery}, success("当前解析到的用户档案。", userExample)),
		"POST /Users/New": payload(jsonType, `{"Name":"Example","Password":"<password>"}`,
			[]apiDocParameter{body("Name", "string", true, "新账号名称。"), body("Password", "string", true, "新账号密码。")},
			success("已创建的本地用户。", userExample), failure(400, "用户资料无效。", "invalid user"),
			failure(409, "用户名重复。", "user already exists")),
		"GET /Shows/{seriesId}/Seasons": detail(
			[]apiDocParameter{path("seriesId", "string", "剧集 ID。"), userQuery, startIndex, limitAll},
			itemPage("剧集的季列表", `{"Type":"Season","IndexNumber":1}`), failure(404, "剧集不存在。", "series not found")),
		"GET /Shows/{seriesId}/Episodes": detail(
			[]apiDocParameter{path("seriesId", "string", "剧集 ID。"), userQuery, startIndex, limitAll,
				query("SeasonId", "string", "可选季 ID。"), query("Season", "integer", "可选季号。")},
			itemPage("剧集的分集列表", `{"Type":"Episode","IndexNumber":1,"ParentIndexNumber":1}`),
			failure(404, "剧集或季不存在。", "series not found")),
		"POST /Users/AuthenticateByName": payload(jsonType, `{"Username":"vfast","Pw":""}`,
			[]apiDocParameter{body("Username", "string", true, "本地用户名称，默认为 vfast。"), body("Pw", "string", true, "本地用户密码。当前默认账号使用空密码。")},
			success("用户档案、用户访问令牌和服务器 ID。", `{"User":`+userExample+`,"AccessToken":"<USER_TOKEN>","ServerId":"2b4d13a8b8174ba2af8cd38d4adc5f6c"}`),
			failure(400, "登录 JSON 无效。", "invalid authentication body"), failure(401, "令牌或用户凭据无效。", "invalid credentials"),
			failure(413, "已知请求体长度超过 1 MiB。", "request body too large"), userStoreUnavailable),
		"GET /UserViews":                   detail(nil, viewsResult),
		"GET /Users/{userId}/Views":        detail([]apiDocParameter{path("userId", "string", "旧版客户端路径中的用户 ID。当前返回所有启用库。")}, viewsResult),
		"GET /Library/MediaFolders":        detail(nil, viewsResult),
		"GET /UserItems/Resume":            detail([]apiDocParameter{userQuery, parentID, itemTypes, resumeLimit}, itemPage("有未完成进度的条目，按最近进度更新排序", itemExample), indexUnavailable),
		"GET /Users/{userId}/Items/Resume": detail([]apiDocParameter{userPath, parentID, itemTypes, resumeLimit}, itemPage("有未完成进度的条目，按最近进度更新排序", itemExample), indexUnavailable),
		"GET /Items": detail([]apiDocParameter{
			userQuery, parentID, itemTypes, startIndex,
			query("Limit", "integer", "分页条数，默认 112。"),
			query("SearchTerm", "string", "搜索标题、元数据或人物名称。"),
			query("SortBy", "string", "首个排序字段有效。支持 SortName、DateCreated、DatePlayed、PremiereDate、ProductionYear、Runtime、Random。Random 按条目 ID 稳定排列并从首项返回。"),
			query("SortOrder", "string", "Ascending 或 Descending，默认升序。"),
			query("Genres", "string (CSV)", "按类型筛选。"),
			query("Tags", "string (CSV)", "按标签筛选。"),
			query("StudioIds", "string (CSV)", "按兼容工作室 ID 筛选。"),
			query("Years", "integer (CSV)", "按发行年份筛选。"),
			query("MinCommunityRating", "number", "社区评分下限。"),
			query("Ids", "string (CSV)", "指定条目或人物 ID。"),
			query("PersonIds", "string (CSV)", "按关联人物 ID 筛选媒体条目。"),
			query("PersonTypes", "string (CSV)", "与人物条件一起筛选角色类型，例如 Actor。"),
			query("Person", "string", "按人物姓名筛选。"),
			query("IsPlayed", "boolean", "已看状态。需显式 UserId 或绑定用户的令牌。"),
			query("IsFavorite", "boolean", "收藏状态。需显式 UserId 或绑定用户的令牌。"),
			query("HasOverview", "boolean", "是否有非空简介。"),
			query("HasSubtitles", "boolean", "是否有本地字幕。"),
			query("EnableTotalRecordCount", "boolean", "与 SortBy=Random 同时使用时，false 令 TotalRecordCount 为 0。"),
			query("Recursive", "boolean", "兼容客户端参数。vfast 在索引中查询，不受该值影响。"),
		}, itemsResult, failure(400, "用户筛选需要用户 ID。", "UserId is required for user filters"), indexUnavailable),
		"GET /Items/Latest": detail([]apiDocParameter{
			userQuery, parentID, itemTypes,
			query("Limit", "integer", "最多返回的条目数，默认 20。"),
			query("IsPlayed", "boolean", "已看状态；省略且有用户时默认只返回未看条目。"),
			query("GroupItems", "boolean", "是否把单集归入剧集，默认 true。"),
		}, success("最近新增条目数组。按 DateCreated、SortName、ProductionYear 倒序；剧集分组时 ChildCount 为组内单集数。",
			`[{"Id":"movie-id","Name":"示例影片","Type":"Movie","DateCreated":"2025-01-02T03:04:05Z","CanDelete":true,"ChildCount":2}]`),
			failure(404, "用户不存在。", "user not found"), indexUnavailable),
		"GET /Items/Filters": detail([]apiDocParameter{parentID, itemTypes}, success("筛选选项。Genres 与 Tags 为字符串数组，Years 为整数数组。",
			`{"Genres":["剧情"],"Tags":["示例标签"],"Years":[2025]}`), indexUnavailable),
		"GET /Items/{id}":                       detail([]apiDocParameter{itemOrPersonID, userQuery}, itemResult, unknownItem, indexUnavailable),
		"GET /Users/{userId}/Items/{id}":        detail([]apiDocParameter{userPath, itemOrPersonID}, itemResult, unknownItem, indexUnavailable),
		"GET /Items/{id}/Similar":               detail([]apiDocParameter{itemID, userQuery, query("Limit", "integer", "最多返回的相似条目，默认 24。")}, itemPage("相似条目列表。没有可用匹配时列表为空", itemExample), indexUnavailable),
		"GET /Items/{id}/Ancestors":             detail([]apiDocParameter{itemID}, success("所属媒体库视图对象数组。库不存在时返回空数组。", `[`+libraryExample+`]`), unknownItem, indexUnavailable),
		"GET /Items/{id}/Images/{type}":         itemImage,
		"GET /Items/{id}/Images/{type}/{index}": indexedImage,
		"POST /Items/{id}/Images/{type}/{index}": payload("image/jpeg", "",
			[]apiDocParameter{itemID, path("type", "string", "Primary、Backdrop、Thumb、Banner、Landscape、Logo、ClearArt 或 DiscArt。"), imageIndex,
				body("原始请求体", "Base64 string", true, "标准 Base64 编码后的图片字节，直接发送文本，不带 data: 前缀，编码后请求体上限 20 MiB。可用 image/jpeg 标记 JPEG，也可传可解码的其他受支持图片。")},
			noContent("图片已保存并写入索引"), failure(400, "图片类型、序号或数据无效。", "image body must be base64"),
			failure(403, "图片目标路径在媒体库范围之外。", "image path is outside the library"), unknownItem, indexUnavailable),
		"POST /Items/{id}": payload(jsonType, `{"Name":"示例影片","ProductionYear":2025,"ProviderIds":{"Imdb":"tt1234567"},"Genres":["剧情"]}`,
			[]apiDocParameter{itemOrPersonID,
				body("Name", "string", false, "标题或人物姓名。"),
				body("Overview", "string", false, "简介。更新人物时，省略此字段会清空简介。"),
				body("OriginalTitle", "string", false, "原始标题，适用于媒体条目。"),
				body("SortName", "string", false, "排序标题，适用于媒体条目。"),
				body("OfficialRating", "string", false, "分级，适用于媒体条目。"),
				body("PremiereDate", "string", false, "首映日期，适用于媒体条目。"),
				body("ProductionYear", "integer", false, "发行年份，适用于媒体条目。"),
				body("RunTimeTicks", "integer", false, "片长，1 秒等于 10000000 ticks。"),
				body("CommunityRating", "number", false, "社区评分，适用于媒体条目。"),
				body("ProviderIds", "object", false, "外部来源到 ID 的字符串映射，按键合并。"),
				body("Tags", "string[]", false, "完整标签列表。"),
				body("Genres", "string[]", false, "完整类型列表。"),
				body("Studios", "object[]", false, "工作室列表，每项包含 Name。"),
				body("People", "object[]", false, "演职人员列表，每项包含 Name，可带 Id、Type、Role。")},
			noContent("条目元数据或人物资料已更新"), failure(400, "JSON 无效或字段类型错误。", "invalid item body"),
			unknownItem, failure(500, "写入数据或刷新索引失败。", "failed to save metadata"), indexUnavailable),
		"DELETE /Items/{id}": detail([]apiDocParameter{itemID}, noContent("已移除条目及其媒体源文件"), unknownItem,
			failure(403, "至少一个媒体路径在媒体库范围之外。", "media path is outside the library"),
			failure(500, "移除文件、条目或刷新索引失败。", "failed to delete media file"), indexUnavailable),
		"GET /Persons": detail([]apiDocParameter{
			userQuery, startIndex, limitAll, query("SearchTerm", "string", "匹配姓名或原名。"),
			query("IsFavorite", "boolean", "true 时只列出目标用户收藏的人物。"),
		}, itemPage("人物列表，类型为 Person，可带 UserData 和图片标签", personExample), indexUnavailable),
		"GET /Persons/{name}": detail([]apiDocParameter{personName, userQuery}, success("人物档案，类型为 Person，可带简介、图片标签和 UserData。", personExample),
			failure(404, "人物不存在。", "person not found"), indexUnavailable),
		"GET /Persons/{name}/Images/{type}": image(personName, imageType,
			query("maxWidth", "integer", "目标最大宽度 1–8192；省略或 0 返回原图。"),
			query("maxHeight", "integer", "目标最大高度 1–8192；省略或 0 返回原图。")),
		"GET /Studios": detail([]apiDocParameter{parentID, startIndex, limitAll},
			itemPage("工作室列表，每项包含 Id 和 Name", `{"Id":"studio-id","Name":"示例工作室"}`), indexUnavailable),
		"GET /UserItems/{itemId}/UserData": detail([]apiDocParameter{path("itemId", "string", "媒体条目或人物 ID。"), userQuery}, userDataResult,
			unknownItem, userDataFailure, userStoreUnavailable),
		"POST /UserItems/{itemId}/UserData": payload(jsonType, `{"PlaybackPositionTicks":120000000,"Played":false,"PlayCount":3}`,
			[]apiDocParameter{path("itemId", "string", "媒体条目或人物 ID。"), userQuery,
				body("PlaybackPositionTicks", "integer", false, "播放位置，单位为 ticks，负数按 0 保存。"),
				body("Played", "boolean", false, "已看状态。设为 true 会清除续播位置。"),
				body("IsFavorite", "boolean", false, "收藏状态。"),
				body("LastPlayedDate", "string", false, "最近观看时间，建议传 RFC 3339。空值保留现有时间。"),
				body("PlayCount", "integer", false, "累计播放次数，至少为 0。")},
			userDataResult, failure(400, "请求 JSON 无效或播放次数小于 0。", "PlayCount must not be negative"),
			unknownItem, userDataFailure, userStoreUnavailable),
		"POST /Items/{id}/PlaybackInfo": payload(jsonType, `{"MediaSourceId":"source-id","AudioStreamIndex":1,"SubtitleStreamIndex":-1,"EnableDirectPlay":true,"EnableDirectStream":true,"EnableTranscoding":true}`,
			[]apiDocParameter{itemID, userQuery,
				body("MediaSourceId", "string", false, "指定媒体源，省略时返回可用媒体源。"),
				body("AudioStreamIndex", "integer", false, "默认音轨序号，缺省为 -1。"),
				body("SubtitleStreamIndex", "integer", false, "默认字幕轨序号，缺省为 -1。"),
				body("EnableDirectPlay", "boolean", false, "是否允许直放。"),
				body("EnableDirectStream", "boolean", false, "是否允许 Remux（视频直拷贝转封装）。"),
				body("EnableTranscoding", "boolean", false, "是否允许视频转码。"),
				body("MaxStreamingBitrate", "integer", false, "最大流码率上限。"),
				body("DeviceProfile", "object", false, "客户端播放能力声明，包含 DirectPlayProfiles、TranscodingProfiles 和 CodecProfiles。"),
				body("AllowVideoStreamCopy", "boolean", false, "转码时是否允许复制视频流，默认 true。"),
				body("AllowAudioStreamCopy", "boolean", false, "转码时是否允许复制音频流，默认 true。")},
			success("MediaSources 包含可用媒体源、MediaStreams（音视频/外挂字幕轨）、DirectPlay/Transcoding 标志及 TranscodingUrl，PlaySessionId 用于播放上报与转码管理。",
				`{"MediaSources":[{"Id":"source-id","Container":"mkv","SupportsDirectPlay":true,"SupportsDirectStream":true,"SupportsTranscoding":true,"TranscodingUrl":"/Videos/<id>/master.m3u8?MediaSourceId=source-id&PlaySessionId=session-id","TranscodingSubProtocol":"hls","MediaStreams":[],"DefaultAudioStreamIndex":1,"DefaultSubtitleStreamIndex":-1}],"PlaySessionId":"session-id","UserId":"user-id"}`),
			failure(400, "播放协商 JSON 无效。", "invalid playback info body"), unknownItem, indexUnavailable),
		"GET /Videos/{id}/stream": {
			Parameters: []apiDocParameter{itemID, query("MediaSourceId", "string", "从 PlaybackInfo 取得的媒体源 ID，默认播放条目的主文件。"),
				query("Static", "boolean", "兼容客户端参数。该端点始终返回源文件。")},
			RequestHeaders: []apiDocHeader{
				{Name: "Range", Example: "bytes=0-1023", Description: "读取指定范围，供跳转和边下边播使用。"},
				{Name: "If-Modified-Since", Example: "Fri, 02 Jan 2026 03:04:05 GMT", Description: "按源文件最近修改时间校验缓存。"},
			},
			Responses: []apiDocResponse{
				response(200, "video/*", "完整源文件字节。实际 Content-Type 由文件类型决定。支持 HEAD 读取响应头。", ""),
				response(206, "video/*", "部分源文件字节。单范围响应包含 Content-Range。", ""),
				response(304, "", "缓存校验命中，响应无正文。", ""),
				failure(404, "媒体条目、源或文件不存在。", "media file not found"),
				response(416, "text/plain", "请求的字节范围无法满足。", ""), indexUnavailable,
			},
		},
		"GET /Videos/{id}/master.m3u8": detail([]apiDocParameter{
			itemID,
			query("MediaSourceId", "string", "媒体源 ID。"),
			query("PlaySessionId", "string", "播放会话 ID。"),
			query("VideoCodec", "string", "目标视频编码（如 h264, hevc）。"),
			query("AudioCodec", "string", "目标音频编码（默认 aac）。"),
			query("MaxWidth", "integer", "最大视频宽度。"),
			query("MaxHeight", "integer", "最大视频高度。"),
			query("MaxStreamingBitrate", "integer", "最大流码率，单位 bits/s；也可使用 VideoBitrate。"),
			query("SegmentLength", "integer", "HLS 分片时长（秒）。"),
			query("AudioStreamIndex", "integer", "音频流序号。"),
			query("SubtitleStreamIndex", "integer", "字幕流序号。"),
			query("AllowVideoStreamCopy", "boolean", "设为 false 时禁用视频 Copy，强制重编码。"),
			query("AllowAudioStreamCopy", "boolean", "设为 false 时禁用音频 Copy。"),
		}, response(200, "application/vnd.apple.mpegurl", "HLS Master Playlist（含指向 /Videos/{id}/hls/{sessionId}/main.m3u8 的变体流与外挂字幕引用）。", "#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=4000000\n/Videos/<id>/hls/<sessionId>/main.m3u8"),
			unknownItem, failure(406, "源编码不支持转码。", "unsupported source codec for transcoding"),
			failure(429, "转码并发配额已满。", "transcode concurrency limit reached"),
			failure(503, "转码服务不可用或索引不可用。", "transcoder unavailable")),
		"GET /Videos/{id}/hls/{sessionId}/{file}": detail([]apiDocParameter{
			itemID,
			path("sessionId", "string", "转码会话 ID。"),
			path("file", "string", "main.m3u8 或 seg_XXXXX.ts。"),
		}, response(200, "application/vnd.apple.mpegurl 或 video/mp2t", "M3U8 列表或 video/mp2t 切片。", ""),
			failure(400, "文件名非法。", "invalid hls segment"),
			failure(404, "会话不存在或已过期。", "transcode session not found"),
			failure(503, "转码服务不可用。", "transcoder unavailable")),
		"GET /Videos/{id}/{sourceId}/Subtitles/{index}/Stream.vtt": detail([]apiDocParameter{
			itemID,
			path("sourceId", "string", "媒体源 ID。"),
			path("index", "integer", "文本字幕轨道序号。"),
		}, response(200, "text/vtt; charset=utf-8", "WebVTT 字幕文件（支持 .srt/.ass/.ssa/.vtt）。", "WEBVTT\n\n00:00:01.000 --> 00:00:03.000\nHello"),
			failure(400, "字幕序号无效。", "invalid subtitle index"),
			failure(404, "字幕轨不存在或条目缺失。", "subtitle stream not found"),
			failure(500, "字幕提取或转换失败。", "failed to extract or convert subtitle")),
		"GET /Videos/{id}/{sourceId}/Subtitles/{index}/Stream.sup": detail([]apiDocParameter{
			itemID,
			path("sourceId", "string", "媒体源 ID。"),
			path("index", "integer", "内嵌 PGS 字幕轨道序号。"),
		}, response(200, "application/octet-stream", "SUP 位图字幕文件。", ""),
			failure(400, "字幕序号无效。", "invalid subtitle index"),
			failure(404, "PGS 字幕轨不存在。", "subtitle stream not found"),
			failure(503, "FFmpeg 不可用。", "transcoder unavailable")),
		"GET /Videos/{id}/{sourceId}/Subtitles/{index}/subtitles.m3u8": detail([]apiDocParameter{
			itemID,
			path("sourceId", "string", "媒体源 ID。"),
			path("index", "integer", "外挂字幕轨道序号。"),
		}, response(200, "application/vnd.apple.mpegurl", "引用 Stream.vtt 的 HLS 字幕播放列表。", "#EXTM3U\n#EXT-X-TARGETDURATION:60\nStream.vtt\n#EXT-X-ENDLIST"),
			failure(400, "字幕序号无效。", "invalid subtitle index"),
			failure(404, "字幕轨不存在或条目缺失。", "subtitle stream not found")),
		"POST /Sessions/Playing": sessionStart,
		"POST /Sessions/Playing/Progress": payload(jsonType, `{"PlaySessionId":"session-id","PositionTicks":120000000,"IsPaused":false}`,
			[]apiDocParameter{playSession, position, paused, playMethod}, noContent("播放状态和进度已更新"), badPlayback, noSession, userStoreUnavailable),
		"POST /Sessions/Playing/Stopped": payload(jsonType, `{"PlaySessionId":"session-id","PositionTicks":120000000}`,
			[]apiDocParameter{playSession, position}, noContent("会话存在时结束并保存最终播放位置，不存在的会话也返回成功"), badPlayback, userStoreUnavailable),
		"POST /Sessions/Playing/Ping": detail([]apiDocParameter{{Name: "PlaySessionId", In: "query", Type: "string", Required: true, Description: "当前活动播放会话的 ID。"}},
			noContent("会话已续期"), failure(400, "PlaySessionId 缺失。", "PlaySessionId is required"), noSession, userStoreUnavailable),
		"GET /Sessions": detail([]apiDocParameter{userQuery, query("deviceId", "string", "按设备 ID 筛选。")},
			success("活动会话对象数组，含会话 ID、用户、设备、播放状态和可选的当前条目。",
				`[{"Id":"session-id","UserId":"user-id","DeviceId":"device-id","IsPaused":false,"PlayState":{"PositionTicks":120000000,"IsPaused":false,"PlayMethod":"DirectPlay"},"NowPlayingItem":`+itemExample+`}]`),
			userStoreUnavailable),
		"DELETE /Videos/ActiveEncodings": detail([]apiDocParameter{
			query("PlaySessionId", "string", "可选播放会话 ID；省略时不停止转码。"),
		}, noContent("已处理停止转码请求")),
		"GET /ScheduledTasks": detail(nil, success("任务数组，包含 RefreshLibrary。State 为 Idle 或 Running，运行中包含 CurrentProgressPercentage，已有执行时附 LastExecutionResult。", `[`+taskExample+`]`)),
		"GET /ScheduledTasks/{id}": detail([]apiDocParameter{taskID}, success("任务状态、可选运行进度和最近结果。结果可包含 StartTimeUtc、EndTimeUtc、Status、ErrorMessage。", taskExample),
			failure(404, "定时任务 ID 不存在。", "scheduled task not found")),
		"POST /ScheduledTasks/Running/{id}": detail([]apiDocParameter{taskID}, noContent("已启动扫描或已有扫描正在执行"),
			failure(404, "定时任务 ID 不存在。", "scheduled task not found"), failure(409, "任务当前无法启动。", codeMessages[CodeConflict])),
	}

	for _, variant := range []struct {
		method, modern, legacy, description, example string
	}{
		{"POST", "UserFavoriteItems", "FavoriteItems", "条目已收藏。", `{"IsFavorite":true,"PlaybackPositionTicks":0,"Played":false,"PlayCount":0}`},
		{"DELETE", "UserFavoriteItems", "FavoriteItems", "条目的收藏已取消。", `{"IsFavorite":false,"PlaybackPositionTicks":0,"Played":false,"PlayCount":0}`},
		{"POST", "UserPlayedItems", "PlayedItems", "条目已标记为已看，续播位置已清除。", `{"IsFavorite":false,"PlaybackPositionTicks":0,"Played":true,"PlayCount":0}`},
		{"DELETE", "UserPlayedItems", "PlayedItems", "条目已标记为未看，续播位置已清除。", `{"IsFavorite":false,"PlaybackPositionTicks":0,"Played":false,"PlayCount":0}`},
	} {
		result := success(variant.description+"响应为完整 UserData。", variant.example)
		docs[variant.method+" /"+variant.modern+"/{id}"] = detail([]apiDocParameter{itemOrPersonID, userQuery}, result, unknownItem, userDataFailure, userStoreUnavailable)
		docs[variant.method+" /Users/{userId}/"+variant.legacy+"/{id}"] = detail([]apiDocParameter{userPath, itemOrPersonID}, result, unknownItem, userDataFailure, userStoreUnavailable)
	}
	for _, name := range []string{"POST /Sessions/Playing", "POST /Sessions/Playing/Progress", "POST /Sessions/Playing/Stopped"} {
		item := docs[name]
		item.RequestHeaders = append(item.RequestHeaders, apiDocHeader{
			Name: "Content-Type", Description: "建议使用 JSON 媒体类型。", Example: jsonType,
		})
		docs[name] = item
	}
	for _, name := range []string{
		"POST /Users/AuthenticateByName", "POST /Items/{id}", "POST /Items/{id}/PlaybackInfo",
		"POST /UserItems/{itemId}/UserData", "POST /Items/{id}/Images/{type}/{index}",
	} {
		item := docs[name]
		item.RequestHeaders = append(item.RequestHeaders, apiDocHeader{
			Name: "Content-Type", Description: "建议使用接口声明的媒体类型。",
			Example: item.RequestContentType,
		})
		docs[name] = item
	}
	return docs
}
