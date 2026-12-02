package scanner

import (
	"context"
	"image"
	"image/color"
	"image/png"
	"log/slog"
	"os"
	"path/filepath"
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
	result, err := scanner.ScanLibrary(context.Background(), lib, nil)
	if err != nil {
		t.Fatalf("scan: %v", err)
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
