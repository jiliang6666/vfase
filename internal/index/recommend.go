package index

import (
	"math"
	"sort"
	"strconv"
	"strings"
	"time"

	"vfast/internal/model"
)

// recommendationCursorSort 是推荐列表游标的排序标识。
const recommendationCursorSort = "recommendation"

// RecommendSeed 是参与口味画像的一个种子条目。
type RecommendSeed struct {
	// ItemID 是种子条目 ID。
	ItemID string
	// Weight 是种子权重；小于等于 0 时按 1 处理。
	Weight float64
}

// RecommendOptions 控制推荐列表的候选范围、通道数据与分页位置。
type RecommendOptions struct {
	// LibraryID 限制候选媒体库；为空时在整个索引里挑选。
	LibraryID string
	// LibraryIDs 限制多个候选媒体库；非空时优先于 LibraryID。
	LibraryIDs []string
	// Limit 是单页返回数量上限。
	Limit int
	// Exclude 是从候选中排除的条目 ID，例如已看与在看的条目。
	Exclude map[string]struct{}
	// Feedback 提供个人星级与推荐接受率通道。
	Feedback SimilarFeedback
	// Cursor 是上一页返回的游标；为空表示取第一页。
	Cursor string
	// ProfileKey 标识本次推荐的口味画像，游标必须属于同一画像。
	ProfileKey string
	// Diverse 为 true 时按与画像的距离排序，用于“换换口味”。
	Diverse bool
	// MaxPerActor 是单页内同一演员最多出现的次数；0 表示不限制。
	MaxPerActor int
	// QualityWeight 是社区评分的附加权重。
	QualityWeight float64
	// FreshnessWeight 是新鲜度的附加权重。
	FreshnessWeight float64
	// FreshnessHalfLifeDays 是新鲜度半衰期天数；0 表示使用默认值。
	FreshnessHalfLifeDays int
	// Now 是新鲜度计算的参考时间；零值表示当前时间。
	Now time.Time
}

// RecommendPage 是推荐结果的一页。
type RecommendPage struct {
	Items []RecommendResult `json:"items"`
	// NextCursor 是下一页游标；没有更多结果时为空。
	NextCursor string `json:"next_cursor,omitempty"`
}

// RecommendResult 是一条推荐结果。
type RecommendResult struct {
	Item          model.Item `json:"item"`
	Score         float64    `json:"score"`
	VisualScore   float64    `json:"visual_score"`
	RhythmScore   float64    `json:"rhythm_score"`
	AudioScore    float64    `json:"audio_score"`
	TagScore      float64    `json:"tag_score"`
	GenreScore    float64    `json:"genre_score"`
	CastScore     float64    `json:"cast_score"`
	RatingScore   float64    `json:"rating_score"`
	FeedbackScore float64    `json:"feedback_score"`
	// SeedMatches 是与该候选口味重合的种子数量。
	SeedMatches int `json:"seed_matches"`
	// TopSeedID 是与该候选最接近的种子条目 ID。
	TopSeedID string `json:"top_seed_id,omitempty"`
	// Reasons 是人类可读的推荐原因。
	Reasons []string `json:"reasons,omitempty"`
}

// tasteProfile 是由种子条目聚合出的口味画像。
//
// 标签、题材、演员、系列与工作室都按“出现在多少比例的种子里”记录权重；
// 视觉、节奏与音频特征则是种子向量的加权平均，方向一致时得分最高。
type tasteProfile struct {
	visual    []float32
	rhythm    []float32
	audio     []float32
	tags      map[string]float64
	genres    map[string]float64
	actors    map[string]float64
	series    map[string]float64
	studios   map[string]float64
	tagNorm   float64
	genreNorm float64
}

