package api

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"net/http"
	"sort"
	"time"

	"vfast/internal/index"
)

const (
	// dailyRecommendationLimit 是今日推荐默认返回的条目数量。
	dailyRecommendationLimit = 16
	// dailyRecommendationWindow 是当天保留的推荐条目数量。
	//
	// 当天的结果固定下来，因此 limit 只决定返回多少条，不会改变当天的名单。
	dailyRecommendationWindow = 32
	// dailyRecommendationPoolSize 是今日推荐的候选池大小。
	//
	// 池子越大，每天轮换时可挑选的范围越宽。
	dailyRecommendationPoolSize = 64
)

// recommendationNow 是推荐接口读取“今天”的时钟；测试可替换。
var recommendationNow = time.Now

// dailyRecommendationCache 是当天缓存下来的推荐内容。
type dailyRecommendationCache struct {
	// Items 是当天的推荐条目，已经排好顺序。
	Items []nativeRecommendationItemView `json:"items"`
	// Seeds 是当天用于聚合口味画像的种子条目。
	Seeds []nativeRecommendationSeedView `json:"seeds"`
}

// handleRecommendationDaily 返回“今日推荐”。
//
// 候选先按口味画像排序，再按日期在候选池里做确定性轮换，因此同一天多次
// 请求得到同一批条目，第二天自动换一批。当天的结果会落盘缓存，即使当天
// 又看了新影片或索引重建，也不会重新洗牌；只有当天看掉的条目会被剔除。
func (s *Server) handleRecommendationDaily(w http.ResponseWriter, r *http.Request, ix *index.Index, context *recommendationContext) {
	day := recommendationNow().Format(time.DateOnly)
	scope := dailyRecommendationScope(context)
	cache, found, err := s.loadDailyRecommendation(r.Context(), context.userID, day, scope)
	if err != nil {
		s.log.Warn("read daily recommendation cache failed", "user_id", context.userID, "error", err)
	}
	if !found {
		cache, err = s.buildDailyRecommendation(r, ix, context, day)
		if err != nil {
			respondError(w, CodeInternal)
			return
		}
	}
	s.respondDailyRecommendation(w, ix, context, day, cache)
}

// buildDailyRecommendation 计算当天的推荐并写入缓存。
func (s *Server) buildDailyRecommendation(r *http.Request, ix *index.Index, context *recommendationContext, day string) (dailyRecommendationCache, error) {
	s.recommendationSeeds(ix, context)
	profileKey := recommendationProfileKey(context, "daily="+day)
	pool, err := ix.WithSimilarityWeights(context.weights).Recommend(context.seedInputs, index.RecommendOptions{
		LibraryID:             context.libraryID,
		LibraryIDs:            context.libraryIDs,
		Limit:                 dailyRecommendationPoolSize,
		Exclude:               context.exclude,
		Feedback:              context.feedback,
		ProfileKey:            profileKey,
		MaxPerActor:           context.maxPerActor,
		QualityWeight:         context.qualityWeight,
		FreshnessWeight:       context.freshnessWeight,
		FreshnessHalfLifeDays: context.freshnessHalfLifeDays,
	})
	if err != nil {
		return dailyRecommendationCache{}, fmt.Errorf("rank daily recommendation: %w", err)
	}
	results := dailyRotation(pool.Items, day, dailyRecommendationWindow)
	items := s.recommendationItems(index.RecommendPage{Items: results})
	s.recordRecommendationImpressions(r, items)
	cache := dailyRecommendationCache{Items: items, Seeds: context.seedViews}
	s.saveDailyRecommendation(r.Context(), context.userID, day, dailyRecommendationScope(context), cache)
	return cache, nil
}

// respondDailyRecommendation 输出当天的推荐；已经看掉或被负反馈隐藏的条目会被剔除，
// 命中降权规则的条目稳定沉底而不打乱其它未受影响条目的顺序。
func (s *Server) respondDailyRecommendation(w http.ResponseWriter, ix *index.Index, context *recommendationContext, day string, cache dailyRecommendationCache) {
	items := filterAndAdjustDailyItems(ix, cache.Items, context.exclude, context.feedback)
	indices := paginateEntries(len(items), context.offset, context.limit)
	selected := make([]nativeRecommendationItemView, 0, len(indices))
	for _, position := range indices {
		selected = append(selected, items[position])
	}
	respondOK(w, nativeRecommendationView{
		UserID:    context.userID,
		Mode:      context.mode,
		SeedCount: len(cache.Seeds),
		Seeds:     cache.Seeds,
		Items:     selected,
		Day:       day,
		Total:     len(items),
		Offset:    context.offset,
	})
}

