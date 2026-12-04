package catalog

import (
	"context"
	"strings"
	"testing"

	"vfast/internal/model"
)

func TestUpdateSidecarStatesPreservesRevisionsAndRollsBack(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	if err := store.UpsertItems(ctx, []model.Item{fullItem("sidecar-a"), fullItem("sidecar-b")}); err != nil {
		t.Fatal(err)
	}
	before, err := store.LoadSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	revisions := make(map[string]int64, len(before.Items))
	for _, item := range before.Items {
		revisions[item.ID] = item.ChangeRevision
	}

	if err := store.UpdateSidecarStates(ctx, nil); err != nil {
		t.Fatalf("nil sidecar states: %v", err)
	}
	if err := store.UpdateSidecarStates(ctx, map[string]string{}); err != nil {
		t.Fatalf("empty sidecar states: %v", err)
	}
	states := map[string]string{
		"sidecar-a": `{"nfo":{"size":1,"mtime_ns":2,"sha256":"a"}}`,
		"sidecar-b": `{"json":{"size":3,"mtime_ns":4,"sha256":"b"}}`,
	}
	if err := store.UpdateSidecarStates(ctx, states); err != nil {
		t.Fatal(err)
	}
	library, err := store.LibraryState(ctx, "lib")
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range states {
		if got := library[id].SidecarState; got != want {
			t.Fatalf("%s sidecar state = %q, want %q", id, got, want)
		}
	}
	after, err := store.LoadSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range after.Items {
		if item.ChangeRevision != revisions[item.ID] {
			t.Fatalf("%s revision changed from %d to %d", item.ID, revisions[item.ID], item.ChangeRevision)
		}
	}

	if _, err := store.DB().Exec(`
CREATE TRIGGER reject_sidecar_state
BEFORE UPDATE OF sidecar_state ON items
WHEN NEW.id = 'sidecar-b'
BEGIN
  SELECT RAISE(ABORT, 'sidecar update rejected');
END`); err != nil {
		t.Fatal(err)
	}
	err = store.UpdateSidecarStates(ctx, map[string]string{
		"sidecar-a": `{"nfo":{"size":9,"mtime_ns":9,"sha256":"failed"}}`,
		"sidecar-b": `{"json":{"size":9,"mtime_ns":9,"sha256":"failed"}}`,
	})
	if err == nil || !strings.Contains(err.Error(), "sidecar-b") {
		t.Fatalf("trigger failure = %v", err)
	}
	library, err = store.LibraryState(ctx, "lib")
	if err != nil {
		t.Fatal(err)
	}
	for id, want := range states {
		if got := library[id].SidecarState; got != want {
			t.Fatalf("rolled back %s sidecar state = %q, want %q", id, got, want)
		}
	}

	broken := newStore(t)
	if _, err := broken.DB().Exec(`DROP TABLE items`); err != nil {
		t.Fatal(err)
	}
	if err := broken.UpdateSidecarStates(context.Background(), map[string]string{"missing": "state"}); err == nil {
		t.Fatal("sidecar update without items table should fail")
	}
}

func TestChangesDerivesWatermarkWhenStateRowIsMissing(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	if err := store.UpsertItems(ctx, []model.Item{fullItem("fallback-a"), fullItem("fallback-b")}); err != nil {
		t.Fatal(err)
	}
	var maxRevision int64
	if err := store.DB().QueryRow(`SELECT MAX(change_revision) FROM items`).Scan(&maxRevision); err != nil {
		t.Fatal(err)
	}
	if maxRevision <= 0 {
		t.Fatalf("max revision = %d", maxRevision)
	}
	if _, err := store.DB().Exec(`DELETE FROM change_state`); err != nil {
		t.Fatal(err)
	}

	page, err := store.Changes(ctx, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 2 || page.NextRevision != maxRevision {
		t.Fatalf("legacy changes without state row = %+v", page)
	}
	after := maxRevision - 1
	page, err = store.Changes(ctx, &after, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].ID != "fallback-b" || page.NextRevision != maxRevision {
		t.Fatalf("cursor changes without state row = %+v", page)
	}

	if _, err := store.DB().Exec(`ALTER TABLE items RENAME TO items_without_state`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Changes(ctx, nil, 0); err == nil || !strings.Contains(err.Error(), "derive change state") {
		t.Fatalf("missing state and items source error = %v", err)
	}
}

func TestNextChangeRevisionsInitializesMissingState(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	if first, err := store.NextChangeRevisions(ctx, 0); err != nil || first != 0 {
		t.Fatalf("zero reservation = %d, %v", first, err)
	}
	if _, err := store.DB().Exec(`DELETE FROM change_state`); err != nil {
		t.Fatal(err)
	}
	first, err := store.NextChangeRevisions(ctx, 3)
	if err != nil || first != 1 {
		t.Fatalf("initial reservation = %d, %v", first, err)
	}
	var value int64
	if err := store.DB().QueryRow(`SELECT value FROM change_state WHERE id = 1`).Scan(&value); err != nil {
		t.Fatal(err)
	}
	if value != 3 {
		t.Fatalf("initialized state = %d, want 3", value)
	}
	next, err := store.NextChangeRevisions(ctx, 2)
	if err != nil || next != 4 {
		t.Fatalf("next reservation = %d, %v", next, err)
	}
	if err := store.DB().QueryRow(`SELECT value FROM change_state WHERE id = 1`).Scan(&value); err != nil {
		t.Fatal(err)
	}
	if value != 5 {
		t.Fatalf("reserved state = %d, want 5", value)
	}

	if _, err := store.DB().Exec(`DROP TABLE change_state`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.NextChangeRevisions(ctx, 1); err == nil {
		t.Fatal("reservation without change_state should fail")
	}
}

func TestDeleteLibraryRollsBackWhenDerivedDeleteFails(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	if err := store.UpsertItems(ctx, []model.Item{fullItem("rollback-item")}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`DROP TABLE scan_runs`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DeleteLibrary(ctx, "lib"); err == nil {
		t.Fatal("library delete with missing scan_runs table should fail")
	}
	state, err := store.LibraryState(ctx, "lib")
	if err != nil {
		t.Fatal(err)
	}
	if len(state) != 1 {
		t.Fatalf("item state after rollback = %+v", state)
	}
	if _, ok := state["rollback-item"]; !ok {
		t.Fatalf("rollback lost item: %+v", state)
	}
}

func TestDeleteLibraryReportsItemQueryFailure(t *testing.T) {
	store := newStore(t)
	if _, err := store.DB().Exec(`DROP TABLE items`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DeleteLibrary(context.Background(), "lib"); err == nil ||
		!strings.Contains(err.Error(), "query library items") {
		t.Fatalf("library delete without items table = %v", err)
	}
}
