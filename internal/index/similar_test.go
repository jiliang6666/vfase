package index

import (
	"fmt"
	"testing"

	"vfast/internal/feature"
	"vfast/internal/model"
)

func TestSimilarPrefersContentOverSharedActor(t *testing.T) {
	items := []model.Item{
		{ID: "q", Name: "Query", LibraryID: "source", Type: model.TypeMovie, Fingerprint: "fq",
			Tags: []string{"outdoor", "night"}, Genres: []string{"Drama"},
			People: []model.ItemPerson{{PersonID: "a1", Type: model.RoleActor}}},
		{ID: "visual", Name: "Visual", LibraryID: "target", Type: model.TypeMovie, Fingerprint: "fv",
			Tags: []string{"indoor"}, Genres: []string{"Comedy"},
			People: []model.ItemPerson{{PersonID: "a2", Type: model.RoleActor}}},
		{ID: "actor", Name: "Actor", Type: model.TypeMovie, Fingerprint: "fa",
			Tags: []string{"indoor"}, Genres: []string{"Comedy"},
			People: []model.ItemPerson{{PersonID: "a1", Type: model.RoleActor}}},
		{ID: "tag", Name: "Tag", Type: model.TypeMovie, Fingerprint: "ft",
			Tags: []string{"outdoor", "night"}, Genres: []string{"Drama"},
			People: []model.ItemPerson{{PersonID: "a3", Type: model.RoleActor}}},
		{ID: "duplicate", Name: "Duplicate", LibraryID: "source", Type: model.TypeMovie, Fingerprint: "fd",
			Tags: []string{"indoor"}, Genres: []string{"Comedy"},
			People: []model.ItemPerson{{PersonID: "a4", Type: model.RoleActor}}},
	}
	features := []feature.Feature{
		featureValue("q", "fq", []float32{1, 0, 0}, []uint64{0xffffffffffffffff, 0xaaaaaaaaaaaaaaaa}),
		featureValue("visual", "fv", []float32{1, 0, 0}, []uint64{0x0f0f0f0f0f0f0f0f, 0xf0f0f0f0f0f0f0f0}),
		featureValue("actor", "fa", []float32{0, 0, 1}, []uint64{0x3333333333333333, 0xcccccccccccccccc}),
		featureValue("tag", "ft", []float32{0, 1, 0}, []uint64{0x5555555555555555, 0x9999999999999999}),
		featureValue("duplicate", "fd", []float32{1, 0, 0}, []uint64{0xffffffffffffffff, 0xaaaaaaaaaaaaaaaa}),
	}
	ix := BuildWithFeatures(items, nil, features)
	if stats := ix.Stats(); stats.Analyzed != 5 {
		t.Fatalf("analyzed = %d", stats.Analyzed)
	}

	results := ix.Similar("q", 5)
	if len(results) != 4 {
		t.Fatalf("results = %+v", results)
	}
	if !results[0].Duplicate || results[0].Item.ID != "duplicate" {
		t.Fatalf("duplicate should rank first: %+v", results[0])
	}
	if results[1].Item.ID != "visual" {
		t.Fatalf("visual content should rank second: %+v", results)
	}
	for _, result := range results[:2] {
		if result.Item.ID == "actor" {
			t.Fatalf("shared actor should not outrank content: %+v", results)
		}
	}

	scoped := ix.SimilarInLibrary("q", 1, "target")
	if len(scoped) != 1 || scoped[0].Item.ID != "visual" || scoped[0].VisualScore < 0.99 {
		t.Fatalf("target library result = %+v", scoped)
	}
}

func TestSimilarMetadataFallback(t *testing.T) {
	items := []model.Item{
		{ID: "q", Name: "Query", Tags: []string{"outdoor"}, Genres: []string{"Drama"}},
		{ID: "tag", Name: "Tag", Tags: []string{"outdoor"}, Genres: []string{"Drama"}},
		{ID: "actor", Name: "Actor", Tags: []string{"indoor"}, Genres: []string{"Comedy"},
			People: []model.ItemPerson{{PersonID: "a1", Type: model.RoleActor}}},
	}
	items[0].People = []model.ItemPerson{{PersonID: "a1", Type: model.RoleActor}}
	ix := Build(items, nil)
	results := ix.Similar("q", 5)
	if len(results) != 2 || results[0].Item.ID != "tag" {
		t.Fatalf("metadata fallback = %+v", results)
	}
}

