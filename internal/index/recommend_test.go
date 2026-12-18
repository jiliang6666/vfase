package index

import (
	"errors"
	"strings"
	"testing"
	"time"

	"vfast/internal/feature"
	"vfast/internal/model"
)

func recommendIDs(page RecommendPage) []string {
	ids := make([]string, 0, len(page.Items))
	for _, result := range page.Items {
		ids = append(ids, result.Item.ID)
	}
	return ids
}

func recommendAll(t *testing.T, ix *Index, seeds []RecommendSeed, options RecommendOptions) []RecommendResult {
	t.Helper()
	page, err := ix.Recommend(seeds, options)
	if err != nil {
		t.Fatal(err)
	}
	return page.Items
}

func TestRecommendRanksSimilarUnwatchedItemsFirst(t *testing.T) {
	items := []model.Item{
		{ID: "seed1", Type: model.TypeMovie, Fingerprint: "f1", Genres: []string{"Drama"}, Tags: []string{"night"}},
		{ID: "seed2", Type: model.TypeMovie, Fingerprint: "f2", Genres: []string{"Drama"}, Tags: []string{"night"}},
		{ID: "similar", Type: model.TypeMovie, Fingerprint: "f3", Genres: []string{"Drama"}, Tags: []string{"night"}},
		{ID: "other", Type: model.TypeMovie, Fingerprint: "f4", Genres: []string{"Comedy"}, Tags: []string{"day"}},
	}
	ix := Build(items, nil)
	results := recommendAll(t, ix, []RecommendSeed{{ItemID: "seed1"}, {ItemID: "seed2"}}, RecommendOptions{Limit: 10})
	ids := recommendIDs(RecommendPage{Items: results})
	if len(ids) != 2 {
		t.Fatalf("ids = %v, want 2 candidates", ids)
	}
	if ids[0] != "similar" || ids[1] != "other" {
		t.Fatalf("ids = %v, want similar first", ids)
	}
	for _, id := range ids {
		if id == "seed1" || id == "seed2" {
			t.Fatalf("seed must not be a candidate: %v", ids)
		}
	}
	if results[0].SeedMatches != 2 {
		t.Fatalf("seed matches = %d, want 2", results[0].SeedMatches)
	}
	if results[0].GenreScore <= 0 || results[0].TagScore <= 0 {
		t.Fatalf("channel scores = %+v", results[0])
	}
	if results[0].TopSeedID != "seed1" && results[0].TopSeedID != "seed2" {
		t.Fatalf("top seed = %q", results[0].TopSeedID)
	}
	if len(results[0].Reasons) == 0 {
		t.Fatalf("reasons = %v", results[0].Reasons)
	}
}

func TestRecommendPrefersVisualSimilarity(t *testing.T) {
	items := []model.Item{
		{ID: "seed", Type: model.TypeMovie, Fingerprint: "f1", Tags: []string{"night"}},
		{ID: "visual", Type: model.TypeMovie, Fingerprint: "f2", Tags: []string{"day"}},
		{ID: "tag", Type: model.TypeMovie, Fingerprint: "f3", Tags: []string{"night"}},
	}
	features := []feature.Feature{
		featureValue("seed", "f1", []float32{1, 0, 0}, []uint64{0x1111111111111111}),
		featureValue("visual", "f2", []float32{1, 0, 0}, []uint64{0x2222222222222222}),
		featureValue("tag", "f3", []float32{0, 0, 1}, []uint64{0x3333333333333333}),
	}
	ix := BuildWithFeatures(items, nil, features)
	results := recommendAll(t, ix, []RecommendSeed{{ItemID: "seed"}}, RecommendOptions{Limit: 10})
	ids := recommendIDs(RecommendPage{Items: results})
	if len(ids) != 2 || ids[0] != "visual" {
		t.Fatalf("ids = %v, want visual first", ids)
	}
	if results[0].VisualScore <= results[1].VisualScore {
		t.Fatalf("visual scores = %+v", results)
	}
}

