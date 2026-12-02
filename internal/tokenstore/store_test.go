package tokenstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func openTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "users.db")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := store.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store, path
}

func TestCreateListAuthenticateRevokeAndPersist(t *testing.T) {
	ctx := context.Background()
	store, path := openTestStore(t)
	read, err := store.Create(ctx, "  NAS 只读  ", RoleRead)
	if err != nil {
		t.Fatal(err)
	}
	if read.Token.Name != "NAS 只读" || read.Token.Role != RoleRead ||
		!strings.HasPrefix(read.Secret, tokenPrefix) || len(read.Secret) != 49 ||
		len(read.Token.ID) != 32 || read.Token.Prefix != read.Secret[:13] {
		t.Fatalf("issued read token = %+v, secret %q", read.Token, read.Secret)
	}
	if role, ok := store.Authenticate(read.Secret); !ok || role != RoleRead {
		t.Fatalf("authenticate read = %q %v", role, ok)
	}
	if _, ok := store.Authenticate(""); ok {
		t.Fatal("empty token authenticated")
	}
	if _, ok := store.Authenticate("wrong"); ok {
		t.Fatal("unexpected authentication")
	}

	admin, err := store.Create(ctx, "ops", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	if admin.Secret == read.Secret {
		t.Fatal("generated token collision")
	}
	if role, ok := store.Authenticate(admin.Secret); !ok || role != RoleAdmin {
		t.Fatalf("authenticate admin = %q %v", role, ok)
	}
	items, err := store.List(ctx)
	if err != nil || len(items) != 2 {
		t.Fatalf("list = %+v, %v", items, err)
	}
	raw, err := json.Marshal(items)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), read.Secret) || strings.Contains(string(raw), hashToken(read.Secret)) {
		t.Fatalf("list leaked secret or hash: %s", raw)
	}

	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err := reopened.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if role, ok := reopened.Authenticate(read.Secret); !ok || role != RoleRead {
		t.Fatalf("persisted read token = %q %v", role, ok)
	}

	revoked, err := reopened.Revoke(ctx, read.Token.ID)
	if err != nil || revoked.RevokedAt == 0 {
		t.Fatalf("revoke = %+v, %v", revoked, err)
	}
	if _, ok := reopened.Authenticate(read.Secret); ok {
		t.Fatal("revoked token still authenticates")
	}
	again, err := reopened.Revoke(ctx, read.Token.ID)
	if err != nil || again.RevokedAt != revoked.RevokedAt {
		t.Fatalf("idempotent revoke = %+v, %v", again, err)
	}
	if _, err := reopened.Revoke(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing revoke error = %v", err)
	}
	items, err = reopened.List(ctx)
	if err != nil || len(items) != 2 {
		t.Fatalf("list after revoke = %+v, %v", items, err)
	}
}

func TestCreateValidation(t *testing.T) {
	store, _ := openTestStore(t)
	for _, check := range []struct {
		name, role string
		want       error
	}{
		{"", RoleRead, ErrInvalidName},
		{"   ", RoleRead, ErrInvalidName},
		{strings.Repeat("名", 65), RoleRead, ErrInvalidName},
		{"valid", "owner", ErrInvalidRole},
	} {
		if _, err := store.Create(context.Background(), check.name, check.role); !errors.Is(err, check.want) {
			t.Fatalf("create %q/%q error = %v, want %v", check.name, check.role, err, check.want)
		}
	}
	if preview("short") != "short" {
		t.Fatal("short preview changed")
	}
}

func TestOpenAndDatabaseFailures(t *testing.T) {
	parentFile := filepath.Join(t.TempDir(), "parent")
	if err := os.WriteFile(parentFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(filepath.Join(parentFile, "users.db")); err == nil {
		t.Fatal("opening users.db below a file should fail")
	}
	created, err := Open(filepath.Join(t.TempDir(), "missing", "users.db"))
	if err != nil {
		t.Fatalf("create parent directory: %v", err)
	}
	created.Close()
	dirAsDB := filepath.Join(t.TempDir(), "users.db")
	if err := os.Mkdir(dirAsDB, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dirAsDB); err == nil {
		t.Fatal("opening directory as users.db should fail")
	}

	store, _ := openTestStore(t)
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.Migrate(ctx); err == nil {
		t.Fatal("migrate closed store should fail")
	}
	if err := store.Load(ctx); err == nil {
		t.Fatal("load closed store should fail")
	}
	if _, err := store.List(ctx); err == nil {
		t.Fatal("list closed store should fail")
	}
	if _, err := store.Create(ctx, "name", RoleRead); err == nil {
		t.Fatal("create closed store should fail")
	}
	if _, err := store.Revoke(ctx, "id"); err == nil {
		t.Fatal("revoke closed store should fail")
	}
}

func TestLoadAndListScanFailures(t *testing.T) {
	ctx := context.Background()
	loadPath := filepath.Join(t.TempDir(), "load.db")
	rawExec(t, loadPath, `
CREATE TABLE auth_tokens (
  id TEXT PRIMARY KEY, name TEXT, role TEXT, token_hash TEXT,
  token_prefix TEXT, created_at INTEGER, revoked_at INTEGER
);
INSERT INTO auth_tokens VALUES('id', 'name', NULL, 'hash', 'prefix', 1, NULL);`)
	loadStore, err := Open(loadPath)
	if err != nil {
		t.Fatal(err)
	}
	defer loadStore.Close()
	if err := loadStore.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := loadStore.Load(ctx); err == nil {
		t.Fatal("load should reject NULL role")
	}

	listPath := filepath.Join(t.TempDir(), "list.db")
	rawExec(t, listPath, `
CREATE TABLE auth_tokens (
  id TEXT PRIMARY KEY, name TEXT, role TEXT, token_hash TEXT,
  token_prefix TEXT, created_at INTEGER, revoked_at INTEGER
);
INSERT INTO auth_tokens VALUES('id', 'name', 'read', 'hash', NULL, 1, NULL);`)
	listStore, err := Open(listPath)
	if err != nil {
		t.Fatal(err)
	}
	defer listStore.Close()
	if err := listStore.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := listStore.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := listStore.List(ctx); err == nil {
		t.Fatal("list should reject NULL prefix")
	}
}

func TestMigrateAndRevokeUpdateFailures(t *testing.T) {
	ctx := context.Background()
	migratePath := filepath.Join(t.TempDir(), "migrate.db")
	rawExec(t, migratePath, `CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, wrong TEXT NOT NULL);`)
	migrateStore, err := Open(migratePath)
	if err != nil {
		t.Fatal(err)
	}
	defer migrateStore.Close()
	if err := migrateStore.Migrate(ctx); err == nil {
		t.Fatal("migrate should reject incompatible schema_migrations")
	}

	store, path := openTestStore(t)
	issued, err := store.Create(ctx, "blocked", RoleRead)
	if err != nil {
		t.Fatal(err)
	}
	rawExec(t, path, `
CREATE TRIGGER block_revoke BEFORE UPDATE ON auth_tokens
BEGIN
  SELECT RAISE(ABORT, 'blocked');
END;`)
	if _, err := store.Revoke(ctx, issued.Token.ID); err == nil {
		t.Fatal("revoke should surface update failure")
	}
}

func rawExec(t *testing.T, path string, statements string) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(statements); err != nil {
		t.Fatal(err)
	}
}
