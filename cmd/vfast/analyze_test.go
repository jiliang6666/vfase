package main

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vfast/internal/catalog"
	"vfast/internal/feature"
	"vfast/internal/featurestore"
	"vfast/internal/model"

	_ "modernc.org/sqlite"
)

func writeAnalyzeConfig(t *testing.T, dataDir string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	content := fmt.Sprintf(`{
  "data_dir": %q,
  "tokens": {"read": "r", "admin": "a"},
  "libraries": [{"id": "lib", "name": "Lib", "roots": [%q]}],
  "analysis": {"width": 32, "height": 32, "frames": 2, "workers": 1, "timeout_seconds": 5}
}`, dataDir, dataDir)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func seedAnalyzeItems(t *testing.T, dataDir string, items []model.Item) {
	t.Helper()
	store, err := catalog.Open(filepath.Join(dataDir, "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertItems(context.Background(), items); err != nil {
		t.Fatal(err)
	}
}

func analyzeTestItem(id, library, fingerprint string, updatedAt int64) model.Item {
	return model.Item{
		ID:          id,
		LibraryID:   library,
		RootPath:    "/media",
		Type:        model.TypeMovie,
		Name:        id,
		Path:        "/media/" + id + ".mkv",
		Folder:      "/media",
		Fingerprint: fingerprint,
		UpdatedAt:   updatedAt,
	}
}

func fakeAnalyzeTools(t *testing.T, failOnBadPath bool) (string, string) {
	t.Helper()
	dir := t.TempDir()
	ffmpeg := filepath.Join(dir, "ffmpeg")
	ffprobe := filepath.Join(dir, "ffprobe")
	frameScript := `#!/bin/sh
case "$*" in
  *rawvideo*) dd if=/dev/zero bs=3072 count=1 2>/dev/null ;;
  *s16le*) dd if=/dev/zero bs=16 count=1 2>/dev/null ;;
  *) exit 1 ;;
esac
`
	badPathCheck := ""
	if failOnBadPath {
		badPathCheck = `for arg in "$@"; do last="$arg"; done
    case "$last" in *bad*) exit 1 ;; esac`
	}
	probeScript := `#!/bin/sh
case "$*" in
  *format=duration*)
    ` + badPathCheck + `
    printf '{"format":{"duration":"10.0"}}\n'
    ;;
  *frame=pts_time*) printf '0.000000\n5.000000\n' ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(ffmpeg, []byte(frameScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ffprobe, []byte(probeScript), 0o755); err != nil {
		t.Fatal(err)
	}
	return ffmpeg, ffprobe
}

func openAnalyzeStore(t *testing.T, dataDir string) *featurestore.Store {
	t.Helper()
	store, err := featurestore.Open(filepath.Join(dataDir, "analysis.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(context.Background()); err != nil {
		store.Close()
		t.Fatal(err)
	}
	return store
}

func TestRunAnalyzeSkipsWhileWorkerRuns(t *testing.T) {
	dataDir := t.TempDir()
	configPath := writeAnalyzeConfig(t, dataDir)
	seedAnalyzeItems(t, dataDir, []model.Item{analyzeTestItem("a", "lib", "fa", 1)})
	store := openAnalyzeStore(t, dataDir)
	defer store.Close()
	lock, err := store.TryAnalysisLock(false)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()

	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"analyze", "-config", configPath, "-force"}, &out, &errOut); code != 0 ||
		!strings.Contains(out.String(), "analysis: skipped because video analysis is already running") {
		t.Fatalf("busy analysis exit = %d, stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
	stats, err := store.Stats(context.Background())
	if err != nil || stats.Total != 0 || stats.Failed != 0 {
		t.Fatalf("busy analysis changed the store: %+v, %v", stats, err)
	}
}

func TestRunAnalyzeSelectionAndPersistence(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := writeAnalyzeConfig(t, dataDir)
	now := time.Now().Unix()
	seedAnalyzeItems(t, dataDir, []model.Item{
		analyzeTestItem("a", "lib", "fa", now-30),
		analyzeTestItem("b", "lib", "fb", now-20),
		analyzeTestItem("c", "other", "fc", now-10),
	})
	features := openAnalyzeStore(t, dataDir)
	if err := features.Save(context.Background(), feature.Feature{
		ItemID:      "a",
		Fingerprint: "fa",
		Version:     feature.Version,
		Visual:      []float32{1},
		Status:      "ok",
	}); err != nil {
		t.Fatal(err)
	}
	features.Close()

	ffmpeg, ffprobe := fakeAnalyzeTools(t, false)
	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{
		"analyze", "-config", configPath,
		"-ffmpeg", ffmpeg, "-ffprobe", ffprobe, "-workers", "4", "-frames", "2",
	}, &out, &errOut)
	if code != 0 {
		t.Fatalf("analyze exit = %d stderr=%s stdout=%s", code, errOut.String(), out.String())
	}
	if !strings.Contains(out.String(), "analysis: target=2 ok=2 failed=0") {
		t.Fatalf("analyze output = %q", out.String())
	}
	features = openAnalyzeStore(t, dataDir)
	for _, id := range []string{"b", "c"} {
		value, ok, err := features.Get(context.Background(), id)
		if err != nil || !ok || value.Status != "ok" {
			t.Fatalf("feature %s = %+v ok=%v err=%v", id, value, ok, err)
		}
	}
	features.Close()

	out.Reset()
	errOut.Reset()
	code = run(context.Background(), []string{
		"analyze", "-config", configPath,
		"-ffmpeg", ffmpeg, "-ffprobe", ffprobe,
	}, &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "analysis: no pending items") {
		t.Fatalf("second analyze = %d %q %s", code, out.String(), errOut.String())
	}

	out.Reset()
	errOut.Reset()
	code = run(context.Background(), []string{
		"analyze", "-config", configPath,
		"-ffmpeg", ffmpeg, "-ffprobe", ffprobe,
		"-force", "-library", "other", "-limit", "1",
	}, &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "analysis: target=1 ok=1 failed=0") {
		t.Fatalf("forced analyze = %d %q %s", code, out.String(), errOut.String())
	}
}

func TestRunAnalyzeSortAndLimit(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := writeAnalyzeConfig(t, dataDir)
	seedAnalyzeItems(t, dataDir, []model.Item{
		analyzeTestItem("old", "lib", "f1", 100),
		analyzeTestItem("newest", "lib", "f3", 300),
		analyzeTestItem("middle", "lib", "f2", 200),
	})
	ffmpeg, ffprobe := fakeAnalyzeTools(t, false)
	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{
		"analyze", "-config", configPath,
		"-ffmpeg", ffmpeg, "-ffprobe", ffprobe, "-limit", "1",
	}, &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "analysis: target=1 ok=1 failed=0") {
		t.Fatalf("limited analyze = %d %q %s", code, out.String(), errOut.String())
	}
	features := openAnalyzeStore(t, dataDir)
	defer features.Close()
	if _, ok, err := features.Get(context.Background(), "newest"); err != nil || !ok {
		t.Fatalf("newest feature = ok:%v err:%v", ok, err)
	}
	for _, id := range []string{"old", "middle"} {
		if _, ok, err := features.Get(context.Background(), id); err != nil || ok {
			t.Fatalf("unexpected feature %s = ok:%v err:%v", id, ok, err)
		}
	}
}

func TestRunAnalyzeTieBreak(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := writeAnalyzeConfig(t, dataDir)
	seedAnalyzeItems(t, dataDir, []model.Item{
		analyzeTestItem("b", "lib", "fb", 100),
		analyzeTestItem("a", "lib", "fa", 100),
	})
	ffmpeg, ffprobe := fakeAnalyzeTools(t, false)
	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{
		"analyze", "-config", configPath,
		"-ffmpeg", ffmpeg, "-ffprobe", ffprobe, "-limit", "1",
	}, &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "analysis: target=1 ok=1 failed=0") {
		t.Fatalf("tie-break analyze = %d %q %s", code, out.String(), errOut.String())
	}
	features := openAnalyzeStore(t, dataDir)
	defer features.Close()
	if _, ok, err := features.Get(context.Background(), "a"); err != nil || !ok {
		t.Fatalf("tie-break should pick a: ok=%v err=%v", ok, err)
	}
	if _, ok, err := features.Get(context.Background(), "b"); err != nil || ok {
		t.Fatalf("tie-break should not pick b: ok=%v err=%v", ok, err)
	}
}

func TestRunAnalyzePartialAndTotalFailure(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := writeAnalyzeConfig(t, dataDir)
	good := analyzeTestItem("good", "lib", "fg", 100)
	bad := analyzeTestItem("bad", "lib", "fb", 200)
	seedAnalyzeItems(t, dataDir, []model.Item{good, bad})
	ffmpeg, ffprobe := fakeAnalyzeTools(t, true)

	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{
		"analyze", "-config", configPath,
		"-ffmpeg", ffmpeg, "-ffprobe", ffprobe,
	}, &out, &errOut)
	if code != 0 {
		t.Fatalf("partial failure exit = %d stdout=%s stderr=%s", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "analysis: target=2 ok=1 failed=1") {
		t.Fatalf("partial output = %q", out.String())
	}
	if !strings.Contains(out.String(), "analyze failed") {
		t.Fatalf("missing failure log: %q", out.String())
	}

	out.Reset()
	errOut.Reset()
	code = run(context.Background(), []string{
		"analyze", "-config", configPath,
		"-ffmpeg", ffmpeg, "-ffprobe", ffprobe,
	}, &out, &errOut)
	if code != 1 {
		t.Fatalf("total failure exit = %d stdout=%s stderr=%s", code, out.String(), errOut.String())
	}
	if !strings.Contains(out.String(), "analysis: target=1 ok=0 failed=1") {
		t.Fatalf("total failure output = %q", out.String())
	}
	features := openAnalyzeStore(t, dataDir)
	defer features.Close()
	stats, err := features.Stats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Total != 1 || stats.OK != 1 || stats.Failed != 1 {
		t.Fatalf("stats = %+v", stats)
	}
}

func TestRunAnalyzeCancelled(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := writeAnalyzeConfig(t, dataDir)
	seedAnalyzeItems(t, dataDir, []model.Item{
		analyzeTestItem("a", "lib", "fa", 100),
		analyzeTestItem("b", "lib", "fb", 200),
		analyzeTestItem("c", "lib", "fc", 300),
	})
	marker := filepath.Join(dir, "started")
	toolsDir := t.TempDir()
	ffmpeg := filepath.Join(toolsDir, "ffmpeg")
	ffprobe := filepath.Join(toolsDir, "ffprobe")
	frameScript := fmt.Sprintf(`#!/bin/sh
case "$*" in
  *rawvideo*) : > %q; sleep 1; dd if=/dev/zero bs=3072 count=1 2>/dev/null ;;
  *s16le*) dd if=/dev/zero bs=16 count=1 2>/dev/null ;;
  *) exit 1 ;;
