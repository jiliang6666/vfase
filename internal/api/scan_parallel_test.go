package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"vfast/internal/config"
)

// 全库扫描必须并发处理媒体库：两个库同时处于 running 才算并行。
func TestGlobalScanRunsLibrariesConcurrently(t *testing.T) {
	env := newTestEnv(t)
	for _, id := range []string{"libA", "libB"} {
		root := filepath.Join(t.TempDir(), "media")
		if err := os.MkdirAll(root, 0o755); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 40; i++ {
			name := fmt.Sprintf("%s-%02d.mkv", id, i)
			if err := os.WriteFile(filepath.Join(root, name), []byte("v"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if _, code, reason := env.srv.updateLibrarySettings(config.Library{ID: id, Name: id, Roots: []string{root}}); code != CodeOK {
			t.Fatalf("prepare %s: %d %s", id, code, reason)
		}
	}

	task, code := env.srv.StartScan("")
	if code != CodeOK {
		t.Fatalf("start global scan: %d", code)
	}
	overlapped := false
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		running := 0
		for _, progress := range readLibraryProgress(t, env) {
			if progress.Status == "running" {
				running++
			}
		}
		if running >= 2 {
			overlapped = true
			break
		}
		time.Sleep(2 * time.Millisecond)
	}
	finished := waitTask(t, env, task.ID, "succeeded")
	if !overlapped {
		t.Fatal("libraries were never scanned concurrently")
	}
	if finished.Percent != 100 || finished.Processed != 81 || finished.Total != 81 {
		t.Fatalf("global task progress = %+v", finished)
	}
	progress := readLibraryProgress(t, env)
	for _, id := range []string{"libA", "libB"} {
		if progress[id] != (LibraryScanProgress{TaskID: task.ID, Status: "succeeded", Phase: "done", Processed: 40, Total: 40, Percent: 100}) {
			t.Fatalf("%s progress = %+v", id, progress[id])
		}
	}

	_, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/status", "read-token", "")
	var status struct {
		PlayableItems int `json:"playable_items"`
		Titles        int `json:"titles"`
	}
	if err := json.Unmarshal(body.Data, &status); err != nil {
		t.Fatal(err)
	}
	// 默认媒体库含 1 个条目，两个新库各 40 个。
	if status.PlayableItems != 81 || status.Titles != 81 {
		t.Fatalf("status = %+v", status)
	}
}
