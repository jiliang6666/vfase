package index

import (
	"testing"

	"vfast/internal/feature"
	"vfast/internal/model"
)

func TestScoreProfileAffinityMetadataAndFeatures(t *testing.T) {
	var nilIndex *Index
	if got := nilIndex.ScoreProfileAffinity(nil, ProfileAffinityOptions{}); got != nil {
		t.Fatalf("nil index should return nil, got %v", got)
	}

	items := []model.Item{
		{
			ID: "fav-1", LibraryID: "lib-a", Type: model.TypeMovie, Name: "Fav 1", Fingerprint: "fp-fav",
			Genres: []string{"Action"}, Tags: []string{"outdoor", "4K"}, Studios: []string{"StudioA"}, Series: "Alpha",
			People: []model.ItemPerson{{PersonID: "p-fav", Name: "FavActor", Type: model.RoleActor}},
		},
		{
			ID: "match-1", LibraryID: "lib-a", Type: model.TypeMovie, Name: "Match 1", Fingerprint: "fp-match",
			Genres: []string{"Action"}, Tags: []string{"outdoor", "4K"}, Studios: []string{"StudioA"}, Series: "Alpha",
			People: []model.ItemPerson{{PersonID: "p-fav", Name: "FavActor", Type: model.RoleActor}},
		},
		{
			ID: "cold-1", LibraryID: "lib-a", Type: model.TypeMovie, Name: "Cold 1", Fingerprint: "fp-cold",
			Genres: []string{"Documentary"}, Tags: []string{"silent"}, Studios: []string{"StudioZ"},
			People: []model.ItemPerson{{PersonID: "p-cold", Name: "ColdActor", Type: model.RoleActor}},
		},
		{
			ID: "other-lib", LibraryID: "lib-b", Type: model.TypeMovie, Name: "Other Lib",
			Genres: []string{"Action"}, Tags: []string{"outdoor"},
		},
		{
			ID: "ep-1", LibraryID: "lib-a", Type: model.TypeEpisode, Name: "Episode 1",
		},
	}
	people := []model.Person{
		{ID: "p-fav", Name: "FavActor"},
		{ID: "p-cold", Name: "ColdActor"},
	}
	features := []feature.Feature{
		{ItemID: "fav-1", Fingerprint: "fp-fav", Version: feature.Version, Status: "ok",
			Visual: []float32{1, 0, 0}, Rhythm: []float32{1, 0}, Audio: []float32{1, 0}},
		{ItemID: "match-1", Fingerprint: "fp-match", Version: feature.Version, Status: "ok",
			Visual: []float32{0.98, 0.1, 0}, Rhythm: []float32{0.99, 0.1}, Audio: []float32{0.99, 0.1}},
		{ItemID: "cold-1", Fingerprint: "fp-cold", Version: feature.Version, Status: "ok",
			Visual: []float32{0, 1, 0}, Rhythm: []float32{0, 1}, Audio: []float32{0, 1}},
	}

	ix := BuildWithFeatures(items, people, features)

	// 无种子且无收藏演员时返回 nil。
	if got := ix.ScoreProfileAffinity(nil, ProfileAffinityOptions{}); got != nil {
		t.Fatalf("empty profile should return nil, got %v", got)
	}

	// 按收藏影片 + 收藏演员打分，限定 lib-a。
	scores := ix.ScoreProfileAffinity(
		[]RecommendSeed{{ItemID: "fav-1", Weight: 1.0}},
		ProfileAffinityOptions{
			LibraryIDs:       []string{"lib-a"},
			FavoriteActorIDs: map[string]struct{}{"p-fav": {}, "": {}},
		},
	)
	if len(scores) != 3 {
		t.Fatalf("expected 3 movie scores in lib-a, got %d", len(scores))
	}
	if _, ok := scores["other-lib"]; ok {
		t.Fatalf("other-lib should be excluded by LibraryIDs filter")
	}
	if _, ok := scores["ep-1"]; ok {
		t.Fatalf("episode should not be scored")
	}
	matchScore := scores["match-1"]
	coldScore := scores["cold-1"]
	if matchScore.Score <= coldScore.Score {
		t.Fatalf("expected match-1 (%.4f) > cold-1 (%.4f)", matchScore.Score, coldScore.Score)
	}
	if matchScore.SeedMatches == 0 || len(matchScore.Reasons) == 0 {
		t.Fatalf("expected match-1 seed matches and reasons, got %+v", matchScore)
	}
	if coldScore.SeedMatches != 0 {
		t.Fatalf("expected cold-1 seed matches 0, got %d", coldScore.SeedMatches)
	}

	// 仅靠收藏演员（无收藏影片种子）时也能产出亲和度。
	actorOnly := ix.ScoreProfileAffinity(nil, ProfileAffinityOptions{
		LibraryIDs:       []string{"lib-a"},
		FavoriteActorIDs: map[string]struct{}{"p-fav": {}},
	})
	if actorOnly["match-1"].Score <= actorOnly["cold-1"].Score {
		t.Fatalf("actor-only affinity should rank match-1 above cold-1: %+v vs %+v", actorOnly["match-1"], actorOnly["cold-1"])
	}

	// 有效通道权重全为 0 时自动均分，不至于恒为 0。
	zeroWeighted := ix.WithSimilarityWeights(SimilarityWeights{Quality: 1})
	fallbackScores := zeroWeighted.ScoreProfileAffinity(
		[]RecommendSeed{{ItemID: "fav-1", Weight: 1.0}},
		ProfileAffinityOptions{LibraryIDs: []string{"lib-a"}},
	)
	if fallbackScores["match-1"].Score <= fallbackScores["cold-1"].Score {
		t.Fatalf("zero-weight fallback should still separate match-1 and cold-1: %+v vs %+v",
			fallbackScores["match-1"], fallbackScores["cold-1"])
	}

	// 空媒体库返回空映射（非 nil）。
	emptyLib := ix.ScoreProfileAffinity(
		[]RecommendSeed{{ItemID: "fav-1", Weight: 1.0}},
		ProfileAffinityOptions{LibraryIDs: []string{"nonexistent-lib"}},
	)
	if emptyLib == nil || len(emptyLib) != 0 {
		t.Fatalf("expected empty non-nil map for empty library, got %v", emptyLib)
	}
}
