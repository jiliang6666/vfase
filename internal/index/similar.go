package index

import (
	"cmp"
	"fmt"
	"math"
	"math/bits"
	"slices"
	"sort"
	"strings"

	"vfast/internal/feature"
	"vfast/internal/model"
)

const (
	// similarPrefilterThreshold 是启用候选预过滤的条目数阈值。
	// 小库保持全量扫描，确保结果与历史实现完全一致。
	similarPrefilterThreshold = 5000
	// similarPrefilterMinCandidates 是预过滤结果少于该值时回退全量的下限。
	similarPrefilterMinCandidates = 64
)

const (
	similarityVisual = iota
	similarityRhythm
	similarityAudio
	similarityTag
	similarityGenre
	similarityCast
	similaritySeriesStudio
	similarityQuality
	similarityRating
	similarityFeedback
	similarityChannelCount
)

// SimilarFeedback 携带用户个人星级、推荐接受率与显式负反馈，用于可选排序通道。
type SimilarFeedback struct {
	Ratings          map[string]float64  // itemID -> 1..5，可能为空
	Acceptance       map[string]float64  // itemID -> 0..1，可能为空
	HiddenItems      map[string]struct{} // itemID -> 隐藏
	HiddenPeople     map[string]struct{} // 规范化演员 ID/名称 -> 隐藏
	HiddenTags       map[string]struct{} // 规范化标签 -> 隐藏
	HiddenGenres     map[string]struct{} // 规范化类型 -> 隐藏
	PersonDownweight map[string]float64  // 规范化演员 ID/名称 -> (0,1) 乘数
	TagDownweight    map[string]float64  // 规范化标签 -> (0,1) 乘数
	GenreDownweight  map[string]float64  // 规范化类型 -> (0,1) 乘数
}

const minDislikePenaltyMultiplier = 0.05

// IsHiddenItem 判断条目是否被显式负反馈规则隐藏。
func (f SimilarFeedback) IsHiddenItem(item model.Item) bool {
	if len(f.HiddenItems) > 0 {
		if _, ok := f.HiddenItems[item.ID]; ok {
			return true
		}
	}
	if len(f.HiddenPeople) > 0 {
		for _, ref := range item.People {
			if !isActor(ref) {
				continue
			}
			if key := strings.ToLower(strings.TrimSpace(ref.PersonID)); key != "" {
				if _, ok := f.HiddenPeople[key]; ok {
					return true
				}
			}
			if key := strings.ToLower(strings.TrimSpace(ref.Name)); key != "" {
				if _, ok := f.HiddenPeople[key]; ok {
					return true
				}
			}
		}
	}
	if len(f.HiddenTags) > 0 {
		for _, tag := range item.Tags {
			if key := strings.ToLower(strings.TrimSpace(tag)); key != "" {
				if _, ok := f.HiddenTags[key]; ok {
					return true
				}
			}
		}
	}
	if len(f.HiddenGenres) > 0 {
		for _, genre := range item.Genres {
			if key := strings.ToLower(strings.TrimSpace(genre)); key != "" {
				if _, ok := f.HiddenGenres[key]; ok {
					return true
				}
			}
		}
	}
	return false
}

// PenaltyMultiplier 计算显式降权规则对该条目的综合乘数，无命中时返回 1。
func (f SimilarFeedback) PenaltyMultiplier(item model.Item) float64 {
	if len(f.PersonDownweight) == 0 && len(f.TagDownweight) == 0 && len(f.GenreDownweight) == 0 {
		return 1
	}
	multiplier := 1.0
	if len(f.PersonDownweight) > 0 {
		seen := make(map[string]struct{}, len(item.People))
		for _, ref := range item.People {
			if !isActor(ref) {
				continue
			}
			factor := 1.0
			matchedKey := ""
			if key := strings.ToLower(strings.TrimSpace(ref.PersonID)); key != "" {
				if w, ok := f.PersonDownweight[key]; ok && w > 0 && w < 1 {
					factor = w
					matchedKey = key
				}
			}
			if matchedKey == "" {
				if key := strings.ToLower(strings.TrimSpace(ref.Name)); key != "" {
					if w, ok := f.PersonDownweight[key]; ok && w > 0 && w < 1 {
						factor = w
						matchedKey = key
					}
				}
			}
			if matchedKey != "" {
				if _, dup := seen[matchedKey]; !dup {
					seen[matchedKey] = struct{}{}
					multiplier *= factor
				}
			}
		}
	}
	if len(f.TagDownweight) > 0 {
		seen := make(map[string]struct{}, len(item.Tags))
		for _, tag := range item.Tags {
			key := strings.ToLower(strings.TrimSpace(tag))
			if key == "" {
				continue
			}
			if _, dup := seen[key]; dup {
				continue
			}
			if w, ok := f.TagDownweight[key]; ok && w > 0 && w < 1 {
				seen[key] = struct{}{}
				multiplier *= w
			}
		}
	}
	if len(f.GenreDownweight) > 0 {
		seen := make(map[string]struct{}, len(item.Genres))
		for _, genre := range item.Genres {
			key := strings.ToLower(strings.TrimSpace(genre))
			if key == "" {
				continue
			}
			if _, dup := seen[key]; dup {
				continue
			}
			if w, ok := f.GenreDownweight[key]; ok && w > 0 && w < 1 {
				seen[key] = struct{}{}
				multiplier *= w
			}
		}
	}
	if multiplier < minDislikePenaltyMultiplier {
		return minDislikePenaltyMultiplier
	}
	return multiplier
}