func TestSimilarityWeightOverrideKeepsOriginalRanking(t *testing.T) {
	items := []model.Item{
		{ID: "query", Tags: []string{"outdoor"}},
		{ID: "visual"},
		{ID: "tag", Tags: []string{"outdoor"}},
	}
	features := []feature.Feature{
		featureValue("query", "", []float32{1, 0}, nil),
		featureValue("visual", "", []float32{1, 0}, nil),
		featureValue("tag", "", []float32{0, 1}, nil),
	}
	ix := BuildWithFeatures(items, nil, features)
	custom := ix.WithSimilarityWeights(SimilarityWeights{Tag: 0.4, Visual: -1})
	if got := custom.Related("query", 1).SimilarItems[0].ID; got != "tag" {
		t.Fatalf("weighted result = %s", got)
	}
	if got := ix.Similar("query", 1)[0].Item.ID; got != "visual" {
		t.Fatalf("original index changed = %s", got)
	}
	if got := ix.WithSimilarityWeights(SimilarityWeights{}).Similar("query", 1)[0].Item.ID; got != "visual" {
		t.Fatalf("zero weights fallback = %s", got)
	}
}

func TestRelatedUsesFeaturesWhenAvailable(t *testing.T) {
	items := []model.Item{
		{ID: "q", Name: "Query", Fingerprint: "fq"},
		{ID: "visual", Name: "Visual", Fingerprint: "fv"},
		{ID: "other", Name: "Other", Fingerprint: "fo"},
	}
	features := []feature.Feature{
		featureValue("q", "fq", []float32{1, 0}, nil),
		featureValue("visual", "fv", []float32{1, 0}, nil),
		featureValue("other", "fo", []float32{0, 1}, nil),
	}
	ix := BuildWithFeatures(items, nil, features)
	related := ix.Related("q", 10)
	if len(related.SimilarItems) != 2 || related.SimilarItems[0].ID != "visual" {
		t.Fatalf("related = %+v", related.SimilarItems)
	}
}

func TestPercentileScoresAndRound(t *testing.T) {
	scores := percentileScores([]float64{-2, 0, 1})
	if scores[0] != 0 || scores[1] != 0.5 || scores[2] != 1 {
		t.Fatalf("percentiles = %v", scores)
	}
	allEqual := percentileScores([]float64{0, 0})
	if allEqual[0] != 0 || allEqual[1] != 0 {
		t.Fatalf("equal percentiles = %v", allEqual)
	}
	if round4(1.23456) != 1.2346 {
		t.Fatalf("round = %v", round4(1.23456))
	}
}

func TestSimilarSingleCandidateUsesRawSimilarity(t *testing.T) {
	items := []model.Item{
		{ID: "q", Fingerprint: "fq"},
		{ID: "other", Fingerprint: "fo"},
	}
	features := []feature.Feature{
		featureValue("q", "fq", []float32{1, 0}, nil),
		featureValue("other", "fo", []float32{1, 0}, nil),
	}
	ix := BuildWithFeatures(items, nil, features)
	results := ix.Similar("q", 1)
	if len(results) != 1 || results[0].VisualScore < 0.99 {
		t.Fatalf("single candidate = %+v", results)
	}
}

func TestSimilarDefaultWeightsMatchLegacy(t *testing.T) {
	items := []model.Item{
		{ID: "query", Tags: []string{"shared"}, Genres: []string{"Drama"}, CommunityRating: 8},
		{ID: "same", Tags: []string{"shared"}, Genres: []string{"Drama"}, CommunityRating: 7},
		{ID: "other", Tags: []string{"other"}, Genres: []string{"Comedy"}, CommunityRating: 9},
	}
	ix := Build(items, nil)
	assertSimilarResults(t, ix.Similar("query", 10), legacySimilar(ix, "query", 10))
}