func TestRecommendExcludesNearDuplicateOfSeed(t *testing.T) {
	items := []model.Item{
		{ID: "seed", Type: model.TypeMovie, Fingerprint: "f1"},
		{ID: "duplicate", Type: model.TypeMovie, Fingerprint: "f2"},
		{ID: "fresh", Type: model.TypeMovie, Fingerprint: "f3"},
	}
	features := []feature.Feature{
		featureValue("seed", "f1", []float32{1, 0, 0}, []uint64{0xffffffffffffffff, 0xaaaaaaaaaaaaaaaa}),
		featureValue("duplicate", "f2", []float32{1, 0, 0}, []uint64{0xffffffffffffffff, 0xaaaaaaaaaaaaaaaa}),
		featureValue("fresh", "f3", []float32{0, 1, 0}, []uint64{0x1234567890abcdef, 0x0f0f0f0f0f0f0f0f}),
	}
	ix := BuildWithFeatures(items, nil, features)
	ids := recommendIDs(RecommendPage{Items: recommendAll(t, ix,
		[]RecommendSeed{{ItemID: "seed"}}, RecommendOptions{Limit: 10})})
	for _, id := range ids {
		if id == "duplicate" {
			t.Fatalf("near duplicate must be excluded: %v", ids)
		}
	}
	if len(ids) != 1 || ids[0] != "fresh" {
		t.Fatalf("ids = %v, want only fresh", ids)
	}
}

func TestRecommendRespectsExcludeAndLibraryScope(t *testing.T) {
	items := []model.Item{
		{ID: "seed", LibraryID: "lib", Type: model.TypeMovie, Fingerprint: "f1", Tags: []string{"a"}},
		{ID: "watched", LibraryID: "lib", Type: model.TypeMovie, Fingerprint: "f2", Tags: []string{"a"}},
		{ID: "unwatched", LibraryID: "lib", Type: model.TypeMovie, Fingerprint: "f3", Tags: []string{"a"}},
		{ID: "otherlib", LibraryID: "lib2", Type: model.TypeMovie, Fingerprint: "f4", Tags: []string{"a"}},
	}
	ix := Build(items, nil)
	results := recommendAll(t, ix, []RecommendSeed{{ItemID: "seed"}}, RecommendOptions{
		Limit:   10,
		Exclude: map[string]struct{}{"watched": {}},
	})
	ids := recommendIDs(RecommendPage{Items: results})
	for _, id := range ids {
		if id == "seed" || id == "watched" {
			t.Fatalf("excluded item must not appear: %v", ids)
		}
	}
	if len(ids) != 2 {
		t.Fatalf("ids = %v, want 2 candidates", ids)
	}

	scoped := recommendIDs(RecommendPage{Items: recommendAll(t, ix, []RecommendSeed{{ItemID: "seed"}}, RecommendOptions{
		Limit:     10,
		LibraryID: "lib2",
		Exclude:   map[string]struct{}{"watched": {}},
	})})
	if len(scoped) != 1 || scoped[0] != "otherlib" {
		t.Fatalf("scoped ids = %v", scoped)
	}
	missing := recommendAll(t, ix, []RecommendSeed{{ItemID: "seed"}}, RecommendOptions{LibraryID: "unknown"})
	if len(missing) != 0 {
		t.Fatalf("unknown library = %v", recommendIDs(RecommendPage{Items: missing}))
	}
}

func TestRecommendWithoutSeedsReturnsNothing(t *testing.T) {
	items := []model.Item{
		{ID: "only", Type: model.TypeMovie, Fingerprint: "f1", Tags: []string{"a"}},
	}
	ix := Build(items, nil)
	page, err := ix.Recommend(nil, RecommendOptions{Limit: 10})
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("page = %+v err = %v", page, err)
	}
	page, err = ix.Recommend([]RecommendSeed{{ItemID: "missing"}}, RecommendOptions{Limit: 10})
	if err != nil || len(page.Items) != 0 {
		t.Fatalf("page = %+v err = %v", page, err)
	}
}

func TestRecommendSeedWeightDrivesProfile(t *testing.T) {
	items := []model.Item{
		{ID: "heavy", Type: model.TypeMovie, Fingerprint: "f1", Tags: []string{"heavy"}},
		{ID: "light", Type: model.TypeMovie, Fingerprint: "f2", Tags: []string{"light"}},
		{ID: "heavyMatch", Type: model.TypeMovie, Fingerprint: "f3", Tags: []string{"heavy"}},
		{ID: "lightMatch", Type: model.TypeMovie, Fingerprint: "f4", Tags: []string{"light"}},
		{ID: "neutral", Type: model.TypeMovie, Fingerprint: "f5", Tags: []string{"other"}},
	}
	ix := Build(items, nil)
	results := recommendAll(t, ix, []RecommendSeed{
		{ItemID: "heavy", Weight: 1},
		{ItemID: "light", Weight: 0.1},
	}, RecommendOptions{Limit: 10})
	ids := recommendIDs(RecommendPage{Items: results})
	if len(ids) != 3 {
		t.Fatalf("ids = %v, want 3 candidates", ids)
	}
	if ids[0] != "heavyMatch" {
		t.Fatalf("ids = %v, want heavyMatch first", ids)
	}
}