// SimilarResult 是一条带解释的相似条目。
type SimilarResult struct {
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
	Duplicate     bool       `json:"duplicate,omitempty"`
	PhashDistance int        `json:"phash_distance,omitempty"`
	Reasons       []string   `json:"reasons,omitempty"`
}

type similarityCandidate struct {
	ordinal       int
	duplicate     bool
	phashDistance int
	sharedCast    bool
	rating        float64
	ratingSet     bool
	// seedMatches 是候选与多少个推荐种子口味重合；单条目相似度始终为 0。
	seedMatches int
	values      [similarityChannelCount]float64
	score       float64
}

// featureBlock 把一个特征通道按固定 stride 连续存放，供 ordinal 直接索引。
// 同时预存 L2 单位化 float32 向量，使常见定长余弦直接退化为纯点积。
type featureBlock struct {
	stride     int
	lengths    []int32
	norms      []float64
	values     []float32
	unitValues []float32
}

// at 返回指定特征槽的向量。
func (block featureBlock) at(slot int) []float32 {
	if slot < 0 || slot >= len(block.lengths) {
		return nil
	}
	length := int(block.lengths[slot])
	if length <= 0 {
		return nil
	}
	return block.values[slot*block.stride : slot*block.stride+length]
}

// unitAt 返回指定特征槽的 L2 单位化向量。
func (block featureBlock) unitAt(slot int) []float32 {
	if slot < 0 || slot >= len(block.lengths) {
		return nil
	}
	length := int(block.lengths[slot])
	if length <= 0 || len(block.unitValues) == 0 {
		return nil
	}
	return block.unitValues[slot*block.stride : slot*block.stride+length]
}

// phashBlock 把采样帧 pHash 连续存放，offsets 为每个特征槽的区间边界。
type phashBlock struct {
	offsets []int
	hashes  []uint64
}

// Similar 返回与条目最相似的内容。
//
// 特征存在时以视觉、节奏和音频为主；没有特征时仍可用标签、题材和演员
// 给出保守结果。所有通道先转成候选集内百分位，再做加权，避免不同余弦
// 分布直接相加。
func (ix *Index) Similar(itemID string, limit int) []SimilarResult {
	return ix.SimilarInLibraryFiltered(itemID, limit, "", SimilarFeedback{}, nil)
}

// SimilarInLibrary 只在指定媒体库内查找候选；libraryID 为空时搜索整个索引。
func (ix *Index) SimilarInLibrary(itemID string, limit int, libraryID string) []SimilarResult {
	return ix.SimilarInLibraryFiltered(itemID, limit, libraryID, SimilarFeedback{}, nil)
}

