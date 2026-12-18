package api

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"vfast/internal/index"
	"vfast/internal/model"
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

// 推荐模式。
const (
	// recommendationModeMatch 按口味画像推荐同口味内容。
	recommendationModeMatch = "match"
	// recommendationModeDiverse 按与画像的距离推荐，用于换换口味。
	recommendationModeDiverse = "diverse"
	// recommendationModeRewatch 推荐已看完且评分高的内容。
	recommendationModeRewatch = "rewatch"
	// recommendationModeWatchlist 列出收藏里没看完的内容。
	recommendationModeWatchlist = "watchlist"
	// recommendationModeDaily 今日推荐：按日期确定性轮换，一天之内结果不变。
	recommendationModeDaily = "daily"
	// recommendationModeGems 遗珠发现：未看过的高口碑、收藏演员作品与沉淀老片。
	recommendationModeGems = "gems"
)

// nativeRecommendationSeedView 是参与口味画像的一个种子条目。
type nativeRecommendationSeedView struct {
	Item   itemView `json:"item"`
	Rating *float64 `json:"rating,omitempty"`
	// Weight 是该种子在口味画像里的权重。
	Weight float64 `json:"weight"`
	// Source 是种子的来源：watched、favorite 或 both。
	Source string `json:"source"`
}

// nativeRecommendationItemView 是推荐列表里的一条候选。
type nativeRecommendationItemView struct {
	Item itemView `json:"item"`
	// Recommendation 是播放归因对象；重温与待看完模式没有来源条目，因此省略。
	Recommendation *model.Recommendation `json:"recommendation,omitempty"`
	// Score 是候选集内归一化后的综合得分。
	Score float64 `json:"score"`
	// VisualScore/RhythmScore/AudioScore 是零模型内容通道得分。
	VisualScore float64 `json:"visual_score"`
	RhythmScore float64 `json:"rhythm_score"`
	AudioScore  float64 `json:"audio_score"`
	// TagScore/GenreScore/CastScore 是元数据回退通道得分。
	TagScore   float64 `json:"tag_score"`
	GenreScore float64 `json:"genre_score"`
	CastScore  float64 `json:"cast_score"`
	// RatingScore 是当前用户个人星级通道得分，未评分时为中性 0.5。
	RatingScore float64 `json:"rating_score"`
	// FeedbackScore 是推荐归因离线统计的接受率通道得分。
	FeedbackScore float64 `json:"feedback_score"`
	// SeedMatches 是与该候选口味重合的种子数量。
	SeedMatches int `json:"seed_matches"`
	// Reasons 是人类可读的推荐原因，最多保留四条。
	Reasons []string `json:"reasons,omitempty"`
}

// nativeRecommendationView 是按观看画像给出的推荐列表响应。
type nativeRecommendationView struct {
	UserID string `json:"user_id"`
	// Mode 是本次请求的推荐模式。
	Mode string `json:"mode"`
	// SeedCount 是参与口味画像的种子数量。
	SeedCount int `json:"seed_count"`
	// Seeds 是参与口味画像的种子条目。
	Seeds []nativeRecommendationSeedView `json:"seeds"`
	// Items 是按综合得分降序排列的候选。
	Items []nativeRecommendationItemView `json:"items"`
	// NextCursor 是下一页游标；没有更多结果时省略。
	NextCursor string `json:"next_cursor,omitempty"`
	// Day 是今日推荐模式下的服务日期（YYYY-MM-DD）；其它模式省略。
	Day string `json:"day,omitempty"`
	// Total 是重温、待看完与今日推荐模式的命中总数；其它模式省略。
	Total int `json:"total,omitempty"`
	// Offset 是重温、待看完与今日推荐模式的偏移量；其它模式省略。
	Offset int `json:"offset,omitempty"`
}

// nativeItemRecommendationView 是按单个条目给出的推荐列表响应。
type nativeItemRecommendationView struct {
	Item itemView `json:"item"`
	// Items 是按综合得分降序排列的同类候选。
	Items []nativeRecommendationItemView `json:"items"`
	// NextCursor 是下一页游标；没有更多结果时省略。
	NextCursor string `json:"next_cursor,omitempty"`
}

// recommendationSeed 是参与口味画像的种子条目。
type recommendationSeed struct {
	item   model.Item
	rating *float64
	weight float64
	source string
}

