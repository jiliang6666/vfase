package thumbnail

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestFitDimensions(t *testing.T) {
	tests := []struct {
		name                  string
		width, height         int
		maxWidth, maxHeight   int
		wantWidth, wantHeight int
		wantResize            bool
	}{
		{"unlimited", 100, 200, 0, 0, 100, 200, false},
		{"already fits", 100, 200, 100, 200, 100, 200, false},
		{"width only", 100, 200, 50, 0, 50, 100, true},
		{"height only", 100, 200, 0, 50, 25, 50, true},
		{"width limits square", 100, 200, 50, 50, 25, 50, true},
		{"height limits square", 200, 100, 50, 50, 50, 25, true},
		{"rounds up to one pixel", 100, 1, 50, 50, 50, 1, true},
		{"unknown source", 0, 0, 10, 10, 0, 0, false},
		{"width tighter", 100, 200, 50, 300, 50, 100, true},
		{"height tighter", 100, 200, 500, 50, 25, 50, true},
		{"large width limit fits", 100, 200, 200, 0, 100, 200, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			gotWidth, gotHeight, gotResize := fitDimensions(
				test.width, test.height, test.maxWidth, test.maxHeight)
			if gotWidth != test.wantWidth || gotHeight != test.wantHeight || gotResize != test.wantResize {
				t.Fatalf("fitDimensions() = %d,%d,%t; want %d,%d,%t",
					gotWidth, gotHeight, gotResize, test.wantWidth, test.wantHeight, test.wantResize)
			}
		})
	}
}

func TestScaleDimensionEdges(t *testing.T) {
	tests := []struct {
		value, target, source int
		want                  int
	}{
		{0, 10, 20, 0},
		{10, 0, 20, 10},
		{10, 10, 0, 10},
		{1, 1, 100, 1},
		{100, 50, 100, 50},
	}
	for _, test := range tests {
		if got := scaleDimension(test.value, test.target, test.source); got != test.want {
			t.Fatalf("scaleDimension(%d,%d,%d) = %d; want %d",
				test.value, test.target, test.source, got, test.want)
		}
	}
}

func TestDimensionETag(t *testing.T) {
	source := "source-etag"
	if got := DimensionETag(source, 0, 0); got != source {
		t.Fatalf("unlimited ETag = %q; want source", got)
	}
	widthOnly := DimensionETag(source, 320, 0)
	heightOnly := DimensionETag(source, 0, 320)
	both := DimensionETag(source, 320, 240)
	if widthOnly == source || heightOnly == source || both == source {
		t.Fatal("sized ETags must differ from source ETag")
	}
	if widthOnly == heightOnly || widthOnly == both || heightOnly == both {
		t.Fatal("distinct size limits must produce distinct ETags")
	}
	if got := DimensionETag("other", 320, 0); got == widthOnly {
		t.Fatal("different source ETags must produce different sized ETags")
	}
}

func TestCacheKeyIncludesSourceIdentity(t *testing.T) {
	base := Request{
		ItemID: "item", Type: "primary", Index: 1, MaxWidth: 100, MaxHeight: 80,
		SourcePath: "/images/poster.png", SourceETag: "etag", SourceMTimeNS: 10,
		SourceSizeBytes: 20, SourceWidth: 400, SourceHeight: 300,
	}
	key := cacheKey(base)
	variants := []Request{base, base, base, base, base, base, base}
	variants[0].ItemID = "other"
	variants[1].Type = "backdrop"
	variants[2].Index = 2
	variants[3].MaxWidth = 101
	variants[4].SourceETag = "other-etag"
	variants[5].SourceMTimeNS = 11
	variants[6].SourceSizeBytes = 21
	for index, variant := range variants {
		if got := cacheKey(variant); got == key {
			t.Fatalf("variant %d did not change the cache key", index)
		}
	}
	if got := cacheKey(base); got != key {
		t.Fatal("cache key is not stable")
	}
}

