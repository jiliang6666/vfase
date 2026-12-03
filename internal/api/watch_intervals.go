package api

import (
	"net/http"
	"strconv"
	"strings"
)

// handleWatchIntervals 返回观看区间明细。
//
// user_id 与 item_id 可选；limit 默认 50，范围 1–200；offset 默认 0。
// 明细按开始时间倒序，返回值包含匹配总数。
func (s *Server) handleWatchIntervals(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		respondError(w, CodeInternal)
		return
	}
	query := r.URL.Query()
	limit := 50
	if raw := strings.TrimSpace(query.Get("limit")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		if value < 1 || value > 200 {
			respondError(w, CodeOutOfRange)
			return
		}
		limit = value
	}
	offset := 0
	if raw := strings.TrimSpace(query.Get("offset")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		if value < 0 {
			respondError(w, CodeOutOfRange)
			return
		}
		offset = value
	}
	userID := strings.TrimSpace(query.Get("user_id"))
	if userID == "" {
		userID = strings.TrimSpace(query.Get("UserId"))
	}
	itemID := strings.TrimSpace(query.Get("item_id"))
	items, total, err := s.users.WatchIntervals(r.Context(), userID, itemID, limit, offset)
	if err != nil {
		s.log.Warn("read watch intervals failed", "error", err)
		respondError(w, CodeInternal)
		return
	}
	respondOK(w, map[string]any{
		"items": items, "total": total, "limit": limit, "offset": offset,
		"user_id": userID, "item_id": itemID,
	})
}
