package index

// SimilarityWeights 是相似度排序各通道的权重。
type SimilarityWeights struct {
	Visual       float64 `json:"visual"`
	Rhythm       float64 `json:"rhythm"`
	Audio        float64 `json:"audio"`
	Tag          float64 `json:"tag"`
	Genre        float64 `json:"genre"`
	Cast         float64 `json:"cast"`
	SeriesStudio float64 `json:"series_studio"`
	Quality      float64 `json:"quality"`
	Rating       float64 `json:"rating"`
	Feedback     float64 `json:"feedback"`
}

// DefaultSimilarityWeights 返回内容优先的默认权重。
func DefaultSimilarityWeights() SimilarityWeights {
	return SimilarityWeights{
		Visual:       0.50,
		Rhythm:       0.10,
		Audio:        0.10,
		Tag:          0.15,
		Genre:        0.10,
		Cast:         0.05,
		SeriesStudio: 0.05,
		Quality:      0.05,
	}
}

// Normalized 返回非负且总和为 1 的权重。
func (w SimilarityWeights) Normalized() SimilarityWeights {
	values := []*float64{
		&w.Visual,
		&w.Rhythm,
		&w.Audio,
		&w.Tag,
		&w.Genre,
		&w.Cast,
		&w.SeriesStudio,
		&w.Quality,
		&w.Rating,
		&w.Feedback,
	}
	sum := 0.0
	for _, value := range values {
		if *value < 0 {
			*value = 0
		}
		sum += *value
	}
	if sum <= 0 {
		return DefaultSimilarityWeights().Normalized()
	}
	for _, value := range values {
		*value = *value / sum
	}
	return w
}

func (ix *Index) WithSimilarityWeights(weights SimilarityWeights) *Index {
	view := *ix
	view.weights = weights.Normalized()
	view.recommendCache = newRecommendCache()
	return &view
}
