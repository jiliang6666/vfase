package scanner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vfast/internal/model"
	"vfast/internal/sidecar"
)

func TestScannerMetadataWriters(t *testing.T) {
	dir, store := setup(t)
	root := filepath.Join(dir, "media")
	folder := filepath.Join(root, "META-001")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(folder, "META-001.mkv")
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "META-001.nfo"), []byte(sampleNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	scanner := New(store, "nfo", 1, slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelError})))
	lib := Library{ID: "lib", Name: "Lib", Roots: []string{root}}
	if _, err := scanner.ScanLibrary(context.Background(), lib, nil); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.LoadSnapshot(context.Background())
	if err != nil || len(snapshot.Items) != 1 {
		t.Fatalf("snapshot = %+v err=%v", snapshot, err)
	}
	item := snapshot.Items[0]
	if got := scanner.sidecarPath(item); got != filepath.Join(folder, "META-001.nfo") {
		t.Fatalf("sidecar path = %s", got)
	}
	meta := &sidecar.Metadata{Title: "Updated", Overview: "New overview", Tags: []string{"tag"}}
	if err := scanner.WriteItemMetadata(context.Background(), item, meta); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(folder, "META-001.nfo"))
	if err != nil || !containsString(string(data), "Updated") {
		t.Fatalf("nfo = %s err=%v", data, err)
	}
	item.Name = "Persisted"
	if err := scanner.PersistItem(context.Background(), item); err != nil {
		t.Fatal(err)
	}
	if err := scanner.UpdatePerson(context.Background(), model.Person{
		ID: "person", Name: "Person", Overview: "Overview", UpdatedAt: 1,
	}); err != nil {
		t.Fatal(err)
	}
	people, err := store.LoadSnapshot(context.Background())
	found := false
	for _, person := range people.People {
		if person.ID == "person" && person.Overview == "Overview" {
			found = true
		}
	}
	if err != nil || !found {
		t.Fatalf("people = %+v err=%v", people.People, err)
	}
	if err := scanner.WriteItemMetadata(context.Background(), model.Item{}, meta); err == nil {
		t.Fatal("empty folder should fail")
	}
	if _, err := scanner.DeleteLibrary(context.Background(), "lib"); err != nil {
		t.Fatal(err)
	}
}