func TestSimilarDefaultWeightsIgnoreFeedbackChannels(t *testing.T) {
	items := []model.Item{
		{ID: "query", Tags: []string{"shared"}},
		{ID: "a", Tags: []string{"shared"}},
		{ID: "b", Tags: []string{"other"}},
	}
	ix := Build(items, nil)
	base := ix.Similar("query", 10)
	got := ix.SimilarInLibraryFiltered("query", 10, "", SimilarFeedback{
		Ratings:    map[string]float64{"a": 1, "b": 5},
		Acceptance: map[string]float64{"a": 0, "b": 1},
	}, nil)
	assertSameRankingAndScores(t, got, base)
}

func TestSimilarFeedbackZeroWeightsDoNotAffectScores(t *testing.T) {
	items := []model.Item{
		{ID: "query", Tags: []string{"shared"}},
		{ID: "a", Tags: []string{"shared"}},
		{ID: "b", Tags: []string{"other"}},
	}
	ix := Build(items, nil).WithSimilarityWeights(SimilarityWeights{Tag: 1, Rating: 0, Feedback: 0})
	base := ix.Similar("query", 10)
	got := ix.SimilarInLibraryFiltered("query", 10, "", SimilarFeedback{
		Ratings:    map[string]float64{"a": 5, "b": 1},
		Acceptance: map[string]float64{"a": 1, "b": 0},
	}, nil)
	assertSameRankingAndScores(t, got, base)
}

func TestSimilarRatingMovesCandidates(t *testing.T) {
	items := []model.Item{
		{ID: "query"},
		{ID: "a-low"},
		{ID: "m-neutral"},
		{ID: "z-high"},
	}
	ix := Build(items, nil).WithSimilarityWeights(SimilarityWeights{Rating: 1})
	results := ix.SimilarInLibraryFiltered("query", 10, "", SimilarFeedback{
		Ratings: map[string]float64{"a-low": 1, "z-high": 5},
	}, nil)
	assertResultIDs(t, results, "z-high", "m-neutral", "a-low")
	if results[0].RatingScore != 1 || results[1].RatingScore != 0.5 || results[2].RatingScore != 0 {
		t.Fatalf("rating scores = %+v", results)
	}
	if results[0].Score != 1 || results[1].Score != 0.5 || results[2].Score != 0 {
		t.Fatalf("scores = %+v", results)
	}
}

func TestSimilarFeedbackMovesCandidates(t *testing.T) {
	items := []model.Item{
		{ID: "query"},
		{ID: "a-low"},
		{ID: "m-neutral"},
		{ID: "z-high"},
	}
	ix := Build(items, nil).WithSimilarityWeights(SimilarityWeights{Feedback: 1})
	results := ix.SimilarInLibraryFiltered("query", 10, "", SimilarFeedback{
		Acceptance: map[string]float64{"a-low": 0.1, "z-high": 0.9},
	}, nil)
	assertResultIDs(t, results, "z-high", "m-neutral", "a-low")
	if results[0].FeedbackScore != 0.9 || results[1].FeedbackScore != 0.5 || results[2].FeedbackScore != 0.1 {
		t.Fatalf("feedback scores = %+v", results)
	}
}

func TestSimilarAllowedFiltering(t *testing.T) {
	items := []model.Item{
		{ID: "query"},
		{ID: "a"},
		{ID: "b"},
		{ID: "c"},
	}
	ix := Build(items, nil)
	allowed := map[string]struct{}{"a": {}, "c": {}}
	results := ix.SimilarInLibraryFiltered("query", 10, "", SimilarFeedback{}, allowed)
	assertResultIDs(t, results, "a", "c")

	if results := ix.SimilarInLibraryFiltered("query", 10, "", SimilarFeedback{}, map[string]struct{}{}); len(results) != 0 {
		t.Fatalf("empty allowed = %+v", results)
	}
	if results := ix.SimilarInLibraryFiltered("query", 10, "", SimilarFeedback{}, map[string]struct{}{"query": {}}); len(results) != 0 {
		t.Fatalf("query-only allowed = %+v", results)
	}
	if results := ix.SimilarInLibraryFiltered("query", 10, "", SimilarFeedback{}, nil); len(results) != 3 {
		t.Fatalf("nil allowed = %+v", results)
	}
}

