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
)

func writeStartupAnalysisConfig(t *testing.T, dataDir string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	content := fmt.Sprintf(`{
  "listen": "127.0.0.1:0",
  "data_dir": %q,
  "tokens": {"read": "r", "admin": "a"},
  "sidecar": {"primary": "nfo", "emit": ["nfo"]},
  "scan": {"workers": 1},
  "analysis": {"backfill_on_start": true, "workers": 1}
}`, dataDir)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func createSQLiteObject(t *testing.T, path, statement string) {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(statement); err != nil {
		db.Close()
		t.Fatal(err)
	}
	db.Close()
}

type startupLog struct {
	bytes.Buffer
	ready chan struct{}
}

func (log *startupLog) Write(data []byte) (int, error) {
	written, err := log.Buffer.Write(data)
	if log.ready != nil && bytes.Contains(data, []byte(`msg="vfast listening"`)) {
		close(log.ready)
		log.ready = nil
	}
	return written, err
}

func runWithCancel(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ready := make(chan struct{})
	out := startupLog{ready: ready}
	var errOut bytes.Buffer
	result := make(chan int, 1)
	go func() {
		result <- run(ctx, args, &out, &errOut)
	}()
	select {
	case code := <-result:
		return code, out.String(), errOut.String()
	case <-ready:
		cancel()
	case <-time.After(10 * time.Second):
		t.Fatal("server did not finish startup")
	}
	select {
	case code := <-result:
		return code, out.String(), errOut.String()
	case <-time.After(3 * time.Second):
		t.Fatal("server did not stop after cancellation")
		return 1, "", ""
	}
}

func TestRunAnalysisStartupPaths(t *testing.T) {
	t.Run("backfill queued", func(t *testing.T) {
		dataDir := t.TempDir()
		configPath := writeStartupAnalysisConfig(t, dataDir)
		code, out, errOut := runWithCancel(t, "-config", configPath)
		if code != 0 {
			t.Fatalf("startup exit = %d stdout=%s stderr=%s", code, out, errOut)
		}
		if !strings.Contains(out, "startup analysis backfill queued") {
			t.Fatalf("backfill output = %q", out)
		}
	})

	t.Run("resume warning", func(t *testing.T) {
		dataDir := t.TempDir()
		createSQLiteObject(t, filepath.Join(dataDir, "analysis.db"),
			`CREATE TABLE analysis_jobs (
  status TEXT NOT NULL, next_attempt_at INTEGER NOT NULL)`)
		configPath := writeStartupAnalysisConfig(t, dataDir)
		code, out, errOut := runWithCancel(t, "-config", configPath)
		if code != 0 {
			t.Fatalf("startup exit = %d stdout=%s stderr=%s", code, out, errOut)
		}
		if !strings.Contains(out, "resume analysis jobs failed") {
			t.Fatalf("resume warning missing: %q", out)
		}
		if !strings.Contains(out, "startup analysis backfill queued") {
			t.Fatalf("backfill log missing: %q", out)
		}
	})

	t.Run("backfill warning", func(t *testing.T) {
		dataDir := t.TempDir()
		createSQLiteObject(t, filepath.Join(dataDir, "analysis.db"),
			`CREATE TABLE item_features (
  item_id TEXT PRIMARY KEY, source_fingerprint TEXT NOT NULL,
  feature_version INTEGER NOT NULL, duration_ms INTEGER NOT NULL DEFAULT 0,
  frame_ts_ms BLOB, frame_phash BLOB, visual BLOB, rhythm BLOB,
  status TEXT NOT NULL, error TEXT, analyzed_at INTEGER NOT NULL)`)
		configPath := writeStartupAnalysisConfig(t, dataDir)
		code, out, errOut := runWithCancel(t, "-config", configPath)
		if code != 0 {
			t.Fatalf("startup exit = %d stdout=%s stderr=%s", code, out, errOut)
		}
		if !strings.Contains(out, "startup analysis backfill failed") {
			t.Fatalf("backfill warning missing: %q", out)
		}
	})
}
