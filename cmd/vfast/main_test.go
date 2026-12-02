package main

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"vfast/internal/api"
	"vfast/internal/catalog"

	_ "modernc.org/sqlite"
)

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(data)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func writeServerConfig(t *testing.T, dataDir, mediaRoot string, scanOnStart bool) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	content := fmt.Sprintf(`{
  "listen": "127.0.0.1:0",
  "data_dir": %q,
  "scan_on_start": %t,
  "tokens": {"read": "r", "admin": "a"},
  "libraries": [{"id": "lib", "name": "Lib", "roots": [%q]}],
  "sidecar": {"primary": "nfo", "emit": ["nfo"]},
  "scan": {"workers": 1}
}`, dataDir, scanOnStart, mediaRoot)
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func setupServerDirs(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "media")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	dataDir := filepath.Join(dir, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dataDir, root
}

func TestRunVersionAndBadFlag(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"-version"}, &out, &errOut); code != 0 {
		t.Fatalf("version exit = %d", code)
	}
	if strings.TrimSpace(out.String()) != api.Version {
		t.Fatalf("version output = %q", out.String())
	}

	out.Reset()
	errOut.Reset()
	if code := run(context.Background(), []string{"-no-such-flag"}, &out, &errOut); code != 2 {
		t.Fatalf("bad flag exit = %d", code)
	}
	if !strings.Contains(errOut.String(), "flag provided but not defined") {
		t.Fatalf("bad flag stderr = %q", errOut.String())
	}
}