// SimilarInLibraryFiltered 在指定媒体库内查找候选，并应用个人反馈与候选白名单。
func (ix *Index) SimilarInLibraryFiltered(itemID string, limit int, libraryID string, feedback SimilarFeedback, allowed map[string]struct{}) []SimilarResult {
	queryOrdinal, ok := ix.itemIndex[itemID]
	if !ok {
		return nil
	}
	item := ix.items[queryOrdinal]
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}

	ordinals, _ := ix.similarCandidateOrdinals(queryOrdinal, limit, libraryID)
	ordinals = ix.filterSimilarOrdinals(ordinals, allowed)
	querySlot := ix.featureSlots[queryOrdinal]
	queryHasFeature := querySlot >= 0
	queryTags := ix.tagsOfOrdinal(queryOrdinal)
	queryGenres := ix.genresOfOrdinal(queryOrdinal)
	queryTagNorm := ix.tagNorm2[queryOrdinal]
	queryGenreNorm := ix.genreNorm2[queryOrdinal]
	queryActors := ix.actorSet(item)
	queryStudios := studioSet(item)
	cf := ix.compileFeedback(feedback)

	candidates := make([]similarityCandidate, 0, len(ordinals))
	seenActors := make(map[string]struct{})
	querySeries := ""
	if queryOrdinal >= 0 && queryOrdinal < len(ix.itemSeriesNorm) {
		querySeries = ix.itemSeriesNorm[queryOrdinal]
	} else {
		querySeries = normalizeValue(item.Series)
	}
	for _, ordinal := range ordinals {
		other := &ix.items[ordinal]
		if cf.isHidden(ordinal, *other) {
			continue
		}
		rawRating := feedback.Ratings[other.ID]
		ratingValue, ratingSet := ratingChannelValue(rawRating)
		acceptance, acceptanceSet := feedback.Acceptance[other.ID]
		feedbackValue := feedbackChannelValue(acceptance, acceptanceSet)
		candidate := similarityCandidate{
			ordinal:   ordinal,
			rating:    rawRating,
			ratingSet: ratingSet,
			values: [similarityChannelCount]float64{
				similarityVisual:       -2,
				similarityRhythm:       -2,
				similarityAudio:        -2,
				similarityTag:          idfCosineForKey(queryTags, ix.tagBits, ix.tagIDF, ordinal, ix.tagNorm2[ordinal], queryTagNorm),
				similarityGenre:        idfCosineForKey(queryGenres, ix.genreBits, ix.genreIDF, ordinal, ix.genreNorm2[ordinal], queryGenreNorm),
				similarityCast:         ix.castSimilarityWithSet(ordinal, *other, queryActors, seenActors),
				similaritySeriesStudio: ix.seriesStudioSimilarityOrdinal(ordinal, querySeries, queryStudios, other),
				similarityQuality:      qualityScore(*other),
				similarityRating:       ratingValue,
				similarityFeedback:     feedbackValue,
			},
		}
		candidate.sharedCast = candidate.values[similarityCast] > 0
		if queryHasFeature {
			if otherSlot := ix.featureSlots[ordinal]; otherSlot >= 0 {
				candidate.values[similarityVisual] = ix.visualVectors.cosineAt(int(querySlot), int(otherSlot))
				candidate.values[similarityRhythm] = ix.rhythmVectors.cosineAt(int(querySlot), int(otherSlot))
				candidate.values[similarityAudio] = ix.audioVectors.cosineAt(int(querySlot), int(otherSlot))
				candidate.duplicate, candidate.phashDistance = nearDuplicateHashes(
					ix.frameHashes.at(int(querySlot)), ix.frameHashes.at(int(otherSlot)))
			}
		}
		candidates = append(candidates, candidate)
	}

	ix.scoreCandidates(candidates)
	for index := range candidates {
		if candidates[index].duplicate {
			candidates[index].score = 1
			continue
		}
		ordinal := candidates[index].ordinal
		if penalty := cf.penaltyMultiplier(ordinal, &ix.items[ordinal], ix); penalty < 1 {
			candidates[index].score *= penalty
		}
	}
	candidates = ix.topKSimilarCandidates(candidates, limit)

	results := make([]SimilarResult, 0, len(candidates))
	for _, candidate := range candidates {
		other := ix.items[candidate.ordinal]
		results = append(results, SimilarResult{
			Item:          other,
			Score:         round4(candidate.score),
			VisualScore:   round4(candidate.values[similarityVisual]),
			RhythmScore:   round4(candidate.values[similarityRhythm]),
			AudioScore:    round4(candidate.values[similarityAudio]),
			TagScore:      round4(candidate.values[similarityTag]),
			GenreScore:    round4(candidate.values[similarityGenre]),
			CastScore:     round4(candidate.values[similarityCast]),
			RatingScore:   round4(candidate.values[similarityRating]),
			FeedbackScore: round4(candidate.values[similarityFeedback]),
			Duplicate:     candidate.duplicate,
			PhashDistance: candidate.phashDistance,
			Reasons:       ix.similarityReasons(item, other, candidate),
		})
	}
	return results
}

// ratingChannelValue 把个人星级映射到 [0,1]，未评分或无效值保持中性。
func ratingChannelValue(value float64) (float64, bool) {
	if value < 1 || value > 5 {
		return 0.5, false
	}
	return clamp01((value - 1) / 4), true
}

// feedbackChannelValue 把推荐接受度映射到 [0,1]，缺失值保持中性。
func feedbackChannelValue(value float64, set bool) float64 {
	if !set {
		return 0.5
	}
	return clamp01(value)
}

// filterSimilarOrdinals 在候选预过滤完成后应用 allowed 白名单。
func (ix *Index) filterSimilarOrdinals(ordinals []int, allowed map[string]struct{}) []int {
	if allowed == nil {
		return ordinals
	}
	filtered := make([]int, 0, len(ordinals))
	for _, ordinal := range ordinals {
		if _, ok := allowed[ix.items[ordinal].ID]; ok {
			filtered = append(filtered, ordinal)
		}
	}
	return filtered
}

// usableFeature 返回与当前条目指纹和算法版本匹配的有效特征。
func (ix *Index) usableFeature(item model.Item) (feature.Feature, bool) {
	value, ok := ix.features[item.ID]
	if !ok || !value.Matches(item) {
		return feature.Feature{}, false
	}
	return value, true
}

