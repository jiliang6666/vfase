package index

import (
	"fmt"
	"sort"
	"testing"

	"vfast/internal/feature"
	"vfast/internal/model"
)

func legacySimilar(ix *Index, itemID string, limit int) []SimilarResult {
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
			ordinal: ix.itemIndex[other.ID],
			values: [similarityChannelCount]float64{
				similarityVisual:       -2,
				similarityRhythm:       -2,
				similarityAudio:        -2,
				similarityTag:          idfCosine(item.Tags, other.Tags, ix.tagIDF),
				similarityGenre:        idfCosine(item.Genres, other.Genres, ix.genreIDF),
				similarityCast:         ix.castSimilarity(item, other),
				similaritySeriesStudio: seriesStudioSimilarity(item, other),
				similarityQuality:      qualityScore(other),
			},
		}
		candidate.sharedCast = candidate.values[similarityCast] > 0
		if queryHasFeature {
			if otherFeature, ok := ix.usableFeature(other); ok {
				candidate.values[similarityVisual] = cosine(queryFeature.Visual, otherFeature.Visual)
				candidate.values[similarityRhythm] = cosine(queryFeature.Rhythm, otherFeature.Rhythm)
				candidate.values[similarityAudio] = cosine(queryFeature.Audio, otherFeature.Audio)
				candidate.duplicate, candidate.phashDistance = queryFeature.NearDuplicate(otherFeature)
			}
		}
		candidates = append(candidates, candidate)
	}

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
			ix.weights.Quality*candidate.values[similarityQuality]
		if candidate.duplicate {
			candidate.score = 1
		}
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].duplicate != candidates[j].duplicate {
			return candidates[i].duplicate
		}
		left, right := round4(candidates[i].score), round4(candidates[j].score)
		if left != right {
			return left > right
		}
		leftVisual := round4(candidates[i].values[similarityVisual])
		rightVisual := round4(candidates[j].values[similarityVisual])
		if leftVisual != rightVisual {
			return leftVisual > rightVisual
		}
		return ix.items[candidates[i].ordinal].ID < ix.items[candidates[j].ordinal].ID
	})
	if len(candidates) > limit {
		candidates = candidates[:limit]
	}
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
			Duplicate:     candidate.duplicate,
			PhashDistance: candidate.phashDistance,
			Reasons:       ix.similarityReasons(item, other, candidate),
		})
	}
	return results
}

func assertSimilarResults(t *testing.T, got, want []SimilarResult) {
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
			left.Duplicate != right.Duplicate || left.PhashDistance != right.PhashDistance ||
			fmt.Sprint(left.Reasons) != fmt.Sprint(right.Reasons) {
			t.Fatalf("result %d = %+v, want %+v", index, left, right)
		}
	}
}

func TestSimilarVectorBlocksMatchReference(t *testing.T) {
	items := []model.Item{
		{
			ID: "q", Name: "Query", Series: "Series A", Fingerprint: "fq",
			Tags: []string{"outdoor", "night"}, Genres: []string{"Drama"},
			Studios: []string{"Studio A"},
			People:  []model.ItemPerson{{PersonID: "a1", Type: model.RoleActor}},
		},
		{
			ID: "same", Name: "Same", Series: "series a", Fingerprint: "fs",
			Tags: []string{"outdoor"}, Genres: []string{"Drama"},
			Studios: []string{"studio a"},
			People:  []model.ItemPerson{{PersonID: "a1", Type: model.RoleActor}},
		},
		{
			ID: "short", Name: "Short", Fingerprint: "fh",
			Tags: []string{"night"}, Genres: []string{"Comedy"},
			People: []model.ItemPerson{{PersonID: "a2", Type: model.RoleActor}},
		},
		{
			ID: "metadata", Name: "Metadata", Fingerprint: "fm",
			Tags: []string{"outdoor"}, Genres: []string{"Drama"},
			People: []model.ItemPerson{{PersonID: "a2", Type: model.RoleActor}},
		},
	}
	features := []feature.Feature{
		featureValue("q", "fq", []float32{1, 0, 0}, []uint64{0xffffffffffffffff, 0xaaaaaaaaaaaaaaaa}),
		featureValue("same", "fs", []float32{1, 0, 0}, []uint64{0xffffffffffffffff, 0xaaaaaaaaaaaaaaaa}),
		{
			ItemID: "short", Fingerprint: "fh", Version: feature.Version, Status: "ok",
			Visual: []float32{1}, Rhythm: []float32{0, 1}, Audio: []float32{0, 0, 1},
		},
		featureValue("metadata", "fm", []float32{0, 1, 0}, []uint64{0x5555555555555555}),
	}
	ix := BuildWithFeatures(items, nil, features)
	assertSimilarResults(t, ix.Similar("q", 10), legacySimilar(ix, "q", 10))
}

