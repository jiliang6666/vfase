package featurestore

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"vfast/internal/feature"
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
