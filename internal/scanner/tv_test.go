package scanner

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"vfast/internal/catalog"
	"vfast/internal/model"
	"vfast/internal/sidecar"
)

func TestScanTVHierarchyMigratesAndKeepsEpisodeID(t *testing.T) {
	dir, store := setup(t)
	root := filepath.Join(dir, "media")
	show := filepath.Join(root, "Example")
	video := filepath.Join(show, "Pilot.mkv")
	if err := os.MkdirAll(show, 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(show, path), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("Pilot.mkv", "video")
	ctx := context.Background()
	scan := New(store, sidecar.SourceNFO, 2, quietLogger())
	scan.SetEmit([]string{sidecar.SourceJSON})
	lib := Library{ID: "tv", Roots: []string{root}}
	scanLibrary := func() Result {
		t.Helper()
		result, err := scan.ScanLibrary(ctx, lib, nil)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	loadByType := func() map[string]model.Item {
		t.Helper()
		snapshot, err := store.LoadSnapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		items := make(map[string]model.Item)
		for _, item := range snapshot.Items {
			items[item.Type] = item
		}
		return items
	}

	scanLibrary()
	legacy := loadByType()[model.TypeMovie]
	if legacy.ID != itemID(video) {
		t.Fatalf("old episode id: %q", legacy.ID)
	}
	write("tvshow.nfo", "<tvshow><title>Show Name</title><plot>Show Plot</plot></tvshow>")
	write("Pilot.nfo", "<episodedetails><title>Episode Name</title><season>0</season><episode>0</episode><aired>2024-03-01</aired></episodedetails>")
	writePNG(t, filepath.Join(show, "poster.png"))
	writePNG(t, filepath.Join(show, "Pilot-thumb.png"))

	result := scanLibrary()
	if result.Stats.Added != 2 || result.Stats.Updated != 1 || result.Stats.Removed != 0 {
		t.Fatalf("transition: %+v", result)
	}
	items := loadByType()
	series, season, episode := items[model.TypeSeries], items[model.TypeSeason], items[model.TypeEpisode]
	if len(items) != 3 || series.Name != "Show Name" || season.Name != "Specials" ||
		len(series.Sources) != 0 || len(season.Sources) != 0 || len(episode.Sources) != 1 ||
		episode.SeriesID != series.ID || episode.SeasonID != season.ID ||
		episode.SeasonNumber == nil || *episode.SeasonNumber != 0 ||
		episode.EpisodeNumber == nil || *episode.EpisodeNumber != 0 ||
		episode.ID != legacy.ID || episode.PremiereDate != "2024-03-01" || episode.Overview != "" {
		t.Fatalf("TV hierarchy: %+v", items)
	}
	if len(series.Images) != 1 || filepath.Base(series.Images[0].Path) != "poster.png" ||
		len(episode.Images) != 1 || filepath.Base(episode.Images[0].Path) != "Pilot-thumb.png" ||
		episode.Images[0].Type != model.ImagePrimary {
		t.Fatalf("unexpected images: series=%+v episode=%+v", series.Images, episode.Images)
	}
	for stem, itemType := range map[string]string{"tvshow": model.TypeSeries, "Pilot": model.TypeEpisode} {
		meta, err := readSidecarMetadata(filepath.Join(show, stem+".json"))
		if err != nil || meta == nil || meta.ItemType != itemType {
			t.Fatalf("emitted sidecar %s = %+v, %v", stem, meta, err)
		}
	}
	if result := scanLibrary(); len(result.ChangedIDs) != 0 || result.Stats.Skipped != 3 {
		t.Fatalf("unchanged scan: %+v", result)
	}

	write("Pilot.nfo", "<episodedetails>")
	result = scanLibrary()
	items = loadByType()
	if len(result.Warnings) != 1 || len(result.RemovedIDs) != 0 || len(items) != 3 ||
		items[model.TypeEpisode].Name != "Episode Name" {
		t.Fatalf("unreadable sidecar: result=%+v items=%+v", result, items)
	}
	if err := os.Remove(video); err != nil {
		t.Fatal(err)
	}
	if result := scanLibrary(); result.Stats.Removed != 3 || len(loadByType()) != 0 {
		t.Fatalf("episode removal: %+v", result)
	}
}

func TestScanTVHierarchyUsesOnlyMatchingSidecars(t *testing.T) {
	dir, store := setup(t)
	root := filepath.Join(dir, "media")
	for path, content := range map[string]string{
		"Show/Specials/Ep 04.mkv":           "special",
		"Show/Season 01/05.mkv":             "number only",
		"Show/Season 01/Show - 06 -.mkv":    "absolute number",
		"Show/Season 01/S01E05-E06.mkv":     "two episodes",
		"Show/Season 02/random.mkv":         "single file",
		"Show/Season 02/episodedetails.nfo": "<episodedetails><title>Shared</title><season>2</season><episode>7</episode></episodedetails>",
		"Show/Season 03/one.mkv":            "unrelated",
		"Show/Season 03/two.mkv":            "custom metadata",
		"Show/Season 03/episodedetails.nfo": "<episodedetails><title>Ambiguous</title><season>3</season><episode>9</episode></episodedetails>",
		"Show/Season 03/two.json":           `{"schema_version":1,"type":"episode","item":{"title":"JSON","season_number":4,"episode_number":0}}`,
		"Unrelated/Movie - 06 -.mkv":        "movie",
	} {
		filename := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filename, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	scan := New(store, sidecar.SourceJSON, 2, quietLogger())
	lib := Library{ID: "tv", Roots: []string{root}}
	if result, err := scan.ScanLibrary(ctx, lib, nil); err != nil || len(result.Warnings) != 0 {
		t.Fatalf("scan = %+v, %v", result, err)
	}
	snapshot, err := store.LoadSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	byFile := make(map[string]model.Item)
	seasons := make(map[int]model.Item)
	for _, item := range snapshot.Items {
		switch item.Type {
		case model.TypeSeason:
			seasons[*item.SeasonNumber] = item
		case model.TypeEpisode, model.TypeMovie:
			byFile[filepath.Base(item.Path)] = item
		}
	}
	for _, tc := range []struct {
		file    string
		season  int
		episode int
	}{
		{"Ep 04.mkv", 0, 4},
		{"05.mkv", 1, 5},
		{"Show - 06 -.mkv", 1, 6},
		{"S01E05-E06.mkv", 1, 5},
		{"random.mkv", 2, 7},
		{"two.mkv", 4, 0},
	} {
		item := byFile[tc.file]
		if item.Type != model.TypeEpisode || item.SeasonNumber == nil || *item.SeasonNumber != tc.season ||
			item.EpisodeNumber == nil || *item.EpisodeNumber != tc.episode ||
			item.SeasonID != seasons[tc.season].ID || len(item.Sources) != 1 {
			t.Errorf("%s classified as %+v", tc.file, item)
		}
	}
	if len(seasons) != 4 || byFile["one.mkv"].Type != model.TypeMovie || byFile["Movie - 06 -.mkv"].Type != model.TypeMovie ||
		byFile["random.mkv"].Name != "Shared" || byFile["two.mkv"].Name != "JSON" {
		t.Fatalf("unexpected sidecar selection: %+v, seasons=%+v", byFile, seasons)
	}

	virtualSeason := seasons[4]
	virtualSeason.Name = "Virtual Season"
	stored, err := scan.WriteItemMetadataWithRevision(ctx, virtualSeason, &sidecar.Metadata{Title: virtualSeason.Name})
	wantedSidecar := filepath.Join(root, "Show", "season-4.json")
	if err != nil || stored.NFOPath != wantedSidecar {
		t.Fatalf("virtual season metadata path = %q, err = %v", stored.NFOPath, err)
	}
	if result, err := scan.ScanLibrary(ctx, lib, nil); err != nil || result.Stats.Removed != 0 || len(result.Warnings) != 0 {
		t.Fatalf("scan after virtual season update = %+v, %v", result, err)
	}
	snapshot, err = store.LoadSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range snapshot.Items {
		if item.ID == virtualSeason.ID {
			if item.Name != "Virtual Season" || item.Type != model.TypeSeason || item.NFOPath != wantedSidecar {
				t.Fatalf("virtual season did not persist: %+v", item)
			}
			return
		}
	}
	t.Fatal("updated virtual season disappeared after rescanning")
}

func TestTVHierarchyPreservesContainersWithUnreadableDescendants(t *testing.T) {
	root := t.TempDir()
	show := filepath.Join(root, "Show")
	season := filepath.Join(show, "Season 01")
	locked := filepath.Join(season, "Unreachable")
	for _, tc := range []struct {
		item catalog.ItemState
		want bool
	}{
		{catalog.ItemState{Type: model.TypeSeries, Path: show}, true},
		{catalog.ItemState{Type: model.TypeSeason, Path: season}, true},
		{catalog.ItemState{Type: model.TypeSeason, Path: filepath.Join(show, "Season 02")}, false},
		{catalog.ItemState{Type: model.TypeEpisode, Path: filepath.Join(season, "S01E01.mkv")}, false},
	} {
		if got := tvContainerMayBeIncomplete(tc.item, map[string]struct{}{locked: {}}); got != tc.want {
			t.Errorf("container preservation for %+v = %v, want %v", tc.item, got, tc.want)
		}
	}
}
