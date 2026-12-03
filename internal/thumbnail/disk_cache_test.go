package thumbnail

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func TestDiskCacheClearsGeneratedImagesOnly(t *testing.T) {
	root := filepath.Join(t.TempDir(), "images")
	cache := New(root, 2)
	if size, err := cache.DiskCacheUsage(t.Context(), true); err != nil || size != 0 {
		t.Fatalf("missing cache = %d, %v", size, err)
	}
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	imagePath := filepath.Join(root, "1234567890123456789012345678901234567890.jpg")
	unrelated := filepath.Join(root, "family.jpg")
	temp := filepath.Join(root, ".thumb-123.tmp")
	for _, path := range []string{imagePath, unrelated, temp} {
		if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cache.remember("generated", Result{Path: imagePath})
	if size, err := cache.DiskCacheUsage(t.Context(), false); err != nil || size != 8 {
		t.Fatalf("before clean = %d, %v", size, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := cache.DiskCacheUsage(ctx, true); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled clean: %v", err)
	}
	cache.remember("generated", Result{Path: imagePath})
	if size, err := cache.DiskCacheUsage(t.Context(), true); err != nil || size != 0 {
		t.Fatalf("after clean = %d, %v", size, err)
	}
	if len(cache.entries) != 0 || cache.order.Len() != 0 {
		t.Fatal("clear left cached paths in memory")
	}
	for _, path := range []string{imagePath, temp} {
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("%s should be gone: %v", path, err)
		}
	}
	if _, err := os.Stat(unrelated); err != nil {
		t.Fatal(err)
	}
	cache.root = unrelated
	if _, err := cache.DiskCacheUsage(t.Context(), true); !errors.Is(err, fs.ErrInvalid) {
		t.Fatalf("file root: %v", err)
	}
	cache.root = filepath.Join(unrelated, "images")
	if _, err := cache.DiskCacheUsage(t.Context(), false); err == nil {
		t.Fatal("file used as parent should fail")
	}
}

func TestNewRemovesLegacyThumbnailFiles(t *testing.T) {
	root := t.TempDir()
	legacy := filepath.Join(root, "1234567890123456789012345678901234567890.jpg")
	temp := filepath.Join(root, ".thumb-123.tmp")
	current := filepath.Join(root, "1234567890123456789012345678901234567890-abcdefabcdefabcdefabcdefabcdefabcdefabcd.jpg")
	unrelated := filepath.Join(root, "family.jpg")
	for _, path := range []string{legacy, temp, current, unrelated} {
		if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	New(root, 2)
	for _, path := range []string{legacy, temp} {
		if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("legacy file should be removed: %s: %v", path, err)
		}
	}
	for _, path := range []string{current, unrelated} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("file should remain: %s: %v", path, err)
		}
	}
}

func TestDiskCacheClearWithReadOnlyDirectory(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires filesystem permission enforcement")
	}
	root := t.TempDir()
	path := filepath.Join(root, "1234567890123456789012345678901234567890.jpg")
	if err := os.WriteFile(path, []byte("data"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(root, 0o700)
	cache := New(root, 2)
	if _, err := cache.DiskCacheUsage(t.Context(), true); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("read-only clean: %v", err)
	}
	if size, err := cache.DiskCacheUsage(t.Context(), false); size != 4 || err != nil {
		t.Fatalf("read-only usage = %d, %v", size, err)
	}
	if err := os.Chmod(root, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.DiskCacheUsage(t.Context(), false); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("unreadable cache: %v", err)
	}
}
