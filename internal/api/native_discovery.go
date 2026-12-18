package api

import (
	"maps"
	"net/http"
	"time"

	"vfast/internal/index"
	"vfast/internal/model"
)

type nativeDiscoveryResponse struct {
	UserID     string                         `json:"user_id"`
	LibraryIDs []string                       `json:"library_ids,omitempty"`
	Day        string                         `json:"day"`
	SeedCount  int                            `json:"seed_count"`
	Daily      []nativeRecommendationItemView `json:"daily"`
	Diverse    []nativeRecommendationItemView `json:"diverse"`
	Rewatch    []nativeRecommendationItemView `json:"rewatch"`
	Gems       []nativeRecommendationItemView `json:"gems"`
}

// handleDiscovery 处理 GET /api/v1/discovery。
//
// 权限：read。单次返回跨库去重的四行发现推荐：daily（今日推荐）、diverse（换换口味）、
// rewatch（重温提醒）与 gems（遗珠发现），共用同一份用户画像与负反馈上下文。
func (s *Server) handleDiscovery(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	context, ok := s.recommendationContext(w, r)
	if !ok {
		return
	}
	if r.URL.Query().Get("limit") == "" {
		context.limit = dailyRecommendationLimit
	}
	day := recommendationNow().Format(time.DateOnly)

	// 1. 今日推荐（复用每日缓存与负反馈过滤）。
	dailyCtx := *context
	dailyCtx.mode = recommendationModeDaily
	scope := dailyRecommendationScope(&dailyCtx)
	cache, found, err := s.loadDailyRecommendation(r.Context(), dailyCtx.userID, day, scope)
	if err != nil {
		s.log.Warn("read discovery daily cache failed", "user_id", dailyCtx.userID, "error", err)
	}
	if !found {
		cache, err = s.buildDailyRecommendation(r, ix, &dailyCtx, day)
		if err != nil {
			respondError(w, CodeInternal)
			return
		}
	}
	dailyFiltered := filterAndAdjustDailyItems(ix, cache.Items, context.exclude, context.feedback)
	daily := make([]nativeRecommendationItemView, 0, min(len(dailyFiltered), context.limit))
	seenIDs := make(map[string]struct{}, context.limit*4)
	for _, entry := range dailyFiltered {
		if len(daily) >= context.limit {
			break
		}
		daily = append(daily, entry)
		seenIDs[entry.Item.ID] = struct{}{}
	}

	// 种子画像（供 diverse 与 seed_count 使用）。
	if len(dailyCtx.seedInputs) > 0 {
		context.seedInputs = dailyCtx.seedInputs
		context.seedViews = dailyCtx.seedViews
	} else {
		s.recommendationSeeds(ix, context)
	}
	seedCount := len(context.seedViews)
	if seedCount == 0 {
		seedCount = len(cache.Seeds)
	}

	// 2. 换换口味（排除已出现在今日推荐里的条目）。
	diverseExclude := make(map[string]struct{}, len(context.exclude)+len(seenIDs))
	maps.Copy(diverseExclude, context.exclude)
	maps.Copy(diverseExclude, seenIDs)
	diverseCtx := *context
	diverseCtx.mode = recommendationModeDiverse
	diverseCtx.exclude = diverseExclude
	diverseProfileKey := recommendationProfileKey(&diverseCtx, "discovery-diverse")
	diversePage, err := ix.WithSimilarityWeights(context.weights).Recommend(context.seedInputs, index.RecommendOptions{
		LibraryID:             context.libraryID,
		LibraryIDs:            context.libraryIDs,
		Limit:                 context.limit,
		Exclude:               diverseExclude,
		Feedback:              context.feedback,
		ProfileKey:            diverseProfileKey,
		Diverse:               true,
		MaxPerActor:           context.maxPerActor,
		QualityWeight:         context.qualityWeight,
		FreshnessWeight:       context.freshnessWeight,
		FreshnessHalfLifeDays: context.freshnessHalfLifeDays,
	})
	if err != nil {
		respondError(w, CodeInternal)
		return
	}
	diverse := s.recommendationItems(diversePage)
	s.recordRecommendationImpressions(r, diverse)
	for _, entry := range diverse {
		seenIDs[entry.Item.ID] = struct{}{}
	}

	// 3. 重温提醒。
	rewatchAll := s.computeRecommendationRewatch(ix, context, seenIDs)
	rewatch := make([]nativeRecommendationItemView, 0, min(len(rewatchAll), context.limit))
	for _, entry := range rewatchAll {
		if len(rewatch) >= context.limit {
			break
		}
		rewatch = append(rewatch, entry)
		seenIDs[entry.Item.ID] = struct{}{}
	}

	// 4. 遗珠发现（排除前三行已出现的条目）。
	gemsAll := s.computeRecommendationGems(ix, context, seenIDs)
	gems := make([]nativeRecommendationItemView, 0, min(len(gemsAll), context.limit))
	for _, entry := range gemsAll {
		if len(gems) >= context.limit {
			break
		}
		gems = append(gems, entry)
	}

	enrichDiscoveryRow(s, r, context.userID, context.userData, daily)
	enrichDiscoveryRow(s, r, context.userID, context.userData, diverse)
	enrichDiscoveryRow(s, r, context.userID, context.userData, rewatch)
	enrichDiscoveryRow(s, r, context.userID, context.userData, gems)

	respondOK(w, nativeDiscoveryResponse{
		UserID:     context.userID,
		LibraryIDs: context.libraryIDs,
		Day:        day,
		SeedCount:  seedCount,
		Daily:      daily,
		Diverse:    diverse,
		Rewatch:    rewatch,
		Gems:       gems,
	})
}

func enrichDiscoveryRow(
	s *Server,
	r *http.Request,
	userID string,
	userData map[string]model.UserData,
	row []nativeRecommendationItemView,
) {
	for i := range row {
		canDelete := s.nativeCanDelete(r, row[i].Item.Item)
		row[i].Item.CanDelete = &canDelete
		if userID != "" {
			row[i].Item.UserData = nativeUserDataOrDefault(userData, userID, row[i].Item.ID)
		}
	}
}