// buildSimilarityVectors 把有效特征复制到按 ordinal 索引的连续向量块。
func (ix *Index) buildSimilarityVectors() {
	ix.featureSlots = make([]int32, len(ix.items))
	ix.featureBits = makeBitset(len(ix.items))
	for position := range ix.featureSlots {
		ix.featureSlots[position] = -1
	}
	usable := make([]feature.Feature, 0, len(ix.features))
	for position := range ix.items {
		if ix.removed.contains(position) {
			continue
		}
		value, ok := ix.usableFeature(ix.items[position])
		if !ok {
			continue
		}
		slot := len(usable)
		ix.featureSlots[position] = int32(slot)
		ix.featureBits.set(position)
		usable = append(usable, value)
	}
	ix.visualVectors = buildFeatureBlock(usable, similarityVisual)
	ix.rhythmVectors = buildFeatureBlock(usable, similarityRhythm)
	ix.audioVectors = buildFeatureBlock(usable, similarityAudio)
	ix.frameHashes = buildPhashBlock(usable)
}

// buildFeatureBlock 按固定 stride 复制一个特征通道并预计算完整范数与 L2 单位向量。
func buildFeatureBlock(features []feature.Feature, channel int) featureBlock {
	block := featureBlock{
		lengths: make([]int32, len(features)),
		norms:   make([]float64, len(features)),
	}
	for _, value := range features {
		if length := len(featureChannel(value, channel)); length > block.stride {
			block.stride = length
		}
	}
	block.values = make([]float32, len(features)*block.stride)
	block.unitValues = make([]float32, len(features)*block.stride)
	for slot, value := range features {
		vector := featureChannel(value, channel)
		block.lengths[slot] = int32(len(vector))
		base := slot * block.stride
		copy(block.values[base:], vector)
		norm := 0.0
		for _, entry := range vector {
			norm += float64(entry) * float64(entry)
		}
		block.norms[slot] = norm
		if norm > 0 {
			invNorm := float32(1 / math.Sqrt(norm))
			dst := block.unitValues[base : base+len(vector)]
			for i, entry := range vector {
				dst[i] = entry * invNorm
			}
		}
	}
	return block
}

// featureChannel 返回特征中与候选通道对应的向量。
func featureChannel(value feature.Feature, channel int) []float32 {
	switch channel {
	case similarityVisual:
		return value.Visual
	case similarityRhythm:
		return value.Rhythm
	case similarityAudio:
		return value.Audio
	default:
		return nil
	}
}

// cosineAt 计算两个特征槽的余弦相似度。
//
// 常规特征长度一致，直接使用预计算范数；历史数据长度不一致时退回
// 公共前缀计算，保持与旧实现完全相同的语义。
func (block featureBlock) cosineAt(left, right int) float64 {
	if left < 0 || right < 0 || left >= len(block.lengths) || right >= len(block.lengths) {
		return 0
	}
	leftLength := int(block.lengths[left])
	rightLength := int(block.lengths[right])
	if leftLength == 0 || rightLength == 0 || block.stride == 0 {
		return 0
	}
	if leftLength == rightLength {
		if block.norms[left] <= 0 || block.norms[right] <= 0 {
			return 0
		}
		if len(block.unitValues) > 0 {
			return dotUnit32(
				block.unitValues[left*block.stride:left*block.stride+leftLength],
				block.unitValues[right*block.stride:right*block.stride+leftLength],
			)
		}
	}
	size := min(leftLength, rightLength)
	leftData := block.values[left*block.stride : left*block.stride+size]
	rightData := block.values[right*block.stride : right*block.stride+size]
	dot := 0.0
	for index := range leftData {
		dot += float64(leftData[index]) * float64(rightData[index])
	}
	leftNorm, rightNorm := block.norms[left], block.norms[right]
	if leftLength != rightLength {
		leftNorm, rightNorm = 0, 0
		for index := 0; index < size; index++ {
			leftNorm += float64(leftData[index]) * float64(leftData[index])
			rightNorm += float64(rightData[index]) * float64(rightData[index])
		}
	}
	if leftNorm <= 0 || rightNorm <= 0 {
		return 0
	}
	return dot / math.Sqrt(leftNorm*rightNorm)
}

// buildPhashBlock 把每个有效特征的帧哈希连续存放。
func buildPhashBlock(features []feature.Feature) phashBlock {
	total := 0
	for _, value := range features {
		total += len(value.FramePHash)
	}
	block := phashBlock{
		offsets: make([]int, len(features)+1),
		hashes:  make([]uint64, 0, total),
	}
	for slot, value := range features {
		block.hashes = append(block.hashes, value.FramePHash...)
		block.offsets[slot+1] = len(block.hashes)
	}
	return block
}

// at 返回指定特征槽的帧哈希视图。
func (block phashBlock) at(slot int) []uint64 {
	if slot < 0 || slot+1 >= len(block.offsets) {
		return nil
	}
	return block.hashes[block.offsets[slot]:block.offsets[slot+1]]
}