// dailyRotation 在候选池里按日期做确定性轮换，返回当天的推荐列表。
//
// 轮换窗口取池子前 window 条，偏移量由日期决定：同一天恒定返回同一批，
// 第二天自动换一批；池子不足时原样返回。
func dailyRotation(items []index.RecommendResult, day string, window int) []index.RecommendResult {
	if window <= 0 || len(items) == 0 {
		return nil
	}
	size := len(items)
	if size > window {
		size = window
	}
	offset := dailyRotationOffset(day, size)
	rotated := make([]index.RecommendResult, 0, size)
	rotated = append(rotated, items[offset:size]...)
	rotated = append(rotated, items[:offset]...)
	return rotated
}

// dailyRotationOffset 按日期算出候选池的轮换偏移量。
//
// 偏移量由日期字符串的 FNV-1a 哈希决定，因此同一天恒定，第二天不同。
func dailyRotationOffset(day string, window int) int {
	if window <= 0 {
		return 0
	}
	hash := fnv.New64a()
	hash.Write([]byte(day))
	return int(hash.Sum64() % uint64(window))
}

// filterAndAdjustDailyItems 剔除当天已看或被负反馈隐藏的条目，并将命中降权规则的条目稳定沉底。
func filterAndAdjustDailyItems(ix *index.Index, items []nativeRecommendationItemView, exclude map[string]struct{}, feedback index.SimilarFeedback) []nativeRecommendationItemView {
	type dailyEntry struct {
		view    nativeRecommendationItemView
		penalty float64
	}
	entries := make([]dailyEntry, 0, len(items))
	hasPenalty := false
	for _, entry := range items {
		if _, ok := exclude[entry.Item.ID]; ok {
			continue
		}
		penalty := 1.0
		if ix != nil {
			if full, ok := ix.Item(entry.Item.ID); ok {
				if feedback.IsHiddenItem(full) {
					continue
				}
				penalty = feedback.PenaltyMultiplier(full)
				if penalty < 1 {
					hasPenalty = true
				}
			}
		}
		entries = append(entries, dailyEntry{view: entry, penalty: penalty})
	}
	if hasPenalty {
		sort.SliceStable(entries, func(i, j int) bool {
			return entries[i].penalty > entries[j].penalty
		})
	}
	kept := make([]nativeRecommendationItemView, 0, len(entries))
	for _, entry := range entries {
		kept = append(kept, entry.view)
	}
	return kept
}

// dailyRecommendationScope 给出当天的缓存范围。
//
// 同一媒体库的结果互相独立，因此媒体库要算进范围里。
func dailyRecommendationScope(context *recommendationContext) string {
	return context.mode + "|" + context.libraryID
}

// loadDailyRecommendation 读取当天缓存的推荐结果。
func (s *Server) loadDailyRecommendation(ctx context.Context, userID, day, scope string) (dailyRecommendationCache, bool, error) {
	if s.users == nil {
		return dailyRecommendationCache{}, false, nil
	}
	raw, found, err := s.users.DailyRecommendation(ctx, userID, day, scope)
	if err != nil || !found {
		return dailyRecommendationCache{}, false, err
	}
	var cache dailyRecommendationCache
	if err := json.Unmarshal(raw, &cache); err != nil {
		return dailyRecommendationCache{}, false, fmt.Errorf("decode daily recommendation cache: %w", err)
	}
	return cache, true, nil
}

// saveDailyRecommendation 缓存当天的推荐结果。
func (s *Server) saveDailyRecommendation(ctx context.Context, userID, day, scope string, cache dailyRecommendationCache) {
	if s.users == nil {
		return
	}
	raw, err := json.Marshal(cache)
	if err != nil {
		s.log.Warn("encode daily recommendation cache failed", "user_id", userID, "error", err)
		return
	}
	if err := s.users.SaveDailyRecommendation(ctx, userID, day, scope, raw); err != nil {
		s.log.Warn("save daily recommendation cache failed", "user_id", userID, "error", err)
	}
}