// recommendationContext 汇总两个推荐接口共用的请求参数与用户上下文。
type recommendationContext struct {
	userID     string
	libraryID  string
	libraryIDs []string
	librarySet map[string]struct{}
	limit      int
	seedLimit  int
	cursor     string
	weights    index.SimilarityWeights
	feedback   index.SimilarFeedback
	dislikes   []userstore.RecommendationDislike
	exclude    map[string]struct{}
	userData   map[string]model.UserData
	seedInputs []index.RecommendSeed
	seedViews  []nativeRecommendationSeedView
	// mode 是推荐模式：match、diverse、rewatch 或 watchlist。
	mode string
	// qualityWeight 是社区评分的附加权重。
	qualityWeight float64
	// freshnessWeight 是新鲜度的附加权重。
	freshnessWeight float64
	// freshnessHalfLifeDays 是新鲜度半衰期天数。
	freshnessHalfLifeDays int
	// maxPerActor 是单页内同一演员最多出现的次数。
	maxPerActor int
	// minRating 是重温模式的评分下限。
	minRating float64
	// offset 是重温、待看完、今日推荐与遗珠模式的偏移量。
	offset int
	// shuffleSeed 是遗珠发现的可选确定性扰动种子，用于“换一批”。
	shuffleSeed int64
}

// recommendationContext 解析推荐接口的公共参数。
//
// user_id 决定读取谁的观看数据；library_id 限制候选媒体库；limit 与
// seed_limit 限制返回条数与种子数量；include_watched=true 时已看条目也可
// 作为候选；rating_weight、feedback_weight 单次覆盖通道权重。
// limit 的默认值随模式变化：今日推荐默认 16 条，其它模式默认 20 条。
// 参数非法时直接写回错误响应并返回 false。
func (s *Server) recommendationContext(w http.ResponseWriter, r *http.Request) (*recommendationContext, bool) {
	query := r.URL.Query()
	mode := strings.TrimSpace(query.Get("mode"))
	if mode == "" {
		mode = recommendationModeMatch
	}
	switch mode {
	case recommendationModeMatch, recommendationModeDiverse, recommendationModeDaily,
		recommendationModeRewatch, recommendationModeWatchlist, recommendationModeGems:
	default:
		respondError(w, CodeInvalidParam)
		return nil, false
	}
	defaultLimit := 20
	if mode == recommendationModeDaily {
		defaultLimit = dailyRecommendationLimit
	}
	limit, code := nativeClampLimit(query.Get("limit"), defaultLimit, 1, 200)
	if code != CodeOK {
		respondError(w, code)
		return nil, false
	}
	seedLimit, code := nativeClampLimit(query.Get("seed_limit"), 50, 1, 200)
	if code != CodeOK {
		respondError(w, code)
		return nil, false
	}
	rawLibraries := strings.TrimSpace(query.Get("library_id"))
	if rawLibraries == "" {
		rawLibraries = strings.TrimSpace(query.Get("library"))
	}
	libraryIDs, librarySet, libCode := s.parseValidatedLibraries(rawLibraries)
	if libCode != CodeOK {
		respondError(w, libCode)
		return nil, false
	}
	libraryID := strings.Join(libraryIDs, ",")
	userID := defaultRecommendationUser(query.Get("user_id"))
	if s.users != nil && !s.dashboardUserExists(r, userID) {
		respondCode(w, CodeInvalidParam, map[string]string{"error": "用户不存在。"})
		return nil, false
	}
	includeWatched := false
	if raw := strings.TrimSpace(query.Get("include_watched")); raw != "" {
		value, err := strconv.ParseBool(raw)
		if err != nil {
			respondError(w, CodeInvalidParam)
			return nil, false
		}
		includeWatched = value
	}
	weights := s.currentSettings().Similarity
	if code := applySimilarityWeightOverrides(query, &weights); code != CodeOK {
		respondError(w, code)
		return nil, false
	}
	qualityWeight := 0.0
	if raw := strings.TrimSpace(query.Get("quality_weight")); raw != "" {
		value, code := parseWeightOverride(raw)
		if code != CodeOK {
			respondError(w, code)
			return nil, false
		}
		qualityWeight = value
	}
	freshnessWeight := 0.0
	if raw := strings.TrimSpace(query.Get("freshness_weight")); raw != "" {
		value, code := parseWeightOverride(raw)
		if code != CodeOK {
			respondError(w, code)
			return nil, false
		}
		freshnessWeight = value
	}
	freshnessHalfLife, code := nativeClampLimit(query.Get("freshness_half_life_days"), 30, 1, 365)
	if code != CodeOK {
		respondError(w, code)
		return nil, false
	}
	maxPerActor, code := nativeClampLimit(query.Get("max_per_actor"), 0, 0, 10)
	if code != CodeOK {
		respondError(w, code)
		return nil, false
	}
	minRating := 4.0
	if raw := strings.TrimSpace(query.Get("min_rating")); raw != "" {
		value, ok := parsePersonalRating(raw)
		if !ok {
			respondError(w, CodeInvalidParam)
			return nil, false
		}
		minRating = value
	}
	offset := 0
	if raw := strings.TrimSpace(query.Get("offset")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 0 {
			respondError(w, CodeInvalidParam)
			return nil, false
		}
		offset = value
	}
	var shuffleSeed int64
	if raw := strings.TrimSpace(query.Get("shuffle_seed")); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			respondError(w, CodeInvalidParam)
			return nil, false
		}
		shuffleSeed = value
	}
	context := &recommendationContext{
		userID:                userID,
		libraryID:             libraryID,
		libraryIDs:            libraryIDs,
		librarySet:            librarySet,
		limit:                 limit,
		seedLimit:             seedLimit,
		cursor:                strings.TrimSpace(query.Get("cursor")),
		weights:               weights,
		userData:              map[string]model.UserData{},
		exclude:               map[string]struct{}{},
		mode:                  mode,
		qualityWeight:         qualityWeight,
		freshnessWeight:       freshnessWeight,
		freshnessHalfLifeDays: freshnessHalfLife,
		maxPerActor:           maxPerActor,
		minRating:             minRating,
		offset:                offset,
		shuffleSeed:           shuffleSeed,
	}
	if s.users == nil {
		return context, true
	}
	userData, err := s.users.AllUserData(r.Context(), userID)
	if err != nil {
		s.log.Warn("read user data for recommendations failed", "user_id", userID, "error", err)
		respondError(w, CodeInternal)
		return nil, false
	}
	context.userData = userData
	for itemID, value := range userData {
		started := value.Played || value.PlaybackPositionTicks > 0 || value.PlayCount > 0
		if started && !includeWatched {
			context.exclude[itemID] = struct{}{}
		}
	}
	if weights.Rating > 0 {
		ratings := make(map[string]float64, len(userData))
		for itemID, value := range userData {
			if value.Rating != nil {
				ratings[itemID] = *value.Rating
			}
		}
		context.feedback.Ratings = ratings
	}
	if weights.Feedback > 0 {
		acceptance, err := s.users.RecommendationAcceptance(r.Context())
		if err != nil {
			s.log.Warn("read recommendation acceptance failed", "error", err)
			respondError(w, CodeInternal)
			return nil, false
		}
		context.feedback.Acceptance = acceptance
	}
	dislikes, err := s.users.ListRecommendationDislikes(r.Context(), userID, "")
	if err != nil {
		s.log.Warn("read recommendation dislikes failed", "user_id", userID, "error", err)
		respondError(w, CodeInternal)
		return nil, false
	}
	context.dislikes = dislikes
	applyDislikesToFeedback(dislikes, &context.feedback, context.exclude)
	return context, true
}

