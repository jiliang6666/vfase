package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"vfast/internal/model"
	"vfast/internal/mp4fix"
	"vfast/internal/transcode"
)

var mediaMIMETypes = map[string]string{
	".mp4":  "video/mp4",
	".m4v":  "video/mp4",
	".mov":  "video/quicktime",
	".mkv":  "video/x-matroska",
	".webm": "video/webm",
	".ts":   "video/mp2t",
	".m2ts": "video/mp2t",
	".avi":  "video/x-msvideo",
	".flv":  "video/x-flv",
	".wmv":  "video/x-ms-wmv",
}

func mediaContentType(path string) string {
	ext := strings.ToLower(filepath.Ext(path))
	if value, ok := mediaMIMETypes[ext]; ok {
		return value
	}
	if value := mime.TypeByExtension(ext); value != "" {
		return value
	}
	return "application/octet-stream"
}

func (s *Server) resolveItemMediaSource(itemID, sourceID string) (model.Item, model.MediaSource, int) {
	ix := s.currentIndex()
	if ix == nil {
		return model.Item{}, model.MediaSource{}, CodeInternal
	}
	item, ok := ix.Item(itemID)
	if !ok {
		return model.Item{}, model.MediaSource{}, CodeMediaNotFound
	}
	if item.IsTVContainer() {
		return item, model.MediaSource{}, CodeNoPlayableSource
	}
	sources := item.Sources
	if len(sources) == 0 && item.Path != "" {
		sources = []model.MediaSource{{
			ID:        item.ID,
			ItemID:    item.ID,
			Name:      filepath.Base(item.Path),
			Container: item.Container,
			Size:      item.SizeBytes,
			Path:      item.Path,
		}}
	}
	if len(sources) == 0 {
		return item, model.MediaSource{}, CodeNoPlayableSource
	}
	if sourceID == "" {
		return item, sources[0], CodeOK
	}
	for _, src := range sources {
		if src.ID == sourceID {
			return item, src, CodeOK
		}
	}
	if sourceID == item.ID && item.Path != "" {
		return item, sources[0], CodeOK
	}
	return item, model.MediaSource{}, CodeMediaSourceMissing
}

// hev1PatchCache 缓存 MP4 文件里 hev1 fourcc 的位置，
// faststartCache 缓存 moov 在尾部的 MP4 重排头部前缀（零落盘、限额 128MB）。
var (
	hev1PatchCache = mp4fix.NewCache()
	faststartCache = mp4fix.NewFaststartCache()
)

// mediaETagVersion 是改写表示形式的版本号。
// 改写规则变化时必须递增，否则客户端会复用旧表示形式的缓存。
const mediaETagVersion = "mp4fix-2"

