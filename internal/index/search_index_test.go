package index

import (
	"testing"

	"vfast/internal/model"
)

func TestNgramExtractionAndPostingOps(t *testing.T) {
	if got := queryNgrams(""); len(got) != 0 {
		t.Fatalf("empty queryNgrams = %v", got)
	}
	if got := queryNgrams("ab"); len(got) != 0 {
		t.Fatalf("2-char ASCII should produce no n-grams, got %v", got)
	}
	if got := queryNgrams("星"); len(got) != 1 || got[0]&ngramUnigramFlag == 0 {
		t.Fatalf("1-char CJK should produce 1 unigram, got %v", got)
	}
	if got := queryNgrams("星辰"); len(got) != 1 || got[0]&ngramBigramFlag == 0 {
		t.Fatalf("2-char CJK should produce 1 bigram, got %v", got)
	}
	if got := queryNgrams("ssni-200"); len(got) != 6 {
		t.Fatalf("ssni-200 should produce 6 trigrams, got %d", len(got))
	}
	if got := queryNgrams("a星"); len(got) != 1 {
		t.Fatalf("mixed ASCII+CJK should produce 1 bigram, got %v", got)
	}

	// Sparse and dense postingBits intersection/count/iteration.
	var nilPosting *postingBits
	b := makeBitset(200)
	b.set(1)
	nilPosting.intersectInto(b)
	if !bitsetIsEmpty(b) {
		t.Fatal("nil posting intersectInto should clear target")
	}
	if !nilPosting.isEmptyIntersect(b) || nilPosting.intersectCount(b) != 0 {
		t.Fatal("nil posting should be empty")
	}
	nilPosting.forEachInBitset(b, func(int) bool {
		t.Fatal("nil posting should not invoke callback")
		return true
	})

	sparseMap := map[string]*postingBits{}
	addPosting(sparseMap, "k", 2)
	addPosting(sparseMap, "k", 70)
	addPosting(sparseMap, "k", 130)
	sparse := sparseMap["k"]
	if sparse.indexes == nil {
		t.Fatal("expected sparse postingBits to have non-nil indexes")
	}
	dense := &postingBits{words: makeBitset(200)}
	dense.set(2)
	dense.set(70)
	dense.set(190)

	mask := makeBitset(200)
	mask.set(2)
	mask.set(70)
	mask.set(190)

	if sparse.isEmptyIntersect(nil) || dense.isEmptyIntersect(nil) {
		t.Fatal("non-empty posting should not be empty against nil mask")
	}
	if sparse.intersectCount(nil) != 3 || dense.intersectCount(nil) != 3 {
		t.Fatalf("unmasked counts: sparse=%d dense=%d", sparse.intersectCount(nil), dense.intersectCount(nil))
	}
	if sparse.intersectCount(mask) != 2 || dense.intersectCount(mask) != 3 {
		t.Fatalf("masked counts: sparse=%d dense=%d", sparse.intersectCount(mask), dense.intersectCount(mask))
	}
	if sparse.isEmptyIntersect(mask) || dense.isEmptyIntersect(mask) {
		t.Fatal("expected non-empty intersection")
	}
	disjoint := makeBitset(200)
	disjoint.set(5)
	if !sparse.isEmptyIntersect(disjoint) || !dense.isEmptyIntersect(disjoint) {
		t.Fatal("expected empty intersection with disjoint mask")
	}

	target := makeBitset(200)
	target.set(2)
	target.set(65)
	target.set(70)
	target.set(130)
	target.set(195)
	sparse.intersectInto(target)
	if target.count() != 3 || !target.contains(2) || !target.contains(70) || !target.contains(130) {
		t.Fatalf("sparse intersectInto unexpected bits: count=%d", target.count())
	}
	dense.intersectInto(target)
	if target.count() != 2 || !target.contains(2) || !target.contains(70) {
		t.Fatalf("dense intersectInto unexpected bits: count=%d", target.count())
	}

	// Early stop in forEachInBitset (both sparse and dense) and short mask truncation.
	var seen []int
	sparse.forEachInBitset(mask, func(ord int) bool {
		seen = append(seen, ord)
		return false
	})
	if len(seen) != 1 || seen[0] != 2 {
		t.Fatalf("sparse early stop = %v", seen)
	}
	seen = seen[:0]
	dense.forEachInBitset(mask, func(ord int) bool {
		seen = append(seen, ord)
		return false
	})
	if len(seen) != 1 || seen[0] != 2 {
		t.Fatalf("dense early stop = %v", seen)
	}
	shortMask := makeBitset(64)
	shortMask.set(2)
	seen = seen[:0]
	sparse.forEachInBitset(shortMask, func(ord int) bool {
		seen = append(seen, ord)
		return true
	})
	if len(seen) != 1 || seen[0] != 2 {
		t.Fatalf("sparse short mask = %v", seen)
	}
	seen = seen[:0]
	dense.forEachInBitset(shortMask, func(ord int) bool {
		seen = append(seen, ord)
		return true
	})
	if len(seen) != 1 || seen[0] != 2 {
		t.Fatalf("dense short mask = %v", seen)
	}
	// Intersect into shorter target bitset.
	shortTarget := makeBitset(64)
	shortTarget.set(2)
	sparse.intersectInto(shortTarget)
	if shortTarget.count() != 1 {
		t.Fatalf("short target count = %d", shortTarget.count())
	}
	// matchNgrams early exit when intersection becomes empty across two existing n-grams.
	postings := map[uint64]*postingBits{}
	for g := range ngramSetForText("aaa") {
		addPosting(postings, g, 0)
	}
	for g := range ngramSetForText("bbb") {
		addPosting(postings, g, 1)
	}
	if emptyCand, used := matchNgrams(postings, 10, "aaa bbb"); !used || !bitsetIsEmpty(emptyCand) {
		t.Fatalf("expected empty intersection for disjoint n-grams: used=%v count=%d", used, emptyCand.count())
	}
	if _, used := matchNgrams(nil, 10, "aaa"); used {
		t.Fatal("nil index should not use n-grams")
	}
}