// Recommend 按种子条目的口味画像给候选条目排序并分页返回。
//
// 候选先按种子画像逐通道打分，再转成候选集内百分位，最后按运行设置里的
// 相似度权重合成总分；这与单条目 /similar 使用同一套权重与归一化。
// 种子本身、已排除条目以及与种子近重复的条目不会出现在结果里。
//
// 游标记录上一页最后一条结果与画像标识；画像、索引版本或游标位置失效时
// 返回 ErrInvalidCursor，调用方应重新从第一页开始。
func (ix *Index) Recommend(seeds []RecommendSeed, options RecommendOptions) (RecommendPage, error) {
	limit := options.Limit
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}
	now := options.Now
	if now.IsZero() {
		now = time.Now()
	}
	cacheKey := recommendCacheKey(seeds, options, now)
	profile, seedOrdinals, ranked, hit := ix.recommendCache.get(cacheKey)
	if !hit {
		profile, seedOrdinals = ix.buildTasteProfile(seeds)
		if profile == nil {
			return RecommendPage{Items: []RecommendResult{}}, nil
		}
		ranked = ix.rankRecommendationCandidates(profile, seedOrdinals, options, now)
		ix.recommendCache.put(cacheKey, profile, seedOrdinals, ranked)
	}

	start := 0
	if options.Cursor != "" {
		payload, err := decodeCursor(options.Cursor)
		if err != nil {
			return RecommendPage{}, ErrInvalidCursor
		}
		if payload.Sort != recommendationCursorSort || payload.Key != options.ProfileKey ||
			payload.Version != ix.version {
			return RecommendPage{}, ErrInvalidCursor
		}
		position := -1
		for index := range ranked {
			if ix.items[ranked[index].ordinal].ID == payload.ID {
				position = index
				break
			}
		}
		if position < 0 {
			return RecommendPage{}, ErrInvalidCursor
		}
		start = position + 1
	}
	if start >= len(ranked) {
		return RecommendPage{Items: []RecommendResult{}}, nil
	}

	end := min(start+limit, len(ranked))
	seedHashes := ix.seedFrameHashes(seedOrdinals)
	results := make([]RecommendResult, 0, end-start)
	actorCounts := map[string]int{}
	position := start
	lastConsumed := ""
	for position < len(ranked) && len(results) < limit {
		candidate := ranked[position]
		position++
		item := ix.items[candidate.ordinal]
		lastConsumed = item.ID
		if ix.duplicateOfSeeds(candidate.ordinal, seedHashes) {
			continue
		}
		if options.MaxPerActor > 0 && !actorCapAllows(ix, item, actorCounts, options.MaxPerActor) {
			continue
		}
		results = append(results, RecommendResult{
			Item:          item,
			Score:         round4(candidate.score),
			VisualScore:   round4(candidate.values[similarityVisual]),
			RhythmScore:   round4(candidate.values[similarityRhythm]),
			AudioScore:    round4(candidate.values[similarityAudio]),
			TagScore:      round4(candidate.values[similarityTag]),
			GenreScore:    round4(candidate.values[similarityGenre]),
			CastScore:     round4(candidate.values[similarityCast]),
			RatingScore:   round4(candidate.values[similarityRating]),
			FeedbackScore: round4(candidate.values[similarityFeedback]),
			SeedMatches:   candidate.seedMatches,
			TopSeedID:     ix.topSeedForCandidate(profile, seedOrdinals, item),
			Reasons:       ix.recommendationReasons(profile, item, candidate.seedMatches),
		})
	}
	page := RecommendPage{Items: results}
	if position < len(ranked) && lastConsumed != "" {
		cursor, err := encodeCursor(cursorPayload{
			Sort:    recommendationCursorSort,
			Key:     options.ProfileKey,
			ID:      lastConsumed,
			Version: ix.version,
		})
		if err != nil {
			return RecommendPage{}, err
		}
		page.NextCursor = cursor
	}
	return page, nil
}