func TestBitsetOperations(t *testing.T) {
	set := makeBitset(130)
	set.set(0)
	set.set(63)
	set.set(64)
	set.set(129)
	if got := set.count(); got != 4 {
		t.Fatalf("count = %d", got)
	}
	for _, index := range []int{0, 63, 64, 129} {
		if !set.contains(index) {
			t.Fatalf("missing bit %d", index)
		}
	}
	if set.contains(-1) || set.contains(130) {
		t.Fatal("out-of-range bit should not be set")
	}

	var visited []int
	set.forEach(func(index int) { visited = append(visited, index) })
	if fmt.Sprint(visited) != "[0 63 64 129]" {
		t.Fatalf("forEach = %v", visited)
	}

	other := makeBitset(130)
	other.set(64)
	other.set(65)
	union := set.clone()
	union.union(other)
	if got := union.count(); got != 5 {
		t.Fatalf("union count = %d", got)
	}
	intersection := set.clone()
	intersection.intersect(other)
	if intersection.count() != 1 || !intersection.contains(64) {
		t.Fatalf("intersection = %v", intersection)
	}
}

func TestSparsePostingsRemainQueryable(t *testing.T) {
	items := make([]model.Item, 1000)
	for index := range items {
		items[index] = model.Item{ID: fmt.Sprintf("item-%04d", index)}
	}
	items[500].Tags = []string{"rare"}
	items[500].People = []model.ItemPerson{{PersonID: "rare-person", Type: model.RoleActor}}
	ix := Build(items, nil)

	posting := ix.tagBits["rare"]
	if posting == nil || posting.indexes == nil {
		t.Fatal("rare tag should keep sparse postings")
	}
	if posting.count != 1 || !posting.contains(500) || posting.contains(499) {
		t.Fatalf("sparse posting = %+v", posting)
	}
	for _, query := range []Query{
		{Tags: []string{"rare"}, Limit: 10},
		{PersonID: "rare-person", Limit: 10},
	} {
		page, err := ix.Items(query)
		if err != nil {
			t.Fatal(err)
		}
		if len(page.Items) != 1 || page.Items[0].ID != "item-0500" {
			t.Fatalf("query %+v = %v", query, itemIDs(page.Items))
		}
	}
}

func TestItemsBitsetFiltersKeepSemantics(t *testing.T) {
	items := []model.Item{
		{ID: "a", Name: "A", Type: model.TypeMovie, Genres: []string{"Drama"}},
		{ID: "b", Name: "B", Type: model.TypeSeries, Genres: []string{"Comedy"}},
		{ID: "c", Name: "C", Type: model.TypeMovie, Genres: []string{"Drama", "Comedy"}},
	}
	ix := Build(items, nil)

	page, err := ix.Items(Query{Genres: []string{"missing", "Comedy"}, Limit: 10, WithTotal: true})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 2 || len(page.Items) != 2 {
		t.Fatalf("union total/items = %d/%v", page.Total, itemIDs(page.Items))
	}

	page, err = ix.Items(Query{Type: model.TypeSeries, Genres: []string{"Drama"}, Limit: 10, WithTotal: true})
	if err != nil {
		t.Fatal(err)
	}
	if page.Total != 0 || len(page.Items) != 0 {
		t.Fatalf("empty intersection = %+v", page)
	}
}

