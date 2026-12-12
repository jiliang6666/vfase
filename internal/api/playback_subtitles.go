package api

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/transcode"
)

func nativeSubtitleURL(itemID, sourceID string, index int, suffix string) string {
	return fmt.Sprintf("/api/v1/items/%s/subtitles/%d%s?media_source_id=%s",
		url.PathEscape(itemID), index, suffix, url.QueryEscape(sourceID))
}

type nativeSubtitleTrackView struct {
	Index        int    `json:"index"`
	Codec        string `json:"codec,omitempty"`
	Language     string `json:"language,omitempty"`
	DisplayTitle string `json:"display_title,omitempty"`
	IsExternal   bool   `json:"is_external"`
	IsDefault    bool   `json:"is_default"`
	Format       string `json:"format,omitempty"`
	Supported    bool   `json:"supported"`
	URL          string `json:"url,omitempty"`
	PlaylistURL  string `json:"playlist_url,omitempty"`
}

// handleNativeSubtitles 处理 GET /api/v1/items/{id}/subtitles。
//
// 权限：read。列出条目指定媒体源的全部外挂与内嵌字幕轨及提取地址。
func (s *Server) handleNativeSubtitles(w http.ResponseWriter, r *http.Request) {
	sourceID := firstNonEmpty(r.URL.Query().Get("media_source_id"), r.URL.Query().Get("MediaSourceId"))
	item, source, code := s.resolveItemMediaSource(r.PathValue("id"), sourceID)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	tracks := make([]nativeSubtitleTrackView, 0)
	for _, stream := range source.Streams {
		if !strings.EqualFold(stream.Type, "Subtitle") {
			continue
		}
		format := transcode.SubtitleFormat(stream)
		view := nativeSubtitleTrackView{
			Index:        stream.Index,
			Codec:        stream.Codec,
			Language:     stream.Language,
			DisplayTitle: stream.DisplayTitle,
			IsExternal:   stream.IsExternal,
			IsDefault:    stream.IsDefault,
			Format:       format,
			Supported:    format != "",
		}
		if format != "" {
			view.URL = nativeSubtitleURL(item.ID, source.ID, stream.Index, "."+format)
			if format == "vtt" {
				view.PlaylistURL = nativeSubtitleURL(item.ID, source.ID, stream.Index, ".m3u8")
			}
		}
		tracks = append(tracks, view)
	}
	respondOK(w, map[string]any{
		"item_id":         item.ID,
		"media_source_id": source.ID,
		"items":           tracks,
	})
}

func jellyfinSubtitleURL(itemID, sourceID string, index int, filename string) string {
	return fmt.Sprintf("/Videos/%s/%s/Subtitles/%d/%s", url.PathEscape(itemID),
		url.PathEscape(sourceID), index, filename)
}

func (s *Server) handleNativeSubtitle(w http.ResponseWriter, r *http.Request) {
	sourceID := firstNonEmpty(r.URL.Query().Get("media_source_id"), r.URL.Query().Get("MediaSourceId"))
	item, source, code := s.resolveItemMediaSource(r.PathValue("id"), sourceID)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	raw := r.PathValue("index")
	suffix := filepath.Ext(raw)
	index, err := strconv.Atoi(strings.TrimSuffix(raw, suffix))
	if err != nil || index < 0 {
		respondError(w, CodeInvalidParam)
		return
	}
	stream, found := findSubtitleStream(source, index)
	if !found {
		respondError(w, CodeSubtitleNotFound)
		return
	}
	switch suffix {
	case ".m3u8":
		if transcode.SubtitleFormat(stream) != "vtt" {
			respondError(w, CodeSubtitleNotFound)
			return
		}
		serveSubtitlePlaylist(w, r, item, nativeSubtitleURL(item.ID, source.ID, index, ".vtt"))
		return
	case "", ".vtt":
		err = s.serveSubtitle(w, r, source, stream, "vtt")
	case ".sup":
		err = s.serveSubtitle(w, r, source, stream, "sup")
	default:
		respondError(w, CodeInvalidParam)
		return
	}
	if code := subtitleErrorCode(err); code != CodeOK {
		respondError(w, code)
	}
}

func (s *Server) handleJellyfinSubtitleVTT(w http.ResponseWriter, r *http.Request) {
	s.handleJellyfinSubtitle(w, r, "vtt", false)
}

func (s *Server) handleJellyfinSubtitleSUP(w http.ResponseWriter, r *http.Request) {
	s.handleJellyfinSubtitle(w, r, "sup", false)
}

func (s *Server) handleJellyfinSubtitlePlaylist(w http.ResponseWriter, r *http.Request) {
	s.handleJellyfinSubtitle(w, r, "vtt", true)
}

