package scanner

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestVersionLabelsAndSubtitleOwnership(t *testing.T) {
	for _, test := range []struct {
		stem, label string
		accepted    bool
	}{
		{"Movie", "", true},
		{"Movie - 2160p", "2160p", true},
		{"Movie.1080p", "1080p", true},
		{"Movie_[Extended Cut]", "Extended Cut", true},
		{"Movie [Director's Cut]", "Director's Cut", true},
		{"Movie Sequel", "", false},
		{"Another Movie", "", false},
		{"Movie ", "", false},
		{"Movie-cd2", "cd2", false},
		{"Movie - Alternate - Part a", "Alternate - Part a", false},
	} {
		label, accepted := versionLabel("Movie", test.stem)
		if label != test.label || accepted != test.accepted {
			t.Errorf("version label %q: got %q/%v, want %q/%v", test.stem, label, accepted, test.label, test.accepted)
		}
	}
	paths := candidate{
		video:     dirEntry{path: "Movie.mkv"},
		versions:  []dirEntry{{path: "Movie - 2160p.mp4"}},
		subtitles: []dirEntry{{path: "Movie.en.srt"}, {path: "Movie - 2160p.ja.srt"}},
	}
	for stem, language := range map[string]string{"Movie": "en", "Movie - 2160p": "ja"} {
		tracks := DiscoverExternalSubtitles(stem, versionSubtitles(paths, stem), 0)
		if len(tracks) != 1 || tracks[0].Language != language {
			t.Errorf("subtitle selection for %q: %+v", stem, tracks)
		}
	}
}

func TestScanMovieVersionsPreserveItemIdentityAndSourceTracks(t *testing.T) {
	dir, store := setup(t)
	root := filepath.Join(dir, "media")
	folder := filepath.Join(root, "Example (2024)")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name, contents string) string {
		t.Helper()
		path := filepath.Join(folder, name)
		if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
		return path
	}
	original := write("Example (2024) - 1080p.mkv", "original")
	write("Example (2024) - 1080p.en.srt", "original subtitle")
	write("movie.nfo", "<movie><title>Shared title</title></movie>")
	scan := New(store, "nfo", 2, nil)
	probe := filepath.Join(dir, "ffprobe")
	if err := os.WriteFile(probe, []byte(`#!/bin/sh
case "$*" in
  *2160p*) echo '{"format":{"duration":"120"}}' ;;
  *) echo '{"format":{"duration":"100"}}' ;;
esac
`), 0o700); err != nil {
		t.Fatal(err)
	}
	scan.SetFFprobe(probe)
	ctx := context.Background()
	library := Library{ID: "movie-versions", Roots: []string{root}}
	rescan := func() Result {
		t.Helper()
		result, err := scan.ScanLibrary(ctx, library, nil)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	rescan()
	alternate := write("Example (2024)_[2160p].mp4", "other version")
	write("Example (2024)_[2160p].ja.srt", "alternate subtitle")
	part := write("Example (2024)-cd2.mkv", "second part")
	result := rescan()
	if result.Items != 2 || result.Stats.Updated != 1 || result.Stats.Added != 1 {
		t.Fatalf("adding alternate and part: %+v", result)
	}
	assertVersions := func(expectedPaths ...string) {
		t.Helper()
		snapshot, err := store.LoadSnapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if len(snapshot.Items) != 2 {
			t.Fatalf("expected shared movie and separate part, got %d items", len(snapshot.Items))
		}
		for _, item := range snapshot.Items {
			if item.Path == part {
				if len(item.Sources) != 1 {
					t.Fatalf("part treated as alternate: %+v", item.Sources)
				}
				continue
			}
			if item.ID != itemID(original) || item.Name != "Shared title" {
				t.Fatalf("shared identity or metadata lost: %+v", item)
			}
			if len(item.Sources) != len(expectedPaths) || item.Path != expectedPaths[0] {
				t.Fatalf("wrong primary path or version count: %+v", item)
			}
			for position, source := range item.Sources {
				if source.Path != expectedPaths[position] || source.ID != sourceID(source.Path) {
					t.Fatalf("wrong source path or identity: %+v", source)
				}
				if len(source.Streams) != 1 || source.Streams[0].SourceID != source.ID {
					t.Fatalf("source tracks lost: %+v", source)
				}
				if source.Path == alternate && (source.Name != "2160p" || source.Streams[0].Language != "ja" ||
					source.RuntimeTicks != 120*10_000_000) {
					t.Fatalf("wrong alternate source name or language: %+v", source)
				}
				if source.Path == original && source.RuntimeTicks != 100*10_000_000 {
					t.Fatalf("primary runtime missing: %+v", source)
				}
			}
		}
	}
	assertVersions(original, alternate)
	if result := rescan(); result.Stats.Updated != 0 {
		t.Fatalf("unchanged scan rebuilt versions: %+v", result)
	}
	if err := os.Remove(original); err != nil {
		t.Fatal(err)
	}
	if result := rescan(); result.Stats.Updated != 1 || result.Stats.Removed != 0 {
		t.Fatalf("removing primary version lost item identity: %+v", result)
	}
	assertVersions(alternate)
}
