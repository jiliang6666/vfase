package catalog

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"vfast/internal/model"
)

func TestTVHierarchyMigratesLegacyCatalogAndRetainsIdentity(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "legacy.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	exec := func(query string) {
		t.Helper()
		if _, err := store.DB().ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	legacySchema := strings.Replace(schemaSQL, "  change_revision INTEGER NOT NULL DEFAULT 0,\n", "", 1)
	exec(legacySchema)
	exec(`INSERT INTO items (
		id, library_id, root_path, type, name, path, folder, container, date_created,
		date_modified, nfo_path, series, collection_type, fingerprint, updated_at
	) VALUES ('original', 'tv', '/tv', 'Movie', 'Pilot', '/tv/Show/z.mkv', '/tv/Show', 'mkv',
		'', '', '', '', '', 'old-fingerprint', 20)`)
	if _, err := store.DB().ExecContext(ctx, "SELECT season_number FROM items"); err == nil {
		t.Fatal("legacy fixture unexpectedly has a season number")
	}
	exec(`CREATE TRIGGER fail_revision_backfill BEFORE UPDATE ON items
		BEGIN SELECT RAISE(ABORT, 'legacy item write rejected'); END`)
	if err := store.Migrate(ctx); err == nil || !strings.Contains(err.Error(), "seed item revisions") {
		t.Fatalf("blocked migration = %v", err)
	}
	exec("DROP TRIGGER fail_revision_backfill")
	for range 2 {
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("retry migration: %v", err)
		}
	}
	loaded, err := store.LoadSnapshot(ctx)
	if err != nil || len(loaded.Items) != 1 {
		t.Fatalf("legacy snapshot = %+v, %v", loaded, err)
	}
	episode := loaded.Items[0]
	if episode.ID != "original" || episode.Type != model.TypeMovie || episode.Fingerprint != "old-fingerprint" ||
		episode.SeasonNumber != nil || episode.EpisodeNumber != nil || episode.SeriesID != "" ||
		episode.SeasonID != "" || episode.ChangeRevision <= 0 {
		t.Fatalf("migrated legacy item = %+v", episode)
	}
	revision := episode.ChangeRevision
	zero := 0
	episode.Type = model.TypeEpisode
	episode.SeriesID, episode.SeasonID = "show", "specials"
	episode.SeasonNumber, episode.EpisodeNumber = &zero, &zero
	episode.Sources = []model.MediaSource{
		{ID: "primary", Container: "mkv", Path: episode.Path, RuntimeTicks: 100},
		{ID: "alternate", Container: "mp4", Path: "/tv/Show/a.mp4", RuntimeTicks: 200,
			Streams: []model.MediaStream{{Index: 0, Type: "Video"}}},
	}
	for _, tc := range []struct {
		table string
		want  string
	}{
		{"media_sources", "insert media source"},
		{"media_streams", "insert media stream"},
	} {
		exec("CREATE TRIGGER block_episode_save BEFORE INSERT ON " + tc.table +
			" BEGIN SELECT RAISE(ABORT, 'episode write rejected'); END")
		if err := store.UpsertItems(ctx, []model.Item{episode}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("blocked episode save to %s = %v", tc.table, err)
		}
		exec("DROP TRIGGER block_episode_save")
		page, err := store.Changes(ctx, &revision, 0)
		if err != nil || len(page.Items) != 0 || page.NextRevision != revision {
			t.Fatalf("failed episode save advanced catalog: %+v, %v", page, err)
		}
	}
	if err := store.UpsertItems(ctx, []model.Item{episode}); err != nil {
		t.Fatal(err)
	}
	page, err := store.Changes(ctx, &revision, 0)
	if err != nil || len(page.Items) != 1 || page.NextRevision <= revision {
		t.Fatalf("episode change page = %+v, %v", page, err)
	}
	got := page.Items[0]
	if got.ID != episode.ID || got.Type != model.TypeEpisode || got.SeriesID != episode.SeriesID ||
		got.SeasonID != episode.SeasonID || got.SeasonNumber == nil || *got.SeasonNumber != 0 ||
		got.EpisodeNumber == nil || *got.EpisodeNumber != 0 || len(got.Sources) != 2 ||
		got.Sources[0].ID != "primary" || got.Sources[0].RuntimeTicks != 100 ||
		got.Sources[1].ID != "alternate" || got.Sources[1].RuntimeTicks != 200 || len(got.Sources[1].Streams) != 1 {
		t.Fatalf("episode after legacy upgrade = %+v", got)
	}
	state, err := store.LibraryState(ctx, "tv")
	if err != nil || state[episode.ID].SeriesID != episode.SeriesID || state[episode.ID].EpisodeNumber == nil ||
		*state[episode.ID].EpisodeNumber != 0 {
		t.Fatalf("episode scan state = %+v, %v", state, err)
	}

	exec("UPDATE items SET season_number = 'invalid season' WHERE id = 'original'")
	if state, err := store.LibraryState(ctx, "tv"); state != nil || err == nil || !strings.Contains(err.Error(), "scan library state") {
		t.Fatalf("corrupt TV number in library state = %+v, %v", state, err)
	}
	if badPage, err := store.Changes(ctx, &revision, 0); err == nil || len(badPage.Items) != 0 {
		t.Fatalf("corrupt TV number in changes = %+v, %v", badPage, err)
	}
}

func TestTVHierarchyMigrationReportsMissingItemsTable(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "incomplete.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.ensureTVColumns(context.Background()); err == nil || !strings.Contains(err.Error(), "migrate TV hierarchy") {
		t.Fatalf("missing items table = %v", err)
	}
}
