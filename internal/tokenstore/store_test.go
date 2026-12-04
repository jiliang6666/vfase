package tokenstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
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
		t.Fatalf("list must not expose plaintext or hash: %s", raw)
	}
	if !items[0].CanCopy && !items[1].CanCopy {
		t.Fatalf("issued tokens should be copyable: %+v", items)
	}
	secret, err := store.Secret(ctx, read.Token.ID)
	if err != nil || secret != read.Secret {
		t.Fatalf("stored secret = %q, %v", secret, err)
	}
	if _, err := store.Secret(ctx, "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing secret error = %v", err)
	}
	var stored string
	if err := store.db.QueryRowContext(ctx, `SELECT secret FROM auth_tokens WHERE id = ?`, read.Token.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == read.Secret || !strings.HasPrefix(stored, "enc:v1:") {
		t.Fatalf("token secret must be encrypted at rest, got %q", stored)
	}
	keyInfo, err := os.Stat(filepath.Join(filepath.Dir(path), ".token-key"))
	if err != nil || keyInfo.Mode().Perm() != 0o600 {
		t.Fatalf("token key permissions = %v, %v", keyInfo, err)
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
	if secret, err := reopened.Secret(ctx, read.Token.ID); err != nil || secret != read.Secret {
		t.Fatalf("persisted secret = %q, %v", secret, err)
	}

	revoked, err := reopened.Revoke(ctx, read.Token.ID)
	if err != nil || revoked.RevokedAt == 0 {
		t.Fatalf("revoke = %+v, %v", revoked, err)
	}
	if _, ok := reopened.Authenticate(read.Secret); ok {
		t.Fatal("revoked token still authenticates")
	}
	if _, err := reopened.Secret(ctx, read.Token.ID); !errors.Is(err, ErrRevoked) {
		t.Fatalf("revoked secret error = %v", err)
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

func TestSecretEncryptionAndUnavailablePaths(t *testing.T) {
	ctx := context.Background()
	if _, err := loadSecretKey(t.TempDir()); err == nil {
		t.Fatal("directory key path should fail")
	}
	keyPath := filepath.Join(t.TempDir(), "short-key")
	if err := os.WriteFile(keyPath, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := loadSecretKey(keyPath); err == nil {
		t.Fatal("short key should fail")
	}
	store, _ := openTestStore(t)
	if _, err := (&Store{secretKey: []byte("short")}).encryptSecret("secret"); err == nil {
		t.Fatal("invalid key should fail encryption")
	}
	if got, err := store.decryptSecret("vfast_legacy"); err != nil || got != "vfast_legacy" {
		t.Fatalf("plaintext fallback = %q, %v", got, err)
	}
	for _, value := range []string{"not-a-token", "enc:v1:!", "enc:v1:AA", "enc:v1:YWJj"} {
		if _, err := store.decryptSecret(value); !errors.Is(err, ErrSecretUnavailable) {
			t.Fatalf("decrypt %q error = %v", value, err)
		}
	}
	encrypted, err := store.encryptSecret("copy-me")
	if err != nil {
		t.Fatal(err)
	}
	if got, err := store.decryptSecret(encrypted); err != nil || got != "copy-me" {
		t.Fatalf("round trip = %q, %v", got, err)
	}
	encrypted = encrypted[:len(encrypted)-2] + "AA"
	if _, err := store.decryptSecret(encrypted); !errors.Is(err, ErrSecretUnavailable) {
		t.Fatalf("corrupt ciphertext error = %v", err)
	}

	if _, err := store.db.ExecContext(ctx, `
INSERT INTO auth_tokens(id, name, role, token_hash, secret, token_prefix, created_at)
VALUES('legacy','legacy','read',?,'','vfast_',1)`, hashToken("legacy")); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Secret(ctx, "legacy"); !errors.Is(err, ErrSecretUnavailable) {
		t.Fatalf("legacy secret error = %v", err)
	}
	items, err := store.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.ID == "legacy" && item.CanCopy {
			t.Fatal("legacy hash-only token must not be copyable")
		}
	}
}

func TestNewSchemaIssuesWriteTokenAcrossRestartAndRevoke(t *testing.T) {
	ctx := context.Background()
	store, path := openTestStore(t)
	write, err := store.Create(ctx, "自动化写入", RoleWrite)
	if err != nil {
		t.Fatal(err)
	}
	if write.Token.Role != RoleWrite {
		t.Fatalf("issued role = %q", write.Token.Role)
	}
	if role, ok := store.Authenticate(write.Secret); !ok || role != RoleWrite {
		t.Fatalf("authenticate write = %q %v", role, ok)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := reopened.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := reopened.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if role, ok := reopened.Authenticate(write.Secret); !ok || role != RoleWrite {
		t.Fatalf("persisted write token = %q %v", role, ok)
	}
	revoked, err := reopened.Revoke(ctx, write.Token.ID)
	if err != nil || revoked.RevokedAt == 0 {
		t.Fatalf("revoke write = %+v, %v", revoked, err)
	}
	if _, ok := reopened.Authenticate(write.Secret); ok {
		t.Fatal("revoked write token still authenticates")
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}

	afterRevoke, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer afterRevoke.Close()
	if err := afterRevoke.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := afterRevoke.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := afterRevoke.Authenticate(write.Secret); ok {
		t.Fatal("revoked write token survived restart")
	}
	items, err := afterRevoke.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range items {
		if item.ID == write.Token.ID && (item.Role != RoleWrite || item.RevokedAt != revoked.RevokedAt) {
			t.Fatalf("persisted revoked write = %+v", item)
		}
	}
}

func TestRevokeRemovesTokenBeforeReloadFailure(t *testing.T) {
	ctx := context.Background()
	store, _ := openTestStore(t)
	target, err := store.Create(ctx, "target", RoleRead)
	if err != nil {
		t.Fatal(err)
	}
	other, err := store.Create(ctx, "other", RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	store.loadActive = func(context.Context) error {
		return errors.New("injected reload failure")
	}
	if _, err := store.Revoke(ctx, target.Token.ID); err == nil {
		t.Fatal("revoke should report the reload failure")
	}
	if _, ok := store.Authenticate(target.Secret); ok {
		t.Fatal("revoked token survived a failed reload")
	}
	if role, ok := store.Authenticate(other.Secret); !ok || role != RoleAdmin {
		t.Fatalf("other token = %q %v", role, ok)
	}
	store.loadActive = nil
	if err := store.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := store.Authenticate(target.Secret); ok {
		t.Fatal("revoked token returned after reload")
	}
	if _, ok := store.Authenticate(other.Secret); !ok {
		t.Fatal("other token missing after reload")
	}
}

func TestLegacyMigrationPreservesTokensAndEnablesWrite(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "users.db")
	const (
		readSecret    = "vfast_legacy_read_secret"
		adminSecret   = "vfast_legacy_admin_secret"
		revokedSecret = "vfast_legacy_revoked_secret"
	)
	legacy := []legacyTokenRow{
		{
			ID: "legacy-read", Name: "legacy read", Role: RoleRead, Secret: readSecret,
			Prefix: preview(readSecret), CreatedAt: 101,
		},
		{
			ID: "legacy-admin", Name: "legacy admin", Role: RoleAdmin, Secret: adminSecret,
			Prefix: preview(adminSecret), CreatedAt: 202,
		},
		{
			ID: "legacy-revoked", Name: "legacy revoked", Role: RoleRead, Secret: revokedSecret,
			Prefix: preview(revokedSecret), CreatedAt: 303, RevokedAt: 404,
		},
	}
	writeLegacyUsersDB(t, path, legacy...)

	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("repeat migration: %v", err)
	}
	assertWriteSchema(t, store.db)
	assertTokenIndexes(t, store.db)
	assertLegacyRows(t, store.db, legacy)
	if err := store.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if role, ok := store.Authenticate(readSecret); !ok || role != RoleRead {
		t.Fatalf("legacy read = %q %v", role, ok)
	}
	if role, ok := store.Authenticate(adminSecret); !ok || role != RoleAdmin {
		t.Fatalf("legacy admin = %q %v", role, ok)
	}
	if _, ok := store.Authenticate(revokedSecret); ok {
		t.Fatal("legacy revoked token authenticated")
	}
	items, err := store.List(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != len(legacy) {
		t.Fatalf("legacy list = %+v", items)
	}

	write, err := store.Create(ctx, "new write", RoleWrite)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := reopened.Load(ctx); err != nil {
		t.Fatal(err)
	}
	for secret, want := range map[string]string{
		readSecret: RoleRead, adminSecret: RoleAdmin, write.Secret: RoleWrite,
	} {
		if role, ok := reopened.Authenticate(secret); !ok || role != want {
			t.Fatalf("token after restart = %q %v, want %q", role, ok, want)
		}
	}
	if _, ok := reopened.Authenticate(revokedSecret); ok {
		t.Fatal("legacy revoked token authenticated after restart")
	}
	revoked, err := reopened.Revoke(ctx, write.Token.ID)
	if err != nil || revoked.RevokedAt == 0 {
		t.Fatalf("revoke new write = %+v, %v", revoked, err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}

	afterRevoke, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer afterRevoke.Close()
	if err := afterRevoke.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := afterRevoke.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := afterRevoke.Authenticate(write.Secret); ok {
		t.Fatal("revoked new write token authenticated after restart")
	}
	if _, ok := afterRevoke.Authenticate(revokedSecret); ok {
		t.Fatal("legacy revoked token authenticated after later restart")
	}
	if role, ok := afterRevoke.Authenticate(readSecret); !ok || role != RoleRead {
		t.Fatalf("legacy read after later restart = %q %v", role, ok)
	}
	if role, ok := afterRevoke.Authenticate(adminSecret); !ok || role != RoleAdmin {
		t.Fatalf("legacy admin after later restart = %q %v", role, ok)
	}
	assertLegacyRows(t, afterRevoke.db, legacy)
}

func TestLegacyMigrationRollsBackAtomicallyAndCanRetry(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "users.db")
	const secret = "vfast_rollback_secret"
	legacy := []legacyTokenRow{{
		ID: "rollback-read", Name: "rollback read", Role: RoleRead, Secret: secret,
		Prefix: preview(secret), CreatedAt: 11,
	}}
	writeLegacyUsersDB(t, path, legacy...)
	rawExec(t, path, `
CREATE TRIGGER block_token_v2 BEFORE INSERT ON schema_migrations
WHEN NEW.version = 2
BEGIN
  SELECT RAISE(ABORT, 'blocked token v2');
END;`)

	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(ctx); err == nil {
		t.Fatal("migration should fail when recording v2 is blocked")
	}
	assertLegacySchema(t, store.db)
	assertTokenIndexes(t, store.db)
	assertLegacyRows(t, store.db, legacy)
	var tempTables int
	if err := store.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = '_auth_tokens_v2_migration'`).
		Scan(&tempTables); err != nil {
		t.Fatal(err)
	}
	if tempTables != 0 {
		t.Fatalf("temporary migration table left behind: %d", tempTables)
	}
	var versions int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM schema_migrations`).Scan(&versions); err != nil {
		t.Fatal(err)
	}
	if versions != 1 {
		t.Fatalf("schema versions after rollback = %d", versions)
	}

	rawExec(t, path, `DROP TRIGGER block_token_v2;`)
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("retry migration: %v", err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("repeat migration: %v", err)
	}
	assertWriteSchema(t, store.db)
	assertLegacyRows(t, store.db, legacy)
	if err := store.Load(ctx); err != nil {
		t.Fatal(err)
	}
	if role, ok := store.Authenticate(secret); !ok || role != RoleRead {
		t.Fatalf("legacy token after retry = %q %v", role, ok)
	}
	if _, err := store.Create(ctx, "write after retry", RoleWrite); err != nil {
		t.Fatal(err)
	}
}

func TestMigrateFailurePathsRollBackAndCanRetry(t *testing.T) {
	t.Run("schema migrations view", func(t *testing.T) {
		ctx := context.Background()
		path := filepath.Join(t.TempDir(), "users.db")
		rawExec(t, path, `CREATE VIEW schema_migrations AS SELECT 1 AS version, 1 AS applied_at;`)
		store := mustOpenStore(t, path)
		defer store.Close()
		if err := store.Migrate(ctx); err == nil {
			t.Fatal("migration should reject a schema_migrations view")
		}
		assertTableCount(t, store.db, "auth_tokens", 0)
		rawExec(t, path, `DROP VIEW schema_migrations;`)
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("retry migration: %v", err)
		}
		assertWriteSchema(t, store.db)
	})

	t.Run("auth tokens view", func(t *testing.T) {
		ctx := context.Background()
		path := filepath.Join(t.TempDir(), "users.db")
		rawExec(t, path, `
CREATE TABLE schema_migrations (
  version INTEGER PRIMARY KEY,
  applied_at INTEGER NOT NULL
);
CREATE VIEW auth_tokens AS SELECT 'id' AS id;`)
		store := mustOpenStore(t, path)
		defer store.Close()
		if err := store.Migrate(ctx); err == nil {
			t.Fatal("migration should reject an auth_tokens view")
		}
		assertTableCount(t, store.db, "auth_tokens", 0)
		rawExec(t, path, `DROP VIEW auth_tokens;`)
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("retry migration: %v", err)
		}
		assertWriteSchema(t, store.db)
	})

	t.Run("legacy copy failure", func(t *testing.T) {
		ctx := context.Background()
		path := filepath.Join(t.TempDir(), "users.db")
		const secret = "vfast_copy_failure_secret"
		rawExec(t, path, fmt.Sprintf(`
CREATE TABLE schema_migrations (
  version INTEGER PRIMARY KEY,
  applied_at INTEGER NOT NULL
);
INSERT INTO schema_migrations VALUES(1, 1);
CREATE TABLE auth_tokens (
  id TEXT PRIMARY KEY,
  name TEXT,
  role TEXT NOT NULL CHECK (role IN ('read', 'admin')),
  token_hash TEXT NOT NULL UNIQUE,
  token_prefix TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  revoked_at INTEGER
);
CREATE INDEX idx_auth_tokens_created ON auth_tokens(created_at DESC);
CREATE INDEX idx_auth_tokens_revoked ON auth_tokens(revoked_at);
INSERT INTO auth_tokens VALUES('copy-fail', NULL, 'read', '%s', '%s', 7, NULL);`,
			hashToken(secret), preview(secret)))
		store := mustOpenStore(t, path)
		defer store.Close()
		if err := store.Migrate(ctx); err == nil {
			t.Fatal("migration should reject a NULL legacy name")
		}
		assertLegacySchema(t, store.db)
		assertTokenIndexes(t, store.db)
		assertTableCount(t, store.db, "_auth_tokens_v2_migration", 0)
		var name sql.NullString
		if err := store.db.QueryRow(`SELECT name FROM auth_tokens WHERE id = 'copy-fail'`).Scan(&name); err != nil {
			t.Fatal(err)
		}
		if name.Valid {
			t.Fatalf("failed migration changed legacy name: %q", name.String)
		}

		rawExec(t, path, `UPDATE auth_tokens SET name = 'fixed' WHERE id = 'copy-fail';`)
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("retry migration: %v", err)
		}
		assertWriteSchema(t, store.db)
		assertTokenIndexes(t, store.db)
		if err := store.Load(ctx); err != nil {
			t.Fatal(err)
		}
		if role, ok := store.Authenticate(secret); !ok || role != RoleRead {
			t.Fatalf("legacy token after retry = %q %v", role, ok)
		}
	})

	t.Run("incompatible auth tokens table", func(t *testing.T) {
		ctx := context.Background()
		path := filepath.Join(t.TempDir(), "users.db")
		rawExec(t, path, `CREATE TABLE auth_tokens (id TEXT PRIMARY KEY);`)
		store := mustOpenStore(t, path)
		defer store.Close()
		if err := store.Migrate(ctx); err == nil {
			t.Fatal("migration should reject a table missing indexed columns")
		}
		assertLegacySchema(t, store.db)
		rawExec(t, path, `DROP TABLE auth_tokens;`)
		if err := store.Migrate(ctx); err != nil {
			t.Fatalf("retry migration: %v", err)
		}
		assertWriteSchema(t, store.db)
		assertTokenIndexes(t, store.db)
	})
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

func mustOpenStore(t *testing.T, path string) *Store {
	t.Helper()
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func assertTableCount(t *testing.T, db *sql.DB, name string, want int) {
	t.Helper()
	var count int
	if err := db.QueryRow(
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = ?`, name).
		Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != want {
		t.Fatalf("table %q count = %d, want %d", name, count, want)
	}
}

type legacyTokenRow struct {
	ID, Name, Role, Secret, Prefix string
	CreatedAt, RevokedAt           int64
}

func writeLegacyUsersDB(t *testing.T, path string, tokens ...legacyTokenRow) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`
CREATE TABLE schema_migrations (
  version INTEGER PRIMARY KEY,
  applied_at INTEGER NOT NULL
);
INSERT INTO schema_migrations VALUES(1, 1);
CREATE TABLE auth_tokens (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  role TEXT NOT NULL CHECK (role IN ('read', 'admin')),
  token_hash TEXT NOT NULL UNIQUE,
  token_prefix TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  revoked_at INTEGER
);
CREATE INDEX idx_auth_tokens_created ON auth_tokens(created_at DESC);
CREATE INDEX idx_auth_tokens_revoked ON auth_tokens(revoked_at);`); err != nil {
		t.Fatal(err)
	}
	for _, token := range tokens {
		var revokedAt any
		if token.RevokedAt != 0 {
			revokedAt = token.RevokedAt
		}
		if _, err := tx.Exec(`
INSERT INTO auth_tokens(id, name, role, token_hash, token_prefix, created_at, revoked_at)
VALUES(?,?,?,?,?,?,?)`,
			token.ID, token.Name, token.Role, hashToken(token.Secret), token.Prefix,
			token.CreatedAt, revokedAt); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func assertLegacyRows(t *testing.T, db *sql.DB, want []legacyTokenRow) {
	t.Helper()
	rows, err := db.Query(`
SELECT id, name, role, token_hash, token_prefix, created_at, revoked_at
FROM auth_tokens`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type storedRow struct {
		name, role, hash, prefix string
		createdAt                int64
		revokedAt                sql.NullInt64
	}
	stored := make(map[string]storedRow)
	for rows.Next() {
		var id string
		var row storedRow
		if err := rows.Scan(&id, &row.name, &row.role, &row.hash, &row.prefix, &row.createdAt, &row.revokedAt); err != nil {
			t.Fatal(err)
		}
		stored[id] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for _, token := range want {
		row, ok := stored[token.ID]
		if !ok {
			t.Fatalf("legacy token %q missing", token.ID)
		}
		wantRevoked := sql.NullInt64{}
		if token.RevokedAt != 0 {
			wantRevoked = sql.NullInt64{Int64: token.RevokedAt, Valid: true}
		}
		if row.name != token.Name || row.role != token.Role || row.hash != hashToken(token.Secret) ||
			row.prefix != token.Prefix || row.createdAt != token.CreatedAt || row.revokedAt != wantRevoked {
			t.Fatalf("legacy token %q changed: %+v", token.ID, row)
		}
	}
}

func assertWriteSchema(t *testing.T, db *sql.DB) {
	t.Helper()
	var tableSQL string
	if err := db.QueryRow(
		`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'auth_tokens'`).
		Scan(&tableSQL); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.ToLower(tableSQL), "'write'") {
		t.Fatalf("auth_tokens schema does not allow write: %s", tableSQL)
	}
}

func assertLegacySchema(t *testing.T, db *sql.DB) {
	t.Helper()
	var tableSQL string
	if err := db.QueryRow(
		`SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'auth_tokens'`).
		Scan(&tableSQL); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.ToLower(tableSQL), "'write'") {
		t.Fatalf("legacy auth_tokens schema unexpectedly upgraded: %s", tableSQL)
	}
}

func assertTokenIndexes(t *testing.T, db *sql.DB) {
	t.Helper()
	for _, name := range []string{"idx_auth_tokens_created", "idx_auth_tokens_revoked"} {
		var count int
		if err := db.QueryRow(`
SELECT COUNT(*) FROM sqlite_master
WHERE type = 'index' AND tbl_name = 'auth_tokens' AND name = ? AND sql IS NOT NULL`,
			name).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Fatalf("token index %q count = %d", name, count)
		}
	}
	rows, err := db.Query(`PRAGMA index_list('auth_tokens')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	unique := false
	for rows.Next() {
		var (
			seq, isUnique, partial int
			name, origin           string
		)
		if err := rows.Scan(&seq, &name, &isUnique, &origin, &partial); err != nil {
			t.Fatal(err)
		}
		if isUnique == 1 && origin == "u" {
			unique = true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !unique {
		t.Fatal("token_hash unique index missing")
	}
}