// actorCapAllows 判断候选能否进入当前页。
//
// 同一演员在单页内出现的次数达到上限时跳过该候选，继续用后面的候选补满页面。
func actorCapAllows(ix *Index, item model.Item, counts map[string]int, limit int) bool {
	actors := ix.actorsOf(item)
	if len(actors) == 0 {
		return true
	}
	for _, actor := range actors {
		if counts[actor] >= limit {
			return false
		}
	}
	for _, actor := range actors {
		counts[actor]++
	}
	return true
}

// rankRecommendationCandidates 给全部候选打分并按推荐顺序排序。
func (ix *Index) rankRecommendationCandidates(profile *tasteProfile, seedOrdinals []int, options RecommendOptions, now time.Time) []similarityCandidate {
	cf := ix.compileFeedback(options.Feedback)
	candidates := ix.recommendCandidateOrdinals(seedOrdinals, options, &cf)
	if len(candidates) == 0 {
		return nil
	}
	matches := ix.seedMatchCounts(seedOrdinals)
	scored := make([]similarityCandidate, 0, len(candidates))
	seenActors := make(map[string]struct{})
	for _, ordinal := range candidates {
		item := ix.items[ordinal]
		rawRating := options.Feedback.Ratings[item.ID]
		ratingValue, ratingSet := ratingChannelValue(rawRating)
		acceptance, acceptanceSet := options.Feedback.Acceptance[item.ID]
		candidate := similarityCandidate{
			ordinal:   ordinal,
			rating:    rawRating,
			ratingSet: ratingSet,
			values: [similarityChannelCount]float64{
				similarityVisual:       -2,
				similarityRhythm:       -2,
				similarityAudio:        -2,
				similarityTag:          profileKeyCosine(ix.tagsOfOrdinal(ordinal), profile.tags, ix.tagIDF, ix.tagNorm2[ordinal], profile.tagNorm),
				similarityGenre:        profileKeyCosine(ix.genresOfOrdinal(ordinal), profile.genres, ix.genreIDF, ix.genreNorm2[ordinal], profile.genreNorm),
				similarityCast:         ix.profileCastSimilarityOrdinal(ordinal, item, profile.actors, seenActors),
				similaritySeriesStudio: ix.profileSeriesStudioOrdinal(ordinal, item, profile.series, profile.studios),
				similarityQuality:      qualityScore(item),
				similarityRating:       ratingValue,
				similarityFeedback:     feedbackChannelValue(acceptance, acceptanceSet),
			},
		}
		if slot := ix.featureSlots[ordinal]; slot >= 0 {
			if len(profile.visual) > 0 {
				candidate.values[similarityVisual] = cosineProfile(ix.visualVectors, profile.visual, int(slot))
			}
			if len(profile.rhythm) > 0 {
				candidate.values[similarityRhythm] = cosineProfile(ix.rhythmVectors, profile.rhythm, int(slot))
			}
			if len(profile.audio) > 0 {
				candidate.values[similarityAudio] = cosineProfile(ix.audioVectors, profile.audio, int(slot))
			}
		}
		if ordinal < len(matches) {
			candidate.seedMatches = int(matches[ordinal])
		}
		scored = append(scored, candidate)
	}
	ix.scoreCandidates(scored)
	ix.applyRecommendationAdjustments(scored, options, &cf, now)
	sort.SliceStable(scored, func(i, j int) bool {
		left, right := round4(scored[i].score), round4(scored[j].score)
		if left != right {
			return left > right
		}
		if scored[i].seedMatches != scored[j].seedMatches {
			return scored[i].seedMatches > scored[j].seedMatches
		}
		return ix.items[scored[i].ordinal].ID < ix.items[scored[j].ordinal].ID
	})
	return scored
}

