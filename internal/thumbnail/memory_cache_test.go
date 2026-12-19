package thumbnail

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestThumbnailMemoryByteLRUAndSharding(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, "cache")
	source := filepath.Join(root, "source.png")
	thumbWriteImage(t, source, "png", 200, 120)

	cache := New(cacheDir, 16)
	req1 := Request{
		ItemID: "item-ram-1", Type: "primary", SourcePath: source,
		SourceETag: "etag-1", SourceWidth: 200, SourceHeight: 120,
		MaxWidth: 80, MaxHeight: 80,
	}
	res1, err := cache.Get(req1)
	if err != nil {
		t.Fatal(err)
	}
	if len(res1.Data) == 0 {
		t.Fatal("expected cold build to populate in-memory bytes")
	}
	// Verify sharded path layout: <cacheDir>/<2-hex>/<40-hex>-<40-hex>.jpg
	parentDir := filepath.Dir(res1.Path)
	if filepath.Dir(parentDir) != cacheDir || !shardDirName.MatchString(filepath.Base(parentDir)) {
		t.Fatalf("cache path not sharded: %s", res1.Path)
	}
	if cache.MemoryBytes() != int64(len(res1.Data)) {
		t.Fatalf("MemoryBytes = %d, want %d", cache.MemoryBytes(), len(res1.Data))
	}

	// Warm hit returns bytes directly from RAM.
	res1Warm, err := cache.Get(req1)
	if err != nil || len(res1Warm.Data) != len(res1.Data) {
		t.Fatalf("warm RAM hit = %d bytes err=%v", len(res1Warm.Data), err)
	}

	// Reopening cache on existing sharded disk files hydrates RAM on first hit.
	reopened := New(cacheDir, 16)
	resHydrated, err := reopened.Get(req1)
	if err != nil || len(resHydrated.Data) != len(res1.Data) {
		t.Fatalf("reopened disk hit should hydrate RAM: len=%d err=%v", len(resHydrated.Data), err)
	}
	if usage, err := reopened.DiskCacheUsage(t.Context(), false); err != nil || usage != int64(len(res1.Data)) {
		t.Fatalf("sharded DiskCacheUsage = %d err=%v", usage, err)
	}

	// Tightening RAM budget evicts RAM bytes while keeping disk cache intact.
	reopened.SetMaxMemoryBytes(int64(len(res1.Data)))
	req2 := req1
	req2.ItemID = "item-ram-2"
	req2.SourceETag = "etag-2"
	res2, err := reopened.Get(req2)
	if err != nil || len(res2.Data) == 0 {
		t.Fatalf("second item = %d err=%v", len(res2.Data), err)
	}
	if reopened.MemoryBytes() > int64(len(res1.Data)) {
		t.Fatalf("MemoryBytes exceeded budget: %d > %d", reopened.MemoryBytes(), len(res1.Data))
	}
	// Accessing req1 again re-reads from disk and re-hydrates RAM.
	res1Reload, err := reopened.Get(req1)
	if err != nil || len(res1Reload.Data) != len(res1.Data) {
		t.Fatalf("disk fallback after RAM eviction failed: len=%d err=%v", len(res1Reload.Data), err)
	}

	// Disabling RAM cache keeps disk hits working cleanly.
	reopened.SetMaxMemoryBytes(0)
	if reopened.MemoryBytes() != 0 {
		t.Fatalf("MemoryBytes after SetMaxMemoryBytes(0) = %d", reopened.MemoryBytes())
	}
	resNoRAM, err := reopened.Get(req1)
	if err != nil || len(resNoRAM.Data) != 0 {
		t.Fatalf("expected disk-only result when RAM disabled, got len=%d err=%v", len(resNoRAM.Data), err)
	}

	// EvictItem removes sharded disk file and RAM bytes.
	cache.EvictItem("item-ram-1")
	if cache.MemoryBytes() != 0 {
		t.Fatalf("MemoryBytes after EvictItem = %d", cache.MemoryBytes())
	}
	if _, err := os.Stat(res1.Path); !os.IsNotExist(err) {
		t.Fatalf("sharded file should be evicted: %v", err)
	}

	// Backward compatibility: legacy unsharded cache file still hits on Get.
	legacyReq := req2
	legacyReq.ItemID = "legacy-item"
	legacyReq.SourceETag = "legacy-etag"
	legacyName := itemCachePrefix(legacyReq.ItemID) + "-" + cacheKey(legacyReq) + ".jpg"
	legacyPath := filepath.Join(cacheDir, legacyName)
	if err := os.WriteFile(legacyPath, res2.Data, 0o644); err != nil {
		t.Fatal(err)
	}
	legacyHit, err := cache.Get(legacyReq)
	if err != nil || legacyHit.Path != legacyPath || len(legacyHit.Data) != len(res2.Data) {
		t.Fatalf("legacy flat cache hit = %+v err=%v", legacyHit, err)
	}

	// Re-remembering an existing entry with updated payload updates memBytes accurately.
	cache.rememberForItem("legacy-item", cacheKey(legacyReq), Result{
		Path: legacyPath, MTimeNS: legacyHit.MTimeNS, Data: append([]byte(nil), res2.Data...),
	})
	if cache.MemoryBytes() != int64(len(res2.Data)) {
		t.Fatalf("MemoryBytes after update = %d, want %d", cache.MemoryBytes(), len(res2.Data))
	}

	// Clean sharded disk cache removes sharded files and resets MemoryBytes.
	if !reopened.isOwnedCacheFile(res1.Path) || reopened.isOwnedCacheFile(filepath.Join(cacheDir, "zz", "bad.jpg")) {
		t.Fatalf("isOwnedCacheFile sharded check failed for %s", res1.Path)
	}
	if _, ok := existingResult(filepath.Join(cacheDir, "does-not-exist.jpg")); ok {
		t.Fatal("existingResult should miss on absent file")
	}
	canceledCtx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := reopened.DiskCacheUsage(canceledCtx, false); err == nil {
		t.Fatal("expected canceled DiskCacheUsage error")
	}
	if cleaned, err := reopened.DiskCacheUsage(t.Context(), true); err != nil || cleaned != 0 {
		t.Fatalf("clean sharded DiskCacheUsage = %d err=%v", cleaned, err)
	}
	if reopened.MemoryBytes() != 0 {
		t.Fatalf("MemoryBytes after clean = %d", reopened.MemoryBytes())
	}
	stats := cache.Stats()
	if stats.Misses == 0 || stats.MemoryHits == 0 || stats.DiskHits == 0 || stats.Hits != stats.MemoryHits+stats.DiskHits {
		t.Fatalf("unexpected cache stats: %+v", stats)
	}

	// Nil receiver safety.
	var nilCache *Cache
	nilCache.SetMaxMemoryBytes(1024)
	if nilCache.MemoryBytes() != 0 || nilCache.Stats() != (CacheStats{}) {
		t.Fatal("nil cache MemoryBytes and Stats should be zero")
	}
}
