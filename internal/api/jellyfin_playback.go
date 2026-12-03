package api

import (
	"encoding/json"
	"errors"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"vfast/internal/userstore"
)

func (s *Server) handleJellyfinPlaybackInfo(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "index unavailable")
		return
	}
	item, ok := ix.Item(r.PathValue("id"))
	if !ok {
		jellyfinError(w, http.StatusNotFound, "item not found")
		return
	}
	user, ok := s.jellyfinUserForRequest(r, "")
	if !ok {
		jellyfinError(w, http.StatusUnauthorized, "unknown user")
		return
	}
	var body struct {
		MediaSourceID       string `json:"MediaSourceId"`
		AudioStreamIndex    *int   `json:"AudioStreamIndex"`
		SubtitleStreamIndex *int   `json:"SubtitleStreamIndex"`
	}
	if r.ContentLength > 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
			jellyfinError(w, http.StatusBadRequest, "invalid playback info body")
			return
		}
	}
	sources := s.jellyfinSources(item)
	if body.MediaSourceID != "" {
		filtered := sources[:0]
		for _, source := range sources {
			if source.ID == body.MediaSourceID {
				filtered = append(filtered, source)
			}
		}
		sources = filtered
	}
	if len(sources) == 0 {
		jellyfinWriteJSON(w, http.StatusOK, map[string]any{
			"MediaSources":  []jellyfinMediaSource{},
			"PlaySessionId": randomID(),
			"ErrorCode":     "NoCompatibleStream",
		})
		return
	}
	for i := range sources {
		sources[i].DefaultAudioStreamIndex = -1
		sources[i].DefaultSubtitleStreamIndex = -1
		if body.AudioStreamIndex != nil {
			sources[i].DefaultAudioStreamIndex = *body.AudioStreamIndex
		}
		if body.SubtitleStreamIndex != nil {
			sources[i].DefaultSubtitleStreamIndex = *body.SubtitleStreamIndex
		}
	}
	jellyfinWriteJSON(w, http.StatusOK, map[string]any{
		"MediaSources":  sources,
		"PlaySessionId": randomID(),
		"UserId":        user.ID,
	})
}

func (s *Server) handleJellyfinStream(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "index unavailable")
		return
	}
	item, ok := ix.Item(r.PathValue("id"))
	if !ok {
		jellyfinError(w, http.StatusNotFound, "item not found")
		return
	}
	sourceID := r.URL.Query().Get("MediaSourceId")
	path := item.Path
	if sourceID != "" {
		found := false
		for _, source := range item.Sources {
			if source.ID == sourceID {
				path = source.Path
				found = true
				break
			}
		}
		if !found && sourceID != item.ID {
			jellyfinError(w, http.StatusNotFound, "media source not found")
			return
		}
	}
	if path == "" {
		jellyfinError(w, http.StatusNotFound, "media file not found")
		return
	}
	file, err := os.Open(path)
	if err != nil {
		jellyfinError(w, http.StatusNotFound, "media file not found")
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.IsDir() {
		jellyfinError(w, http.StatusNotFound, "media file not found")
		return
	}
	if contentType := mime.TypeByExtension(filepath.Ext(path)); contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	w.Header().Set("Accept-Ranges", "bytes")
	w.Header().Set("Cache-Control", "private, max-age=0, must-revalidate")
	http.ServeContent(w, r, filepath.Base(path), info.ModTime(), file)
}

type jellyfinPlaybackReport struct {
	ItemID         string `json:"ItemId"`
	PlaySessionID  string `json:"PlaySessionId"`
	PlaylistItemID string `json:"PlaylistItemId"`
	PositionTicks  int64  `json:"PositionTicks"`
	PlayMethod     string `json:"PlayMethod"`
	IsPaused       bool   `json:"IsPaused"`
}

func (s *Server) decodePlaybackReport(w http.ResponseWriter, r *http.Request) (jellyfinPlaybackReport, bool) {
	var body jellyfinPlaybackReport
	if r.ContentLength <= 0 {
		return body, true
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
		jellyfinError(w, http.StatusBadRequest, "invalid playback report")
		return body, false
	}
	return body, true
}

