package index

import (
	"errors"
	"testing"

	"vfast/internal/model"
)

func TestStudioHelpers(t *testing.T) {
	set := studioSet(model.Item{Studios: []string{" Studio A ", "", "STUDIO A"}})
	if len(set) != 1 {
		t.Fatalf("studio set = %v", set)
	}
	if !sharesAny(set, map[string]struct{}{"studio a": {}}) {
		t.Fatal("expected intersection")
	}
	if sharesAny(set, map[string]struct{}{"other": {}}) {
		t.Fatal("unexpected intersection")
	}
	if len(studioSet(model.Item{})) != 0 {
		t.Fatal("empty studios should produce empty set")
	}
}

func TestAllItemsAndPeopleReturnCopies(t *testing.T) {
	var empty *Index
	if empty.AllItems() != nil || empty.AllPeople() != nil {
		t.Fatal("nil index should return nil copies")
	}
	ix := Build([]model.Item{{ID: "item", Name: "Item"}}, []model.Person{{ID: "person", Name: "Person"}})
	items, people := ix.AllItems(), ix.AllPeople()
	if len(items) != 1 || len(people) != 1 || items[0].ID != "item" || people[0].ID != "person" {
		t.Fatalf("copies = %+v %+v", items, people)
	}
	items[0].Name = "changed"
	people[0].Name = "changed"
	if ix.AllItems()[0].Name != "Item" || ix.AllPeople()[0].Name != "Person" {
		t.Fatal("copies mutated the index")
	}
}

func TestBitsetBounds(t *testing.T) {
	if bitsetWords(-1) != 0 || bitsetWords(0) != 0 || bitsetWords(65) != 2 {
		t.Fatal("bitset word sizing is incorrect")
	}
	set := makeBitset(65)
	set.set(-1)
	set.set(64)
	set.set(200)
	if !set.contains(64) || set.contains(63) || set.contains(-1) || set.contains(200) {
		t.Fatalf("bitset bounds = %v", set)
	}
}

func TestIsActor(t *testing.T) {
	if !isActor(model.ItemPerson{Type: model.RoleActor}) {
		t.Fatal("Actor type should match")
	}
	if !isActor(model.ItemPerson{Role: model.RoleActor}) {
		t.Fatal("Actor role should match")
	}
	if isActor(model.ItemPerson{Type: model.RoleDirector, Role: model.RoleActor}) {
		t.Fatal("explicit non-actor type should win")
	}
}

func TestPeopleLibraryFilterAndCursor(t *testing.T) {
	items := []model.Item{
		{ID: "a", LibraryID: "lib-a", Name: "A", Type: model.TypeMovie, People: []model.ItemPerson{{PersonID: "p1", Name: "Alice", Type: model.RoleActor}}},
		{ID: "b", LibraryID: "lib-b", Name: "B", Type: model.TypeMovie, People: []model.ItemPerson{{PersonID: "p2", Name: "Bob", Type: model.RoleActor}}},
	}
	people := []model.Person{{ID: "p1", Name: "Alice"}, {ID: "p2", Name: "Bob"}}
	ix := Build(items, people)

	page, err := ix.People(PeopleQuery{LibraryIDs: []string{"lib-a"}, Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].ID != "p1" {
		t.Fatalf("library filtered people = %+v", page.Items)
	}

	first, err := ix.People(PeopleQuery{Limit: 1})
	if err != nil || first.NextCursor == "" {
		t.Fatalf("first people page = %+v %v", first, err)
	}
	second, err := ix.People(PeopleQuery{Limit: 1, Cursor: first.NextCursor})
	if err != nil || len(second.Items) != 1 || second.Items[0].ID == first.Items[0].ID {
		t.Fatalf("second people page = %+v %v", second, err)
	}

	bad, _ := encodeCursor(cursorPayload{Sort: SortName, Key: "alice", ID: "p1"})
	if _, err := ix.People(PeopleQuery{Cursor: bad}); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("wrong sort cursor = %v", err)
	}
}

func TestRelatedEdgeCases(t *testing.T) {
	items := []model.Item{
		{ID: "solo", Name: "Solo", Type: model.TypeMovie, People: []model.ItemPerson{{PersonID: "only", Name: "Only", Type: model.RoleActor}}},
		{ID: "other", Name: "Other", Type: model.TypeMovie, People: []model.ItemPerson{{PersonID: "x", Name: "X", Type: model.RoleActor}}},
	}
	ix := Build(items, []model.Person{{ID: "only", Name: "Only"}, {ID: "x", Name: "X"}})
	related := ix.Related("solo", 10)
	if related.Item.ID != "solo" || len(related.SimilarItems) != 0 {
		t.Fatalf("single-credit actor should not invent similarity: %+v", related)
	}
	if got := ix.Related("missing", 10); got.Item.ID != "" {
		t.Fatalf("missing related = %+v", got)
	}

	if got := ix.SimilarPeople("missing", 10); got != nil {
		t.Fatalf("missing similar people = %+v", got)
	}
	if got := ix.PersonItems("missing", 10); len(got) != 0 {
		t.Fatalf("missing person items = %+v", got)
	}
}

func TestAggregatesAndLimits(t *testing.T) {
	items := []model.Item{
		{ID: "a", Name: "A", Type: model.TypeMovie, ProductionYear: 2020, Genres: []string{"Drama"}, UpdatedAt: 1},
		{ID: "b", Name: "B", Type: model.TypeMovie, ProductionYear: 2021, Genres: []string{"Drama", "Comedy"}, UpdatedAt: 2},
	}
	ix := Build(items, nil)
	if got := ix.Values("unknown"); got != nil {
		t.Fatalf("unknown values = %+v", got)
	}
	if got := ix.Changes(10); len(got) != 0 {
		t.Fatalf("future changes = %+v", got)
	}
	if got := ix.Values("genre"); len(got) != 2 || got[0].Value != "Drama" || got[0].Count != 2 {
		t.Fatalf("genre values = %+v", got)
	}
	if got := ix.Incomplete(0); len(got) != 2 {
		t.Fatalf("incomplete limit 0 = %+v", got)
	}
	if got := ix.Incomplete(1); len(got) != 1 {
		t.Fatalf("incomplete limit 1 = %+v", got)
	}
	if got := ix.PersonItems("p", 0); len(got) != 0 {
		t.Fatalf("unknown person items = %+v", got)
	}
}
