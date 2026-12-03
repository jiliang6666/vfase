package index

import (
	"testing"

	"vfast/internal/feature"
	"vfast/internal/model"
)

func TestWithMutationsAppliesBatchSemantics(t *testing.T) {
	base := BuildWithFeatures(
		[]model.Item{
			{ID: "a", Name: "Alpha", Path: "/media/AAA-1/a.mkv", UpdatedAt: 10,
				People: []model.ItemPerson{{PersonID: "p1", Name: "One", Type: model.RoleActor}}},
			{ID: "b", Name: "Beta", Path: "/media/BBB-2/b.mkv", UpdatedAt: 20,
				People: []model.ItemPerson{{PersonID: "p2", Name: "Two", Type: model.RoleActor}}},
		},
		[]model.Person{
			{ID: "p1", Name: "One"},
			{ID: "p2", Name: "Two"},
		},
		[]feature.Feature{
			{ItemID: "a", Version: feature.Version, Status: "ok", Visual: []float32{1}},
			{ItemID: "b", Version: feature.Version, Status: "ok", Visual: []float32{1}},
		},
	)
	before := base.Version()
	updatedA := model.Item{
		ID: "a", Name: "Alpha Updated", Path: "/media/AAA-1/a.mkv", UpdatedAt: 30,
		People: []model.ItemPerson{{PersonID: "p1", Name: "One Updated", Type: model.RoleActor}},
	}
	addedC := model.Item{
		ID: "c", Name: "Gamma", Path: "/media/CCC-3/c.mkv", UpdatedAt: 40,
		People: []model.ItemPerson{{PersonID: "p3", Name: "Three", Type: model.RoleActor}},
	}
	next := base.WithMutations([]Mutation{
		{Upsert: &updatedA},
		{Upsert: &addedC},
		{DeleteID: "b"},
		{Person: &model.Person{ID: "p2", Name: "Two Renamed"}},
		{Features: []feature.Feature{
			{ItemID: "a", Version: feature.Version, Status: "ok", Visual: []float32{1}},
			{ItemID: "b", Version: feature.Version, Status: "ok", Visual: []float32{1}},
			{ItemID: "c", Version: feature.Version, Status: "ok", Visual: []float32{1}},
		}, FeaturesSet: true},
	})

	if next.Version() <= before {
		t.Fatalf("version did not advance: before=%d after=%d", before, next.Version())
	}
	if item, ok := next.Item("a"); !ok || item.Name != "Alpha Updated" {
		t.Fatalf("updated item = %+v ok=%v", item, ok)
	}
	if _, ok := next.Item("b"); ok {
		t.Fatal("deleted item b still present")
	}
	if item, ok := next.Item("c"); !ok || item.Name != "Gamma" {
		t.Fatalf("inserted item = %+v ok=%v", item, ok)
	}
	if people := next.PersonItems("p1", 10); len(people) != 1 || people[0].ID != "a" {
		t.Fatalf("person p1 items = %+v", people)
	}
	if p1, ok := next.Person("p1"); !ok || p1.Name != "One Updated" {
		t.Fatalf("person p1 = %+v ok=%v", p1, ok)
	}
	if p2, ok := next.Person("p2"); !ok || p2.Name != "Two Renamed" {
		t.Fatalf("person p2 = %+v ok=%v", p2, ok)
	}
	if p3, ok := next.Person("p3"); !ok || p3.Name != "Three" {
		t.Fatalf("person p3 = %+v ok=%v", p3, ok)
	}
	for _, id := range []string{"a", "c"} {
		if _, ok := next.Feature(id); !ok {
			t.Fatalf("feature %s missing", id)
		}
	}
	if _, ok := next.Feature("b"); ok {
		t.Fatal("deleted item's feature still present")
	}
	if got := next.LookupCode("c"); len(got) != 1 || got[0].ID != "c" {
		t.Fatalf("lookup for inserted item = %+v", got)
	}
	if got := next.LookupCode("b"); len(got) != 0 {
		t.Fatalf("lookup for deleted item = %+v", got)
	}
}

func TestWithMutationsEmptyAndNilReceiver(t *testing.T) {
	var nilIndex *Index
	if nilIndex.WithMutations(nil) != nil {
		t.Fatal("nil index with empty mutations should stay nil")
	}
	built := nilIndex.WithMutations([]Mutation{{
		Upsert: &model.Item{ID: "x", Name: "X"},
		Person: &model.Person{ID: "p", Name: "P"},
	}})
	if built == nil || built.Stats().Items != 1 || built.Stats().People != 1 {
		t.Fatalf("nil.WithMutations = %+v", built)
	}
	base := Build([]model.Item{{ID: "a"}}, nil)
	if got := base.WithMutations(nil); got != base {
		t.Fatal("empty mutations should return the same snapshot")
	}
}

func TestWithUpdatedFeaturesReplacesFeatureSet(t *testing.T) {
	base := BuildWithFeatures(
		[]model.Item{{ID: "a"}, {ID: "b"}},
		nil,
		[]feature.Feature{
			{ItemID: "a", Version: feature.Version, Status: "ok", Visual: []float32{1}},
			{ItemID: "b", Version: feature.Version, Status: "ok", Visual: []float32{1}},
		},
	)
	next := base.WithUpdatedFeatures([]feature.Feature{{
		ItemID: "a", Version: feature.Version, Status: "ok", Visual: []float32{0, 1},
	}})
	if _, ok := next.Feature("a"); !ok {
		t.Fatal("updated feature missing")
	}
	if _, ok := next.Feature("b"); ok {
		t.Fatal("stale feature still present after replacement")
	}
}
