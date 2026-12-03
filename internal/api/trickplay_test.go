package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image/jpeg"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vfast/internal/config"
	"vfast/internal/feature"
	"vfast/internal/featurestore"
	"vfast/internal/index"
	"vfast/internal/model"
)

func trickplayTestVideo(t *testing.T) string {
	t.Helper()
	for _, binary := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(binary); err != nil {
			t.Skipf("%s unavailable: %v", binary, err)
		}
	}
	path := filepath.Join(t.TempDir(), "preview.mp4")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	command := exec.CommandContext(ctx, "ffmpeg", "-v", "error", "-f", "lavfi",
		"-i", "testsrc=size=160x90:rate=15:duration=6", "-c:v", "mpeg4", "-pix_fmt", "yuv420p", path)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generate preview source: %v %s", err, output)
	}
	return path
}

func TestTrickplayRoutesWithFFmpeg(t *testing.T) {
	item := model.Item{ID: "test-item", Path: trickplayTestVideo(t), Fingerprint: "original"}
	indexed := feature.Feature{ItemID: item.ID, Fingerprint: item.Fingerprint, Version: feature.Version, Status: "ok", Visual: []float32{1}}
	server := newBareServer(nil, nil, index.BuildWithFeatures([]model.Item{item}, nil, []feature.Feature{indexed}), 4)
	route := "/api/v1/items/" + item.ID + "/trickplay"
	const readToken = "read+&token"
	server.cfg = config.Config{DataDir: t.TempDir(), Tokens: config.Tokens{Read: readToken}}
	var accessLog bytes.Buffer
	server.log = slog.New(slog.NewTextHandler(&accessLog, nil))
	handler := server.Handler()
	request := func(method, target, token, etag string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		req.Header.Set("If-None-Match", etag)
		result := httptest.NewRecorder()
		handler.ServeHTTP(result, req)
		return result
	}
	checkError := func(target, token string, status, code int) {
		t.Helper()
		result := request(http.MethodGet, target, token, "")
		if result.Code != status || !strings.Contains(result.Body.String(), fmt.Sprintf(`"code":%d`, code)) {
			t.Fatalf("expected status/code %d/%d, received %d: %s", status, code, result.Code, result.Body)
		}
	}
	checkError(route, "", http.StatusUnauthorized, CodeUnauthorized)
	checkError(route, "bad", http.StatusUnauthorized, CodeInvalidToken)
	checkError("/api/v1/items/missing/trickplay", readToken, http.StatusNotFound, CodeNotFound)
	checkError(route+"/%2e%2e%2fprivate.jpg", readToken, http.StatusNotFound, CodeNotFound)
	cacheDir := filepath.Join(server.cfg.DataDir, "cache", "trickplay")
	if _, err := os.Stat(cacheDir); !os.IsNotExist(err) {
		t.Fatalf("errors should not generate a cache: %v", err)
	}
	result := request(http.MethodGet, route, readToken, "")
	if result.Code != http.StatusOK || result.Header().Get("Content-Type") != "text/vtt; charset=utf-8" ||
		!strings.Contains(result.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("manifest %d %v: %s", result.Code, result.Header(), result.Body)
	}
	cues := strings.Split(strings.TrimSpace(result.Body.String()), "\n\n")
	if len(cues) != 9 || cues[0] != "WEBVTT" {
		t.Fatalf("expected eight preview cues: %s", result.Body)
	}
	var sprite string
	end := "00:00:00.000"
	for cueIndex, cue := range cues[1:] {
		timing, reference, _ := strings.Cut(cue, "\n")
		start, next, _ := strings.Cut(timing, " --> ")
		path, fragment, _ := strings.Cut(reference, "#")
		if cueIndex == 0 {
			sprite = "/api/v1/items/" + item.ID + "/" + path
		}
		if start != end || next <= start || !strings.HasSuffix(sprite, "/"+path) || strings.Contains(path, "?") ||
			fragment != fmt.Sprintf("xywh=%d,%d,96,96", cueIndex%4*96, cueIndex/4*96) {
			t.Fatalf("invalid cue %d: %s", cueIndex, cue)
		}
		end = next
	}
	if end != "00:00:06.000" {
		t.Fatalf("preview ends at %s", end)
	}
	checkError(sprite, "", http.StatusUnauthorized, CodeUnauthorized)
	image := request(http.MethodGet, sprite, readToken, "")
	if image.Code != http.StatusOK || image.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("sprite %d %v", image.Code, image.Header())
	}
	decoded, err := jpeg.Decode(image.Body)
	if err != nil || decoded.Bounds().Dx() != 384 || decoded.Bounds().Dy() != 192 {
		t.Fatalf("invalid sprite: %v", err)
	}
	etag := image.Header().Get("ETag")
	if etag == "" || request(http.MethodGet, sprite, readToken, etag).Code != http.StatusNotModified {
		t.Fatal("sprite should support conditional GET")
	}
	query := "?api_key=" + url.QueryEscape(readToken)
	queryTrack := request(http.MethodGet, route+query, "", "")
	if queryTrack.Code != http.StatusOK || !strings.Contains(queryTrack.Body.String(), filepath.Base(sprite)+query+"#xywh=") ||
		request(http.MethodGet, sprite+query, "", "").Code != http.StatusOK {
		t.Fatalf("query-authenticated preview failed: %s", queryTrack.Body)
	}
	if strings.Contains(accessLog.String(), readToken) || strings.Contains(accessLog.String(), url.QueryEscape(readToken)) {
		t.Fatal("access log exposed preview credential")
	}
	entries, err := os.ReadDir(cacheDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected one cache entry: %v, %v", entries, err)
	}
	cachePath := filepath.Join(cacheDir, entries[0].Name())
	bundle, err := os.ReadFile(cachePath)
	if err != nil || bytes.Contains(bundle, []byte("api_key")) {
		t.Fatalf("cache contains credentials or failed to read: %v", err)
	}
	extractor := server.currentExtractor()
	entry, err := server.itemTrickplayEntry(extractor, item)
	if err != nil {
		t.Fatal(err)
	}
	missingTool := feature.NewExtractor(feature.Options{FFprobe: filepath.Join(cacheDir, "missing-probe")})
	if data, err := server.generateItemTrickplay(t.Context(), missingTool, item, entry, false); err != nil || len(data) == 0 {
		t.Fatalf("cache should serve a waiter after another request finishes: %v", err)
	}
	if err := os.WriteFile(cachePath, []byte("unreadable cache"), 0o600); err != nil {
		t.Fatal(err)
	}
	repaired := request(http.MethodGet, sprite, readToken, "")
	if repaired.Code != http.StatusOK || repaired.Header().Get("ETag") != etag {
		t.Fatalf("corrupt cache did not regenerate the current sprite: %d %v", repaired.Code, repaired.Header())
	}
	previous := item
	item.Fingerprint = "updated"
	server.index.Store(index.Build([]model.Item{item}, nil))
	if _, err := server.generateItemTrickplay(t.Context(), missingTool, previous, entry, false); !errors.Is(err, feature.ErrTrickplaySourceChanged) {
		t.Fatalf("waiter for obsolete media returned %v", err)
	}
	checkError(sprite, readToken, http.StatusNotFound, CodeNotFound)
	regenerated := request(http.MethodGet, route, readToken, "")
	if regenerated.Code != http.StatusOK || strings.Contains(regenerated.Body.String(), filepath.Base(sprite)) {
		t.Fatalf("did not regenerate for new fingerprint: %d %s", regenerated.Code, regenerated.Body)
	}
	entries, err = os.ReadDir(cacheDir)
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(cachePath) {
		t.Fatalf("regeneration should replace the previous cache: %v, %v", entries, err)
	}
}

