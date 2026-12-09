package index

import (
	"sort"
	"strings"

	"vfast/internal/model"
)

// SeriesRecommendation 是同剧集与同系列的其它内容。
type SeriesRecommendation struct {
	// Series 是归一化前的系列名称。
	Series string
	// Episodes 是同一剧集的其它分集，按季与集号排序。
	Episodes []model.Item
	// Titles 是同系列的其它作品，按年份与名称排序。
	Titles []model.Item
}

// SeriesItems 返回与条目同系列的其它分集与其它作品。
//
// 条目没有系列名时返回空结果。分集按季号、集号排序，同系列作品按年份与
// 名称排序；exclude 里的条目（例如用户已看过的）会被排除。
func (ix *Index) SeriesItems(itemID string, exclude map[string]struct{}) SeriesRecommendation {
	result := SeriesRecommendation{}
	item, ok := ix.Item(itemID)
	if !ok {
		return result
	}
	series := normalizeValue(item.Series)
	if series == "" {
		return result
	}
	result.Series = strings.TrimSpace(item.Series)
	// seriesBits 缺失时 forEach 不会遍历任何条目。
	ordinals := ix.seriesBits[series]
	ordinals.forEach(func(ordinal int) {
		if ordinal < 0 || ordinal >= len(ix.items) || ix.removed.contains(ordinal) {
			return
		}
		other := ix.items[ordinal]
		if other.ID == item.ID || other.IsTVContainer() {
			return
		}
		if exclude != nil {
			if _, skip := exclude[other.ID]; skip {
				return
			}
		}
		if other.Type == model.TypeEpisode {
			result.Episodes = append(result.Episodes, other)
			return
		}
		result.Titles = append(result.Titles, other)
	})
	sort.SliceStable(result.Episodes, func(i, j int) bool {
		left, right := result.Episodes[i], result.Episodes[j]
		leftSeason, rightSeason := 0, 0
		if left.SeasonNumber != nil {
			leftSeason = *left.SeasonNumber
		}
		if right.SeasonNumber != nil {
			rightSeason = *right.SeasonNumber
		}
		if leftSeason != rightSeason {
			return leftSeason < rightSeason
		}
		leftEpisode, rightEpisode := 0, 0
		if left.EpisodeNumber != nil {
			leftEpisode = *left.EpisodeNumber
		}
		if right.EpisodeNumber != nil {
			rightEpisode = *right.EpisodeNumber
		}
		if leftEpisode != rightEpisode {
			return leftEpisode < rightEpisode
		}
		return left.ID < right.ID
	})
	sort.SliceStable(result.Titles, func(i, j int) bool {
		left, right := result.Titles[i], result.Titles[j]
		if left.ProductionYear != right.ProductionYear {
			return left.ProductionYear < right.ProductionYear
		}
		if left.Name != right.Name {
			return left.Name < right.Name
		}
		return left.ID < right.ID
	})
	return result
}