func serveMediaFile(w http.ResponseWriter, r *http.Request, path string) bool {
	if path == "" {
		return false
	}
	file, err := os.Open(path)
	if err != nil {
		return false
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.IsDir() {
		return false
	}
	content, patched := mediaContent(file, path, info)
	w.Header().Set("Content-Type", mediaContentType(path))
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Cache-Control", "private, max-age=0, must-revalidate")
	if patched {
		// 改写后的内容不再是文件原始字节，文件的 mtime 无法代表这份表示形式。
		// 继续用 mtime 做条件请求，客户端会拿到 304 并复用改写前缓存的 moov，
		// 里面仍然是 hev1，改写等于没生效。改用 ETag 校验，并忽略按 mtime 的条件请求。
		w.Header().Set("ETag", mediaETag(info))
		r.Header.Del("If-Modified-Since")
	}
	http.ServeContent(w, r, filepath.Base(path), info.ModTime(), content)
	return true
}

// mediaETag 返回改写后表示形式的 ETag。
func mediaETag(info os.FileInfo) string {
	return fmt.Sprintf("\"%s-%d-%d\"", mediaETagVersion, info.Size(), info.ModTime().Unix())
}

// mediaContent 返回媒体读取器，以及该响应是否经过改写。
//
// 优先检查 moov 位于文件尾部的 MP4 并进行内存虚拟 faststart 重排（顺带把 hev1 改写为 hvc1）；
// 若 moov 已在文件头，再退回 hev1 原地等长改写。原始文件保持只读不动。
func mediaContent(file *os.File, path string, info os.FileInfo) (io.ReadSeeker, bool) {
	if !mp4fix.IsPatchablePath(path) {
		return file, false
	}
	if plan, err := faststartCache.Locate(file, path, info.Size(), info.ModTime()); err == nil && plan != nil {
		return mp4fix.NewFaststartReader(file, plan), true
	}
	offsets, err := hev1PatchCache.Locate(file, path, info.Size(), info.ModTime())
	if err != nil || len(offsets) == 0 {
		return file, false
	}
	return mp4fix.NewPatchReader(file, offsets), true
}

func appendAPIKeyQuery(rawURL, apiKey string) string {
	if strings.TrimSpace(apiKey) == "" {
		return rawURL
	}
	sep := "?"
	if strings.Contains(rawURL, "?") {
		sep = "&"
	}
	return rawURL + sep + "api_key=" + url.QueryEscape(apiKey)
}

func appendAPIKeyToMapURI(line, apiKey string) string {
	const marker = `URI="`
	start := strings.Index(line, marker)
	if start < 0 {
		return line
	}
	start += len(marker)
	end := strings.Index(line[start:], `"`)
	if end < 0 {
		return line
	}
	uri := line[start : start+end]
	return line[:start] + appendAPIKeyQuery(uri, apiKey) + line[start+end:]
}

func parseStreamRequestFromQuery(r *http.Request, defaultPlaySessionID string) (transcode.StreamRequest, error) {
	q := r.URL.Query()
	playSessionID := strings.TrimSpace(q.Get("PlaySessionId"))
	if playSessionID == "" {
		playSessionID = strings.TrimSpace(q.Get("play_session_id"))
	}
	if playSessionID == "" {
		playSessionID = defaultPlaySessionID
	}
	sourceID := strings.TrimSpace(firstNonEmpty(q.Get("MediaSourceId"), q.Get("media_source_id")))
	videoCodec := strings.TrimSpace(firstNonEmpty(q.Get("VideoCodec"), q.Get("video_codec")))
	audioCodec := strings.TrimSpace(firstNonEmpty(q.Get("AudioCodec"), q.Get("audio_codec")))
	maxW := queryIntAny(r, 0, "MaxWidth", "max_width")
	maxH := queryIntAny(r, 0, "MaxHeight", "max_height")
	maxBitrate := int64(queryIntAny(r, 0, "MaxStreamingBitrate", "VideoBitrate", "max_bitrate"))
	segLen := queryIntAny(r, 0, "SegmentLength", "segment_length")
	audioIdx, err := queryAudioStreamIndex(r)
	if err != nil {
		return transcode.StreamRequest{}, err
	}
	subIdx := queryIntAny(r, -1, "SubtitleStreamIndex", "subtitle_stream_index")
	allowVideoCopy := queryBoolAny(r, true, "AllowVideoStreamCopy", "allow_video_stream_copy")
	allowAudioCopy := queryBoolAny(r, true, "AllowAudioStreamCopy", "allow_audio_stream_copy")
	return transcode.StreamRequest{
		PlaySessionID:        playSessionID,
		MediaSourceID:        sourceID,
		VideoCodec:           videoCodec,
		AudioCodec:           audioCodec,
		MaxWidth:             maxW,
		MaxHeight:            maxH,
		MaxStreamingBitrate:  maxBitrate,
		SegmentLength:        segLen,
		AudioStreamIndex:     audioIdx,
		SubtitleStreamIndex:  subIdx,
		AllowVideoStreamCopy: allowVideoCopy,
		AllowAudioStreamCopy: allowAudioCopy,
	}, nil
}

func queryAudioStreamIndex(r *http.Request) (int, error) {
	q := r.URL.Query()
	raw := strings.TrimSpace(firstNonEmpty(q.Get("AudioStreamIndex"), q.Get("audio_stream_index")))
	if raw == "" {
		return -1, nil
	}
	index, err := strconv.Atoi(raw)
	if err != nil || index < -1 {
		return -1, transcode.ErrInvalidAudioStream
	}
	return index, nil
}

func queryIntAny(r *http.Request, fallback int, keys ...string) int {
	for _, key := range keys {
		if raw := strings.TrimSpace(r.URL.Query().Get(key)); raw != "" {
			if value, err := strconv.Atoi(raw); err == nil {
				return value
			}
		}
	}
	return fallback
}

func queryBoolAny(r *http.Request, fallback bool, keys ...string) bool {
	for _, key := range keys {
		if raw := strings.TrimSpace(r.URL.Query().Get(key)); raw != "" {
			switch strings.ToLower(raw) {
			case "true", "1", "yes":
				return true
			case "false", "0", "no":
				return false
			}
		}
	}
	return fallback
}

func mediaRuntimeTicks(item model.Item, source model.MediaSource) int64 {
	if source.RuntimeTicks > 0 {
		return source.RuntimeTicks
	}
	return item.RuntimeTicks
}

func findSubtitleStream(source model.MediaSource, index int) (model.MediaStream, bool) {
	for _, stream := range source.Streams {
		if strings.EqualFold(stream.Type, "Subtitle") && stream.Index == index {
			return stream, true
		}
	}
	return model.MediaStream{}, false
}

func (s *Server) serveMasterPlaylist(w http.ResponseWriter, r *http.Request, item model.Item, source model.MediaSource, native bool) error {
	req, err := parseStreamRequestFromQuery(r, randomID())
	if err != nil {
		return err
	}
	if s.transcoder == nil {
		return transcode.ErrUnavailable
	}
	sess, err := s.transcoder.EnsureSession(item.ID, source, mediaRuntimeTicks(item, source), req)
	if err != nil {
		return err
	}
	// Warm the HLS producer before the playlist metadata probe. Prime is
	// best-effort: SegmentFile and InitFile retain their normal error handling
	// if the process cannot be started.
	if err := sess.Prime(); err != nil && !errors.Is(err, transcode.ErrSessionNotFound) {
		s.log.Warn("prime HLS producer failed", "error", err, "play_session_id", sess.PlaySessionID)
	}
	apiKey := strings.TrimSpace(r.URL.Query().Get("api_key"))
	var mediaURL string
	if native {
		mediaURL = fmt.Sprintf("/api/v1/items/%s/hls/%s/main.m3u8", item.ID, url.PathEscape(sess.HLSID()))
	} else {
		mediaURL = fmt.Sprintf("/Videos/%s/hls/%s/main.m3u8", item.ID, url.PathEscape(sess.HLSID()))
	}
	mediaURL = appendAPIKeyQuery(mediaURL, apiKey)

	var subEntries []transcode.SubtitlePlaylistEntry
	defaultAssigned := false
	for _, stream := range source.Streams {
		if transcode.SubtitleFormat(stream) != "vtt" {
			continue
		}
		var subPlaylistURI string
		if native {
			subPlaylistURI = nativeSubtitleURL(item.ID, source.ID, stream.Index, ".m3u8")
		} else {
			subPlaylistURI = fmt.Sprintf("/Videos/%s/%s/Subtitles/%d/subtitles.m3u8", item.ID, url.PathEscape(source.ID), stream.Index)
		}
		isDefault := !defaultAssigned && (req.SubtitleStreamIndex == stream.Index || (req.SubtitleStreamIndex < 0 && stream.IsDefault))
		defaultAssigned = defaultAssigned || isDefault
		subEntries = append(subEntries, transcode.SubtitlePlaylistEntry{
			Name:        stream.DisplayTitle,
			Language:    stream.Language,
			Default:     isDefault,
			PlaylistURI: appendAPIKeyQuery(subPlaylistURI, apiKey),
		})
	}
	body := transcode.MasterPlaylist(mediaURL, subEntries, sess)
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(body))
	return nil
}

