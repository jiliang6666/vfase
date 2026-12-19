package index

import (
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"vfast/internal/feature"
	"vfast/internal/model"
)

func TestWave2CompiledFeedbackParityAndBranches(t *testing.T) {
	items := []model.Item{
		{
			ID:        "it-exact",
			LibraryID: "lib-1",
			Type:      model.TypeMovie,
			Name:      "Exact",
			Tags:      []string{"TagA", "TagB", "TagDeep"},
			Genres:    []string{"GenreA", "GenreDeep"},
			People: []model.ItemPerson{
				{PersonID: "p-lower", Name: "Alice", Role: "Actor"},
				{PersonID: "p-dir", Name: "Director", Role: "Director"},
			},
			Series:      "Series One",
			Studios:     []string{"Studio One"},
			DateCreated: "2026-01-01T00:00:00Z",
		},
		{
			ID:        "it-mixed",
			LibraryID: "lib-1",
			Type:      model.TypeMovie,
			Name:      "Mixed",
			Tags:      []string{"TagB"},
			Genres:    []string{"GenreB"},
			People: []model.ItemPerson{
				{PersonID: "P-MIXED", Name: "Bob", Role: "Actor"},
				{Name: "InlineOnly", Role: "Actor"},
			},
		},
		{
			ID:        "it-hide-item",
			LibraryID: "lib-1",
			Type:      model.TypeMovie,
			Name:      "HiddenByID",
			Tags:      []string{"Clean"},
		},
		{
			ID:        "it-hide-tag",
			LibraryID: "lib-1",
			Type:      model.TypeMovie,
			Name:      "HiddenByTag",
			Tags:      []string{"HiddenTag"},
		},
		{
			ID:        "it-hide-genre",
			LibraryID: "lib-1",
			Type:      model.TypeMovie,
			Name:      "HiddenByGenre",
			Genres:    []string{"HiddenGenre"},
		},
	}
	people := []model.Person{
		{ID: "p-lower", Name: "Alice", OriginalName: "アリス"},
		{ID: "P-MIXED", Name: "Bob", OriginalName: "ボブ"},
	}

	ix := Build(items, people)

	feedbacks := []SimilarFeedback{
		{
			HiddenItems:      map[string]struct{}{"it-hide-item": {}},
			HiddenTags:       map[string]struct{}{"hiddentag": {}},
			HiddenGenres:     map[string]struct{}{"hiddengenre": {}},
			HiddenPeople:     map[string]struct{}{"alice": {}, "  ": {}, "p-dir": {}, "inlineonly": {}},
			TagDownweight:    map[string]float64{"tagb": 0.2, "tagdeep": 0.2, "bad": 0},
			GenreDownweight:  map[string]float64{"genreb": 0.5, "genredeep": 0.2, "bad": 1.2},
			PersonDownweight: map[string]float64{"p-lower": 0.5, "p-mixed": 0.4, "ボブ": 0.5, "bad": 0},
		},
		{
			// Exact lowercase PersonID only -> exercises zero-alloc fast penalty path + minDislikePenaltyMultiplier clamp.
			TagDownweight:    map[string]float64{"taga": 0.2, "tagb": 0.2, "tagdeep": 0.2},
			GenreDownweight:  map[string]float64{"genrea": 0.2, "genredeep": 0.2},
			PersonDownweight: map[string]float64{"p-lower": 0.2},
		},
		{
			// PersonDownweight via unmatched text name triggers fallback check cleanly.
			PersonDownweight: map[string]float64{"inlineonly": 0.3},
		},
	}

	for caseIdx, fb := range feedbacks {
		cf := ix.compileFeedback(fb)
		for pos := range ix.items {
			it := ix.items[pos]
			wantHidden := fb.IsHiddenItem(it)
			gotHidden := cf.isHidden(pos, it)
			if gotHidden != wantHidden {
				t.Fatalf("case %d item %s: isHidden=%v, want %v", caseIdx, it.ID, gotHidden, wantHidden)
			}
			wantPenalty := fb.PenaltyMultiplier(it)
			gotPenalty := cf.penaltyMultiplier(pos, &it, ix)
			if math.Abs(gotPenalty-wantPenalty) > 1e-9 {
				t.Fatalf("case %d item %s: penalty=%v, want %v", caseIdx, it.ID, gotPenalty, wantPenalty)
			}
		}
		if got, want := cf.penaltyMultiplier(-1, &items[0], ix), fb.PenaltyMultiplier(items[0]); math.Abs(got-want) > 1e-9 {
			t.Fatalf("case %d ordinal -1: penalty=%v, want %v", caseIdx, got, want)
		}
	}
}