// similarCandidateOrdinals 返回参与打分的候选 ordinal。
//
// 小库始终全量扫描。大库先用有效特征、共享题材/标签/工作室/系列和
// 共同演员做预过滤；候选少于阈值或没有任何信号时回退全量，避免漏掉
// 只靠视觉或评分质量相近的条目。
func (ix *Index) similarCandidateOrdinals(queryOrdinal, limit int, libraryID string) ([]int, bool) {
	var library bitset
	if libraryID != "" {
		library = ix.libraryBits[libraryID]
		if library == nil {
			return nil, false
		}
	}
	if ix.stats.Items <= similarPrefilterThreshold {
		return ix.similarOrdinals(queryOrdinal, library), false
	}

	query := ix.items[queryOrdinal]
	selected := makeBitset(len(ix.items))
	hasSignal := false
	if ix.featureSlots[queryOrdinal] >= 0 {
		selected.union(ix.featureBits)
		hasSignal = true
	}
	for _, genre := range normalizedKeys(query.Genres) {
		if set := ix.genreBits[genre]; set != nil {
			selected.union(set)
			hasSignal = true
		}
	}
	for _, tag := range normalizedKeys(query.Tags) {
		if posting := ix.tagBits[tag]; posting != nil {
			posting.unionInto(selected)
			hasSignal = true
		}
	}
	for _, studio := range normalizedKeys(query.Studios) {
		if posting := ix.studioBits[studio]; posting != nil {
			posting.unionInto(selected)
			hasSignal = true
		}
	}
	if series := normalizeValue(query.Series); series != "" {
		if set := ix.seriesBits[series]; set != nil {
			selected.union(set)
			hasSignal = true
		}
	}
	for _, actor := range ix.actorsOf(query) {
		if posting := ix.actorBits[actor]; posting != nil {
			posting.unionInto(selected)
			hasSignal = true
		}
	}
	if library != nil {
		selected.intersect(library)
	}
	selected.set(queryOrdinal)
	minCandidates := max(limit*4, similarPrefilterMinCandidates)
	if !hasSignal || selected.count()-1 < minCandidates {
		return ix.similarOrdinals(queryOrdinal, library), false
	}

	return ix.similarOrdinals(queryOrdinal, selected), true
}

// similarOrdinals 按 ordinal 顺序返回所选候选，排除查询条目自身。
func (ix *Index) similarOrdinals(queryOrdinal int, selected bitset) []int {
	if selected != nil {
		ordinals := make([]int, 0, selected.count())
		selected.forEach(func(ordinal int) {
			if ordinal != queryOrdinal && !ix.removed.contains(ordinal) {
				ordinals = append(ordinals, ordinal)
			}
		})
		return ordinals
	}
	ordinals := make([]int, 0, max(0, ix.stats.Items-1))
	for ordinal := range ix.items {
		if ordinal != queryOrdinal && !ix.removed.contains(ordinal) {
			ordinals = append(ordinals, ordinal)
		}
	}
	return ordinals
}

// percentileCandidates 按通道把原始分转换为候选集内百分位（单遍排序+线性扫描，消除二分查找）。
func (ix *Index) percentileCandidates(candidates []similarityCandidate) {
	n := len(candidates)
	if n == 0 {
		return
	}
	if n == 1 {
		for channel := 0; channel < similarityChannelCount; channel++ {
			value := candidates[0].values[channel]
			switch channel {
			case similarityVisual, similarityRhythm, similarityAudio:
				candidates[0].values[channel] = cosineUnit(value)
			case similarityRating, similarityFeedback:
				continue
			default:
				candidates[0].values[channel] = clamp01(value)
			}
		}
		return
	}
	type scoreSlot struct {
		val float64
		idx int
	}
	pairs := make([]scoreSlot, n)
	denom := float64(n - 1)
	for channel := 0; channel < similarityChannelCount; channel++ {
		if channel == similarityRating || channel == similarityFeedback {
			continue
		}
		minV := candidates[0].values[channel]
		maxV := minV
		for i := 0; i < n; i++ {
			v := candidates[i].values[channel]
			pairs[i] = scoreSlot{val: v, idx: i}
			if v < minV {
				minV = v
			} else if v > maxV {
				maxV = v
			}
		}
		if minV == maxV {
			for i := 0; i < n; i++ {
				candidates[i].values[channel] = 0
			}
			continue
		}
		slices.SortFunc(pairs, func(a, b scoreSlot) int {
			return cmp.Compare(a.val, b.val)
		})
		firstPos := 0
		for i := 0; i < n; i++ {
			if i > 0 && pairs[i].val != pairs[i-1].val {
				firstPos = i
			}
			candidates[pairs[i].idx].values[channel] = float64(firstPos) / denom
		}
	}
}