func TestSimilarLargeLibraryPrefilterStillFindsRelated(t *testing.T) {
	items := make([]model.Item, 0, similarPrefilterThreshold+101)
	items = append(items, model.Item{
		ID: "q", Name: "Query", LibraryID: "source", Tags: []string{"shared"}, Genres: []string{"Drama"},
		Studios: []string{"Studio A"},
	})
	for i := 0; i < 100; i++ {
		libraryID := "source"
		if i >= 80 {
			libraryID = "target"
		}
		items = append(items, model.Item{
			ID:        fmt.Sprintf("related-%03d", i),
			Name:      fmt.Sprintf("Related %03d", i),
			LibraryID: libraryID,
			Tags:      []string{"shared"},
			Genres:    []string{"Drama"},
			Studios:   []string{"Studio A"},
		})
	}
	items = append(items, model.Item{ID: "target-unrelated", LibraryID: "target"})
	for len(items) <= similarPrefilterThreshold {
		index := len(items)
		items = append(items, model.Item{
			ID:     fmt.Sprintf("unrelated-%04d", index),
			Name:   fmt.Sprintf("Unrelated %04d", index),
			Genres: []string{"Comedy"},
		})
	}
	ix := Build(items, nil)

	queryOrdinal := ix.itemIndex["q"]
	ordinals, prefiltered := ix.similarCandidateOrdinals(queryOrdinal, 5, "")
	if !prefiltered {
		t.Fatal("large library should use candidate prefilter")
	}
	if len(ordinals) >= len(ix.items)-1 {
		t.Fatalf("prefilter did not reduce candidates: %d", len(ordinals))
	}
	for _, ordinal := range ordinals {
		if ix.items[ordinal].Tags[0] != "shared" {
			t.Fatalf("unrelated candidate leaked through: %s", ix.items[ordinal].ID)
		}
	}
	results := ix.Similar("q", 10)
	if len(results) != 10 {
		t.Fatalf("results = %d", len(results))
	}
	for _, result := range results {
		if result.Item.Tags[0] != "shared" {
			t.Fatalf("unrelated result: %s", result.Item.ID)
		}
	}

	ordinals, prefiltered = ix.similarCandidateOrdinals(queryOrdinal, 5, "source")
	if !prefiltered || len(ordinals) != 80 {
		t.Fatalf("source candidates = %d, prefiltered = %t", len(ordinals), prefiltered)
	}
	for _, ordinal := range ordinals {
		if ordinal == queryOrdinal || ix.items[ordinal].LibraryID != "source" {
			t.Fatalf("unexpected source candidate: %s", ix.items[ordinal].ID)
		}
	}

	ordinals, prefiltered = ix.similarCandidateOrdinals(queryOrdinal, 5, "target")
	if prefiltered || len(ordinals) != 21 {
		t.Fatalf("target candidates = %d, prefiltered = %t", len(ordinals), prefiltered)
	}
	for _, ordinal := range ordinals {
		if ix.items[ordinal].LibraryID != "target" {
			t.Fatalf("unexpected target candidate: %s", ix.items[ordinal].ID)
		}
	}
}

func TestSimilarLargeLibraryFallsBackWithoutSignal(t *testing.T) {
	items := make([]model.Item, similarPrefilterThreshold+1)
	for index := range items {
		items[index] = model.Item{ID: fmt.Sprintf("item-%05d", index)}
	}
	ix := Build(items, nil)
	ordinals, prefiltered := ix.similarCandidateOrdinals(ix.itemIndex["item-00000"], 5, "")
	if prefiltered {
		t.Fatal("signal-less query should fall back to full scan")
	}
	if len(ordinals) != len(ix.items)-1 {
		t.Fatalf("fallback candidates = %d", len(ordinals))
	}
}