func TestWave2RecommendCacheLRUAndKeyIsolation(t *testing.T) {
	var nilCache *recommendCache
	if _, _, _, ok := nilCache.get([32]byte{}); ok {
		t.Fatal("expected nil cache miss")
	}
	nilCache.put([32]byte{}, nil, nil, nil)

	c := newRecommendCache()
	for i := 0; i < recommendCacheCapacity+5; i++ {
		var k [32]byte
		k[0] = byte(i)
		c.put(k, nil, []int{i}, nil)
	}
	var refreshKey [32]byte
	refreshKey[0] = 10
	c.put(refreshKey, nil, []int{999}, nil)
	if _, seeds, _, ok := c.get(refreshKey); !ok || len(seeds) != 1 || seeds[0] != 999 {
		t.Fatalf("expected updated key 10 in cache, got ok=%v seeds=%v", ok, seeds)
	}
	if _, _, _, ok := c.get([32]byte{0}); ok {
		t.Fatal("expected key 0 to be evicted from bounded cache")
	}

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	baseOpts := RecommendOptions{
		Now:     now,
		Exclude: map[string]struct{}{"ex-1": {}},
		Feedback: SimilarFeedback{
			Ratings:          map[string]float64{"s1": 0.9},
			Acceptance:       map[string]float64{"s1": 0.8},
			HiddenItems:      map[string]struct{}{"h1": {}},
			HiddenPeople:     map[string]struct{}{"hp": {}},
			HiddenTags:       map[string]struct{}{"ht": {}},
			HiddenGenres:     map[string]struct{}{"hg": {}},
			PersonDownweight: map[string]float64{"dp": 0.5},
			TagDownweight:    map[string]float64{"dt": 0.5},
			GenreDownweight:  map[string]float64{"dg": 0.5},
		},
	}
	seeds := []RecommendSeed{{ItemID: "s1", Weight: 1}}
	k1 := recommendCacheKey(seeds, baseOpts, now)
	altOpts := baseOpts
	altOpts.Now = now.Add(time.Minute)
	k2 := recommendCacheKey(seeds, altOpts, now)
	if k1 == k2 {
		t.Fatal("expected distinct cache keys for different Now timestamps")
	}
	zeroNowOpts := baseOpts
	zeroNowOpts.Now = time.Time{}
	if recommendCacheKey(seeds, zeroNowOpts, now) == recommendCacheKey(seeds, zeroNowOpts, now.Add(time.Minute)) {
		t.Fatal("expected distinct cache keys for different implicit Now minute buckets")
	}

	items := make([]model.Item, 0, 20)
	features := make([]feature.Feature, 0, 20)
	for i := 0; i < 20; i++ {
		id := fmt.Sprintf("rec-%02d", i)
		items = append(items, model.Item{
			ID:        id,
			LibraryID: "lib-rec",
			Type:      model.TypeMovie,
			Name:      "Rec " + id,
			Tags:      []string{"common", fmt.Sprintf("t%d", i%3)},
			Series:    "RecSeries",
			Studios:   []string{"RecStudio"},
			People:    []model.ItemPerson{{PersonID: "p-rec", Name: "RecActor", Role: "Actor"}},
		})
		features = append(features, feature.Feature{
			ItemID: id,
			Visual: []float32{1, float32(i) * 0.05, 0.2, 0.3, 0.4},
		})
	}
	ix := BuildWithFeatures(items, []model.Person{{ID: "p-rec", Name: "RecActor"}}, features)
	full, err := ix.Recommend([]RecommendSeed{{ItemID: "rec-00", Weight: 1}}, RecommendOptions{Now: now, Limit: 10})
	if err != nil {
		t.Fatalf("full Recommend failed: %v", err)
	}
	page1, err := ix.Recommend([]RecommendSeed{{ItemID: "rec-00", Weight: 1}}, RecommendOptions{Now: now, Limit: 4})
	if err != nil {
		t.Fatalf("page1 Recommend failed: %v", err)
	}
	page2, err := ix.Recommend([]RecommendSeed{{ItemID: "rec-00", Weight: 1}}, RecommendOptions{Now: now, Limit: 6, Cursor: page1.NextCursor})
	if err != nil {
		t.Fatalf("page2 Recommend failed: %v", err)
	}
	if len(page1.Items) != 4 || len(page2.Items) != 6 || len(full.Items) != 10 {
		t.Fatalf("unexpected page counts: p1=%d p2=%d full=%d", len(page1.Items), len(page2.Items), len(full.Items))
	}
	for i, hit := range page2.Items {
		if hit.Item.ID != full.Items[4+i].Item.ID {
			t.Fatalf("page2 item %d = %s, want %s", i, hit.Item.ID, full.Items[4+i].Item.ID)
		}
	}

	// Non-ordinal Series/Studio fallback.
	if got := ix.profileSeriesStudioOrdinal(-1, model.Item{Series: "RecSeries", Studios: []string{"RecStudio"}}, map[string]float64{"recseries": 1}, map[string]float64{"recstudio": 1}); got != 1 {
		t.Fatalf("profileSeriesStudioOrdinal(-1) = %v, want 1", got)
	}
	// Unknown ordinal cast fallback.
	if got := ix.profileCastSimilarityOrdinal(-1, items[0], map[string]float64{"p-rec": 1}, map[string]struct{}{}); got <= 0 {
		t.Fatalf("profileCastSimilarityOrdinal(-1) = %v, want > 0", got)
	}

	if got := dotUnit32(nil, []float32{1}); got != 0 {
		t.Fatalf("dotUnit32 empty = %v, want 0", got)
	}
	if got := dotUnit32([]float32{1, 1, 1, 1, 1}, []float32{1, 1, 1, 1, 1}); got != 1 {
		t.Fatalf("dotUnit32 clamp high = %v, want 1", got)
	}
	if got := dotUnit32([]float32{-1, -1, -1}, []float32{1, 1, 1}); got != -1 {
		t.Fatalf("dotUnit32 clamp low = %v, want -1", got)
	}
}

