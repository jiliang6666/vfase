package api

import (
	"math"
	"net/http"
	"strings"

	"vfast/internal/model"
	"vfast/internal/userstore"
)

type nativeResumeItem struct {
	Item        itemView       `json:"item"`
	UserData    model.UserData `json:"user_data"`
	ProgressPct float64        `json:"progress_pct"`
}

// handleNativeResume 返回用户的续播条目，并连接当前内存索引与用户数据。
func (s *Server) handleNativeResume(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil || s.users == nil {
		respondError(w, CodeInternal)
		return
	}
	query := r.URL.Query()
	limit, code := nativeClampLimit(query.Get("limit"), 50, 1, 200)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	itemType := strings.TrimSpace(query.Get("type"))
	if !validItemType(itemType) {
		respondError(w, CodeInvalidParam)
		return
	}
	userID := strings.TrimSpace(query.Get("user_id"))
	if userID == "" {
		userID = userstore.DefaultUserID
	}
	if !s.dashboardUserExists(r, userID) {
		respondCode(w, CodeInvalidParam, map[string]string{"error": "用户不存在。"})
		return
	}
	libraryID := strings.TrimSpace(query.Get("library"))
	resume, err := s.users.Resume(r.Context(), userID, 500)
	if err != nil {
		respondError(w, CodeInternal)
		return
	}
	filtered := make([]nativeResumeItem, 0, len(resume))
	for _, data := range resume {
		item, exists := ix.Item(data.ItemID)
		if !exists {
			continue
		}
		if libraryID != "" && item.LibraryID != libraryID {
			continue
		}
		if itemType != "" && !strings.EqualFold(item.Type, itemType) {
			continue
		}
		filtered = append(filtered, nativeResumeItem{
			Item: viewItem(item), UserData: data,
			ProgressPct: nativeProgressPercent(item, data),
		})
	}
	total := len(filtered)
	if len(filtered) > limit {
		filtered = filtered[:limit]
	}
	respondOK(w, map[string]any{"items": filtered, "total": total})
}

func nativeProgressPercent(item model.Item, data model.UserData) float64 {
	if data.Played {
		return 100
	}
	if item.RuntimeTicks <= 0 {
		return 0
	}
	return math.Min(100, float64(data.PlaybackPositionTicks)*100/float64(item.RuntimeTicks))
}

type nativeRecommendationAttributionView struct {
	RecommendationID string         `json:"recommendation_id"`
	SourceItemID     string         `json:"source_item_id"`
	ItemID           string         `json:"item_id"`
	Rank             int            `json:"rank"`
	PlaySessionID    string         `json:"play_session_id"`
	At               int64          `json:"at"`
	Rating           *float64       `json:"rating,omitempty"`
	UserData         model.UserData `json:"user_data"`
}

// handleNativeRecommendationAttributions 返回用户的推荐播放归因，
// 并附带该条目当前的观看数据与个人评分。
func (s *Server) handleNativeRecommendationAttributions(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		respondError(w, CodeInternal)
		return
	}
	query := r.URL.Query()
	limit, code := nativeClampLimit(query.Get("limit"), 50, 1, 200)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	userID := strings.TrimSpace(query.Get("user_id"))
	if userID == "" {
		userID = userstore.DefaultUserID
	}
	if !s.dashboardUserExists(r, userID) {
		respondCode(w, CodeInvalidParam, map[string]string{"error": "用户不存在。"})
		return
	}
	attributions, err := s.users.RecommendationAttributionsWithUserData(r.Context(), userID, limit)
	if err != nil {
		respondError(w, CodeInternal)
		return
	}
	items := make([]nativeRecommendationAttributionView, 0, len(attributions))
	for _, attribution := range attributions {
		items = append(items, nativeRecommendationAttributionView{
			RecommendationID: attribution.RecommendationID,
			SourceItemID:     attribution.SourceItemID,
			ItemID:           attribution.ItemID,
			Rank:             attribution.Rank,
			PlaySessionID:    attribution.PlaySessionID,
			At:               attribution.At,
			Rating:           attribution.UserData.Rating,
			UserData:         attribution.UserData,
		})
	}
	respondOK(w, map[string]any{"items": items, "total": len(items)})
}