// applyRecommendationAdjustments 叠加口碑与新鲜度权重，并处理“换换口味”排序。
//
// 同口味模式在综合得分上叠加社区评分与新鲜度；换换口味模式改为按与画像的
// 距离排序，再用口碑与新鲜度决定同分时的先后。权重按总和归一，得分始终在
// 0–1 之间。
func (ix *Index) applyRecommendationAdjustments(candidates []similarityCandidate, options RecommendOptions, cf *compiledFeedback, now time.Time) {
	qualityWeight := clamp01(options.QualityWeight)
	freshnessWeight := clamp01(options.FreshnessWeight)
	total := 1 + qualityWeight + freshnessWeight
	if now.IsZero() {
		now = time.Now()
	}
	halfLife := options.FreshnessHalfLifeDays
	if halfLife <= 0 {
		halfLife = defaultFreshnessHalfLifeDays
	}
	nowUnix := now.Unix()
	for index := range candidates {
		candidate := &candidates[index]
		base := candidate.score
		if options.Diverse {
			base = 1 - base
		}
		ordinal := candidate.ordinal
		item := ix.items[ordinal]
		quality := qualityScore(item)
		freshness := ix.freshnessScoreOrdinal(ordinal, item, nowUnix, halfLife)
		score := (base + qualityWeight*quality + freshnessWeight*freshness) / total
		if penalty := cf.penaltyMultiplier(ordinal, &item, ix); penalty < 1 {
			score *= penalty
		}
		candidate.score = score
	}
}

func (ix *Index) freshnessScoreOrdinal(ordinal int, item model.Item, nowUnix int64, halfLifeDays int) float64 {
	if halfLifeDays <= 0 {
		halfLifeDays = defaultFreshnessHalfLifeDays
	}
	var createdUnix int64
	if ordinal >= 0 && ordinal < len(ix.itemCreatedUnix) {
		createdUnix = ix.itemCreatedUnix[ordinal]
	} else {
		createdUnix = itemCreatedUnixSeconds(&item)
	}
	if createdUnix <= 0 {
		return 0
	}
	days := float64(nowUnix-createdUnix) / 86400.0
	if days <= 0 {
		return 1
	}
	return math.Pow(0.5, days/float64(halfLifeDays))
}

// defaultFreshnessHalfLifeDays 是新鲜度的默认半衰期天数。
const defaultFreshnessHalfLifeDays = 30

// buildTasteProfile 把种子条目聚合成口味画像，并返回有效种子的 ordinal。
func (ix *Index) buildTasteProfile(seeds []RecommendSeed) (*tasteProfile, []int) {
	profile := &tasteProfile{
		tags:    map[string]float64{},
		genres:  map[string]float64{},
		actors:  map[string]float64{},
		series:  map[string]float64{},
		studios: map[string]float64{},
	}
	ordinals := make([]int, 0, len(seeds))
	weights := make([]float64, 0, len(seeds))
	total := 0.0
	for _, seed := range seeds {
		ordinal, ok := ix.itemIndex[seed.ItemID]
		if !ok || ix.removed.contains(ordinal) {
			continue
		}
		item := ix.items[ordinal]
		if item.IsTVContainer() {
			continue
		}
		weight := seed.Weight
		if weight <= 0 {
			weight = 1
		}
		ordinals = append(ordinals, ordinal)
		weights = append(weights, weight)
		total += weight
	}
	if len(ordinals) == 0 || total <= 0 {
		return nil, nil
	}

	for position, ordinal := range ordinals {
		weight := weights[position]
		item := ix.items[ordinal]
		for _, key := range normalizedKeys(item.Tags) {
			profile.tags[key] += weight
		}
		for _, key := range normalizedKeys(item.Genres) {
			profile.genres[key] += weight
		}
		for _, actor := range ix.actorsOf(item) {
			profile.actors[actor] += weight
		}
		if series := normalizeValue(item.Series); series != "" {
			profile.series[series] += weight
		}
		for _, studio := range item.Studios {
			key := normalizeValue(studio)
			if key == "" {
				continue
			}
			profile.studios[key] += weight
		}
	}
	// 维度权重归一到“出现在多少比例的种子里”，让稀有口味不会压过主要口味。
	for _, values := range []map[string]float64{profile.tags, profile.genres, profile.actors, profile.series, profile.studios} {
		for key, value := range values {
			values[key] = value / total
		}
	}
	profile.tagNorm = profileKeyNorm2(profile.tags, ix.tagIDF)
	profile.genreNorm = profileKeyNorm2(profile.genres, ix.genreIDF)
	profile.visual = ix.buildProfileVector(ix.visualVectors, ordinals, weights)
	profile.rhythm = ix.buildProfileVector(ix.rhythmVectors, ordinals, weights)
	profile.audio = ix.buildProfileVector(ix.audioVectors, ordinals, weights)
	return profile, ordinals
}