func (s *Server) serveHLSFile(w http.ResponseWriter, r *http.Request, itemID, sessionID, file string) error {
	if s.transcoder == nil {
		return transcode.ErrUnavailable
	}
	sess, ok := s.transcoder.GetHLSSession(sessionID)
	if !ok || sess.ItemID != itemID {
		return transcode.ErrSessionNotFound
	}
	if file == "main.m3u8" || file == "index.m3u8" {
		playlist, err := sess.MediaPlaylist(r.Context())
		if err != nil {
			return err
		}
		if apiKey := strings.TrimSpace(r.URL.Query().Get("api_key")); apiKey != "" {
			lines := strings.Split(playlist, "\n")
			for index, line := range lines {
				if strings.HasPrefix(line, "#EXT-X-MAP:") {
					lines[index] = appendAPIKeyToMapURI(line, apiKey)
				} else if (strings.HasSuffix(line, ".ts") || strings.HasSuffix(line, ".m4s")) &&
					!strings.HasPrefix(line, "#") {
					lines[index] = appendAPIKeyQuery(line, apiKey)
				}
			}
			playlist = strings.Join(lines, "\n")
		}
		w.Header().Set("Content-Type", "application/vnd.apple.mpegurl; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache, no-store")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(playlist))
		return nil
	}
	if file == "init.mp4" {
		initPath, err := sess.InitFile(r.Context())
		if err != nil {
			return err
		}
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Cache-Control", "private, max-age=3600")
		http.ServeFile(w, r, initPath)
		return nil
	}
	segPath, err := sess.SegmentFile(r.Context(), file)
	if err != nil {
		return err
	}
	contentType := "video/mp2t"
	if strings.HasSuffix(file, ".m4s") {
		contentType = "video/mp4"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "private, max-age=3600")
	http.ServeFile(w, r, segPath)
	return nil
}

