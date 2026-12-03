package userstore

import (
	"context"
	"testing"
)

func TestTaskRunHistoryLifecycleAndFilters(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	first, err := store.RecordTaskStart(ctx, "scan", "manual")
	if err != nil || first == 0 {
		t.Fatalf("record first task = %d, %v", first, err)
	}
	second, err := store.RecordTaskStart(ctx, "analysis", "schedule")
	if err != nil || second == 0 || second == first {
		t.Fatalf("record second task = %d, %v", second, err)
	}
	if err := store.FinishTaskRun(ctx, first, "succeeded", "done"); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishTaskRun(ctx, 0, "ignored", ""); err != nil {
		t.Fatalf("finish zero id should be a no-op: %v", err)
	}
	all, err := store.TaskRuns(ctx, "", 1)
	if err != nil || len(all) != 1 || all[0].ID != second || all[0].Status != "running" {
		t.Fatalf("limited task runs = %+v, %v", all, err)
	}
	scanRuns, err := store.TaskRuns(ctx, "scan", 20)
	if err != nil || len(scanRuns) != 1 || scanRuns[0].Status != "succeeded" ||
		scanRuns[0].Message != "done" || scanRuns[0].FinishedAt == 0 {
		t.Fatalf("scan runs = %+v, %v", scanRuns, err)
	}
	none, err := store.TaskRuns(ctx, "missing", 0)
	if err != nil || len(none) != 0 {
		t.Fatalf("missing task runs = %+v, %v", none, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RecordTaskStart(ctx, "scan", "manual"); err == nil {
		t.Fatal("closed store should reject task start")
	}
	if err := store.FinishTaskRun(ctx, first, "failed", ""); err == nil {
		t.Fatal("closed store should reject task finish")
	}
	if _, err := store.TaskRuns(ctx, "", 20); err == nil {
		t.Fatal("closed store should reject task list")
	}
}