// scoreCandidates 把各通道得分转成候选集内百分位，再按权重合成总分。
//
// 单条目相似度与多种子推荐共用这套打分，保证两条链路的排序口径一致。
func (ix *Index) scoreCandidates(candidates []similarityCandidate) {
	ix.percentileCandidates(candidates)
	for index := range candidates {
		candidate := &candidates[index]
		candidate.score = ix.weights.Visual*candidate.values[similarityVisual] +
			ix.weights.Rhythm*candidate.values[similarityRhythm] +
			ix.weights.Audio*candidate.values[similarityAudio] +
			ix.weights.Tag*candidate.values[similarityTag] +
			ix.weights.Genre*candidate.values[similarityGenre] +
			ix.weights.Cast*candidate.values[similarityCast] +
			ix.weights.SeriesStudio*candidate.values[similaritySeriesStudio] +
			ix.weights.Quality*candidate.values[similarityQuality] +
			ix.weights.Rating*candidate.values[similarityRating] +
			ix.weights.Feedback*candidate.values[similarityFeedback]
	}
}

// similarityReasons 生成候选条目的可读相似原因，最多保留四条。
func (ix *Index) similarityReasons(query, other model.Item, candidate similarityCandidate) []string {
	var reasons []string
	if candidate.duplicate {
		reasons = append(reasons, "近重复帧")
	}
	sharedTags := sharedLabels(query.Tags, other.Tags, 2)
	for _, tag := range sharedTags {
		reasons = append(reasons, "标签: "+tag)
	}
	sharedGenres := sharedLabels(query.Genres, other.Genres, 2)
	for _, genre := range sharedGenres {
		reasons = append(reasons, "题材: "+genre)
	}
	if query.Series != "" && strings.EqualFold(strings.TrimSpace(query.Series), strings.TrimSpace(other.Series)) {
		reasons = append(reasons, "同系列")
	}
	if sharesAny(studioSet(query), studioSet(other)) {
		reasons = append(reasons, "同工作室")
	}
	if candidate.sharedCast {
		reasons = append(reasons, "共同演员")
	}
	if len(reasons) < 4 && candidate.ratingSet {
		reasons = append(reasons, fmt.Sprintf("个人评分: %.1f", candidate.rating))
	}
	if len(reasons) < 4 && candidate.values[similarityFeedback] >= 0.6 {
		reasons = append(reasons, "推荐反馈: 高")
	}
	if len(reasons) > 4 {
		reasons = reasons[:4]
	}
	return reasons
}

// castSimilarity 按共同演员的稀有度累加得分，再做饱和映射。
func (ix *Index) castSimilarity(query, other model.Item) float64 {
	return ix.castSimilarityWithSet(-1, other, ix.actorSet(query), make(map[string]struct{}))
}

func (ix *Index) tagsOfOrdinal(ordinal int) []string {
	if ordinal >= 0 && ordinal < len(ix.itemTagsNorm) {
		return ix.itemTagsNorm[ordinal]
	}
	return nil
}

func (ix *Index) genresOfOrdinal(ordinal int) []string {
	if ordinal >= 0 && ordinal < len(ix.itemGenresNorm) {
		return ix.itemGenresNorm[ordinal]
	}
	return nil
}

// actorSet 返回条目演员的集合。
func (ix *Index) actorSet(item model.Item) map[string]struct{} {
	out := make(map[string]struct{})
	for _, actor := range ix.actorsOf(item) {
		out[actor] = struct{}{}
	}
	return out
}

// castSimilarityWithSet 使用查询演员集合计算候选的演员得分。
func (ix *Index) castSimilarityWithSet(ordinal int, other model.Item, target, seen map[string]struct{}) float64 {
	if len(target) == 0 {
		return 0
	}
	if ordinal >= 0 && ordinal < len(ix.itemActorsNorm) {
		actors := ix.itemActorsNorm[ordinal]
		if len(actors) == 0 {
			return 0
		}
		score := 0.0
		for _, pid := range actors {
			if _, ok := target[pid]; !ok {
				continue
			}
			frequency := len(ix.actorItems[pid])
			if frequency <= 0 {
				frequency = 1
			}
			score += 1 / float64(frequency)
		}
		if score <= 0 {
			return 0
		}
		return 1 - math.Exp(-score)
	}
	clear(seen)
	score := 0.0
	for _, ref := range other.People {
		if ref.PersonID == "" || !isActor(ref) {
			continue
		}
		if _, ok := seen[ref.PersonID]; ok {
			continue
		}
		seen[ref.PersonID] = struct{}{}
		if _, ok := target[ref.PersonID]; !ok {
			continue
		}
		frequency := len(ix.actorItems[ref.PersonID])
		if frequency <= 0 {
			frequency = 1
		}
		score += 1 / float64(frequency)
	}
	if score <= 0 {
		return 0
	}
	return 1 - math.Exp(-score)
}