func TestTrickplayUnavailableAndCancelled(t *testing.T) {
	dir := t.TempDir()
	server := newBareServer(nil, nil, nil, 4)
	server.cfg.DataDir = dir
	server.featureExtract = feature.NewExtractor(feature.Options{FFprobe: filepath.Join(dir, "missing-tool")})
	request := func() *httptest.ResponseRecorder {
		result := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/items/test/trickplay", nil)
		req.SetPathValue("id", "test")
		server.handleItemTrickplay(result, req)
		return result
	}
	if result := request(); result.Code != http.StatusInternalServerError {
		t.Fatalf("missing index returned HTTP %d", result.Code)
	}
	item := model.Item{ID: "test", Path: filepath.Join(dir, "missing.mp4")}
	server.index.Store(index.Build([]model.Item{item}, nil))
	if result := request(); result.Code != http.StatusNotFound {
		t.Fatalf("missing file returned HTTP %d", result.Code)
	}
	loop := model.Item{ID: item.ID, Path: filepath.Join(dir, "loop.mp4")}
	if err := os.Symlink(loop.Path, loop.Path); err != nil {
		t.Fatal(err)
	}
	server.index.Store(index.Build([]model.Item{loop}, nil))
	if result := request(); result.Code != http.StatusInternalServerError {
		t.Fatalf("invalid source link returned HTTP %d", result.Code)
	}
	server.index.Store(index.Build([]model.Item{item}, nil))
	if err := os.WriteFile(item.Path, []byte("invalid media file"), 0o600); err != nil {
		t.Fatal(err)
	}
	if result := request(); result.Code != http.StatusInternalServerError {
		t.Fatalf("unavailable FFprobe returned HTTP %d", result.Code)
	}
	entry, err := server.itemTrickplayEntry(server.featureExtract, item)
	if err != nil {
		t.Fatal(err)
	}
	trickplayOnDemand <- struct{}{}
	t.Cleanup(func() { <-trickplayOnDemand })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := server.generateItemTrickplay(ctx, server.featureExtract, item, entry, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled waiter returned %v", err)
	}
}

func TestAnalysisWarmsTrickplayWithFFmpeg(t *testing.T) {
	item := model.Item{ID: "analyzed", Path: trickplayTestVideo(t), Fingerprint: "source"}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	dataDir := t.TempDir()
	store, err := featurestore.Open(filepath.Join(dataDir, "analysis.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	server := newBareServer(nil, store, index.Build([]model.Item{item}, nil), 4)
	server.cfg.DataDir = dataDir
	server.analyzeItem(ctx, item.ID)
	value, ok, err := store.Get(ctx, item.ID)
	if err != nil || !ok || !value.Valid() || len(value.FrameTimestampMS) != 8 {
		t.Fatalf("analysis failed: %+v, %v, %v", value, ok, err)
	}
	entry, err := server.itemTrickplayEntry(server.currentExtractor(), item)
	if err != nil {
		t.Fatal(err)
	}
	manifest, err := entry.Read(false)
	if err != nil || bytes.Count(manifest, []byte(entry.SpriteName())) != len(value.FrameTimestampMS) {
		t.Fatalf("background analysis did not warm preview: %v, %s", err, manifest)
	}
	item.ID = "cache-unavailable"
	server.cfg.DataDir = item.Path
	server.index.Store(index.Build([]model.Item{item}, nil))
	server.analyzeItem(ctx, item.ID)
	if value, ok, err := store.Get(ctx, item.ID); err != nil || !ok || !value.Valid() {
		t.Fatalf("analysis should survive a blocked preview cache: %v, %v, %v", value.Status, ok, err)
	}
}
