package scanner

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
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