func TestRecommendUsesLibraryAndQualityChannels(t *testing.T) {
	items := []model.Item{
		{ID: "seed", Type: model.TypeMovie, Fingerprint: "f1", Genres: []string{"Drama"}},
		{ID: "rated", Type: model.TypeMovie, Fingerprint: "f2", Genres: []string{"Drama"}, CommunityRating: 9},
		{ID: "poor", Type: model.TypeMovie, Fingerprint: "f3", Genres: []string{"Drama"}, CommunityRating: 2},
	}
	ix := Build(items, nil)
	results := recommendAll(t, ix, []RecommendSeed{{ItemID: "seed"}}, RecommendOptions{
		Limit:    10,
		Feedback: SimilarFeedback{Ratings: map[string]float64{"rated": 5, "poor": 1}},
	})
	ids := recommendIDs(RecommendPage{Items: results})
	if len(ids) != 2 || ids[0] != "rated" {
		t.Fatalf("ids = %v, want rated first", ids)
	}
	scores := map[string]float64{}
	for _, result := range results {
		scores[result.Item.ID] = result.RatingScore
	}
	if scores["rated"] != 1 || scores["poor"] != 0 {
		t.Fatalf("rating scores = %v", scores)
	}
}

func TestRecommendPaginatesWithCursor(t *testing.T) {
	items := []model.Item{
		{ID: "seed", Type: model.TypeMovie, Fingerprint: "f1", Tags: []string{"a"}},
		{ID: "c1", Type: model.TypeMovie, Fingerprint: "f2", Tags: []string{"a"}},
		{ID: "c2", Type: model.TypeMovie, Fingerprint: "f3", Tags: []string{"a"}},
		{ID: "c3", Type: model.TypeMovie, Fingerprint: "f4", Tags: []string{"a"}},
	}
	ix := Build(items, nil)
	seeds := []RecommendSeed{{ItemID: "seed"}}
	first, err := ix.Recommend(seeds, RecommendOptions{Limit: 2, ProfileKey: "profile"})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Items) != 2 || first.NextCursor == "" {
		t.Fatalf("first page = %+v", first)
	}
	second, err := ix.Recommend(seeds, RecommendOptions{
		Limit: 2, Cursor: first.NextCursor, ProfileKey: "profile",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Items) != 1 || second.NextCursor != "" {
		t.Fatalf("second page = %+v", second)
	}
	seen := map[string]bool{}
	for _, result := range append(first.Items, second.Items...) {
		if seen[result.Item.ID] {
			t.Fatalf("duplicate across pages: %s", result.Item.ID)
		}
		seen[result.Item.ID] = true
	}
	if len(seen) != 3 {
		t.Fatalf("paged ids = %v", seen)
	}
}

func TestRecommendRejectsInvalidCursor(t *testing.T) {
	items := []model.Item{
		{ID: "seed", Type: model.TypeMovie, Fingerprint: "f1", Tags: []string{"a"}},
		{ID: "c1", Type: model.TypeMovie, Fingerprint: "f2", Tags: []string{"a"}},
		{ID: "c2", Type: model.TypeMovie, Fingerprint: "f3", Tags: []string{"a"}},
	}
	ix := Build(items, nil)
	seeds := []RecommendSeed{{ItemID: "seed"}}
	cursor := mustRecommendationCursor(t, ix, seeds, "profile")
	for _, test := range []struct {
		name   string
		cursor string
		key    string
	}{
		{name: "malformed", cursor: "not-base64!!"},
		{name: "other profile", cursor: cursor, key: "other"},
		{name: "unknown item", cursor: encodeRecommendationCursor(t, ix, "profile", "missing-item")},
		{name: "other sort", cursor: encodeRecommendationCursor(t, ix, "profile", "c1")},
	} {
		t.Run(test.name, func(t *testing.T) {
			key := test.key
			if key == "" {
				key = "profile"
			}
			if test.name == "other sort" {
				other, err := encodeCursor(cursorPayload{
					Sort: SortName, Key: "profile", ID: "c1", Version: ix.version,
				})
				if err != nil {
					t.Fatal(err)
				}
				test.cursor = other
			}
			_, err := ix.Recommend(seeds, RecommendOptions{Limit: 10, Cursor: test.cursor, ProfileKey: key})
			if !errors.Is(err, ErrInvalidCursor) {
				t.Fatalf("err = %v, want ErrInvalidCursor", err)
			}
		})
	}
}

