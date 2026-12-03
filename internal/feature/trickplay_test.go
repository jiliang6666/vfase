package feature

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"image/jpeg"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTrickplayCachePublication(t *testing.T) {
	media := filepath.Join(t.TempDir(), "source.mp4")
	if err := os.WriteFile(media, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	cache := filepath.Join(t.TempDir(), "preview")
	extractor := NewExtractor(Options{})
	entry, err := extractor.TrickplayEntry(cache, "item", "original", media)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Read(false); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing archive should miss: %v", err)
	}
	frame := rgbFrame{Width: 256, Height: 128, Pixels: bytes.Repeat([]byte{220, 20, 5}, 256*128)}
	preview, err := makeTrickplay(30, []int64{3, 25}, []rgbFrame{frame, frame})
	if err != nil {
		t.Fatal(err)
	}
	if err := entry.Save(context.Background(), preview); err != nil {
		t.Fatal(err)
	}
	blocked, err := extractor.TrickplayEntry(entry.cachePath, "blocked", "original", media)
	if err != nil {
		t.Fatal(err)
	}
	if err := blocked.Save(context.Background(), preview); err == nil {
		t.Fatal("cache cannot be written inside an existing archive")
	}
	if err := entry.Save(context.Background(), Trickplay{}); !errors.Is(err, errNoFrame) {
		t.Fatalf("missing preview: %v", err)
	}
	manifest, err := entry.Read(false)
	if err != nil || !strings.Contains(string(manifest), "00:00:00.000 --> 00:00:00.014") ||
		!strings.Contains(string(manifest), "00:00:00.014 --> 00:00:00.030") ||
		!strings.Contains(string(manifest), "#xywh=96,0,96,48") {
		t.Fatalf("invalid VTT: %s, %v", manifest, err)
	}
	sprite, err := entry.Read(true)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := jpeg.Decode(bytes.NewReader(sprite))
	if err != nil || decoded.Bounds().Dx() != 192 || decoded.Bounds().Dy() != 48 {
		t.Fatalf("invalid JPG: %v", err)
	}
	oversized := preview
	oversized.jpeg = make([]byte, trickplayJPGMax+1)
	if err := entry.Save(context.Background(), oversized); err == nil {
		t.Fatal("accepted oversized sprite")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := entry.Save(ctx, preview); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled save returned %v", err)
	}
	modified := time.Now().Add(time.Hour)
	if err := os.Chtimes(media, modified, modified); err != nil {
		t.Fatal(err)
	}
	if err := entry.Save(context.Background(), preview); !errors.Is(err, ErrTrickplaySourceChanged) {
		t.Fatalf("published preview after the media changed: %v", err)
	}
	updated, err := extractor.TrickplayEntry(cache, "item", "original", media)
	if err != nil || updated.SpriteName() == entry.SpriteName() {
		t.Fatalf("mtime change should invalidate preview: %v", err)
	}
	if _, err := updated.Read(false); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("read stale track: %v", err)
	}
	files, err := os.ReadDir(cache)
	if err != nil || len(files) != 1 {
		t.Fatalf("failed saves leaked cache files: %v, %v", files, err)
	}
	if err := os.WriteFile(entry.cachePath, []byte("corrupt ZIP"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Read(true); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("corrupt cache should miss: %v", err)
	}
	if err := os.WriteFile(entry.cachePath, make([]byte, trickplayZIPMax+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Read(false); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("oversized archive should miss: %v", err)
	}
	var malformed bytes.Buffer
	archive := zip.NewWriter(&malformed)
	if err := writeTrickplayPart(archive, entry.SpriteName(), sprite); err != nil {
		t.Fatal(err)
	}
	if err := writeTrickplayPart(archive, "track.vtt", make([]byte, trickplayVTTMax+1)); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(entry.cachePath, malformed.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Read(false); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("oversized VTT should miss even inside a bounded archive: %v", err)
	}
	if err := os.Rename(media, media+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := updated.Save(context.Background(), preview); !errors.Is(err, ErrTrickplaySourceChanged) {
		t.Fatalf("published preview after the media disappeared: %v", err)
	}
}

func TestTrickplaySamplingLimitAndShortCues(t *testing.T) {
	positions := trickplayPositions(sampleTimes(120_000, 64))
	if len(positions) != 8 || positions[0] != 0 || positions[len(positions)-1] != 63 {
		t.Fatalf("unexpected selected positions: %v", positions)
	}
	short := trickplayPositions([]int64{0, 0, 0, 1, 1, 1, 1, 1})
	if len(short) != 2 || short[0] != 0 || short[1] != 3 {
		t.Fatalf("short timeline kept duplicate samples: %v", short)
	}
}

func TestTrickplayExtractionWithFFmpeg(t *testing.T) {
	for _, binary := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(binary); err != nil {
			t.Skipf("%s unavailable: %v", binary, err)
		}
	}
	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	createVideo := func(name, source string) string {
		t.Helper()
		path := filepath.Join(dir, name)
		command := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-f", "lavfi",
			"-i", source, "-c:v", "mpeg4", "-pix_fmt", "yuv420p", path)
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("generate source: %v %s", err, output)
		}
		return path
	}
	path := createVideo("regular.mp4", "testsrc=size=128x96:rate=15:duration=2")
	extractor := NewExtractor(Options{})
	value, warm, err := extractor.ExtractWithTrickplay(ctx, path)
	if err != nil || !value.Valid() || len(warm.times) != 8 {
		t.Fatalf("combined extraction: %v, cue count %d", err, len(warm.times))
	}
	onDemand, err := extractor.GenerateTrickplay(ctx, path)
	if err != nil || !bytes.Equal(onDemand.jpeg, warm.jpeg) || onDemand.vtt("test.jpg") != warm.vtt("test.jpg") {
		t.Fatalf("on-demand preview differs from analysis: %v", err)
	}
	short := createVideo("single-frame.mp4", "color=c=blue:s=96x96:r=1:d=1")
	first, err := extractor.GenerateTrickplay(ctx, short)
	if err != nil || len(first.times) != 1 || first.times[0] != 0 || first.duration != 1000 {
		t.Fatalf("single-frame media: times %v, duration %d, error %v", first.times, first.duration, err)
	}
	if _, err := extractor.GenerateTrickplay(ctx, filepath.Join(dir, "missing.mp4")); err == nil {
		t.Fatal("missing media should fail probing")
	}
	broken := NewExtractor(Options{FFmpeg: filepath.Join(dir, "missing-tool")})
	if _, err := broken.GenerateTrickplay(ctx, path); err == nil {
		t.Fatal("extraction should propagate ffmpeg failures")
	}
	if _, err := extractor.TrickplayEntry(dir, "missing", "", path+".no"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing source: %v", err)
	}
	if _, err := extractor.TrickplayEntry(dir, "dir", "", dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("directory is not playable: %v", err)
	}
	if _, err := makeTrickplay(100, nil, nil); !errors.Is(err, errNoFrame) {
		t.Fatalf("empty preview: %v", err)
	}
}

