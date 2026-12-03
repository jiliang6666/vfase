package catalog

import (
	"context"
	"testing"

	"vfast/internal/model"
)

func TestReaderFallsBackToWritableHandle(t *testing.T) {
	store := newStore(t)
	fallback := &Store{db: store.db}
	if fallback.reader() != store.db {
		t.Fatal("reader should fall back to the writable handle")
	}
}

func TestMalformedRelationValuesFailSnapshot(t *testing.T) {
	cases := []struct {
		name   string
		mutate string
	}{
		{"item updated_at", `UPDATE items SET updated_at='bad'`},
		{"person updated_at", `UPDATE people SET updated_at='bad'`},
		{"people sort_order", `UPDATE item_people SET sort_order='bad'`},
		{"image width", `UPDATE images SET width='bad'`},
		{"source size", `UPDATE media_sources SET size='bad'`},
		{"stream width", `UPDATE media_streams SET width='bad'`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newStore(t)
			ctx := context.Background()
			if err := store.UpsertItems(ctx, []model.Item{fullItem("malformed")}); err != nil {
				t.Fatal(err)
			}
			if _, err := store.DB().Exec(tc.mutate); err != nil {
				t.Fatal(err)
			}
			if _, err := store.LoadSnapshot(ctx); err == nil {
				t.Fatalf("snapshot should fail after %s", tc.name)
			}
		})
	}
}