func TestSearchIndexHelpersAndIncrementalSync(t *testing.T) {
	items := []model.Item{
		{
			ID: "m1", LibraryID: "lib1", Type: model.TypeMovie, Name: "星辰大海 SSNI-100",
			Overview: "经典作品", DateCreated: "2025-01-01T00:00:00Z", UpdatedAt: 100,
			People: []model.ItemPerson{
				{PersonID: "p1", Name: "张三", Type: model.RoleActor},
				{PersonID: "p2", Name: "李四", Type: "Director"},
			},
			Tags: []string{"科幻"}, Genres: []string{"剧情"}, Studios: []string{"S1"},
			ProviderIDs: map[string]string{"code": "SSNI-100"},
		},
		{
			ID: "m2", LibraryID: "lib2", Type: model.TypeMovie, Name: "Alpha Bravo",
			DateCreated: "2025-01-02T00:00:00Z", UpdatedAt: 200,
			People: []model.ItemPerson{
				{PersonID: "p1", Name: "张三", Type: model.RoleActor},
			},
		},
		{
			ID: "e1", LibraryID: "lib1", Type: model.TypeEpisode, Name: "Episode One",
			DateCreated: "2025-01-03T00:00:00Z", UpdatedAt: 300,
			People: []model.ItemPerson{
				{PersonID: "p1", Name: "张三", Type: model.RoleActor},
			},
		},
	}
	people := []model.Person{
		{ID: "p1", Name: "张三", OriginalName: "Zhang San", Overview: "主演简介", Tags: []string{"热门"}},
		{ID: "p2", Name: "李四", OriginalName: "Li Si"},
		{ID: "p3", Name: "孤儿演员", OriginalName: "Orphan"},
	}
	ix := Build(items, people)

	if ptr, ok := ix.ItemPtr("m1"); !ok || ptr.ID != "m1" {
		t.Fatalf("ItemPtr(m1) = %v, %v", ptr, ok)
	}
	if _, ok := ix.ItemPtr("missing"); ok {
		t.Fatal("ItemPtr(missing) should be false")
	}
	if _, ok := (*Index)(nil).ItemPtr("m1"); ok {
		t.Fatal("nil Index ItemPtr should be false")
	}
	if (*Index)(nil).CountMatch(Query{}) != 0 {
		t.Fatal("nil Index CountMatch should be 0")
	}
	if ix.CountMatch(Query{}) != 3 || ix.CountMatch(Query{LibraryIDs: []string{"lib1"}, Type: model.TypeMovie}) != 1 {
		t.Fatalf("CountMatch mismatch")
	}

	// ForEachOrderedEntry asc & desc + early stop + nil safety.
	(*Index)(nil).ForEachOrderedEntry(SortAdded, true, Query{}, func(*model.Item, string) bool { return true })
	var descIDs, ascIDs []string
	ix.ForEachOrderedEntry(SortAdded, true, Query{Type: model.TypeMovie}, func(item *model.Item, _ string) bool {
		descIDs = append(descIDs, item.ID)
		return true
	})
	if len(descIDs) != 2 || descIDs[0] != "m2" || descIDs[1] != "m1" {
		t.Fatalf("descIDs = %v", descIDs)
	}
	descEarly := 0
	ix.ForEachOrderedEntry(SortAdded, true, Query{}, func(*model.Item, string) bool {
		descEarly++
		return false
	})
	if descEarly != 1 {
		t.Fatalf("descEarly = %d, want 1", descEarly)
	}
	ix.ForEachOrderedEntry(SortAdded, false, Query{Type: model.TypeMovie}, func(item *model.Item, _ string) bool {
		ascIDs = append(ascIDs, item.ID)
		return false
	})
	if len(ascIDs) != 1 || ascIDs[0] != "m1" {
		t.Fatalf("ascIDs early stop = %v", ascIDs)
	}
	// Empty index ForEachOrderedEntry is a no-op.
	Build(nil, nil).ForEachOrderedEntry(SortAdded, true, Query{}, func(*model.Item, string) bool {
		t.Fatal("empty index should not invoke callback")
		return true
	})
	// Nil index NewPersonScopeCounter returns safe empty counter.
	if in, cnt := (*Index)(nil).NewPersonScopeCounter(nil, "", nil).Stats("p1"); in || cnt != 0 {
		t.Fatalf("nil index scope counter = (%v, %d)", in, cnt)
	}

	// Search candidates (n-gram hit, miss, short query fallback).
	(*Index)(nil).ForEachSearchCandidate(Query{}, "ssni", func(*model.Item) bool { return true })
	(*Index)(nil).ForEachPersonSearchCandidate("张三", func(*model.Person) bool { return true })
	var found []string
	ix.ForEachSearchCandidate(Query{}, "ssni-100", func(item *model.Item) bool {
		found = append(found, item.ID)
		return true
	})
	if len(found) != 1 || found[0] != "m1" {
		t.Fatalf("ForEachSearchCandidate(ssni-100) = %v", found)
	}
	found = found[:0]
	ix.ForEachSearchCandidate(Query{LibraryIDs: []string{"lib2"}}, "星辰", func(item *model.Item) bool {
		found = append(found, item.ID)
		return true
	})
	if len(found) != 0 {
		t.Fatalf("expected 0 hits in lib2 for 星辰, got %v", found)
	}
	found = found[:0]
	ix.ForEachSearchCandidate(Query{}, "a", func(item *model.Item) bool {
		found = append(found, item.ID)
		return false
	})
	if len(found) != 1 {
		t.Fatalf("short fallback early stop = %v", found)
	}

	var foundPeople []string
	ix.ForEachPersonSearchCandidate("主演", func(person *model.Person) bool {
		foundPeople = append(foundPeople, person.ID)
		return true
	})
	if len(foundPeople) != 1 || foundPeople[0] != "p1" {
		t.Fatalf("ForEachPersonSearchCandidate(主演) = %v", foundPeople)
	}
	foundPeople = foundPeople[:0]
	ix.ForEachPersonSearchCandidate("张", func(person *model.Person) bool {
		foundPeople = append(foundPeople, person.ID)
		return false
	})
	if len(foundPeople) != 1 {
		t.Fatalf("person short fallback = %v", foundPeople)
	}

	// PersonScopeCounter: unscoped, library-scoped, episode-scoped, personTypes-scoped.
	unscoped := ix.NewPersonScopeCounter(nil, "", nil)
	if in, cnt := unscoped.Stats("p1"); !in || cnt != 2 {
		t.Fatalf("unscoped p1 = (%v, %d)", in, cnt)
	}
	if in, cnt := unscoped.Stats("p3"); !in || cnt != 0 {
		t.Fatalf("unscoped orphan p3 = (%v, %d)", in, cnt)
	}
	if in, cnt := (*PersonScopeCounter)(nil).Stats("p1"); in || cnt != 0 {
		t.Fatalf("nil counter = (%v, %d)", in, cnt)
	}
	lib1Movies := ix.NewPersonScopeCounter([]string{"lib1"}, model.TypeMovie, nil)
	if in, cnt := lib1Movies.Stats("p1"); !in || cnt != 1 {
		t.Fatalf("lib1Movies p1 = (%v, %d)", in, cnt)
	}
	if in, cnt := lib1Movies.Stats("p3"); in || cnt != 0 {
		t.Fatalf("lib1Movies p3 = (%v, %d)", in, cnt)
	}
	episodesOnly := ix.NewPersonScopeCounter(nil, model.TypeEpisode, nil)
	if in, cnt := episodesOnly.Stats("p1"); !in || cnt != 0 {
		t.Fatalf("episodesOnly p1 = (%v, %d)", in, cnt)
	}
	directors := ix.NewPersonScopeCounter([]string{"lib1"}, "", []string{"Director"})
	if in, cnt := directors.Stats("p2"); !in || cnt != 1 {
		t.Fatalf("directors p2 = (%v, %d)", in, cnt)
	}
	if in, cnt := directors.Stats("p1"); in || cnt != 0 {
		t.Fatalf("directors p1 = (%v, %d)", in, cnt)
	}
	if in, cnt := directors.Stats("p3"); in || cnt != 0 {
		t.Fatalf("directors p3 = (%v, %d)", in, cnt)
	}

	// Incremental update & delete keep search n-grams and people n-grams consistent.
	updated := items[0]
	updated.Overview = "全新星河宇宙"
	next := ix.WithUpsertedItem(updated)
	found = found[:0]
	next.ForEachSearchCandidate(Query{}, "星河", func(item *model.Item) bool {
		found = append(found, item.ID)
		return true
	})
	if len(found) != 1 || found[0] != "m1" {
		t.Fatalf("after upsert search(星河) = %v", found)
	}
	// Old snapshot must not see new n-gram.
	found = found[:0]
	ix.ForEachSearchCandidate(Query{}, "星河", func(item *model.Item) bool {
		found = append(found, item.ID)
		return true
	})
	if len(found) != 0 {
		t.Fatalf("old snapshot leaked 星河: %v", found)
	}

	// 1-char CJK uses unigram posting index and matches cleanly.
	found = found[:0]
	next.ForEachSearchCandidate(Query{}, "星", func(item *model.Item) bool {
		found = append(found, item.ID)
		return true
	})
	if len(found) != 1 || found[0] != "m1" {
		t.Fatalf("after upsert 1-char search(星) = %v", found)
	}
	// ContentSummary stays accurate after incremental upsert & delete.
	if sum := next.ContentSummaryForLibrary("lib1"); sum.PlayableItems != 2 || sum.Titles != 2 {
		t.Fatalf("lib1 ContentSummary after upsert = %+v", sum)
	}

	afterDel := next.WithDeletedItem("m1")
	if sum := afterDel.ContentSummaryForLibrary("lib1"); sum.PlayableItems != 1 || sum.Titles != 1 {
		t.Fatalf("lib1 ContentSummary after delete = %+v", sum)
	}
	found = found[:0]
	afterDel.ForEachSearchCandidate(Query{}, "星河", func(item *model.Item) bool {
		found = append(found, item.ID)
		return true
	})
	if len(found) != 0 {
		t.Fatalf("deleted item still matched 星河: %v", found)
	}
	// Short query with existing filter bitset (exercises result != nil fallback branch).
	page, err := afterDel.Items(Query{LibraryIDs: []string{"lib2"}, Query: "al"})
	if err != nil || len(page.Items) != 1 || page.Items[0].ID != "m2" {
		t.Fatalf("short query with filter = %+v err=%v", page, err)
	}
	// People query with n-gram & incremental person update.
	updatedPerson := people[0]
	updatedPerson.Overview = "新晋影后"
	withPerson := afterDel.WithUpsertedPerson(updatedPerson)
	foundPeople = foundPeople[:0]
	withPerson.ForEachPersonSearchCandidate("影后", func(p *model.Person) bool {
		foundPeople = append(foundPeople, p.ID)
		return true
	})
	if len(foundPeople) != 1 || foundPeople[0] != "p1" {
		t.Fatalf("after WithUpsertedPerson(影后) = %v", foundPeople)
	}
	pp, err := withPerson.People(PeopleQuery{Query: "zhang"})
	if err != nil || len(pp.Items) != 1 || pp.Items[0].ID != "p1" {
		t.Fatalf("People(zhang) = %+v err=%v", pp, err)
	}
}