func TestRunConfigFailures(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"-config", filepath.Join(t.TempDir(), "missing.json")}, &out, &errOut); code != 1 {
		t.Fatalf("missing config exit = %d", code)
	}
	if !strings.Contains(out.String(), "load config failed") {
		t.Fatalf("missing config output = %q", out.String())
	}

	bad := filepath.Join(t.TempDir(), "bad.json")
	if err := os.WriteFile(bad, []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	if code := run(context.Background(), []string{"-config", bad}, &out, &errOut); code != 1 {
		t.Fatalf("bad config exit = %d", code)
	}

	invalid := filepath.Join(t.TempDir(), "invalid.json")
	if err := os.WriteFile(invalid, []byte(`{"tokens":{}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errOut.Reset()
	if code := run(context.Background(), []string{"-config", invalid}, &out, &errOut); code != 1 {
		t.Fatalf("invalid config exit = %d", code)
	}
}

func TestRunDataDirIsFile(t *testing.T) {
	dir := t.TempDir()
	dataFile := filepath.Join(dir, "data-file")
	if err := os.WriteFile(dataFile, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	configPath := writeServerConfig(t, dataFile, dir, false)
	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"-config", configPath}, &out, &errOut); code != 1 {
		t.Fatalf("data dir file exit = %d", code)
	}
	if !strings.Contains(out.String(), "create data dir failed") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestRunCatalogFailure(t *testing.T) {
	dataDir, root := setupServerDirs(t)
	if err := os.MkdirAll(filepath.Join(dataDir, "catalog.db"), 0o755); err != nil {
		t.Fatal(err)
	}
	configPath := writeServerConfig(t, dataDir, root, false)
	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"-config", configPath}, &out, &errOut); code != 1 {
		t.Fatalf("catalog failure exit = %d", code)
	}
	if !strings.Contains(out.String(), "catalog failed") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestRunMigrateAndIndexFailures(t *testing.T) {
	dataDir, root := setupServerDirs(t)
	dbPath := filepath.Join(dataDir, "catalog.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE VIEW items AS SELECT 1 AS id`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	configPath := writeServerConfig(t, dataDir, root, false)
	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"-config", configPath}, &out, &errOut); code != 1 {
		t.Fatalf("migrate failure exit = %d", code)
	}
	if !strings.Contains(out.String(), "migrate catalog failed") {
		t.Fatalf("output = %q", out.String())
	}

	dataDir2, root2 := setupServerDirs(t)
	store, err := catalog.Open(filepath.Join(dataDir2, "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`INSERT INTO items
(id, library_id, root_path, type, name, path, folder, fingerprint, updated_at)
VALUES ('x','lib','/r','Movie','x','/r/x','/r','fp','not-an-int')`); err != nil {
		t.Fatal(err)
	}
	store.Close()
	configPath2 := writeServerConfig(t, dataDir2, root2, false)
	out.Reset()
	errOut.Reset()
	if code := run(context.Background(), []string{"-config", configPath2}, &out, &errOut); code != 1 {
		t.Fatalf("index failure exit = %d", code)
	}
	if !strings.Contains(out.String(), "load index failed") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestRunGracefulShutdown(t *testing.T) {
	dataDir, root := setupServerDirs(t)
	configPath := writeServerConfig(t, dataDir, root, false)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(80 * time.Millisecond)
		cancel()
	}()
	var out, errOut lockedBuffer
	if code := run(ctx, []string{"-config", configPath, "-log-level", "debug"}, &out, &errOut); code != 0 {
		t.Fatalf("graceful exit = %d, stderr=%s", code, errOut.String())
	}
	output := out.String()
	if !strings.Contains(output, "vfast listening") || !strings.Contains(output, "shutting down") {
		t.Fatalf("output = %q", output)
	}
}

func TestRunListenConflict(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	dataDir, root := setupServerDirs(t)
	configPath := writeServerConfig(t, dataDir, root, false)
	var out, errOut bytes.Buffer
	code := run(context.Background(), []string{"-config", configPath, "-listen", listener.Addr().String()}, &out, &errOut)
	if code != 1 {
		t.Fatalf("listen conflict exit = %d", code)
	}
	if !strings.Contains(out.String(), "http server failed") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestRunScanOnStart(t *testing.T) {
	dataDir, root := setupServerDirs(t)
	configPath := writeServerConfig(t, dataDir, root, true)
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(250 * time.Millisecond)
		cancel()
	}()
	var out, errOut bytes.Buffer
	if code := run(ctx, []string{"-config", configPath}, &out, &errOut); code != 0 {
		t.Fatalf("scan-on-start exit = %d, stderr=%s", code, errOut.String())
	}
	if !strings.Contains(out.String(), "startup scan scheduled") {
		t.Fatalf("output = %q", out.String())
	}
}

func TestRunAnalyzeDispatch(t *testing.T) {
	dataDir, root := setupServerDirs(t)
	configPath := writeServerConfig(t, dataDir, root, false)
	var out, errOut bytes.Buffer
	if code := run(context.Background(), []string{"analyze", "-config", configPath}, &out, &errOut); code != 0 {
		t.Fatalf("analyze exit = %d, stderr=%s stdout=%s", code, errOut.String(), out.String())
	}
	if !strings.Contains(out.String(), "analysis: no pending items") {
		t.Fatalf("analyze output = %q", out.String())
	}

	out.Reset()
	errOut.Reset()
	if code := run(context.Background(), []string{"analyze", "-config", filepath.Join(t.TempDir(), "missing.json")}, &out, &errOut); code != 1 {
		t.Fatalf("analyze missing config exit = %d", code)
	}
	out.Reset()
	errOut.Reset()
	if code := run(context.Background(), []string{"analyze", "-config", configPath, "-workers", "99"}, &out, &errOut); code != 1 {
		t.Fatalf("analyze invalid workers exit = %d", code)
	}
}

func TestNewLoggerLevels(t *testing.T) {
	var out bytes.Buffer
	newLogger("debug", &out).Debug("debug-line")
	if !strings.Contains(out.String(), "debug-line") {
		t.Fatalf("debug output = %q", out.String())
	}
	out.Reset()
	newLogger("error", &out).Info("info-line")
	if out.Len() != 0 {
		t.Fatalf("error level should suppress info: %q", out.String())
	}
	out.Reset()
	newLogger("unknown", &out).Info("default-info")
	if !strings.Contains(out.String(), "default-info") {
		t.Fatalf("default level output = %q", out.String())
	}
	out.Reset()
	newLogger("warn", &out).Info("hidden-info")
	if out.Len() != 0 {
		t.Fatalf("warn level should suppress info: %q", out.String())
	}
}