// buildProfileVector 用种子向量的加权平均构造画像向量。
//
// 每个种子先归一化再按权重累加，因此方向一致的内容得分最高；长度不一致的
// 历史特征取公共前缀，与单条目相似度的口径一致。
func (ix *Index) buildProfileVector(block featureBlock, ordinals []int, weights []float64) []float32 {
	length := -1
	for _, ordinal := range ordinals {
		slot := ix.featureSlots[ordinal]
		if slot < 0 {
			continue
		}
		size := int(block.lengths[slot])
		if size == 0 {
			continue
		}
		if length < 0 || size < length {
			length = size
		}
	}
	if length <= 0 {
		return nil
	}
	sum := make([]float64, length)
	for position, ordinal := range ordinals {
		slot := ix.featureSlots[ordinal]
		if slot < 0 {
			continue
		}
		vector := block.at(int(slot))
		if len(vector) == 0 {
			continue
		}
		norm := 0.0
		for index := 0; index < length; index++ {
			norm += float64(vector[index]) * float64(vector[index])
		}
		if norm <= 0 {
			continue
		}
		norm = math.Sqrt(norm)
		weight := weights[position]
		for index := 0; index < length; index++ {
			sum[index] += weight * float64(vector[index]) / norm
		}
	}
	total := 0.0
	for _, value := range sum {
		total += value * value
	}
	if total <= 0 {
		return nil
	}
	total = math.Sqrt(total)
	profile := make([]float32, length)
	for index := range sum {
		profile[index] = float32(sum[index] / total)
	}
	return profile
}

// recommendCandidateOrdinals 返回参与推荐的候选条目 ordinal。
func (ix *Index) recommendCandidateOrdinals(seedOrdinals []int, options RecommendOptions, cf *compiledFeedback) []int {
	seeds := make(map[int]struct{}, len(seedOrdinals))
	for _, ordinal := range seedOrdinals {
		seeds[ordinal] = struct{}{}
	}
	var library bitset
	if len(options.LibraryIDs) > 0 {
		for _, id := range options.LibraryIDs {
			bits := ix.libraryBits[id]
			if bits == nil {
				continue
			}
			if library == nil {
				library = bits.clone()
			} else {
				library.union(bits)
			}
		}
		if library == nil {
			return nil
		}
	} else if options.LibraryID != "" {
		library = ix.libraryBits[options.LibraryID]
		if library == nil {
			return nil
		}
	}
	ordinals := make([]int, 0, ix.stats.Items)
	for ordinal := range ix.items {
		if ix.removed.contains(ordinal) {
			continue
		}
		if _, ok := seeds[ordinal]; ok {
			continue
		}
		if library != nil && !library.contains(ordinal) {
			continue
		}
		item := ix.items[ordinal]
		if item.IsTVContainer() {
			continue
		}
		if options.Exclude != nil {
			if _, ok := options.Exclude[item.ID]; ok {
				continue
			}
		}
		if cf != nil && cf.isHidden(ordinal, item) {
			continue
		}
		ordinals = append(ordinals, ordinal)
	}
	return ordinals
}