func (s *Server) handleJellyfinSubtitle(w http.ResponseWriter, r *http.Request, format string, playlist bool) {
	item, source, code := s.resolveItemMediaSource(r.PathValue("id"), r.PathValue("sourceId"))
	if code != CodeOK {
		jellyfinError(w, http.StatusNotFound, "media source not found")
		return
	}
	index, err := strconv.Atoi(r.PathValue("index"))
	if err != nil || index < 0 {
		jellyfinError(w, http.StatusBadRequest, "invalid subtitle index")
		return
	}
	stream, found := findSubtitleStream(source, index)
	if !found || transcode.SubtitleFormat(stream) != format {
		jellyfinError(w, http.StatusNotFound, "subtitle stream not found")
		return
	}
	if playlist {
		serveSubtitlePlaylist(w, r, item, jellyfinSubtitleURL(item.ID, source.ID, index, "Stream.vtt"))
		return
	}
	switch subtitleErrorCode(s.serveSubtitle(w, r, source, stream, format)) {
	case CodeOK:
	case CodeSubtitleNotFound:
		jellyfinError(w, http.StatusNotFound, "subtitle file not found")
	case CodeTranscoderUnavailable:
		jellyfinError(w, http.StatusServiceUnavailable, "transcoder unavailable")
	case CodeTranscodeQuota:
		jellyfinError(w, http.StatusTooManyRequests, "subtitle extraction limit reached")
	default:
		jellyfinError(w, http.StatusInternalServerError, "failed to extract or convert subtitle")
	}
}

func (s *Server) serveSubtitle(w http.ResponseWriter, r *http.Request, source model.MediaSource, stream model.MediaStream, format string) error {
	if transcode.SubtitleFormat(stream) != format {
		return transcode.ErrUnsupportedSubtitle
	}
	contentType := "text/vtt; charset=utf-8"
	if stream.IsExternal {
		if s.transcoder != nil {
			path, err := s.transcoder.PrepareExternalSubtitle(r.Context(), stream.ExternalPath)
			if err != nil {
				if errors.Is(err, transcode.ErrUnsupportedSubtitle) {
					return fmt.Errorf("convert external subtitle: %v", err)
				}
				return err
			}
			return servePreparedSubtitleFile(w, r, path, "vtt", contentType, "private, max-age=300")
		}
		vtt, err := transcode.ConvertFileToWebVTT(stream.ExternalPath)
		if err != nil {
			if errors.Is(err, transcode.ErrUnsupportedSubtitle) {
				return fmt.Errorf("convert external subtitle: %v", err)
			}
			return err
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Cache-Control", "private, max-age=300")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(vtt)
		}
		return nil
	}
	if s.transcoder == nil {
		return transcode.ErrUnavailable
	}
	path, err := s.transcoder.ExtractSubtitle(r.Context(), source, stream)
	if err != nil {
		return err
	}
	if format == "sup" {
		contentType = "application/octet-stream"
	}
	return servePreparedSubtitleFile(w, r, path, format, contentType, "private, max-age=0, must-revalidate")
}

func servePreparedSubtitleFile(w http.ResponseWriter, r *http.Request, path, format, contentType, cacheControl string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", cacheControl)
	w.Header().Set("ETag", strconv.Quote(filepath.Base(path)))
	http.ServeContent(w, r, "subtitle."+format, time.Time{}, file)
	return nil
}

func serveSubtitlePlaylist(w http.ResponseWriter, r *http.Request, item model.Item, subtitleURL string) {
	subtitleURL = appendAPIKeyQuery(subtitleURL, strings.TrimSpace(r.URL.Query().Get("api_key")))
	body := transcode.SubtitlePlaylist(subtitleURL, float64(item.RuntimeTicks)/10_000_000)
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	_, _ = w.Write([]byte(body))
}

func subtitleErrorCode(err error) int {
	switch {
	case err == nil:
		return CodeOK
	case errors.Is(err, os.ErrNotExist), errors.Is(err, transcode.ErrUnsupportedSubtitle):
		return CodeSubtitleNotFound
	case errors.Is(err, transcode.ErrUnavailable):
		return CodeTranscoderUnavailable
	case errors.Is(err, transcode.ErrQuotaExceeded):
		return CodeTranscodeQuota
	default:
		return CodeSubtitleFailed
	}
}

const (
	nativeSubtitleBodyLimit    = 6 * 1024 * 1024 // JSON + base64 overhead
	nativeSubtitleDecodedLimit = 4 * 1024 * 1024
)

type nativeSubtitleUploadRequest struct {
	MediaSourceID string `json:"media_source_id"`
	Language      string `json:"language"`
	Format        string `json:"format"`
	Content       string `json:"content"`
	Overwrite     bool   `json:"overwrite"`
}

func normalizeSubtitleFormat(raw string) (format string, codec string, ok bool) {
	switch strings.ToLower(strings.TrimPrefix(strings.TrimSpace(raw), ".")) {
	case "", "srt":
		return "srt", "subrip", true
	case "vtt":
		return "vtt", "webvtt", true
	case "ass":
		return "ass", "ass", true
	case "ssa":
		return "ssa", "ssa", true
	default:
		return "", "", false
	}
}