// mustRecommendationCursor 返回一页推荐产生的游标。
func mustRecommendationCursor(t *testing.T, ix *Index, seeds []RecommendSeed, key string) string {
	t.Helper()
	page, err := ix.Recommend(seeds, RecommendOptions{Limit: 1, ProfileKey: key})
	if err != nil {
		t.Fatal(err)
	}
	if page.NextCursor == "" {
		t.Fatal("cursor missing")
	}
	return page.NextCursor
}

// encodeRecommendationCursor 构造一个指向任意条目的推荐游标。
func encodeRecommendationCursor(t *testing.T, ix *Index, key, id string) string {
	t.Helper()
	cursor, err := encodeCursor(cursorPayload{
		Sort: recommendationCursorSort, Key: key, ID: id, Version: ix.version,
	})
	if err != nil {
		t.Fatal(err)
	}
	return cursor
}

func TestRecommendUsesCastSeriesAndStudioChannels(t *testing.T) {
	items := []model.Item{
		{ID: "seed", Type: model.TypeMovie, Fingerprint: "f1", Series: "Trilogy", Studios: []string{"Studio A"},
			People: []model.ItemPerson{{PersonID: "actor-1", Type: model.RoleActor, Name: "演员一"}}},
		{ID: "sameCast", Type: model.TypeMovie, Fingerprint: "f2", Series: "Trilogy", Studios: []string{"Studio A"},
			People: []model.ItemPerson{{PersonID: "actor-1", Type: model.RoleActor, Name: "演员一"}}},
		{ID: "otherCast", Type: model.TypeMovie, Fingerprint: "f3", Series: "Other", Studios: []string{"Studio B"},
			People: []model.ItemPerson{{PersonID: "actor-2", Type: model.RoleActor, Name: "演员二"}}},
	}
	people := []model.Person{
		{ID: "actor-1", Name: "演员一"},
		{ID: "actor-2", Name: "演员二"},
	}
	ix := Build(items, people)
	results := recommendAll(t, ix, []RecommendSeed{{ItemID: "seed"}}, RecommendOptions{Limit: 10})
	if len(results) != 2 {
		t.Fatalf("results = %+v", results)
	}
	if results[0].Item.ID != "sameCast" {
		t.Fatalf("order = %+v", results)
	}
	if results[0].CastScore <= 0 {
		t.Fatalf("cast score = %+v", results[0])
	}
	if results[1].CastScore != 0 {
		t.Fatalf("other cast score = %+v", results[1])
	}
	reasons := strings.Join(results[0].Reasons, "|")
	if !strings.Contains(reasons, "共同演员: 演员一") {
		t.Fatalf("reasons = %v", results[0].Reasons)
	}
	if !strings.Contains(reasons, "口味匹配已看影片: 1") {
		t.Fatalf("reasons = %v", results[0].Reasons)
	}
}

func TestRecommendSkipsSeriesContainerSeed(t *testing.T) {
	items := []model.Item{
		{ID: "container", Type: model.TypeSeries, Fingerprint: "f1", Tags: []string{"a"}},
		{ID: "seed", Type: model.TypeMovie, Fingerprint: "f2", Tags: []string{"a"}},
		{ID: "candidate", Type: model.TypeMovie, Fingerprint: "f3", Tags: []string{"a"}},
	}
	ix := Build(items, nil)
	results := recommendAll(t, ix, []RecommendSeed{{ItemID: "container"}, {ItemID: "seed"}}, RecommendOptions{Limit: 10})
	if len(results) != 1 {
		t.Fatalf("results = %+v", results)
	}
	for _, result := range results {
		if result.Item.ID == "container" {
			t.Fatalf("series container must not be a candidate: %+v", results)
		}
	}
}

func TestRecommendKeepsCandidatesWithoutFeatures(t *testing.T) {
	items := []model.Item{
		{ID: "seed", Type: model.TypeMovie, Fingerprint: "f1", Tags: []string{"a"}},
		{ID: "withFeature", Type: model.TypeMovie, Fingerprint: "f2", Tags: []string{"a"}},
		{ID: "withoutFeature", Type: model.TypeMovie, Fingerprint: "f3", Tags: []string{"a"}},
	}
	features := []feature.Feature{
		featureValue("seed", "f1", []float32{1, 0, 0}, []uint64{0x1111111111111111}),
		featureValue("withFeature", "f2", []float32{1, 0, 0}, []uint64{0x2222222222222222}),
	}
	ix := BuildWithFeatures(items, nil, features)
	results := recommendAll(t, ix, []RecommendSeed{{ItemID: "seed"}}, RecommendOptions{Limit: 10})
	if len(results) != 2 {
		t.Fatalf("results = %+v", results)
	}
	if results[0].Item.ID != "withFeature" {
		t.Fatalf("order = %+v", results)
	}
	if results[1].VisualScore != 0 {
		t.Fatalf("visual score without feature = %+v", results[1])
	}
}

