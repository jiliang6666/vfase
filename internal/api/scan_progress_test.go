package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vfast/internal/config"
)

func readLibraryProgress(t *testing.T, env *testEnv) map[string]LibraryScanProgress {
	t.Helper()
	response, envelope := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/library-settings", "admin-token", "")
	defer response.Body.Close()
	var body struct {
		Progress map[string]LibraryScanProgress `json:"scan_progress"`
	}
	if err := json.Unmarshal(envelope.Data, &body); err != nil || response.StatusCode != http.StatusOK ||
		envelope.Code != CodeOK || body.Progress == nil {
		t.Fatalf("library progress: %d, %+v, %v", response.StatusCode, envelope, err)
	}
	return body.Progress
}

func TestLibraryScanProgressReportsIndexFailure(t *testing.T) {
	env := newTestEnv(t)
	for _, id := range []string{"lib", "empty"} {
		if _, code, reason := env.srv.updateLibrarySettings(config.Library{
			ID: id, Name: id, Roots: []string{t.TempDir()},
		}); code != CodeOK {
			t.Fatalf("prepare %s: %d, %s", id, code, reason)
		}
	}
	if _, err := env.store.DB().ExecContext(t.Context(), "DROP TABLE people"); err != nil {
		t.Fatal(err)
	}
	task, code := env.srv.StartScan("")
	if code != CodeOK {
		t.Fatalf("start global scan: %d", code)
	}
	failed := waitTask(t, env, task.ID, "failed")
	if !strings.Contains(failed.Error, "load snapshot: query people") {
		t.Fatalf("expected index reload failure, got %+v", failed)
	}
	progress := readLibraryProgress(t, env)
	for _, id := range []string{"lib", "empty"} {
		if got := progress[id]; got != (LibraryScanProgress{TaskID: task.ID, Status: "failed", Phase: "done", Percent: 99, Error: failed.Error}) {
			t.Fatalf("%s reported success without an updated index: %+v", id, got)
		}
	}
}

func TestFailedScanReloadsCommittedBatches(t *testing.T) {
	env := newTestEnv(t)
	for i := 0; i < 120; i++ {
		folder := filepath.Join(env.root, fmt.Sprintf("PARTIAL-%03d", i))
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, fmt.Sprintf("PARTIAL-%03d.mkv", i)), []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := env.store.DB().ExecContext(t.Context(), `
CREATE TRIGGER inject_partial_scan_failure
BEFORE INSERT ON items
WHEN (SELECT COUNT(*) FROM items) >= 100
BEGIN
  SELECT RAISE(ABORT, 'injected partial scan failure');
END`); err != nil {
		t.Fatal(err)
	}
	task, code := env.srv.StartScan("lib")
	if code != CodeOK {
		t.Fatalf("start scan: %d", code)
	}
	waitTask(t, env, task.ID, "failed")
	var committed int
	if err := env.store.DB().QueryRowContext(t.Context(), `SELECT COUNT(*) FROM items`).Scan(&committed); err != nil {
		t.Fatal(err)
	}
	if committed == 0 || committed >= 121 {
		t.Fatalf("expected a partially committed catalog, got %d", committed)
	}
	if indexed := env.srv.currentIndex().Stats().Items; indexed != committed {
		t.Fatalf("indexed items = %d, committed = %d", indexed, committed)
	}
}

