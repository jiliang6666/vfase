package api

import (
	"encoding/json"
	"net/http"
)

// 错误码与 docs/API.md 保持一致。code 是稳定契约，message 不参与逻辑判断。
const (
	// CodeOK 表示请求成功。
	CodeOK = 0
	// 1000 段：请求参数与请求体错误。
	CodeMissingParam       = 1000
	CodeInvalidParam       = 1001
	CodeOutOfRange         = 1002
	CodeInvalidBody        = 1003
	CodeUnsupportedMedia   = 1004
	CodeBodyTooLarge       = 1005
	CodeInvalidCursor      = 1006
	CodePaginationConflict = 1007
	CodeMethodNotAllowed   = 1008
	// 1100 段：认证与授权错误。
	CodeUnauthorized = 1100
	CodeInvalidToken = 1101
	CodeForbidden    = 1103
	// 1200 段：资源与状态错误。
	CodeNotFound = 1200
	CodeConflict = 1202
	CodeQuota    = 1205
	// 1300 段：扫描任务错误。
	CodeScanNotFound    = 1300
	CodeScanRunning     = 1301
	CodeScanFailed      = 1303
	CodePathUnavailable = 1304
	// 1600 段：播放与转码错误。
	CodeMediaNotFound         = 1600
	CodeMediaSourceMissing    = 1601
	CodeNoPlayableSource      = 1602
	CodeTranscoderUnavailable = 1603
	CodeTranscodeNotFound     = 1604
	CodeTranscodeQuota        = 1605
	CodeTranscodeFailed       = 1606
	CodeDirectPlayUnsupported = 1608
	CodeSubtitleNotFound      = 1610
	CodeSubtitleFailed        = 1611
	CodePlaybackEnded         = 1613
	// 1700 段：媒体库错误。
	CodeLibraryNotFound = 1700
	// 1800 段：存储与备份错误。
	CodeBackupFailed        = 1806
	CodeBackupTargetInvalid = 1807
	CodeBackupVerifyFailed  = 1808
	CodeJellyfinSource      = 1810
	// 1900 段：内部与未实现错误。
	CodeNotImplemented = 1904
	CodeInternal       = 1900
)

// codeMessages 是错误码的稳定中文描述；message 只供人阅读，不参与逻辑判断。
var codeMessages = map[int]string{
	CodeOK:                    "ok",
	CodeMissingParam:          "缺少必填参数",
	CodeInvalidParam:          "参数格式非法",
	CodeOutOfRange:            "参数超出允许范围",
	CodeInvalidBody:           "请求体不是合法 JSON",
	CodeUnsupportedMedia:      "不支持的 Content-Type",
	CodeBodyTooLarge:          "请求体过大",
	CodeInvalidCursor:         "游标无效",
	CodePaginationConflict:    "分页参数冲突",
	CodeMethodNotAllowed:      "方法不被允许",
	CodeUnauthorized:          "未提供认证凭据",
	CodeInvalidToken:          "凭据无效",
	CodeForbidden:             "权限不足",
	CodeNotFound:              "资源不存在",
	CodeConflict:              "当前状态不允许该操作",
	CodeQuota:                 "超出配额",
	CodeScanNotFound:          "扫描任务不存在",
	CodeScanRunning:           "扫描已在进行中",
	CodeScanFailed:            "扫描失败",
	CodePathUnavailable:       "目录路径不可访问",
	CodeMediaNotFound:         "媒体不存在",
	CodeMediaSourceMissing:    "媒体源不存在",
	CodeNoPlayableSource:      "没有可播放的媒体源",
	CodeTranscoderUnavailable: "转码器不可用",
	CodeTranscodeNotFound:     "转码会话不存在",
	CodeTranscodeQuota:        "转码并发已达上限",
	CodeTranscodeFailed:       "转码失败",
	CodeDirectPlayUnsupported: "客户端能力不足且不允许转码",
	CodeSubtitleNotFound:      "字幕轨不存在",
	CodeSubtitleFailed:        "字幕转换失败",
	CodePlaybackEnded:         "播放会话已结束",
	CodeLibraryNotFound:       "媒体库不存在",
	CodeBackupFailed:          "备份失败",
	CodeBackupTargetInvalid:   "备份目标不可写",
	CodeBackupVerifyFailed:    "校验失败",
	CodeJellyfinSource:        "读取 Jellyfin 历史失败",
	CodeNotImplemented:        "功能尚未实现",
	CodeInternal:              "内部错误",
}

