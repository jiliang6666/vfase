package index

import (
	"math"
	"sort"
	"strings"

	"vfast/internal/feature"
	"vfast/internal/model"
)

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
	Duplicate     bool       `json:"duplicate,omitempty"`
	PhashDistance int        `json:"phash_distance,omitempty"`
	Reasons       []string   `json:"reasons,omitempty"`
}

type similarityCandidate struct {
	item          model.Item
	duplicate     bool
	phashDistance int
	visual        float64
	rhythm        float64
	audio         float64
	tag           float64
	genre         float64
	cast          float64
	seriesStudio  float64
	quality       float64
}

// Similar 返回与条目最相似的内容。
//
// 特征存在时以视觉、节奏和音频为主；没有特征时仍可用标签、题材和演员
// 给出保守结果。所有通道先转成候选集内百分位，再做加权，避免不同余弦
// 分布直接相加。
func (ix *Index) Similar(itemID string, limit int) []SimilarResult {
	item, ok := ix.Item(itemID)
	if !ok {
		return nil
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}

	queryFeature, queryHasFeature := ix.usableFeature(item)
	candidates := make([]similarityCandidate, 0, max(0, len(ix.items)-1))
	for _, other := range ix.items {
		if other.ID == itemID {
			continue
		}
		candidate := similarityCandidate{
			item:         other,
			visual:       -2,
			rhythm:       -2,
			audio:        -2,
			tag:          idfCosine(item.Tags, other.Tags, ix.tagIDF),
			genre:        idfCosine(item.Genres, other.Genres, ix.genreIDF),
			cast:         ix.castSimilarity(item, other),
			seriesStudio: seriesStudioSimilarity(item, other),
			quality:      qualityScore(other),
		}
		if queryHasFeature {
			if otherFeature, ok := ix.usableFeature(other); ok {
				candidate.visual = cosine(queryFeature.Visual, otherFeature.Visual)
				candidate.rhythm = cosine(queryFeature.Rhythm, otherFeature.Rhythm)
				candidate.audio = cosine(queryFeature.Audio, otherFeature.Audio)
				candidate.duplicate, candidate.phashDistance = queryFeature.NearDuplicate(otherFeature)
			}
		}
		candidates = append(candidates, candidate)
	}

	visual := percentileScores(rawVisual(candidates))
	rhythm := percentileScores(rawRhythm(candidates))
	audio := percentileScores(rawAudio(candidates))
	tags := percentileScores(rawTag(candidates))
	genres := percentileScores(rawGenre(candidates))
	casts := percentileScores(rawCast(candidates))
	seriesStudios := percentileScores(rawSeriesStudio(candidates))
	qualities := percentileScores(rawQuality(candidates))
	if len(candidates) == 1 {
		visual[0] = cosineUnit(candidates[0].visual)
		rhythm[0] = cosineUnit(candidates[0].rhythm)
		audio[0] = cosineUnit(candidates[0].audio)
		tags[0] = clamp01(candidates[0].tag)
		genres[0] = clamp01(candidates[0].genre)
		casts[0] = clamp01(candidates[0].cast)
		seriesStudios[0] = clamp01(candidates[0].seriesStudio)
		qualities[0] = clamp01(candidates[0].quality)
	}

	results := make([]SimilarResult, 0, len(candidates))
	for index, candidate := range candidates {
		score := ix.weights.Visual*visual[index] +
			ix.weights.Rhythm*rhythm[index] +
			ix.weights.Audio*audio[index] +
			ix.weights.Tag*tags[index] +
			ix.weights.Genre*genres[index] +
			ix.weights.Cast*casts[index] +
			ix.weights.SeriesStudio*seriesStudios[index] +
			ix.weights.Quality*qualities[index]
		if candidate.duplicate {
			score = 1
		}
		results = append(results, SimilarResult{
			Item:          candidate.item,
			Score:         round4(score),
			VisualScore:   round4(visual[index]),
			RhythmScore:   round4(rhythm[index]),
			AudioScore:    round4(audio[index]),
			TagScore:      round4(tags[index]),
			GenreScore:    round4(genres[index]),
			CastScore:     round4(casts[index]),
			Duplicate:     candidate.duplicate,
			PhashDistance: candidate.phashDistance,
			Reasons:       ix.similarityReasons(item, candidate),
		})
	}
	sort.Slice(results, func(i, j int) bool {
		if results[i].Duplicate != results[j].Duplicate {
			return results[i].Duplicate
		}
		if results[i].Score != results[j].Score {
			return results[i].Score > results[j].Score
		}
		if results[i].VisualScore != results[j].VisualScore {
			return results[i].VisualScore > results[j].VisualScore
		}
		return results[i].Item.ID < results[j].Item.ID
	})
	if len(results) > limit {
		results = results[:limit]
	}
	return results
}