func TestCacheRememberUpdatesExistingKey(t *testing.T) {
	cache := New(t.TempDir(), 2)
	cache.remember("key", Result{Path: "/first", MTimeNS: 1})
	cache.remember("key", Result{Path: "/second", MTimeNS: 2})
	if cache.order.Len() != 1 {
		t.Fatalf("LRU size = %d; want 1", cache.order.Len())
	}
	entry := cache.entries["key"].Value.(*cacheEntry)
	if entry.path != "/second" || entry.mtimeNS != 2 {
		t.Fatalf("updated entry = %+v", entry)
	}

	dir := t.TempDir()
	cache.remember("directory", Result{Path: dir})
	if _, ok := cache.fromMemory("directory"); ok {
		t.Fatal("directory must not be treated as a cached thumbnail")
	}
	if _, ok := cache.fromMemory("missing"); ok {
		t.Fatal("missing key should not hit")
	}
}

func TestCacheAdditionalErrorPaths(t *testing.T) {
	root := t.TempDir()
	cache := New(filepath.Join(root, "cache"), 2)
	if _, err := decodeConfig(filepath.Join(root, "missing.png")); err == nil {
		t.Fatal("missing image config should fail")
	}

	source := filepath.Join(root, "broken.png")
	if err := os.WriteFile(source, []byte("broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := cache.Get(Request{
		ItemID: "item", Type: "primary", SourcePath: source,
		SourceETag: "etag", SourceWidth: 20, SourceHeight: 20,
		MaxWidth: 10, MaxHeight: 10,
	})
	if err == nil || result.Path != source {
		t.Fatalf("decode fallback = %+v, %v", result, err)
	}

	result, err = cache.Get(Request{
		ItemID: "item", Type: "primary", SourcePath: filepath.Join(root, "missing.png"),
		SourceETag: "missing", MaxWidth: 10, MaxHeight: 10,
	})
	if err == nil || result.Path == "" {
		t.Fatalf("missing source fallback = %+v, %v", result, err)
	}
	if err := cache.writeJPEG(filepath.Join(root, "missing.jpg"), filepath.Join(root, "missing.png"), 10, 10); err == nil {
		t.Fatal("missing source should fail")
	}

	valid := filepath.Join(root, "valid.png")
	thumbWriteImage(t, valid, "png", 20, 20)
	cachePathDirectory := filepath.Join(root, "cache-entry")
	if err := os.Mkdir(cachePathDirectory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := cache.writeJPEG(cachePathDirectory, valid, 10, 10); err == nil {
		t.Fatal("rename onto a directory should fail")
	}
}

func TestCacheResizesJPEGPNGAndGIF(t *testing.T) {
	for _, format := range []string{"jpeg", "png", "gif"} {
		t.Run(format, func(t *testing.T) {
			root := t.TempDir()
			source := filepath.Join(root, "source."+format)
			thumbWriteImage(t, source, format, 80, 40)
			cache := New(filepath.Join(root, "cache"), 4)
			result, err := cache.Get(Request{
				ItemID: "item", Type: "primary", SourcePath: source,
				SourceETag: "etag", SourceWidth: 80, SourceHeight: 40,
				MaxWidth: 40, MaxHeight: 40,
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.Path == source {
				t.Fatal("resized image used the source path")
			}
			if result.MTimeNS == 0 {
				t.Fatal("cache file has no mtime")
			}
			decoded, actualFormat := thumbDecode(t, result.Path)
			if actualFormat != "jpeg" {
				t.Fatalf("output format = %q; want jpeg", actualFormat)
			}
			if got := decoded.Bounds().Size(); got.X != 40 || got.Y != 20 {
				t.Fatalf("output size = %v; want 40x20", got)
			}
		})
	}
}

func TestEncodeScaledJPEGFastPath(t *testing.T) {
	root := t.TempDir()
	jpegPath := filepath.Join(root, "source.jpg")
	thumbWriteImage(t, jpegPath, "jpeg", 80, 40)
	encoded, ok := encodeScaledJPEGFast(jpegPath, 40, 20)
	if !ok {
		t.Fatal("JPEG fast path was not selected")
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(encoded))
	if err != nil || format != "jpeg" || config.Width != 40 || config.Height != 20 {
		t.Fatalf("fast path output = %dx%d %q, %v", config.Width, config.Height, format, err)
	}

	pngPath := filepath.Join(root, "source.png")
	thumbWriteImage(t, pngPath, "png", 80, 40)
	if _, ok := encodeScaledJPEGFast(pngPath, 40, 20); ok {
		t.Fatal("PNG source selected the JPEG fast path")
	}

	corruptPath := filepath.Join(root, "corrupt.jpg")
	if err := os.WriteFile(corruptPath, []byte{0xff, 0xd8, 0xff, 0x00}, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, ok := encodeScaledJPEGFast(corruptPath, 40, 20); ok {
		t.Fatal("corrupt JPEG selected the fast path")
	}
}

func TestCacheDecodesDimensionsWhenUnknown(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source.png")
	thumbWriteImage(t, source, "png", 60, 30)
	cache := New(filepath.Join(root, "cache"), 2)
	result, err := cache.Get(Request{
		ItemID: "item", Type: "primary", SourcePath: source,
		SourceETag: "etag", MaxWidth: 20, MaxHeight: 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	decoded, _ := thumbDecode(t, result.Path)
	if got := decoded.Bounds().Size(); got.X != 20 || got.Y != 10 {
		t.Fatalf("output size = %v; want 20x10", got)
	}
}

func TestCacheServesSourceWithoutDecode(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "broken.png")
	if err := os.WriteFile(source, []byte("not an image"), 0o644); err != nil {
		t.Fatal(err)
	}
	cache := New(filepath.Join(root, "cache"), 4)

	base := Request{
		ItemID: "item", Type: "primary", SourcePath: source, SourceETag: "etag",
		SourceWidth: 10, SourceHeight: 10,
	}
	result, err := cache.Get(base)
	if err != nil || result.Path != source {
		t.Fatalf("unlimited request = %+v, %v; want source without error", result, err)
	}
	base.MaxWidth = 100
	base.MaxHeight = 100
	result, err = cache.Get(base)
	if err != nil || result.Path != source {
		t.Fatalf("known fit request = %+v, %v; want source without error", result, err)
	}
	base.SourceWidth = 0
	base.SourceHeight = 0
	base.MaxWidth = 10
	base.MaxHeight = 10
	result, err = cache.Get(base)
	if err == nil || result.Path != source {
		t.Fatalf("corrupt fallback = %+v, %v; want source error result", result, err)
	}
}

func TestCacheHitSurvivesSourceRemoval(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source.png")
	thumbWriteImage(t, source, "png", 100, 50)
	cacheRoot := filepath.Join(root, "cache")
	cache := New(cacheRoot, 4)
	req := Request{
		ItemID: "item", Type: "primary", Index: 2, SourcePath: source,
		SourceETag: "etag", SourceMTimeNS: 1, SourceSizeBytes: 2,
		SourceWidth: 100, SourceHeight: 50, MaxWidth: 20, MaxHeight: 20,
	}
	first, err := cache.Get(req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(first.Path); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}

	memoryHit, err := cache.Get(req)
	if err != nil || memoryHit.Path != first.Path {
		t.Fatalf("memory hit = %+v, %v; want %s", memoryHit, err, first.Path)
	}
	reopened := New(cacheRoot, 4)
	diskHit, err := reopened.Get(req)
	if err != nil || diskHit.Path != first.Path {
		t.Fatalf("disk hit = %+v, %v; want %s", diskHit, err, first.Path)
	}
}

func TestCacheRemovesStaleAndBoundsLRU(t *testing.T) {
	root := t.TempDir()
	cache := New(filepath.Join(root, "cache"), 2)
	paths := []string{}
	for _, width := range []int{10, 20, 30} {
		source := filepath.Join(root, "source.png")
		thumbWriteImage(t, source, "png", 60, 30)
		result, err := cache.Get(Request{
			ItemID: "item", Type: "primary", SourcePath: source,
			SourceETag: string(rune('a' + width)), SourceWidth: 60, SourceHeight: 30,
			MaxWidth: width, MaxHeight: width,
		})
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, result.Path)
	}
	cache.mu.Lock()
	size := cache.order.Len()
	cache.mu.Unlock()
	if size != 2 {
		t.Fatalf("LRU size = %d; want 2", size)
	}

	if err := os.Remove(paths[2]); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "source.png")
	if err := os.Remove(source); err != nil {
		t.Fatal(err)
	}
	_, err := cache.Get(Request{
		ItemID: "item", Type: "primary", SourcePath: source,
		SourceETag: "c", SourceWidth: 60, SourceHeight: 30, MaxWidth: 30, MaxHeight: 30,
	})
	if err == nil {
		t.Fatal("stale cache entry should fall back to the missing source")
	}
}

func TestCacheConcurrentSameKey(t *testing.T) {
	root := t.TempDir()
	source := filepath.Join(root, "source.png")
	thumbWriteImage(t, source, "png", 400, 200)
	cache := New(filepath.Join(root, "cache"), 4)
	req := Request{
		ItemID: "item", Type: "primary", SourcePath: source, SourceETag: "etag",
		SourceWidth: 400, SourceHeight: 200, MaxWidth: 40, MaxHeight: 40,
	}

	const workers = 16
	results := make([]Result, workers)
	errors := make([]error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			results[index], errors[index] = cache.Get(req)
		}(i)
	}
	wg.Wait()

	for index := range results {
		if errors[index] != nil {
			t.Fatalf("worker %d: %v", index, errors[index])
		}
		if results[index].Path != results[0].Path {
			t.Fatalf("worker %d path = %s; want %s", index, results[index].Path, results[0].Path)
		}
	}
	decoded, _ := thumbDecode(t, results[0].Path)
	if got := decoded.Bounds().Size(); got.X != 40 || got.Y != 20 {
		t.Fatalf("output size = %v; want 40x20", got)
	}
	if temps, err := filepath.Glob(filepath.Join(root, "cache", ".thumb-*.tmp")); err != nil || len(temps) != 0 {
		t.Fatalf("temporary files = %v, %v", temps, err)
	}
}

func TestCacheErrorsAndDefaults(t *testing.T) {
	var nilCache *Cache
	result, err := nilCache.Get(Request{SourcePath: "source.png", MaxWidth: 10})
	if err != nil || result.Path != "source.png" {
		t.Fatalf("nil cache = %+v, %v", result, err)
	}
	if cache := New(t.TempDir(), 0); cache.capacity != 2048 {
		t.Fatalf("default capacity = %d", cache.capacity)
	}

	root := t.TempDir()
	blocker := filepath.Join(root, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(root, "source.png")
	thumbWriteImage(t, source, "png", 20, 20)
	cache := New(blocker, 1)
	result, err = cache.Get(Request{
		ItemID: "item", Type: "primary", SourcePath: source,
		SourceETag: "etag", SourceWidth: 20, SourceHeight: 20, MaxWidth: 10, MaxHeight: 10,
	})
	if err == nil || result.Path != source {
		t.Fatalf("cache write failure = %+v, %v; want source fallback", result, err)
	}
	if err := cache.writeJPEG(filepath.Join(root, "bad.jpg"), source, 0, 10); err == nil {
		t.Fatal("zero dimensions should fail")
	}
}

func thumbWriteImage(t *testing.T, path, format string, width, height int) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: uint8(x + y), A: 255})
		}
	}
	var raw bytes.Buffer
	var err error
	switch format {
	case "jpeg":
		err = jpeg.Encode(&raw, img, &jpeg.Options{Quality: 90})
	case "png":
		err = png.Encode(&raw, img)
	case "gif":
		err = gif.Encode(&raw, img, nil)
	default:
		t.Fatalf("unsupported test format %q", format)
	}
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

