package api

import (
	"os"
	"path/filepath"
	"testing"

	"vfast/internal/thumbnail"
)

func seedItemCaches(t *testing.T, env *testEnv, itemID string) string {
	t.Helper()
	source := filepath.Join(env.root, "API-001", "poster.png")
	result, err := env.srv.thumbnails.Get(thumbnail.Request{
		ItemID: itemID, Type: "Primary", SourcePath: source, SourceETag: "seed",
		SourceWidth: 4, SourceHeight: 5, MaxWidth: 2,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(result.Path); err != nil {
		t.Fatalf("seed thumbnail missing: %v", err)
	}
	return result.Path
}

func TestScanRemovedItemEvictsCaches(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	snapshot, err := env.store.LoadSnapshot(t.Context())
	if err != nil || len(snapshot.Items) != 1 {
		t.Fatalf("seed snapshot = %d, %v", len(snapshot.Items), err)
	}
	itemID := snapshot.Items[0].ID
	thumbPath := seedItemCaches(t, env, itemID)

	if err := os.Remove(filepath.Join(env.root, "API-001", "API-001.mkv")); err != nil {
		t.Fatal(err)
	}
	env.scan(t)
	if _, err := os.Stat(thumbPath); !os.IsNotExist(err) {
		t.Fatalf("cache remains after scan removal: %s: %v", thumbPath, err)
	}
}