func TestRecommendReportsProfileLabels(t *testing.T) {
	items := []model.Item{
		{ID: "seed", Type: model.TypeMovie, Fingerprint: "f1", Genres: []string{"Drama"}, Tags: []string{"Night"}},
		{ID: "candidate", Type: model.TypeMovie, Fingerprint: "f2", Genres: []string{"Drama"}, Tags: []string{"Night"}},
	}
	ix := Build(items, nil)
	results := recommendAll(t, ix, []RecommendSeed{{ItemID: "seed"}}, RecommendOptions{Limit: 10})
	reasons := strings.Join(results[0].Reasons, "|")
	if !strings.Contains(reasons, "题材: Drama") || !strings.Contains(reasons, "标签: Night") {
		t.Fatalf("reasons = %v", results[0].Reasons)
	}
}

func TestRecommendFallsBackToFirstSeed(t *testing.T) {
	items := []model.Item{
		{ID: "seed", Type: model.TypeMovie, Fingerprint: "f1", Tags: []string{"a"}},
		{ID: "unrelated", Type: model.TypeMovie, Fingerprint: "f2", Tags: []string{"z"}},
	}
	ix := Build(items, nil)
	results := recommendAll(t, ix, []RecommendSeed{{ItemID: "seed"}}, RecommendOptions{Limit: 10})
	if len(results) != 1 {
		t.Fatalf("results = %+v", results)
	}
	if results[0].TopSeedID != "seed" {
		t.Fatalf("top seed = %q", results[0].TopSeedID)
	}
	if results[0].SeedMatches != 0 {
		t.Fatalf("seed matches = %d", results[0].SeedMatches)
	}
}

func TestRecommendHandlesFeatureLengthMismatch(t *testing.T) {
	items := []model.Item{
		{ID: "long", Type: model.TypeMovie, Fingerprint: "f1"},
		{ID: "short", Type: model.TypeMovie, Fingerprint: "f2"},
		{ID: "candidate", Type: model.TypeMovie, Fingerprint: "f3"},
	}
	features := []feature.Feature{
		featureValue("long", "f1", []float32{1, 0, 0}, []uint64{0x1111111111111111}),
		featureValue("short", "f2", []float32{1, 0}, []uint64{0x2222222222222222}),
		featureValue("candidate", "f3", []float32{1, 0, 0}, []uint64{0x3333333333333333}),
	}
	ix := BuildWithFeatures(items, nil, features)
	results := recommendAll(t, ix, []RecommendSeed{{ItemID: "long"}, {ItemID: "short"}}, RecommendOptions{Limit: 10})
	if len(results) != 1 {
		t.Fatalf("results = %+v", results)
	}
	if results[0].VisualScore <= 0 {
		t.Fatalf("visual score = %+v", results[0])
	}
}

func TestRecommendWithoutTagsOrGenres(t *testing.T) {
	items := []model.Item{
		{ID: "seed", Type: model.TypeMovie, Fingerprint: "f1"},
		{ID: "candidate", Type: model.TypeMovie, Fingerprint: "f2", CommunityRating: 7},
	}
	ix := Build(items, nil)
	results := recommendAll(t, ix, []RecommendSeed{{ItemID: "seed"}}, RecommendOptions{Limit: 10})
	if len(results) != 1 {
		t.Fatalf("results = %+v", results)
	}
	if results[0].TagScore != 0 || results[0].GenreScore != 0 {
		t.Fatalf("channel scores = %+v", results[0])
	}
	if results[0].Score <= 0 {
		t.Fatalf("score = %+v", results[0])
	}
}

func TestRecommendClampsLimitAndSkipsRemovedItems(t *testing.T) {
	items := []model.Item{
		{ID: "seed", Type: model.TypeMovie, Fingerprint: "f1", Tags: []string{"a"}},
		{ID: "candidate", Type: model.TypeMovie, Fingerprint: "f2", Tags: []string{"a"}},
		{ID: "removed", Type: model.TypeMovie, Fingerprint: "f3", Tags: []string{"a"}},
	}
	ix := Build(items, nil)
	view := ix.WithDeletedItem("removed")
	results := recommendAll(t, view, []RecommendSeed{{ItemID: "seed"}}, RecommendOptions{Limit: 500})
	if len(results) != 1 || results[0].Item.ID != "candidate" {
		t.Fatalf("results = %+v", results)
	}
	removedSeed := recommendAll(t, view, []RecommendSeed{{ItemID: "removed"}}, RecommendOptions{Limit: 10})
	if len(removedSeed) != 0 {
		t.Fatalf("removed seed results = %+v", removedSeed)
	}
}