func thumbDecode(t *testing.T, path string) (image.Image, string) {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	img, format, err := image.Decode(file)
	if err != nil {
		t.Fatal(err)
	}
	return img, format
}

func TestCacheOversizedImagesFallBackWithoutDecoding(t *testing.T) {
	cache := New(t.TempDir(), 4)
	for _, req := range []Request{
		{SourcePath: "missing.png", SourceWidth: 10_000, SourceHeight: 10_000, MaxWidth: 8192},
		{SourcePath: "missing.png", SourceWidth: 20_001, SourceHeight: 10_000, MaxWidth: 100},
	} {
		result, err := cache.Get(req)
		if err != nil || result.Path != req.SourcePath {
			t.Fatalf("oversized fallback = %+v, %v", result, err)
		}
	}
}

func TestCacheDiskEvictionAndEvictItem(t *testing.T) {
	var nilCache *Cache
	nilCache.EvictItem("item-1")

	root := t.TempDir()
	src1 := filepath.Join(root, "s1.png")
	src2 := filepath.Join(root, "s2.png")
	thumbWriteImage(t, src1, "png", 80, 40)
	thumbWriteImage(t, src2, "png", 80, 40)

	cacheRoot := filepath.Join(root, "cache")
	cache := New(cacheRoot, 2)
	r1, err := cache.Get(Request{ItemID: "item-1", Type: "primary", SourcePath: src1, SourceETag: "e1", SourceWidth: 80, SourceHeight: 40, MaxWidth: 20})
	if err != nil {
		t.Fatal(err)
	}
	r2, err := cache.Get(Request{ItemID: "item-2", Type: "primary", SourcePath: src2, SourceETag: "e2", SourceWidth: 80, SourceHeight: 40, MaxWidth: 20})
	if err != nil {
		t.Fatal(err)
	}
	r3, err := cache.Get(Request{ItemID: "item-1", Type: "backdrop", SourcePath: src1, SourceETag: "e3", SourceWidth: 80, SourceHeight: 40, MaxWidth: 30})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(r1.Path); !os.IsNotExist(err) {
		t.Fatalf("evicted LRU thumbnail %s should be removed from disk: %v", r1.Path, err)
	}
	if _, err := os.Stat(r2.Path); err != nil {
		t.Fatalf("r2 should still exist: %v", err)
	}
	if _, err := os.Stat(r3.Path); err != nil {
		t.Fatalf("r3 should still exist: %v", err)
	}

	cache.EvictItem("item-1")
	if _, err := os.Stat(r3.Path); !os.IsNotExist(err) {
		t.Fatalf("EvictItem did not remove item-1 thumbnail from disk: %v", err)
	}
	if _, err := os.Stat(r2.Path); err != nil {
		t.Fatalf("EvictItem should not remove item-2 thumbnail: %v", err)
	}
	if cache.isOwnedCacheFile("") {
		t.Fatal("empty path cannot be owned cache file")
	}

	// Simulate cache cleared mid-build so stale render is not published.
	req4 := Request{ItemID: "item-4", Type: "primary", SourcePath: src1, SourceETag: "e4", SourceWidth: 80, SourceHeight: 40, MaxWidth: 20}
	res4, err, _ := cache.buildAndRemember(cacheKey(req4), filepath.Join(cacheRoot, cacheKey(req4)+".jpg"), req4, cache.currentClearGen()+1)
	if err != nil || res4.Path != src1 {
		t.Fatalf("stale clear generation should fall back cleanly: %+v, %v", res4, err)
	}

	// Reopen capacity=1 cache onto r2 already on disk -> track on disk hit & evict older item on next remember.
	reopened := New(cacheRoot, 1)
	reopened.rememberForItem("", "orphan-key", Result{Path: r2.Path, MTimeNS: r2.MTimeNS})
	reopened.rememberForItem("item-2", "orphan-key", Result{Path: r2.Path, MTimeNS: r2.MTimeNS})
	reopened.rememberForItem("item-5", "k5", Result{Path: filepath.Join(cacheRoot, "0000000000000000000000000000000000000005.jpg")})
	if reopened.order.Len() != 1 {
		t.Fatalf("reopened order = %d, want 1", reopened.order.Len())
	}
}

