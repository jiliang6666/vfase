package catalog

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"vfast/internal/model"
)

func newStore(t *testing.T) *Store {
	t.Helper()
	store, err := Open(filepath.Join(t.TempDir(), "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestStoreUpsertPerson(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	person := model.Person{
		ID: "person", Name: "One", Overview: "First",
		Tags: []string{"lead"}, ProviderIDs: map[string]string{"tmdb": "42"}, UpdatedAt: 1,
	}
	if err := store.UpsertPerson(ctx, person); err != nil {
		t.Fatal(err)
	}
	person.Name = "Two"
	person.Overview = "Second"
	person.Tags = []string{"updated"}
	if err := store.UpsertPerson(ctx, person); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.LoadSnapshot(ctx)
	if err != nil || len(snapshot.People) != 1 ||
		snapshot.People[0].Name != "Two" || snapshot.People[0].Overview != "Second" ||
		len(snapshot.People[0].Tags) != 1 || snapshot.People[0].Tags[0] != "updated" ||
		snapshot.People[0].ProviderIDs["tmdb"] != "42" {
		t.Fatalf("people = %+v err=%v", snapshot.People, err)
	}
}

func fullItem(id string) model.Item {
	return model.Item{
		ID:              id,
		LibraryID:       "lib",
		RootPath:        "/volume1/media",
		Type:            model.TypeMovie,
		Name:            "Name " + id,
		OriginalTitle:   "Original",
		SortName:        "Sort",
		Overview:        "Overview",
		ProductionYear:  2024,
		PremiereDate:    "2024-01-02",
		CommunityRating: 8.5,
		OfficialRating:  "R",
		RuntimeTicks:    6000000000,
		Container:       "mkv",
		SizeBytes:       123,
		Path:            "/volume1/media/" + id + ".mkv",
		Folder:          "/volume1/media",
		DateCreated:     "2024-01-02T03:04:05Z",
		DateModified:    "2024-01-03T03:04:05Z",
		Series:          "Series",
		CollectionType:  "Movies",
		ProviderIDs:     map[string]string{"tmdb": "42"},
		Tags:            []string{"tag-a", "tag-b"},
		Fingerprint:     "fp-" + id,
		UpdatedAt:       100,
		Genres:          []string{"Drama", "Romance"},
		Studios:         []string{"Studio A"},
		People: []model.ItemPerson{
			{PersonID: "p1", Name: "Actor One", Type: model.RoleActor, Role: "Lead", SortOrder: 0},
			{PersonID: "p2", Name: "Director Two", Type: model.RoleDirector, SortOrder: 1},
		},
		Images: []model.Image{
			{Type: model.ImagePrimary, Index: 0, Path: "/img/poster.jpg", SizeBytes: 10, MtimeNS: 20, ETag: "e1", Source: "folder"},
			{Type: model.ImageBackdrop, Index: 0, Path: "/img/fanart.jpg", SizeBytes: 11, MtimeNS: 21, ETag: "e2", Source: "folder"},
		},
		Sources: []model.MediaSource{
			{
				ID: "s1", ItemID: id, Name: "Name", Container: "mkv", Size: 123, Bitrate: 4500000, Path: "/volume1/media/a.mkv",
				Streams: []model.MediaStream{
					{ItemID: id, SourceID: "s1", Index: 0, Type: "Video", Codec: "h264", Width: 1920, Height: 1080, AverageFrameRate: 23.976, RealFrameRate: 24, DisplayTitle: "1080p H264", IsDefault: true},
					{ItemID: id, SourceID: "s1", Index: 1, Type: "Audio", Codec: "aac", Language: "jpn", Channels: 2, DisplayTitle: "Japanese AAC 2ch", IsDefault: true},
					{ItemID: id, SourceID: "s1", Index: 2, Type: "Subtitle", Codec: "srt", Language: "chi", ExternalPath: "/volume1/media/a.chi.srt", IsExternal: true, DisplayTitle: "CHI · SRT"},
				},
			},
		},
	}
}

func TestChangeRevisionsAreMonotonic(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	first, err := store.NextChangeRevisions(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if first <= 0 {
		t.Fatalf("first revision = %d", first)
	}
	items := []model.Item{fullItem("revision-a"), fullItem("revision-b")}
	if err := store.UpsertItems(ctx, items); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.LoadSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]int64{}
	for _, item := range snapshot.Items {
		got[item.ID] = item.ChangeRevision
	}
	if got["revision-a"] != first+2 || got["revision-b"] != first+3 {
		t.Fatalf("revisions = %+v", got)
	}
	next, err := store.NextChangeRevisions(ctx, 1)
	if err != nil || next != first+4 {
		t.Fatalf("next revision = %d, err=%v, want %d", next, err, first+4)
	}
}

func TestChangesCursorUsesCommittedWatermark(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	if err := store.UpsertItems(ctx, []model.Item{
		fullItem("changes-a"),
		fullItem("changes-b"),
	}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.LoadSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	revisions := make(map[string]int64, len(snapshot.Items))
	for _, item := range snapshot.Items {
		revisions[item.ID] = item.ChangeRevision
	}
	firstRevision := revisions["changes-a"]
	if firstRevision == 0 || revisions["changes-b"] <= firstRevision {
		t.Fatalf("revisions = %+v", revisions)
	}

	legacy, err := store.Changes(ctx, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(legacy.Items) != 2 || legacy.NextRevision != revisions["changes-b"] {
		t.Fatalf("legacy changes = %+v", legacy)
	}
	if len(legacy.Items[0].Genres) == 0 || len(legacy.Items[0].People) == 0 {
		t.Fatalf("change relations not attached: %+v", legacy.Items[0])
	}

	afterFirst := firstRevision
	page, err := store.Changes(ctx, &afterFirst, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].ID != "changes-b" ||
		page.NextRevision != revisions["changes-b"] {
		t.Fatalf("after first = %+v", page)
	}

	updated := fullItem("changes-a")
	updated.Name = "Updated A"
	if err := store.UpsertItems(ctx, []model.Item{updated}); err != nil {
		t.Fatal(err)
	}
	afterAll := revisions["changes-b"]
	page, err = store.Changes(ctx, &afterAll, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.Items[0].ID != "changes-a" ||
		page.Items[0].Name != "Updated A" || page.NextRevision <= afterAll {
		t.Fatalf("update changes = %+v", page)
	}

	ahead := int64(9999)
	page, err = store.Changes(ctx, &ahead, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 0 || page.NextRevision != revisions["changes-b"]+1 {
		t.Fatalf("ahead cursor = %+v", page)
	}
}

func TestMigrateIdempotent(t *testing.T) {
	store := newStore(t)
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	var tables int
	if err := store.DB().QueryRow(`
SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name IN
('items','people','item_people','item_genres','item_tags','item_studios','images',
 'media_sources','scan_runs','plans','plan_steps','operations','item_aliases','identity_merges')`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if tables != 14 {
		t.Fatalf("tables = %d", tables)
	}
	var migrations int
	if err := store.DB().QueryRow(`SELECT COUNT(*) FROM schema_migrations`).Scan(&migrations); err != nil {
		t.Fatal(err)
	}
	if migrations != 1 {
		t.Fatalf("migrations = %d", migrations)
	}
}

func TestUpsertAndLoadSnapshot(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	item := fullItem("item-1")
	if err := store.UpsertItems(ctx, []model.Item{item}); err != nil {
		t.Fatal(err)
	}

	snapshot, err := store.LoadSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Items) != 1 || len(snapshot.People) != 2 {
		t.Fatalf("snapshot sizes = %d/%d", len(snapshot.Items), len(snapshot.People))
	}
	got := snapshot.Items[0]
	if got.ID != item.ID || got.Name != item.Name || got.Overview != item.Overview ||
		got.ProductionYear != 2024 || got.RuntimeTicks != item.RuntimeTicks ||
		got.CommunityRating != 8.5 || got.ProviderIDs["tmdb"] != "42" {
		t.Fatalf("scalar roundtrip mismatch: %+v", got)
	}
	if len(got.Genres) != 2 || len(got.Tags) != 2 || len(got.Studios) != 1 {
		t.Fatalf("dimension roundtrip = %v/%v/%v", got.Genres, got.Tags, got.Studios)
	}
	if len(got.People) != 2 || got.People[0].Name == "" || len(got.Images) != 2 || len(got.Sources) != 1 {
		t.Fatalf("relations roundtrip = %+v / %+v / %+v", got.People, got.Images, got.Sources)
	}
	if got.Sources[0].Bitrate != 4500000 || len(got.Sources[0].Streams) != 3 ||
		got.Sources[0].Streams[0].Width != 1920 || !got.Sources[0].Streams[2].IsExternal {
		t.Fatalf("media streams roundtrip = %+v", got.Sources[0])
	}

	state, err := store.LibraryState(ctx, "lib")
	if err != nil {
		t.Fatal(err)
	}
	if state["item-1"].Fingerprint != "fp-item-1" || state["item-1"].UpdatedAt != 100 {
		t.Fatalf("state = %+v", state)
	}
	if state["item-1"].Path != "/volume1/media/item-1.mkv" {
		t.Fatalf("state path = %q", state["item-1"].Path)
	}
}

func TestUpsertReplacesRelations(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	item := fullItem("item-1")
	if err := store.UpsertItems(ctx, []model.Item{item}); err != nil {
		t.Fatal(err)
	}

	updated := fullItem("item-1")
	updated.Name = "Updated"
	updated.Genres = []string{"Comedy"}
	updated.Tags = nil
	updated.Studios = nil
	updated.People = []model.ItemPerson{{PersonID: "p3", Name: "Writer Three", Type: model.RoleWriter}}
	updated.Images = nil
	updated.Sources = nil
	updated.ProviderIDs = nil
	updated.UpdatedAt = 200
	if err := store.UpsertItems(ctx, []model.Item{updated}); err != nil {
		t.Fatal(err)
	}

	snapshot, err := store.LoadSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := snapshot.Items[0]
	if got.Name != "Updated" || len(got.Genres) != 1 || got.Genres[0] != "Comedy" {
		t.Fatalf("updated item = %+v", got)
	}
	if len(got.Tags) != 0 || len(got.Studios) != 0 || len(got.Images) != 0 || len(got.Sources) != 0 {
		t.Fatalf("stale children remain: %+v", got)
	}
	if len(got.People) != 1 || got.People[0].Name != "Writer Three" {
		t.Fatalf("people = %+v", got.People)
	}
	if got.ProviderIDs != nil {
		t.Fatalf("provider ids should be nil, got %v", got.ProviderIDs)
	}
	// 旧人物保留在 people 表，但不再与条目关联。
	if len(snapshot.People) != 3 {
		t.Fatalf("people table = %+v", snapshot.People)
	}
}

func TestDeleteItems(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	if err := store.UpsertItems(ctx, []model.Item{fullItem("a"), fullItem("b")}); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteItems(ctx, []string{"a"}); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteItems(ctx, nil); err != nil {
		t.Fatalf("empty delete: %v", err)
	}
	snapshot, err := store.LoadSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Items) != 1 || snapshot.Items[0].ID != "b" {
		t.Fatalf("items after delete = %+v", snapshot.Items)
	}
	for _, table := range []string{"item_genres", "item_tags", "item_studios", "item_people", "images", "media_sources"} {
		var count int
		if err := store.DB().QueryRow(`SELECT COUNT(*) FROM ` + table + ` WHERE item_id='a'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("%s still has %d rows for deleted item", table, count)
		}
	}
}

func TestDeleteLibrary(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	removed := fullItem("removed")
	kept := fullItem("kept")
	kept.LibraryID = "other"
	kept.People = []model.ItemPerson{{PersonID: "p3", Name: "Actor Three", Type: model.RoleActor}}
	if err := store.UpsertItems(ctx, []model.Item{removed, kept}); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		`INSERT INTO libraries(id, name, enabled, updated_at) VALUES('lib', 'Lib', 1, 1)`,
		`INSERT INTO library_roots(library_id, path, position) VALUES('lib', '/media', 0)`,
		`INSERT INTO scan_runs(library_id, started_at, finished_at, stats) VALUES('lib', 1, 2, '{}')`,
		`INSERT INTO plans(id, library_id, status, created_at) VALUES('plan-1', 'lib', 'done', 1)`,
		`INSERT INTO plan_steps(id, plan_id, seq, kind, item_id, state) VALUES('step-1', 'plan-1', 0, 'delete', 'removed', 'done')`,
		`INSERT INTO operations(plan_id, kind, item_id, at) VALUES('plan-1', 'delete', 'removed', 1)`,
		`INSERT INTO operations(kind, item_id, at) VALUES('delete', 'removed', 2)`,
		`INSERT INTO item_aliases(alias_id, item_id, reason, created_at) VALUES('alias-1', 'removed', 'test', 1)`,
		`INSERT INTO identity_merges(alias_id, item_id, reason, created_at) VALUES('alias-1', 'removed', 'test', 1)`,
		`INSERT INTO person_images(person_id, image_type, path, etag) VALUES('p1', 'primary', '/p1.jpg', 'e1')`,
	} {
		if _, err := store.DB().Exec(query); err != nil {
			t.Fatal(err)
		}
	}

	ids, err := store.DeleteLibrary(ctx, "lib")
	if err != nil {
		t.Fatal(err)
	}
	if len(ids) != 1 || ids[0] != "removed" {
		t.Fatalf("deleted ids = %v", ids)
	}
	snapshot, err := store.LoadSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Items) != 1 || snapshot.Items[0].ID != "kept" {
		t.Fatalf("items after library delete = %+v", snapshot.Items)
	}
	if len(snapshot.People) != 1 || snapshot.People[0].ID != "p3" {
		t.Fatalf("people after library delete = %+v", snapshot.People)
	}
	for _, check := range []struct {
		query string
		args  []any
	}{
		{`SELECT COUNT(*) FROM items WHERE library_id='lib'`, nil},
		{`SELECT COUNT(*) FROM libraries WHERE id='lib'`, nil},
		{`SELECT COUNT(*) FROM library_roots WHERE library_id='lib'`, nil},
		{`SELECT COUNT(*) FROM scan_runs WHERE library_id='lib'`, nil},
		{`SELECT COUNT(*) FROM plans WHERE library_id='lib'`, nil},
		{`SELECT COUNT(*) FROM plan_steps WHERE plan_id='plan-1'`, nil},
		{`SELECT COUNT(*) FROM operations`, nil},
		{`SELECT COUNT(*) FROM item_aliases WHERE item_id='removed'`, nil},
		{`SELECT COUNT(*) FROM identity_merges WHERE item_id='removed'`, nil},
		{`SELECT COUNT(*) FROM person_images WHERE person_id='p1'`, nil},
		{`SELECT COUNT(*) FROM people WHERE id IN ('p1','p2')`, nil},
	} {
		var count int
		if err := store.DB().QueryRow(check.query, check.args...).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 0 {
			t.Fatalf("library data remains for %q: %d", check.query, count)
		}
	}
	if _, err := store.DeleteLibrary(ctx, ""); err == nil {
		t.Fatal("empty library id should fail")
	}
}

func TestNullOptionalFields(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	minimal := model.Item{
		ID: "min", LibraryID: "lib", RootPath: "/r", Type: model.TypeMovie,
		Name: "Min", Path: "/r/min.mkv", Folder: "/r", Fingerprint: "fp", UpdatedAt: 1,
	}
	if err := store.UpsertItems(ctx, []model.Item{minimal}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.LoadSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	got := snapshot.Items[0]
	if got.OriginalTitle != "" || got.Overview != "" || got.ProductionYear != 0 ||
		got.RuntimeTicks != 0 || got.CommunityRating != 0 || got.ProviderIDs != nil || got.Tags != nil {
		t.Fatalf("null fields = %+v", got)
	}
}

func TestLibraryStateAndEmptyOperations(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	if err := store.UpsertItems(ctx, nil); err != nil {
		t.Fatalf("empty upsert: %v", err)
	}
	state, err := store.LibraryState(ctx, "none")
	if err != nil || len(state) != 0 {
		t.Fatalf("empty state = %v %v", state, err)
	}
	item := fullItem("x")
	item.LibraryID = "other"
	if err := store.UpsertItems(ctx, []model.Item{item}); err != nil {
		t.Fatal(err)
	}
	state, _ = store.LibraryState(ctx, "other")
	if len(state) != 1 {
		t.Fatalf("other state = %+v", state)
	}
	state, _ = store.LibraryState(ctx, "lib")
	if len(state) != 0 {
		t.Fatalf("lib state should be empty: %+v", state)
	}
}

func TestScanRuns(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	if ts, err := store.LastScanAt(ctx); err != nil || ts != 0 {
		t.Fatalf("empty last scan = %d %v", ts, err)
	}
	start := time.Unix(1000, 0)
	if err := store.RecordScanRun(ctx, "lib", start, time.Unix(1010, 0), ScanStats{Added: 1}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordScanRun(ctx, "lib", start, time.Unix(1020, 0), ScanStats{Updated: 2}); err != nil {
		t.Fatal(err)
	}
	ts, err := store.LastScanAt(ctx)
	if err != nil || ts != 1020 {
		t.Fatalf("last scan = %d %v", ts, err)
	}
}

func TestOpenFailure(t *testing.T) {
	if store, err := Open(filepath.Join(t.TempDir(), "missing-dir", "catalog.db")); err == nil {
		store.Close()
		t.Fatal("open in missing directory should fail")
	}
}

func TestClosedStoreErrors(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx); err == nil {
		t.Fatal("migrate on closed store should fail")
	}
	if _, err := store.LibraryState(ctx, "lib"); err == nil {
		t.Fatal("library state on closed store should fail")
	}
	if err := store.UpsertItems(ctx, []model.Item{fullItem("x")}); err == nil {
		t.Fatal("upsert on closed store should fail")
	}
	if err := store.DeleteItems(ctx, []string{"x"}); err == nil {
		t.Fatal("delete on closed store should fail")
	}
	if err := store.UpdateSidecarStates(ctx, map[string]string{"x": "state"}); err == nil {
		t.Fatal("sidecar state update on closed store should fail")
	}
	if first, err := store.NextChangeRevisions(ctx, 1); err == nil || first != 0 {
		t.Fatalf("revision reservation on closed store = %d, %v", first, err)
	}
	if _, err := store.Changes(ctx, nil, 0); err == nil {
		t.Fatal("changes on closed store should fail")
	}
	if _, err := store.DeleteLibrary(ctx, "lib"); err == nil {
		t.Fatal("library delete on closed store should fail")
	}
	if err := store.UpsertPerson(ctx, model.Person{ID: "person", Name: "Person"}); err == nil {
		t.Fatal("person upsert on closed store should fail")
	}
	if _, err := store.LoadSnapshot(ctx); err == nil {
		t.Fatal("snapshot on closed store should fail")
	}
	if err := store.RecordScanRun(ctx, "lib", time.Now(), time.Now(), ScanStats{}); err == nil {
		t.Fatal("record scan on closed store should fail")
	}
	if _, err := store.LastScanAt(ctx); err == nil {
		t.Fatal("last scan on closed store should fail")
	}
}

func TestSchemaFailureBranches(t *testing.T) {
	ctx := context.Background()
	cases := []struct {
		name string
		drop string
		call func(*Store) error
	}{
		{"library state", "items", func(s *Store) error { _, err := s.LibraryState(ctx, "lib"); return err }},
		{"load items", "items", func(s *Store) error { _, err := s.LoadSnapshot(ctx); return err }},
		{"load people", "people", func(s *Store) error { _, err := s.LoadSnapshot(ctx); return err }},
		{"attach relations", "item_genres", func(s *Store) error { _, err := s.LoadSnapshot(ctx); return err }},
		{"attach people", "item_people", func(s *Store) error { _, err := s.LoadSnapshot(ctx); return err }},
		{"attach images", "images", func(s *Store) error { _, err := s.LoadSnapshot(ctx); return err }},
		{"attach sources", "media_sources", func(s *Store) error { _, err := s.LoadSnapshot(ctx); return err }},
		{"attach streams", "media_streams", func(s *Store) error { _, err := s.LoadSnapshot(ctx); return err }},
		{"upsert genre", "item_genres", func(s *Store) error { return s.UpsertItems(ctx, []model.Item{fullItem("x")}) }},
		{"upsert tag", "item_tags", func(s *Store) error { return s.UpsertItems(ctx, []model.Item{fullItem("x")}) }},
		{"upsert studio", "item_studios", func(s *Store) error { return s.UpsertItems(ctx, []model.Item{fullItem("x")}) }},
		{"upsert person", "people", func(s *Store) error { return s.UpsertItems(ctx, []model.Item{fullItem("x")}) }},
		{"upsert people relation", "item_people", func(s *Store) error { return s.UpsertItems(ctx, []model.Item{fullItem("x")}) }},
		{"upsert image", "images", func(s *Store) error { return s.UpsertItems(ctx, []model.Item{fullItem("x")}) }},
		{"upsert source", "media_sources", func(s *Store) error { return s.UpsertItems(ctx, []model.Item{fullItem("x")}) }},
		{"upsert stream", "media_streams", func(s *Store) error { return s.UpsertItems(ctx, []model.Item{fullItem("x")}) }},
		{"delete relations", "item_genres", func(s *Store) error { return s.DeleteItems(ctx, []string{"x"}) }},
		{"delete tags", "item_tags", func(s *Store) error { return s.DeleteItems(ctx, []string{"x"}) }},
		{"delete studios", "item_studios", func(s *Store) error { return s.DeleteItems(ctx, []string{"x"}) }},
		{"delete people", "item_people", func(s *Store) error { return s.DeleteItems(ctx, []string{"x"}) }},
		{"delete images", "images", func(s *Store) error { return s.DeleteItems(ctx, []string{"x"}) }},
		{"delete sources", "media_sources", func(s *Store) error { return s.DeleteItems(ctx, []string{"x"}) }},
		{"delete streams", "media_streams", func(s *Store) error { return s.DeleteItems(ctx, []string{"x"}) }},
		{"delete item", "items", func(s *Store) error { return s.DeleteItems(ctx, []string{"x"}) }},
		{"record scan", "scan_runs", func(s *Store) error {
			return s.RecordScanRun(ctx, "lib", time.Now(), time.Now(), ScanStats{})
		}},
		{"last scan", "scan_runs", func(s *Store) error { _, err := s.LastScanAt(ctx); return err }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := newStore(t)
			if _, err := store.DB().Exec(`DROP TABLE ` + tc.drop); err != nil {
				t.Fatal(err)
			}
			if err := tc.call(store); err == nil {
				t.Fatalf("%s should fail after dropping %s", tc.name, tc.drop)
			}
		})
	}
}

func TestMigrateAddsMissingMediaSourceBitrateColumn(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "legacy.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.DB().Exec(`CREATE TABLE media_sources (id TEXT PRIMARY KEY, item_id TEXT NOT NULL, name TEXT, container TEXT, size INTEGER, path TEXT)`); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`INSERT INTO media_sources(id, item_id, bitrate) VALUES('s1','i1',999)`); err != nil {
		t.Fatalf("bitrate column missing after migration: %v", err)
	}
	if err := store.ensureColumn(context.Background(), "missing_table", "col", "TEXT"); err == nil {
		t.Fatal("ensureColumn on missing table should fail")
	}
	if err := store.ensureColumn(context.Background(), "media_sources", "bad col", "INVALID("); err == nil {
		t.Fatal("ensureColumn with invalid column spec should fail")
	}
	if err := store.ensureColumn(context.Background(), "media_sources", "bitrate", "INTEGER"); err != nil {
		t.Fatalf("idempotent ensureColumn failed: %v", err)
	}
	if _, err := store.DB().Exec(`DROP TABLE media_sources`); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.ensureColumn(context.Background(), "media_sources", "bitrate", "INTEGER"); err == nil {
		t.Fatal("ensureColumn on closed db should fail")
	}

	corrupt := newStore(t)
	if err := corrupt.UpsertItems(context.Background(), []model.Item{fullItem("i1")}); err != nil {
		t.Fatal(err)
	}
	if _, err := corrupt.DB().Exec(`DROP TABLE media_streams; CREATE TABLE media_streams (item_id TEXT, source_id TEXT, stream_index TEXT, stream_type TEXT, codec TEXT, language TEXT, display_title TEXT, width INT, height INT, channels INT, bitrate INT, avg_frame_rate REAL, real_frame_rate REAL, external_path TEXT, is_external INT, is_default INT); INSERT INTO media_streams(item_id, source_id, stream_index, stream_type, width, height, channels, bitrate, avg_frame_rate, real_frame_rate, is_external, is_default) VALUES('i1','s1','bad','Video',0,0,0,0,0,0,0,0)`); err != nil {
		t.Fatal(err)
	}
	if _, err := corrupt.LoadSnapshot(context.Background()); err == nil {
		t.Fatal("LoadSnapshot with corrupted media_streams row should fail")
	}
}

func TestMigrateAddsMissingSidecarStateColumn(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "legacy-sidecar.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.DB().Exec(`
CREATE TABLE items (
  id TEXT PRIMARY KEY,
  library_id TEXT NOT NULL,
  root_path TEXT NOT NULL,
  type TEXT NOT NULL,
  name TEXT NOT NULL,
  original_title TEXT,
  sort_name TEXT,
  overview TEXT,
  production_year INTEGER,
  premiere_date TEXT,
  community_rating REAL,
  official_rating TEXT,
  runtime_ticks INTEGER,
  container TEXT,
  size_bytes INTEGER,
  path TEXT NOT NULL,
  folder TEXT NOT NULL,
  date_created TEXT,
  date_modified TEXT,
  nfo_path TEXT,
  series TEXT,
  collection_type TEXT,
  provider_ids TEXT,
  tags TEXT,
  fingerprint TEXT NOT NULL,
  change_revision INTEGER NOT NULL DEFAULT 0,
  updated_at INTEGER NOT NULL
)`); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate legacy catalog: %v", err)
	}
	if _, err := store.DB().Exec(`
INSERT INTO items(
  id, library_id, root_path, type, name, path, folder, nfo_path,
  fingerprint, change_revision, updated_at, sidecar_state
) VALUES('legacy-item','lib','/media','Movie','Legacy','/media/legacy.mkv','/media',
  '/media/legacy.nfo','fp',1,1,'{"json":{"size":1,"mtime_ns":2,"sha256":"abc"}}')`); err != nil {
		t.Fatalf("sidecar_state column missing after migration: %v", err)
	}
	state, err := store.LibraryState(context.Background(), "lib")
	if err != nil {
		t.Fatalf("LibraryState after migration: %v", err)
	}
	if got := state["legacy-item"].SidecarState; got == "" {
		t.Fatalf("sidecar state was not read after migration: %+v", state)
	}
}

func TestMigrateDropsLegacyUniquePeopleNameIndexAndAllowsHomonyms(t *testing.T) {
	store, err := Open(filepath.Join(t.TempDir(), "legacy-people.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if _, err := store.DB().Exec(`
CREATE TABLE people (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  original_name TEXT,
  overview TEXT,
  birth_date TEXT,
  gender TEXT,
  folder TEXT,
  image_path TEXT,
  updated_at INTEGER NOT NULL
);
CREATE UNIQUE INDEX idx_people_name ON people(name);`); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := fullItem("homonym-1")
	first.People = []model.ItemPerson{{PersonID: "p-hom-1", Name: "Same Name", Type: model.RoleActor}}
	second := fullItem("homonym-2")
	second.Path = "/media/homonym-2/homonym-2.mkv"
	second.Sources[0].ID = "src-homonym-2"
	second.Sources[0].ItemID = "homonym-2"
	second.Sources[0].Streams[0].ItemID = "homonym-2"
	second.Sources[0].Streams[0].SourceID = "src-homonym-2"
	second.People = []model.ItemPerson{{PersonID: "p-hom-2", Name: "Same Name", Type: model.RoleActor}}
	if err := store.UpsertItems(context.Background(), []model.Item{first, second}); err != nil {
		t.Fatalf("homonym people upsert failed: %v", err)
	}
	snap, err := store.LoadSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.People) != 2 {
		t.Fatalf("people = %d, want 2 homonyms", len(snap.People))
	}

	// Update existing item (re-uses prepared statements cleanly) and verify closed store fails cleanly.
	first.Name = "Homonym Updated"
	if err := store.UpsertItems(context.Background(), []model.Item{first}); err != nil {
		t.Fatalf("update existing item failed: %v", err)
	}
	if err := store.DeleteItems(context.Background(), nil); err != nil {
		t.Fatalf("empty DeleteItems should be no-op: %v", err)
	}

	droppedStore := newStore(t)
	if _, err := droppedStore.DB().Exec(`DROP TABLE item_genres`); err != nil {
		t.Fatal(err)
	}
	if err := droppedStore.UpsertItems(context.Background(), []model.Item{fullItem("i-drop")}); err == nil {
		t.Fatal("UpsertItems with dropped child table should fail cleanly")
	}
	if err := droppedStore.DeleteItems(context.Background(), []string{"i-drop"}); err == nil {
		t.Fatal("DeleteItems with dropped child table should fail cleanly")
	}
	trigStore := newStore(t)
	if _, err := trigStore.DB().Exec(`CREATE TRIGGER deny_genre BEFORE INSERT ON item_genres BEGIN SELECT RAISE(ABORT, 'denied'); END`); err != nil {
		t.Fatal(err)
	}
	if err := trigStore.UpsertItems(context.Background(), []model.Item{fullItem("i-trig")}); err == nil {
		t.Fatal("UpsertItems trigger abort on item_genres should fail")
	}

	_ = store.Close()
	if err := store.UpsertItems(context.Background(), []model.Item{first}); err == nil {
		t.Fatal("UpsertItems on closed store should fail")
	}
	if err := store.DeleteItems(context.Background(), []string{first.ID}); err == nil {
		t.Fatal("DeleteItems on closed store should fail")
	}
	if _, err := store.DeleteLibrary(context.Background(), "lib"); err == nil {
		t.Fatal("DeleteLibrary on closed store should fail")
	}
	if err := store.RecordScanRun(context.Background(), "lib", time.Time{}, time.Time{}, ScanStats{}); err == nil {
		t.Fatal("RecordScanRun on closed store should fail")
	}
	if _, err := store.LibraryState(context.Background(), "lib"); err == nil {
		t.Fatal("LibraryState on closed store should fail")
	}
	if _, err := store.LoadSnapshot(context.Background()); err == nil {
		t.Fatal("LoadSnapshot on closed store should fail")
	}
	if _, err := Open(t.TempDir()); err == nil {
		t.Fatal("Open on directory should fail")
	}
	filePath := filepath.Join(t.TempDir(), "blocker")
	_ = os.WriteFile(filePath, []byte("x"), 0o600)
	if _, err := Open(filepath.Join(filePath, "catalog.db")); err == nil {
		t.Fatal("Open beneath file should fail")
	}
}
