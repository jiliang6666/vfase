package api

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"vfast/internal/thumbnail"
)

func seedItemCaches(t *testing.T, env *testEnv, itemID string) (string, []string) {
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

	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(itemID)))
	cacheDir := filepath.Join(env.srv.cfg.DataDir, "cache", "trickplay")
	rawDir := filepath.Join(env.srv.cfg.DataDir, "cache", ".trickplay-raw-trickplay")
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(rawDir, 0o755); err != nil {
		t.Fatal(err)
	}
	paths := []string{
		filepath.Join(cacheDir, hash+".zip"),
		filepath.Join(rawDir, hash+"-sprite.jpg"),
		filepath.Join(rawDir, hash+"-sprite.vtt"),
	}
	for _, path := range paths {
		if err := os.WriteFile(path, []byte("cached"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return result.Path, paths
}

func TestScanRemovedItemEvictsCaches(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	snapshot, err := env.store.LoadSnapshot(t.Context())
	if err != nil || len(snapshot.Items) != 1 {
		t.Fatalf("seed snapshot = %d, %v", len(snapshot.Items), err)
	}
	itemID := snapshot.Items[0].ID
	thumbPath, trickplayPaths := seedItemCaches(t, env, itemID)

	if err := os.Remove(filepath.Join(env.root, "API-001", "API-001.mkv")); err != nil {
		t.Fatal(err)
	}
	env.scan(t)
	for _, path := range append([]string{thumbPath}, trickplayPaths...) {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("cache remains after scan removal: %s: %v", path, err)
		}
	}
}
