package featurestore

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"vfast/internal/feature"
	"vfast/internal/model"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	store, err := Open(filepath.Join(t.TempDir(), "analysis.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return store
}

func sampleFeature(id string) feature.Feature {
	return feature.Feature{
		ItemID:           id,
		Fingerprint:      "fp-" + id,
		Version:          feature.Version,
		DurationMS:       600_000,
		FrameTimestampMS: []int64{1000, 2000},
		FramePHash:       []uint64{0xffffffffffffffff, 0xaaaaaaaaaaaaaaaa},
		Visual:           []float32{0.1, 0.2, 0.3},
		Rhythm:           []float32{0.4, 0.5},
		Audio:            []float32{0.6, 0.7},
		Status:           "ok",
		AnalyzedAt:       100,
	}
}

func TestMigrateAndFeatureRoundTrip(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	value := sampleFeature("a")
	if err := store.Save(ctx, value); err != nil {
		t.Fatal(err)
	}
	all, err := store.LoadAll(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 {
		t.Fatalf("features = %+v", all)
	}
	got := all[0]
	if got.ItemID != "a" || got.Fingerprint != "fp-a" || got.Version != feature.Version ||
		got.DurationMS != 600_000 || len(got.FrameTimestampMS) != 2 ||
		len(got.FramePHash) != 2 || len(got.Visual) != 3 || len(got.Rhythm) != 2 ||
		len(got.Audio) != 2 || got.Status != "ok" {
		t.Fatalf("roundtrip = %+v", got)
	}
	one, ok, err := store.Get(ctx, "a")
	if err != nil || !ok || one.ItemID != "a" {
		t.Fatalf("get = %+v %v %v", one, ok, err)
	}
	if _, ok, err := store.Get(ctx, "missing"); err != nil || ok {
		t.Fatalf("missing get = %v %v", ok, err)
	}

	stats, err := store.Stats(ctx)
	if err != nil || stats.Total != 1 || stats.OK != 1 {
		t.Fatalf("stats = %+v %v", stats, err)
	}
}

func TestJobsAndFailures(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	if err := store.EnqueueJob(ctx, "a", "fp-a"); err != nil {
		t.Fatal(err)
	}
	if pending, err := store.PendingJobs(ctx); err != nil || pending != 1 {
		t.Fatalf("pending = %d %v", pending, err)
	}
	jobs, err := store.DueJobs(ctx, 10)
	if err != nil || len(jobs) != 1 || jobs[0].ItemID != "a" {
		t.Fatalf("due jobs = %+v %v", jobs, err)
	}
	for i := 0; i < 3; i++ {
		if err := store.FailJob(ctx, "a", nil); err != nil {
			t.Fatal(err)
		}
	}
	if pending, err := store.PendingJobs(ctx); err != nil || pending != 0 {
		t.Fatalf("pending after failures = %d %v", pending, err)
	}
	if jobs, err := store.DueJobs(ctx, 10); err != nil || len(jobs) != 0 {
		t.Fatalf("failed job should not be due: %+v %v", jobs, err)
	}

	if err := store.SaveFailed(ctx, "b", "fp-b", time.Now().Unix(), context.Canceled); err != nil {
		t.Fatal(err)
	}
	stats, err := store.Stats(ctx)
	if err != nil || stats.Failed != 1 {
		t.Fatalf("failed stats = %+v %v", stats, err)
	}
}

func TestBackfillPreservesPendingRetries(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	jobs := []Job{{ItemID: "video", Fingerprint: "original"}}
	if ids, err := store.EnqueueBackfill(ctx, jobs, false); err != nil || len(ids) != 1 {
		t.Fatalf("new backfill jobs = %v, %v", ids, err)
	}
	if err := store.FailJob(ctx, "video", context.DeadlineExceeded); err != nil {
		t.Fatal(err)
	}
	if ids, err := store.EnqueueBackfill(ctx, jobs, true); err != nil || len(ids) != 0 {
		t.Fatalf("pending retry was reset = %v, %v", ids, err)
	}
	if due, err := store.DueJobs(ctx, 1); err != nil || len(due) != 0 {
		t.Fatalf("pending backoff = %v, %v", due, err)
	}
	for range 2 {
		if err := store.FailJob(ctx, "video", context.DeadlineExceeded); err != nil {
			t.Fatal(err)
		}
	}
	if ids, err := store.EnqueueBackfill(ctx, jobs, false); err != nil || len(ids) != 0 {
		t.Fatalf("schedule retried a failed job = %v, %v", ids, err)
	}
	if ids, err := store.EnqueueBackfill(ctx, jobs, true); err != nil || len(ids) != 1 {
		t.Fatalf("manual retry = %v, %v", ids, err)
	}
	jobs[0].Fingerprint = "replacement"
	if ids, err := store.EnqueueBackfill(ctx, jobs, false); err != nil || len(ids) != 1 {
		t.Fatalf("changed fingerprint = %v, %v", ids, err)
	}
	if due, err := store.DueJobs(ctx, 1); err != nil || len(due) != 1 || due[0].Fingerprint != "replacement" {
		t.Fatalf("replacement due = %v, %v", due, err)
	}
}

func TestAnalysisLockSharedByStoreHandles(t *testing.T) {
	store := newStore(t)
	other, err := Open(filepath.Join(filepath.Dir(store.lockPath), "analysis.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()

	worker, err := store.TryAnalysisLock(false)
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Close()
	secondWorker, err := other.TryAnalysisLock(false)
	if err != nil {
		t.Fatal(err)
	}
	defer secondWorker.Close()
	if err := worker.Close(); err != nil {
		t.Fatal(err)
	}
	if lock, err := store.TryAnalysisLock(true); !errors.Is(err, ErrAnalysisRunning) || lock != nil {
		if lock != nil {
			lock.Close()
		}
		t.Fatalf("backfill acquired a lock while another worker was active: %v", err)
	}
	if err := secondWorker.Close(); err != nil {
		t.Fatal(err)
	}
	backfill, err := store.TryAnalysisLock(true)
	if err != nil {
		t.Fatal(err)
	}
	defer backfill.Close()
	if lock, err := other.TryAnalysisLock(false); !errors.Is(err, ErrAnalysisRunning) || lock != nil {
		if lock != nil {
			lock.Close()
		}
		t.Fatalf("worker acquired a lock during backfill: %v", err)
	}

	invalid := &Store{lockPath: filepath.Join(t.TempDir(), "missing", "analysis.db.lock")}
	if lock, err := invalid.TryAnalysisLock(true); !errors.Is(err, os.ErrNotExist) || lock != nil {
		t.Fatalf("missing lock directory error = %v", err)
	}
}

func TestBackfillWriteFailureRollsBackBatch(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	if _, err := store.DB().Exec(`CREATE TRIGGER reject_job BEFORE INSERT ON analysis_jobs
WHEN NEW.item_id = 'rejected' BEGIN SELECT RAISE(ABORT, 'rejected job'); END`); err != nil {
		t.Fatal(err)
	}
	jobs := []Job{{ItemID: "accepted"}, {ItemID: "rejected"}}
	if ids, err := store.EnqueueBackfill(ctx, jobs, false); err == nil || len(ids) != 0 {
		t.Fatalf("partial backfill = %v, %v", ids, err)
	}
	if count, err := store.PendingJobs(ctx); err != nil || count != 0 {
		t.Fatalf("rolled back jobs = %d, %v", count, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := store.EnqueueBackfill(cancelled, jobs, false); err == nil {
		t.Fatal("cancelled backfill succeeded")
	}
	if _, err := store.DB().Exec(`DROP TABLE analysis_jobs`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.EnqueueBackfill(ctx, jobs, false); err == nil {
		t.Fatal("backfill succeeded without a jobs table")
	}
}

func TestDeleteAndClosedStore(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	if err := store.Save(ctx, sampleFeature("a")); err != nil {
		t.Fatal(err)
	}
	if err := store.EnqueueJob(ctx, "a", "fp-a"); err != nil {
		t.Fatal(err)
	}
	if err := store.Delete(ctx, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	if all, err := store.LoadAll(ctx); err != nil || len(all) != 0 {
		t.Fatalf("features after delete = %+v %v", all, err)
	}
	if err := store.Delete(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadAll(ctx); err == nil {
		t.Fatal("closed store should fail")
	}
	if err := store.Save(ctx, sampleFeature("b")); err == nil {
		t.Fatal("closed store save should fail")
	}
}

func TestOpenAndValidationErrors(t *testing.T) {
	if _, err := Open(t.TempDir()); err == nil {
		t.Fatal("opening a directory as database should fail")
	}
	store := newStore(t)
	ctx := context.Background()
	if store.DB() == nil {
		t.Fatal("DB returned nil")
	}
	if err := store.Save(ctx, feature.Feature{}); err == nil {
		t.Fatal("empty item id should fail")
	}
	if err := store.EnqueueJob(ctx, "", "fp"); err == nil {
		t.Fatal("empty job item id should fail")
	}
}

func TestClosedStoreErrors(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	store.Close()
	checks := map[string]error{
		"migrate":     store.Migrate(ctx),
		"save":        store.Save(ctx, sampleFeature("a")),
		"save failed": store.SaveFailed(ctx, "a", "fp", 1, nil),
		"enqueue":     store.EnqueueJob(ctx, "a", "fp"),
		"delete job":  store.DeleteJob(ctx, "a"),
		"fail job":    store.FailJob(ctx, "a", nil),
	}
	for name, err := range checks {
		if err == nil {
			t.Fatalf("%s on closed store should fail", name)
		}
	}
	if _, err := store.DueJobs(ctx, 10); err == nil {
		t.Fatal("due jobs on closed store should fail")
	}
	if _, err := store.PendingJobs(ctx); err == nil {
		t.Fatal("pending jobs on closed store should fail")
	}
	if _, err := store.LoadAll(ctx); err == nil {
		t.Fatal("load all on closed store should fail")
	}
	if _, _, err := store.Get(ctx, "a"); err == nil {
		t.Fatal("get on closed store should fail")
	}
	if err := store.Delete(ctx, []string{"a"}); err == nil {
		t.Fatal("delete on closed store should fail")
	}
	if _, err := store.Stats(ctx); err == nil {
		t.Fatal("stats on closed store should fail")
	}
}

func TestEncodeDecodeShortInputs(t *testing.T) {
	if encodeInt64s(nil) != nil || encodeUint64s(nil) != nil || encodeFloat32s(nil) != nil {
		t.Fatal("empty encoders should return nil")
	}
	if decodeInt64s(nil) != nil || decodeInt64s([]byte{1, 2, 3, 4}) != nil {
		t.Fatal("short int64 blob should decode to nil")
	}
	if decodeUint64s(nil) != nil || decodeUint64s([]byte{1, 2, 3, 4}) != nil {
		t.Fatal("short uint64 blob should decode to nil")
	}
	if decodeFloat32s(nil) != nil || decodeFloat32s([]byte{1, 2}) != nil {
		t.Fatal("short float32 blob should decode to nil")
	}
}

func TestMediaFingerprintRoundTrip(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	value := sampleFeature("a")
	value.MediaFingerprint = "media-a"
	if err := store.Save(ctx, value); err != nil {
		t.Fatal(err)
	}
	stored, ok, err := store.Get(ctx, "a")
	if err != nil || !ok {
		t.Fatalf("feature missing: ok=%v err=%v", ok, err)
	}
	if stored.MediaFingerprint != "media-a" {
		t.Fatalf("media fingerprint = %q", stored.MediaFingerprint)
	}
}

func TestAdoptLegacyKeepsUnchangedMedia(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "movie.mkv")
	if err := os.WriteFile(path, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	item := model.Item{ID: "a", Path: path, SizeBytes: info.Size(), Fingerprint: "scan-2"}
	legacy := sampleFeature("a")
	legacy.Fingerprint = "scan-1"
	legacy.MediaFingerprint = ""
	legacy.AnalyzedAt = info.ModTime().Unix() + 1
	if err := store.Save(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	adopted, err := store.AdoptLegacy(ctx, item, legacy)
	if err != nil || adopted == "" {
		t.Fatalf("adopt legacy = %q err=%v", adopted, err)
	}
	if repeated, err := store.AdoptLegacy(ctx, item, legacy); err != nil || repeated != "" {
		t.Fatalf("stale adoption = %q err=%v", repeated, err)
	}
	stored, _, err := store.Get(ctx, "a")
	if err != nil {
		t.Fatal(err)
	}
	if stored.Fingerprint != "scan-2" || stored.MediaFingerprint != feature.MediaFingerprintOf(item) ||
		stored.AnalyzedAt != legacy.AnalyzedAt {
		t.Fatalf("adopted feature = %+v", stored)
	}
	changed := legacy
	changed.AnalyzedAt = info.ModTime().Unix() - 10
	adopted, err = store.AdoptLegacy(ctx, item, changed)
	if err != nil || adopted != "" {
		t.Fatalf("adopt changed media = %q err=%v", adopted, err)
	}
	missing := item
	missing.Path = filepath.Join(t.TempDir(), "gone.mkv")
	adopted, err = store.AdoptLegacy(ctx, missing, legacy)
	if err != nil || adopted != "" {
		t.Fatalf("adopt missing media = %q err=%v", adopted, err)
	}
}

func TestMigrateAddsMediaFingerprintColumn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "analysis.db")
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE item_features (
  item_id TEXT PRIMARY KEY, source_fingerprint TEXT NOT NULL, feature_version INTEGER NOT NULL,
  duration_ms INTEGER NOT NULL DEFAULT 0, frame_ts_ms BLOB, frame_phash BLOB, visual BLOB,
  rhythm BLOB, audio BLOB, status TEXT NOT NULL, error TEXT, analyzed_at INTEGER NOT NULL);
INSERT INTO item_features (item_id, source_fingerprint, feature_version, visual, status, error, analyzed_at)
VALUES ('legacy', 'old-scan', ?, X'0000803F', 'ok', '', 100)`, feature.Version); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := store.Save(context.Background(), sampleFeature("a")); err != nil {
		t.Fatal(err)
	}
	value, ok, err := store.Get(context.Background(), "legacy")
	if err != nil || !ok || !value.Valid() || value.Fingerprint != "old-scan" ||
		value.MediaFingerprint != "" || value.AnalyzedAt != 100 {
		t.Fatalf("legacy feature after migration = %+v, %v, %v", value, ok, err)
	}
}

func TestAdoptErrorPreservesExistingFeature(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	if err := store.Save(ctx, feature.Feature{}); err == nil {
		t.Fatal("saving a feature without item id should fail")
	}
	value := sampleFeature("a")
	value.Status = ""
	value.AnalyzedAt = 0
	if err := store.Save(ctx, value); err != nil {
		t.Fatal(err)
	}
	stored, ok, err := store.Get(ctx, "a")
	if err != nil || !ok {
		t.Fatalf("feature missing: ok=%v err=%v", ok, err)
	}
	if stored.Status != "ok" || stored.AnalyzedAt == 0 {
		t.Fatalf("saved feature = %+v", stored)
	}

	path := filepath.Join(t.TempDir(), "movie.mkv")
	if err := os.WriteFile(path, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, info.ModTime(), time.Unix(stored.AnalyzedAt-10, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`CREATE TRIGGER block_adoption BEFORE UPDATE ON item_features
BEGIN SELECT RAISE(ABORT, 'blocked'); END;`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.AdoptLegacy(ctx, model.Item{ID: "a", Path: path, SizeBytes: info.Size(), Fingerprint: "fp"}, stored); err == nil {
		t.Fatal("blocked adoption should fail")
	}
	after, ok, err := store.Get(ctx, "a")
	if err != nil || !ok || after.Fingerprint != stored.Fingerprint || after.MediaFingerprint != "" {
		t.Fatalf("failed adoption changed the feature: %+v, %v, %v", after, ok, err)
	}
}
