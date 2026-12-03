package catalog

import (
	"context"
	"database/sql"
	"fmt"
	"sync"
	"testing"

	"vfast/internal/model"
)

func assertCacheSize(t *testing.T, db *sql.DB, want int) {
	t.Helper()
	var got int
	if err := db.QueryRow(`PRAGMA cache_size`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("cache_size = %d, want %d", got, want)
	}
}

func TestReadPoolConcurrentReadsAndWritableMain(t *testing.T) {
	store := newStore(t)
	ctx := context.Background()
	if err := store.UpsertItems(ctx, []model.Item{fullItem("base")}); err != nil {
		t.Fatal(err)
	}
	if store.readDB == store.db {
		t.Fatal("file-backed store should use a separate read pool")
	}

	const readers = 8
	var wait sync.WaitGroup
	errs := make(chan error, readers)
	for index := 0; index < readers; index++ {
		wait.Add(1)
		go func() {
			defer wait.Done()
			snapshot, err := store.LoadSnapshot(ctx)
			if err != nil {
				errs <- err
				return
			}
			if len(snapshot.Items) != 1 || snapshot.Items[0].ID != "base" {
				errs <- fmt.Errorf("snapshot = %d items", len(snapshot.Items))
			}
		}()
	}
	wait.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	assertCacheSize(t, store.db, writeCacheSize)
	assertCacheSize(t, store.readDB, readCacheSize)
	var queryOnly int
	if err := store.readDB.QueryRow(`PRAGMA query_only`).Scan(&queryOnly); err != nil {
		t.Fatal(err)
	}
	if queryOnly != 1 {
		t.Fatalf("query_only = %d", queryOnly)
	}
	if _, err := store.readDB.Exec(`INSERT INTO people(id, name, updated_at) VALUES('blocked','Blocked',1)`); err == nil {
		t.Fatal("read pool should reject writes")
	}

	if err := store.UpsertItems(ctx, []model.Item{fullItem("later")}); err != nil {
		t.Fatalf("write after concurrent reads: %v", err)
	}
	snapshot, err := store.LoadSnapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Items) != 2 {
		t.Fatalf("snapshot after write = %d items", len(snapshot.Items))
	}
}

func TestOpenMemoryDatabase(t *testing.T) {
	store, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertItems(context.Background(), []model.Item{fullItem("memory")}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.LoadSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Items) != 1 || snapshot.Items[0].ID != "memory" {
		t.Fatalf("memory snapshot = %+v", snapshot.Items)
	}
}