func TestNearDuplicateHashesMatchesFeatureSemantics(t *testing.T) {
	cases := []struct {
		left  []uint64
		right []uint64
	}{
		{nil, []uint64{1}},
		{[]uint64{0}, []uint64{0}},
		{[]uint64{0xffffffffffffffff, 0xaaaaaaaaaaaaaaaa}, []uint64{0xffffffffffffffff, 0xaaaaaaaaaaaaaaaa}},
		{[]uint64{0x0f0f0f0f0f0f0f0f}, []uint64{0xf0f0f0f0f0f0f0f0}},
	}
	for index, tc := range cases {
		wantDuplicate, wantDistance := (feature.Feature{FramePHash: tc.left}).NearDuplicate(feature.Feature{FramePHash: tc.right})
		gotDuplicate, gotDistance := nearDuplicateHashes(tc.left, tc.right)
		if gotDuplicate != wantDuplicate || gotDistance != wantDistance {
			t.Fatalf("case %d = %v/%d, want %v/%d", index, gotDuplicate, gotDistance, wantDuplicate, wantDistance)
		}
	}
}

func TestIndexPrebuiltLookupAndIncrementalPatches(t *testing.T) {
	items := []model.Item{
		{
			ID: "a", Name: "Alpha", Path: "/media/ABC-123/ABC-123.mkv",
			ProviderIDs: map[string]string{"tmdb": "10", "code": "ABC-123"},
			UpdatedAt:   100,
			People:      []model.ItemPerson{{PersonID: "p1", Name: "Actor One", Type: model.RoleActor}},
			Sources:     []model.MediaSource{{ID: "s1", Path: "/media/ABC-123/alt.mp4"}},
		},
		{
			ID: "b", Name: "Beta", Path: "/media/DEF-456/DEF-456.mkv",
			ProviderIDs: map[string]string{"tmdb": "20"},
			UpdatedAt:   200,
			Overview:    "full overview", ProductionYear: 2024, RuntimeTicks: 1000,
			Genres: []string{"Drama"}, People: []model.ItemPerson{{PersonID: "p1", Name: "Actor One", Type: model.RoleActor}},
			Images: []model.Image{{Type: model.ImagePrimary}},
		},
	}
	people := []model.Person{{ID: "p1", Name: "Actor One", UpdatedAt: 100}}
	ix := Build(items, people)

	if got := ix.LookupPath("/media/ABC-123/../ABC-123/ABC-123.mkv"); len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("LookupPath = %+v", got)
	}
	if got := ix.LookupPath("   "); got != nil {
		t.Fatalf("empty LookupPath = %+v", got)
	}
	if got := ix.LookupProviderIDs(map[string]string{"tmdb": "10", "code": "abc-123"}); len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("LookupProviderIDs = %+v", got)
	}
	if got := ix.LookupCode("alt"); len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("LookupCode source basename = %+v", got)
	}
	if got := ix.LookupCode("abc-123"); len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("LookupCode provider value = %+v", got)
	}
	if ch := ix.Changes(150); len(ch) != 1 || ch[0].ID != "b" {
		t.Fatalf("Changes(150) = %+v", ch)
	}
	if inc := ix.Incomplete(1); len(inc) != 1 || inc[0].ID != "a" {
		t.Fatalf("Incomplete(1) = %+v", inc)
	}

	var visited int
	ix.ForEachItem(func(_ *model.Item) bool { visited++; return false })
	if visited != 1 {
		t.Fatalf("ForEachItem early stop = %d", visited)
	}

	// WithUpsertedItem adds new item and new person without SQLite.
	ix2 := ix.WithUpsertedItem(model.Item{
		ID: "c", Name: "Gamma", Path: "/media/GHI-789/GHI-789.mkv", UpdatedAt: 300,
		People: []model.ItemPerson{{PersonID: "p2", Name: "Actor Two", Type: model.RoleActor}},
	})
	if got := ix2.LookupCode("GHI-789"); len(got) != 1 || got[0].ID != "c" {
		t.Fatalf("WithUpsertedItem lookup = %+v", got)
	}
	if p2, ok := ix2.Person("p2"); !ok || p2.Name != "Actor Two" {
		t.Fatalf("WithUpsertedItem person = %+v ok=%v", p2, ok)
	}

	// WithUpdatedFeatures refreshes analyzed count.
	ix3 := ix2.WithUpdatedFeatures([]feature.Feature{{
		ItemID: "a", Fingerprint: items[0].Fingerprint, Version: feature.Version, Status: "ok",
		Visual: []float32{1, 0}, Rhythm: []float32{1}, Audio: []float32{1}, FramePHash: []uint64{1},
	}})
	if _, ok := ix3.Feature("a"); !ok {
		t.Fatal("WithUpdatedFeatures missing feature")
	}

	// WithUpsertedPerson & WithDeletedItem.
	ix4 := ix3.WithUpsertedPerson(model.Person{ID: "p2", Name: "Renamed Two"})
	if p2, ok := ix4.Person("p2"); !ok || p2.Name != "Renamed Two" {
		t.Fatalf("WithUpsertedPerson = %+v ok=%v", p2, ok)
	}
	ix5 := ix4.WithDeletedItem("a")
	if _, ok := ix5.Item("a"); ok {
		t.Fatal("WithDeletedItem failed to remove item")
	}
	if _, ok := ix5.Feature("a"); ok {
		t.Fatal("WithDeletedItem failed to remove feature")
	}
	if ix5.WithDeletedItem("nonexistent") != ix5 {
		t.Fatal("WithDeletedItem missing id should return same snapshot")
	}

	var peopleVisited int
	ix5.ForEachPerson(func(_ *model.Person) bool {
		peopleVisited++
		return false
	})
	if peopleVisited != 1 {
		t.Fatalf("ForEachPerson early stop = %d", peopleVisited)
	}
	var countPeople int
	ix5.ForEachPerson(func(_ *model.Person) bool {
		countPeople++
		return true
	})
	if countPeople != 2 {
		t.Fatalf("ForEachPerson count = %d", countPeople)
	}

	// Nil receiver edge cases and empty queries.
	var nilIx *Index
	nilIx.ForEachItem(func(_ *model.Item) bool { return true })
	nilIx.ForEachPerson(func(_ *model.Person) bool { return true })
	if nilIx.WithDeletedItem("a") != nil || nilIx.WithUpdatedFeatures(nil) != nil {
		t.Fatal("nil index delete/feature update should return nil")
	}
	if fromNil := nilIx.WithUpsertedItem(model.Item{ID: "x"}); fromNil.Stats().Items != 1 {
		t.Fatalf("nil.WithUpsertedItem = %+v", fromNil.Stats())
	}
	if fromNilPerson := nilIx.WithUpsertedPerson(model.Person{ID: "p"}); len(fromNilPerson.AllPeople()) != 1 {
		t.Fatalf("nil.WithUpsertedPerson = %+v", fromNilPerson.AllPeople())
	}
	if got := ix.LookupProviderIDs(nil); got != nil {
		t.Fatalf("empty provider map should return nil: %v", got)
	}
	if got := ix.LookupProviderIDs(map[string]string{"tmdb": "10", "imdb": "missing"}); got != nil {
		t.Fatalf("mismatched intersection should return nil: %v", got)
	}
	if got := ix.LookupCode(" "); got != nil {
		t.Fatalf("empty code should return nil: %v", got)
	}
	if got := ix.Changes(999); len(got) != 0 {
		t.Fatalf("future Changes since = %v", got)
	}
	if got := ix.Incomplete(0); len(got) != 2 {
		t.Fatalf("Incomplete(0) unbounded = %+v", got)
	}
}