// recommendationSeeds 从用户数据里挑出口味画像的种子条目。
//
// 基础权重：最爱（收藏）为 1，已看完为 0.6；同时命中两者时取收藏的 1。
// 个人评分再按 (rating-1)/4 折算到 0.5–1 的系数，与基础权重相乘。
// 种子按权重与最近观看时间排序，超出 seed_limit 的部分不参与。
func (s *Server) recommendationSeeds(ix *index.Index, context *recommendationContext) {
	seeds := make([]recommendationSeed, 0, len(context.userData))
	for itemID, value := range context.userData {
		watched := value.Played
		favorite := value.IsFavorite
		if !watched && !favorite {
			continue
		}
		item, ok := ix.Item(itemID)
		if !ok || item.IsTVContainer() {
			continue
		}
		weight := 0.6
		source := "watched"
		if favorite {
			weight = 1
			source = "favorite"
		}
		if favorite && watched {
			source = "both"
		}
		if value.Rating != nil {
			rating := *value.Rating
			if rating < 1 {
				rating = 1
			}
			if rating > 5 {
				rating = 5
			}
			weight *= 0.5 + 0.5*(rating-1)/4
		}
		seeds = append(seeds, recommendationSeed{
			item:   item,
			rating: value.Rating,
			weight: weight,
			source: source,
		})
	}
	sort.SliceStable(seeds, func(i, j int) bool {
		if seeds[i].weight != seeds[j].weight {
			return seeds[i].weight > seeds[j].weight
		}
		if seeds[i].item.ID != seeds[j].item.ID {
			return seeds[i].item.ID < seeds[j].item.ID
		}
		return false
	})
	if context.seedLimit > 0 && len(seeds) > context.seedLimit {
		seeds = seeds[:context.seedLimit]
	}
	context.seedInputs = make([]index.RecommendSeed, 0, len(seeds))
	context.seedViews = make([]nativeRecommendationSeedView, 0, len(seeds))
	for _, seed := range seeds {
		context.seedInputs = append(context.seedInputs, index.RecommendSeed{
			ItemID: seed.item.ID, Weight: seed.weight,
		})
		context.seedViews = append(context.seedViews, nativeRecommendationSeedView{
			Item:   viewItem(seed.item),
			Rating: seed.rating,
			Weight: seed.weight,
			Source: seed.source,
		})
	}
}