func (s *Server) handleNativePlayback(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	var body struct {
		MediaSourceID        string   `json:"media_source_id"`
		DirectPlayContainers []string `json:"direct_play_containers"`
		VideoCodecs          []string `json:"video_codecs"`
		AudioCodecs          []string `json:"audio_codecs"`
		MaxWidth             int      `json:"max_width"`
		MaxHeight            int      `json:"max_height"`
		MaxBitrate           int64    `json:"max_bitrate"`
		EnableDirectPlay     *bool    `json:"enable_direct_play"`
		AllowTranscode       *bool    `json:"allow_transcode"`
		AllowVideoStreamCopy *bool    `json:"allow_video_stream_copy"`
		AllowAudioStreamCopy *bool    `json:"allow_audio_stream_copy"`
		AudioStreamIndex     *int     `json:"audio_stream_index"`
		SubtitleStreamIndex  *int     `json:"subtitle_stream_index"`
	}
	if r.ContentLength > 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
			respondError(w, CodeInvalidBody)
			return
		}
	}
	item, source, code := s.resolveItemMediaSource(r.PathValue("id"), body.MediaSourceID)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	allowTranscode := true
	if body.AllowTranscode != nil {
		allowTranscode = *body.AllowTranscode
	}
	allowVideoCopy := true
	if body.AllowVideoStreamCopy != nil {
		allowVideoCopy = *body.AllowVideoStreamCopy
	}
	allowAudioCopy := true
	if body.AllowAudioStreamCopy != nil {
		allowAudioCopy = *body.AllowAudioStreamCopy
	}
	audioIdx := -1
	if body.AudioStreamIndex != nil {
		audioIdx = *body.AudioStreamIndex
	}
	audioIdx, err := transcode.ResolveAudioStreamIndex(source.Streams, audioIdx)
	if err != nil {
		respondError(w, CodeInvalidParam)
		return
	}
	var caps transcode.Capabilities
	if s.transcoder != nil {
		caps = s.transcoder.Status().Capabilities
	}
	decision := transcode.Negotiate(source, transcode.NegotiateRequest{
		EnableDirectPlay:     body.EnableDirectPlay == nil || *body.EnableDirectPlay,
		EnableDirectStream:   true,
		EnableTranscoding:    allowTranscode,
		AllowVideoStreamCopy: allowVideoCopy,
		AllowAudioStreamCopy: allowAudioCopy,
		DirectPlayContainers: body.DirectPlayContainers,
		VideoCodecs:          body.VideoCodecs,
		AudioCodecs:          body.AudioCodecs,
		MaxWidth:             body.MaxWidth,
		MaxHeight:            body.MaxHeight,
		MaxStreamingBitrate:  body.MaxBitrate,
		AudioStreamIndex:     audioIdx,
	}, caps, s.currentSettings().Playback)

	playSessionID := randomID()
	directURL := fmt.Sprintf("/api/v1/items/%s/stream?media_source_id=%s", item.ID, url.QueryEscape(source.ID))
	hlsURL := fmt.Sprintf("/api/v1/items/%s/master.m3u8?media_source_id=%s&play_session_id=%s&video_codec=%s&audio_codec=%s&allow_video_stream_copy=%t&allow_audio_stream_copy=%t",
		item.ID, url.QueryEscape(source.ID), url.QueryEscape(playSessionID),
		url.QueryEscape(decision.VideoCodec), url.QueryEscape(decision.AudioCodec),
		decision.Mode == transcode.ModeRemux, decision.AudioCodec == "copy")
	if body.MaxWidth > 0 && body.MaxHeight > 0 {
		hlsURL += fmt.Sprintf("&max_width=%d&max_height=%d", body.MaxWidth, body.MaxHeight)
	}
	if body.MaxBitrate > 0 {
		hlsURL += fmt.Sprintf("&max_bitrate=%d", body.MaxBitrate)
	}
	if audioIdx >= 0 {
		hlsURL += fmt.Sprintf("&audio_stream_index=%d", audioIdx)
	}
	if body.SubtitleStreamIndex != nil && *body.SubtitleStreamIndex >= 0 {
		hlsURL += fmt.Sprintf("&subtitle_stream_index=%d", *body.SubtitleStreamIndex)
	}

	if !decision.SupportsDirectPlay && !allowTranscode {
		respondError(w, CodeDirectPlayUnsupported)
		return
	}
	if !decision.SupportsDirectPlay && !decision.SupportsTranscoding {
		if decision.Reason == "av1_not_allowed" {
			respondError(w, CodeDirectPlayUnsupported)
			return
		}
		respondError(w, CodeTranscoderUnavailable)
		return
	}

	activeURL := directURL
	if !decision.SupportsDirectPlay {
		activeURL = hlsURL
	}
	type subtitleOut struct {
		Index    int    `json:"index"`
		Language string `json:"language,omitempty"`
		Codec    string `json:"codec,omitempty"`
		Format   string `json:"format"`
		Title    string `json:"title,omitempty"`
		URL      string `json:"url"`
	}
	var subs []subtitleOut
	for _, stream := range source.Streams {
		if format := transcode.SubtitleFormat(stream); format != "" {
			suffix := ""
			if format == "sup" {
				suffix = ".sup"
			}
			subs = append(subs, subtitleOut{
				Index:    stream.Index,
				Language: stream.Language,
				Codec:    stream.Codec,
				Format:   format,
				Title:    stream.DisplayTitle,
				URL:      nativeSubtitleURL(item.ID, source.ID, stream.Index, suffix),
			})
		}
	}
	defer func() { s.playbackMetrics.record(decision.Mode, time.Since(started)) }()
	respondOK(w, map[string]any{
		"mode":               decision.Mode,
		"url":                activeURL,
		"direct_url":         directURL,
		"hls_url":            hlsURL,
		"play_session_id":    playSessionID,
		"container":          source.Container,
		"duration_ticks":     mediaRuntimeTicks(item, source),
		"bitrate":            source.Bitrate,
		"media_source":       source,
		"media_sources":      item.Sources,
		"streams":            source.Streams,
		"audio_stream_index": audioIdx,
		"subtitles":          subs,
	})
}