func TestTrickplayOpenFileUsageAndEvict(t *testing.T) {
	base := t.TempDir()
	media := filepath.Join(base, "media.mp4")
	if err := os.WriteFile(media, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Join(base, "trickplay")
	if usage, err := TrickplayDiskCacheUsage(cacheDir, context.Background(), false); err != nil || usage != 0 {
		t.Fatalf("missing dir usage = %d, %v", usage, err)
	}
	extractor := NewExtractor(Options{})
	entry, err := extractor.TrickplayEntry(cacheDir, "item-x", "fp", media)
	if err != nil {
		t.Fatal(err)
	}
	frame := rgbFrame{Width: 128, Height: 64, Pixels: bytes.Repeat([]byte{10, 200, 30}, 128*64)}
	preview, err := makeTrickplay(20, []int64{1, 10}, []rgbFrame{frame, frame})
	if err != nil {
		t.Fatal(err)
	}
	if err := entry.Save(context.Background(), preview); err != nil {
		t.Fatal(err)
	}

	// OpenFile serves fast raw file matching ZIP mtime.
	fSprite, err := entry.OpenFile(true)
	if err != nil {
		t.Fatalf("OpenFile(true): %v", err)
	}
	fSprite.Close()

	// Removing raw dir forces OpenFile to re-materialize from ZIP cleanly.
	_ = os.RemoveAll(entry.rawDir())
	fVTT, err := entry.OpenFile(false)
	if err != nil {
		t.Fatalf("OpenFile(false) after raw dir removal: %v", err)
	}
	fVTT.Close()

	if err := os.WriteFile(filepath.Join(cacheDir, "unrelated.txt"), []byte("ignore"), 0o600); err != nil {
		t.Fatal(err)
	}
	before, err := TrickplayDiskCacheUsage(cacheDir, context.Background(), false)
	if err != nil || before <= 0 {
		t.Fatalf("usage before clean = %d, %v", before, err)
	}

	// Ensure both raw companions exist so eviction can be checked end-to-end.
	rawSprite, rawVTT := entry.rawFilePath(true), entry.rawFilePath(false)
	if f, err := entry.OpenFile(true); err != nil {
		t.Fatalf("re-materialize sprite: %v", err)
	} else {
		f.Close()
	}

	EvictTrickplayItem("", "item-x")
	EvictTrickplayItem(cacheDir, "")
	EvictTrickplayItem(cacheDir, "item-x")
	if _, err := entry.OpenFile(true); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("evicted OpenFile should miss: %v", err)
	}
	for _, path := range []string{rawSprite, rawVTT} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("raw companion remains after eviction: %s: %v", path, err)
		}
	}

	// Corrupt ZIP forces OpenFile fallback to return ErrNotExist.
	if err := os.WriteFile(entry.cachePath, []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := entry.OpenFile(true); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("corrupt zip OpenFile should miss: %v", err)
	}
	if err := writeRawTrickplayFile(filepath.Join(cacheDir, "empty"), nil, time.Now()); !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("empty raw write = %v", err)
	}

	after, err := TrickplayDiskCacheUsage(cacheDir, context.Background(), true)
	if err != nil || after != 0 {
		t.Fatalf("usage after clean = %d, %v", after, err)
	}
	// Cleaning a non-existent cacheDir cleans any leftover raw dir cleanly.
	missingCacheDir := filepath.Join(base, "missing-trickplay")
	if usage, err := TrickplayDiskCacheUsage(missingCacheDir, context.Background(), true); err != nil || usage != 0 {
		t.Fatalf("clean missing dir = %d, %v", usage, err)
	}
	if _, err := os.Stat(filepath.Join(cacheDir, "unrelated.txt")); err != nil {
		t.Fatalf("unrelated file should be preserved: %v", err)
	}

	fileAsDir := filepath.Join(base, "not-a-dir")
	if err := os.WriteFile(fileAsDir, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := TrickplayDiskCacheUsage(fileAsDir, context.Background(), false); !errors.Is(err, os.ErrInvalid) {
		t.Fatalf("file as trickplay dir = %v", err)
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := TrickplayDiskCacheUsage(cacheDir, canceled, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled usage = %v", err)
	}
	if err := writeRawTrickplayFile(filepath.Join(fileAsDir, "child.vtt"), []byte("WEBVTT"), time.Now()); err == nil {
		t.Fatal("writing raw trickplay beneath file parent should fail")
	}

	if _, err := makeTrickplay(100, []int64{0, 50}, []rgbFrame{}); !errors.Is(err, errNoFrame) {
		t.Fatalf("empty frames = %v", err)
	}
	entry2, err := extractor.TrickplayEntry(cacheDir, "item-z", "fpz", media)
	if err != nil {
		t.Fatal(err)
	}
	if err := entry2.Save(context.Background(), preview); err != nil {
		t.Fatal(err)
	}
	// OpenFile recovers cleanly if the raw cache file was replaced by a directory.
	_ = os.Remove(entry2.rawFilePath(false))
	_ = os.MkdirAll(entry2.rawFilePath(false), 0o700)
	if _, err := entry2.OpenFile(false); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("directory raw file OpenFile = %v", err)
	}
	if _, err := TrickplayDiskCacheUsage(cacheDir, context.Background(), true); err != nil {
		t.Fatalf("clean after entry2 failed: %v", err)
	}
	if medianFloat(nil) != 0 || medianFloat([]float64{3, 1, 2}) != 2 || clamp01(-0.5) != 0 || clamp01(1.5) != 1 {
		t.Fatal("visual math helpers failed boundary checks")
	}
	if got := sampleTimes(50, 0); len(got) != 2 || got[0] != 0 || got[1] != 49 {
		t.Fatalf("short sampleTimes = %v", got)
	}
	if ok, _ := (Feature{}).NearDuplicate(Feature{}); ok {
		t.Fatal("empty phash cannot be near duplicate")
	}
	if got := maxInt(-1, 5); got != 5 {
		t.Fatalf("maxInt = %d", got)
	}
	if got := min64(3, 9); got != 3 {
		t.Fatalf("min64 = %d", got)
	}
	if audio := pcm16ToFloat([]byte{0x00}); len(audio) != 0 {
		t.Fatalf("odd byte pcm16ToFloat = %v", audio)
	}
	if got := sampleTimes(0, 4); len(got) != 0 {
		t.Fatalf("zero duration sampleTimes = %v", got)
	}
	if got := sampleTimes(100, 1); len(got) != 2 || got[0] != 0 {
		t.Fatalf("single frame sampleTimes = %v", got)
	}
	if r := rhythmVector(mediaInfo{}, nil); len(r) != 5 {
		t.Fatalf("empty rhythmVector = %d", len(r))
	}
	if diff := frameDifference(testFrame(4, 4, 0, 0, 0), testFrame(4, 4, 255, 255, 255)); diff <= 0 {
		t.Fatalf("white vs black frameDifference = %v", diff)
	}
	if h := hueHistogram(rgbFrame{}); len(h) != hueBins {
		t.Fatalf("empty frame hueHistogram = %d", len(h))
	}
}