func TestSidecarPathFallbacks(t *testing.T) {
	dir := t.TempDir()
	folder := filepath.Join(dir, "folder")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	item := model.Item{Path: filepath.Join(folder, "stem.mkv"), Folder: folder}
	nfoScanner := New(nil, "nfo", 1, slog.Default())
	if got := nfoScanner.sidecarPath(item); got != filepath.Join(folder, "movie.nfo") {
		t.Fatalf("nfo fallback = %s", got)
	}
	jsonScanner := New(nil, "json", 1, slog.Default())
	if got := jsonScanner.sidecarPath(item); got != filepath.Join(folder, "movie.json") {
		t.Fatalf("json fallback = %s", got)
	}
	if err := os.WriteFile(filepath.Join(folder, "movie.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := jsonScanner.sidecarPath(item); got != filepath.Join(folder, "movie.json") {
		t.Fatalf("existing json = %s", got)
	}
}

func TestWriteItemMetadataUsesScannedSidecarAndPreservesMode(t *testing.T) {
	dir, store := setup(t)
	root := filepath.Join(dir, "media")
	folder := filepath.Join(root, "ZZ-001")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "ZZ-001.mkv"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	stemNFO := filepath.Join(folder, "ZZ-001.nfo")
	movieNFO := filepath.Join(folder, "movie.nfo")
	if err := os.WriteFile(stemNFO, []byte(sampleNFO), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(movieNFO, []byte(`<movie><title>Movie fallback</title></movie>`), 0o644); err != nil {
		t.Fatal(err)
	}
	scanner := New(store, "nfo", 1, quietLogger())
	lib := Library{ID: "lib", Roots: []string{root}}
	if result, err := scanner.ScanLibrary(context.Background(), lib, nil); err != nil || result.Stats.Added != 1 {
		t.Fatalf("scan = %+v, %v", result.Stats, err)
	}
	snapshot, err := store.LoadSnapshot(context.Background())
	if err != nil || len(snapshot.Items) != 1 {
		t.Fatalf("snapshot = %+v, %v", snapshot, err)
	}
	item := snapshot.Items[0]
	if item.NFOPath != stemNFO {
		t.Fatalf("selected sidecar = %q, want %q", item.NFOPath, stemNFO)
	}
	if err := scanner.WriteItemMetadata(context.Background(), item,
		&sidecar.Metadata{Title: "Updated authority"}); err != nil {
		t.Fatal(err)
	}
	stemData, err := os.ReadFile(stemNFO)
	if err != nil || !containsString(string(stemData), "Updated authority") {
		t.Fatalf("stem sidecar = %s, %v", stemData, err)
	}
	movieData, err := os.ReadFile(movieNFO)
	if err != nil || !containsString(string(movieData), "Movie fallback") || containsString(string(movieData), "Updated authority") {
		t.Fatalf("movie sidecar changed = %s, %v", movieData, err)
	}
	info, err := os.Stat(stemNFO)
	if err != nil || info.Mode().Perm() != 0o640 {
		t.Fatalf("sidecar mode = %v, %v", info.Mode().Perm(), err)
	}
	if _, err := scanner.ScanLibrary(context.Background(), lib, nil); err != nil {
		t.Fatal(err)
	}
	snapshot, err = store.LoadSnapshot(context.Background())
	if err != nil || snapshot.Items[0].Name != "Updated authority" {
		t.Fatalf("rescanned item = %+v, %v", snapshot.Items, err)
	}
}

func TestReadMetadataStemWinsRegardlessOfEnumeration(t *testing.T) {
	dir := t.TempDir()
	stem := filepath.Join(dir, "ZZ-002.nfo")
	movie := filepath.Join(dir, "movie.nfo")
	if err := os.WriteFile(stem, []byte(`<movie><title>Stem</title></movie>`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(movie, []byte(`<movie><title>Movie</title></movie>`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, docs := range [][]dirEntry{
		{{path: movie, size: 1, mtime: 1}, {path: stem, size: 1, mtime: 1}},
		{{path: stem, size: 1, mtime: 1}, {path: movie, size: 1, mtime: 1}},
	} {
		meta, doc, err := readMetadata(candidate{docs: docs}, "ZZ-002", "nfo")
		if err != nil || meta == nil || meta.Title != "Stem" || doc.path != stem {
			t.Fatalf("metadata = %+v doc=%+v err=%v", meta, doc, err)
		}
	}
}

func TestWriteItemMetadataDefaultModeAndChmodFailure(t *testing.T) {
	dir, store := setup(t)
	scanner := New(store, "nfo", 1, quietLogger())
	folder := filepath.Join(dir, "new")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	item := model.Item{
		ID: "new-item", LibraryID: "lib", Type: model.TypeMovie, Name: "New",
		Path: filepath.Join(folder, "new.mkv"), Folder: folder, UpdatedAt: 1,
	}
	if err := scanner.WriteItemMetadata(context.Background(), item,
		&sidecar.Metadata{Title: "New title"}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(folder, "movie.nfo")
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o644 {
		t.Fatalf("new sidecar mode = %v, %v", info.Mode().Perm(), err)
	}
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	previousChmod := sidecarChmod
	sidecarChmod = func(*os.File, os.FileMode) error {
		return errors.New("injected chmod failure")
	}
	defer func() { sidecarChmod = previousChmod }()
	if err := scanner.WriteItemMetadata(context.Background(), item,
		&sidecar.Metadata{Title: "Must not replace"}); err == nil {
		t.Fatal("chmod failure should fail the write")
	}
	current, err := os.ReadFile(path)
	if err != nil || string(current) != string(original) {
		t.Fatalf("original sidecar changed after chmod failure: %s, %v", current, err)
	}
}

func TestWriteItemMetadataJSONAndFailures(t *testing.T) {
	dir, store := setup(t)
	scanner := New(store, "json", 1, slog.Default())
	ctx := context.Background()
	meta := &sidecar.Metadata{Title: "JSON title"}

	folder := filepath.Join(dir, "json")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	item := model.Item{
		ID: "json-item", LibraryID: "lib", Type: model.TypeMovie, Name: "JSON",
		Path: filepath.Join(folder, "json.mkv"), Folder: folder, UpdatedAt: 1,
	}
	if err := scanner.WriteItemMetadata(ctx, item, meta); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(folder, "movie.json"))
	if err != nil || !containsString(string(data), "JSON title") {
		t.Fatalf("json sidecar = %s err=%v", data, err)
	}

	if err := scanner.WriteItemMetadata(ctx, model.Item{
		Folder: filepath.Join(dir, "missing"), Path: filepath.Join(dir, "missing", "x.mkv"),
	}, meta); err == nil {
		t.Fatal("missing folder should fail")
	}

	renameFolder := filepath.Join(dir, "rename")
	if err := os.MkdirAll(filepath.Join(renameFolder, "movie.nfo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := scanner.WriteItemMetadata(ctx, model.Item{
		ID: "rename-item", Folder: renameFolder, Path: filepath.Join(renameFolder, "x.mkv"),
		NFOPath: filepath.Join(renameFolder, "movie.nfo"),
	}, meta); err == nil {
		t.Fatal("renaming over a directory should fail")
	}

	closedFolder := filepath.Join(dir, "closed")
	if err := os.MkdirAll(closedFolder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := scanner.WriteItemMetadata(ctx, model.Item{
		ID: "closed-item", Folder: closedFolder, Path: filepath.Join(closedFolder, "x.mkv"),
		NFOPath: filepath.Join(closedFolder, "movie.nfo"),
	}, meta); err == nil {
		t.Fatal("metadata write with closed catalog should fail")
	}
}

func TestWriteItemMetadataPreservesUnmodeledNFOFields(t *testing.T) {
	dir, store := setup(t)
	root := filepath.Join(dir, "preserve")
	folder := filepath.Join(root, "PRESERVE-001")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "PRESERVE-001.mkv"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(folder, "PRESERVE-001.nfo")
	if err := os.WriteFile(path, []byte(preserveNFO), 0o640); err != nil {
		t.Fatal(err)
	}
	scanner := New(store, "nfo", 1, quietLogger())
	if _, err := scanner.ScanLibrary(context.Background(), Library{ID: "lib", Roots: []string{root}}, nil); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.LoadSnapshot(context.Background())
	if err != nil || len(snapshot.Items) != 1 {
		t.Fatalf("snapshot = %+v, %v", snapshot, err)
	}
	if err := scanner.WriteItemMetadata(context.Background(), snapshot.Items[0],
		&sidecar.Metadata{
			Title: "Updated title", Overview: "Updated overview",
			Actor: []sidecar.PersonRef{{Name: "Actor Thumb", Role: "Role"}},
		}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, wanted := range []string{
		"Updated title", "preserved tagline", "2024-01-02 03:04:05",
		"<customtag>foo</customtag>", "https://example.com/wu.jpg",
	} {
		if !containsString(string(data), wanted) {
			t.Fatalf("preserved NFO missing %q:\n%s", wanted, data)
		}
	}
}

const preserveNFO = `<movie>
  <title>Old title</title>
  <plot>Old overview</plot>
  <tagline>preserved tagline</tagline>
  <dateadded>2024-01-02 03:04:05</dateadded>
  <actor><name>Actor Thumb</name><role>Role</role><thumb>https://example.com/wu.jpg</thumb><order>0</order></actor>
  <customtag>foo</customtag>
</movie>`

func TestWriteItemMetadataEmitsConfiguredFormats(t *testing.T) {
	dir, store := setup(t)
	root := filepath.Join(dir, "emit")
	folder := filepath.Join(root, "EMIT-001")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "EMIT-001.mkv"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "EMIT-001.nfo"), []byte(sampleNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	scanner := New(store, "nfo", 1, quietLogger())
	scanner.SetEmit([]string{"nfo", "json"})
	if _, err := scanner.ScanLibrary(context.Background(), Library{ID: "lib", Roots: []string{root}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(folder, "movie.json")); err != nil {
		t.Fatalf("scan did not emit configured JSON sidecar: %v", err)
	}
	snapshot, err := store.LoadSnapshot(context.Background())
	if err != nil || len(snapshot.Items) != 1 {
		t.Fatalf("snapshot = %+v, %v", snapshot, err)
	}
	meta := &sidecar.Metadata{Title: "Emitted", Overview: "Both formats", Extra: []string{"<customtag>keep</customtag>"}}
	if err := scanner.WriteItemMetadata(context.Background(), snapshot.Items[0], meta); err != nil {
		t.Fatal(err)
	}
	nfoData, err := os.ReadFile(filepath.Join(folder, "EMIT-001.nfo"))
	if err != nil || !containsString(string(nfoData), "Emitted") {
		t.Fatalf("nfo = %s, err=%v", nfoData, err)
	}
	jsonData, err := os.ReadFile(filepath.Join(folder, "movie.json"))
	if err != nil {
		t.Fatalf("json sidecar missing: %v", err)
	}
	var envelope struct {
		SchemaVersion int             `json:"schema_version"`
		Item          json.RawMessage `json:"item"`
	}
	if err := json.Unmarshal(jsonData, &envelope); err != nil || envelope.SchemaVersion != 1 {
		t.Fatalf("json sidecar = %s, err=%v", jsonData, err)
	}
	if !containsString(string(jsonData), "Both formats") {
		t.Fatalf("json sidecar missing emitted metadata: %s", jsonData)
	}
}

func TestWriteItemMetadataPreservesJSONUnknownFields(t *testing.T) {
	dir, store := setup(t)
	folder := filepath.Join(dir, "json-preserve")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(folder, "movie.json")
	raw := `{"schema_version":1,"type":"Movie","envelope_ext":{"owner":"test"},"item":{"title":"Old","custom_flag":{"enabled":true},"actors":[{"name":"Old Actor","thumb":"https://example.com/actor.jpg","person_ext":{"rank":2}}]}}`
	if err := os.WriteFile(path, []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	scanner := New(store, "json", 1, quietLogger())
	item := model.Item{
		ID: "json-preserve", LibraryID: "lib", Type: model.TypeMovie,
		Path: filepath.Join(folder, "json-preserve.mkv"), Folder: folder, NFOPath: path, UpdatedAt: 1,
	}
	if err := scanner.WriteItemMetadata(context.Background(), item, &sidecar.Metadata{
		Title: "New",
		Actor: []sidecar.PersonRef{{Name: "Old Actor"}},
	}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, wanted := range []string{"envelope_ext", "custom_flag", "person_ext", "example.com/actor.jpg"} {
		if !containsString(string(data), wanted) {
			t.Fatalf("JSON extension %q lost: %s", wanted, data)
		}
	}
}

func TestScanGeneratesEmittedSidecarsForExistingLibrary(t *testing.T) {
	dir, store := setup(t)
	root := filepath.Join(dir, "existing-emit")
	folder := filepath.Join(root, "EXIST-001")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "EXIST-001.mkv"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "EXIST-001.nfo"), []byte(sampleNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	scanner := New(store, "nfo", 1, quietLogger())
	if _, err := scanner.ScanLibrary(context.Background(), Library{ID: "lib", Roots: []string{root}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(folder, "movie.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected JSON before emit was enabled: %v", err)
	}
	scanner.SetEmit([]string{"json"})
	if _, err := scanner.ScanLibrary(context.Background(), Library{ID: "lib", Roots: []string{root}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(folder, "movie.json")); err != nil {
		t.Fatalf("existing library did not generate emitted JSON: %v", err)
	}
	before, err := store.LoadSnapshot(context.Background())
	if err != nil || len(before.Items) != 1 {
		t.Fatalf("snapshot before repeat scan = %+v, %v", before, err)
	}
	if _, err := scanner.ScanLibrary(context.Background(), Library{ID: "lib", Roots: []string{root}}, nil); err != nil {
		t.Fatal(err)
	}
	after, err := store.LoadSnapshot(context.Background())
	if err != nil || len(after.Items) != 1 {
		t.Fatalf("snapshot after repeat scan = %+v, %v", after, err)
	}
	if before.Items[0].ChangeRevision != after.Items[0].ChangeRevision {
		t.Fatalf("repeat scan rewrote item revision: %d -> %d",
			before.Items[0].ChangeRevision, after.Items[0].ChangeRevision)
	}
	jsonPath := filepath.Join(folder, "movie.json")
	if err := os.WriteFile(jsonPath, []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := scanner.ScanLibrary(context.Background(), Library{ID: "lib", Roots: []string{root}}, nil); err != nil {
		t.Fatal(err)
	}
	repaired, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(repaired) == "stale" || !containsString(string(repaired), "ABC-123") {
		t.Fatalf("stale emitted sidecar was not repaired: %s", repaired)
	}
	info, err := os.Stat(jsonPath)
	if err != nil {
		t.Fatal(err)
	}
	damaged := strings.Repeat("x", len(repaired))
	if err := os.WriteFile(jsonPath, []byte(damaged), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(jsonPath, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if _, err := scanner.ScanLibrary(context.Background(), Library{ID: "lib", Roots: []string{root}}, nil); err != nil {
		t.Fatal(err)
	}
	repaired, err = os.ReadFile(jsonPath)
	if err != nil {
		t.Fatal(err)
	}
	if !containsString(string(repaired), "ABC-123") {
		t.Fatalf("same-stat emitted sidecar damage was not repaired: %s", repaired)
	}
}

func TestStageSidecarTargetsRollsBackMultiFileFailure(t *testing.T) {
	dir := t.TempDir()
	first := filepath.Join(dir, "movie.nfo")
	second := filepath.Join(dir, "movie.json")
	if err := os.WriteFile(first, []byte("old nfo"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(second, []byte("old json"), 0o600); err != nil {
		t.Fatal(err)
	}

	originalRename := sidecarRename
	calls := 0
	sidecarRename = func(oldPath, newPath string) error {
		calls++
		if calls == 2 {
			return errors.New("injected rename failure")
		}
		return os.Rename(oldPath, newPath)
	}
	t.Cleanup(func() { sidecarRename = originalRename })

	err := stageSidecarTargets(dir, []sidecarTarget{
		{path: first, data: []byte("new nfo"), mode: 0o640},
		{path: second, data: []byte("new json"), mode: 0o600},
	})
	if err == nil {
		t.Fatal("multi-target write should fail")
	}
	for path, wanted := range map[string]string{first: "old nfo", second: "old json"} {
		data, readErr := os.ReadFile(path)
		if readErr != nil || string(data) != wanted {
			t.Fatalf("rollback %s = %q, err=%v", path, data, readErr)
		}
	}
}

func TestWriteItemMetadataRollsBackSidecarsWhenCatalogFails(t *testing.T) {
	dir, store := setup(t)
	folder := filepath.Join(dir, "closed-sidecar")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(folder, "movie.nfo")
	if err := os.WriteFile(path, []byte(sampleNFO), 0o640); err != nil {
		t.Fatal(err)
	}
	scanner := New(store, "nfo", 1, quietLogger())
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	item := model.Item{
		ID: "closed-sidecar", LibraryID: "lib", Type: model.TypeMovie,
		Path: filepath.Join(folder, "closed-sidecar.mkv"), Folder: folder,
		NFOPath: path, UpdatedAt: 1,
	}
	if err := scanner.WriteItemMetadata(context.Background(), item, &sidecar.Metadata{Title: "New title"}); err == nil {
		t.Fatal("catalog failure should fail metadata write")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != sampleNFO {
		t.Fatalf("catalog failure left sidecar modified:\n%s", data)
	}
}

func TestScanEmittedSidecarsRollBackOnCatalogFailure(t *testing.T) {
	dir, store := setup(t)
	root := filepath.Join(dir, "scan-rollback")
	folder := filepath.Join(root, "ROLLBACK-001")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(folder, "ROLLBACK-001.mkv")
	nfoPath := filepath.Join(folder, "ROLLBACK-001.nfo")
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(nfoPath, []byte(preserveNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	scanner := New(store, "nfo", 1, quietLogger())
	if _, err := scanner.ScanLibrary(context.Background(), Library{ID: "lib", Roots: []string{root}}, nil); err != nil {
		t.Fatal(err)
	}
	oldJSON := `{"schema_version":1,"type":"Movie","item":{"title":"old emitted title"}}`
	jsonPath := filepath.Join(folder, "movie.json")
	if err := os.WriteFile(jsonPath, []byte(oldJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	changedNFO := strings.Replace(preserveNFO, "Old title", "Changed title", 1)
	if err := os.WriteFile(nfoPath, []byte(changedNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(t.Context(), `
CREATE TRIGGER inject_scan_catalog_failure
BEFORE UPDATE ON items
BEGIN
  SELECT RAISE(ABORT, 'injected scan catalog failure');
END`); err != nil {
		t.Fatal(err)
	}
	scanner.SetEmit([]string{"nfo", "json"})
	if _, err := scanner.ScanLibrary(context.Background(), Library{ID: "lib", Roots: []string{root}}, nil); err == nil {
		t.Fatal("catalog failure should fail scan")
	}
	data, err := os.ReadFile(jsonPath)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != oldJSON {
		t.Fatalf("failed scan changed emitted sidecar: %s", data)
	}
}

func TestScanRepairsEmittedSidecarsAfterPartialCatalogFailure(t *testing.T) {
	dir, store := setup(t)
	root := filepath.Join(dir, "partial-emit")
	const itemCount = 101
	folders := make([]string, 0, itemCount)
	for index := 0; index < itemCount; index++ {
		folder := filepath.Join(root, fmt.Sprintf("PART-%03d", index))
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, fmt.Sprintf("PART-%03d.mkv", index)), []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}
		nfo := strings.Replace(sampleNFO, "ABC-123 测试影片", fmt.Sprintf("Old title %03d", index), 1)
		if err := os.WriteFile(filepath.Join(folder, fmt.Sprintf("PART-%03d.nfo", index)), []byte(nfo), 0o644); err != nil {
			t.Fatal(err)
		}
		folders = append(folders, folder)
	}

	scanner := New(store, "nfo", 4, quietLogger())
	scanner.SetEmit([]string{"nfo", "json"})
	if _, err := scanner.ScanLibrary(context.Background(), Library{ID: "lib", Roots: []string{root}}, nil); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.LoadSnapshot(context.Background())
	if err != nil || len(snapshot.Items) != itemCount {
		t.Fatalf("initial snapshot items = %d, err=%v", len(snapshot.Items), err)
	}
	lastID := ""
	for _, item := range snapshot.Items {
		if item.ID > lastID {
			lastID = item.ID
		}
	}

	for index, folder := range folders {
		nfo := strings.Replace(sampleNFO, "ABC-123 测试影片", fmt.Sprintf("New title %03d", index), 1)
		if err := os.WriteFile(filepath.Join(folder, fmt.Sprintf("PART-%03d.nfo", index)), []byte(nfo), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.DB().ExecContext(context.Background(), fmt.Sprintf(`
CREATE TRIGGER inject_partial_scan_failure
BEFORE UPDATE ON items
WHEN NEW.id = '%s'
BEGIN
  SELECT RAISE(ABORT, 'injected partial scan failure');
END`, lastID)); err != nil {
		t.Fatal(err)
	}
	if _, err := scanner.ScanLibrary(context.Background(), Library{ID: "lib", Roots: []string{root}}, nil); err == nil {
		t.Fatal("partial catalog failure should fail scan")
	}
	firstJSON, err := os.ReadFile(filepath.Join(folders[0], "movie.json"))
	if err != nil {
		t.Fatal(err)
	}
	if containsString(string(firstJSON), "New title 000") {
		t.Fatalf("failed scan committed new emitted sidecar: %s", firstJSON)
	}

	if _, err := store.DB().ExecContext(context.Background(), `DROP TRIGGER inject_partial_scan_failure`); err != nil {
		t.Fatal(err)
	}
	if _, err := scanner.ScanLibrary(context.Background(), Library{ID: "lib", Roots: []string{root}}, nil); err != nil {
		t.Fatal(err)
	}
	for index, folder := range folders {
		data, err := os.ReadFile(filepath.Join(folder, "movie.json"))
		if err != nil {
			t.Fatalf("read emitted sidecar %d: %v", index, err)
		}
		if !containsString(string(data), fmt.Sprintf("New title %03d", index)) {
			t.Fatalf("emitted sidecar %d was not repaired after partial failure: %s", index, data)
		}
	}
}

func TestScanRepairsEmittedSidecarsAfterDeleteFailure(t *testing.T) {
	dir, store := setup(t)
	root := filepath.Join(dir, "delete-emit")
	folders := make([]string, 2)
	for index, title := range []string{"Old A", "Old B"} {
		folder := filepath.Join(root, fmt.Sprintf("DELETE-%03d", index))
		if err := os.MkdirAll(folder, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, fmt.Sprintf("DELETE-%03d.mkv", index)), []byte("video"), 0o644); err != nil {
			t.Fatal(err)
		}
		nfo := strings.Replace(sampleNFO, "ABC-123 测试影片", title, 1)
		if err := os.WriteFile(filepath.Join(folder, fmt.Sprintf("DELETE-%03d.nfo", index)), []byte(nfo), 0o644); err != nil {
			t.Fatal(err)
		}
		folders[index] = folder
	}

	scanner := New(store, "nfo", 2, quietLogger())
	scanner.SetEmit([]string{"nfo", "json"})
	if _, err := scanner.ScanLibrary(context.Background(), Library{ID: "lib", Roots: []string{root}}, nil); err != nil {
		t.Fatal(err)
	}
	nfo := strings.Replace(sampleNFO, "ABC-123 测试影片", "New A", 1)
	if err := os.WriteFile(filepath.Join(folders[0], "DELETE-000.nfo"), []byte(nfo), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(folders[1], "DELETE-001.mkv")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(context.Background(), `
CREATE TRIGGER inject_delete_failure
BEFORE DELETE ON items
BEGIN
  SELECT RAISE(ABORT, 'injected delete failure');
END`); err != nil {
		t.Fatal(err)
	}
	if _, err := scanner.ScanLibrary(context.Background(), Library{ID: "lib", Roots: []string{root}}, nil); err == nil {
		t.Fatal("delete failure should fail scan")
	}
	data, err := os.ReadFile(filepath.Join(folders[0], "movie.json"))
	if err != nil {
		t.Fatal(err)
	}
	if containsString(string(data), "New A") {
		t.Fatalf("failed scan committed new emitted sidecar: %s", data)
	}

	if _, err := store.DB().ExecContext(context.Background(), `DROP TRIGGER inject_delete_failure`); err != nil {
		t.Fatal(err)
	}
	if _, err := scanner.ScanLibrary(context.Background(), Library{ID: "lib", Roots: []string{root}}, nil); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(filepath.Join(folders[0], "movie.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !containsString(string(data), "New A") {
		t.Fatalf("emitted sidecar was not repaired after delete failure: %s", data)
	}
	snapshot, err := store.LoadSnapshot(context.Background())
	if err != nil || len(snapshot.Items) != 1 {
		t.Fatalf("snapshot after recovery = %d items, err=%v", len(snapshot.Items), err)
	}
}

func containsString(value, wanted string) bool {
	return len(value) >= len(wanted) && stringIndex(value, wanted) >= 0
}

func stringIndex(value, wanted string) int {
	for index := 0; index+len(wanted) <= len(value); index++ {
		if value[index:index+len(wanted)] == wanted {
			return index
		}
	}
	return -1
}