// recommendationProfileKey 计算本次推荐的口味画像标识。
//
// 画像标识参与游标校验：用户、种子、排除集合或权重变化后，旧游标立即失效。
func recommendationProfileKey(context *recommendationContext, extra ...string) string {
	parts := make([]string, 0, len(extra)+4)
	parts = append(parts, extra...)
	parts = append(parts,
		"user="+context.userID,
		"library="+context.libraryID,
		"mode="+context.mode,
		"exclude="+recommendationExcludeKey(context.exclude),
		"dislikes="+recommendationDislikesKey(context.dislikes),
		"weights="+recommendationWeightKey(context.weights),
		"quality="+strconv.FormatFloat(context.qualityWeight, 'f', 4, 64),
		"freshness="+strconv.FormatFloat(context.freshnessWeight, 'f', 4, 64)+
			"/"+strconv.Itoa(context.freshnessHalfLifeDays),
		"actors="+strconv.Itoa(context.maxPerActor),
	)
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

// recommendationExcludeKey 计算排除集合的指纹。
func recommendationExcludeKey(exclude map[string]struct{}) string {
	if len(exclude) == 0 {
		return "none"
	}
	ids := make([]string, 0, len(exclude))
	for id := range exclude {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	sum := sha256.Sum256([]byte(strings.Join(ids, "\x00")))
	return hex.EncodeToString(sum[:8])
}

// recommendationWeightKey 计算通道权重的指纹。
func recommendationWeightKey(weights index.SimilarityWeights) string {
	return fmt.Sprintf("%.4f/%.4f/%.4f/%.4f/%.4f/%.4f/%.4f/%.4f/%.4f/%.4f",
		weights.Visual, weights.Rhythm, weights.Audio, weights.Tag, weights.Genre,
		weights.Cast, weights.SeriesStudio, weights.Quality, weights.Rating, weights.Feedback)
}

// recommendationItems 把推荐结果转换成响应条目。
//
// 每条候选都带一个推荐来源条目，用于播放归因。
func (s *Server) recommendationItems(page index.RecommendPage) []nativeRecommendationItemView {
	items := make([]nativeRecommendationItemView, 0, len(page.Items))
	recommendationID := rand.Text()
	for rank, result := range page.Items {
		sourceItemID := result.TopSeedID
		items = append(items, nativeRecommendationItemView{
			Item: viewItem(result.Item),
			Recommendation: &model.Recommendation{
				ID: recommendationID, SourceItemID: sourceItemID, ItemID: result.Item.ID, Rank: rank + 1,
			},
			Score:         result.Score,
			VisualScore:   result.VisualScore,
			RhythmScore:   result.RhythmScore,
			AudioScore:    result.AudioScore,
			TagScore:      result.TagScore,
			GenreScore:    result.GenreScore,
			CastScore:     result.CastScore,
			RatingScore:   result.RatingScore,
			FeedbackScore: result.FeedbackScore,
			SeedMatches:   result.SeedMatches,
			Reasons:       result.Reasons,
		})
	}
	return items
}

// recordRecommendationImpressions 按推荐来源分组记录曝光。
func (s *Server) recordRecommendationImpressions(r *http.Request, items []nativeRecommendationItemView) {
	if s.users == nil || len(items) == 0 || r.URL.Query().Get("track") == "false" {
		return
	}
	impressions := map[string][]string{}
	for _, item := range items {
		source := item.Recommendation.SourceItemID
		if source == "" {
			continue
		}
		impressions[source] = append(impressions[source], item.Recommendation.ItemID)
	}
	for source, itemIDs := range impressions {
		if err := s.users.RecordImpressions(r.Context(), source, itemIDs); err != nil {
			s.log.Warn("record recommendation impressions failed", "error", err)
		}
	}
}

// handleNativeRecommendations 处理 GET /api/v1/recommendations。
//
// 权限：read。以该用户已看完与收藏的影片为种子聚合口味画像，按运行设置里的
// 相似度权重给未看条目排序并分页返回。user_id 决定读取谁的观看记录；
// library_id 限制候选媒体库；seed_limit 限制参与画像的种子数量；
// limit 限制单页条数，cursor 翻页。用户不存在返回 1001，媒体库不存在返回
// 1700，limit、seed_limit 或游标非法返回 1001 或 1006。
func (s *Server) handleNativeRecommendations(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	context, ok := s.recommendationContext(w, r)
	if !ok {
		return
	}
	switch context.mode {
	case recommendationModeRewatch:
		s.handleRecommendationRewatch(w, ix, context)
		return
	case recommendationModeWatchlist:
		s.handleRecommendationWatchlist(w, ix, context)
		return
	case recommendationModeDaily:
		s.handleRecommendationDaily(w, r, ix, context)
		return
	case recommendationModeGems:
		s.handleRecommendationGems(w, ix, context)
		return
	}
	s.recommendationSeeds(ix, context)
	profileKey := recommendationProfileKey(context, "profile")
	page, err := ix.WithSimilarityWeights(context.weights).Recommend(context.seedInputs, index.RecommendOptions{
		LibraryID:             context.libraryID,
		LibraryIDs:            context.libraryIDs,
		Limit:                 context.limit,
		Exclude:               context.exclude,
		Feedback:              context.feedback,
		Cursor:                context.cursor,
		ProfileKey:            profileKey,
		Diverse:               context.mode == recommendationModeDiverse,
		MaxPerActor:           context.maxPerActor,
		QualityWeight:         context.qualityWeight,
		FreshnessWeight:       context.freshnessWeight,
		FreshnessHalfLifeDays: context.freshnessHalfLifeDays,
	})
	if err != nil {
		respondError(w, CodeInvalidCursor)
		return
	}
	items := s.recommendationItems(page)
	s.recordRecommendationImpressions(r, items)
	respondOK(w, nativeRecommendationView{
		UserID:     context.userID,
		Mode:       context.mode,
		SeedCount:  len(context.seedViews),
		Seeds:      context.seedViews,
		Items:      items,
		NextCursor: page.NextCursor,
	})
}

func (c *recommendationContext) matchesLibrary(libraryID string) bool {
	if len(c.librarySet) == 0 {
		return true
	}
	_, ok := c.librarySet[libraryID]
	return ok
}

func (s *Server) computeRecommendationRewatch(ix *index.Index, context *recommendationContext, extraExclude map[string]struct{}) []nativeRecommendationItemView {
	type entry struct {
		item      model.Item
		score     float64
		sortScore float64
		date      string
	}
	entries := make([]entry, 0, len(context.userData))
	for itemID, value := range context.userData {
		if !value.Played {
			continue
		}
		if extraExclude != nil {
			if _, skip := extraExclude[itemID]; skip {
				continue
			}
		}
		item, ok := ix.Item(itemID)
		if !ok || item.IsTVContainer() {
			continue
		}
		if !context.matchesLibrary(item.LibraryID) {
			continue
		}
		if context.feedback.IsHiddenItem(item) {
			continue
		}
		score := 0.0
		if value.Rating != nil {
			score = *value.Rating
		} else if item.CommunityRating > 0 {
			score = item.CommunityRating / 2
		}
		if score < context.minRating {
			continue
		}
		sortScore := score * context.feedback.PenaltyMultiplier(item)
		entries = append(entries, entry{item: item, score: score, sortScore: sortScore, date: value.LastPlayedDate})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].sortScore != entries[j].sortScore {
			return entries[i].sortScore > entries[j].sortScore
		}
		if entries[i].score != entries[j].score {
			return entries[i].score > entries[j].score
		}
		if entries[i].date != entries[j].date {
			return entries[i].date < entries[j].date
		}
		return entries[i].item.ID < entries[j].item.ID
	})
	items := make([]nativeRecommendationItemView, 0, len(entries))
	for _, value := range entries {
		items = append(items, nativeRecommendationItemView{
			Item:  viewItem(value.item),
			Score: roundRecommendationScore(value.score / 5),
			Reasons: []string{
				"重温提醒: 评分 " + strconv.FormatFloat(value.score, 'f', 1, 64),
			},
		})
	}
	return items
}