func (ix *Index) seriesStudioSimilarityOrdinal(ordinal int, querySeries string, queryStudios map[string]struct{}, other *model.Item) float64 {
	score := 0.0
	if querySeries != "" {
		otherSeries := ""
		if ordinal >= 0 && ordinal < len(ix.itemSeriesNorm) {
			otherSeries = ix.itemSeriesNorm[ordinal]
		} else {
			otherSeries = normalizeValue(other.Series)
		}
		if querySeries == otherSeries {
			score += 0.5
		}
	}
	if len(queryStudios) > 0 {
		if ordinal >= 0 && ordinal < len(ix.itemStudiosNorm) {
			for _, studio := range ix.itemStudiosNorm[ordinal] {
				if _, ok := queryStudios[studio]; ok {
					score += 0.5
					break
				}
			}
		} else if hasStudioOverlap(other.Studios, queryStudios) {
			score += 0.5
		}
	}
	return score
}

// topKSimilarCandidates 用有界最小堆在 O(N log K) 内选出前 limit 条，避免对全库排序。
func (ix *Index) topKSimilarCandidates(candidates []similarityCandidate, limit int) []similarityCandidate {
	better := func(a, b similarityCandidate) bool {
		if a.duplicate != b.duplicate {
			return a.duplicate
		}
		la, rb := round4(a.score), round4(b.score)
		if la != rb {
			return la > rb
		}
		va, vb := round4(a.values[similarityVisual]), round4(b.values[similarityVisual])
		if va != vb {
			return va > vb
		}
		return ix.items[a.ordinal].ID < ix.items[b.ordinal].ID
	}
	if len(candidates) <= limit*2 {
		slices.SortFunc(candidates, func(a, b similarityCandidate) int {
			if better(a, b) {
				return -1
			}
			if better(b, a) {
				return 1
			}
			return 0
		})
		if len(candidates) > limit {
			return candidates[:limit]
		}
		return candidates
	}
	// Maintain a min-heap of size limit where heap[0] is the worst element in top-K.
	heap := make([]similarityCandidate, limit)
	copy(heap, candidates[:limit])
	siftDown := func(i int) {
		for {
			left := 2*i + 1
			if left >= limit {
				return
			}
			worst := left
			if right := left + 1; right < limit && better(heap[left], heap[right]) {
				worst = right
			}
			if !better(heap[i], heap[worst]) {
				return
			}
			heap[i], heap[worst] = heap[worst], heap[i]
			i = worst
		}
	}
	for i := limit/2 - 1; i >= 0; i-- {
		siftDown(i)
	}
	for i := limit; i < len(candidates); i++ {
		if better(candidates[i], heap[0]) {
			heap[0] = candidates[i]
			siftDown(0)
		}
	}
	slices.SortFunc(heap, func(a, b similarityCandidate) int {
		if better(a, b) {
			return -1
		}
		if better(b, a) {
			return 1
		}
		return 0
	})
	return heap
}

// seriesStudioSimilarity 对同系列与同工作室各加 0.5 分。
func seriesStudioSimilarity(query, other model.Item) float64 {
	return seriesStudioSimilarityWithSet(query, other, studioSet(query))
}

// seriesStudioSimilarityWithSet 复用查询工作室集合计算系列/工作室得分。
func seriesStudioSimilarityWithSet(query, other model.Item, queryStudios map[string]struct{}) float64 {
	score := 0.0
	if query.Series != "" && strings.EqualFold(strings.TrimSpace(query.Series), strings.TrimSpace(other.Series)) {
		score += 0.5
	}
	if hasStudioOverlap(other.Studios, queryStudios) {
		score += 0.5
	}
	return score
}

// hasStudioOverlap 判断候选工作室是否与查询集合相交，不创建候选集合。
func hasStudioOverlap(studios []string, target map[string]struct{}) bool {
	for _, studio := range studios {
		key := normalizeValue(studio)
		if _, ok := target[key]; ok {
			return true
		}
	}
	return false
}

// qualityScore 把 0-10 的社区评分归一化到 [0,1]。
func qualityScore(item model.Item) float64 {
	if item.CommunityRating <= 0 {
		return 0
	}
	return clamp01(item.CommunityRating / 10)
}

// idfCosine 对标签/题材集合做 IDF 加权余弦相似度。
func idfCosine(left, right []string, idf map[string]float64) float64 {
	if len(left) == 0 || len(right) == 0 {
		return 0
	}
	leftSet := normalizedSet(left)
	rightSet := normalizedSet(right)
	if len(leftSet) == 0 || len(rightSet) == 0 {
		return 0
	}
	dot, leftNorm, rightNorm := 0.0, 0.0, 0.0
	for value := range leftSet {
		weight := idf[value]
		if weight <= 0 {
			weight = 1
		}
		leftNorm += weight * weight
		if _, ok := rightSet[value]; ok {
			dot += weight * weight
		}
	}
	for value := range rightSet {
		weight := idf[value]
		if weight <= 0 {
			weight = 1
		}
		rightNorm += weight * weight
	}
	if leftNorm <= 0 || rightNorm <= 0 {
		return 0
	}
	return dot / math.Sqrt(leftNorm*rightNorm)
}