func TestEvictItemRemovesDiskOnlyAfterRestart(t *testing.T) {
	root := t.TempDir()
	src1 := filepath.Join(root, "s1.png")
	src2 := filepath.Join(root, "s2.png")
	thumbWriteImage(t, src1, "png", 80, 40)
	thumbWriteImage(t, src2, "png", 80, 40)
	cacheRoot := filepath.Join(root, "cache")

	first := New(cacheRoot, 4)
	item1, err := first.Get(Request{ItemID: "item-1", Type: "primary", SourcePath: src1, SourceETag: "e1", SourceWidth: 80, SourceHeight: 40, MaxWidth: 20})
	if err != nil {
		t.Fatal(err)
	}
	item2, err := first.Get(Request{ItemID: "item-2", Type: "primary", SourcePath: src2, SourceETag: "e2", SourceWidth: 80, SourceHeight: 40, MaxWidth: 20})
	if err != nil {
		t.Fatal(err)
	}

	reopened := New(cacheRoot, 4)
	reopened.EvictItem("item-1")
	if _, err := os.Stat(item1.Path); !os.IsNotExist(err) {
		t.Fatalf("disk-only item-1 thumbnail remains: %v", err)
	}
	if _, err := os.Stat(item2.Path); err != nil {
		t.Fatalf("item-2 thumbnail should remain: %v", err)
	}
}