func TestRecommendCapsReasons(t *testing.T) {
	items := []model.Item{
		{ID: "seed", Type: model.TypeMovie, Fingerprint: "f1",
			Genres: []string{"Drama", "Action"}, Tags: []string{"night", "city"},
			People: []model.ItemPerson{{PersonID: "actor-1", Type: model.RoleActor}}},
		{ID: "candidate", Type: model.TypeMovie, Fingerprint: "f2",
			Genres: []string{"Drama", "Action"}, Tags: []string{"night", "city"},
			People: []model.ItemPerson{{PersonID: "actor-1", Type: model.RoleActor},
				{PersonID: "actor-2", Type: model.RoleActor}}},
	}
	people := []model.Person{{ID: "actor-1", Name: "演员一"}, {ID: "actor-2", Name: "演员二"}}
	ix := Build(items, people)
	results := recommendAll(t, ix, []RecommendSeed{{ItemID: "seed"}}, RecommendOptions{Limit: 10})
	if len(results) != 1 {
		t.Fatalf("results = %+v", results)
	}
	if len(results[0].Reasons) != 4 {
		t.Fatalf("reasons = %v", results[0].Reasons)
	}
	if !strings.Contains(results[0].Reasons[0], "题材: ") {
		t.Fatalf("reasons = %v", results[0].Reasons)
	}
}

func TestRecommendDiverseModeRanksUnrelatedFirst(t *testing.T) {
	items := []model.Item{
		{ID: "seed", Type: model.TypeMovie, Fingerprint: "f1", Tags: []string{"night"}},
		{ID: "similar", Type: model.TypeMovie, Fingerprint: "f2", Tags: []string{"night"}},
		{ID: "unrelated", Type: model.TypeMovie, Fingerprint: "f3", Tags: []string{"documentary"}},
	}
	ix := Build(items, nil)
	seeds := []RecommendSeed{{ItemID: "seed"}}
	match := recommendIDs(RecommendPage{Items: recommendAll(t, ix, seeds, RecommendOptions{Limit: 10})})
	if match[0] != "similar" {
		t.Fatalf("match order = %v", match)
	}
	diverse := recommendIDs(RecommendPage{Items: recommendAll(t, ix, seeds, RecommendOptions{Limit: 10, Diverse: true})})
	if diverse[0] != "unrelated" {
		t.Fatalf("diverse order = %v", diverse)
	}
}

func TestRecommendAppliesQualityAndFreshnessWeights(t *testing.T) {
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	items := []model.Item{
		{ID: "seed", Type: model.TypeMovie, Fingerprint: "f1", Tags: []string{"night"}},
		{ID: "plain", Type: model.TypeMovie, Fingerprint: "f2", Tags: []string{"night"},
			CommunityRating: 5, DateCreated: "2026-05-01T00:00:00Z"},
		{ID: "good", Type: model.TypeMovie, Fingerprint: "f3", Tags: []string{"night"},
			CommunityRating: 9, DateCreated: "2026-05-01T00:00:00Z"},
		{ID: "fresh", Type: model.TypeMovie, Fingerprint: "f4", Tags: []string{"night"},
			CommunityRating: 5, DateCreated: "2026-05-30T00:00:00Z"},
	}
	ix := Build(items, nil)
	seeds := []RecommendSeed{{ItemID: "seed"}}
	base := recommendAll(t, ix, seeds, RecommendOptions{Limit: 10, Now: now})
	if len(base) != 3 {
		t.Fatalf("base = %+v", base)
	}
	quality := recommendAll(t, ix, seeds, RecommendOptions{Limit: 10, Now: now, QualityWeight: 1})
	if quality[0].Item.ID != "good" {
		t.Fatalf("quality order = %+v", quality)
	}
	fresh := recommendAll(t, ix, seeds, RecommendOptions{Limit: 10, Now: now, FreshnessWeight: 1})
	if fresh[0].Item.ID != "fresh" {
		t.Fatalf("freshness order = %+v", fresh)
	}
	for _, result := range quality {
		if result.Score < 0 || result.Score > 1 {
			t.Fatalf("score out of range: %+v", result)
		}
	}
}

