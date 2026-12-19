package index

import (
	"fmt"
	"reflect"
	"testing"

	"vfast/internal/feature"
	"vfast/internal/model"
)

func TestIncrementalMutationsMatchFullRebuild(t *testing.T) {
	baseItems := []model.Item{
		{
			ID: "a", Name: "Alpha", OriginalTitle: "Alpha Original", SortName: "Alpha",
			LibraryID: "lib1", Type: model.TypeMovie, ProductionYear: 2020,
			Genres: []string{"Drama", "Drama "}, Tags: []string{"tag-a", "shared"},
			Studios: []string{"Studio A"}, Series: "Series A",
			Path: "/media/a.mkv", Sources: []model.MediaSource{{Path: "/media/a-alt.mkv"}},
			ProviderIDs: map[string]string{"tmdb": "1", "imdb": "tt1"},
			People: []model.ItemPerson{
				{PersonID: "p1", Name: "One", Type: model.RoleActor},
				{PersonID: "p2", Name: "Two", Type: model.RoleDirector},
			},
			UpdatedAt: 10, Fingerprint: "fa", DateCreated: "2020-01-01T00:00:00Z",
		},
		{
			ID: "b", Name: "Bravo", SortName: "Bravo", LibraryID: "lib2", Type: model.TypeSeries,
			ProductionYear: 2021, Genres: []string{"Comedy"}, Tags: []string{"shared"},
			Studios: []string{"Studio B"}, Path: "/media/b.mkv",
			ProviderIDs: map[string]string{"tmdb": "2"},
			People: []model.ItemPerson{
				{PersonID: "p1", Name: "One", Type: model.RoleActor},
				{PersonID: "p3", Name: "Three", Type: model.RoleActor},
			},
			UpdatedAt: 20, Fingerprint: "fb",
		},
		{
			ID: "c", Name: "Charlie", SortName: "Charlie", LibraryID: "lib1", Type: model.TypeEpisode,
			Genres: []string{"Drama"}, Tags: []string{"tag-c"}, Path: "/media/c.mkv",
			People:    []model.ItemPerson{{PersonID: "p4", Name: "Four", Type: model.RoleActor}},
			UpdatedAt: 30,
		},
		{
			ID: "d", Name: "Delta", SortName: "Delta", LibraryID: "lib2", Type: model.TypeMovie,
			ProductionYear: 2019, Genres: []string{"Drama"}, Tags: []string{"tag-d"},
			Studios: []string{"Studio D"}, Path: "/media/d.mkv",
			People:    []model.ItemPerson{{PersonID: "p4", Name: "Four", Type: model.RoleActor}},
			UpdatedAt: 25, Fingerprint: "fd",
		},
	}
	basePeople := []model.Person{
		{ID: "p1", Name: "One"}, {ID: "p2", Name: "Two"}, {ID: "p3", Name: "Three"},
		{ID: "p4", Name: "Four"},
	}
	baseFeatures := []feature.Feature{
		{ItemID: "a", Fingerprint: "fa", Version: feature.Version, Status: "ok", Visual: []float32{1, 0}},
		{ItemID: "b", Fingerprint: "fb", Version: feature.Version, Status: "ok", Visual: []float32{0, 1}},
		{ItemID: "d", Fingerprint: "fd", Version: feature.Version, Status: "ok", Visual: []float32{1, 1}},
	}
	base := BuildWithFeatures(baseItems, basePeople, baseFeatures)

	updatedA := model.Item{
		ID: "a", Name: "Alpha New", OriginalTitle: "Alpha Renamed", SortName: "Alpha New",
		LibraryID: "lib2", Type: model.TypeMovie, ProductionYear: 2022,
		Genres: []string{"Horror"}, Tags: []string{"tag-a", "new-tag"},
		Studios: []string{"Studio C"}, Series: "Series B",
		Path: "/media/a-new.mkv", ProviderIDs: map[string]string{"tmdb": "9"},
		People: []model.ItemPerson{
			{PersonID: "p1", Name: "One Renamed", Type: model.RoleActor},
			{PersonID: "p2", Name: "Two", Type: model.RoleDirector},
			{PersonID: "p5", Name: "Five", Type: model.RoleActor},
		},
		UpdatedAt: 40, Fingerprint: "fa2", DateCreated: "2022-02-02T00:00:00Z",
	}
	updatedC := model.Item{
		ID: "c", Name: "Charlie New", SortName: "Charlie New", LibraryID: "lib1",
		Type: model.TypeEpisode, ProductionYear: 2023,
		Genres: []string{"Drama", "Comedy"}, Tags: []string{"tag-c", "shared"},
		Path: "/media/c.mkv", People: []model.ItemPerson{{PersonID: "p4", Name: "Four", Type: model.RoleActor}},
		UpdatedAt: 5, Fingerprint: "fc",
	}
	updatedP3 := model.Person{ID: "p3", Name: "Three Renamed", OriginalName: "Third"}
	finalFeatures := []feature.Feature{
		{ItemID: "a", Fingerprint: "fa2", Version: feature.Version, Status: "ok", Visual: []float32{0, 1}},
		{ItemID: "c", Fingerprint: "fc", Version: feature.Version, Status: "ok", Visual: []float32{1}},
		{ItemID: "d", Fingerprint: "fd", Version: feature.Version, Status: "ok", Visual: []float32{1, 1}},
	}

	buildsBefore := buildCounter.Load()
	incremental := base.WithMutations([]Mutation{
		{Upsert: &updatedA},
		{DeleteID: "b"},
		{Person: &updatedP3},
		{Features: finalFeatures, FeaturesSet: true},
		{Upsert: &updatedC},
	})
	if builds := buildCounter.Load() - buildsBefore; builds != 0 {
		t.Fatalf("incremental mutations performed %d full index builds", builds)
	}

	finalItems := []model.Item{updatedA, updatedC, baseItems[3]}
	finalPeople := []model.Person{
		{ID: "p1", Name: "One Renamed"}, {ID: "p2", Name: "Two"},
		updatedP3, {ID: "p4", Name: "Four"}, {ID: "p5", Name: "Five", UpdatedAt: updatedA.UpdatedAt},
	}
	full := BuildWithFeatures(finalItems, finalPeople, finalFeatures).WithSimilarityWeights(base.weights)

	if incremental.Len() != full.Len() {
		t.Fatalf("Len = %d, want %d", incremental.Len(), full.Len())
	}
	if !reflect.DeepEqual(incremental.Stats(), full.Stats()) {
		t.Fatalf("Stats = %+v, want %+v", incremental.Stats(), full.Stats())
	}
	if !reflect.DeepEqual(incremental.AllItems(), full.AllItems()) {
		t.Fatalf("AllItems = %+v, want %+v", incremental.AllItems(), full.AllItems())
	}
	if !reflect.DeepEqual(incremental.AllPeople(), full.AllPeople()) {
		t.Fatalf("AllPeople = %+v, want %+v", incremental.AllPeople(), full.AllPeople())
	}

	queries := []Query{
		{Limit: 10, WithTotal: true},
		{Limit: 10, Type: model.TypeMovie},
		{Limit: 10, Types: []string{model.TypeMovie, model.TypeEpisode}},
		{Limit: 10, LibraryIDs: []string{"lib1", "lib2"}, WithTotal: true},
		{Limit: 10, Genres: []string{"Drama"}},
		{Limit: 10, Tags: []string{"shared"}},
		{Limit: 10, Studios: []string{"Studio A"}},
		{Limit: 10, Years: []int{2020, 2023}},
		{Limit: 10, PersonID: "p1"},
		{Limit: 10, Query: "renamed"},
		{Limit: 1, Sort: SortName, Order: "desc"},
		{Limit: 1, Sort: SortYear, Order: "asc"},
		{Limit: 1, Sort: SortAdded, Order: "desc"},
	}
	for _, query := range queries {
		compareIncrementalPage(t, incremental, full, query)
	}

	for _, kind := range []string{"genres", "tags", "studios", "years"} {
		if !reflect.DeepEqual(incremental.Values(kind), full.Values(kind)) {
			t.Fatalf("Values(%s) = %+v, want %+v", kind, incremental.Values(kind), full.Values(kind))
		}
	}
	for _, since := range []int64{0, 15, 35, 1000} {
		if !reflect.DeepEqual(incremental.Changes(since), full.Changes(since)) {
			t.Fatalf("Changes(%d) = %+v, want %+v", since, incremental.Changes(since), full.Changes(since))
		}
	}
	if !reflect.DeepEqual(incremental.Incomplete(0), full.Incomplete(0)) {
		t.Fatalf("Incomplete(0) = %+v, want %+v", incremental.Incomplete(0), full.Incomplete(0))
	}
	if !reflect.DeepEqual(incremental.Incomplete(1), full.Incomplete(1)) {
		t.Fatalf("Incomplete(1) = %+v, want %+v", incremental.Incomplete(1), full.Incomplete(1))
	}

	lookupKeys := []struct {
		label string
		left  []model.Item
		right []model.Item
	}{
		{"old path", incremental.LookupPath("/media/a.mkv"), full.LookupPath("/media/a.mkv")},
		{"new path", incremental.LookupPath("/media/a-new.mkv"), full.LookupPath("/media/a-new.mkv")},
		{"old provider", incremental.LookupProviderIDs(map[string]string{"tmdb": "1"}),
			full.LookupProviderIDs(map[string]string{"tmdb": "1"})},
		{"new provider", incremental.LookupProviderIDs(map[string]string{"tmdb": "9"}),
			full.LookupProviderIDs(map[string]string{"tmdb": "9"})},
		{"old code", incremental.LookupCode("a"), full.LookupCode("a")},
		{"new code", incremental.LookupCode("a-new"), full.LookupCode("a-new")},
	}
	for _, entry := range lookupKeys {
		if !reflect.DeepEqual(entry.left, entry.right) {
			t.Fatalf("%s = %+v, want %+v", entry.label, entry.left, entry.right)
		}
	}

	incrementalPeople, err := incremental.People(PeopleQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	fullPeople, err := full.People(PeopleQuery{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	incrementalPeople.NextCursor, fullPeople.NextCursor = "", ""
	if !reflect.DeepEqual(incrementalPeople, fullPeople) {
		t.Fatalf("People = %+v, want %+v", incrementalPeople, fullPeople)
	}
	for _, personID := range []string{"p1", "p3", "p4", "p5"} {
		if !reflect.DeepEqual(incremental.PersonItems(personID, 10), full.PersonItems(personID, 10)) {
			t.Fatalf("PersonItems(%s) = %+v, want %+v",
				personID, incremental.PersonItems(personID, 10), full.PersonItems(personID, 10))
		}
	}
	for _, itemID := range []string{"a", "c", "d"} {
		if !reflect.DeepEqual(incremental.Similar(itemID, 10), full.Similar(itemID, 10)) {
			t.Fatalf("Similar(%s) = %+v, want %+v", itemID, incremental.Similar(itemID, 10), full.Similar(itemID, 10))
		}
		left, leftOK := incremental.Feature(itemID)
		right, rightOK := full.Feature(itemID)
		if leftOK != rightOK || !reflect.DeepEqual(left, right) {
			t.Fatalf("Feature(%s) = %+v/%v, want %+v/%v", itemID, left, leftOK, right, rightOK)
		}
	}
	if _, ok := incremental.Item("b"); ok {
		t.Fatal("deleted item b still visible")
	}
	if _, ok := full.Item("b"); ok {
		t.Fatal("full rebuild unexpectedly contains b")
	}
}

func compareIncrementalPage(t *testing.T, incremental, full *Index, query Query) {
	t.Helper()
	left, err := incremental.Items(query)
	if err != nil {
		t.Fatal(err)
	}
	right, err := full.Items(query)
	if err != nil {
		t.Fatal(err)
	}
	left.NextCursor, right.NextCursor = "", ""
	if !reflect.DeepEqual(left, right) {
		t.Fatalf("Items(%+v) = %+v, want %+v", query, left, right)
	}
}

func TestIncrementalNameOnlyUpdateMatchesRebuild(t *testing.T) {
	items := []model.Item{
		{ID: "a", Name: "Alpha", SortName: "Alpha", Tags: []string{"shared"}, Genres: []string{"Drama"},
			UpdatedAt: 1, Fingerprint: "fa",
			People: []model.ItemPerson{{PersonID: "p1", Name: "One", Type: model.RoleActor}}},
		{ID: "b", Name: "Bravo", Tags: []string{"shared"}, Genres: []string{"Drama"}, UpdatedAt: 2},
	}
	people := []model.Person{{ID: "p1", Name: "One"}}
	features := []feature.Feature{{
		ItemID: "a", Fingerprint: "fa", Version: feature.Version, Status: "ok", Visual: []float32{1},
	}}
	base := BuildWithFeatures(items, people, features)
	updated := items[0]
	updated.Name, updated.SortName = "Alpha Renamed", "Alpha Renamed"
	updated.Overview, updated.UpdatedAt = "new overview", 9

	before := buildCounter.Load()
	incremental := base.WithUpsertedItem(updated)
	if builds := buildCounter.Load() - before; builds != 0 {
		t.Fatalf("name-only update performed %d full builds", builds)
	}
	full := BuildWithFeatures([]model.Item{updated, items[1]}, people, features)
	if !reflect.DeepEqual(incremental.AllItems(), full.AllItems()) ||
		!reflect.DeepEqual(incremental.Stats(), full.Stats()) {
		t.Fatalf("name-only snapshot differs from rebuild")
	}
	for _, query := range []Query{
		{Limit: 10, Sort: SortName, WithTotal: true},
		{Limit: 10, Query: "renamed"},
		{Limit: 10, Tags: []string{"shared"}},
	} {
		compareIncrementalPage(t, incremental, full, query)
	}
	if !reflect.DeepEqual(incremental.Similar("a", 10), full.Similar("a", 10)) {
		t.Fatalf("name-only Similar differs from rebuild")
	}
}

func TestIncrementalFeatureUpdateMatchesRebuild(t *testing.T) {
	items := []model.Item{
		{ID: "a", Name: "Alpha", Genres: []string{"Drama"}, Fingerprint: "fa"},
		{ID: "b", Name: "Bravo", Genres: []string{"Drama"}, Fingerprint: "fb"},
	}
	baseFeatures := []feature.Feature{
		{ItemID: "a", Fingerprint: "fa", Version: feature.Version, Status: "ok", Visual: []float32{1, 0}},
		{ItemID: "b", Fingerprint: "fb", Version: feature.Version, Status: "ok", Visual: []float32{0, 1}},
	}
	finalFeatures := []feature.Feature{
		{ItemID: "a", Fingerprint: "fa", Version: feature.Version, Status: "ok", Visual: []float32{0, 1}},
		{ItemID: "b", Fingerprint: "fb", Version: feature.Version, Status: "ok", Visual: []float32{0, 1}},
	}
	base := BuildWithFeatures(items, nil, baseFeatures)
	before := buildCounter.Load()
	incremental := base.WithUpdatedFeatures(finalFeatures)
	if builds := buildCounter.Load() - before; builds != 0 {
		t.Fatalf("feature update performed %d full builds", builds)
	}
	full := BuildWithFeatures(items, nil, finalFeatures)
	if !reflect.DeepEqual(incremental.Stats(), full.Stats()) ||
		!reflect.DeepEqual(incremental.Similar("a", 10), full.Similar("a", 10)) {
		t.Fatalf("feature-only snapshot differs from rebuild")
	}
}

func TestIncrementalDeleteMatchesRebuild(t *testing.T) {
	items := []model.Item{
		{ID: "a", Name: "Alpha", LibraryID: "lib", Type: model.TypeMovie, ProductionYear: 2020,
			Genres: []string{"Drama"}, Tags: []string{"shared"}, Path: "/media/a.mkv",
			Fingerprint: "fa"},
		{ID: "b", Name: "Bravo", LibraryID: "lib", Type: model.TypeSeries, ProductionYear: 2021,
			Genres: []string{"Comedy"}, Tags: []string{"shared"}, Path: "/media/b.mkv",
			Fingerprint: "fb"},
		{ID: "c", Name: "Charlie", LibraryID: "lib", Type: model.TypeMovie, ProductionYear: 2022,
			Genres: []string{"Drama"}, Path: "/media/c.mkv"},
	}
	features := []feature.Feature{
		{ItemID: "a", Fingerprint: "fa", Version: feature.Version, Status: "ok", Visual: []float32{1}},
		{ItemID: "b", Fingerprint: "fb", Version: feature.Version, Status: "ok", Visual: []float32{1}},
	}
	base := BuildWithFeatures(items, nil, features)
	before := buildCounter.Load()
	incremental := base.WithDeletedItem("b")
	if builds := buildCounter.Load() - before; builds != 0 {
		t.Fatalf("delete performed %d full builds", builds)
	}
	full := BuildWithFeatures([]model.Item{items[0], items[2]}, nil, features[:1])
	if !reflect.DeepEqual(incremental.AllItems(), full.AllItems()) ||
		!reflect.DeepEqual(incremental.Stats(), full.Stats()) ||
		!reflect.DeepEqual(incremental.Values("tags"), full.Values("tags")) {
		t.Fatalf("delete-only snapshot differs from rebuild")
	}
	for _, since := range []int64{0, 1, 1000} {
		if !reflect.DeepEqual(incremental.Changes(since), full.Changes(since)) {
			t.Fatalf("delete Changes(%d) differs", since)
		}
	}
	if !reflect.DeepEqual(incremental.Incomplete(0), full.Incomplete(0)) {
		t.Fatalf("delete Incomplete differs")
	}
	if !reflect.DeepEqual(incremental.Similar("a", 10), full.Similar("a", 10)) {
		t.Fatalf("delete Similar differs")
	}
}

func TestIncrementalInsertFallsBackToBuild(t *testing.T) {
	base := Build([]model.Item{{ID: "a", Name: "Alpha"}}, nil)
	added := model.Item{ID: "b", Name: "Bravo"}
	before := buildCounter.Load()
	incremental := base.WithUpsertedItem(added)
	if builds := buildCounter.Load() - before; builds != 1 {
		t.Fatalf("insert performed %d full builds, want 1", builds)
	}
	full := Build([]model.Item{{ID: "a", Name: "Alpha"}, added}, nil)
	if !reflect.DeepEqual(incremental.AllItems(), full.AllItems()) {
		t.Fatalf("insert fallback = %+v, want %+v", incremental.AllItems(), full.AllItems())
	}
}

func TestIncrementalPersonUpdateMatchesRebuild(t *testing.T) {
	items := []model.Item{{
		ID: "a", Name: "Alpha", LibraryID: "lib",
		People: []model.ItemPerson{{PersonID: "p1", Name: "One", Type: model.RoleActor}},
	}}
	base := Build(items, []model.Person{{ID: "p1", Name: "One"}})
	updated := model.Person{ID: "p1", Name: "One Renamed", OriginalName: "First"}
	before := buildCounter.Load()
	incremental := base.WithUpsertedPerson(updated)
	if builds := buildCounter.Load() - before; builds != 0 {
		t.Fatalf("person update performed %d full builds", builds)
	}
	full := Build(items, []model.Person{updated})
	if !reflect.DeepEqual(incremental.AllPeople(), full.AllPeople()) ||
		!reflect.DeepEqual(incremental.Stats(), full.Stats()) {
		t.Fatalf("person-only snapshot differs from rebuild")
	}
	left, _ := incremental.People(PeopleQuery{Limit: 10})
	right, _ := full.People(PeopleQuery{Limit: 10})
	left.NextCursor, right.NextCursor = "", ""
	if !reflect.DeepEqual(left, right) {
		t.Fatalf("person query = %+v, want %+v", left, right)
	}
}

func TestIncrementalFeatureAndPersonMutationsUseFastPath(t *testing.T) {
	base := BuildWithFeatures(
		[]model.Item{{ID: "a", Name: "Alpha", Fingerprint: "fa",
			People: []model.ItemPerson{{PersonID: "p1", Name: "One", Type: model.RoleActor}}}},
		[]model.Person{{ID: "p1", Name: "One"}},
		[]feature.Feature{{ItemID: "a", Fingerprint: "fa", Version: feature.Version, Status: "ok", Visual: []float32{1}}},
	)
	person := model.Person{ID: "p2", Name: "Two"}
	features := []feature.Feature{{ItemID: "a", Fingerprint: "fa", Version: feature.Version, Status: "ok", Visual: []float32{0, 1}}}
	before := buildCounter.Load()
	next := base.WithMutations([]Mutation{
		{Person: &person},
		{Features: features, FeaturesSet: true},
	})
	if builds := buildCounter.Load() - before; builds != 0 {
		t.Fatalf("feature/person mutations performed %d full builds", builds)
	}
	if got, ok := next.Person("p2"); !ok || got.Name != "Two" {
		t.Fatalf("person p2 = %+v ok=%v", got, ok)
	}
	if got, ok := next.Feature("a"); !ok || !reflect.DeepEqual(got.Visual, []float32{0, 1}) {
		t.Fatalf("feature a = %+v ok=%v", got, ok)
	}
}

func TestIncrementalCompactsAfterManyDeletes(t *testing.T) {
	items := make([]model.Item, 100)
	mutations := make([]Mutation, 0, 70)
	for index := range items {
		items[index] = model.Item{ID: fmt.Sprintf("item-%03d", index), Name: fmt.Sprintf("Item %03d", index)}
		if index < 70 {
			mutations = append(mutations, Mutation{DeleteID: items[index].ID})
		}
	}
	base := Build(items, nil)
	before := buildCounter.Load()
	next := base.WithMutations(mutations)
	if builds := buildCounter.Load() - before; builds != 1 {
		t.Fatalf("delete compaction performed %d full builds, want 1", builds)
	}
	if next.Len() != 30 {
		t.Fatalf("compacted Len = %d, want 30", next.Len())
	}
	if next.removed.count() != 0 {
		t.Fatalf("compacted index still has %d tombstones", next.removed.count())
	}
	if got := len(next.AllItems()); got != 30 {
		t.Fatalf("compacted AllItems = %d, want 30", got)
	}
}

func TestIncrementalImageOnlyUpdateSharesUnrelatedContainers(t *testing.T) {
	items := []model.Item{
		{
			ID: "a", Name: "Alpha", SortName: "Alpha", Overview: "overview", ProductionYear: 2020,
			RuntimeTicks: 100, LibraryID: "lib", Type: model.TypeMovie,
			Genres: []string{"Drama"}, Tags: []string{"tag-a"}, Studios: []string{"Studio"},
			Path: "/media/a.mkv", DateCreated: "2020-01-01T00:00:00Z", UpdatedAt: 10,
			People: []model.ItemPerson{{PersonID: "p1", Name: "One", Type: model.RoleActor}},
		},
		{
			ID: "b", Name: "Bravo", SortName: "Bravo", Overview: "overview", ProductionYear: 2021,
			RuntimeTicks: 100, LibraryID: "lib", Type: model.TypeMovie,
			Genres: []string{"Drama"}, Tags: []string{"tag-b"}, Studios: []string{"Studio"},
			Path: "/media/b.mkv", DateCreated: "2021-01-01T00:00:00Z", UpdatedAt: 20,
			People: []model.ItemPerson{{PersonID: "p1", Name: "One", Type: model.RoleActor}},
		},
	}
	base := Build(items, []model.Person{{ID: "p1", Name: "One"}})
	updated := items[0]
	updated.Images = []model.Image{{
		ItemID: "a", Type: model.ImagePrimary, Path: "/media/a-poster.jpg", ETag: "image",
	}}
	updated.UpdatedAt = 30

	next := base.WithUpsertedItem(updated)

	if next.Version() <= base.Version() {
		t.Fatal("image-only update did not advance index version")
	}
	baseItem, _ := base.Item("a")
	if len(baseItem.Images) != 0 {
		t.Fatalf("old snapshot gained images: %+v", baseItem.Images)
	}
	nextItem, _ := next.Item("a")
	if len(nextItem.Images) != 1 || nextItem.Images[0].Path != "/media/a-poster.jpg" {
		t.Fatalf("new snapshot image = %+v", nextItem.Images)
	}

	if !sameMapPointer(base.libraryBits, next.libraryBits) ||
		!sameMapPointer(base.genreBits, next.genreBits) ||
		!sameMapPointer(base.tagBits, next.tagBits) ||
		!sameMapPointer(base.studioBits, next.studioBits) ||
		!sameMapPointer(base.personBits, next.personBits) {
		t.Fatal("image-only update copied an unrelated bitset container")
	}
	if !sameMapPointer(base.itemIndex, next.itemIndex) ||
		!sameMapPointer(base.features, next.features) ||
		!sameMapPointer(base.searchNgrams, next.searchNgrams) ||
		!sameMapPointer(base.personItems, next.personItems) ||
		!sameMapPointer(base.lookupPaths, next.lookupPaths) ||
		!sameMapPointer(base.orders, next.orders) ||
		!sameMapPointer(base.ranks, next.ranks) ||
		!sameMapPointer(base.tagIDF, next.tagIDF) ||
		!sameMapPointer(base.stats.Types, next.stats.Types) {
		t.Fatal("image-only update copied an unrelated index map")
	}
	if !sameSlicePointer(base.orders[SortYear], next.orders[SortYear]) ||
		!sameSlicePointer(base.haystack, next.haystack) ||
		!sameSlicePointer(base.people, next.people) ||
		sameSlicePointer(base.items, next.items) {
		t.Fatal("image-only update copied the wrong sequence containers")
	}
	if sameSlicePointer(base.updatedOrder, next.updatedOrder) ||
		sameSlicePointer(base.incompleteOrder, next.incompleteOrder) {
		t.Fatal("image-only update did not update affected aggregate sequences")
	}
}

func TestIncrementalUnindexedMetadataOnlyCopiesItems(t *testing.T) {
	items := []model.Item{
		{
			ID: "a", Name: "Alpha", Overview: "complete", ProductionYear: 2020, RuntimeTicks: 100,
			LibraryID: "lib", Type: model.TypeMovie, Genres: []string{"Drama"}, Tags: []string{"tag"},
			Studios: []string{"Studio"}, Path: "/media/a.mkv", UpdatedAt: 10,
			Images: []model.Image{{Path: "/media/a-poster.jpg"}},
		},
		{
			ID: "b", Name: "Bravo", Overview: "complete", ProductionYear: 2021, RuntimeTicks: 100,
			LibraryID: "lib", Type: model.TypeMovie, Path: "/media/b.mkv", UpdatedAt: 20,
		},
	}
	base := Build(items, nil)
	updated := items[0]
	updated.Overview = "updated overview"

	next := base.WithUpsertedItem(updated)

	if got, _ := base.Item("a"); got.Overview != "complete" {
		t.Fatalf("old snapshot overview changed: %v", got.Overview)
	}
	if got, _ := next.Item("a"); got.Overview != "updated overview" {
		t.Fatalf("new snapshot overview = %v", got.Overview)
	}
	if sameSlicePointer(base.items, next.items) {
		t.Fatal("item update reused the old items slice")
	}
	for label, same := range map[string]bool{
		"item index":        sameMapPointer(base.itemIndex, next.itemIndex),
		"tag bits":          sameMapPointer(base.tagBits, next.tagBits),
		"person items":      sameMapPointer(base.personItems, next.personItems),
		"lookup paths":      sameMapPointer(base.lookupPaths, next.lookupPaths),
		"orders":            sameMapPointer(base.orders, next.orders),
		"ranks":             sameMapPointer(base.ranks, next.ranks),
		"people":            sameSlicePointer(base.people, next.people),
		"updated order":     sameSlicePointer(base.updatedOrder, next.updatedOrder),
		"incomplete order":  sameSlicePointer(base.incompleteOrder, next.incompleteOrder),
		"tag labels":        sameMapPointer(base.tagLabels, next.tagLabels),
		"feature IDF":       sameMapPointer(base.tagIDF, next.tagIDF),
		"stats type counts": sameMapPointer(base.stats.Types, next.stats.Types),
	} {
		if !same {
			t.Fatalf("unindexed metadata update copied %s", label)
		}
	}
}

func TestIncrementalSelectiveCopyPreservesOldSnapshot(t *testing.T) {
	items := []model.Item{
		{
			ID: "a", Name: "Alpha", LibraryID: "lib", Type: model.TypeMovie,
			Genres: []string{"Drama"}, Tags: []string{"shared", "a-only"}, Studios: []string{"Studio A"},
			Path: "/media/a.mkv", ProviderIDs: map[string]string{"tmdb": "1"},
			People: []model.ItemPerson{
				{PersonID: "p1", Name: "One", Type: model.RoleActor},
				{PersonID: "p2", Name: "Two", Type: model.RoleDirector},
			},
			UpdatedAt: 10,
		},
		{
			ID: "b", Name: "Bravo", LibraryID: "lib", Type: model.TypeMovie,
			Genres: []string{"Comedy"}, Tags: []string{"shared", "b-only"}, Studios: []string{"Studio B"},
			Path: "/media/b.mkv", ProviderIDs: map[string]string{"tmdb": "2"},
			People: []model.ItemPerson{
				{PersonID: "p1", Name: "One", Type: model.RoleActor},
				{PersonID: "p3", Name: "Three", Type: model.RoleActor},
			},
			UpdatedAt: 20,
		},
	}
	base := Build(items, []model.Person{
		{ID: "p1", Name: "One"}, {ID: "p2", Name: "Two"}, {ID: "p3", Name: "Three"},
		{ID: "p4", Name: "Four"},
	})
	updated := items[0]
	updated.Path = "/media/a-new.mkv"
	updated.ProviderIDs = map[string]string{"tmdb": "9"}
	updated.Genres = []string{"Horror"}
	updated.Tags = []string{"shared", "new-tag"}
	updated.Studios = []string{"Studio C"}
	updated.People = []model.ItemPerson{{PersonID: "p4", Name: "Four Renamed", Type: model.RoleActor}}

	next := base.WithUpsertedItem(updated)

	if got := base.LookupPath("/media/a.mkv"); len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("old snapshot path lookup changed: %+v", got)
	}
	if got := base.LookupProviderIDs(map[string]string{"tmdb": "1"}); len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("old snapshot provider lookup changed: %+v", got)
	}
	if got := base.LookupCode("a"); len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("old snapshot code lookup changed: %+v", got)
	}
	if got := base.Values("tags"); !containsValueCount(got, "a-only", 1) || !containsValueCount(got, "shared", 2) {
		t.Fatalf("old snapshot tag values changed: %+v", got)
	}
	if got := base.PersonItems("p1", 10); len(got) != 2 {
		t.Fatalf("old snapshot person items changed: %+v", got)
	}
	if got, _ := base.Person("p1"); got.Name != "One" {
		t.Fatalf("old snapshot person changed: %+v", got)
	}

	if got := next.LookupPath("/media/a.mkv"); len(got) != 0 {
		t.Fatalf("new snapshot kept old path: %+v", got)
	}
	if got := next.LookupPath("/media/a-new.mkv"); len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("new snapshot missing new path: %+v", got)
	}
	if got := next.LookupProviderIDs(map[string]string{"tmdb": "9"}); len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("new snapshot missing new provider: %+v", got)
	}
	if got := next.PersonItems("p1", 10); len(got) != 1 || got[0].ID != "b" {
		t.Fatalf("new snapshot person items = %+v", got)
	}
	if got := next.PersonItems("p2", 10); len(got) != 0 {
		t.Fatalf("removed person still has items: %+v", got)
	}
	if got, _ := next.Person("p4"); got.Name != "Four Renamed" {
		t.Fatalf("new snapshot person = %+v", got)
	}
	if !sameSlicePointer(base.personItems["p3"], next.personItems["p3"]) {
		t.Fatal("unaffected person item slice was copied")
	}
	if !sameSlicePointer(base.lookupPaths["/media/b.mkv"], next.lookupPaths["/media/b.mkv"]) {
		t.Fatal("unaffected lookup slice was copied")
	}
	if !samePointer(base.tagBits["b-only"], next.tagBits["b-only"]) {
		t.Fatal("unaffected posting was copied")
	}
}

