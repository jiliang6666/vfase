package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"vfast/internal/transcode"
	"vfast/internal/userstore"
)

type jellyfinDeviceProfile struct {
	DirectPlayProfiles []struct {
		Container  string `json:"Container"`
		Type       string `json:"Type"`
		VideoCodec string `json:"VideoCodec"`
		AudioCodec string `json:"AudioCodec"`
	} `json:"DirectPlayProfiles"`
	TranscodingProfiles []struct {
		Container     string `json:"Container"`
		Type          string `json:"Type"`
		VideoCodec    string `json:"VideoCodec"`
		AudioCodec    string `json:"AudioCodec"`
		Protocol      string `json:"Protocol"`
		SegmentLength int    `json:"SegmentLength"`
	} `json:"TranscodingProfiles"`
	CodecProfiles []struct {
		Type       string `json:"Type"`
		Codec      string `json:"Codec"`
		Conditions []struct {
			Condition string `json:"Condition"`
			Property  string `json:"Property"`
			Value     string `json:"Value"`
		} `json:"Conditions"`
	} `json:"CodecProfiles"`
}

func (s *Server) handleJellyfinPlaybackInfo(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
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
	var body struct {
		UserID               string                 `json:"UserId"`
		MediaSourceID        string                 `json:"MediaSourceId"`
		AudioStreamIndex     *int                   `json:"AudioStreamIndex"`
		SubtitleStreamIndex  *int                   `json:"SubtitleStreamIndex"`
		MaxStreamingBitrate  int64                  `json:"MaxStreamingBitrate"`
		EnableDirectPlay     *bool                  `json:"EnableDirectPlay"`
		EnableDirectStream   *bool                  `json:"EnableDirectStream"`
		EnableTranscoding    *bool                  `json:"EnableTranscoding"`
		AllowVideoStreamCopy *bool                  `json:"AllowVideoStreamCopy"`
		AllowAudioStreamCopy *bool                  `json:"AllowAudioStreamCopy"`
		DeviceProfile        *jellyfinDeviceProfile `json:"DeviceProfile"`
	}
	if r.ContentLength != 0 {
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&body); err != nil {
			jellyfinError(w, http.StatusBadRequest, "invalid playback info body")
			return
		}
	}
	user, ok := s.jellyfinUserForRequest(r, body.UserID)
	if !ok {
		jellyfinError(w, http.StatusUnauthorized, "unknown user")
		return
	}
	if body.AudioStreamIndex == nil {
		index, err := queryAudioStreamIndex(r)
		if err != nil {
			jellyfinError(w, http.StatusBadRequest, err.Error())
			return
		}
		body.AudioStreamIndex = &index
	} else if *body.AudioStreamIndex < -1 {
		jellyfinError(w, http.StatusBadRequest, transcode.ErrInvalidAudioStream.Error())
		return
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

	playSessionID := randomID()
	var caps transcode.Capabilities
	if s.transcoder != nil {
		caps = s.transcoder.Status().Capabilities
	}
	negReq := buildJellyfinNegotiateRequest(body.DeviceProfile, body.MaxStreamingBitrate,
		body.EnableDirectPlay, body.EnableDirectStream, body.EnableTranscoding,
		body.AllowVideoStreamCopy, body.AllowAudioStreamCopy, body.AudioStreamIndex)
	segLen := transcodeSegmentLength(body.DeviceProfile)

	compatible := make([]jellyfinMediaSource, 0, len(sources))
	var primaryDecision transcode.Plan
	validAudioSource := false
	for _, dto := range sources {
		_, modelSource, code := s.resolveItemMediaSource(item.ID, dto.ID)
		if code != CodeOK {
			continue
		}
		audioIndex, err := transcode.ResolveAudioStreamIndex(modelSource.Streams, negReq.AudioStreamIndex)
		if err != nil {
			continue
		}
		validAudioSource = true
		defaultAudioIndex := dto.DefaultAudioStreamIndex
		dto.DefaultAudioStreamIndex = audioIndex
		if body.SubtitleStreamIndex != nil {
			dto.DefaultSubtitleStreamIndex = *body.SubtitleStreamIndex
		}
		decision := transcode.Negotiate(modelSource, negReq, caps, s.currentSettings().Playback)
		dto.SupportsDirectPlay = decision.SupportsDirectPlay
		dto.SupportsDirectStream = negReq.EnableDirectStream && dto.Path != "" && audioIndex == defaultAudioIndex
		dto.SupportsTranscoding = negReq.EnableTranscoding && decision.SupportsTranscoding

		if !dto.SupportsDirectPlay && !dto.SupportsTranscoding {
			continue
		}
		if dto.SupportsTranscoding {
			dto.TranscodingURL = buildJellyfinTranscodingURL(item.ID, dto.ID, playSessionID, decision, negReq, segLen,
				dto.DefaultAudioStreamIndex, dto.DefaultSubtitleStreamIndex)
			if user.ID != userstore.DefaultUserID {
				dto.TranscodingURL += "&UserId=" + url.QueryEscape(user.ID)
			}
		}
		if len(compatible) == 0 {
			primaryDecision = decision
		}
		compatible = append(compatible, dto)
	}

	if len(compatible) == 0 {
		if negReq.AudioStreamIndex >= 0 && !validAudioSource {
			jellyfinError(w, http.StatusBadRequest, transcode.ErrInvalidAudioStream.Error())
			return
		}
		jellyfinWriteJSON(w, http.StatusOK, map[string]any{
			"MediaSources":  []jellyfinMediaSource{},
			"PlaySessionId": playSessionID,
			"ErrorCode":     "NoCompatibleStream",
		})
		return
	}
	defer func() { s.playbackMetrics.record(primaryDecision.Mode, time.Since(started)) }()
	jellyfinWriteJSON(w, http.StatusOK, map[string]any{
		"MediaSources":  compatible,
		"PlaySessionId": playSessionID,
		"UserId":        user.ID,
	})
}

