package api

import (
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"vfast/internal/userstore"
)

// parsePersonalRating 解析 1–5 的半星评分。
func parsePersonalRating(raw string) (float64, bool) {
	value, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) ||
		value < 1 || value > 5 || math.Trunc(value*2) != value*2 {
		return 0, false
	}
	return value, true
}

func parseRatingList(raw string) ([]float64, int) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, CodeOK
	}
	values := make([]float64, 0, 4)
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		value, ok := parsePersonalRating(part)
		if !ok {
			return nil, CodeInvalidParam
		}
		values = append(values, value)
	}
	return values, CodeOK
}

// ratingFilter 是个人星级筛选条件；一旦启用，未评分条目会被排除。
type ratingFilter struct {
	exact []float64
	min   *float64
	max   *float64
}

func (f ratingFilter) active() bool {
	return len(f.exact) > 0 || f.min != nil || f.max != nil
}

func (f ratingFilter) matches(rating *float64) bool {
	if !f.active() {
		return true
	}
	if rating == nil {
		return false
	}
	value := *rating
	if len(f.exact) > 0 {
		found := false
		for _, candidate := range f.exact {
			if candidate == value {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if f.min != nil && value < *f.min {
		return false
	}
	if f.max != nil && value > *f.max {
		return false
	}
	return true
}

func parseRatingFilter(query url.Values) (ratingFilter, int) {
	var filter ratingFilter
	exact, code := parseRatingList(query.Get("rating"))
	if code != CodeOK {
		return filter, code
	}
	filter.exact = exact
	if raw := strings.TrimSpace(query.Get("min_rating")); raw != "" {
		value, ok := parsePersonalRating(raw)
		if !ok {
			return filter, CodeInvalidParam
		}
		filter.min = &value
	}
	if raw := strings.TrimSpace(query.Get("max_rating")); raw != "" {
		value, ok := parsePersonalRating(raw)
		if !ok {
			return filter, CodeInvalidParam
		}
		filter.max = &value
	}
	if filter.min != nil && filter.max != nil && *filter.min > *filter.max {
		return filter, CodeInvalidParam
	}
	return filter, CodeOK
}

// parseWeightOverride 解析请求级权重覆盖（0–1）。
func parseWeightOverride(raw string) (float64, int) {
	value, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0, CodeInvalidParam
	}
	if value < 0 || value > 1 {
		return 0, CodeOutOfRange
	}
	return value, CodeOK
}

// personalRatings 返回某用户已评分的条目及其星级。
func (s *Server) personalRatings(r *http.Request, userID string) (map[string]float64, error) {
	data, err := s.users.AllUserData(r.Context(), userID)
	if err != nil {
		return nil, err
	}
	ratings := make(map[string]float64, len(data))
	for itemID, value := range data {
		if value.Rating != nil {
			ratings[itemID] = *value.Rating
		}
	}
	return ratings, nil
}

func (s *Server) handleNativeRecommendationFeedback(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		respondError(w, CodeInternal)
		return
	}
	limit, code := nativeClampLimit(r.URL.Query().Get("limit"), 50, 1, 200)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	snapshot, err := s.users.RecommendationFeedback(r.Context(), limit)
	if err != nil {
		respondError(w, CodeInternal)
		return
	}
	respondOK(w, snapshot)
}

func (s *Server) handleNativeRecommendationFeedbackRebuild(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		respondError(w, CodeInternal)
		return
	}
	snapshot, err := s.users.RebuildRecommendationFeedback(r.Context())
	if err != nil {
		s.log.Warn("rebuild recommendation feedback failed", "error", err)
		respondError(w, CodeInternal)
		return
	}
	respondOK(w, snapshot)
}

// defaultRecommendationUser 返回请求用户；未提供时使用默认用户。
func defaultRecommendationUser(raw string) string {
	userID := strings.TrimSpace(raw)
	if userID == "" {
		return userstore.DefaultUserID
	}
	return userID
}
