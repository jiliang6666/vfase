package index

import (
	"testing"

	"vfast/internal/feature"
	"vfast/internal/model"
)

func TestSimilarPrefersContentOverSharedActor(t *testing.T) {
	items := []model.Item{
		{ID: "q", Name: "Query", Type: model.TypeMovie, Fingerprint: "fq",
			Tags: []string{"outdoor", "night"}, Genres: []string{"Drama"},
			People: []model.ItemPerson{{PersonID: "a1", Type: model.RoleActor}}},
		{ID: "visual", Name: "Visual", Type: model.TypeMovie, Fingerprint: "fv",
			Tags: []string{"indoor"}, Genres: []string{"Comedy"},
			People: []model.ItemPerson{{PersonID: "a2", Type: model.RoleActor}}},
		{ID: "actor", Name: "Actor", Type: model.TypeMovie, Fingerprint: "fa",
			Tags: []string{"indoor"}, Genres: []string{"Comedy"},
			People: []model.ItemPerson{{PersonID: "a1", Type: model.RoleActor}}},
		{ID: "tag", Name: "Tag", Type: model.TypeMovie, Fingerprint: "ft",
			Tags: []string{"outdoor", "night"}, Genres: []string{"Drama"},
			People: []model.ItemPerson{{PersonID: "a3", Type: model.RoleActor}}},
		{ID: "duplicate", Name: "Duplicate", Type: model.TypeMovie, Fingerprint: "fd",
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
