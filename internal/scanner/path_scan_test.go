package scanner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vfast/internal/model"
)

func TestScanPathsIncrementalAndScopedDeletes(t *testing.T) {
	dir, store := setup(t)
	root := filepath.Join(dir, "media")
	movieA := filepath.Join(root, "MOVIE-A")
	movieB := filepath.Join(root, "MOVIE-B")
	for _, p := range []string{movieA, movieB} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(movieA, "MOVIE-A.mkv"), []byte("va"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(movieA, "MOVIE-A.nfo"), []byte(sampleNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(movieB, "MOVIE-B.mkv"), []byte("vb"), 0o644); err != nil {
		t.Fatal(err)
	}

	s := New(store, "nfo", 2, quietLogger())
	lib := Library{ID: "lib", Roots: []string{root}}
	ctx := context.Background()
	if _, err := s.ScanLibrary(ctx, lib, nil); err != nil {
		t.Fatal(err)
	}

	// 1. Add MOVIE-C and scan overlapping paths (MOVIE-C + nested file target + duplicate).
	movieC := filepath.Join(root, "MOVIE-C")
	if err := os.MkdirAll(movieC, 0o755); err != nil {
		t.Fatal(err)
	}
	videoC := filepath.Join(movieC, "MOVIE-C.mkv")
	if err := os.WriteFile(videoC, []byte("vc"), 0o644); err != nil {
		t.Fatal(err)
	}
	nfoC := strings.Replace(sampleNFO, "ABC-123 测试影片", "Movie C", 1)
	nfoCPath := filepath.Join(movieC, "MOVIE-C.nfo")
	if err := os.WriteFile(nfoCPath, []byte(nfoC), 0o644); err != nil {
		t.Fatal(err)
	}

	resAdd, err := s.ScanPaths(ctx, lib, []string{movieC, nfoCPath, movieC})
	if err != nil {
		t.Fatalf("ScanPaths add failed: %v", err)
	}
	if resAdd.Stats.Added != 1 || resAdd.Stats.Removed != 0 || len(resAdd.ChangedItems) != 1 {
		t.Fatalf("unexpected add result: %+v", resAdd)
	}
	if resAdd.ChangedItems[0].Name != "Movie C" || resAdd.ChangedItems[0].ChangeRevision == 0 {
		t.Fatalf("unexpected ChangedItems[0]: %+v", resAdd.ChangedItems[0])
	}

	// 2. Scan ONLY the NFO sidecar file after updating it -> non-video file target path.
	nfoC2 := strings.Replace(nfoC, "Movie C", "Movie C Revised", 1)
	if err := os.WriteFile(nfoCPath, []byte(nfoC2), 0o644); err != nil {
		t.Fatal(err)
	}
	resNFO, err := s.ScanPaths(ctx, lib, []string{nfoCPath})
	if err != nil {
		t.Fatalf("ScanPaths sidecar file failed: %v", err)
	}
	if resNFO.Stats.Updated != 1 || resNFO.ChangedItems[0].Name != "Movie C Revised" {
		t.Fatalf("unexpected sidecar update result: %+v", resNFO)
	}

	// 3. Add a multi-version sibling via file path -> groups into MOVIE-C cleanly.
	versionPath := filepath.Join(movieC, "MOVIE-C - 1080p.mkv")
	if err := os.WriteFile(versionPath, []byte("vc2"), 0o644); err != nil {
		t.Fatal(err)
	}
	resVer, err := s.ScanPaths(ctx, lib, []string{versionPath})
	if err != nil {
		t.Fatalf("ScanPaths version file failed: %v", err)
	}
	if resVer.Stats.Updated != 1 || len(resVer.ChangedItems) != 1 || len(resVer.ChangedItems[0].Sources) != 2 {
		t.Fatalf("unexpected multi-version result: %+v", resVer)
	}

	// 4. Delete secondary version file on disk and scan parent folder, then remove all of MOVIE-C.
	if err := os.Remove(versionPath); err != nil {
		t.Fatal(err)
	}
	resSingleDel, err := s.ScanPaths(ctx, lib, []string{movieC})
	if err != nil || resSingleDel.Stats.Updated != 1 || len(resSingleDel.ChangedItems[0].Sources) != 1 {
		t.Fatalf("ScanPaths single-version removal failed: err=%v res=%+v", err, resSingleDel)
	}
	if err := os.RemoveAll(movieC); err != nil {
		t.Fatal(err)
	}
	resDel, err := s.ScanPaths(ctx, lib, []string{movieC})
	if err != nil {
		t.Fatalf("ScanPaths deleted folder failed: %v", err)
	}
	if resDel.Stats.Removed != 1 || len(resDel.RemovedIDs) != 1 {
		t.Fatalf("unexpected delete result: %+v", resDel)
	}
	snap, err := store.LoadSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Items) != 2 {
		t.Fatalf("catalog items after targeted delete = %d, want 2 (A & B kept)", len(snap.Items))
	}
}