// handleRecommendationRewatch 返回已看完且评分高的条目，供重温提醒使用。
//
// 评分优先取个人星级，没有个人星级时用社区评分折算到 1–5；低于 min_rating
// 的条目不返回。列表按评分降序，最久没看的排在前面。
func (s *Server) handleRecommendationRewatch(w http.ResponseWriter, ix *index.Index, context *recommendationContext) {
	all := s.computeRecommendationRewatch(ix, context, nil)
	total := len(all)
	items := make([]nativeRecommendationItemView, 0, context.limit)
	for _, value := range paginateEntries(total, context.offset, context.limit) {
		items = append(items, all[value])
	}
	respondOK(w, nativeRecommendationView{
		UserID: context.userID,
		Mode:   context.mode,
		Items:  items,
		Total:  total,
		Offset: context.offset,
	})
}

func (s *Server) computeRecommendationGems(ix *index.Index, context *recommendationContext, extraExclude map[string]struct{}) []nativeRecommendationItemView {
	favActors := make(map[string]string)
	ix.ForEachPerson(func(person *model.Person) bool {
		if context.userData[person.ID].IsFavorite {
			favActors[person.ID] = person.Name
		}
		return true
	})

	classicYearCutoff := time.Now().Year() - 3
	type gemEntry struct {
		item      model.Item
		score     float64
		effective float64
		reasons   []string
	}
	entries := make([]gemEntry, 0)
	ix.ForEachMatch(index.Query{
		LibraryIDs: context.libraryIDs,
		Types:      []string{model.TypeMovie},
	}, func(item *model.Item) bool {
		if item.Type != model.TypeMovie {
			return true
		}
		if _, excluded := context.exclude[item.ID]; excluded {
			return true
		}
		if extraExclude != nil {
			if _, excluded := extraExclude[item.ID]; excluded {
				return true
			}
		}
		if context.userData[item.ID].IsFavorite {
			return true
		}
		if context.feedback.IsHiddenItem(*item) {
			return true
		}

		score := 0.0
		reasons := make([]string, 0, 3)
		for _, credit := range item.People {
			if !strings.EqualFold(strings.TrimSpace(credit.Type), model.RoleActor) {
				continue
			}
			if name, ok := favActors[credit.PersonID]; ok {
				score += 0.45
				if name == "" {
					name = credit.Name
				}
				if name != "" {
					reasons = append(reasons, "收藏演员: "+name)
				}
				break
			}
		}
		if item.CommunityRating >= 7.0 {
			bonus := (item.CommunityRating - 6.0) * 0.11
			if bonus > 0.45 {
				bonus = 0.45
			}
			score += bonus
			reasons = append(reasons, "高口碑: "+strconv.FormatFloat(item.CommunityRating, 'f', 1, 64))
		}
		if item.ProductionYear > 0 && item.ProductionYear <= classicYearCutoff {
			score += 0.12
			reasons = append(reasons, "经典沉淀: "+strconv.Itoa(item.ProductionYear))
		}
		if score <= 0.25 {
			return true
		}
		score *= context.feedback.PenaltyMultiplier(*item)
		if score > 1 {
			score = 1
		}
		if len(reasons) == 0 && len(item.Studios) > 0 && strings.TrimSpace(item.Studios[0]) != "" {
			reasons = append(reasons, "制片方: "+strings.TrimSpace(item.Studios[0]))
		}
		effective := score
		if context.shuffleSeed != 0 {
			effective += gemDeterministicJitter(item.ID, context.shuffleSeed) * 0.05
		}
		entries = append(entries, gemEntry{
			item:      *item,
			score:     score,
			effective: effective,
			reasons:   reasons,
		})
		return true
	})

	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].effective != entries[j].effective {
			return entries[i].effective > entries[j].effective
		}
		if entries[i].score != entries[j].score {
			return entries[i].score > entries[j].score
		}
		if entries[i].item.CommunityRating != entries[j].item.CommunityRating {
			return entries[i].item.CommunityRating > entries[j].item.CommunityRating
		}
		return entries[i].item.ID < entries[j].item.ID
	})

	items := make([]nativeRecommendationItemView, 0, len(entries))
	for _, entry := range entries {
		items = append(items, nativeRecommendationItemView{
			Item:    viewItem(entry.item),
			Score:   roundRecommendationScore(entry.score),
			Reasons: entry.reasons,
		})
	}
	return items
}

