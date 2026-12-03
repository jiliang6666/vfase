package api

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"vfast/internal/model"
	"vfast/internal/transcode"
)

func nativeSubtitleURL(itemID, sourceID string, index int, suffix string) string {
	return fmt.Sprintf("/api/v1/items/%s/subtitles/%d%s?media_source_id=%s",
		url.PathEscape(itemID), index, suffix, url.QueryEscape(sourceID))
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