// seedMatchCounts 利用倒排位图统计每个候选与多少个种子共享题材、标签、演员、系列或工作室。
func (ix *Index) seedMatchCounts(seedOrdinals []int) []int32 {
	counts := make([]int32, len(ix.items))
	if len(seedOrdinals) == 0 || ix.bitWords == 0 {
		return counts
	}
	union := make(bitset, ix.bitWords)
	for _, seedOrdinal := range seedOrdinals {
		clear(union)
		seed := ix.items[seedOrdinal]
		for _, key := range ix.tagsOfOrdinal(seedOrdinal) {
			if posting := ix.tagBits[key]; posting != nil {
				posting.unionInto(union)
			}
		}
		for _, key := range ix.genresOfOrdinal(seedOrdinal) {
			if set := ix.genreBits[key]; set != nil {
				union.union(set)
			}
		}
		for _, actor := range ix.itemActorsNorm[seedOrdinal] {
			if posting := ix.actorBits[actor]; posting != nil {
				posting.unionInto(union)
			}
		}
		if series := normalizeValue(seed.Series); series != "" {
			if set := ix.seriesBits[series]; set != nil {
				union.union(set)
			}
		}
		for _, studio := range seed.Studios {
			if posting := ix.studioBits[normalizeValue(studio)]; posting != nil {
				posting.unionInto(union)
			}
		}
		union.forEach(func(ordinal int) {
			if ordinal < len(counts) {
				counts[ordinal]++
			}
		})
	}
	return counts
}

// topSeedForCandidate 返回与候选口味最接近的种子条目 ID。
//
// 优先返回题材与标签重合度最高的种子；权重相同时取画像里的第一个种子。
func (ix *Index) topSeedForCandidate(profile *tasteProfile, seedOrdinals []int, candidate model.Item) string {
	candidateGenres := normalizedSet(candidate.Genres)
	candidateTags := normalizedSet(candidate.Tags)
	bestID := ix.items[seedOrdinals[0]].ID
	bestScore := -1.0
	for _, ordinal := range seedOrdinals {
		item := ix.items[ordinal]
		score := 0.0
		for key := range candidateGenres {
			if weight, ok := profile.genres[key]; ok && containsNormalized(item.Genres, key) {
				score += weight
			}
		}
		for key := range candidateTags {
			if weight, ok := profile.tags[key]; ok && containsNormalized(item.Tags, key) {
				score += weight
			}
		}
		if score > bestScore {
			bestScore = score
			bestID = item.ID
		}
	}
	return bestID
}

// recommendationReasons 生成候选条目的推荐原因，最多保留四条。
func (ix *Index) recommendationReasons(profile *tasteProfile, item model.Item, matches int) []string {
	reasons := make([]string, 0, 4)
	for _, genre := range ix.topProfileLabels(profile.genres, item.Genres, ix.genreLabels, 2) {
		reasons = append(reasons, "题材: "+genre)
	}
	for _, tag := range ix.topProfileLabels(profile.tags, item.Tags, ix.tagLabels, 2) {
		reasons = append(reasons, "标签: "+tag)
	}
	for _, actor := range ix.sharedProfileActors(profile.actors, item) {
		reasons = append(reasons, "共同演员: "+actor)
	}
	if matches > 0 {
		reasons = append(reasons, "口味匹配已看影片: "+strconv.Itoa(matches))
	}
	if len(reasons) > 4 {
		reasons = reasons[:4]
	}
	return reasons
}

