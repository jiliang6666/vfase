package scanner

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vfast/internal/catalog"
	"vfast/internal/model"
)

const sampleNFO = `<?xml version="1.0" encoding="utf-8" standalone="yes"?>
<movie>
  <title>ABC-123 测试影片</title>
  <originaltitle>ABC-123 Original</originaltitle>
  <sorttitle>ABC-123</sorttitle>
  <plot>剧情简介</plot>
  <year>2024</year>
  <premiered>2024-05-01</premiered>
  <rating>8.5</rating>
  <mpaa>R</mpaa>
  <runtime>120</runtime>
  <studio>Studio X</studio>
  <genre>Drama</genre>
  <genre>Romance</genre>
  <tag>tag1</tag>
  <uniqueid type="tmdb" default="true">12345</uniqueid>
  <actor><name>Actor One</name><role>Role A</role><order>0</order></actor>
  <actor><name>Actor Two</name><role>Role B</role><order>1</order></actor>
  <director>Director One</director>
</movie>`

func setup(t *testing.T) (string, *catalog.Store) {
	t.Helper()
	dir := t.TempDir()
	store, err := catalog.Open(filepath.Join(dir, "catalog.db"))
	if err != nil {
		t.Fatalf("open catalog: %v", err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return dir, store
}

func writePNG(t *testing.T, path string) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 3))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	file, err := os.Create(path)
	if err != nil {
		t.Fatalf("create image: %v", err)
	}
	defer file.Close()
	if err := png.Encode(file, img); err != nil {
		t.Fatalf("encode image: %v", err)
	}
}

