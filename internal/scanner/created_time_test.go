package scanner

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestScanUsesFileCreationTimeForDateCreated(t *testing.T) {
	dir, store := setup(t)
	root := filepath.Join(dir, "media")
	folder := filepath.Join(root, "ABC-001")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	video := filepath.Join(folder, "ABC-001.mkv")
	if err := os.WriteFile(video, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(video)
	if err != nil {
		t.Fatal(err)
	}
	created := fileCreatedAt(video, info)
	if created == 0 {
		t.Skip("file system does not expose file creation time")
	}
	time.Sleep(1100 * time.Millisecond)
	if err := os.WriteFile(video, []byte("updated video"), 0o644); err != nil {
		t.Fatal(err)
	}
	info, err = os.Stat(video)
	if err != nil {
		t.Fatal(err)
	}
	modified := info.ModTime().Truncate(time.Second)

	scanner := New(store, "nfo", 1, quietLogger())
	if _, err := scanner.ScanLibrary(context.Background(), Library{
		ID: "lib", Roots: []string{root},
	}, nil); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.LoadSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Items) != 1 {
		t.Fatalf("items = %d, want 1", len(snapshot.Items))
	}
	item := snapshot.Items[0]
	dateCreated, err := time.Parse(time.RFC3339, item.DateCreated)
	if err != nil {
		t.Fatalf("parse DateCreated %q: %v", item.DateCreated, err)
	}
	if dateCreated.Unix() != created/1e9 {
		t.Fatalf("DateCreated = %s, want file creation time %s",
			item.DateCreated, time.Unix(0, created).UTC().Format(time.RFC3339))
	}
	dateModified, err := time.Parse(time.RFC3339, item.DateModified)
	if err != nil {
		t.Fatalf("parse DateModified %q: %v", item.DateModified, err)
	}
	if !dateModified.Equal(modified) {
		t.Fatalf("DateModified = %s, want %s", item.DateModified, modified.Format(time.RFC3339))
	}

	legacyCreated := itemTime(item.MediaMtimeNS)
	if _, err := store.DB().ExecContext(context.Background(),
		`UPDATE items SET date_created = ? WHERE id = ?`, legacyCreated, item.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := scanner.ScanLibrary(context.Background(), Library{
		ID: "lib", Roots: []string{root},
	}, nil); err != nil {
		t.Fatal(err)
	}
	snapshot, err = store.LoadSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	item = snapshot.Items[0]
	dateCreated, err = time.Parse(time.RFC3339, item.DateCreated)
	if err != nil {
		t.Fatalf("parse migrated DateCreated %q: %v", item.DateCreated, err)
	}
	if dateCreated.Unix() != created/1e9 {
		t.Fatalf("migrated DateCreated = %s, want %s", item.DateCreated,
			time.Unix(0, created).UTC().Format(time.RFC3339))
	}
}