// handleRecommendationGems 返回未看过的高口碑、收藏演员参演与沉淀老片，用于“遗珠发现”。
//
// 规则对齐客户端遗珠发现：排除已看/在看/已收藏/已屏蔽条目，按收藏演员（+0.45）、
// 高口碑（>=7.0 最高 +0.45）、沉淀年份（距今 >=3 年 +0.12）合成得分，叠加负反馈
// 降权与可选 shuffle_seed 确定性扰动。
func (s *Server) handleRecommendationGems(w http.ResponseWriter, ix *index.Index, context *recommendationContext) {
	all := s.computeRecommendationGems(ix, context, nil)
	total := len(all)
	items := make([]nativeRecommendationItemView, 0, context.limit)
	for _, idx := range paginateEntries(total, context.offset, context.limit) {
		items = append(items, all[idx])
	}
	respondOK(w, nativeRecommendationView{
		UserID: context.userID,
		Mode:   context.mode,
		Items:  items,
		Total:  total,
		Offset: context.offset,
	})
}

func gemDeterministicJitter(itemID string, seed int64) float64 {
	var hash uint64 = 14695981039346656037
	for i := 0; i < len(itemID); i++ {
		hash ^= uint64(itemID[i])
		hash *= 1099511628211
	}
	bits := uint64(seed)
	for i := 0; i < 8; i++ {
		hash ^= bits & 0xff
		hash *= 1099511628211
		bits >>= 8
	}
	hash ^= hash >> 33
	hash *= 0xff51afd7ed558ccd
	hash ^= hash >> 33
	return float64(hash%10000) / 10000.0
}

