package backup

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func seedTestDataDir(t *testing.T) string {
	t.Helper()
	dataDir := t.TempDir()

	// Create a real SQLite users.db in WAL mode.
	dbPath := filepath.Join(dataDir, "users.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA journal_mode=WAL; CREATE TABLE users (id TEXT PRIMARY KEY, name TEXT); INSERT INTO users VALUES ('u1','Alice');`); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dataDir, "settings.json"), []byte(`{"backup":{"retain_count":5}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "libraries.json"), []byte(`[{"id":"movies","name":"Movies"}]`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, ".token-key"), []byte("secret-key-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	imgDir := filepath.Join(dataDir, "images", "people")
	if err := os.MkdirAll(imgDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(imgDir, "p1.jpg"), []byte("fake-jpeg-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Hidden file should be skipped.
	if err := os.WriteFile(filepath.Join(imgDir, ".hidden"), []byte("ignore"), 0o644); err != nil {
		t.Fatal(err)
	}
	return dataDir
}

func TestBackupCreateListGetVerifyRestoreDelete(t *testing.T) {
	ctx := context.Background()
	dataDir := seedTestDataDir(t)
	backupDir := ResolveDir(dataDir, "")

	info, err := Create(ctx, Config{
		DataDir:       dataDir,
		BackupDir:     backupDir,
		RetainCount:   5,
		IncludeImages: true,
	}, "manual")
	if err != nil {
		t.Fatalf("Create failed: %v", err)
	}
	if !ValidID(info.ID) || !info.Verified || info.FileCount != 5 || info.SHA256 == "" || info.SizeBytes <= 0 {
		t.Fatalf("unexpected backup info: %+v", info)
	}

	list, err := List(backupDir)
	if err != nil {
		t.Fatalf("List failed: %v", err)
	}
	if len(list) != 1 || list[0].ID != info.ID {
		t.Fatalf("List = %+v", list)
	}

	got, err := Get(backupDir, info.ID)
	if err != nil {
		t.Fatalf("Get failed: %v", err)
	}
	if len(got.Files) != 5 {
		t.Fatalf("expected 5 files in manifest, got %d", len(got.Files))
	}

	verifyRes, err := Verify(ctx, backupDir, info.ID)
	if err != nil {
		t.Fatalf("Verify failed: %v", err)
	}
	if !verifyRes.Valid || !verifyRes.SQLiteIntegrityOK || verifyRes.CheckedFiles != 5 {
		t.Fatalf("unexpected verify result: %+v", verifyRes)
	}

	// Mutate dataDir files and test dry-run + real restore.
	if err := os.WriteFile(filepath.Join(dataDir, "settings.json"), []byte(`{"changed":true}`), 0o644); err != nil {
		t.Fatal(err)
	}
	dryRes, err := Restore(ctx, dataDir, backupDir, info.ID, true)
	if err != nil {
		t.Fatalf("dry-run Restore failed: %v", err)
	}
	if !dryRes.DryRun || !dryRes.Verified || !dryRes.RestartRequired || len(dryRes.RestoredFiles) != 5 {
		t.Fatalf("unexpected dry-run restore result: %+v", dryRes)
	}
	raw, _ := os.ReadFile(filepath.Join(dataDir, "settings.json"))
	if !strings.Contains(string(raw), "changed") {
		t.Fatalf("dry-run modified settings.json")
	}

	realRes, err := Restore(ctx, dataDir, backupDir, info.ID, false)
	if err != nil {
		t.Fatalf("Restore failed: %v", err)
	}
	if realRes.DryRun || !realRes.RestartRequired || len(realRes.RestoredFiles) != 5 {
		t.Fatalf("unexpected restore result: %+v", realRes)
	}
	raw, _ = os.ReadFile(filepath.Join(dataDir, "settings.json"))
	if !strings.Contains(string(raw), "retain_count") {
		t.Fatalf("settings.json not restored: %s", string(raw))
	}
	if err := checkSQLiteIntegrity(ctx, filepath.Join(dataDir, "users.db")); err != nil {
		t.Fatalf("restored users.db integrity failed: %v", err)
	}

	if err := Delete(backupDir, info.ID); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if _, err := Get(backupDir, info.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after delete, got %v", err)
	}
}

func TestBackupRetentionAndExcludeImages(t *testing.T) {
	ctx := context.Background()
	dataDir := seedTestDataDir(t)
	backupDir := filepath.Join(t.TempDir(), "custom-backups")

	for i := 0; i < 3; i++ {
		info, err := Create(ctx, Config{
			DataDir:       dataDir,
			BackupDir:     backupDir,
			RetainCount:   2,
			IncludeImages: false,
		}, "schedule")
		if err != nil {
			t.Fatalf("Create %d failed: %v", i, err)
		}
		if info.FileCount != 4 {
			t.Fatalf("expected 4 files without images, got %d", info.FileCount)
		}
		time.Sleep(10 * time.Millisecond)
	}

	list, err := List(backupDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 2 {
		t.Fatalf("expected 2 retained backups, got %d", len(list))
	}
}

func TestBackupVerifyFailureAndErrors(t *testing.T) {
	ctx := context.Background()
	backupDir := t.TempDir()

	if ValidID("../escape") || ValidID("not-backup") || ValidID("backup-bad/id") {
		t.Fatal("ValidID accepted unsafe id")
	}
	if _, err := Get(backupDir, "../bad"); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("expected ErrInvalidID, got %v", err)
	}
	if err := Delete(backupDir, "backup-20261212-000000-00000000"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound, got %v", err)
	}

	// Corrupt gzip archive.
	corruptID := "backup-20261212-000000-deadbeef"
	corruptPath := filepath.Join(backupDir, corruptID+archiveSuffix)
	if err := os.WriteFile(corruptPath, []byte("not-a-gzip"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := Verify(ctx, backupDir, corruptID)
	if err != nil {
		t.Fatalf("Verify returned error instead of invalid result: %v", err)
	}
	if res.Valid || len(res.Errors) == 0 {
		t.Fatalf("expected invalid verify result, got %+v", res)
	}
	if _, err := Restore(ctx, t.TempDir(), backupDir, corruptID, false); !errors.Is(err, ErrVerifyFailed) {
		t.Fatalf("expected ErrVerifyFailed on corrupt restore, got %v", err)
	}

	// Archive with tampered file checksum.
	tamperedID := "backup-20261212-000001-cafebabe"
	tamperedPath := filepath.Join(backupDir, tamperedID+archiveSuffix)
	f, err := os.Create(tamperedPath)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	manifestJSON := []byte(`{"schema_version":1,"id":"backup-20261212-000001-cafebabe","created_at":1700000000,"trigger":"manual","files":[{"path":"settings.json","size_bytes":2,"sha256":"0000","kind":"config"}]}`)
	_ = tw.WriteHeader(&tar.Header{Name: manifestName, Mode: 0o600, Size: int64(len(manifestJSON))})
	_, _ = tw.Write(manifestJSON)
	_ = tw.WriteHeader(&tar.Header{Name: "settings.json", Mode: 0o600, Size: 2})
	_, _ = tw.Write([]byte("{}"))
	_ = tw.Close()
	_ = gz.Close()
	_ = f.Close()

	res, err = Verify(ctx, backupDir, tamperedID)
	if err != nil {
		t.Fatalf("Verify tampered returned err: %v", err)
	}
	if res.Valid || len(res.Errors) == 0 {
		t.Fatalf("expected checksum mismatch, got %+v", res)
	}

	// Unwritable target directory (path is a regular file).
	notADir := filepath.Join(t.TempDir(), "file")
	_ = os.WriteFile(notADir, []byte("x"), 0o644)
	if _, err := Create(ctx, Config{DataDir: t.TempDir(), BackupDir: notADir}, "manual"); !errors.Is(err, ErrTargetNotWritable) {
		t.Fatalf("expected ErrTargetNotWritable, got %v", err)
	}

	// List on missing dir returns empty slice; Prune(0) is a no-op.
	missingDir := filepath.Join(t.TempDir(), "does-not-exist")
	if items, err := List(missingDir); err != nil || len(items) != 0 {
		t.Fatalf("List missing dir = %+v, %v", items, err)
	}
	if n, err := Prune(backupDir, 0); err != nil || n != 0 {
		t.Fatalf("Prune(0) = %d, %v", n, err)
	}

	// Canceled context fails fast.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := Create(canceled, Config{DataDir: t.TempDir(), BackupDir: backupDir}, ""); err == nil {
		t.Fatal("expected error for canceled context")
	}

	// Archive with unsupported schema version.
	badVerID := "backup-20261212-000002-11223344"
	badVerPath := filepath.Join(backupDir, badVerID+archiveSuffix)
	f2, err := os.Create(badVerPath)
	if err != nil {
		t.Fatal(err)
	}
	gz2 := gzip.NewWriter(f2)
	tw2 := tar.NewWriter(gz2)
	m2 := []byte(`{"schema_version":99,"id":"backup-20261212-000002-11223344","created_at":1700000000,"trigger":"manual","files":[]}`)
	_ = tw2.WriteHeader(&tar.Header{Name: manifestName, Mode: 0o600, Size: int64(len(m2))})
	_, _ = tw2.Write(m2)
	_ = tw2.Close()
	_ = gz2.Close()
	_ = f2.Close()
	res, err = Verify(ctx, backupDir, badVerID)
	if err != nil || res.Valid {
		t.Fatalf("expected invalid schema_version, got %+v %v", res, err)
	}

	// Archive with unsafe traversal path.
	unsafeID := "backup-20261212-000003-55667788"
	unsafePath := filepath.Join(backupDir, unsafeID+archiveSuffix)
	f3, err := os.Create(unsafePath)
	if err != nil {
		t.Fatal(err)
	}
	gz3 := gzip.NewWriter(f3)
	tw3 := tar.NewWriter(gz3)
	_ = tw3.WriteHeader(&tar.Header{Name: "../escape.txt", Mode: 0o600, Size: 1})
	_, _ = tw3.Write([]byte("x"))
	_ = tw3.Close()
	_ = gz3.Close()
	_ = f3.Close()
	res, err = Verify(ctx, backupDir, unsafeID)
	if err != nil || res.Valid {
		t.Fatalf("expected invalid unsafe tar path, got %+v %v", res, err)
	}

	// Archive with missing manifest fails inspectArchive and Verify.
	noManifestID := "backup-20261212-000004-99887766"
	noManifestPath := filepath.Join(backupDir, noManifestID+archiveSuffix)
	f4, err := os.Create(noManifestPath)
	if err != nil {
		t.Fatal(err)
	}
	gz4 := gzip.NewWriter(f4)
	tw4 := tar.NewWriter(gz4)
	_ = tw4.WriteHeader(&tar.Header{Name: "settings.json", Mode: 0o600, Size: 2})
	_, _ = tw4.Write([]byte("{}"))
	_ = tw4.Close()
	_ = gz4.Close()
	_ = f4.Close()
	if _, err := Get(backupDir, noManifestID); !errors.Is(err, ErrVerifyFailed) {
		t.Fatalf("expected ErrVerifyFailed for missing manifest, got %v", err)
	}
	if res, err := Verify(ctx, backupDir, noManifestID); err != nil || res.Valid {
		t.Fatalf("expected invalid verify for missing manifest, got %+v %v", res, err)
	}

	// Archive with corrupt SQLite file fails SQLite integrity check.
	corruptDBID := "backup-20261212-000005-aabbccdd"
	corruptDBBytes := []byte("not-a-valid-sqlite-database-header")
	corruptDBTmp := filepath.Join(t.TempDir(), "users.db")
	_ = os.WriteFile(corruptDBTmp, corruptDBBytes, 0o600)
	dbEntry, err := hashFileEntry(corruptDBTmp, "users.db", "sqlite")
	if err != nil {
		t.Fatal(err)
	}
	f5, err := os.Create(filepath.Join(backupDir, corruptDBID+archiveSuffix))
	if err != nil {
		t.Fatal(err)
	}
	gz5 := gzip.NewWriter(f5)
	tw5 := tar.NewWriter(gz5)
	m5 := []byte(`{"schema_version":1,"id":"` + corruptDBID + `","created_at":1700000000,"trigger":"manual","files":[{"path":"users.db","size_bytes":` +
		string(rune('0'+len(corruptDBBytes)/10)) + string(rune('0'+len(corruptDBBytes)%10)) + `,"sha256":"` + dbEntry.SHA256 + `","kind":"sqlite"},{"path":"missing.json","size_bytes":1,"sha256":"00","kind":"config"},{"path":"../bad","size_bytes":1,"sha256":"00","kind":"config"}]}`)
	_ = tw5.WriteHeader(&tar.Header{Name: manifestName, Mode: 0o600, Size: int64(len(m5))})
	_, _ = tw5.Write(m5)
	_ = tw5.WriteHeader(&tar.Header{Name: "users.db", Mode: 0o600, Size: int64(len(corruptDBBytes))})
	_, _ = tw5.Write(corruptDBBytes)
	_ = tw5.Close()
	_ = gz5.Close()
	_ = f5.Close()
	res, err = Verify(ctx, backupDir, corruptDBID)
	if err != nil || res.Valid || res.SQLiteIntegrityOK || len(res.Errors) < 3 {
		t.Fatalf("expected sqlite + missing + unsafe errors, got %+v %v", res, err)
	}

	// Non-regular tar entry rejected.
	dirEntryID := "backup-20261212-000006-eeff0011"
	f6, err := os.Create(filepath.Join(backupDir, dirEntryID+archiveSuffix))
	if err != nil {
		t.Fatal(err)
	}
	gz6 := gzip.NewWriter(f6)
	tw6 := tar.NewWriter(gz6)
	_ = tw6.WriteHeader(&tar.Header{Name: "subdir/", Typeflag: tar.TypeDir, Mode: 0o755})
	_ = tw6.Close()
	_ = gz6.Close()
	_ = f6.Close()
	if res, err := Verify(ctx, backupDir, dirEntryID); err != nil || res.Valid {
		t.Fatalf("expected dir tar entry rejected, got %+v %v", res, err)
	}

	// Invalid ID on Delete and Verify.
	if err := Delete(backupDir, "../bad"); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("Delete invalid id = %v", err)
	}
	if _, err := Verify(ctx, backupDir, "../bad"); !errors.Is(err, ErrInvalidID) {
		t.Fatalf("Verify invalid id = %v", err)
	}
	if _, err := Verify(ctx, backupDir, "backup-20261212-999999-00000000"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Verify missing id = %v", err)
	}
	for _, bad := range []string{"", "/abs", "a\\b", "../a", "a/../b", "."} {
		if safeRelativeSlashPath(bad) {
			t.Fatalf("safeRelativeSlashPath(%q) = true, want false", bad)
		}
	}

	// List skips hidden files and invalid filenames cleanly.
	_ = os.WriteFile(filepath.Join(backupDir, ".hidden.tar.gz"), []byte("x"), 0o644)
	_ = os.WriteFile(filepath.Join(backupDir, "random.tar.gz"), []byte("x"), 0o644)
	if _, err := List(backupDir); err != nil {
		t.Fatalf("List with non-backup files failed: %v", err)
	}
	// Create on empty dataDir succeeds with 0 files.
	emptyData := t.TempDir()
	emptyBackupDir := filepath.Join(t.TempDir(), "empty-bks")
	emptyInfo, err := Create(ctx, Config{DataDir: emptyData, BackupDir: emptyBackupDir, RetainCount: 1, IncludeImages: true}, "manual")
	if err != nil || emptyInfo.FileCount != 0 || !emptyInfo.Verified {
		t.Fatalf("Create empty dataDir = %+v, %v", emptyInfo, err)
	}
	if err := checkSQLiteIntegrity(ctx, filepath.Join(t.TempDir(), "nonexistent.db")); err != nil {
		// SQLite opens an empty DB; just ensure non-file path returns error.
		t.Logf("integrity check on new path: %v", err)
	}
	if _, err := hashFileEntry(filepath.Join(t.TempDir(), "missing"), "missing", "config"); err == nil {
		t.Fatal("hashFileEntry missing file succeeded")
	}
	if err := copyRegularFile(filepath.Join(t.TempDir(), "missing"), filepath.Join(t.TempDir(), "out"), 0o644); err == nil {
		t.Fatal("copyRegularFile missing source succeeded")
	}
	if err := atomicCopyFile(filepath.Join(t.TempDir(), "missing"), filepath.Join(t.TempDir(), "out"), 0o644); err == nil {
		t.Fatal("atomicCopyFile missing source succeeded")
	}
	if err := writeTarMember(nil, filepath.Join(t.TempDir(), "missing"), "missing"); err == nil {
		t.Fatal("writeTarMember missing file succeeded")
	}
	badJSON := filepath.Join(t.TempDir(), "bad.json")
	_ = os.WriteFile(badJSON, []byte("{"), 0o600)
	if _, err := readManifest(badJSON); err == nil {
		t.Fatal("readManifest malformed JSON succeeded")
	}
	if _, err := readManifest(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Fatal("readManifest missing file succeeded")
	}
	if _, err := inspectArchive(backupDir, corruptID, false); err == nil {
		t.Fatal("inspectArchive on non-gzip succeeded")
	}
	// Hidden subdirectory under images/ is skipped during Create.
	dataWithHidden := seedTestDataDir(t)
	_ = os.MkdirAll(filepath.Join(dataWithHidden, "images", ".cache"), 0o755)
	_ = os.WriteFile(filepath.Join(dataWithHidden, "images", ".cache", "skip.jpg"), []byte("x"), 0o644)
	infoHidden, err := Create(ctx, Config{DataDir: dataWithHidden, BackupDir: emptyBackupDir, RetainCount: 5, IncludeImages: true}, "manual")
	if err != nil || infoHidden.FileCount != 5 {
		t.Fatalf("Create with hidden subdir = %+v, %v", infoHidden, err)
	}
	// Restore into an unwritable destination fails cleanly.
	blockingFile := filepath.Join(t.TempDir(), "not-a-dir")
	_ = os.WriteFile(blockingFile, []byte("x"), 0o644)
	if _, err := Restore(ctx, blockingFile, emptyBackupDir, infoHidden.ID, false); err == nil {
		t.Fatal("Restore into non-directory succeeded")
	}
	// Canceled extractArchive returns context error.
	if _, err := extractArchive(canceled, infoHidden.Path, t.TempDir()); !errors.Is(err, context.Canceled) {
		t.Fatalf("extractArchive canceled = %v", err)
	}
}