func (s *Server) handleNativeStream(w http.ResponseWriter, r *http.Request) {
	_, source, code := s.resolveItemMediaSource(r.PathValue("id"), r.URL.Query().Get("media_source_id"))
	if code != CodeOK {
		respondError(w, code)
		return
	}
	if !serveMediaFile(w, r, source.Path) {
		respondError(w, CodeMediaNotFound)
	}
}

func (s *Server) handleNativeMasterPlaylist(w http.ResponseWriter, r *http.Request) {
	sourceID := firstNonEmpty(r.URL.Query().Get("media_source_id"), r.URL.Query().Get("MediaSourceId"))
	item, source, code := s.resolveItemMediaSource(r.PathValue("id"), sourceID)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	if err := s.serveMasterPlaylist(w, r, item, source, true); err != nil {
		respondTranscodeError(w, err)
	}
}

func (s *Server) handleNativeHLSFile(w http.ResponseWriter, r *http.Request) {
	if err := s.serveHLSFile(w, r, r.PathValue("id"), r.PathValue("sessionId"), r.PathValue("file")); err != nil {
		respondTranscodeError(w, err)
	}
}

func (s *Server) handlePlaybackStatus(w http.ResponseWriter, r *http.Request) {
	var transcodeStatus transcode.Status
	if s.transcoder != nil {
		transcodeStatus = s.transcoder.Status()
	}
	var sessionCount int
	if s.users != nil {
		if sessions, err := s.users.Sessions(r.Context(), "", ""); err == nil {
			sessionCount = len(sessions)
		}
	}
	respondOK(w, map[string]any{
		"capabilities":    transcodeStatus.Capabilities,
		"active":          transcodeStatus.Active,
		"active_sessions": sessionCount,
	})
}

func (s *Server) handlePlaybackStopTranscode(w http.ResponseWriter, r *http.Request) {
	sessionID := r.PathValue("sessionId")
	if s.transcoder == nil {
		respondError(w, CodeTranscoderUnavailable)
		return
	}
	if _, ok := s.transcoder.GetSession(sessionID); !ok {
		respondError(w, CodeTranscodeNotFound)
		return
	}
	s.transcoder.Stop(sessionID)
	respondOK(w, map[string]any{"stopped": true, "play_session_id": sessionID})
}

func respondTranscodeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, transcode.ErrUnavailable):
		respondError(w, CodeTranscoderUnavailable)
	case errors.Is(err, transcode.ErrUnsupportedCodec):
		respondError(w, CodeDirectPlayUnsupported)
	case errors.Is(err, transcode.ErrQuotaExceeded):
		respondError(w, CodeTranscodeQuota)
	case errors.Is(err, transcode.ErrSessionNotFound):
		respondError(w, CodeTranscodeNotFound)
	case errors.Is(err, transcode.ErrInvalidSegment), errors.Is(err, transcode.ErrInvalidAudioStream):
		respondError(w, CodeInvalidParam)
	default:
		respondError(w, CodeTranscodeFailed)
	}
}