func buildJellyfinNegotiateRequest(profile *jellyfinDeviceProfile, maxBitrate int64,
	enableDirectPlay, enableDirectStream, enableTranscoding, allowVideoCopy, allowAudioCopy *bool,
	audioIndex *int) transcode.NegotiateRequest {
	req := transcode.NegotiateRequest{
		EnableDirectPlay:     enableDirectPlay == nil || *enableDirectPlay,
		EnableDirectStream:   enableDirectStream == nil || *enableDirectStream,
		EnableTranscoding:    enableTranscoding == nil || *enableTranscoding,
		AllowVideoStreamCopy: allowVideoCopy == nil || *allowVideoCopy,
		AllowAudioStreamCopy: allowAudioCopy == nil || *allowAudioCopy,
		MaxStreamingBitrate:  maxBitrate,
		AudioStreamIndex:     -1,
	}
	if audioIndex != nil {
		req.AudioStreamIndex = *audioIndex
	}
	if profile == nil {
		return req
	}
	for _, dp := range profile.DirectPlayProfiles {
		if dp.Type != "" && !strings.EqualFold(dp.Type, "Video") {
			continue
		}
		req.DirectPlayContainers = append(req.DirectPlayContainers, splitCSV(dp.Container)...)
		req.VideoCodecs = append(req.VideoCodecs, splitCSV(dp.VideoCodec)...)
		req.AudioCodecs = append(req.AudioCodecs, splitCSV(dp.AudioCodec)...)
	}
	if len(req.VideoCodecs) == 0 {
		for _, tp := range profile.TranscodingProfiles {
			if tp.Type != "" && !strings.EqualFold(tp.Type, "Video") {
				continue
			}
			req.VideoCodecs = append(req.VideoCodecs, splitCSV(tp.VideoCodec)...)
			req.AudioCodecs = append(req.AudioCodecs, splitCSV(tp.AudioCodec)...)
		}
	}
	for _, cp := range profile.CodecProfiles {
		if cp.Type != "" && !strings.EqualFold(cp.Type, "Video") {
			continue
		}
		for _, cond := range cp.Conditions {
			if !strings.EqualFold(cond.Condition, "LessThanEqual") {
				continue
			}
			val, err := strconv.Atoi(strings.TrimSpace(cond.Value))
			if err != nil || val <= 0 {
				continue
			}
			switch strings.ToLower(cond.Property) {
			case "width":
				if req.MaxWidth == 0 || val < req.MaxWidth {
					req.MaxWidth = val
				}
			case "height":
				if req.MaxHeight == 0 || val < req.MaxHeight {
					req.MaxHeight = val
				}
			}
		}
	}
	return req
}

