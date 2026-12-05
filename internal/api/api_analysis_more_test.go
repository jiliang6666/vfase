package api

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vfast/internal/catalog"
	"vfast/internal/config"
	"vfast/internal/feature"
	"vfast/internal/featurestore"
	"vfast/internal/index"
	"vfast/internal/model"
)

func newBareServer(store *catalog.Store, analysis *featurestore.Store, ix *index.Index, queueSize int) *Server {
	srv := &Server{
		store:          store,
		analysis:       analysis,
		analysisQueue:  make(chan string, queueSize),
		analysisQueued: make(map[string]struct{}),
		analysisCtx:    context.Background(),
		events:         NewEventHub(),
		tasks:          newTaskRegistry(),
		log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
	if ix != nil {
		srv.index.Store(ix)
	}
	return srv
}

func TestAnalysisStatusDisabledAndError(t *testing.T) {
	cfg := config.Config{Tokens: config.Tokens{Read: "read-token", Admin: "admin-token"}}

	disabled := newBareServer(nil, nil, nil, 4)
	disabled.cfg = cfg
	ts := httptest.NewServer(disabled.Handler())
	t.Cleanup(ts.Close)
	_, body := doRequest(t, http.MethodGet, ts.URL+"/api/v1/analysis/status", "read-token", "")
	if body.Code != 0 || !strings.Contains(string(body.Data), `"enabled":false`) {
		t.Fatalf("disabled status = %d %s", body.Code, body.Data)
	}
	if !strings.Contains(string(body.Data), `"feature_version":1`) {
		t.Fatalf("feature version missing: %s", body.Data)
	}

	broken, err := featurestore.Open(filepath.Join(t.TempDir(), "analysis.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := broken.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	broken.Close()
	failing := newBareServer(nil, broken, nil, 4)
	failing.cfg = cfg
	ts2 := httptest.NewServer(failing.Handler())
	t.Cleanup(ts2.Close)
	resp, body := doRequest(t, http.MethodGet, ts2.URL+"/api/v1/analysis/status", "read-token", "")
	if resp.StatusCode != http.StatusInternalServerError || body.Code != CodeInternal {
		t.Fatalf("broken status = %d/%d", resp.StatusCode, body.Code)
	}

	noIndex := newBareServer(nil, nil, nil, 4)
	noIndex.cfg = cfg
	ts3 := httptest.NewServer(noIndex.Handler())
	t.Cleanup(ts3.Close)
	resp, body = doRequest(t, http.MethodGet, ts3.URL+"/api/v1/items/anything/similar", "read-token", "")
	if resp.StatusCode != http.StatusInternalServerError || body.Code != CodeInternal {
		t.Fatalf("similar without index = %d/%d", resp.StatusCode, body.Code)
	}
}

func TestAnalysisQueueBackfillAndResume(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	snapshot, err := env.store.LoadSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Items) == 0 {
		t.Fatal("no scanned items")
	}
	item := snapshot.Items[0]
	ctx := context.Background()
	ix := env.srv.currentIndex()

	srv := newBareServer(env.store, env.srv.analysis, ix, 1)
	if !srv.pushAnalysis("first") {
		t.Fatal("first push should succeed")
	}
	if srv.pushAnalysis("first") {
		t.Fatal("duplicate queued item should be rejected")
	}
	if srv.pushAnalysis("second") {
		t.Fatal("full queue should reject new item")
	}
	if _, ok := srv.analysisQueued["second"]; ok {
		t.Fatal("rejected item left dirty queue marker")
	}
	<-srv.analysisQueue
	if !srv.pushAnalysis("second") {
		t.Fatal("push after draining queue should succeed")
	}
	srv.analysisMu.Lock()
	clear(srv.analysisQueued)
	srv.analysisMu.Unlock()
	<-srv.analysisQueue

	if queued := srv.enqueueAnalysis([]string{"", "missing"}); queued != 0 {
		t.Fatalf("invalid ids queued = %d", queued)
	}
	if queued := srv.enqueueAnalysis([]string{item.ID}); queued != 1 {
		t.Fatalf("queued = %d", queued)
	}
	if pending, err := srv.analysis.PendingJobs(ctx); err != nil || pending != 1 {
		t.Fatalf("pending = %d err=%v", pending, err)
	}
	if queued := srv.enqueueAnalysis([]string{item.ID}); queued != 0 {
		t.Fatalf("duplicate enqueue = %d", queued)
	}
	<-srv.analysisQueue
	srv.analysisMu.Lock()
	clear(srv.analysisQueued)
	srv.analysisMu.Unlock()

	if err := srv.analysis.DeleteJob(ctx, item.ID); err != nil {
		t.Fatal(err)
	}
	queued, err := srv.StartAnalysisBackfill(ctx)
	if err != nil || queued != 1 {
		t.Fatalf("backfill = %d err=%v", queued, err)
	}
	if !analysisJobExists(t, srv.analysis, item.ID) {
		t.Fatal("backfill did not persist job")
	}
	<-srv.analysisQueue
	srv.analysisMu.Lock()
	clear(srv.analysisQueued)
	srv.analysisMu.Unlock()

	if err := srv.analysis.Save(ctx, feature.Feature{
		ItemID:      item.ID,
		Fingerprint: item.Fingerprint,
		Version:     feature.Version,
		Visual:      []float32{1},
		Status:      "ok",
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.analysis.DeleteJob(ctx, item.ID); err != nil {
		t.Fatal(err)
	}
	queued, err = srv.StartAnalysisBackfill(ctx)
	if err != nil || queued != 0 {
		t.Fatalf("backfill with valid feature = %d err=%v", queued, err)
	}

	if err := srv.analysis.EnqueueJob(ctx, item.ID, item.Fingerprint); err != nil {
		t.Fatal(err)
	}
	if err := srv.ResumeAnalysis(ctx); err != nil {
		t.Fatal(err)
	}
	if len(srv.analysisQueue) != 1 {
		t.Fatalf("resume queue length = %d", len(srv.analysisQueue))
	}

	closedCatalog, err := catalog.Open(filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	closedCatalog.Close()
	brokenCatalog := newBareServer(closedCatalog, env.srv.analysis, ix, 4)
	if _, err := brokenCatalog.StartAnalysisBackfill(ctx); err == nil {
		t.Fatal("closed catalog should fail snapshot load")
	}

	closedAnalysis, err := featurestore.Open(filepath.Join(t.TempDir(), "analysis.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := closedAnalysis.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	closedAnalysis.Close()
	brokenAnalysis := newBareServer(env.store, closedAnalysis, ix, 4)
	if _, err := brokenAnalysis.StartAnalysisBackfill(ctx); err == nil {
		t.Fatal("closed analysis store should fail feature load")
	}
	if queued := brokenAnalysis.enqueueAnalysis([]string{item.ID}); queued != 0 {
		t.Fatalf("closed analysis enqueue = %d", queued)
	}

	disabled := newBareServer(env.store, nil, ix, 4)
	if queued := disabled.enqueueAnalysis([]string{item.ID}); queued != 0 {
		t.Fatalf("disabled enqueue = %d", queued)
	}
	if queued, err := disabled.StartAnalysisBackfill(ctx); err != nil || queued != 0 {
		t.Fatalf("disabled backfill = %d err=%v", queued, err)
	}
	if err := disabled.ResumeAnalysis(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestAnalyzeItemLifecycle(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	snapshot, err := env.store.LoadSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	item := snapshot.Items[0]
	ctx := context.Background()
	srv := env.srv
	ffmpeg, ffprobe := analysisToolScripts(t)
	srv.featureExtract = feature.NewExtractor(feature.Options{
		FFmpeg:         ffmpeg,
		FFprobe:        ffprobe,
		Frames:         2,
		Width:          32,
		Height:         32,
		CommandTimeout: 5 * time.Second,
	})
	events, cancelEvents := srv.events.Subscribe()
	defer cancelEvents()

	if err := srv.analysis.EnqueueJob(ctx, item.ID, item.Fingerprint); err != nil {
		t.Fatal(err)
	}
	srv.analyzeItem(ctx, item.ID)
	value, ok, err := srv.analysis.Get(ctx, item.ID)
	if err != nil || !ok {
		t.Fatalf("feature missing: ok=%v err=%v", ok, err)
	}
	if value.Status != "ok" || value.Fingerprint != item.Fingerprint || len(value.Visual) == 0 {
		t.Fatalf("feature = %+v", value)
	}
	if analysisJobExists(t, srv.analysis, item.ID) {
		t.Fatal("completed job was not deleted")
	}
	if !srv.analysisDirty.Load() {
		t.Fatal("analysis should request index reload")
	}
	waitAnalysisEvent(t, events, "analysis.finished")

	if err := srv.analysis.EnqueueJob(ctx, item.ID, item.Fingerprint); err != nil {
		t.Fatal(err)
	}
	srv.analyzeItem(ctx, item.ID)
	again, ok, err := srv.analysis.Get(ctx, item.ID)
	if err != nil || !ok {
		t.Fatalf("feature missing after skip: ok=%v err=%v", ok, err)
	}
	if again.AnalyzedAt != value.AnalyzedAt {
		t.Fatalf("valid feature was recomputed: %d -> %d", value.AnalyzedAt, again.AnalyzedAt)
	}
	if analysisJobExists(t, srv.analysis, item.ID) {
		t.Fatal("skipped job was not deleted")
	}

	item.Fingerprint = "changed-fingerprint"
	if _, err := env.store.DB().ExecContext(ctx,
		`UPDATE items SET fingerprint = ? WHERE id = ?`, item.Fingerprint, item.ID); err != nil {
		t.Fatal(err)
	}
	if err := srv.ReloadIndex(ctx); err != nil {
		t.Fatal(err)
	}
	// 扫描指纹变化（sidecar 或算法调整）不再让已有特征失效：视频没变就不重跑。
	if err := srv.analysis.EnqueueJob(ctx, item.ID, item.Fingerprint); err != nil {
		t.Fatal(err)
	}
	srv.analyzeItem(ctx, item.ID)
	keptAfterScanChange, ok, err := srv.analysis.Get(ctx, item.ID)
	if err != nil || !ok {
		t.Fatalf("feature missing after scan change: ok=%v err=%v", ok, err)
	}
	if keptAfterScanChange.AnalyzedAt != value.AnalyzedAt {
		t.Fatalf("scan fingerprint change recomputed feature: %d -> %d", value.AnalyzedAt, keptAfterScanChange.AnalyzedAt)
	}
	// 媒体身份变化才让特征失效：视频换了必须重新分析。
	if _, err := env.store.DB().ExecContext(ctx,
		`UPDATE items SET size_bytes = ? WHERE id = ?`, item.SizeBytes+1, item.ID); err != nil {
		t.Fatal(err)
	}
	if err := srv.ReloadIndex(ctx); err != nil {
		t.Fatal(err)
	}
	failingFFmpeg, _ := analysisToolScripts(t)
	srv.featureExtract = feature.NewExtractor(feature.Options{
		FFmpeg:         failingFFmpeg,
		FFprobe:        "/bin/false",
		Frames:         2,
		Width:          32,
		Height:         32,
		CommandTimeout: 5 * time.Second,
	})
	if err := srv.analysis.EnqueueJob(ctx, item.ID, item.Fingerprint); err != nil {
		t.Fatal(err)
	}
	runsBeforeFailure := analysisRunCount(t, srv.analysis)
	srv.analyzeItem(ctx, item.ID)
	waitAnalysisEvent(t, events, "analysis.failed")
	if got := analysisRunCount(t, srv.analysis); got != runsBeforeFailure+1 {
		t.Fatalf("failure records = %d -> %d", runsBeforeFailure, got)
	}
	var attempts int
	var jobStatus string
	if err := srv.analysis.DB().QueryRowContext(ctx,
		`SELECT attempts, status FROM analysis_jobs WHERE item_id = ?`, item.ID).
		Scan(&attempts, &jobStatus); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 || jobStatus != "pending" {
		t.Fatalf("job after failure = %d/%s", attempts, jobStatus)
	}
	kept, ok, err := srv.analysis.Get(ctx, item.ID)
	if err != nil || !ok || kept.Status != "ok" {
		t.Fatalf("failure overwrote valid feature: ok=%v value=%+v err=%v", ok, kept, err)
	}

	runsBefore := analysisRunCount(t, srv.analysis)
	if err := srv.analysis.EnqueueJob(ctx, item.ID, item.Fingerprint); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	srv.analyzeItem(cancelled, item.ID)
	if !analysisJobExists(t, srv.analysis, item.ID) {
		t.Fatal("cancelled analysis should leave retry job")
	}
	if got := analysisRunCount(t, srv.analysis); got != runsBefore {
		t.Fatalf("cancelled analysis recorded failure: %d -> %d", runsBefore, got)
	}

	if err := srv.analysis.EnqueueJob(ctx, "missing", "fp"); err != nil {
		t.Fatal(err)
	}
	srv.analyzeItem(ctx, "missing")
	if analysisJobExists(t, srv.analysis, "missing") {
		t.Fatal("missing item job was not deleted")
	}

	disabled := newBareServer(env.store, nil, srv.currentIndex(), 4)
	disabled.analyzeItem(ctx, item.ID)
}

func TestAnalysisBackfillSkipsWhileWorkerRuns(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	ctx := context.Background()
	snapshot, err := env.store.LoadSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	item := snapshot.Items[0]
	missing := item
	missing.ID = "missing-feature"
	missing.Path = filepath.Join(item.Folder, "missing-feature.mkv")
	missing.Sources = nil
	if err := env.store.UpsertItems(ctx, []model.Item{missing}); err != nil {
		t.Fatal(err)
	}
	if err := env.srv.ReloadIndex(ctx); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "started")
	ffmpeg, ffprobe := slowAnalysisTools(t, marker)
	env.srv.featureExtract = feature.NewExtractor(feature.Options{
		FFmpeg: ffmpeg, FFprobe: ffprobe, Frames: 2, Width: 32, Height: 32,
		CommandTimeout: 5 * time.Second,
	})
	if err := env.srv.analysis.EnqueueJob(ctx, item.ID, item.Fingerprint); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		env.srv.analyzeItem(ctx, item.ID)
	}()
	t.Cleanup(func() { <-done })
	waitFile(t, marker)

	_, response := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/analysis/backfill", "admin-token", "{}")
	if response.Code != CodeOK || !strings.Contains(string(response.Data), `"queued":0`) ||
		!strings.Contains(string(response.Data), `"skipped":"analysis_running"`) {
		t.Fatalf("active analysis backfill = %d %s", response.Code, response.Data)
	}
	result := env.srv.executeSchedule(ctx, "analysis", "test")
	if result.Code != CodeOK || result.Message != "正在分析视频，已跳过本次补跑" {
		t.Fatalf("active scheduled backfill = %+v", result)
	}
	if analysisJobExists(t, env.srv.analysis, missing.ID) {
		t.Fatal("backfill queued another job while analysis was running")
	}

	<-done
	before, found, err := env.srv.analysis.Get(ctx, item.ID)
	if err != nil || !found || !before.Valid() {
		t.Fatalf("completed feature missing: %+v, %v", before, err)
	}
	_, response = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/analysis/backfill", "admin-token", "{}")
	if response.Code != CodeOK || string(response.Data) != `{"queued":1}` {
		t.Fatalf("idle analysis backfill = %d %s", response.Code, response.Data)
	}
	if !analysisJobExists(t, env.srv.analysis, missing.ID) || analysisJobExists(t, env.srv.analysis, item.ID) {
		t.Fatal("idle backfill should queue only the missing feature")
	}
	after, found, err := env.srv.analysis.Get(ctx, item.ID)
	if err != nil || !found || after.AnalyzedAt != before.AnalyzedAt {
		t.Fatalf("backfill changed completed feature: %+v, %v", after, err)
	}
}

func TestDetectExternalAnalysisChanges(t *testing.T) {
	store, err := featurestore.Open(filepath.Join(t.TempDir(), "analysis.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	srv := newBareServer(nil, store, nil, 4)

	srv.detectExternalAnalysisChanges(ctx)
	if srv.analysisDirty.Load() {
		t.Fatal("first observation should only establish baseline")
	}
	if err := store.Save(ctx, feature.Feature{
		ItemID:      "a",
		Fingerprint: "fa",
		Version:     feature.Version,
		Visual:      []float32{1},
		Status:      "ok",
	}); err != nil {
		t.Fatal(err)
	}
	srv.detectExternalAnalysisChanges(ctx)
	if !srv.analysisDirty.Load() {
		t.Fatal("external feature change should request reload")
	}
	srv.analysisDirty.Store(false)
	srv.detectExternalAnalysisChanges(ctx)
	if srv.analysisDirty.Load() {
		t.Fatal("unchanged stats should not request reload")
	}

	srv.analysis = nil
	srv.detectExternalAnalysisChanges(ctx)
	if srv.analysisDirty.Load() {
		t.Fatal("disabled analysis should not request reload")
	}

	broken, err := featurestore.Open(filepath.Join(t.TempDir(), "broken.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := broken.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	broken.Close()
	srv.analysis = broken
	srv.detectExternalAnalysisChanges(ctx)
	if srv.analysisDirty.Load() {
		t.Fatal("stats error should not request reload")
	}
}

func TestAnalyzeItemDiscardsStaleMedia(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	snapshot, err := env.store.LoadSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	item := snapshot.Items[0]
	ctx := context.Background()
	srv := env.srv
	marker := filepath.Join(t.TempDir(), "started")
	ffmpeg, ffprobe := slowAnalysisTools(t, marker)
	srv.featureExtract = feature.NewExtractor(feature.Options{
		FFmpeg:         ffmpeg,
		FFprobe:        ffprobe,
		Frames:         2,
		Width:          32,
		Height:         32,
		CommandTimeout: 10 * time.Second,
	})
	if err := srv.analysis.EnqueueJob(ctx, item.ID, item.Fingerprint); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		srv.analyzeItem(ctx, item.ID)
		close(done)
	}()
	waitFile(t, marker)

	if _, err := env.store.DB().ExecContext(ctx,
		`UPDATE items SET media_mtime_ns = ? WHERE id = ?`, item.MediaMtimeNS+1, item.ID); err != nil {
		t.Fatal(err)
	}
	if err := srv.ReloadIndex(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("stale analysis did not finish")
	}
	if _, ok, err := srv.analysis.Get(ctx, item.ID); err != nil || ok {
		t.Fatalf("stale feature should not be saved: ok=%v err=%v", ok, err)
	}
	if !analysisJobExists(t, srv.analysis, item.ID) {
		t.Fatal("the replacement still needs analysis")
	}
}

// 扫描指纹变化（sidecar 改写或扫描算法调整）不应该把已分析的视频重新入队。
func TestAnalysisBackfillSkipsAlreadyAnalyzedAfterScanChange(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	snapshot, err := env.store.LoadSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	item := snapshot.Items[0]
	ctx := context.Background()
	srv := env.srv
	if err := srv.analysis.Save(ctx, feature.Feature{
		ItemID:           item.ID,
		Fingerprint:      item.Fingerprint,
		MediaFingerprint: feature.MediaFingerprintOf(item),
		Version:          feature.Version,
		Status:           "ok",
		Visual:           []float32{1},
		AnalyzedAt:       time.Now().Unix(),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.DB().ExecContext(ctx,
		`UPDATE items SET fingerprint = ? WHERE id = ?`, "changed-fingerprint", item.ID); err != nil {
		t.Fatal(err)
	}
	if err := srv.ReloadIndex(ctx); err != nil {
		t.Fatal(err)
	}
	queued, err := srv.StartAnalysisBackfill(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if queued != 0 {
		t.Fatalf("backfill queued %d already analyzed items", queued)
	}
	if pending, err := srv.analysis.PendingJobs(ctx); err != nil || pending != 0 {
		t.Fatalf("pending jobs = %d err=%v", pending, err)
	}
	if analyzed := srv.currentIndex().Stats().Analyzed; analyzed != 1 {
		t.Fatalf("analyzed = %d, want 1", analyzed)
	}

	if err := os.WriteFile(item.Path, []byte("other"), 0o644); err != nil {
		t.Fatal(err)
	}
	replacedAt := time.Unix(0, item.MediaMtimeNS).Add(time.Minute)
	if err := os.Chtimes(item.Path, replacedAt, replacedAt); err != nil {
		t.Fatal(err)
	}
	env.scan(t)
	if analyzed := srv.currentIndex().Stats().Analyzed; analyzed != 0 {
		t.Fatalf("analyzed after same-size replacement = %d, want 0", analyzed)
	}
	if queued, err := srv.StartAnalysisBackfill(ctx); err != nil || queued != 1 {
		t.Fatalf("backfill after same-size replacement = %d, %v", queued, err)
	}
}

func TestAnalysisBackfillAdoptsLegacyFeature(t *testing.T) {
	for _, entry := range []string{"reload", "backfill"} {
		t.Run(entry, func(t *testing.T) {
			testAnalysisAdoptsLegacyFeature(t, entry == "reload")
		})
	}
}

func testAnalysisAdoptsLegacyFeature(t *testing.T, reloadFirst bool) {
	t.Helper()
	env := newTestEnv(t)
	env.scan(t)
	snapshot, err := env.store.LoadSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	item := snapshot.Items[0]
	ctx := context.Background()
	srv := env.srv
	if err := srv.analysis.Save(ctx, feature.Feature{
		ItemID:      item.ID,
		Fingerprint: "legacy-fingerprint",
		Version:     feature.Version,
		Status:      "ok",
		Visual:      []float32{1},
		AnalyzedAt:  time.Unix(0, item.MediaMtimeNS).Unix() + 1,
	}); err != nil {
		t.Fatal(err)
	}
	if reloadFirst {
		if err := srv.ReloadIndex(ctx); err != nil {
			t.Fatal(err)
		}
		if analyzed := srv.currentIndex().Stats().Analyzed; analyzed != 1 {
			t.Fatalf("analyzed after reload = %d, want 1", analyzed)
		}
	}
	queued, err := srv.StartAnalysisBackfill(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if queued != 0 {
		t.Fatalf("backfill queued %d adoptable items", queued)
	}
	value, ok, err := srv.analysis.Get(ctx, item.ID)
	if err != nil || !ok {
		t.Fatalf("feature missing: ok=%v err=%v", ok, err)
	}
	if value.Fingerprint != item.Fingerprint {
		t.Fatalf("adopted fingerprint = %q, want %q", value.Fingerprint, item.Fingerprint)
	}
	if value.MediaFingerprint != feature.MediaFingerprintOf(item) {
		t.Fatalf("adopted media fingerprint = %q", value.MediaFingerprint)
	}
	if err := srv.ReloadIndex(ctx); err != nil {
		t.Fatal(err)
	}
	if analyzed := srv.currentIndex().Stats().Analyzed; analyzed != 1 {
		t.Fatalf("analyzed = %d, want 1", analyzed)
	}
}

// 视频在分析之后被替换时不能沿用旧特征，必须重新分析。
func TestAnalysisBackfillRequeuesChangedMedia(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	snapshot, err := env.store.LoadSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	item := snapshot.Items[0]
	ctx := context.Background()
	srv := env.srv
	if err := srv.analysis.Save(ctx, feature.Feature{
		ItemID:      item.ID,
		Fingerprint: "legacy-fingerprint",
		Version:     feature.Version,
		Status:      "ok",
		Visual:      []float32{1},
		AnalyzedAt:  time.Now().Unix() - 3600,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.DB().ExecContext(ctx,
		`UPDATE items SET size_bytes = ? WHERE id = ?`, item.SizeBytes+1, item.ID); err != nil {
		t.Fatal(err)
	}
	if err := srv.ReloadIndex(ctx); err != nil {
		t.Fatal(err)
	}
	queued, err := srv.StartAnalysisBackfill(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if queued != 1 {
		t.Fatalf("backfill queued %d changed media items, want 1", queued)
	}
}

func TestAnalysisWorkersProcessQueuedItem(t *testing.T) {
	dir := t.TempDir()
	store, err := catalog.Open(filepath.Join(dir, "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	item := model.Item{
		ID:          "worker-item",
		LibraryID:   "lib",
		RootPath:    dir,
		Type:        model.TypeMovie,
		Name:        "Worker Item",
		Path:        filepath.Join(dir, "video.mkv"),
		Folder:      dir,
		Fingerprint: "worker-fingerprint",
		UpdatedAt:   1,
	}
	if err := store.UpsertItems(context.Background(), []model.Item{item}); err != nil {
		t.Fatal(err)
	}
	ffmpeg, ffprobe := analysisToolScripts(t)
	cfg := config.Config{
		DataDir: dir,
		Tokens:  config.Tokens{Read: "read-token", Admin: "admin-token"},
		Libraries: []config.Library{
			{ID: "lib", Name: "Lib", Roots: []string{dir}},
		},
		Analysis: config.Analysis{
			AutoNew:        true,
			Workers:        1,
			Frames:         2,
			Width:          32,
			Height:         32,
			FFmpeg:         ffmpeg,
			FFprobe:        ffprobe,
			TimeoutSeconds: 5,
		},
	}
	srv := New(cfg, store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	defer func() {
		srv.Close()
		store.Close()
	}()
	ctx := context.Background()
	if err := srv.ReloadIndex(ctx); err != nil {
		t.Fatal(err)
	}
	if err := srv.analysis.EnqueueJob(ctx, item.ID, item.Fingerprint); err != nil {
		t.Fatal(err)
	}
	if !srv.pushAnalysis(item.ID) {
		t.Fatal("queue push failed")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		value, ok, err := srv.analysis.Get(ctx, item.ID)
		if err != nil {
			t.Fatal(err)
		}
		if ok && value.Status == "ok" && value.Fingerprint == item.Fingerprint {
			if analysisJobExists(t, srv.analysis, item.ID) {
				t.Fatal("worker did not delete completed job")
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("analysis worker did not persist feature")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func analysisToolScripts(t *testing.T) (string, string) {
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
	return ffmpeg, ffprobe
}

func slowAnalysisTools(t *testing.T, marker string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	ffmpeg := filepath.Join(dir, "ffmpeg")
	ffprobe := filepath.Join(dir, "ffprobe")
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
	return ffmpeg, ffprobe
}

func waitFile(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("file %s was not created", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func waitAnalysisEvent(t *testing.T, events <-chan Event, want string) {
	t.Helper()
	deadline := time.After(3 * time.Second)
	for {
		select {
		case event := <-events:
			if event.Type == want {
				return
			}
		case <-deadline:
			t.Fatalf("event %s not published", want)
		}
	}
}

func analysisJobExists(t *testing.T, store *featurestore.Store, itemID string) bool {
	t.Helper()
	var count int
	if err := store.DB().QueryRow(
		`SELECT COUNT(*) FROM analysis_jobs WHERE item_id = ?`, itemID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count > 0
}

func analysisRunCount(t *testing.T, store *featurestore.Store) int {
	t.Helper()
	var count int
	if err := store.DB().QueryRow(`SELECT COUNT(*) FROM analysis_runs`).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}