func TestSimilarLibraryAndAllowedFiltering(t *testing.T) {
	items := []model.Item{
		{ID: "query", LibraryID: "source"},
		{ID: "a", LibraryID: "target"},
		{ID: "b", LibraryID: "target"},
		{ID: "c", LibraryID: "other"},
	}
	ix := Build(items, nil)
	allowed := map[string]struct{}{"b": {}, "c": {}}
	results := ix.SimilarInLibraryFiltered("query", 10, "target", SimilarFeedback{}, allowed)
	assertResultIDs(t, results, "b")
}

func TestSimilarAllowedFiltersPrefilterCandidates(t *testing.T) {
	items := make([]model.Item, similarPrefilterThreshold+1)
	items[0] = model.Item{ID: "query", Tags: []string{"shared"}}
	for index := 1; index < len(items); index++ {
		items[index] = model.Item{ID: fmt.Sprintf("item-%04d", index), Tags: []string{"shared"}}
	}
	ix := Build(items, nil)
	allowedID := "item-4321"
	results := ix.SimilarInLibraryFiltered("query", 10, "", SimilarFeedback{}, map[string]struct{}{allowedID: {}})
	assertResultIDs(t, results, allowedID)
}

func TestSimilarSingleCandidateKeepsAbsoluteFeedbackScores(t *testing.T) {
	items := []model.Item{
		{ID: "query"},
		{ID: "other"},
	}
	ix := Build(items, nil).WithSimilarityWeights(SimilarityWeights{Rating: 1, Feedback: 1})
	results := ix.SimilarInLibraryFiltered("query", 10, "", SimilarFeedback{
		Ratings:    map[string]float64{"other": 4},
		Acceptance: map[string]float64{"other": 0.8},
	}, nil)
	if len(results) != 1 {
		t.Fatalf("results = %+v", results)
	}
	if results[0].RatingScore != 0.75 || results[0].FeedbackScore != 0.8 || results[0].Score != 0.775 {
		t.Fatalf("single candidate = %+v", results[0])
	}
}

func TestSimilarityReasonsIncludeFeedback(t *testing.T) {
	items := []model.Item{
		{ID: "query", Tags: []string{"Shared"}},
		{ID: "other", Tags: []string{"Shared"}},
	}
	ix := Build(items, nil).WithSimilarityWeights(SimilarityWeights{Tag: 0.5, Rating: 0.25, Feedback: 0.25})
	results := ix.SimilarInLibraryFiltered("query", 10, "", SimilarFeedback{
		Ratings:    map[string]float64{"other": 4},
		Acceptance: map[string]float64{"other": 0.6},
	}, nil)
	if len(results) != 1 {
		t.Fatalf("results = %+v", results)
	}
	want := []string{"标签: Shared", "个人评分: 4.0", "推荐反馈: 高"}
	if fmt.Sprint(results[0].Reasons) != fmt.Sprint(want) {
		t.Fatalf("reasons = %v, want %v", results[0].Reasons, want)
	}
}

func TestSimilarityReasonsDoNotDisplaceExistingReasons(t *testing.T) {
	items := []model.Item{
		{ID: "query", Tags: []string{"one", "two"}, Genres: []string{"Drama", "Comedy"}},
		{ID: "other", Tags: []string{"one", "two"}, Genres: []string{"Drama", "Comedy"}},
	}
	ix := Build(items, nil)
	results := ix.SimilarInLibraryFiltered("query", 10, "", SimilarFeedback{
		Ratings:    map[string]float64{"other": 5},
		Acceptance: map[string]float64{"other": 1},
	}, nil)
	if len(results) != 1 {
		t.Fatalf("results = %+v", results)
	}
	want := []string{"标签: one", "标签: two", "题材: Drama", "题材: Comedy"}
	if fmt.Sprint(results[0].Reasons) != fmt.Sprint(want) {
		t.Fatalf("reasons = %v, want %v", results[0].Reasons, want)
	}
}

