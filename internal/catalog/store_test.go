package catalog

import (
	"context"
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
	person := model.Person{ID: "person", Name: "One", Overview: "First", UpdatedAt: 1}
	if err := store.UpsertPerson(ctx, person); err != nil {
		t.Fatal(err)
	}
	person.Name = "Two"
	person.Overview = "Second"
	if err := store.UpsertPerson(ctx, person); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.LoadSnapshot(ctx)
	if err != nil || len(snapshot.People) != 1 ||
		snapshot.People[0].Name != "Two" || snapshot.People[0].Overview != "Second" {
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
			{ID: "s1", ItemID: id, Name: "Name", Container: "mkv", Size: 123, Path: "/volume1/media/a.mkv"},
		},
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

	state, err := store.LibraryState(ctx, "lib")
	if err != nil {
		t.Fatal(err)
	}
	if state["item-1"].Fingerprint != "fp-item-1" || state["item-1"].UpdatedAt != 100 {
		t.Fatalf("state = %+v", state)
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
		{"upsert genre", "item_genres", func(s *Store) error { return s.UpsertItems(ctx, []model.Item{fullItem("x")}) }},
		{"upsert tag", "item_tags", func(s *Store) error { return s.UpsertItems(ctx, []model.Item{fullItem("x")}) }},
		{"upsert studio", "item_studios", func(s *Store) error { return s.UpsertItems(ctx, []model.Item{fullItem("x")}) }},
		{"upsert person", "people", func(s *Store) error { return s.UpsertItems(ctx, []model.Item{fullItem("x")}) }},
		{"upsert people relation", "item_people", func(s *Store) error { return s.UpsertItems(ctx, []model.Item{fullItem("x")}) }},
		{"upsert image", "images", func(s *Store) error { return s.UpsertItems(ctx, []model.Item{fullItem("x")}) }},
		{"upsert source", "media_sources", func(s *Store) error { return s.UpsertItems(ctx, []model.Item{fullItem("x")}) }},
		{"delete relations", "item_genres", func(s *Store) error { return s.DeleteItems(ctx, []string{"x"}) }},
		{"delete tags", "item_tags", func(s *Store) error { return s.DeleteItems(ctx, []string{"x"}) }},
		{"delete studios", "item_studios", func(s *Store) error { return s.DeleteItems(ctx, []string{"x"}) }},
		{"delete people", "item_people", func(s *Store) error { return s.DeleteItems(ctx, []string{"x"}) }},
		{"delete images", "images", func(s *Store) error { return s.DeleteItems(ctx, []string{"x"}) }},
		{"delete sources", "media_sources", func(s *Store) error { return s.DeleteItems(ctx, []string{"x"}) }},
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