func (s *Server) handleJellyfinSessionStart(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "user store unavailable")
		return
	}
	body, ok := s.decodePlaybackReport(w, r)
	if !ok {
		return
	}
	user, ok := s.jellyfinUserForRequest(r, "")
	if !ok {
		jellyfinError(w, http.StatusUnauthorized, "unknown user")
		return
	}
	if body.ItemID == "" || body.PlaySessionID == "" {
		jellyfinError(w, http.StatusBadRequest, "ItemId and PlaySessionId are required")
		return
	}
	if !s.jellyfinItemExists(body.ItemID) {
		jellyfinError(w, http.StatusNotFound, "item not found")
		return
	}
	client, device := parseMediaBrowserAuthorization(r.Header.Get("Authorization"))
	if device == "" {
		device = r.URL.Query().Get("DeviceId")
	}
	if err := s.users.StartSession(r.Context(), userstore.Session{
		PlaySessionID: body.PlaySessionID, UserID: user.ID, ItemID: body.ItemID,
		DeviceID: device, Client: client, PlaylistItemID: body.PlaylistItemID,
		PositionTicks: body.PositionTicks, Paused: body.IsPaused,
		PlayMethod: body.PlayMethod, StartedAt: time.Now().Unix(),
	}); err != nil {
		jellyfinError(w, http.StatusInternalServerError, "failed to start playback")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleJellyfinSessionProgress(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "user store unavailable")
		return
	}
	body, ok := s.decodePlaybackReport(w, r)
	if !ok {
		return
	}
	session, err := s.users.Session(r.Context(), body.PlaySessionID)
	if errors.Is(err, userstore.ErrNotFound) {
		jellyfinError(w, http.StatusNotFound, "playback session not found")
		return
	}
	if err != nil {
		jellyfinError(w, http.StatusInternalServerError, "failed to read playback session")
		return
	}
	session.PositionTicks = body.PositionTicks
	session.Paused = body.IsPaused
	if body.PlayMethod != "" {
		session.PlayMethod = body.PlayMethod
	}
	if err := s.users.UpdateSession(r.Context(), session); err != nil {
		jellyfinError(w, http.StatusInternalServerError, "failed to save playback progress")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleJellyfinSessionStopped(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "user store unavailable")
		return
	}
	body, ok := s.decodePlaybackReport(w, r)
	if !ok {
		return
	}
	if body.PlaySessionID == "" {
		jellyfinError(w, http.StatusBadRequest, "PlaySessionId is required")
		return
	}
	if err := s.users.StopSession(r.Context(), body.PlaySessionID, body.PositionTicks); err != nil {
		jellyfinError(w, http.StatusInternalServerError, "failed to stop playback")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleJellyfinSessionPing(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "user store unavailable")
		return
	}
	playSessionID := r.URL.Query().Get("PlaySessionId")
	if playSessionID == "" {
		jellyfinError(w, http.StatusBadRequest, "PlaySessionId is required")
		return
	}
	if err := s.users.PingSession(r.Context(), playSessionID); err != nil {
		jellyfinError(w, http.StatusNotFound, "playback session not found")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleJellyfinSessions(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "user store unavailable")
		return
	}
	user, ok := s.jellyfinUserForRequest(r, "")
	if !ok {
		jellyfinError(w, http.StatusUnauthorized, "unknown user")
		return
	}
	sessions, err := s.users.Sessions(r.Context(), r.URL.Query().Get("deviceId"), user.ID)
	if err != nil {
		jellyfinError(w, http.StatusInternalServerError, "failed to list sessions")
		return
	}
	ix := s.currentIndex()
	out := make([]jellyfinSession, 0, len(sessions))
	for _, session := range sessions {
		item := jellyfinSession{
			ID: session.PlaySessionID, UserID: session.UserID, DeviceID: session.DeviceID,
			Client: session.Client, PlaylistItemID: session.PlaylistItemID,
			PositionTicks: session.PositionTicks, IsPaused: session.Paused,
			PlayMethod: session.PlayMethod,
			PlayState: map[string]any{
				"PositionTicks": session.PositionTicks,
				"IsPaused":      session.Paused,
				"PlayMethod":    session.PlayMethod,
			},
		}
		if ix != nil {
			if value, exists := ix.Item(session.ItemID); exists {
				dto := s.jellyfinItem(value, session.UserID, nil)
				item.NowPlayingItem = &dto
			}
		}
		out = append(out, item)
	}
	jellyfinWriteJSON(w, http.StatusOK, out)
}

func (s *Server) handleJellyfinStopEncoding(w http.ResponseWriter, r *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

func parseMediaBrowserAuthorization(value string) (client, device string) {
	for _, part := range strings.Split(value, ",") {
		part = strings.TrimSpace(part)
		key, raw, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		raw = strings.Trim(raw, `"`)
		switch strings.ToLower(strings.TrimSpace(key)) {
		case "client":
			client = raw
		case "deviceid":
			device = raw
		}
	}
	return client, device
}