func TestLibraryScanProgressTracksGlobalAndSingleScans(t *testing.T) {
	env := newTestEnv(t)
	emptyRoot, pausedRoot := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(emptyRoot, "second.mp4"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	disabled := false
	for _, library := range []config.Library{
		{ID: "empty", Name: "Empty", Roots: []string{emptyRoot}},
		{ID: "paused", Name: "Paused", Roots: []string{pausedRoot}, Enabled: &disabled},
	} {
		if _, code, reason := env.srv.updateLibrarySettings(library); code != CodeOK {
			t.Fatalf("prepare %s: %d, %s", library.ID, code, reason)
		}
	}
	if progress := readLibraryProgress(t, env); len(progress) != 0 {
		t.Fatalf("unscanned progress: %+v", progress)
	}

	writer, err := env.store.DB().Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	task, code := env.srv.StartScan("")
	if code != CodeOK {
		t.Fatalf("start global scan: %d", code)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		progress := readLibraryProgress(t, env)
		first, next := progress["lib"], progress["empty"]
		if len(progress) != 2 || first.TaskID != task.ID || next.TaskID != task.ID {
			t.Fatalf("global snapshot: %+v", progress)
		}
		if first.Processed == 1 && next.Processed == 1 &&
			first.Percent >= 90 && first.Percent <= 100 && next.Percent >= 90 && next.Percent <= 100 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("running snapshot: %+v", progress)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	finished := waitTask(t, env, task.ID, "succeeded")
	if finished.Percent != 100 || finished.Processed != 2 || finished.Total != 2 || finished.LibraryID != "" {
		t.Fatalf("global task progress: %+v", finished)
	}
	completed := readLibraryProgress(t, env)
	if completed["lib"] != (LibraryScanProgress{TaskID: task.ID, Status: "succeeded", Phase: "done", Processed: 1, Total: 1, Percent: 100}) ||
		completed["empty"] != (LibraryScanProgress{TaskID: task.ID, Status: "succeeded", Phase: "done", Processed: 1, Total: 1, Percent: 100}) {
		t.Fatalf("completed snapshot: %+v", completed)
	}

	single, code := env.srv.StartScan("empty")
	if code != CodeOK {
		t.Fatalf("start single scan: %d", code)
	}
	waitTask(t, env, single.ID, "succeeded")
	progress := readLibraryProgress(t, env)
	if progress["lib"] != completed["lib"] ||
		progress["empty"] != (LibraryScanProgress{TaskID: single.ID, Status: "succeeded", Phase: "done", Processed: 1, Total: 1, Percent: 100}) {
		t.Fatalf("single scan snapshot: %+v", progress)
	}

	if _, code, reason := env.srv.updateLibrarySettings(config.Library{ID: "empty", Name: "Renamed", Roots: []string{emptyRoot}}); code != CodeOK {
		t.Fatalf("rename library: %d, %s", code, reason)
	}
	if current := readLibraryProgress(t, env)["empty"]; current != progress["empty"] {
		t.Fatalf("rename cleared progress: %+v", current)
	}
	if _, code, reason := env.srv.updateLibrarySettings(config.Library{ID: "empty", Name: "Renamed", Roots: []string{t.TempDir()}}); code != CodeOK {
		t.Fatalf("change library root: %d, %s", code, reason)
	}
	if _, exists := readLibraryProgress(t, env)["empty"]; exists {
		t.Fatal("root change retained stale progress")
	}
	if _, _, code, reason := env.srv.deleteLibrarySettings(context.Background(), "lib"); code != CodeOK {
		t.Fatalf("delete library: %d, %s", code, reason)
	}
	if _, code, reason := env.srv.updateLibrarySettings(config.Library{ID: "lib", Name: "Recreated", Roots: []string{env.root}}); code != CodeOK {
		t.Fatalf("recreate library: %d, %s", code, reason)
	}
	if progress := readLibraryProgress(t, env); len(progress) != 0 {
		t.Fatalf("recreated library retained stale progress: %+v", progress)
	}
}

func TestLibraryScanProgressContinuesWhenOneLibraryFails(t *testing.T) {
	env := newTestEnv(t)
	for _, library := range []config.Library{
		{ID: "broken", Name: "Broken", Roots: []string{filepath.Join(t.TempDir(), "missing")}},
		{ID: "later", Name: "Later", Roots: []string{t.TempDir()}},
	} {
		if _, code, reason := env.srv.updateLibrarySettings(library); code != CodeOK {
			t.Fatalf("prepare %s: %d, %s", library.ID, code, reason)
		}
	}
	task, code := env.srv.StartScan("")
	if code != CodeOK {
		t.Fatalf("start global scan: %d", code)
	}
	failed := waitTask(t, env, task.ID, "failed")
	progress := readLibraryProgress(t, env)
	if progress["lib"] != (LibraryScanProgress{TaskID: task.ID, Status: "succeeded", Phase: "done", Processed: 1, Total: 1, Percent: 100}) ||
		progress["broken"] != (LibraryScanProgress{TaskID: task.ID, Status: "failed", Phase: "done", Error: failed.Error}) ||
		progress["later"] != (LibraryScanProgress{TaskID: task.ID, Status: "succeeded", Phase: "done", Percent: 100}) ||
		failed.Percent <= 0 || failed.Percent >= 100 || failed.Error == "" {
		t.Fatalf("failed snapshot: task=%+v progress=%+v", failed, progress)
	}
	if env.srv.currentIndex().Stats().Items != 1 {
		t.Fatal("successful library was not indexed")
	}
	if err := os.Mkdir(env.srv.currentLibraries()[1].Roots[0], 0o755); err != nil {
		t.Fatal(err)
	}
	retry, code := env.srv.StartScan("")
	if code != CodeOK {
		t.Fatalf("retry global scan: %d", code)
	}
	waitTask(t, env, retry.ID, "succeeded")
	for id, snapshot := range readLibraryProgress(t, env) {
		if snapshot.TaskID != retry.ID || snapshot.Status != "succeeded" || snapshot.Error != "" {
			t.Fatalf("retry %s: %+v", id, snapshot)
		}
	}
}