func TestIncrementalLabelOnlyChangeMatchesRebuild(t *testing.T) {
	items := []model.Item{
		{ID: "a", Name: "Alpha", Genres: []string{"Drama"}, UpdatedAt: 1},
		{ID: "b", Name: "Bravo", Genres: []string{"Drama"}, UpdatedAt: 2},
	}
	base := Build(items, nil)
	updated := items[0]
	updated.Genres = []string{"  DRAMA  "}

	before := buildCounter.Load()
	next := base.WithUpsertedItem(updated)
	if builds := buildCounter.Load() - before; builds != 0 {
		t.Fatalf("label-only update performed %d full builds", builds)
	}
	full := Build([]model.Item{updated, items[1]}, nil)
	if !reflect.DeepEqual(next.Values("genres"), full.Values("genres")) {
		t.Fatalf("genre values = %+v, want %+v", next.Values("genres"), full.Values("genres"))
	}
	if !sameMapPointer(base.tagIDF, next.tagIDF) {
		t.Fatal("label-only update rebuilt tag IDF")
	}
}

func TestIncrementalDeletePreservesAnalyzedCount(t *testing.T) {
	items := []model.Item{
		{ID: "a", Name: "Alpha"},
		{ID: "b", Name: "Bravo", Fingerprint: "fb"},
	}
	features := []feature.Feature{{
		ItemID: "b", Fingerprint: "fb", Version: feature.Version, Status: "ok", Visual: []float32{1},
	}}
	base := BuildWithFeatures(items, nil, features)
	if got := base.Stats().Analyzed; got != 1 {
		t.Fatalf("base analyzed = %d, want 1", got)
	}
	withoutA := base.WithDeletedItem("a")
	if got := withoutA.Stats().Analyzed; got != 1 {
		t.Fatalf("after deleting unanalyzed item analyzed = %d, want 1", got)
	}
	withoutB := withoutA.WithDeletedItem("b")
	if got := withoutB.Stats().Analyzed; got != 0 {
		t.Fatalf("after deleting analyzed item analyzed = %d, want 0", got)
	}
}

