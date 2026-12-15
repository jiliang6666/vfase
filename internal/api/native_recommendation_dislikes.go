package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strings"

	"vfast/internal/index"
	"vfast/internal/userstore"
)

type recommendationDislikeRequest struct {
	UserID      string   `json:"user_id"`
	TargetType  string   `json:"target_type"`
	TargetKey   string   `json:"target_key"`
	TargetLabel string   `json:"target_label"`
	Action      string   `json:"action"`
	Weight      *float64 `json:"weight"`
}

// applyDislikesToFeedback 把用户的显式负反馈规则填充到 SimilarFeedback，
// 并将隐藏的单条影片同步加入 exclude 集合（若不为 nil）。
func applyDislikesToFeedback(dislikes []userstore.RecommendationDislike, feedback *index.SimilarFeedback, exclude map[string]struct{}) {
	if len(dislikes) == 0 {
		return
	}
	for _, entry := range dislikes {
		key := userstore.NormalizeDislikeTargetKey(entry.TargetType, entry.TargetKey)
		if key == "" {
			continue
		}
		switch entry.TargetType {
		case userstore.DislikeTargetItem:
			if entry.Action == userstore.DislikeActionHide {
				if feedback.HiddenItems == nil {
					feedback.HiddenItems = map[string]struct{}{}
				}
				feedback.HiddenItems[key] = struct{}{}
				if exclude != nil {
					exclude[key] = struct{}{}
				}
			}
		case userstore.DislikeTargetPerson:
			if entry.Action == userstore.DislikeActionHide {
				if feedback.HiddenPeople == nil {
					feedback.HiddenPeople = map[string]struct{}{}
				}
				feedback.HiddenPeople[key] = struct{}{}
			} else if entry.Weight > 0 && entry.Weight < 1 {
				if feedback.PersonDownweight == nil {
					feedback.PersonDownweight = map[string]float64{}
				}
				feedback.PersonDownweight[key] = entry.Weight
			}
		case userstore.DislikeTargetTag:
			if entry.Action == userstore.DislikeActionHide {
				if feedback.HiddenTags == nil {
					feedback.HiddenTags = map[string]struct{}{}
				}
				feedback.HiddenTags[key] = struct{}{}
			} else if entry.Weight > 0 && entry.Weight < 1 {
				if feedback.TagDownweight == nil {
					feedback.TagDownweight = map[string]float64{}
				}
				feedback.TagDownweight[key] = entry.Weight
			}
		case userstore.DislikeTargetGenre:
			if entry.Action == userstore.DislikeActionHide {
				if feedback.HiddenGenres == nil {
					feedback.HiddenGenres = map[string]struct{}{}
				}
				feedback.HiddenGenres[key] = struct{}{}
			} else if entry.Weight > 0 && entry.Weight < 1 {
				if feedback.GenreDownweight == nil {
					feedback.GenreDownweight = map[string]float64{}
				}
				feedback.GenreDownweight[key] = entry.Weight
			}
		}
	}
}

func recommendationDislikesKey(dislikes []userstore.RecommendationDislike) string {
	if len(dislikes) == 0 {
		return "none"
	}
	parts := make([]string, 0, len(dislikes))
	for _, d := range dislikes {
		parts = append(parts, fmt.Sprintf("%s:%s:%s:%.4f", d.TargetType, d.TargetKey, d.Action, d.Weight))
	}
	sort.Strings(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:8])
}

// handleNativeRecommendationDislikesList 处理 GET /api/v1/recommendations/dislikes。
//
// 权限：read。按 user_id 列出显式推荐负反馈规则，可选按 target_type 筛选。
func (s *Server) handleNativeRecommendationDislikesList(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		respondError(w, CodeInternal)
		return
	}
	query := r.URL.Query()
	userID := defaultRecommendationUser(query.Get("user_id"))
	if !s.dashboardUserExists(r, userID) {
		respondCode(w, CodeInvalidParam, map[string]string{"error": "用户不存在。"})
		return
	}
	targetType := strings.TrimSpace(query.Get("target_type"))
	if targetType != "" && !userstore.ValidDislikeTargetType(targetType) {
		respondError(w, CodeInvalidParam)
		return
	}
	items, err := s.users.ListRecommendationDislikes(r.Context(), userID, targetType)
	if err != nil {
		s.log.Warn("list recommendation dislikes failed", "user_id", userID, "error", err)
		respondError(w, CodeInternal)
		return
	}
	if ix := s.currentIndex(); ix != nil {
		for i := range items {
			if items[i].TargetType == userstore.DislikeTargetItem &&
				(items[i].TargetLabel == "" || items[i].TargetLabel == items[i].TargetKey) {
				if item, ok := ix.Item(items[i].TargetKey); ok && strings.TrimSpace(item.Name) != "" {
					items[i].TargetLabel = item.Name
				}
			}
		}
	}
	respondOK(w, map[string]any{
		"user_id": userID,
		"items":   items,
	})
}

