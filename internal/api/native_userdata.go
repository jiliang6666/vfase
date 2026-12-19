package api

import (
	"encoding/json"
	"math"
	"net/http"
	"strings"
	"time"

	"vfast/internal/userstore"
)

var nativeUserDataFields = []string{
	"user_id", "playback_position_ticks", "played", "is_favorite",
	"play_count", "last_played_date", "rating",
}

func nativeRatingValue(raw json.RawMessage) (*float64, bool) {
	if nativeRawIsNull(raw) {
		return nil, true
	}
	value, err := nativeFloatValue(raw, "rating")
	if err != nil || value < 1 || value > 5 || math.Trunc(value*2) != value*2 {
		return nil, false
	}
	return &value, true
}

// handleNativeItemUserDataUpdate 处理任意条目的用户观看数据部分更新。
func (s *Server) handleNativeItemUserDataUpdate(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil || s.users == nil {
		respondError(w, CodeInternal)
		return
	}
	id := r.PathValue("id")
	if _, ok := ix.Item(id); !ok {
		if _, person := ix.Person(id); !person {
			respondError(w, CodeNotFound)
			return
		}
	}
	raw, code := nativeReadJSONObject(w, r, nativeUserDataBodyLimit)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	if nativeRejectUnknownFields(raw, nativeUserDataFields...) {
		respondError(w, CodeInvalidBody)
		return
	}
	userID := ""
	if value, exists := raw["user_id"]; exists {
		var err error
		userID, err = nativeStringValue(value, "user_id")
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
	}
	userID = strings.TrimSpace(userID)
	if userID == "" {
		userID = userstore.DefaultUserID
	}
	if !s.dashboardUserExists(r, userID) {
		respondCode(w, CodeInvalidParam, map[string]string{"error": "用户不存在。"})
		return
	}
	changes := userstore.UserDataPatch{}
	if value, exists := raw["playback_position_ticks"]; exists {
		parsed, err := nativeInt64Value(value, "playback_position_ticks")
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		if parsed < 0 || parsed > nativeMaxPlaybackPositionTicks {
			respondError(w, CodeInvalidParam)
			return
		}
		changes.PlaybackPositionTicks = &parsed
	}
	if value, exists := raw["played"]; exists {
		parsed, err := nativeBoolValue(value, "played")
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		changes.Played = &parsed
	}
	if value, exists := raw["is_favorite"]; exists {
		parsed, err := nativeBoolValue(value, "is_favorite")
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		changes.IsFavorite = &parsed
	}
	if value, exists := raw["play_count"]; exists {
		parsed, err := nativeIntValue(value, "play_count")
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		if parsed < 0 || parsed > 1_000_000 {
			respondError(w, CodeInvalidParam)
			return
		}
		changes.PlayCount = &parsed
	}
	if value, exists := raw["last_played_date"]; exists {
		parsed, err := nativeStringValue(value, "last_played_date")
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		if parsed != "" {
			parsedAt, err := time.Parse(time.RFC3339Nano, parsed)
			if err != nil {
				respondError(w, CodeInvalidParam)
				return
			}
			parsed = parsedAt.Format(time.RFC3339)
		}
		changes.LastPlayedDate = &parsed
	}
	if value, exists := raw["rating"]; exists {
		rating, valid := nativeRatingValue(value)
		if !valid {
			respondError(w, CodeInvalidParam)
			return
		}
		changes.RatingSet, changes.Rating = true, rating
	}
	if changes.PlaybackPositionTicks == nil && changes.Played == nil && changes.IsFavorite == nil &&
		changes.PlayCount == nil && changes.LastPlayedDate == nil && !changes.RatingSet {
		respondCode(w, CodeInvalidParam, map[string]string{"error": "没有需要保存的字段。"})
		return
	}
	value, err := s.users.ApplyUserDataPatch(r.Context(), userID, id, changes)
	if err != nil {
		respondError(w, CodeInternal)
		return
	}
	s.publishUserDataChanged(userID, id, value)
	respondOK(w, value)
}
