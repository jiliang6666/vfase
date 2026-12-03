package transcode

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDiskCacheKeepsActiveSessions(t *testing.T) {
	workDir := filepath.Join(t.TempDir(), "transcode")
	manager := &Manager{workDir: workDir, sessions: make(map[string]*Session)}
	if size, err := manager.DiskCacheUsage(t.Context(), false); err != nil || size != 0 {
		t.Fatalf("missing cache = %d, %v", size, err)
	}
	active := filepath.Join(workDir, "active-aaaaaaaa")
	stale := filepath.Join(workDir, "stale-bbbbbbbb")
	unrelated := filepath.Join(workDir, "backups")
	for _, dir := range []string{active, stale, unrelated} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "segment.ts"), []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(unrelated, filepath.Join(active, "symlink")); err != nil {
		t.Fatal(err)
	}
	manager.sessions["active"] = &Session{Dir: active}
	if size, err := manager.DiskCacheUsage(t.Context(), false); err != nil || size != 8 {
		t.Fatalf("before clean = %d, %v", size, err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := manager.DiskCacheUsage(canceled, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled clean: %v", err)
	}
	if _, err := os.Stat(stale); err != nil {
		t.Fatalf("canceled clean removed a session: %v", err)
	}
	if size, err := manager.DiskCacheUsage(t.Context(), true); err != nil || size != 4 {
		t.Fatalf("after clean = %d, %v", size, err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stale cache should be gone: %v", err)
	}
	for _, dir := range []string{active, unrelated} {
		if _, err := os.Stat(filepath.Join(dir, "segment.ts")); err != nil {
			t.Fatal(err)
		}
	}
	manager.workDir = filepath.Join(active, "symlink")
	if _, err := manager.DiskCacheUsage(t.Context(), true); !errors.Is(err, fs.ErrInvalid) {
		t.Fatalf("symlink root: %v", err)
	}
}

func TestDiskCacheReportsInaccessibleSessionDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires filesystem permission enforcement")
	}
	root := t.TempDir()
	stale := filepath.Join(root, "stale-aaaaaaaa")
	if err := os.Mkdir(stale, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, "seg_00000.ts"), []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(stale, 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(stale, 0o700)
	manager := &Manager{workDir: root}
	for _, clean := range []bool{false, true} {
		if _, err := manager.DiskCacheUsage(t.Context(), clean); !errors.Is(err, fs.ErrPermission) {
			t.Fatalf("inaccessible session clean=%t: %v", clean, err)
		}
	}
}

func TestDiskCacheSubtitlesPreserveActiveJobs(t *testing.T) {
	workDir := filepath.Join(t.TempDir(), "transcode")
	subDir := filepath.Join(workDir, "subtitles")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	activeName := strings.Repeat("a", 64) + ".vtt"
	staleName := strings.Repeat("b", 64) + ".vtt"
	for _, name := range []string{activeName, staleName, ".subtitle-tmp", "ignore.txt"} {
		if err := os.WriteFile(filepath.Join(subDir, name), []byte("WEBVTT\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cache := newSubtitleCache(subDir)
	cache.jobs[filepath.Join(subDir, activeName)] = &subtitleJob{done: make(chan struct{})}
	manager := &Manager{workDir: workDir, sessions: make(map[string]*Session), subtitles: cache}

	total, err := manager.DiskCacheUsage(t.Context(), false)
	if err != nil || total != 21 {
		t.Fatalf("before clean = %d, %v", total, err)
	}
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := manager.DiskCacheUsage(canceled, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled clean = %v", err)
	}
	after, err := manager.DiskCacheUsage(t.Context(), true)
	if err != nil || after != 7 {
		t.Fatalf("after clean = %d, %v", after, err)
	}
	if _, err := os.Stat(filepath.Join(subDir, activeName)); err != nil {
		t.Fatalf("active subtitle job file deleted: %v", err)
	}
	if _, err := os.Stat(filepath.Join(subDir, staleName)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stale subtitle file should be removed: %v", err)
	}
}

func TestDiskCacheSubtitlesPreserveActiveTempFiles(t *testing.T) {
	workDir := filepath.Join(t.TempDir(), "transcode")
	subDir := filepath.Join(workDir, "subtitles")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	stem := strings.Repeat("a", 64)
	active := filepath.Join(subDir, stem+".vtt")
	activeTemp := filepath.Join(subDir, subtitleTempPrefix(stem)+"123456")
	staleTemp := filepath.Join(subDir, ".subtitle-orphan-123456")
	for path, body := range map[string]string{
		active:     "WEBVTT\n",
		activeTemp: "partial data",
		staleTemp:  "orphan temp",
	} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cache := newSubtitleCache(subDir)
	cache.jobs[active] = &subtitleJob{done: make(chan struct{})}
	manager := &Manager{workDir: workDir, sessions: make(map[string]*Session), subtitles: cache}

	if _, err := manager.DiskCacheUsage(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(active); err != nil {
		t.Fatalf("active subtitle file should be kept: %v", err)
	}
	if _, err := os.Stat(activeTemp); err != nil {
		t.Fatalf("active subtitle temp file should be kept: %v", err)
	}
	if _, err := os.Stat(staleTemp); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("stale subtitle temp file should be removed: %v", err)
	}
}