func TestScanIncremental(t *testing.T) {
	dir, store := setup(t)
	root := filepath.Join(dir, "media")
	folder := filepath.Join(root, "ABC-123")
	if err := os.MkdirAll(filepath.Join(folder, "extrafanart"), 0o755); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(folder, "ABC-123.mkv")
	if err := os.WriteFile(video, []byte("not a real video"), 0o644); err != nil {
		t.Fatal(err)
	}
	nfo := filepath.Join(folder, "ABC-123.nfo")
	if err := os.WriteFile(nfo, []byte(sampleNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	writePNG(t, filepath.Join(folder, "poster.png"))
	writePNG(t, filepath.Join(folder, "fanart.png"))
	writePNG(t, filepath.Join(folder, "extrafanart", "01.png"))

	scanner := New(store, "nfo", 2, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	lib := Library{ID: "japan", Name: "日本", Roots: []string{root}}
	var updates []Progress
	result, err := scanner.ScanLibrary(context.Background(), lib, func(progress Progress) {
		updates = append(updates, progress)
	})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	sawDiscovery := false
	for position, progress := range updates {
		if position > 0 && (progress.Percent < updates[position-1].Percent || progress.Processed < updates[position-1].Processed) {
			t.Fatalf("scan progress decreased: %+v", updates)
		}
		if progress.Phase == "discover" && progress.Percent > 0 && progress.Percent < 20 {
			sawDiscovery = true
		}
	}
	if len(updates) == 0 || updates[0].Percent != 0 || !sawDiscovery || updates[len(updates)-1].Percent != 99 {
		t.Fatalf("missing progress while discovering a single subdirectory: %+v", updates)
	}
	if result.Stats.Added != 1 || result.Stats.Updated != 0 || result.Stats.Removed != 0 {
		t.Fatalf("unexpected stats: %+v", result.Stats)
	}

	snapshot, err := store.LoadSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Items) != 1 {
		t.Fatalf("want 1 item, got %d", len(snapshot.Items))
	}
	item := snapshot.Items[0]
	if item.Name != "ABC-123 测试影片" {
		t.Errorf("name = %q", item.Name)
	}
	if item.ProductionYear != 2024 || item.RuntimeTicks != 120*ticksPerMinute {
		t.Errorf("year/runtime = %d/%d", item.ProductionYear, item.RuntimeTicks)
	}
	if len(item.Genres) != 2 || item.Genres[0] != "Drama" {
		t.Errorf("genres = %v", item.Genres)
	}
	if len(item.People) != 3 {
		t.Fatalf("people = %+v", item.People)
	}
	if item.People[0].Name != "Actor One" || item.People[0].Type != model.RoleActor {
		t.Errorf("first person = %+v", item.People[0])
	}
	if len(item.Images) != 3 {
		t.Errorf("images = %+v", item.Images)
	}
	if item.ProviderIDs["tmdb"] != "12345" {
		t.Errorf("provider ids = %v", item.ProviderIDs)
	}
	if got := len(snapshot.People); got != 3 {
		t.Errorf("people rows = %d", got)
	}
	firstUpdated := item.UpdatedAt
	firstID := item.ID

	// 未变化重扫：应全部跳过，ID 与 updated_at 都不变。
	result, err = scanner.ScanLibrary(context.Background(), lib, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Stats.Skipped != 1 || result.Stats.Added != 0 || result.Stats.Updated != 0 {
		t.Fatalf("second scan stats: %+v", result.Stats)
	}
	snapshot, _ = store.LoadSnapshot(context.Background())
	if snapshot.Items[0].UpdatedAt != firstUpdated || snapshot.Items[0].ID != firstID {
		t.Errorf("unchanged rescan mutated item")
	}

	// 修改 NFO 后重扫：应更新同一条目。
	modified := sampleNFO + "\n<!-- changed -->\n"
	if err := os.WriteFile(nfo, []byte(modified), 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(nfo, future, future); err != nil {
		t.Fatal(err)
	}
	result, err = scanner.ScanLibrary(context.Background(), lib, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Stats.Updated != 1 || result.Stats.Added != 0 {
		t.Fatalf("third scan stats: %+v", result.Stats)
	}
	snapshot, _ = store.LoadSnapshot(context.Background())
	if snapshot.Items[0].ID != firstID {
		t.Errorf("id changed after nfo update")
	}
	if snapshot.Items[0].UpdatedAt == firstUpdated {
		t.Errorf("updated_at did not advance")
	}

	// 删除媒体文件：条目应被移除。
	if err := os.Remove(video); err != nil {
		t.Fatal(err)
	}
	result, err = scanner.ScanLibrary(context.Background(), lib, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Stats.Removed != 1 {
		t.Fatalf("remove stats: %+v", result.Stats)
	}
	snapshot, _ = store.LoadSnapshot(context.Background())
	if len(snapshot.Items) != 0 {
		t.Fatalf("items left after removal: %+v", snapshot.Items)
	}
}

func TestScanWithoutNFO(t *testing.T) {
	dir, store := setup(t)
	root := filepath.Join(dir, "media")
	folder := filepath.Join(root, "XYZ-999")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "XYZ-999.mp4"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	scanner := New(store, "nfo", 2, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	result, err := scanner.ScanLibrary(context.Background(), Library{ID: "lib", Roots: []string{root}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Stats.Added != 1 {
		t.Fatalf("stats = %+v", result.Stats)
	}
	snapshot, _ := store.LoadSnapshot(context.Background())
	if snapshot.Items[0].Name != "XYZ-999" {
		t.Errorf("placeholder name = %q", snapshot.Items[0].Name)
	}
	if len(model.MissingFields(snapshot.Items[0])) == 0 {
		t.Errorf("placeholder item should be incomplete")
	}
}

func TestScanUnreadableSubtreePreservesOnlyThatSubtree(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission checks are bypassed for root")
	}
	dir, store := setup(t)
	root := filepath.Join(dir, "media")
	readable := filepath.Join(root, "readable")
	locked := filepath.Join(root, "locked")
	for _, folder := range []string{readable, locked} {
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, filepath.Base(folder)+".mkv"), []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	scanner := New(store, "nfo", 2, quietLogger())
	lib := Library{ID: "lib", Roots: []string{root}}
	if result, err := scanner.ScanLibrary(context.Background(), lib, nil); err != nil || result.Stats.Added != 2 {
		t.Fatalf("initial scan = %+v, %v", result.Stats, err)
	}
	if err := os.Remove(filepath.Join(readable, "readable.mkv")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(locked, 0o755)

	result, err := scanner.ScanLibrary(context.Background(), lib, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Stats.Removed != 1 || result.Stats.Errors == 0 || len(result.Warnings) == 0 {
		t.Fatalf("locked scan = %+v warnings=%+v", result.Stats, result.Warnings)
	}
	snapshot, err := store.LoadSnapshot(context.Background())
	if err != nil || len(snapshot.Items) != 1 || !strings.HasSuffix(snapshot.Items[0].Folder, "locked") {
		t.Fatalf("snapshot after locked scan = %+v, %v", snapshot.Items, err)
	}

	if err := os.Chmod(locked, 0o755); err != nil {
		t.Fatal(err)
	}
	result, err = scanner.ScanLibrary(context.Background(), lib, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Stats.Added != 0 || result.Stats.Removed != 0 || result.Stats.Skipped != 1 {
		t.Fatalf("recovered scan = %+v", result.Stats)
	}
	snapshot, err = store.LoadSnapshot(context.Background())
	if err != nil || len(snapshot.Items) != 1 {
		t.Fatalf("snapshot after recovery = %+v, %v", snapshot.Items, err)
	}
}

func TestScanExtrafanartChangesRefreshFingerprint(t *testing.T) {
	dir, store := setup(t)
	root := filepath.Join(dir, "media")
	folder := filepath.Join(root, "ART-001")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "ART-001.mkv"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "ART-001.nfo"), []byte(sampleNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	scanner := New(store, "nfo", 1, quietLogger())
	lib := Library{ID: "lib", Roots: []string{root}}
	if result, err := scanner.ScanLibrary(context.Background(), lib, nil); err != nil || result.Stats.Added != 1 {
		t.Fatalf("initial scan = %+v, %v", result.Stats, err)
	}
	if result, err := scanner.ScanLibrary(context.Background(), lib, nil); err != nil || result.Stats.Skipped != 1 {
		t.Fatalf("unchanged scan = %+v, %v", result.Stats, err)
	}

	extraDir := filepath.Join(folder, "extrafanart")
	if err := os.MkdirAll(extraDir, 0o755); err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(extraDir, "01.png")
	writePNG(t, first)
	result, err := scanner.ScanLibrary(context.Background(), lib, nil)
	if err != nil || result.Stats.Updated != 1 {
		t.Fatalf("extra add scan = %+v, %v", result.Stats, err)
	}
	snapshot, err := store.LoadSnapshot(context.Background())
	if err != nil || len(snapshot.Items) != 1 || countImages(snapshot.Items[0].Images, model.ImageExtraFanart) != 1 {
		t.Fatalf("images after add = %+v, %v", snapshot.Items, err)
	}

	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(first, future, future); err != nil {
		t.Fatal(err)
	}
	result, err = scanner.ScanLibrary(context.Background(), lib, nil)
	if err != nil || result.Stats.Updated != 1 {
		t.Fatalf("extra modify scan = %+v, %v", result.Stats, err)
	}

	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	result, err = scanner.ScanLibrary(context.Background(), lib, nil)
	if err != nil || result.Stats.Updated != 1 {
		t.Fatalf("extra delete scan = %+v, %v", result.Stats, err)
	}
	snapshot, err = store.LoadSnapshot(context.Background())
	if err != nil || len(snapshot.Items) != 1 || countImages(snapshot.Items[0].Images, model.ImageExtraFanart) != 0 {
		t.Fatalf("images after delete = %+v, %v", snapshot.Items, err)
	}
}

func TestScanUnreadableExtrafanartKeepsExistingImages(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission checks are bypassed for root")
	}
	dir, store := setup(t)
	root := filepath.Join(dir, "media")
	folder := filepath.Join(root, "ART-002")
	extraDir := filepath.Join(folder, "extrafanart")
	if err := os.MkdirAll(extraDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "ART-002.mkv"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	nfo := filepath.Join(folder, "ART-002.nfo")
	if err := os.WriteFile(nfo, []byte(sampleNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	writePNG(t, filepath.Join(extraDir, "01.png"))
	scanner := New(store, "nfo", 1, quietLogger())
	lib := Library{ID: "lib", Roots: []string{root}}
	if result, err := scanner.ScanLibrary(context.Background(), lib, nil); err != nil || result.Stats.Added != 1 {
		t.Fatalf("initial scan = %+v, %v", result.Stats, err)
	}
	if err := os.Chmod(extraDir, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(extraDir, 0o755)
	if err := os.WriteFile(nfo, []byte(sampleNFO+"\n<!-- changed -->\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(nfo, future, future); err != nil {
		t.Fatal(err)
	}
	result, err := scanner.ScanLibrary(context.Background(), lib, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Stats.Updated != 0 || result.Stats.Errors == 0 {
		t.Fatalf("unreadable extrafanart scan = %+v warnings=%+v", result.Stats, result.Warnings)
	}
	snapshot, err := store.LoadSnapshot(context.Background())
	if err != nil || len(snapshot.Items) != 1 || countImages(snapshot.Items[0].Images, model.ImageExtraFanart) != 1 {
		t.Fatalf("images with unreadable extrafanart = %+v, %v", snapshot.Items, err)
	}

	if err := os.Chmod(extraDir, 0o755); err != nil {
		t.Fatal(err)
	}
	result, err = scanner.ScanLibrary(context.Background(), lib, nil)
	if err != nil || result.Stats.Updated != 1 {
		t.Fatalf("recovered extrafanart scan = %+v, %v", result.Stats, err)
	}
}

func countImages(images []model.Image, kind string) int {
	count := 0
	for _, image := range images {
		if image.Type == kind {
			count++
		}
	}
	return count
}

func TestScanConcurrentWalkAndBatchedUpsert(t *testing.T) {
	dir, store := setup(t)
	root := filepath.Join(dir, "media")
	if err := os.MkdirAll(filepath.Join(root, ".hidden-dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".hidden-dir", "ignored.mkv"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".hidden.mkv"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "root-movie.mkv"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	const wantTotal = 106
	for i := 0; i < 105; i++ {
		sub := filepath.Join(root, fmt.Sprintf("bucket-%d", i%6), fmt.Sprintf("ITEM-%03d", i))
		if err := os.MkdirAll(filepath.Join(sub, ".vfast-tmp-x"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(sub, fmt.Sprintf("ITEM-%03d.mp4", i)), []byte("v"), 0o644); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if err := os.WriteFile(filepath.Join(sub, "ITEM-000.srt"), []byte("1\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			writePNG(t, filepath.Join(sub, "poster.png"))
			if err := os.WriteFile(filepath.Join(sub, "movie.nfo"), []byte(sampleNFO), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}

	sc := New(store, "nfo", 4, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	result, err := sc.ScanLibrary(context.Background(), Library{ID: "batch", Roots: []string{root}}, nil)
	if err != nil {
		t.Fatalf("concurrent batched scan: %v", err)
	}
	if result.Stats.Added != wantTotal || result.Items != wantTotal {
		t.Fatalf("scan stats = %+v, items=%d, want %d", result.Stats, result.Items, wantTotal)
	}
	snapshot, err := store.LoadSnapshot(context.Background())
	if err != nil || len(snapshot.Items) != wantTotal {
		t.Fatalf("snapshot count = %d, err=%v", len(snapshot.Items), err)
	}

	seqRes, err := walkRoot(context.Background(), root, 1, nil)
	if err != nil || len(seqRes.media) != 106 {
		t.Fatalf("sequential walkRoot = %d, err=%v", len(seqRes.media), err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := walkRoot(canceled, root, 4, nil); err == nil {
		t.Fatal("canceled walkRoot should fail")
	}
	if _, err := walkRoot(canceled, root, 1, nil); err == nil {
		t.Fatal("canceled sequential walkRoot should fail")
	}
	// Trigger workers=1 sequential subtree failure branch with pre-canceled context inside walkSubTree.
	singleDirRoot := filepath.Join(dir, "single")
	_ = os.MkdirAll(filepath.Join(singleDirRoot, "sub"), 0o755)
	if err := walkSubTree(canceled, singleDirRoot, newWalkResult(), 1, func(float64) {}); err == nil {
		t.Fatal("canceled walkSubTree should fail")
	}
	fileAsRoot := filepath.Join(dir, "not-dir")
	_ = os.WriteFile(fileAsRoot, []byte("x"), 0o644)
	if _, err := walkRoot(context.Background(), fileAsRoot, 4, nil); err == nil {
		t.Fatal("non-dir root should fail")
	}
	if os.Geteuid() != 0 {
		permRoot := filepath.Join(dir, "perm")
		unreadable := filepath.Join(permRoot, "locked")
		_ = os.MkdirAll(unreadable, 0o755)
		_ = os.WriteFile(filepath.Join(unreadable, "x.mkv"), []byte("x"), 0o644)
		if err := os.Chmod(unreadable, 0); err == nil {
			defer os.Chmod(unreadable, 0o755)
			if res, err := walkRoot(context.Background(), permRoot, 4, nil); err != nil || len(res.media) != 0 {
				t.Fatalf("unreadable subdir should be skipped: %+v, err=%v", res, err)
			}
		}
	}
}
