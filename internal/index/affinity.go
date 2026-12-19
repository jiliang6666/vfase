package index

import (
	"strings"

	"vfast/internal/model"
)

// AffinityScore 描述候选条目与用户口味画像的多通道匹配度。
type AffinityScore struct {
	Score       float64  `json:"score"`
	VisualScore float64  `json:"visual_score"`
	RhythmScore float64  `json:"rhythm_score"`
	AudioScore  float64  `json:"audio_score"`
	TagScore    float64  `json:"tag_score"`
	GenreScore  float64  `json:"genre_score"`
	CastScore   float64  `json:"cast_score"`
	SeriesScore float64  `json:"series_score"`
	SeedMatches int      `json:"seed_matches"`
	Reasons     []string `json:"reasons,omitempty"`
}

// ProfileAffinityOptions 控制画像亲和度评估的媒体库范围与收藏演员偏好。
type ProfileAffinityOptions struct {
	LibraryIDs       []string
	FavoriteActorIDs map[string]struct{}
}

// ScoreProfileAffinity 按种子条目与收藏演员构建口味画像，并计算范围内全部影片的亲和度。
//
// 百分位归一化在目标媒体库的全部影片上统一进行，避免只在“久未观看”子集内
// 归一化导致失真；总分只对画像中实际存在信号的通道做加权平均，确保无特征库
// 下亲和度仍落在 0–1 区间。无任何有效画像信号时返回 nil。
func (ix *Index) ScoreProfileAffinity(seeds []RecommendSeed, options ProfileAffinityOptions) map[string]AffinityScore {
	if ix == nil {
		return nil
	}
	profile, seedOrdinals := ix.buildTasteProfile(seeds)
	if profile == nil && len(options.FavoriteActorIDs) > 0 {
		profile = &tasteProfile{
			tags:    map[string]float64{},
			genres:  map[string]float64{},
			actors:  map[string]float64{},
			series:  map[string]float64{},
			studios: map[string]float64{},
		}
	}
	if profile == nil {
		return nil
	}
	for actorID := range options.FavoriteActorIDs {
		actorID = strings.TrimSpace(actorID)
		if actorID == "" {
			continue
		}
		if existing := profile.actors[actorID]; existing < 1.0 {
			profile.actors[actorID] = 1.0
		}
	}
	activeChannels := profileActiveChannels(profile)
	if !hasAnyActiveChannel(activeChannels) {
		return nil
	}

	var libraryFilter map[string]struct{}
	if len(options.LibraryIDs) > 0 {
		libraryFilter = make(map[string]struct{}, len(options.LibraryIDs))
		for _, id := range options.LibraryIDs {
			libraryFilter[id] = struct{}{}
		}
	}

	ordinals := make([]int, 0, ix.stats.Types[model.TypeMovie])
	for ordinal := range ix.items {
		if ix.removed.contains(ordinal) {
			continue
		}
		item := ix.items[ordinal]
		if item.Type != model.TypeMovie {
			continue
		}
		if libraryFilter != nil {
			if _, ok := libraryFilter[item.LibraryID]; !ok {
				continue
			}
		}
		ordinals = append(ordinals, ordinal)
	}
	if len(ordinals) == 0 {
		return map[string]AffinityScore{}
	}

	matches := ix.seedMatchCounts(seedOrdinals)
	candidates := make([]similarityCandidate, 0, len(ordinals))
	seenActors := make(map[string]struct{})
	for _, ordinal := range ordinals {
		item := ix.items[ordinal]
		seedMatches := 0
		if ordinal < len(matches) {
			seedMatches = int(matches[ordinal])
		}
		candidate := similarityCandidate{
			ordinal:     ordinal,
			seedMatches: seedMatches,
			values: [similarityChannelCount]float64{
				similarityVisual:       -2,
				similarityRhythm:       -2,
				similarityAudio:        -2,
				similarityTag:          profileKeyCosine(ix.tagsOfOrdinal(ordinal), profile.tags, ix.tagIDF, ix.tagNorm2[ordinal], profile.tagNorm),
				similarityGenre:        profileKeyCosine(ix.genresOfOrdinal(ordinal), profile.genres, ix.genreIDF, ix.genreNorm2[ordinal], profile.genreNorm),
				similarityCast:         ix.profileCastSimilarityOrdinal(ordinal, item, profile.actors, seenActors),
				similaritySeriesStudio: profileSeriesStudio(item, profile.series, profile.studios),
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
		candidates = append(candidates, candidate)
	}

	ix.percentileCandidates(candidates)
	channelWeights := ix.activeProfileWeights(activeChannels)

	scores := make(map[string]AffinityScore, len(candidates))
	for _, candidate := range candidates {
		item := ix.items[candidate.ordinal]
		total := 0.0
		for channel := 0; channel < len(channelWeights); channel++ {
			if channelWeights[channel] > 0 {
				total += channelWeights[channel] * candidate.values[channel]
			}
		}
		scores[item.ID] = AffinityScore{
			Score:       round4(clamp01(total)),
			VisualScore: round4(candidate.values[similarityVisual]),
			RhythmScore: round4(candidate.values[similarityRhythm]),
			AudioScore:  round4(candidate.values[similarityAudio]),
			TagScore:    round4(candidate.values[similarityTag]),
			GenreScore:  round4(candidate.values[similarityGenre]),
			CastScore:   round4(candidate.values[similarityCast]),
			SeriesScore: round4(candidate.values[similaritySeriesStudio]),
			SeedMatches: candidate.seedMatches,
			Reasons:     ix.recommendationReasons(profile, item, candidate.seedMatches),
		}
	}
	return scores
}

func profileActiveChannels(profile *tasteProfile) [similaritySeriesStudio + 1]bool {
	return [similaritySeriesStudio + 1]bool{
		similarityVisual:       len(profile.visual) > 0,
		similarityRhythm:       len(profile.rhythm) > 0,
		similarityAudio:        len(profile.audio) > 0,
		similarityTag:          len(profile.tags) > 0,
		similarityGenre:        len(profile.genres) > 0,
		similarityCast:         len(profile.actors) > 0,
		similaritySeriesStudio: len(profile.series) > 0 || len(profile.studios) > 0,
	}
}

func hasAnyActiveChannel(active [similaritySeriesStudio + 1]bool) bool {
	for _, ok := range active {
		if ok {
			return true
		}
	}
	return false
}

func (ix *Index) activeProfileWeights(active [similaritySeriesStudio + 1]bool) [similaritySeriesStudio + 1]float64 {
	raw := [similaritySeriesStudio + 1]float64{
		similarityVisual:       ix.weights.Visual,
		similarityRhythm:       ix.weights.Rhythm,
		similarityAudio:        ix.weights.Audio,
		similarityTag:          ix.weights.Tag,
		similarityGenre:        ix.weights.Genre,
		similarityCast:         ix.weights.Cast,
		similaritySeriesStudio: ix.weights.SeriesStudio,
	}
	var out [similaritySeriesStudio + 1]float64
	sum := 0.0
	activeCount := 0
	for channel, ok := range active {
		if !ok {
			continue
		}
		activeCount++
		if raw[channel] > 0 {
			out[channel] = raw[channel]
			sum += raw[channel]
		}
	}
	if sum > 0 {
		for channel := range out {
			out[channel] /= sum
		}
		return out
	}
	// 当有效通道的权重都被手动设为 0 时，在有效通道间均分权重，避免结果恒为 0。
	if activeCount > 0 {
		share := 1.0 / float64(activeCount)
		for channel, ok := range active {
			if ok {
				out[channel] = share
			}
		}
	}
	return out
}