// handleRecommendationWatchlist 返回收藏里还没看完的条目。
//
// 列表按观看进度降序，最近更新的排在前面；进度按播放位置与片长估算。
func (s *Server) handleRecommendationWatchlist(w http.ResponseWriter, ix *index.Index, context *recommendationContext) {
	type entry struct {
		item     model.Item
		progress float64
		updated  int64
	}
	entries := make([]entry, 0, len(context.userData))
	for itemID, value := range context.userData {
		if !value.IsFavorite || value.Played {
			continue
		}
		item, ok := ix.Item(itemID)
		if !ok || item.IsTVContainer() {
			continue
		}
		if !context.matchesLibrary(item.LibraryID) {
			continue
		}
		if context.feedback.IsHiddenItem(item) {
			continue
		}
		progress := 0.0
		if item.RuntimeTicks > 0 && value.PlaybackPositionTicks > 0 {
			progress = float64(value.PlaybackPositionTicks) / float64(item.RuntimeTicks)
		}
		if progress > 1 {
			progress = 1
		}
		entries = append(entries, entry{item: item, progress: progress, updated: value.UpdatedAt})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].progress != entries[j].progress {
			return entries[i].progress > entries[j].progress
		}
		if entries[i].updated != entries[j].updated {
			return entries[i].updated > entries[j].updated
		}
		return entries[i].item.ID < entries[j].item.ID
	})
	total := len(entries)
	items := make([]nativeRecommendationItemView, 0, context.limit)
	for _, value := range paginateEntries(len(entries), context.offset, context.limit) {
		item := entries[value].item
		items = append(items, nativeRecommendationItemView{
			Item:  viewItem(item),
			Score: roundRecommendationScore(entries[value].progress),
			Reasons: []string{
				"收藏待看: 进度 " + strconv.FormatFloat(entries[value].progress*100, 'f', 0, 64) + "%",
			},
		})
	}
	respondOK(w, nativeRecommendationView{
		UserID: context.userID,
		Mode:   context.mode,
		Items:  items,
		Total:  total,
		Offset: context.offset,
	})
}

// paginateEntries 返回偏移量之后的条目下标，越界时返回空切片。
func paginateEntries(total, offset, limit int) []int {
	if offset >= total || limit <= 0 {
		return nil
	}
	end := min(offset+limit, total)
	indices := make([]int, 0, end-offset)
	for index := offset; index < end; index++ {
		indices = append(indices, index)
	}
	return indices
}

// roundRecommendationScore 把 0–1 的分数保留四位小数。
//
// 调用方保证分数落在 0–1 之间。
func roundRecommendationScore(value float64) float64 {
	return math.Round(value*10000) / 10000
}