func TestWave2TopKSimilarCandidatesHeapParity(t *testing.T) {
	const count = 160
	items := make([]model.Item, count)
	features := make([]feature.Feature, count)
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("sim-%03d", i)
		vis := []float32{1, float32(i%17) * 0.03, float32(i%11) * 0.02, 0.5, 0.25}
		if i == 1 || i == 2 {
			vis = []float32{1, 0, 0, 0, 0}
		}
		items[i] = model.Item{
			ID:        id,
			LibraryID: "lib-1",
			Type:      model.TypeMovie,
			Name:      "Sim " + id,
			Tags:      []string{"shared", fmt.Sprintf("tag-%d", i%5)},
			Genres:    []string{"drama"},
			People:    []model.ItemPerson{{PersonID: fmt.Sprintf("p-%d", i%4), Name: "Actor", Role: "Actor"}},
		}
		features[i] = feature.Feature{
			ItemID: id,
			Visual: vis,
			Rhythm: []float32{0.5, float32(i%7) * 0.1},
			Audio:  []float32{0.3, 0.4, float32(i%5) * 0.1},
		}
	}
	ix := BuildWithFeatures(items, nil, features)

	hits := ix.SimilarInLibraryFiltered("sim-000", 7, "", SimilarFeedback{}, nil)
	allHits := ix.SimilarInLibraryFiltered("sim-000", count, "", SimilarFeedback{}, nil)
	if len(hits) != 7 || len(allHits) < 20 {
		t.Fatalf("unexpected hit counts: top=%d all=%d", len(hits), len(allHits))
	}
	for i := range hits {
		if hits[i].Item.ID != allHits[i].Item.ID {
			t.Fatalf("heap top-%d mismatch at index %d: got %s, want %s", 7, i, hits[i].Item.ID, allHits[i].Item.ID)
		}
	}

	candidates := make([]similarityCandidate, count-1)
	for i := 1; i < count; i++ {
		candidates[i-1] = similarityCandidate{
			ordinal:   i,
			score:     float64(i%25) * 0.04,
			duplicate: i%37 == 0,
		}
		candidates[i-1].values[similarityVisual] = float64(i%13) * 0.05
	}
	gotHeap := ix.topKSimilarCandidates(slices.Clone(candidates), 12)
	wantSort := ix.topKSimilarCandidates(slices.Clone(candidates), count)
	if len(gotHeap) != 12 {
		t.Fatalf("gotHeap len=%d, want 12", len(gotHeap))
	}
	for i := range gotHeap {
		if gotHeap[i].ordinal != wantSort[i].ordinal {
			t.Fatalf("direct heap mismatch at %d: got %d, want %d", i, gotHeap[i].ordinal, wantSort[i].ordinal)
		}
	}
}