// weightedNorm2 计算去重标签集合的 IDF 平方范数。
func weightedNorm2(values []string, idf map[string]float64) float64 {
	return weightedKeysNorm2(normalizedKeys(values), idf)
}

// weightedKeysNorm2 计算已归一化去重键的 IDF 平方范数。
func weightedKeysNorm2(keys []string, idf map[string]float64) float64 {
	norm := 0.0
	for _, key := range keys {
		weight := idf[key]
		if weight <= 0 {
			weight = 1
		}
		norm += weight * weight
	}
	return norm
}

// normalizedKeys 保留首次出现顺序并去重维度值。
func normalizedKeys(values []string) []string {
	keys := make([]string, 0, len(values))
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
		keys = append(keys, key)
	}
	return keys
}

// idfCosineForKey 利用维度位图与预计算范数计算 IDF 余弦相似度。
func idfCosineForKey[T interface{ contains(int) bool }](queryKeys []string, dimensions map[string]T, idf map[string]float64, ordinal int, otherNorm, queryNorm float64) float64 {
	if queryNorm <= 0 || otherNorm <= 0 {
		return 0
	}
	dot := 0.0
	for _, key := range queryKeys {
		if !dimensions[key].contains(ordinal) {
			continue
		}
		weight := idf[key]
		if weight <= 0 {
			weight = 1
		}
		dot += weight * weight
	}
	return dot / math.Sqrt(queryNorm*otherNorm)
}

// normalizedSet 把字符串切片规整为去重集合。
func normalizedSet(values []string) map[string]struct{} {
	out := make(map[string]struct{}, len(values))
	for _, value := range values {
		key := normalizeValue(value)
		if key != "" {
			out[key] = struct{}{}
		}
	}
	return out
}

// sharedLabels 返回两个字符串切片共有的标签，按 left 顺序去重并限制数量。
func sharedLabels(left, right []string, limit int) []string {
	rightSet := normalizedSet(right)
	seen := make(map[string]struct{})
	var out []string
	for _, value := range left {
		key := normalizeValue(value)
		if key == "" {
			continue
		}
		if _, ok := rightSet[key]; !ok {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, strings.TrimSpace(value))
		if len(out) >= limit {
			break
		}
	}
	return out
}

// cosine 计算两个浮点向量的余弦相似度；空向量或零向量返回 0。
func cosine(left, right []float32) float64 {
	if len(left) == 0 || len(right) == 0 {
		return 0
	}
	size := len(left)
	if len(right) < size {
		size = len(right)
	}
	dot, leftNorm, rightNorm := 0.0, 0.0, 0.0
	for i := 0; i < size; i++ {
		a := float64(left[i])
		b := float64(right[i])
		dot += a * b
		leftNorm += a * a
		rightNorm += b * b
	}
	if leftNorm <= 0 || rightNorm <= 0 {
		return 0
	}
	return dot / math.Sqrt(leftNorm*rightNorm)
}

// nearDuplicateHashes 等价于 feature.Feature.NearDuplicate，但不分配排序缓冲。
func nearDuplicateHashes(left, right []uint64) (bool, int) {
	if len(left) == 0 || len(right) == 0 {
		return false, 64
	}
	best, closeFrames, frames := 64, 0, 0
	for _, leftHash := range left {
		if leftHash == 0 {
			continue
		}
		minDistance := 64
		for _, rightHash := range right {
			if rightHash == 0 {
				continue
			}
			distance := bits.OnesCount64(leftHash ^ rightHash)
			if distance < minDistance {
				minDistance = distance
			}
		}
		frames++
		if minDistance < best {
			best = minDistance
		}
		if minDistance <= 8 {
			closeFrames++
		}
	}
	needed := 2
	if frames <= 2 {
		needed = 1
	}
	return best <= 4 && closeFrames >= needed, best
}

// percentileScores 把原始分转换为候选集内百分位；仅有一个候选时返回 0.5。
func percentileScores(raw []float64) []float64 {
	if len(raw) == 0 {
		return nil
	}
	sorted := append([]float64(nil), raw...)
	sort.Float64s(sorted)
	out := make([]float64, len(raw))
	if len(sorted) == 1 {
		out[0] = 0.5
		return out
	}
	for i, value := range raw {
		position := sort.SearchFloat64s(sorted, value)
		out[i] = float64(position) / float64(len(sorted)-1)
	}
	return out
}

// round4 四舍五入到四位小数。
func round4(value float64) float64 {
	return math.Round(value*10000) / 10000
}

// cosineUnit 把 [-1,1] 的余弦值映射到 [0,1]。
func cosineUnit(value float64) float64 {
	if value <= -2 {
		return 0
	}
	return clamp01((value + 1) / 2)
}

// clamp01 把 float64 截断到 [0,1]。
func clamp01(value float64) float64 {
	if value < 0 {
		return 0
	}
	if value > 1 {
		return 1
	}
	return value
}
