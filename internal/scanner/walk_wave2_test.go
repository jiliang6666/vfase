package scanner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"vfast/internal/model"
)

func TestWalkRootDeepConcurrentAndExtFilter(t *testing.T) {
	root := t.TempDir()
	// Single top-level category dir containing multiple deep nested folders + ignored & unwanted files.
	topCat := filepath.Join(root, "Category")
	for i := 0; i < 12; i++ {
		folder := filepath.Join(topCat, fmt.Sprintf("2026/Sub-%02d", i), fmt.Sprintf("ITEM-%02d", i))
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, fmt.Sprintf("ITEM-%02d.mp4", i)), []byte("v"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, "poster.jpg"), []byte("img"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, "movie.nfo"), []byte("<movie/>"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, "sub.srt"), []byte("1\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, "notes.txt"), []byte("ignored"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, ".vfast-tmp-123.nfo"), []byte("tmp"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(root, ".DS_Store"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "readme.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "trailing."), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	var maxProgress int
	res4, err := walkRoot(context.Background(), root, 4, func(p int) {
		if p > maxProgress {
			maxProgress = p
		}
	})
	if err != nil {
		t.Fatalf("walkRoot(workers=4) failed: %v", err)
	}
	if maxProgress != 100 {
		t.Fatalf("progress reached %d, want 100", maxProgress)
	}
	res1, err := walkRoot(context.Background(), root, 1, nil)
	if err != nil {
		t.Fatalf("walkRoot(workers=1) failed: %v", err)
	}
	if len(res4.media) != 12 || len(res1.media) != 12 {
		t.Fatalf("media dir counts = (%d, %d), want 12", len(res4.media), len(res1.media))
	}
	if len(res4.images) != 12 || len(res4.documents) != 12 || len(res4.subtitles) != 12 {
		t.Fatalf("unexpected non-video counts: images=%d docs=%d subs=%d", len(res4.images), len(res4.documents), len(res4.subtitles))
	}
	// Verify images/docs/subtitles skip fileCreatedAt (created == 0).
	for _, docs := range res4.documents {
		for _, doc := range docs {
			if doc.created != 0 {
				t.Fatalf("expected document created=0, got %d for %s", doc.created, doc.path)
			}
		}
	}

	// Verify canceled context exits cleanly without hanging.
	canceledCtx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := walkRoot(canceledCtx, root, 4, nil); err == nil {
		t.Fatal("expected canceled walkRoot error")
	}
}

func TestSelectSidecarWritePathFromDocsParity(t *testing.T) {
	_, store := setup(t)
	folder := filepath.Join(t.TempDir(), "MovieA")
	subDir := filepath.Join(folder, "meta")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}
	videoPath := filepath.Join(folder, "MovieA.mkv")
	stemNFO := filepath.Join(folder, "MovieA.nfo")
	movieJSON := filepath.Join(folder, "movie.json")
	subNFO := filepath.Join(subDir, "custom.nfo")
	for _, p := range []string{videoPath, stemNFO, movieJSON, subNFO} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	s := New(store, "nfo", 2, quietLogger())
	docs := []dirEntry{
		{path: stemNFO},
		{path: movieJSON},
	}
	for _, item := range []model.Item{
		{Path: videoPath, Folder: folder},
		{Path: videoPath, Folder: folder, NFOPath: stemNFO},
		{Path: videoPath, Folder: folder, NFOPath: subNFO},
		{Path: videoPath, Folder: folder, NFOPath: filepath.Join(folder, "missing.nfo")},
	} {
		got := s.selectSidecarWritePathFromDocs(item, docs)
		want := s.sidecarWritePath(item)
		if normalizePath(got) != normalizePath(want) {
			t.Fatalf("parity mismatch for nfo=%q: got %q, want %q", item.NFOPath, got, want)
		}
	}
}

func BenchmarkWalkRoot(b *testing.B) {
	root := b.TempDir()
	// Deep 3-level hierarchy simulating NAS (Category/Year/MovieFolder/video+poster+nfo+txt).
	for cat := 0; cat < 2; cat++ {
		for item := 0; item < 500; item++ {
			dir := filepath.Join(root, fmt.Sprintf("Cat-%d", cat), fmt.Sprintf("Item-%04d", item))
			if err := os.MkdirAll(dir, 0o755); err != nil {
				b.Fatal(err)
			}
			_ = os.WriteFile(filepath.Join(dir, fmt.Sprintf("Item-%04d.mp4", item)), []byte("v"), 0o644)
			_ = os.WriteFile(filepath.Join(dir, "poster.jpg"), []byte("i"), 0o644)
			_ = os.WriteFile(filepath.Join(dir, "movie.nfo"), []byte("<movie/>"), 0o644)
			_ = os.WriteFile(filepath.Join(dir, "extra.txt"), []byte("t"), 0o644)
		}
	}
	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		res, err := walkRoot(context.Background(), root, 4, nil)
		if err != nil {
			b.Fatal(err)
		}
		if len(res.media) != 1000 {
			b.Fatalf("media=%d, want 1000", len(res.media))
		}
	}
}
