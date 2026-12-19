package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"vfast/internal/model"
	"vfast/internal/userstore"
)

type nativePlaybackReport struct {
	Event          string
	PlaySessionID  string
	ItemID         string
	PositionTicks  *int64
	IsPaused       *bool
	PlayMethod     *string
	PlaylistItemID string
	DeviceID       string
	Client         string
	UserID         string
	Recommendation *model.Recommendation
}

var nativeReportFields = []string{
	"event", "play_session_id", "item_id", "position_ticks", "is_paused",
	"play_method", "playlist_item_id", "device_id", "client", "user_id", "recommendation",
}

// handleNativePlaybackReport 统一处理 start/progress/ping/stop 播放事件。
func (s *Server) handleNativePlaybackReport(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		respondError(w, CodeInternal)
		return
	}
	raw, code := nativeReadJSONObject(w, r, nativeReportBodyLimit)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	if nativeRejectUnknownFields(raw, nativeReportFields...) {
		respondError(w, CodeInvalidBody)
		return
	}
	input, code := nativeParsePlaybackReport(raw)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	switch input.Event {
	case "start":
		if input.ItemID == "" || input.PlaySessionID == "" {
			respondError(w, CodeInvalidParam)
			return
		}
		ix := s.currentIndex()
		if ix == nil {
			respondError(w, CodeInternal)
			return
		}
		if _, exists := ix.Item(input.ItemID); !exists {
			respondError(w, CodeNotFound)
			return
		}
		if input.UserID == "" {
			input.UserID = userstore.DefaultUserID
		}
		if !s.dashboardUserExists(r, input.UserID) {
			respondError(w, CodeInvalidParam)
			return
		}
		session := userstore.Session{
			PlaySessionID: input.PlaySessionID, UserID: input.UserID, ItemID: input.ItemID,
			DeviceID: input.DeviceID, Client: input.Client, PlaylistItemID: input.PlaylistItemID,
			Recommendation: input.Recommendation,
		}
		if input.IsPaused != nil {
			session.Paused = *input.IsPaused
		}
		if input.PlayMethod != nil {
			session.PlayMethod = *input.PlayMethod
		}
		if err := s.users.StartSession(r.Context(), session, input.PositionTicks); err != nil {
			respondError(w, CodeInternal)
			return
		}
		if data, dataErr := s.users.UserData(r.Context(), input.UserID, input.ItemID); dataErr == nil {
			s.publishUserDataChanged(input.UserID, input.ItemID, data)
		}
	case "progress":
		if input.PlaySessionID == "" {
			respondError(w, CodeInvalidParam)
			return
		}
		if err := s.users.UpdateSession(r.Context(), input.PlaySessionID, userstore.SessionProgress{
			PositionTicks: input.PositionTicks, Paused: input.IsPaused, PlayMethod: input.PlayMethod,
		}); err != nil {
			if errors.Is(err, userstore.ErrNotFound) {
				respondError(w, CodeNotFound)
			} else {
				respondError(w, CodeInternal)
			}
			return
		}
		if s.transcoder != nil {
			s.transcoder.Touch(input.PlaySessionID)
		}
	case "ping":
		if input.PlaySessionID == "" {
			respondError(w, CodeInvalidParam)
			return
		}
		err := s.users.PingSession(r.Context(), input.PlaySessionID)
		if errors.Is(err, userstore.ErrNotFound) {
			respondError(w, CodeNotFound)
			return
		}
		if err != nil {
			respondError(w, CodeInternal)
			return
		}
		if s.transcoder != nil {
			s.transcoder.Touch(input.PlaySessionID)
		}
	case "stop":
		if input.PlaySessionID == "" {
			respondError(w, CodeInvalidParam)
			return
		}
		targetUID, targetItemID, hadSession := s.users.SessionTarget(r.Context(), "", input.PlaySessionID)
		if s.transcoder != nil {
			s.transcoder.Stop(input.PlaySessionID)
		}
		if err := s.users.StopSession(r.Context(), input.PlaySessionID, input.PositionTicks); err != nil {
			respondError(w, CodeInternal)
			return
		}
		if hadSession {
			if data, dataErr := s.users.UserData(r.Context(), targetUID, targetItemID); dataErr == nil {
				s.publishUserDataChanged(targetUID, targetItemID, data)
			}
		}
	default:
		respondError(w, CodeInvalidParam)
		return
	}
	respondOK(w, map[string]any{"event": input.Event, "play_session_id": input.PlaySessionID})
}

func nativeParsePlaybackReport(raw map[string]json.RawMessage) (nativePlaybackReport, int) {
	var input nativePlaybackReport
	stringFields := []struct {
		key    string
		target *string
	}{
		{key: "event", target: &input.Event},
		{key: "play_session_id", target: &input.PlaySessionID},
		{key: "item_id", target: &input.ItemID},
		{key: "playlist_item_id", target: &input.PlaylistItemID},
		{key: "device_id", target: &input.DeviceID},
		{key: "client", target: &input.Client},
		{key: "user_id", target: &input.UserID},
	}
	for _, field := range stringFields {
		if value, exists := raw[field.key]; exists {
			parsed, err := nativeStringValue(value, field.key)
			if err != nil {
				return input, CodeInvalidParam
			}
			*field.target = parsed
		}
	}
	input.Event = strings.TrimSpace(input.Event)
	if value, exists := raw["position_ticks"]; exists {
		parsed, err := nativeInt64Value(value, "position_ticks")
		if err != nil {
			return input, CodeInvalidParam
		}
		if parsed < 0 || parsed > nativeMaxPlaybackPositionTicks {
			return input, CodeOutOfRange
		}
		input.PositionTicks = &parsed
	}
	if value, exists := raw["is_paused"]; exists {
		parsed, err := nativeBoolValue(value, "is_paused")
		if err != nil {
			return input, CodeInvalidParam
		}
		input.IsPaused = &parsed
	}
	if value, exists := raw["play_method"]; exists {
		parsed, err := nativeStringValue(value, "play_method")
		if err != nil {
			return input, CodeInvalidParam
		}
		input.PlayMethod = &parsed
	}
	if value, exists := raw["recommendation"]; exists {
		var recommendation model.Recommendation
		decoder := json.NewDecoder(bytes.NewReader(value))
		decoder.DisallowUnknownFields()
		if input.Event != "start" || decoder.Decode(&recommendation) != nil ||
			strings.TrimSpace(recommendation.ID) == "" || len(recommendation.ID) > 128 ||
			strings.TrimSpace(recommendation.SourceItemID) == "" || len(recommendation.SourceItemID) > 128 ||
			recommendation.SourceItemID == input.ItemID || recommendation.ItemID != input.ItemID ||
			recommendation.Rank < 1 || recommendation.Rank > 200 {
			return input, CodeInvalidParam
		}
		input.Recommendation = &recommendation
	}
	return input, CodeOK
}