// handleItemRecommendations 处理 GET /api/v1/items/{id}/recommendations。
//
// 权限：read。以该条目为种子聚合同类口味，给未看条目排序并分页返回，
// 用于影片详情页的“猜你喜欢”。user_id 决定排除哪些已看条目与读取谁的星级；
// library_id 限制候选媒体库；limit 限制单页条数，cursor 翻页。
// 条目不存在返回 1200，用户不存在返回 1001，媒体库不存在返回 1700，
// 游标非法返回 1006。
func (s *Server) handleItemRecommendations(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	item, ok := ix.Item(r.PathValue("id"))
	if !ok {
		respondError(w, CodeNotFound)
		return
	}
	context, ok := s.recommendationContext(w, r)
	if !ok {
		return
	}
	profileKey := recommendationProfileKey(context, "item="+item.ID)
	page, err := ix.WithSimilarityWeights(context.weights).Recommend([]index.RecommendSeed{
		{ItemID: item.ID, Weight: 1},
	}, index.RecommendOptions{
		LibraryID:             context.libraryID,
		LibraryIDs:            context.libraryIDs,
		Limit:                 context.limit,
		Exclude:               context.exclude,
		Feedback:              context.feedback,
		Cursor:                context.cursor,
		ProfileKey:            profileKey,
		MaxPerActor:           context.maxPerActor,
		QualityWeight:         context.qualityWeight,
		FreshnessWeight:       context.freshnessWeight,
		FreshnessHalfLifeDays: context.freshnessHalfLifeDays,
	})
	if err != nil {
		respondError(w, CodeInvalidCursor)
		return
	}
	items := s.recommendationItems(page)
	s.recordRecommendationImpressions(r, items)
	respondOK(w, nativeItemRecommendationView{
		Item:       viewItem(item),
		Items:      items,
		NextCursor: page.NextCursor,
	})
}

// nativeSeriesRecommendationView 是同剧集与同系列推荐的响应。
type nativeSeriesRecommendationView struct {
	Item itemView `json:"item"`
	// Series 是条目所属的系列名称。
	Series string `json:"series,omitempty"`
	// Episodes 是同一剧集的其它分集，按季与集号排序。
	Episodes []nativeRecommendationItemView `json:"episodes"`
	// Titles 是同系列的其它作品，按年份与名称排序。
	Titles []nativeRecommendationItemView `json:"titles"`
}

// handleItemSeriesRecommendations 处理 GET /api/v1/items/{id}/series-recommendations。
//
// 权限：read。返回同一剧集的其它分集与同系列的其它作品，用于“看完这部看那部”。
// user_id 决定排除哪些已看与在看的条目；library_id 限制媒体库；
// limit 分别限制两个列表的条数。条目不存在返回 1200，媒体库不存在返回 1700，
// limit 非法返回 1001。
func (s *Server) handleItemSeriesRecommendations(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	item, ok := ix.Item(r.PathValue("id"))
	if !ok {
		respondError(w, CodeNotFound)
		return
	}
	query := r.URL.Query()
	limit, code := nativeClampLimit(query.Get("limit"), 20, 1, 200)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	libraryID := strings.TrimSpace(query.Get("library_id"))
	if libraryID != "" {
		if _, ok := s.libraryByID(libraryID); !ok {
			respondError(w, CodeLibraryNotFound)
			return
		}
	}
	userID := defaultRecommendationUser(query.Get("user_id"))
	includeWatched := false
	if raw := strings.TrimSpace(query.Get("include_watched")); raw != "" {
		value, err := strconv.ParseBool(raw)
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		includeWatched = value
	}
	exclude := map[string]struct{}{}
	if s.users != nil {
		if !s.dashboardUserExists(r, userID) {
			respondCode(w, CodeInvalidParam, map[string]string{"error": "用户不存在。"})
			return
		}
		userData, err := s.users.AllUserData(r.Context(), userID)
		if err != nil {
			s.log.Warn("read user data for series recommendations failed", "user_id", userID, "error", err)
			respondError(w, CodeInternal)
			return
		}
		if !includeWatched {
			for itemID, value := range userData {
				if value.Played || value.PlaybackPositionTicks > 0 || value.PlayCount > 0 {
					exclude[itemID] = struct{}{}
				}
			}
		}
		if dislikes, err := s.users.ListRecommendationDislikes(r.Context(), userID, userstore.DislikeTargetItem); err == nil {
			var tmpFeedback index.SimilarFeedback
			applyDislikesToFeedback(dislikes, &tmpFeedback, exclude)
		}
	}
	result := ix.SeriesItems(item.ID, exclude)
	recommendationID := rand.Text()
	build := func(items []model.Item) []nativeRecommendationItemView {
		out := make([]nativeRecommendationItemView, 0, min(len(items), limit))
		for _, other := range items {
			if libraryID != "" && other.LibraryID != libraryID {
				continue
			}
			if len(out) >= limit {
				break
			}
			out = append(out, nativeRecommendationItemView{
				Item: viewItem(other),
				Recommendation: &model.Recommendation{
					ID: recommendationID, SourceItemID: item.ID, ItemID: other.ID, Rank: len(out) + 1,
				},
				Reasons: []string{"同系列: " + result.Series},
			})
		}
		return out
	}
	respondOK(w, nativeSeriesRecommendationView{
		Item:     viewItem(item),
		Series:   result.Series,
		Episodes: build(result.Episodes),
		Titles:   build(result.Titles),
	})
}