func TestIncrementalUpdateRepairsMissingPersonRecord(t *testing.T) {
	item := model.Item{
		ID: "a", Name: "Alpha", UpdatedAt: 10,
		People: []model.ItemPerson{{PersonID: "p1", Name: "One", Type: model.RoleActor}},
	}
	base := Build([]model.Item{item}, nil)
	updated := item
	updated.CommunityRating = 8
	next := base.WithUpsertedItem(updated)

	person, ok := next.Person("p1")
	if !ok || person.Name != "One" || person.UpdatedAt != item.UpdatedAt {
		t.Fatalf("repaired person = %+v ok=%v", person, ok)
	}
}

func TestIncrementalBatchRebuildDetectionUsesTouchedItems(t *testing.T) {
	base := Build([]model.Item{{ID: "a", Name: "Alpha"}, {ID: "b", Name: "Bravo"}}, nil)
	updatedA := model.Item{ID: "a", Name: "Alpha Updated"}
	before := buildCounter.Load()
	next := base.WithMutations([]Mutation{
		{Upsert: &updatedA},
		{DeleteID: "b"},
		{DeleteID: "missing"},
	})
	if builds := buildCounter.Load() - before; builds != 0 {
		t.Fatalf("update/delete batch performed %d full builds", builds)
	}
	if next.Len() != 1 {
		t.Fatalf("update/delete batch Len = %d, want 1", next.Len())
	}

	before = buildCounter.Load()
	revived := base.WithMutations([]Mutation{{DeleteID: "a"}, {Upsert: &updatedA}})
	if builds := buildCounter.Load() - before; builds != 1 {
		t.Fatalf("delete/reinsert batch performed %d full builds, want 1", builds)
	}
	if got, ok := revived.Item("a"); !ok || got.Name != "Alpha Updated" {
		t.Fatalf("delete/reinsert item = %+v ok=%v", got, ok)
	}
}