func TestWave2ContentStatsBranches(t *testing.T) {
	var nilIX *Index
	if got := nilIX.ContentSummary(); got != (ContentStats{}) {
		t.Fatalf("nil ContentSummary = %+v", got)
	}
	if got := nilIX.ContentSummaryForLibrary("lib-1"); got != (ContentStats{}) {
		t.Fatalf("nil ContentSummaryForLibrary = %+v", got)
	}

	one := 1
	items := []model.Item{
		{ID: "m1", LibraryID: "lib-a", Type: model.TypeMovie, OriginalTitle: "Orig Movie"},
		{ID: "m2", LibraryID: "lib-a", Type: model.TypeMovie, Path: "/movies/stem-only.mp4"},
		{ID: "s1", LibraryID: "lib-a", Type: model.TypeSeries, Name: "Show A", Folder: "/shows/a"},
		{ID: "e1", LibraryID: "lib-a", Type: model.TypeEpisode, Series: "Show A", SeasonNumber: &one, EpisodeNumber: &one},
		{ID: "e2", LibraryID: "lib-a", Type: model.TypeEpisode, Series: "Show A", Name: "Show A S01E02", Folder: "/shows/a"},
		{ID: "legacy-ep", LibraryID: "lib-b", Type: model.TypeMovie, Name: "Show B 第2集", Folder: "/shows/b"},
		{ID: "legacy-num", LibraryID: "lib-b", Type: model.TypeMovie, Name: "Show C - 01 - Pilot", Folder: "/shows/c"},
		{ID: "other", LibraryID: "lib-b", Type: "Trailer", Name: "Trailer 1"},
	}
	ix := Build(items, nil)
	if got := ix.ContentSummaryForLibrary("  lib-a "); got.PlayableItems != 4 || got.Titles != 3 {
		t.Fatalf("lib-a stats = %+v, want {PlayableItems:4 Titles:3}", got)
	}
	if got := ix.ContentSummaryForLibrary("missing"); got != (ContentStats{}) {
		t.Fatalf("missing lib stats = %+v, want zero", got)
	}

	updated := ix.WithMutations([]Mutation{
		{Upsert: &model.Item{ID: "m3", LibraryID: "lib-b", Type: model.TypeMovie, Name: "Added"}},
		{DeleteID: "m2"},
	})
	expected := Build([]model.Item{
		items[0], items[2], items[3], items[4], items[5], items[6], items[7],
		{ID: "m3", LibraryID: "lib-b", Type: model.TypeMovie, Name: "Added"},
	}, nil)
	if updated.ContentSummary() != expected.ContentSummary() {
		t.Fatalf("incremental ContentSummary=%+v != rebuilt=%+v", updated.ContentSummary(), expected.ContentSummary())
	}
	for _, lib := range []string{"lib-a", "lib-b"} {
		if updated.ContentSummaryForLibrary(lib) != expected.ContentSummaryForLibrary(lib) {
			t.Fatalf("incremental %s=%+v != rebuilt=%+v", lib, updated.ContentSummaryForLibrary(lib), expected.ContentSummaryForLibrary(lib))
		}
	}
}
