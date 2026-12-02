package scanner

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func quietLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError}))
}

func TestScanJSONSidecarFallback(t *testing.T) {
	dir, store := setup(t)
	root := filepath.Join(dir, "media")
	folder := filepath.Join(root, "JSON-001")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "JSON-001.mkv"), []byte("v"), 0o644); err != nil {
		t.Fatal(err)
	}
	jsonSidecar := `{"schema_version":1,"type":"Movie","item":{"title":"JSON 标题","year":2020,"genres":["Comedy"],"actors":[{"name":"Json Actor","role":"Lead"}]}}`
	if err := os.WriteFile(filepath.Join(folder, "JSON-001.json"), []byte(jsonSidecar), 0o644); err != nil {
		t.Fatal(err)
	}

	scanner := New(store, "nfo", 1, quietLogger())
	result, err := scanner.ScanLibrary(context.Background(), Library{ID: "lib", Roots: []string{root}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Stats.Added != 1 || result.Stats.Errors != 0 {
		t.Fatalf("stats = %+v warnings = %+v", result.Stats, result.Warnings)
	}
	snapshot, _ := store.LoadSnapshot(context.Background())
	item := snapshot.Items[0]
	if item.Name != "JSON 标题" || item.ProductionYear != 2020 || len(item.People) != 1 {
		t.Fatalf("json fallback item = %+v", item)
	}
}

func TestCorruptSidecarBehaviour(t *testing.T) {
	dir, store := setup(t)
	root := filepath.Join(dir, "media")
	folder := filepath.Join(root, "BAD-001")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(folder, "BAD-001.mkv")
	if err := os.WriteFile(video, []byte("v"), 0o644); err != nil {
		t.Fatal(err)
	}
	nfo := filepath.Join(folder, "BAD-001.nfo")
	if err := os.WriteFile(nfo, []byte(sampleNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	scanner := New(store, "nfo", 1, quietLogger())
	lib := Library{ID: "lib", Roots: []string{root}}
	if _, err := scanner.ScanLibrary(context.Background(), lib, nil); err != nil {
		t.Fatal(err)
	}

	// 已有条目遇到损坏的 sidecar：保留旧数据，只记 warning。
	if err := os.WriteFile(nfo, []byte("<movie><title>"), 0o644); err != nil {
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
	if result.Stats.Updated != 0 || result.Stats.Errors != 1 || len(result.Warnings) != 1 {
		t.Fatalf("existing corrupt stats = %+v warnings = %+v", result.Stats, result.Warnings)
	}
	snapshot, _ := store.LoadSnapshot(context.Background())
	if snapshot.Items[0].Name != "ABC-123 测试影片" {
		t.Fatalf("existing item was clobbered: %+v", snapshot.Items[0])
	}

	// 新条目遇到损坏的 sidecar：生成占位条目并记 warning。
	badFolder := filepath.Join(root, "NEW-002")
	if err := os.MkdirAll(badFolder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badFolder, "NEW-002.mkv"), []byte("v"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badFolder, "NEW-002.nfo"), []byte("<movie><title>"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err = scanner.ScanLibrary(context.Background(), lib, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Stats.Added != 1 || result.Stats.Errors != 2 {
		t.Fatalf("new corrupt stats = %+v", result.Stats)
	}
	snapshot, _ = store.LoadSnapshot(context.Background())
	found := false
	for _, item := range snapshot.Items {
		if item.Name == "NEW-002" {
			found = true
		}
	}
	if !found {
		t.Fatalf("placeholder item missing: %+v", snapshot.Items)
	}
}

func TestMissingRootDoesNotDeleteItems(t *testing.T) {
	dir, store := setup(t)
	root := filepath.Join(dir, "media")
	folder := filepath.Join(root, "KEEP-001")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "KEEP-001.mkv"), []byte("v"), 0o644); err != nil {
		t.Fatal(err)
	}
	scanner := New(store, "nfo", 1, quietLogger())
	lib := Library{ID: "lib", Roots: []string{root}}
	if _, err := scanner.ScanLibrary(context.Background(), lib, nil); err != nil {
		t.Fatal(err)
	}

	offline := root + "-offline"
	if err := os.Rename(root, offline); err != nil {
		t.Fatal(err)
	}
	if _, err := scanner.ScanLibrary(context.Background(), lib, nil); err == nil {
		t.Fatal("missing root should fail")
	}
	snapshot, err := store.LoadSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Items) != 1 {
		t.Fatalf("missing root deleted items: %+v", snapshot.Items)
	}
	_ = os.Rename(offline, root)
}

func TestWalkSkipsHiddenAndBadImages(t *testing.T) {
	dir, store := setup(t)
	root := filepath.Join(dir, "media")
	visible := filepath.Join(root, "VIS-001")
	hidden := filepath.Join(root, ".hidden")
	if err := os.MkdirAll(visible, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(hidden, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(visible, "VIS-001.mkv"), []byte("v"), 0o644); err != nil {
		t.Fatal(err)
	}
	// 大小写不敏感的 movie.nfo 兜底查找。
	if err := os.WriteFile(filepath.Join(visible, "MOVIE.NFO"), []byte(sampleNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	// 损坏图片仍应入库，只是拿不到宽高。
	if err := os.WriteFile(filepath.Join(visible, "poster.jpg"), []byte("not-an-image"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"hidden.mkv"} {
		if err := os.WriteFile(filepath.Join(hidden, name), []byte("v"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".ignored.mkv"), []byte("v"), 0o644); err != nil {
		t.Fatal(err)
	}

	scanner := New(store, "nfo", 1, quietLogger())
	if _, err := scanner.ScanLibrary(context.Background(), Library{ID: "lib", Roots: []string{root}}, nil); err != nil {
		t.Fatal(err)
	}
	snapshot, _ := store.LoadSnapshot(context.Background())
	if len(snapshot.Items) != 1 {
		t.Fatalf("hidden files leaked: %+v", snapshot.Items)
	}
	item := snapshot.Items[0]
	if item.Name != "ABC-123 测试影片" || len(item.Images) != 1 || item.Images[0].Width != 0 {
		t.Fatalf("item = %+v images=%+v", item, item.Images)
	}
}

func TestScannerHelpers(t *testing.T) {
	if got := displayName("ABC.123_test"); got != "ABC 123 test" {
		t.Fatalf("displayName = %q", got)
	}
	cases := map[string]string{
		"poster":       "Primary",
		"movie-fanart": "Backdrop",
		"backdrop":     "Backdrop",
		"clearcart":    "ClearArt",
		"unknown":      "",
	}
	for base, want := range cases {
		if got := folderImageKind(base); got != want {
			t.Fatalf("folderImageKind(%q) = %q, want %q", base, got, want)
		}
	}

	docs := []dirEntry{
		{path: "/m/other.nfo", size: 1, mtime: 1},
		{path: "/m/movie.nfo", size: 2, mtime: 2},
	}
	if doc, ok := pickSidecar(docs, "ABC-001", "nfo"); !ok || !strings.HasSuffix(doc.path, "movie.nfo") {
		t.Fatalf("movie fallback = %+v %v", doc, ok)
	}
	if _, ok := pickSidecar(docs, "ABC-001", "json"); ok {
		t.Fatal("missing json should not match")
	}

	candidate := candidate{
		video:  dirEntry{path: "/m/a.mkv", size: 10, mtime: 100},
		docs:   docs,
		images: []dirEntry{{path: "/m/poster.jpg", size: 3, mtime: 300}},
	}
	first := fingerprint(candidate)
	if first != fingerprint(candidate) {
		t.Fatal("fingerprint unstable")
	}
	candidate.images[0].mtime++
	if fingerprint(candidate) == first {
		t.Fatal("fingerprint ignored image change")
	}
}

func TestScanContextCanceledAndNonDirectoryRoot(t *testing.T) {
	dir, store := setup(t)
	root := filepath.Join(dir, "media")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	scanner := New(store, "nfo", 0, quietLogger())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := scanner.ScanLibrary(ctx, Library{ID: "lib", Roots: []string{root}}, nil); err == nil {
		t.Fatal("canceled scan should fail")
	}

	fileRoot := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(fileRoot, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := scanner.ScanLibrary(context.Background(), Library{ID: "lib", Roots: []string{fileRoot}}, nil); err == nil {
		t.Fatal("file root should fail")
	}
}

func TestScanUnreadableSidecarAndImage(t *testing.T) {
	dir, store := setup(t)
	root := filepath.Join(dir, "media")
	folder := filepath.Join(root, "LOCK-001")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(folder, "LOCK-001.mkv")
	if err := os.WriteFile(video, []byte("v"), 0o644); err != nil {
		t.Fatal(err)
	}
	nfo := filepath.Join(folder, "LOCK-001.nfo")
	if err := os.WriteFile(nfo, []byte(sampleNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	// 去掉读权限，让 ReadFile 失败。
	if err := os.Chmod(nfo, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(nfo, 0o644) })
	img := filepath.Join(folder, "poster.jpg")
	if err := os.WriteFile(img, []byte("bad-image"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(img, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(img, 0o644) })

	scanner := New(store, "nfo", 1, quietLogger())
	result, err := scanner.ScanLibrary(context.Background(), Library{ID: "lib", Roots: []string{root}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Stats.Added != 1 || result.Stats.Errors != 1 {
		t.Fatalf("stats = %+v", result.Stats)
	}
	snapshot, _ := store.LoadSnapshot(context.Background())
	item := snapshot.Items[0]
	if item.Name != "LOCK-001" || len(item.Images) != 1 || item.Images[0].Width != 0 {
		t.Fatalf("item = %+v", item)
	}
}

func TestScanJSONAsPrimaryAndProgress(t *testing.T) {
	dir, store := setup(t)
	root := filepath.Join(dir, "media")
	folder := filepath.Join(root, "JSONP-001")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "JSONP-001.mkv"), []byte("v"), 0o644); err != nil {
		t.Fatal(err)
	}
	side := `{"schema_version":1,"type":"Movie","item":{"title":"Primary JSON","year":2021}}`
	if err := os.WriteFile(filepath.Join(folder, "JSONP-001.json"), []byte(side), 0o644); err != nil {
		t.Fatal(err)
	}
	scanner := New(store, "json", 1, quietLogger())
	var phases []string
	_, err := scanner.ScanLibrary(context.Background(), Library{ID: "lib", Roots: []string{root}}, func(p Progress) {
		phases = append(phases, p.Phase)
	})
	if err != nil {
		t.Fatal(err)
	}
	snapshot, _ := store.LoadSnapshot(context.Background())
	if snapshot.Items[0].Name != "Primary JSON" {
		t.Fatalf("item = %+v", snapshot.Items[0])
	}
	if len(phases) == 0 || phases[0] != "discover" {
		t.Fatalf("progress phases = %v", phases)
	}
}