func TestScanPathsTVSeasonAndErrors(t *testing.T) {
	dir, store := setup(t)
	root := filepath.Join(dir, "tv")
	show := filepath.Join(root, "ShowA")
	season1 := filepath.Join(show, "Season 1")
	if err := os.MkdirAll(season1, 0o755); err != nil {
		t.Fatal(err)
	}
	tvshowNFO := filepath.Join(show, "tvshow.nfo")
	if err := os.WriteFile(tvshowNFO, []byte("<tvshow><title>Show A</title></tvshow>"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := New(store, "nfo", 2, quietLogger())
	nestedRoot := filepath.Join(root, "ShowA")
	ctx := context.Background()

	// LongestMatchingRoot picks nestedRoot over root for episode inside ShowA, and ignores blank roots.
	epPath := filepath.Join(season1, "S01E01.mkv")
	if err := os.WriteFile(epPath, []byte("ep1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if matched, _, ok := LongestMatchingRoot([]string{"  ", root, nestedRoot}, epPath); !ok || normalizePath(matched) != normalizePath(nestedRoot) {
		t.Fatalf("LongestMatchingRoot = (%q, %v), want %q", matched, ok, nestedRoot)
	}

	// Scan only Season 1 folder under root-only lib.
	singleRootLib := Library{ID: "tvlib", Roots: []string{root}}
	res, err := s.ScanPaths(ctx, singleRootLib, []string{season1})
	if err != nil {
		t.Fatalf("ScanPaths TV season failed: %v", err)
	}
	foundEpisode := false
	for _, it := range res.ChangedItems {
		if it.Type == model.TypeEpisode && it.SeriesID != "" && it.SeasonID != "" {
			foundEpisode = true
		}
	}
	if !foundEpisode {
		t.Fatalf("expected episode linked to SeriesID/SeasonID, got %+v", res.ChangedItems)
	}

	// Update tvshow.nfo and season.nfo while episode still exists.
	if err := os.WriteFile(tvshowNFO, []byte("<tvshow><title>Show A Updated</title></tvshow>"), 0o644); err != nil {
		t.Fatal(err)
	}
	resShow, err := s.ScanPaths(ctx, singleRootLib, []string{tvshowNFO})
	if err != nil || len(resShow.ChangedItems) == 0 {
		t.Fatalf("ScanPaths tvshow.nfo failed: err=%v res=%+v", err, resShow)
	}
	seasonNFO := filepath.Join(season1, "season.nfo")
	if err := os.WriteFile(seasonNFO, []byte("<season><seasonnumber>1</seasonnumber></season>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ScanPaths(ctx, singleRootLib, []string{seasonNFO}); err != nil {
		t.Fatalf("ScanPaths season.nfo failed: %v", err)
	}
	posterPath := filepath.Join(show, "poster.jpg")
	if err := os.WriteFile(posterPath, []byte("img"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ScanPaths(ctx, singleRootLib, []string{posterPath, posterPath}); err != nil {
		t.Fatalf("ScanPaths TV poster failed: %v", err)
	}
	// Delete S01E01.mkv by single-file missing target path -> exercises isVideo allowsDelete.
	if err := os.Remove(epPath); err != nil {
		t.Fatal(err)
	}
	resDelEp, err := s.ScanPaths(ctx, singleRootLib, []string{epPath})
	if err != nil || resDelEp.Stats.Removed == 0 {
		t.Fatalf("ScanPaths missing episode file failed: err=%v res=%+v", err, resDelEp)
	}

	// Root is a file instead of a directory.
	fileRoot := filepath.Join(dir, "file-root")
	_ = os.WriteFile(fileRoot, []byte("x"), 0o644)

	// Error cases.
	for _, tc := range []struct {
		name  string
		lib   Library
		paths []string
		want  error
	}{
		{"empty_paths", singleRootLib, nil, ErrInvalidScanPath},
		{"blank_path", singleRootLib, []string{"  "}, ErrInvalidScanPath},
		{"relative_path", singleRootLib, []string{"Season 1"}, ErrInvalidScanPath},
		{"outside_root", singleRootLib, []string{dir}, ErrScanPathOutsideRoot},
		{"missing_unknown", singleRootLib, []string{filepath.Join(root, "Nonexistent")}, ErrScanPathUnavailable},
		{"missing_root", Library{ID: "x", Roots: []string{filepath.Join(dir, "missing-root")}}, []string{filepath.Join(dir, "missing-root", "a")}, ErrScanPathUnavailable},
		{"file_root", Library{ID: "x", Roots: []string{fileRoot}}, []string{fileRoot}, ErrScanPathUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := s.ScanPaths(ctx, tc.lib, tc.paths); !errors.Is(err, tc.want) {
				t.Fatalf("got err=%v, want %v", err, tc.want)
			}
		})
	}

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.ScanPaths(canceled, singleRootLib, []string{season1}); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled err = %v", err)
	}

	// LongestMatchingRoot rejects blank/relative paths and blank roots.
	if _, _, ok := LongestMatchingRoot([]string{"  ", root}, "relative"); ok {
		t.Fatal("expected relative path rejection")
	}
	// Sibling video inside same flat folder exercises non-matching candidate skip.
	flatDir := filepath.Join(root, "FlatMovies")
	_ = os.MkdirAll(flatDir, 0o755)
	flatA := filepath.Join(flatDir, "FlatA.mkv")
	flatB := filepath.Join(flatDir, "FlatB.mkv")
	_ = os.WriteFile(flatA, []byte("a"), 0o644)
	_ = os.WriteFile(flatB, []byte("b"), 0o644)
	if resFlat, err := s.ScanPaths(ctx, singleRootLib, []string{flatA}); err != nil || len(resFlat.ChangedIDs) != 1 {
		t.Fatalf("flat single file scan = (%+v, %v), want 1 item", resFlat, err)
	}
	if err := os.MkdirAll(filepath.Join(show, "Season 2"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(show, "ignored.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() != 0 {
		lockedDir := filepath.Join(root, "LockedDir")
		_ = os.MkdirAll(lockedDir, 0o755)
		lockedFile := filepath.Join(lockedDir, "secret.mkv")
		_ = os.WriteFile(lockedFile, []byte("x"), 0o644)
		if err := os.Chmod(lockedDir, 0); err == nil {
			defer os.Chmod(lockedDir, 0o755)
			if _, err := s.ScanPaths(ctx, singleRootLib, []string{lockedFile}); !errors.Is(err, ErrScanPathUnavailable) {
				t.Fatalf("unreadable file parent = %v", err)
			}
		}
		// Unreadable child directory inside target subtree skips safely with Warning.
		parentDir := filepath.Join(root, "PartialShow")
		subLocked := filepath.Join(parentDir, "LockedSub")
		_ = os.MkdirAll(subLocked, 0o755)
		_ = os.WriteFile(filepath.Join(parentDir, "Readable.mkv"), []byte("v"), 0o644)
		if err := os.Chmod(subLocked, 0); err == nil {
			defer os.Chmod(subLocked, 0o755)
			partialRes, err := s.ScanPaths(ctx, singleRootLib, []string{parentDir})
			if err != nil || len(partialRes.Warnings) == 0 {
				t.Fatalf("expected warning for unreadable child dir, err=%v res=%+v", err, partialRes)
			}
		}
	}
}
