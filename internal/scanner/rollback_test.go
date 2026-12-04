package scanner

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestRollbackSidecarStagingsRestoresBackupsAndRemovesNewFiles(t *testing.T) {
	dir := t.TempDir()
	replacedPath := filepath.Join(dir, "movie.nfo")
	if err := os.WriteFile(replacedPath, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	backupPath := filepath.Join(dir, ".backup")
	if err := os.WriteFile(backupPath, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	createdPath := filepath.Join(dir, "movie.json")
	if err := os.WriteFile(createdPath, []byte("created"), 0o600); err != nil {
		t.Fatal(err)
	}
	stagings := []*sidecarStaging{
		{
			targets:  []stagedSidecarTarget{{path: replacedPath, backup: backupPath}},
			replaced: []int{0},
		},
		{
			targets:  []stagedSidecarTarget{{path: createdPath}},
			replaced: []int{0},
		},
	}
	if err := rollbackSidecarStagings(stagings); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(replacedPath)
	if err != nil || string(data) != "old" {
		t.Fatalf("restored sidecar = %q, %v", data, err)
	}
	if _, err := os.Stat(createdPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("new sidecar still exists: %v", err)
	}
}