func TestIncrementalFieldUpdatesMatchRebuild(t *testing.T) {
	baseItems := []model.Item{
		{
			ID: "a", Name: "Alpha", Overview: "overview", ProductionYear: 2020, RuntimeTicks: 100,
			LibraryID: "lib1", Type: model.TypeMovie, Genres: []string{"Drama"},
			Tags: []string{"shared"}, Studios: []string{"Studio A"}, Series: "Series A",
			Path: "/media/a.mkv", Sources: []model.MediaSource{{Path: "/media/a-alt.mkv"}},
			ProviderIDs: map[string]string{"tmdb": "1"}, DateCreated: "2020-01-01T00:00:00Z",
			UpdatedAt: 10, Fingerprint: "fa", CommunityRating: 5,
			People: []model.ItemPerson{
				{PersonID: "p1", Name: "One", Type: model.RoleActor},
				{PersonID: "p2", Name: "Two", Type: model.RoleDirector},
			},
			Images: []model.Image{{Path: "/media/a-poster.jpg"}},
		},
		{
			ID: "b", Name: "Bravo", Overview: "overview", ProductionYear: 2021, RuntimeTicks: 100,
			LibraryID: "lib1", Type: model.TypeMovie, Genres: []string{"Drama"},
			Tags: []string{"shared"}, Studios: []string{"Studio B"}, Series: "Series B",
			Path: "/media/b.mkv", ProviderIDs: map[string]string{"tmdb": "2"},
			DateCreated: "2021-01-01T00:00:00Z", UpdatedAt: 20, Fingerprint: "fb",
			People: []model.ItemPerson{{PersonID: "p1", Name: "One", Type: model.RoleActor}},
			Images: []model.Image{{Path: "/media/b-poster.jpg"}},
		},
	}
	basePeople := []model.Person{{ID: "p1", Name: "One"}, {ID: "p2", Name: "Two"}}
	features := []feature.Feature{
		{ItemID: "a", Fingerprint: "fa", Version: feature.Version, Status: "ok", Visual: []float32{1, 0}},
		{ItemID: "b", Fingerprint: "fb", Version: feature.Version, Status: "ok", Visual: []float32{0, 1}},
	}
	base := BuildWithFeatures(baseItems, basePeople, features)
	cases := []struct {
		name         string
		mutate       func(*model.Item)
		renamePerson string
	}{
		{"images", func(item *model.Item) {
			item.Images = []model.Image{{Path: "/media/a-poster-new.jpg"}}
		}, ""},
		{"overview", func(item *model.Item) { item.Overview = "new overview" }, ""},
		{"name", func(item *model.Item) { item.Name = "Alpha Renamed" }, ""},
		{"sort_name", func(item *model.Item) { item.SortName = "Zulu" }, ""},
		{"production_year", func(item *model.Item) { item.ProductionYear = 2022 }, ""},
		{"library_id", func(item *model.Item) { item.LibraryID = "lib2" }, ""},
		{"type", func(item *model.Item) { item.Type = model.TypeSeries }, ""},
		{"genres", func(item *model.Item) { item.Genres = []string{"Comedy"} }, ""},
		{"tags", func(item *model.Item) { item.Tags = []string{"new-tag"} }, ""},
		{"studios", func(item *model.Item) { item.Studios = []string{"Studio C"} }, ""},
		{"series", func(item *model.Item) { item.Series = "Series C" }, ""},
		{"path", func(item *model.Item) { item.Path = "/media/a-new.mkv" }, ""},
		{"sources", func(item *model.Item) {
			item.Sources = []model.MediaSource{{Path: "/media/a-alt-new.mkv"}}
		}, ""},
		{"provider_ids", func(item *model.Item) {
			item.ProviderIDs = map[string]string{"tmdb": "9"}
		}, ""},
		{"people_role", func(item *model.Item) {
			item.People = []model.ItemPerson{
				{PersonID: "p1", Name: "One", Type: model.RoleDirector},
				{PersonID: "p2", Name: "Two", Type: model.RoleDirector},
			}
		}, ""},
		{"people_name", func(item *model.Item) {
			item.People = []model.ItemPerson{
				{PersonID: "p1", Name: "One Renamed", Type: model.RoleActor},
				{PersonID: "p2", Name: "Two", Type: model.RoleDirector},
			}
		}, "One Renamed"},
		{"date_created", func(item *model.Item) { item.DateCreated = "2023-01-01T00:00:00Z" }, ""},
		{"updated_at", func(item *model.Item) { item.UpdatedAt = 25 }, ""},
		{"fingerprint", func(item *model.Item) { item.Fingerprint = "fa2" }, ""},
		{"runtime_ticks", func(item *model.Item) { item.RuntimeTicks = 200 }, ""},
		{"community_rating", func(item *model.Item) { item.CommunityRating = 8.5 }, ""},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			updated := baseItems[0]
			testCase.mutate(&updated)
			next := base.WithUpsertedItem(updated)
			wantPeople := []model.Person{
				{ID: "p1", Name: "One"},
				{ID: "p2", Name: "Two"},
			}
			if testCase.renamePerson != "" {
				wantPeople[0].Name = testCase.renamePerson
			}
			full := BuildWithFeatures([]model.Item{updated, baseItems[1]}, wantPeople, features)
			compareIncrementalIndexes(t, next, full)
		})
	}
}