func normalizeSubtitleLanguage(raw string) (string, bool) {
	lang := strings.TrimSpace(raw)
	if lang == "" {
		return "zh", true
	}
	if len(lang) > 16 {
		return "", false
	}
	for _, r := range lang {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_') {
			return "", false
		}
	}
	return lang, true
}

// handleNativeSubtitleUpload 处理 POST /api/v1/items/{id}/subtitles。
//
// 权限：write Bearer。将外挂字幕原子写入影片所在目录，并同步条目外挂字幕索引。
func (s *Server) handleNativeSubtitleUpload(w http.ResponseWriter, r *http.Request) {
	rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, nativeSubtitleBodyLimit))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			respondError(w, CodeBodyTooLarge)
		} else {
			respondError(w, CodeInvalidParam)
		}
		return
	}
	var req nativeSubtitleUploadRequest
	if err := json.Unmarshal(rawBody, &req); err != nil {
		respondError(w, CodeInvalidParam)
		return
	}
	format, codec, ok := normalizeSubtitleFormat(req.Format)
	if !ok {
		respondError(w, CodeInvalidParam)
		return
	}
	lang, ok := normalizeSubtitleLanguage(req.Language)
	if !ok {
		respondError(w, CodeInvalidParam)
		return
	}
	contentStr := strings.TrimSpace(req.Content)
	if contentStr == "" {
		respondError(w, CodeInvalidParam)
		return
	}
	decoded, err := base64.StdEncoding.DecodeString(contentStr)
	if err != nil || len(decoded) == 0 {
		respondError(w, CodeInvalidParam)
		return
	}
	if len(decoded) > nativeSubtitleDecodedLimit {
		respondError(w, CodeBodyTooLarge)
		return
	}

	item, source, code := s.resolveItemMediaSource(r.PathValue("id"), req.MediaSourceID)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	mediaPath := strings.TrimSpace(source.Path)
	if mediaPath == "" {
		mediaPath = strings.TrimSpace(item.Path)
	}
	dir := filepath.Dir(mediaPath)
	if mediaPath == "" || dir == "." {
		dir = item.Folder
	}
	stem := strings.TrimSuffix(filepath.Base(mediaPath), filepath.Ext(mediaPath))
	if stem == "" || stem == "." || stem == string(filepath.Separator) {
		stem = item.ID
	}
	filename := fmt.Sprintf("%s.%s.%s", stem, lang, format)
	targetPath := filepath.Join(dir, filename)
	if !s.pathWithinLibrary(item.LibraryID, targetPath) {
		respondError(w, CodeForbidden)
		return
	}

	existed := false
	if _, statErr := os.Stat(targetPath); statErr == nil && !req.Overwrite {
		existed = true
	} else {
		if err := atomicWriteFile(targetPath, decoded, 0o644); err != nil {
			respondCode(w, CodeInternal, map[string]string{"error": err.Error()})
			return
		}
	}

	subIndex := registerExternalSubtitleStream(&item, source.ID, targetPath, lang, codec)
	item.UpdatedAt = time.Now().Unix()
	if s.scanner != nil {
		if stored, err := s.scanner.PersistItemWithRevision(r.Context(), item); err == nil {
			item = stored
		}
	}
	s.applyItemMutation(index.Mutation{Upsert: &item})

	respondOK(w, map[string]any{
		"item_id":         item.ID,
		"media_source_id": source.ID,
		"filename":        filename,
		"path":            targetPath,
		"language":        lang,
		"format":          format,
		"existed":         existed,
		"index":           subIndex,
	})
}

func registerExternalSubtitleStream(item *model.Item, sourceID, targetPath, lang, codec string) int {
	for i := range item.Sources {
		if item.Sources[i].ID != sourceID {
			continue
		}
		maxIdx := -1
		for j := range item.Sources[i].Streams {
			st := &item.Sources[i].Streams[j]
			if st.Index > maxIdx {
				maxIdx = st.Index
			}
			if st.IsExternal && sameFilePath(st.ExternalPath, targetPath) {
				st.Codec = codec
				st.Language = lang
				st.DisplayTitle = fmt.Sprintf("%s (%s)", strings.ToUpper(lang), strings.ToUpper(codec))
				return st.Index
			}
		}
		nextIdx := maxIdx + 1
		item.Sources[i].Streams = append(item.Sources[i].Streams, model.MediaStream{
			ItemID:       item.ID,
			SourceID:     sourceID,
			Index:        nextIdx,
			Type:         "Subtitle",
			Codec:        codec,
			Language:     lang,
			DisplayTitle: fmt.Sprintf("%s (%s)", strings.ToUpper(lang), strings.ToUpper(codec)),
			ExternalPath: targetPath,
			IsExternal:   true,
		})
		return nextIdx
	}
	return 0
}