func TestTrickplayEvictRemovesHistoricalRawFiles(t *testing.T) {
	base := t.TempDir()
	media := filepath.Join(base, "media.mp4")
	if err := os.WriteFile(media, []byte("video"), 0o600); err != nil {
		t.Fatal(err)
	}
	cacheDir := filepath.Join(base, "trickplay")
	extractor := NewExtractor(Options{})
	frame := rgbFrame{Width: 16, Height: 16, Pixels: bytes.Repeat([]byte{1, 2, 3}, 16*16)}
	preview, err := makeTrickplay(20, []int64{1}, []rgbFrame{frame})
	if err != nil {
		t.Fatal(err)
	}
	for _, fingerprint := range []string{"fp-1", "fp-2"} {
		entry, err := extractor.TrickplayEntry(cacheDir, "item-x", fingerprint, media)
		if err != nil {
			t.Fatal(err)
		}
		if err := entry.Save(context.Background(), preview); err != nil {
			t.Fatal(err)
		}
	}
	entry, err := extractor.TrickplayEntry(cacheDir, "item-x", "fp-2", media)
	if err != nil {
		t.Fatal(err)
	}
	rawDir := entry.rawDir()
	before, err := os.ReadDir(rawDir)
	if err != nil || len(before) != 4 {
		t.Fatalf("raw files before eviction = %d, %v", len(before), err)
	}
	unrelated := filepath.Join(rawDir, "unrelated.txt")
	if err := os.WriteFile(unrelated, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	EvictTrickplayItem(cacheDir, "item-x")
	after, err := os.ReadDir(rawDir)
	if err != nil || len(after) != 1 || after[0].Name() != "unrelated.txt" {
		t.Fatalf("raw files after eviction = %v, %v", after, err)
	}
}

func TestMigrateLegacyTrickplayRawFiles(t *testing.T) {
	base := t.TempDir()
	cacheDir := filepath.Join(base, "trickplay")
	rawDir := filepath.Join(base, ".trickplay-raw-trickplay")
	if err := os.MkdirAll(rawDir, 0o755); err != nil {
		t.Fatal(err)
	}
	legacyJPG := filepath.Join(rawDir, strings.Repeat("a", 32)+".jpg")
	legacyVTT := filepath.Join(rawDir, strings.Repeat("a", 32)+".vtt")
	current := filepath.Join(rawDir, strings.Repeat("b", 64)+"-sprite.jpg")
	unrelated := filepath.Join(rawDir, "unrelated.txt")
	for _, path := range []string{legacyJPG, legacyVTT, current, unrelated} {
		if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	MigrateLegacyTrickplayRaw(cacheDir)
	for _, path := range []string{legacyJPG, legacyVTT} {
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("legacy raw file should be removed: %s: %v", path, err)
		}
	}
	for _, path := range []string{current, unrelated} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("file should remain: %s: %v", path, err)
		}
	}
}