func transcodeSegmentLength(profile *jellyfinDeviceProfile) int {
	if profile == nil {
		return 0
	}
	for _, tp := range profile.TranscodingProfiles {
		if (tp.Type == "" || strings.EqualFold(tp.Type, "Video")) && tp.SegmentLength > 0 {
			return tp.SegmentLength
		}
	}
	return 0
}

func buildJellyfinTranscodingURL(itemID, sourceID, playSessionID string, plan transcode.Plan, req transcode.NegotiateRequest, segLen, audioIdx, subIdx int) string {
	params := url.Values{}
	params.Set("MediaSourceId", sourceID)
	params.Set("PlaySessionId", playSessionID)
	videoCodec := plan.VideoCodec
	if videoCodec == "" {
		if len(req.VideoCodecs) > 0 {
			videoCodec = strings.Join(req.VideoCodecs, ",")
		} else {
			videoCodec = "h264"
		}
	}
	audioCodec := plan.AudioCodec
	if audioCodec == "" {
		if len(req.AudioCodecs) > 0 {
			audioCodec = req.AudioCodecs[0]
		} else {
			audioCodec = "aac"
		}
	}
	params.Set("VideoCodec", videoCodec)
	params.Set("AudioCodec", audioCodec)
	params.Set("AllowVideoStreamCopy", strconv.FormatBool(req.AllowVideoStreamCopy))
	params.Set("AllowAudioStreamCopy", strconv.FormatBool(req.AllowAudioStreamCopy))
	if req.MaxWidth > 0 {
		params.Set("MaxWidth", strconv.Itoa(req.MaxWidth))
	}
	if req.MaxHeight > 0 {
		params.Set("MaxHeight", strconv.Itoa(req.MaxHeight))
	}
	if req.MaxStreamingBitrate > 0 {
		params.Set("MaxStreamingBitrate", strconv.FormatInt(req.MaxStreamingBitrate, 10))
	}
	if segLen > 0 {
		params.Set("SegmentLength", strconv.Itoa(segLen))
	}
	if audioIdx >= 0 {
		params.Set("AudioStreamIndex", strconv.Itoa(audioIdx))
	}
	if subIdx >= 0 {
		params.Set("SubtitleStreamIndex", strconv.Itoa(subIdx))
	}
	return fmt.Sprintf("/Videos/%s/master.m3u8?%s", itemID, params.Encode())
}

func (s *Server) handleJellyfinStream(w http.ResponseWriter, r *http.Request) {
	_, source, code := s.resolveItemMediaSource(r.PathValue("id"), r.URL.Query().Get("MediaSourceId"))
	switch code {
	case CodeInternal:
		jellyfinError(w, http.StatusServiceUnavailable, "index unavailable")
		return
	case CodeMediaNotFound:
		jellyfinError(w, http.StatusNotFound, "item not found")
		return
	case CodeMediaSourceMissing:
		jellyfinError(w, http.StatusNotFound, "media source not found")
		return
	case CodeNoPlayableSource:
		jellyfinError(w, http.StatusNotFound, "media file not found")
		return
	}
	if !serveMediaFile(w, r, source.Path) {
		jellyfinError(w, http.StatusNotFound, "media file not found")
	}
}