// usableFeature 返回与当前条目指纹和算法版本匹配的有效特征。
func (ix *Index) usableFeature(item model.Item) (feature.Feature, bool) {
	value, ok := ix.features[item.ID]
	if !ok || !value.Valid() || value.Fingerprint != item.Fingerprint {
		return feature.Feature{}, false
	}
	return value, true
}

// similarityReasons 生成候选条目的可读相似原因，最多保留四条。
func (ix *Index) similarityReasons(query model.Item, candidate similarityCandidate) []string {
	var reasons []string
	if candidate.duplicate {
		reasons = append(reasons, "近重复帧")
	}
	sharedTags := sharedLabels(query.Tags, candidate.item.Tags, 2)
	for _, tag := range sharedTags {
		reasons = append(reasons, "标签: "+tag)
	}
	sharedGenres := sharedLabels(query.Genres, candidate.item.Genres, 2)
	for _, genre := range sharedGenres {
		reasons = append(reasons, "题材: "+genre)
	}
	if query.Series != "" && strings.EqualFold(strings.TrimSpace(query.Series), strings.TrimSpace(candidate.item.Series)) {
		reasons = append(reasons, "同系列")
	}
	if sharesAny(studioSet(query), studioSet(candidate.item)) {
		reasons = append(reasons, "同工作室")
	}
	if candidate.cast > 0 {
		reasons = append(reasons, "共同演员")
	}
	if len(reasons) > 4 {
		reasons = reasons[:4]
	}
	return reasons
}

// castSimilarity 按共同演员的稀有度累加得分，再做饱和映射。
func (ix *Index) castSimilarity(query, other model.Item) float64 {
	queryActors := ix.actorsOf(query)
	if len(queryActors) == 0 {
		return 0
	}
	target := make(map[string]struct{}, len(queryActors))
	for _, actor := range queryActors {
		target[actor] = struct{}{}
	}
	score := 0.0
	for _, actor := range ix.actorsOf(other) {
		if _, ok := target[actor]; !ok {
			continue
		}
		frequency := len(ix.actorItems[actor])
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

// seriesStudioSimilarity 对同系列与同工作室各加 0.5 分。
func seriesStudioSimilarity(query, other model.Item) float64 {
	score := 0.0
	if query.Series != "" && strings.EqualFold(strings.TrimSpace(query.Series), strings.TrimSpace(other.Series)) {
		score += 0.5
	}
	if sharesAny(studioSet(query), studioSet(other)) {
		score += 0.5
	}
	return score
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

// rawVisual 提取候选的视觉原始分，供百分位归一化使用。
func rawVisual(candidates []similarityCandidate) []float64 {
	out := make([]float64, len(candidates))
	for i, candidate := range candidates {
		out[i] = candidate.visual
	}
	return out
}

// rawRhythm 提取候选的节奏原始分。
func rawRhythm(candidates []similarityCandidate) []float64 {
	out := make([]float64, len(candidates))
	for i, candidate := range candidates {
		out[i] = candidate.rhythm
	}
	return out
}

// rawAudio 提取候选的音频原始分。
func rawAudio(candidates []similarityCandidate) []float64 {
	out := make([]float64, len(candidates))
	for i, candidate := range candidates {
		out[i] = candidate.audio
	}
	return out
}

// rawTag 提取候选的标签原始分。
func rawTag(candidates []similarityCandidate) []float64 {
	out := make([]float64, len(candidates))
	for i, candidate := range candidates {
		out[i] = candidate.tag
	}
	return out
}

// rawGenre 提取候选的题材原始分。
func rawGenre(candidates []similarityCandidate) []float64 {
	out := make([]float64, len(candidates))
	for i, candidate := range candidates {
		out[i] = candidate.genre
	}
	return out
}

// rawCast 提取候选的演员原始分。
func rawCast(candidates []similarityCandidate) []float64 {
	out := make([]float64, len(candidates))
	for i, candidate := range candidates {
		out[i] = candidate.cast
	}
	return out
}

// rawSeriesStudio 提取候选的系列/工作室原始分。
func rawSeriesStudio(candidates []similarityCandidate) []float64 {
	out := make([]float64, len(candidates))
	for i, candidate := range candidates {
		out[i] = candidate.seriesStudio
	}
	return out
}

// rawQuality 提取候选的评分质量原始分。
func rawQuality(candidates []similarityCandidate) []float64 {
	out := make([]float64, len(candidates))
	for i, candidate := range candidates {
		out[i] = candidate.quality
	}
	return out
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
