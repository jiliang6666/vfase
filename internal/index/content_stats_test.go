package index

import (
	"testing"

	"vfast/internal/model"
)

func TestContentSummaryGroupsLegacyEpisodesAndTypedSeries(t *testing.T) {
	items := []model.Item{
		{ID: "legacy-1", LibraryID: "lib", Type: "movie", Name: "第 01 集", Folder: "/tv/legacy", Path: "/tv/legacy/第 01 集.mkv"},
		{ID: "legacy-2", LibraryID: "lib", Type: "Movie", Name: "第 02 集", Folder: "/tv/legacy", Path: "/tv/legacy/第 02 集.mkv"},
		{ID: "legacy-sxxe", LibraryID: "lib", Type: model.TypeMovie, Name: "Show S01E02", Folder: "/tv/sxxe", Path: "/tv/sxxe/Show.S01E02.mkv"},
		{ID: "legacy-numbered", LibraryID: "lib", Type: model.TypeMovie, Name: "Show - 03 - 1080p", Folder: "/tv/numbered", Path: "/tv/numbered/Show - 03 - 1080p.mkv"},
		{ID: "standalone", LibraryID: "lib", Type: model.TypeMovie, Name: "Standalone", Folder: "/movies/standalone", Path: "/movies/standalone/Standalone.mkv"},
		{ID: "series", LibraryID: "lib", Type: "series", Name: "Typed Show", Folder: "/tv/typed"},
		{ID: "episode-1", LibraryID: "lib", Type: model.TypeEpisode, Series: "Typed Show", Name: "Pilot", Folder: "/tv/typed/Season 1", Path: "/tv/typed/Season 1/E01.mkv"},
		{ID: "episode-2", LibraryID: "lib", Type: "episode", Series: "typed show", Name: "Second", Folder: "/tv/typed/Season 1", Path: "/tv/typed/Season 1/E02.mkv"},
		{ID: "other-movie", LibraryID: "other", Type: model.TypeMovie, Name: "Other", Folder: "/movies/other", Path: "/movies/other/Other.mkv"},
	}
	ix := Build(items, nil)

	all := ix.ContentSummary()
	if all.PlayableItems != 8 || all.Titles != 6 {
		t.Fatalf("ContentSummary = %+v, want playable=8 titles=6", all)
	}
	library := ix.ContentSummaryForLibrary("lib")
	if library.PlayableItems != 7 || library.Titles != 5 {
		t.Fatalf("ContentSummaryForLibrary = %+v, want playable=7 titles=5", library)
	}
	if empty := ix.ContentSummaryForLibrary("missing"); empty != (ContentStats{}) {
		t.Fatalf("missing library summary = %+v", empty)
	}
}

func TestContentSummaryHandlesEmptyAndMixedItems(t *testing.T) {
	if got := (*Index)(nil).ContentSummary(); got != (ContentStats{}) {
		t.Fatalf("nil index summary = %+v", got)
	}
	ix := Build([]model.Item{
		{ID: "movie", Type: model.TypeMovie, Path: "/movies/movie.mkv"},
		{ID: "episode", Type: model.TypeEpisode, Name: "Orphan", Path: "/tv/orphan/E01.mkv"},
		{ID: "unknown", Type: "Collection", Path: "/collections/one"},
	}, nil)
	got := ix.ContentSummary()
	if got.PlayableItems != 2 || got.Titles != 2 {
		t.Fatalf("summary = %+v, want playable=2 titles=2", got)
	}
}