func (s *Server) handleJellyfinMasterPlaylist(w http.ResponseWriter, r *http.Request) {
	sourceID := r.URL.Query().Get("MediaSourceId")
	item, source, code := s.resolveItemMediaSource(r.PathValue("id"), sourceID)
	switch code {
	case CodeInternal:
		jellyfinError(w, http.StatusServiceUnavailable, "index unavailable")
		return
	case CodeMediaNotFound:
		jellyfinError(w, http.StatusNotFound, "item not found")
		return
	case CodeMediaSourceMissing, CodeNoPlayableSource:
		jellyfinError(w, http.StatusNotFound, "media source not found")
		return
	}
	user, ok := s.jellyfinUserForRequest(r, "")
	if !ok {
		jellyfinError(w, http.StatusUnauthorized, "unknown user")
		return
	}
	params := r.URL.Query()
	playSessionID := firstNonEmpty(strings.TrimSpace(params.Get("PlaySessionId")), strings.TrimSpace(params.Get("play_session_id")))
	if playSessionID == "" {
		playSessionID = randomID()
	}
	params.Set("PlaySessionId", jellyfinEncodingID(user.ID, playSessionID))
	r = r.Clone(r.Context())
	r.URL.RawQuery = params.Encode()
	if err := s.serveMasterPlaylist(w, r, item, source, false); err != nil {
		writeJellyfinTranscodeError(w, err)
	}
}

func (s *Server) handleJellyfinHLSFile(w http.ResponseWriter, r *http.Request) {
	hlsID := r.PathValue("sessionId")
	userID := userstore.DefaultUserID
	if scoped, ok := strings.CutPrefix(hlsID, jellyfinEncodingPrefix); ok {
		owner, _, found := strings.Cut(scoped, "-")
		decoded, err := hex.DecodeString(owner)
		if !found || err != nil || len(decoded) == 0 {
			jellyfinError(w, http.StatusNotFound, "playback session not found")
			return
		}
		userID = string(decoded)
	}
	if _, ok := s.jellyfinUserForRequest(r, userID); !ok {
		jellyfinError(w, http.StatusNotFound, "playback session not found")
		return
	}
	if err := s.serveHLSFile(w, r, r.PathValue("id"), hlsID, r.PathValue("file")); err != nil {
		writeJellyfinTranscodeError(w, err)
	}
}

const jellyfinEncodingPrefix = "jellyfin-user-"

func jellyfinEncodingID(userID, playSessionID string) string {
	// Preserve the built-in account's existing session IDs for playback management.
	if userID == userstore.DefaultUserID && !strings.HasPrefix(playSessionID, jellyfinEncodingPrefix) {
		return playSessionID
	}
	return jellyfinEncodingPrefix + hex.EncodeToString([]byte(userID)) + "-" + fmt.Sprintf("%x", sha256.Sum256([]byte(playSessionID)))
}

func writeJellyfinTranscodeError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, transcode.ErrUnavailable):
		jellyfinError(w, http.StatusServiceUnavailable, err.Error())
	case errors.Is(err, transcode.ErrUnsupportedCodec):
		jellyfinError(w, http.StatusNotAcceptable, err.Error())
	case errors.Is(err, transcode.ErrQuotaExceeded):
		jellyfinError(w, http.StatusTooManyRequests, err.Error())
	case errors.Is(err, transcode.ErrSessionNotFound):
		jellyfinError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, transcode.ErrInvalidSegment), errors.Is(err, transcode.ErrInvalidAudioStream):
		jellyfinError(w, http.StatusBadRequest, err.Error())
	default:
		jellyfinError(w, http.StatusInternalServerError, err.Error())
	}
}