func TestFeatureLookup(t *testing.T) {
	items := []model.Item{{ID: "a", Fingerprint: "fa"}}
	features := []feature.Feature{
		featureValue("a", "fa", []float32{1, 0}, nil),
		{ItemID: ""},
	}
	ix := BuildWithFeatures(items, nil, features)
	value, ok := ix.Feature("a")
	if !ok || value.Fingerprint != "fa" {
		t.Fatalf("feature = %+v ok=%v", value, ok)
	}
	if _, ok := ix.Feature("missing"); ok {
		t.Fatal("missing feature should not exist")
	}
}

func assertResultIDs(t *testing.T, results []SimilarResult, want ...string) {
	t.Helper()
	if len(results) != len(want) {
		t.Fatalf("result count = %d, want %d: %+v", len(results), len(want), results)
	}
	for index := range want {
		if results[index].Item.ID != want[index] {
			t.Fatalf("result %d = %s, want %s: %+v", index, results[index].Item.ID, want[index], results)
		}
	}
}

func assertSameRankingAndScores(t *testing.T, got, want []SimilarResult) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("result count = %d, want %d", len(got), len(want))
	}
	for index := range want {
		left, right := got[index], want[index]
		if left.Item.ID != right.Item.ID || left.Score != right.Score ||
			left.VisualScore != right.VisualScore || left.RhythmScore != right.RhythmScore ||
			left.AudioScore != right.AudioScore || left.TagScore != right.TagScore ||
			left.GenreScore != right.GenreScore || left.CastScore != right.CastScore ||
			left.Duplicate != right.Duplicate || left.PhashDistance != right.PhashDistance {
			t.Fatalf("result %d = %+v, want %+v", index, left, right)
		}
	}
}

func featureValue(id, fingerprint string, visual []float32, hashes []uint64) feature.Feature {
	return feature.Feature{
		ItemID:      id,
		Fingerprint: fingerprint,
		Version:     feature.Version,
		Visual:      visual,
		Rhythm:      []float32{1, 0},
		Audio:       []float32{1, 0},
		FramePHash:  hashes,
		Status:      "ok",
	}
}

// 扫描指纹变化（sidecar 或算法调整）不应该让已分析统计归零：特征按媒体身份判定。
func TestAnalyzedCountSurvivesScanFingerprintChange(t *testing.T) {
	items := []model.Item{{
		ID: "a", Name: "A", LibraryID: "lib", Type: model.TypeMovie,
		Fingerprint: "scan-1", Path: "/media/a.mkv", SizeBytes: 100,
	}}
	value := featureValue("a", "scan-1", []float32{1, 0, 0}, nil)
	value.MediaFingerprint = feature.MediaFingerprintOf(items[0])
	base := BuildWithFeatures(items, nil, []feature.Feature{value})
	if stats := base.Stats(); stats.Analyzed != 1 {
		t.Fatalf("analyzed = %d, want 1", stats.Analyzed)
	}
	rescanned := []model.Item{items[0]}
	rescanned[0].Fingerprint = "scan-2"
	if stats := BuildWithFeatures(rescanned, nil, []feature.Feature{value}).Stats(); stats.Analyzed != 1 {
		t.Fatalf("analyzed after scan change = %d, want 1", stats.Analyzed)
	}
	replaced := []model.Item{rescanned[0]}
	replaced[0].MediaMtimeNS = 1000
	if stats := BuildWithFeatures(replaced, nil, []feature.Feature{value}).Stats(); stats.Analyzed != 0 {
		t.Fatalf("analyzed after media change = %d, want 0", stats.Analyzed)
	}
	if stats := base.WithUpsertedItem(replaced[0]).Stats(); stats.Analyzed != 0 {
		t.Fatalf("incremental analyzed after media change = %d, want 0", stats.Analyzed)
	}
}