// topProfileLabels 返回与画像重合度最高的维度显示名。
func (ix *Index) topProfileLabels(weights map[string]float64, values []string, labels map[string]string, limit int) []string {
	type entry struct {
		label  string
		weight float64
	}
	entries := make([]entry, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		key := normalizeValue(value)
		if key == "" {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		weight, ok := weights[key]
		if !ok || weight <= 0 {
			continue
		}
		label := strings.TrimSpace(value)
		if mapped, ok := labels[key]; ok && mapped != "" {
			label = mapped
		}
		entries = append(entries, entry{label: label, weight: weight})
	}
	sort.SliceStable(entries, func(i, j int) bool {
		if entries[i].weight != entries[j].weight {
			return entries[i].weight > entries[j].weight
		}
		return entries[i].label < entries[j].label
	})
	if limit > 0 && len(entries) > limit {
		entries = entries[:limit]
	}
	out := make([]string, 0, len(entries))
	for _, value := range entries {
		out = append(out, value.label)
	}
	return out
}

// sharedProfileActors 返回与画像共有演员的显示名。
func (ix *Index) sharedProfileActors(weights map[string]float64, item model.Item) []string {
	names := make([]string, 0, 2)
	seen := make(map[string]struct{})
	for _, ref := range item.People {
		if ref.PersonID == "" || !isActor(ref) {
			continue
		}
		if _, ok := weights[ref.PersonID]; !ok {
			continue
		}
		if _, ok := seen[ref.PersonID]; ok {
			continue
		}
		seen[ref.PersonID] = struct{}{}
		name := ref.PersonID
		if person, ok := ix.Person(ref.PersonID); ok && person.Name != "" {
			name = person.Name
		}
		names = append(names, name)
		if len(names) >= 2 {
			break
		}
	}
	return names
}

// seedFrameHashes 返回种子的采样帧哈希，用于排除已看内容的近重复版本。
func (ix *Index) seedFrameHashes(seedOrdinals []int) [][]uint64 {
	hashes := make([][]uint64, 0, len(seedOrdinals))
	for _, ordinal := range seedOrdinals {
		slot := ix.featureSlots[ordinal]
		if slot < 0 {
			continue
		}
		hashes = append(hashes, ix.frameHashes.at(int(slot)))
	}
	return hashes
}

// duplicateOfSeeds 判断候选是否是某个种子的近重复内容。
func (ix *Index) duplicateOfSeeds(ordinal int, seedHashes [][]uint64) bool {
	slot := ix.featureSlots[ordinal]
	if slot < 0 {
		return false
	}
	candidate := ix.frameHashes.at(int(slot))
	if len(candidate) == 0 {
		return false
	}
	for _, hashes := range seedHashes {
		if duplicate, _ := nearDuplicateHashes(candidate, hashes); duplicate {
			return true
		}
	}
	return false
}

func (ix *Index) profileCastSimilarityOrdinal(ordinal int, item model.Item, weights map[string]float64, seen map[string]struct{}) float64 {
	if len(weights) == 0 {
		return 0
	}
	if ordinal >= 0 && ordinal < len(ix.itemActorsNorm) {
		actors := ix.itemActorsNorm[ordinal]
		if len(actors) == 0 {
			return 0
		}
		score := 0.0
		for _, pid := range actors {
			weight, ok := weights[pid]
			if !ok {
				continue
			}
			frequency := len(ix.actorItems[pid])
			if frequency <= 0 {
				frequency = 1
			}
			score += weight / float64(frequency)
		}
		if score <= 0 {
			return 0
		}
		return 1 - math.Exp(-score)
	}
	return ix.profileCastSimilarity(item, weights, seen)
}

// profileCastSimilarity 计算候选与画像的共同演员得分。
//
// 演员稀有度与画像覆盖度共同决定贡献：只出现在少数种子里的演员影响更小。
func (ix *Index) profileCastSimilarity(item model.Item, weights map[string]float64, seen map[string]struct{}) float64 {
	if len(weights) == 0 {
		return 0
	}
	clear(seen)
	score := 0.0
	for _, ref := range item.People {
		if ref.PersonID == "" || !isActor(ref) {
			continue
		}
		if _, ok := seen[ref.PersonID]; ok {
			continue
		}
		seen[ref.PersonID] = struct{}{}
		weight, ok := weights[ref.PersonID]
		if !ok {
			continue
		}
		frequency := len(ix.actorItems[ref.PersonID])
		if frequency <= 0 {
			frequency = 1
		}
		score += weight / float64(frequency)
	}
	if score <= 0 {
		return 0
	}
	return 1 - math.Exp(-score)
}

func (ix *Index) profileSeriesStudioOrdinal(ordinal int, item model.Item, series map[string]float64, studios map[string]float64) float64 {
	score := 0.0
	if len(series) > 0 {
		key := ""
		if ordinal >= 0 && ordinal < len(ix.itemSeriesNorm) {
			key = ix.itemSeriesNorm[ordinal]
		} else {
			key = normalizeValue(item.Series)
		}
		if key != "" {
			if weight, ok := series[key]; ok {
				score += 0.5 * weight
			}
		}
	}
	if len(studios) > 0 {
		if ordinal >= 0 && ordinal < len(ix.itemStudiosNorm) {
			for _, key := range ix.itemStudiosNorm[ordinal] {
				if weight, ok := studios[key]; ok {
					score += 0.5 * weight
					break
				}
			}
		} else {
			for _, studio := range item.Studios {
				key := normalizeValue(studio)
				if key == "" {
					continue
				}
				if weight, ok := studios[key]; ok {
					score += 0.5 * weight
					break
				}
			}
		}
	}
	return score
}

// profileSeriesStudio 计算候选与画像的同系列、同工作室得分。
func profileSeriesStudio(item model.Item, series map[string]float64, studios map[string]float64) float64 {
	score := 0.0
	if key := normalizeValue(item.Series); key != "" {
		if weight, ok := series[key]; ok {
			score += 0.5 * weight
		}
	}
	for _, studio := range item.Studios {
		key := normalizeValue(studio)
		if key == "" {
			continue
		}
		if weight, ok := studios[key]; ok {
			score += 0.5 * weight
			break
		}
	}
	return score
}

// profileKeyNorm2 计算画像维度键的加权平方范数。
func profileKeyNorm2(weights map[string]float64, idf map[string]float64) float64 {
	norm := 0.0
	for key, weight := range weights {
		value := idf[key]
		if value <= 0 {
			value = 1
		}
		norm += value * value * weight * weight
	}
	return norm
}

// profileKeyCosine 计算候选与画像在标签或题材维度上的 IDF 加权余弦。
func profileKeyCosine(candidateKeys []string, weights map[string]float64, idf map[string]float64, candidateNorm, profileNorm float64) float64 {
	if candidateNorm <= 0 || profileNorm <= 0 {
		return 0
	}
	dot := 0.0
	for _, key := range candidateKeys {
		weight, ok := weights[key]
		if !ok {
			continue
		}
		value := idf[key]
		if value <= 0 {
			value = 1
		}
		dot += value * value * weight
	}
	return dot / math.Sqrt(profileNorm*candidateNorm)
}

// cosineProfile 计算候选特征向量与画像向量的余弦相似度。
//
// 调用方保证画像向量非空且槽位有效；特征槽本身可能没有向量。
func cosineProfile(block featureBlock, profile []float32, slot int) float64 {
	if slot < 0 || slot >= len(block.lengths) {
		return 0
	}
	length := int(block.lengths[slot])
	if length <= 0 {
		return 0
	}
	if len(profile) == length && block.norms[slot] > 0 && len(block.unitValues) > 0 {
		return dotUnit32(profile, block.unitAt(slot))
	}
	vector := block.at(slot)
	size := min(len(profile), len(vector))
	dot, profileNorm, candidateNorm := 0.0, 0.0, 0.0
	for index := 0; index < size; index++ {
		left := float64(profile[index])
		right := float64(vector[index])
		dot += left * right
		profileNorm += left * left
		candidateNorm += right * right
	}
	if profileNorm <= 0 || candidateNorm <= 0 {
		return 0
	}
	return dot / math.Sqrt(profileNorm*candidateNorm)
}

// containsNormalized 判断条目是否包含指定的归一化维度值。
func containsNormalized(values []string, key string) bool {
	for _, value := range values {
		if normalizeValue(value) == key {
			return true
		}
	}
	return false
}