type jellyfinPlaybackReport struct {
	UserID         string `json:"UserId"`
	ItemID         string `json:"ItemId"`
	PlaySessionID  string `json:"PlaySessionId"`
	PlaylistItemID string `json:"PlaylistItemId"`
	PositionTicks  *int64 `json:"PositionTicks"`
	PlayMethod     string `json:"PlayMethod"`
	IsPaused       *bool  `json:"IsPaused"`
}

func (s *Server) decodePlaybackReport(w http.ResponseWriter, r *http.Request) (jellyfinPlaybackReport, bool) {
	var body jellyfinPlaybackReport
	if r.ContentLength == 0 {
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
	user, ok := s.jellyfinUserForRequest(r, body.UserID)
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
		Paused:     body.IsPaused != nil && *body.IsPaused,
		PlayMethod: body.PlayMethod, StartedAt: time.Now().Unix(),
	}, body.PositionTicks); err != nil {
		if errors.Is(err, userstore.ErrNotFound) {
			jellyfinError(w, http.StatusNotFound, "playback session not found")
		} else {
			jellyfinError(w, http.StatusInternalServerError, "failed to start playback")
		}
		return
	}
	if data, dataErr := s.users.UserData(r.Context(), user.ID, body.ItemID); dataErr == nil {
		s.publishUserDataChanged(user.ID, body.ItemID, data)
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
	user, ok := s.jellyfinUserForRequest(r, body.UserID)
	if !ok {
		jellyfinError(w, http.StatusUnauthorized, "unknown user")
		return
	}
	progress := userstore.SessionProgress{PositionTicks: body.PositionTicks, Paused: body.IsPaused}
	if body.PlayMethod != "" {
		progress.PlayMethod = &body.PlayMethod
	}
	if err := s.users.UpdateUserSession(r.Context(), user.ID, body.PlaySessionID, progress); err != nil {
		if errors.Is(err, userstore.ErrNotFound) {
			jellyfinError(w, http.StatusNotFound, "playback session not found")
		} else {
			jellyfinError(w, http.StatusInternalServerError, "failed to save playback progress")
		}
		return
	}
	if s.transcoder != nil {
		s.transcoder.Touch(jellyfinEncodingID(user.ID, body.PlaySessionID))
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
	user, ok := s.jellyfinUserForRequest(r, body.UserID)
	if !ok {
		jellyfinError(w, http.StatusUnauthorized, "unknown user")
		return
	}
	targetUID, targetItemID, hadSession := s.users.SessionTarget(r.Context(), user.ID, body.PlaySessionID)
	if err := s.users.StopUserSession(r.Context(), user.ID, body.PlaySessionID, body.PositionTicks); err != nil {
		if errors.Is(err, userstore.ErrNotFound) {
			jellyfinError(w, http.StatusNotFound, "playback session not found")
		} else {
			jellyfinError(w, http.StatusInternalServerError, "failed to stop playback")
		}
		return
	}
	if s.transcoder != nil {
		s.transcoder.Stop(jellyfinEncodingID(user.ID, body.PlaySessionID))
	}
	if hadSession {
		if data, dataErr := s.users.UserData(r.Context(), targetUID, targetItemID); dataErr == nil {
			s.publishUserDataChanged(targetUID, targetItemID, data)
		}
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
	user, ok := s.jellyfinUserForRequest(r, "")
	if !ok {
		jellyfinError(w, http.StatusUnauthorized, "unknown user")
		return
	}
	err := s.users.PingUserSession(r.Context(), user.ID, playSessionID)
	touchedTranscode := s.transcoder != nil && s.transcoder.Touch(jellyfinEncodingID(user.ID, playSessionID))
	if err != nil && !touchedTranscode {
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
	if playSessionID := strings.TrimSpace(r.URL.Query().Get("PlaySessionId")); playSessionID != "" && s.transcoder != nil {
		user, ok := s.jellyfinUserForRequest(r, "")
		if !ok {
			jellyfinError(w, http.StatusUnauthorized, "unknown user")
			return
		}
		s.transcoder.Stop(jellyfinEncodingID(user.ID, playSessionID))
	}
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