func compareIncrementalIndexes(t *testing.T, incremental, full *Index) {
	t.Helper()
	if !reflect.DeepEqual(incremental.AllItems(), full.AllItems()) {
		t.Fatalf("AllItems differs from rebuild")
	}
	if !reflect.DeepEqual(incremental.AllPeople(), full.AllPeople()) {
		t.Fatalf("AllPeople differs from rebuild")
	}
	if !reflect.DeepEqual(incremental.Stats(), full.Stats()) {
		t.Fatalf("Stats = %+v, want %+v", incremental.Stats(), full.Stats())
	}
	for _, query := range []Query{
		{Limit: 10, WithTotal: true},
		{Limit: 10, Sort: SortName, Order: "desc"},
		{Limit: 10, Sort: SortYear},
		{Limit: 10, Sort: SortAdded, Order: "desc"},
		{Limit: 10, Type: model.TypeMovie},
		{Limit: 10, Genres: []string{"Drama"}},
		{Limit: 10, Tags: []string{"shared"}},
		{Limit: 10, Studios: []string{"Studio A"}},
		{Limit: 10, Years: []int{2020}},
		{Limit: 10, LibraryIDs: []string{"lib1"}},
		{Limit: 10, PersonID: "p1"},
		{Limit: 10, Query: "alpha"},
	} {
		compareIncrementalPage(t, incremental, full, query)
	}
	for _, kind := range []string{"genres", "tags", "studios", "years"} {
		if !reflect.DeepEqual(incremental.Values(kind), full.Values(kind)) {
			t.Fatalf("Values(%s) = %+v, want %+v", kind, incremental.Values(kind), full.Values(kind))
		}
	}
	for _, since := range []int64{0, 10, 20, 1000} {
		if !reflect.DeepEqual(incremental.Changes(since), full.Changes(since)) {
			t.Fatalf("Changes(%d) differs from rebuild", since)
		}
	}
	if !reflect.DeepEqual(incremental.Incomplete(0), full.Incomplete(0)) {
		t.Fatalf("Incomplete differs from rebuild")
	}
	for _, raw := range []string{
		"/media/a.mkv", "/media/a-new.mkv", "/media/a-alt.mkv", "/media/a-alt-new.mkv", "/media/b.mkv",
	} {
		if !reflect.DeepEqual(incremental.LookupPath(raw), full.LookupPath(raw)) {
			t.Fatalf("LookupPath(%s) differs from rebuild", raw)
		}
	}
	for _, code := range []string{"a", "a-new", "a-alt", "a-alt-new", "b"} {
		if !reflect.DeepEqual(incremental.LookupCode(code), full.LookupCode(code)) {
			t.Fatalf("LookupCode(%s) differs from rebuild", code)
		}
	}
	for _, provider := range []string{"1", "2", "9"} {
		query := map[string]string{"tmdb": provider}
		if !reflect.DeepEqual(incremental.LookupProviderIDs(query), full.LookupProviderIDs(query)) {
			t.Fatalf("LookupProviderIDs(tmdb=%s) differs from rebuild", provider)
		}
	}
	for _, personID := range []string{"p1", "p2"} {
		if !reflect.DeepEqual(incremental.PersonItems(personID, 10), full.PersonItems(personID, 10)) {
			t.Fatalf("PersonItems(%s) differs from rebuild", personID)
		}
	}
	for _, itemID := range []string{"a", "b"} {
		if !reflect.DeepEqual(incremental.Similar(itemID, 10), full.Similar(itemID, 10)) {
			t.Fatalf("Similar(%s) differs from rebuild", itemID)
		}
	}
}

func sameMapPointer[K comparable, V any](left, right map[K]V) bool {
	return reflect.ValueOf(left).Pointer() == reflect.ValueOf(right).Pointer()
}

func sameSlicePointer[V any](left, right []V) bool {
	return reflect.ValueOf(left).Pointer() == reflect.ValueOf(right).Pointer()
}

func samePointer[T any](left, right *T) bool {
	return left == right
}

func containsValueCount(values []ValueCount, value string, count int) bool {
	for _, entry := range values {
		if entry.Value == value && entry.Count == count {
			return true
		}
	}
	return false
}