func TestRecommendCapsActorsPerPage(t *testing.T) {
	items := []model.Item{
		{ID: "seed", Type: model.TypeMovie, Fingerprint: "f1", Tags: []string{"night"}},
		{ID: "c1", Type: model.TypeMovie, Fingerprint: "f2", Tags: []string{"night"},
			People: []model.ItemPerson{{PersonID: "actor-1", Type: model.RoleActor}}},
		{ID: "c2", Type: model.TypeMovie, Fingerprint: "f3", Tags: []string{"night"},
			People: []model.ItemPerson{{PersonID: "actor-1", Type: model.RoleActor}}},
		{ID: "c3", Type: model.TypeMovie, Fingerprint: "f4", Tags: []string{"night"},
			People: []model.ItemPerson{{PersonID: "actor-2", Type: model.RoleActor}}},
	}
	people := []model.Person{{ID: "actor-1", Name: "演员一"}, {ID: "actor-2", Name: "演员二"}}
	ix := Build(items, people)
	results := recommendAll(t, ix, []RecommendSeed{{ItemID: "seed"}}, RecommendOptions{Limit: 10, MaxPerActor: 1})
	if len(results) != 2 {
		t.Fatalf("results = %+v", results)
	}
	actors := map[string]int{}
	for _, result := range results {
		for _, ref := range result.Item.People {
			actors[ref.PersonID]++
		}
	}
	if actors["actor-1"] != 1 || actors["actor-2"] != 1 {
		t.Fatalf("actor counts = %v", actors)
	}
}

func TestRecommendHandlesDatesAndDefaultHalfLife(t *testing.T) {
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	items := []model.Item{
		{ID: "seed", Type: model.TypeMovie, Fingerprint: "f1", Tags: []string{"a"}},
		{ID: "updated", Type: model.TypeMovie, Fingerprint: "f2", Tags: []string{"a"},
			UpdatedAt: now.AddDate(0, 0, -1).Unix()},
		{ID: "future", Type: model.TypeMovie, Fingerprint: "f3", Tags: []string{"a"},
			DateCreated: now.AddDate(0, 0, 5).Format(time.RFC3339)},
		{ID: "undated", Type: model.TypeMovie, Fingerprint: "f4", Tags: []string{"a"}},
	}
	ix := Build(items, nil)
	results := recommendAll(t, ix, []RecommendSeed{{ItemID: "seed"}}, RecommendOptions{
		Limit: 10, Now: now, FreshnessWeight: 1, FreshnessHalfLifeDays: 0,
	})
	if len(results) != 3 {
		t.Fatalf("results = %+v", results)
	}
	scores := map[string]float64{}
	for _, result := range results {
		scores[result.Item.ID] = result.Score
	}
	if scores["future"] <= scores["updated"] {
		t.Fatalf("scores = %v", scores)
	}
	if scores["undated"] != 0 {
		t.Fatalf("undated score = %v", scores["undated"])
	}
}

func TestRecommendRanksSharedDimensionsFirst(t *testing.T) {
	items := []model.Item{
		{ID: "seed", Type: model.TypeMovie, Fingerprint: "f1", Genres: []string{"Drama"}, Tags: []string{"night"}},
		{ID: "shared", Type: model.TypeMovie, Fingerprint: "f2", Genres: []string{"Drama"}, Tags: []string{"night"}},
		{ID: "plain", Type: model.TypeMovie, Fingerprint: "f3"},
	}
	ix := Build(items, nil)
	results := recommendAll(t, ix, []RecommendSeed{{ItemID: "seed"}}, RecommendOptions{Limit: 10})
	if len(results) != 2 {
		t.Fatalf("results = %+v", results)
	}
	if results[0].Item.ID != "shared" {
		t.Fatalf("order = %+v", results)
	}
	if results[1].TagScore != 0 || results[1].GenreScore != 0 {
		t.Fatalf("plain scores = %+v", results[1])
	}
}

func TestRecommendBreaksTiesWithSeedMatches(t *testing.T) {
	items := []model.Item{
		{ID: "seed1", Type: model.TypeMovie, Fingerprint: "f1", Tags: []string{"a"}},
		{ID: "seed2", Type: model.TypeMovie, Fingerprint: "f2", Tags: []string{"b"}},
		{ID: "both", Type: model.TypeMovie, Fingerprint: "f3", Tags: []string{"a", "b"}},
		{ID: "one", Type: model.TypeMovie, Fingerprint: "f4", Tags: []string{"a"}},
	}
	ix := Build(items, nil)
	results := recommendAll(t, ix, []RecommendSeed{
		{ItemID: "seed1", Weight: 1},
		{ItemID: "seed2", Weight: 1},
	}, RecommendOptions{Limit: 10})
	if len(results) != 2 {
		t.Fatalf("results = %+v", results)
	}
	if results[0].Item.ID != "both" {
		t.Fatalf("order = %+v", results)
	}
	if results[0].SeedMatches != 2 || results[1].SeedMatches != 1 {
		t.Fatalf("seed matches = %+v", results)
	}
}