esac
`, marker)
	probeScript := `#!/bin/sh
case "$*" in
  *format=duration*) printf '{"format":{"duration":"10.0"}}\n' ;;
  *frame=pts_time*) printf '0.000000\n5.000000\n' ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(ffmpeg, []byte(frameScript), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ffprobe, []byte(probeScript), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var out, errOut bytes.Buffer
	result := make(chan int, 1)
	go func() {
		result <- run(ctx, []string{
			"analyze", "-config", configPath,
			"-ffmpeg", ffmpeg, "-ffprobe", ffprobe,
		}, &out, &errOut)
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(marker); err == nil {
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("analysis worker did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	code := <-result
	if code != 1 || !strings.Contains(out.String(), "analysis: cancelled") {
		t.Fatalf("cancelled analyze = %d %q %s", code, out.String(), errOut.String())
	}
}

func TestRunAnalyzeSetupFailures(t *testing.T) {
	t.Run("bad flag", func(t *testing.T) {
		var out, errOut bytes.Buffer
		if code := run(context.Background(), []string{"analyze", "-nope"}, &out, &errOut); code != 2 {
			t.Fatalf("bad flag exit = %d", code)
		}
	})

	t.Run("data dir is file", func(t *testing.T) {
		dir := t.TempDir()
		dataFile := filepath.Join(dir, "data-file")
		if err := os.WriteFile(dataFile, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		configPath := writeAnalyzeConfig(t, dataFile)
		var out, errOut bytes.Buffer
		if code := run(context.Background(), []string{"analyze", "-config", configPath}, &out, &errOut); code != 1 {
			t.Fatalf("data dir exit = %d", code)
		}
		if !strings.Contains(out.String(), "create data dir failed") {
			t.Fatalf("data dir output = %q", out.String())
		}
	})

	t.Run("catalog open", func(t *testing.T) {
		dir := t.TempDir()
		dataDir := filepath.Join(dir, "data")
		if err := os.MkdirAll(filepath.Join(dataDir, "catalog.db"), 0o755); err != nil {
			t.Fatal(err)
		}
		configPath := writeAnalyzeConfig(t, dataDir)
		var out, errOut bytes.Buffer
		if code := run(context.Background(), []string{"analyze", "-config", configPath}, &out, &errOut); code != 1 {
			t.Fatalf("catalog open exit = %d stdout=%s", code, out.String())
		}
		if !strings.Contains(out.String(), "open catalog failed") {
			t.Fatalf("catalog open output = %q", out.String())
		}
	})

	t.Run("catalog migrate", func(t *testing.T) {
		dir := t.TempDir()
		dataDir := filepath.Join(dir, "data")
		if err := os.MkdirAll(dataDir, 0o755); err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open("sqlite", filepath.Join(dataDir, "catalog.db"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`CREATE VIEW items AS SELECT 1 AS id`); err != nil {
			t.Fatal(err)
		}
		db.Close()
		configPath := writeAnalyzeConfig(t, dataDir)
		var out, errOut bytes.Buffer
		if code := run(context.Background(), []string{"analyze", "-config", configPath}, &out, &errOut); code != 1 {
			t.Fatalf("catalog migrate exit = %d stdout=%s", code, out.String())
		}
		if !strings.Contains(out.String(), "migrate catalog failed") {
			t.Fatalf("catalog migrate output = %q", out.String())
		}
	})

	t.Run("analysis open", func(t *testing.T) {
		dir := t.TempDir()
		dataDir := filepath.Join(dir, "data")
		if err := os.MkdirAll(filepath.Join(dataDir, "analysis.db"), 0o755); err != nil {
			t.Fatal(err)
		}
		configPath := writeAnalyzeConfig(t, dataDir)
		var out, errOut bytes.Buffer
		if code := run(context.Background(), []string{"analyze", "-config", configPath}, &out, &errOut); code != 1 {
			t.Fatalf("analysis open exit = %d stdout=%s", code, out.String())
		}
		if !strings.Contains(out.String(), "open analysis db failed") {
			t.Fatalf("analysis open output = %q", out.String())
		}
	})

	t.Run("analysis migrate", func(t *testing.T) {
		dir := t.TempDir()
		dataDir := filepath.Join(dir, "data")
		if err := os.MkdirAll(dataDir, 0o755); err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open("sqlite", filepath.Join(dataDir, "analysis.db"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`CREATE VIEW item_features AS SELECT 1 AS item_id`); err != nil {
			t.Fatal(err)
		}
		db.Close()
		configPath := writeAnalyzeConfig(t, dataDir)
		var out, errOut bytes.Buffer
		if code := run(context.Background(), []string{"analyze", "-config", configPath}, &out, &errOut); code != 1 {
			t.Fatalf("analysis migrate exit = %d stdout=%s", code, out.String())
		}
		if !strings.Contains(out.String(), "migrate analysis db failed") {
			t.Fatalf("analysis migrate output = %q", out.String())
		}
	})

	t.Run("load features", func(t *testing.T) {
		dir := t.TempDir()
		dataDir := filepath.Join(dir, "data")
		if err := os.MkdirAll(dataDir, 0o755); err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open("sqlite", filepath.Join(dataDir, "analysis.db"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`CREATE TABLE item_features (
  item_id TEXT PRIMARY KEY, source_fingerprint TEXT NOT NULL,
  feature_version INTEGER NOT NULL, duration_ms INTEGER NOT NULL DEFAULT 0,
  frame_ts_ms BLOB, frame_phash BLOB, visual BLOB, rhythm BLOB,
  status TEXT NOT NULL, error TEXT, analyzed_at INTEGER NOT NULL)`); err != nil {
			t.Fatal(err)
		}
		db.Close()
		configPath := writeAnalyzeConfig(t, dataDir)
		var out, errOut bytes.Buffer
		if code := run(context.Background(), []string{"analyze", "-config", configPath}, &out, &errOut); code != 1 {
			t.Fatalf("load features exit = %d stdout=%s", code, out.String())
		}
		if !strings.Contains(out.String(), "load features failed") {
			t.Fatalf("load features output = %q", out.String())
		}
	})

	t.Run("load catalog", func(t *testing.T) {
		dir := t.TempDir()
		dataDir := filepath.Join(dir, "data")
		if err := os.MkdirAll(dataDir, 0o755); err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open("sqlite", filepath.Join(dataDir, "catalog.db"))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.Exec(`CREATE TABLE items (
  id TEXT PRIMARY KEY, library_id TEXT NOT NULL, root_path TEXT NOT NULL,
  type TEXT NOT NULL, name TEXT NOT NULL, original_title TEXT, sort_name TEXT,
  overview TEXT, production_year INTEGER, premiere_date TEXT, community_rating REAL,
  official_rating TEXT, runtime_ticks INTEGER, size_bytes INTEGER, path TEXT NOT NULL,
  folder TEXT NOT NULL, date_created TEXT, date_modified TEXT, nfo_path TEXT,
  series TEXT, collection_type TEXT, provider_ids TEXT, tags TEXT,
  fingerprint TEXT NOT NULL, updated_at INTEGER NOT NULL)`); err != nil {
			t.Fatal(err)
		}
		db.Close()
		configPath := writeAnalyzeConfig(t, dataDir)
		var out, errOut bytes.Buffer
		if code := run(context.Background(), []string{"analyze", "-config", configPath}, &out, &errOut); code != 1 {
			t.Fatalf("load catalog exit = %d stdout=%s", code, out.String())
		}
		if !strings.Contains(out.String(), "load catalog failed") {
			t.Fatalf("load catalog output = %q", out.String())
		}
	})
}

// 扫描指纹变化不应该让已分析的视频重新排队：特征按媒体身份判定。
func TestRunAnalyzeSkipsAnalyzedAfterScanChange(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := writeAnalyzeConfig(t, dataDir)
	videoPath := filepath.Join(dataDir, "a.mkv")
	if err := os.WriteFile(videoPath, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	item := analyzeTestItem("a", "lib", "fa", 100)
	item.Path = videoPath
	item.SizeBytes = 5
	seedAnalyzeItems(t, dataDir, []model.Item{item})
	features := openAnalyzeStore(t, dataDir)
	if err := features.Save(context.Background(), feature.Feature{
		ItemID:           "a",
		Fingerprint:      "fa",
		MediaFingerprint: feature.MediaFingerprintOf(item),
		Version:          feature.Version,
		Visual:           []float32{1},
		Status:           "ok",
		AnalyzedAt:       time.Now().Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	features.Close()

	catalogStore, err := catalog.Open(filepath.Join(dataDir, "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := catalogStore.DB().ExecContext(context.Background(),
		`UPDATE items SET fingerprint = ? WHERE id = ?`, "changed-fingerprint", "a"); err != nil {
		t.Fatal(err)
	}
	catalogStore.Close()

	ffmpeg, ffprobe := fakeAnalyzeTools(t, false)
	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{
		"analyze", "-config", configPath, "-ffmpeg", ffmpeg, "-ffprobe", ffprobe,
	}, &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "analysis: no pending items") {
		t.Fatalf("analyze = %d %q %s", code, out.String(), errOut.String())
	}
}

// 存量特征没有媒体身份：视频没被修改时直接沿用，不重新跑 ffmpeg。
func TestRunAnalyzeAdoptsLegacyFeature(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := writeAnalyzeConfig(t, dataDir)
	videoPath := filepath.Join(dataDir, "a.mkv")
	if err := os.WriteFile(videoPath, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	item := analyzeTestItem("a", "lib", "fa", 100)
	item.Path = videoPath
	item.SizeBytes = 5
	seedAnalyzeItems(t, dataDir, []model.Item{item})
	features := openAnalyzeStore(t, dataDir)
	if err := features.Save(context.Background(), feature.Feature{
		ItemID:      "a",
		Fingerprint: "old-fingerprint",
		Version:     feature.Version,
		Visual:      []float32{1},
		Status:      "ok",
		AnalyzedAt:  time.Now().Unix() + 1,
	}); err != nil {
		t.Fatal(err)
	}
	features.Close()

	ffmpeg, ffprobe := fakeAnalyzeTools(t, false)
	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{
		"analyze", "-config", configPath, "-ffmpeg", ffmpeg, "-ffprobe", ffprobe,
	}, &out, &errOut)
	if code != 0 || !strings.Contains(out.String(), "analysis: no pending items") {
		t.Fatalf("analyze = %d %q %s", code, out.String(), errOut.String())
	}
	features = openAnalyzeStore(t, dataDir)
	defer features.Close()
	value, ok, err := features.Get(context.Background(), "a")
	if err != nil || !ok {
		t.Fatalf("feature missing: ok=%v err=%v", ok, err)
	}
	if value.Fingerprint != "fa" {
		t.Fatalf("adopted fingerprint = %q, want fa", value.Fingerprint)
	}
	if value.MediaFingerprint != feature.MediaFingerprintOf(item) {
		t.Fatalf("adopted media fingerprint = %q", value.MediaFingerprint)
	}
}

func TestRunAnalyzeLegacyAdoptionFailure(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := writeAnalyzeConfig(t, dataDir)
	videoPath := filepath.Join(dataDir, "a.mkv")
	if err := os.WriteFile(videoPath, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	item := analyzeTestItem("a", "lib", "fa", 100)
	item.Path = videoPath
	item.SizeBytes = 5
	seedAnalyzeItems(t, dataDir, []model.Item{item})
	features := openAnalyzeStore(t, dataDir)
	if err := features.Save(context.Background(), feature.Feature{
		ItemID:      "a",
		Fingerprint: "old-fingerprint",
		Version:     feature.Version,
		Visual:      []float32{1},
		Status:      "ok",
		AnalyzedAt:  time.Now().Unix() + 1,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := features.DB().Exec(`CREATE TRIGGER block_update BEFORE UPDATE ON item_features
BEGIN SELECT RAISE(ABORT, 'blocked'); END;`); err != nil {
		t.Fatal(err)
	}
	features.Close()

	ffmpeg, ffprobe := fakeAnalyzeTools(t, false)
	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{
		"analyze", "-config", configPath, "-ffmpeg", ffmpeg, "-ffprobe", ffprobe,
	}, &out, &errOut)
	if !strings.Contains(out.String()+errOut.String(), "adopt legacy feature failed") {
		t.Fatalf("adoption failure was not logged: %q %q", out.String(), errOut.String())
	}
	if strings.Contains(out.String(), "analysis: target=") {
		t.Fatalf("adoption failure should not re-analyze: %q", out.String())
	}
	if code != 1 {
		t.Fatalf("exit = %d stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
}