// handleNativeRecommendationDislikeUpsert 处理 POST /api/v1/recommendations/dislikes。
//
// 权限：write Bearer。新增或更新一条显式推荐负反馈（不感兴趣 / 降权）。
func (s *Server) handleNativeRecommendationDislikeUpsert(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		respondError(w, CodeInternal)
		return
	}
	if contentType := r.Header.Get("Content-Type"); !strings.HasPrefix(strings.ToLower(contentType), "application/json") {
		respondError(w, CodeUnsupportedMedia)
		return
	}
	var req recommendationDislikeRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&req)
	if err == nil {
		var extra json.RawMessage
		err = decoder.Decode(&extra)
		if err == io.EOF {
			err = nil
		} else if err == nil {
			err = errors.New("extra JSON value")
		}
	}
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			respondError(w, CodeBodyTooLarge)
		} else {
			respondError(w, CodeInvalidBody)
		}
		return
	}
	userID := defaultRecommendationUser(req.UserID)
	if !s.dashboardUserExists(r, userID) {
		respondCode(w, CodeInvalidParam, map[string]string{"error": "用户不存在。"})
		return
	}
	targetType := strings.TrimSpace(req.TargetType)
	if !userstore.ValidDislikeTargetType(targetType) {
		respondError(w, CodeInvalidParam)
		return
	}
	targetKey := userstore.NormalizeDislikeTargetKey(targetType, req.TargetKey)
	if targetKey == "" {
		respondError(w, CodeInvalidParam)
		return
	}
	action := strings.TrimSpace(req.Action)
	if action == "" {
		action = userstore.DefaultDislikeAction(targetType)
	}
	if !userstore.ValidDislikeAction(action) {
		respondError(w, CodeInvalidParam)
		return
	}
	weight := 0.0
	if action == userstore.DislikeActionDownweight {
		if req.Weight == nil {
			weight = userstore.DefaultDownweightFactor
		} else {
			weight = *req.Weight
			if math.IsNaN(weight) || math.IsInf(weight, 0) || weight <= 0 || weight >= 1 {
				respondError(w, CodeOutOfRange)
				return
			}
		}
	}
	label := strings.TrimSpace(req.TargetLabel)
	if label == "" && targetType == userstore.DislikeTargetItem {
		if ix := s.currentIndex(); ix != nil {
			if item, ok := ix.Item(targetKey); ok && strings.TrimSpace(item.Name) != "" {
				label = item.Name
			}
		}
	}
	saved, err := s.users.UpsertRecommendationDislike(r.Context(), userstore.RecommendationDislike{
		UserID:      userID,
		TargetType:  targetType,
		TargetKey:   targetKey,
		TargetLabel: label,
		Action:      action,
		Weight:      weight,
	})
	if err != nil {
		s.log.Warn("upsert recommendation dislike failed", "user_id", userID, "error", err)
		respondError(w, CodeInternal)
		return
	}
	respondOK(w, map[string]any{"item": saved})
}

// handleNativeRecommendationDislikeDelete 处理 DELETE /api/v1/recommendations/dislikes/{id}。
//
// 权限：write Bearer。按规则 ID 撤销一条推荐负反馈。
func (s *Server) handleNativeRecommendationDislikeDelete(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		respondError(w, CodeInternal)
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		respondError(w, CodeInvalidParam)
		return
	}
	deleted, err := s.users.DeleteRecommendationDislike(r.Context(), id)
	if err != nil {
		s.log.Warn("delete recommendation dislike failed", "id", id, "error", err)
		respondError(w, CodeInternal)
		return
	}
	if !deleted {
		respondError(w, CodeNotFound)
		return
	}
	respondOK(w, map[string]any{
		"id":      id,
		"deleted": true,
	})
}