func TestRecommendRanksMultipleProfileLabels(t *testing.T) {
	items := []model.Item{
		{ID: "seed", Type: model.TypeMovie, Fingerprint: "f1",
			Genres: []string{"Drama", "Action", "Comedy"}, Tags: []string{"night", "city", "rain"}},
		{ID: "candidate", Type: model.TypeMovie, Fingerprint: "f2",
			Genres: []string{"Drama", "Action", "Comedy"}, Tags: []string{"night", "city", "rain"}},
	}
	ix := Build(items, nil)
	results := recommendAll(t, ix, []RecommendSeed{{ItemID: "seed"}}, RecommendOptions{Limit: 10})
	if len(results) != 1 {
		t.Fatalf("results = %+v", results)
	}
	reasons := strings.Join(results[0].Reasons, "|")
	if strings.Count(reasons, "题材: ") != 2 || strings.Count(reasons, "标签: ") != 2 {
		t.Fatalf("reasons = %v", results[0].Reasons)
	}
	if !strings.Contains(reasons, "题材: ") || !strings.Contains(reasons, "标签: ") {
		t.Fatalf("reasons = %v", results[0].Reasons)
	}
}

func TestRecommendHandlesEmptyFeatureAndNonActorPeople(t *testing.T) {
	items := []model.Item{
		{ID: "seed", Type: model.TypeMovie, Fingerprint: "f1", Tags: []string{"a"}},
		{ID: "empty", Type: model.TypeMovie, Fingerprint: "f2", Tags: []string{"a"},
			People: []model.ItemPerson{{PersonID: "director-1", Type: model.RoleDirector}}},
		{ID: "noactor", Type: model.TypeMovie, Fingerprint: "f3", Tags: []string{"a"}},
	}
	features := []feature.Feature{
		featureValue("seed", "f1", []float32{1, 0, 0}, []uint64{0x1111111111111111}),
		{ItemID: "empty", Fingerprint: "f2", Version: feature.Version, Visual: []float32{},
			Rhythm: []float32{1, 0}, Audio: []float32{1, 0}, Status: "ok"},
	}
	ix := BuildWithFeatures(items, nil, features)
	results := recommendAll(t, ix, []RecommendSeed{{ItemID: "seed"}}, RecommendOptions{
		Limit: 10, MaxPerActor: 1,
	})
	if len(results) != 2 {
		t.Fatalf("results = %+v", results)
	}
	for _, result := range results {
		if result.Item.ID == "seed" {
			t.Fatalf("seed must not be a candidate: %+v", results)
		}
		if result.CastScore != 0 {
			t.Fatalf("cast score = %+v", result)
		}
	}
}

func TestRecommendMultipleLibraries(t *testing.T) {
	items := []model.Item{
		{ID: "seed", LibraryID: "lib-a", Type: model.TypeMovie, Name: "Seed", Genres: []string{"Action"}},
		{ID: "in-a", LibraryID: "lib-a", Type: model.TypeMovie, Name: "In A", Genres: []string{"Action"}},
		{ID: "in-b", LibraryID: "lib-b", Type: model.TypeMovie, Name: "In B", Genres: []string{"Action"}},
		{ID: "in-c", LibraryID: "lib-c", Type: model.TypeMovie, Name: "In C", Genres: []string{"Action"}},
	}
	ix := Build(items, nil)
	ids := recommendIDs(RecommendPage{Items: recommendAll(t, ix, []RecommendSeed{{ItemID: "seed"}}, RecommendOptions{
		LibraryIDs: []string{"lib-a", "lib-b"},
		Limit:      10,
	})})
	if len(ids) != 2 {
		t.Fatalf("multi-library ids = %v, want 2 items from lib-a and lib-b", ids)
	}
	for _, id := range ids {
		if id == "in-c" {
			t.Fatalf("lib-c item leaked into lib-a,lib-b recommendation: %v", ids)
		}
	}
	missing := recommendAll(t, ix, []RecommendSeed{{ItemID: "seed"}}, RecommendOptions{
		LibraryIDs: []string{"missing-1", "missing-2"},
		Limit:      10,
	})
	if len(missing) != 0 {
		t.Fatalf("expected empty for unknown libraries, got %+v", missing)
	}
}