// codeStatus 把业务错误码映射到对应的 HTTP 状态码。
var codeStatus = map[int]int{
	CodeOK:                    http.StatusOK,
	CodeMissingParam:          http.StatusBadRequest,
	CodeInvalidParam:          http.StatusBadRequest,
	CodeOutOfRange:            http.StatusBadRequest,
	CodeInvalidBody:           http.StatusBadRequest,
	CodeUnsupportedMedia:      http.StatusUnsupportedMediaType,
	CodeBodyTooLarge:          http.StatusRequestEntityTooLarge,
	CodeInvalidCursor:         http.StatusBadRequest,
	CodePaginationConflict:    http.StatusBadRequest,
	CodeMethodNotAllowed:      http.StatusMethodNotAllowed,
	CodeUnauthorized:          http.StatusUnauthorized,
	CodeInvalidToken:          http.StatusUnauthorized,
	CodeForbidden:             http.StatusForbidden,
	CodeNotFound:              http.StatusNotFound,
	CodeConflict:              http.StatusConflict,
	CodeQuota:                 http.StatusTooManyRequests,
	CodeScanNotFound:          http.StatusNotFound,
	CodeScanRunning:           http.StatusConflict,
	CodeScanFailed:            http.StatusInternalServerError,
	CodePathUnavailable:       http.StatusBadRequest,
	CodeMediaNotFound:         http.StatusNotFound,
	CodeMediaSourceMissing:    http.StatusNotFound,
	CodeNoPlayableSource:      http.StatusConflict,
	CodeTranscoderUnavailable: http.StatusServiceUnavailable,
	CodeTranscodeNotFound:     http.StatusNotFound,
	CodeTranscodeQuota:        http.StatusTooManyRequests,
	CodeTranscodeFailed:       http.StatusInternalServerError,
	CodeDirectPlayUnsupported: http.StatusNotAcceptable,
	CodeSubtitleNotFound:      http.StatusNotFound,
	CodeSubtitleFailed:        http.StatusInternalServerError,
	CodePlaybackEnded:         http.StatusNotFound,
	CodeLibraryNotFound:       http.StatusNotFound,
	CodeBackupFailed:          http.StatusInternalServerError,
	CodeBackupTargetInvalid:   http.StatusInternalServerError,
	CodeBackupVerifyFailed:    http.StatusInternalServerError,
	CodeJellyfinSource:        http.StatusBadGateway,
	CodeNotImplemented:        http.StatusNotImplemented,
	CodeInternal:              http.StatusInternalServerError,
}

// envelope 是所有接口的统一响应。
type envelope struct {
	Code    int         `json:"code"`
	Data    interface{} `json:"data"`
	Message string      `json:"message"`
}

type listData struct {
	// Items 是当前页数据。
	Items interface{} `json:"items"`
	// NextCursor 为空表示没有下一页。
	NextCursor string `json:"next_cursor,omitempty"`
	// Total 为非零时输出；条目查询仅在 with_total=true 时计算，人物查询始终计算。
	Total int `json:"total,omitempty"`
}

// writeJSON 写入统一响应信封并设置 JSON Content-Type。
func writeJSON(w http.ResponseWriter, status int, payload envelope) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

// respondOK 返回 code=0 的成功响应。
func respondOK(w http.ResponseWriter, data interface{}) {
	writeJSON(w, http.StatusOK, envelope{Code: CodeOK, Data: data, Message: "ok"})
}

// respondCode 按错误码查找 HTTP 状态与文案，并允许携带结构化细节。
func respondCode(w http.ResponseWriter, code int, detail interface{}) {
	status, ok := codeStatus[code]
	if !ok {
		status = http.StatusInternalServerError
	}
	message, ok := codeMessages[code]
	if !ok {
		message = "请求失败"
	}
	writeJSON(w, status, envelope{Code: code, Data: detail, Message: message})
}

// respondError 返回不带业务细节的错误响应。
func respondError(w http.ResponseWriter, code int) {
	respondCode(w, code, nil)
}

// markDeprecated 为已过时接口或旧参数附加 RFC 9745 Deprecation 与
// RFC 8288 successor-version Link 响应头，提醒客户端迁移到更高性能的替代接口。
func markDeprecated(w http.ResponseWriter, successor string) {
	w.Header().Set("Deprecation", "true")
	if successor != "" {
		w.Header().Add("Link", "<"+successor+">; rel=\"successor-version\"")
	}
}
