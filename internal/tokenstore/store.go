// Package tokenstore 持久化并校验管理页面签发的随机 API 令牌。
package tokenstore

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"
)

const (
	// RoleRead 只能访问只读接口。
	RoleRead = "read"
	// RoleWrite 可以访问只读和写入接口。
	RoleWrite = "write"
	// RoleAdmin 可以访问只读和管理接口。
	RoleAdmin = "admin"

	tokenPrefix = "vfast_"
	nameLimit   = 64

	tokenSchemaVersion = 2
)

var (
	// ErrNotFound 表示令牌不存在。
	ErrNotFound = errors.New("token not found")
	// ErrInvalidName 表示令牌名称不符合要求。
	ErrInvalidName = errors.New("token name must be 1-64 characters")
	// ErrInvalidRole 表示令牌权限不属于 read/write/admin。
	ErrInvalidRole = errors.New("token role must be read, write or admin")
	// ErrRevoked 表示令牌已经吊销，不能再复制明文。
	ErrRevoked = errors.New("token revoked")
	// ErrSecretUnavailable 表示旧令牌只保存了哈希，无法恢复明文。
	ErrSecretUnavailable = errors.New("token secret unavailable")
)

const schemaMigrationsSQL = `
CREATE TABLE IF NOT EXISTS schema_migrations (
  version INTEGER PRIMARY KEY,
  applied_at INTEGER NOT NULL
);
`

const authTokensTableDefinition = `(
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  role TEXT NOT NULL CHECK (role IN ('read', 'write', 'admin')),
  token_hash TEXT NOT NULL UNIQUE,
	secret TEXT NOT NULL DEFAULT '',
  token_prefix TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  revoked_at INTEGER
)`

const authTokensTableSQL = `
CREATE TABLE IF NOT EXISTS auth_tokens ` + authTokensTableDefinition + `;
`

const migrateAuthTokensV2SQL = `
DROP TABLE IF EXISTS _auth_tokens_v2_migration;
CREATE TABLE _auth_tokens_v2_migration ` + authTokensTableDefinition + `;
INSERT INTO _auth_tokens_v2_migration(id, name, role, token_hash, token_prefix, created_at, revoked_at)
SELECT id, name, role, token_hash, token_prefix, created_at, revoked_at
FROM auth_tokens;
DROP TABLE auth_tokens;
ALTER TABLE _auth_tokens_v2_migration RENAME TO auth_tokens;
`

const authTokensIndexSQL = `
CREATE INDEX IF NOT EXISTS idx_auth_tokens_created ON auth_tokens(created_at DESC);
CREATE INDEX IF NOT EXISTS idx_auth_tokens_revoked ON auth_tokens(revoked_at);
`

// Token 是可对外展示的令牌元数据，不包含明文或哈希。
type Token struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Role      string `json:"role"`
	Prefix    string `json:"token_prefix"`
	Secret    string `json:"-"`
	CanCopy   bool   `json:"can_copy"`
	CreatedAt int64  `json:"created_at"`
	RevokedAt int64  `json:"revoked_at,omitempty"`
}

// Issued 是创建令牌的结果；Secret 只应在创建响应中返回一次。
type Issued struct {
	Token  Token  `json:"item"`
	Secret string `json:"token"`
}

// Store 是 users.db 中 auth_tokens 表的句柄。
//
// active 保存未吊销令牌的哈希到权限映射，让每次 API 认证只需内存查找。
type Store struct {
	db         *sql.DB
	writeMu    sync.Mutex
	mu         sync.RWMutex
	active     map[string]string
	secretKey  []byte
	loadActive func(context.Context) error
}

// Open 打开（必要时创建）users.db。
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create users dir: %w", err)
	}
	secretKey, err := loadSecretKey(filepath.Join(filepath.Dir(path), ".token-key"))
	if err != nil {
		return nil, fmt.Errorf("load token key: %w", err)
	}
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=cache_size(-4096)&_pragma=temp_store(MEMORY)&_pragma=synchronous(NORMAL)", path)
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open users: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping users: %w", err)
	}
	return &Store{db: db, active: make(map[string]string), secretKey: secretKey}, nil
}

// Close 关闭底层连接。
func (s *Store) Close() error { return s.db.Close() }

// Migrate 建立或升级认证表结构。
func (s *Store) Migrate(ctx context.Context) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin token migration: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, schemaMigrationsSQL); err != nil {
		return fmt.Errorf("migrate tokens: %w", err)
	}
	tableSQL, err := authTokensSchema(ctx, tx)
	if err != nil {
		return fmt.Errorf("inspect tokens: %w", err)
	}
	if tableSQL == "" {
		if _, err := tx.ExecContext(ctx, authTokensTableSQL); err != nil {
			return fmt.Errorf("migrate tokens: %w", err)
		}
	} else if isLegacyAuthTokensSchema(tableSQL) {
		if _, err := tx.ExecContext(ctx, migrateAuthTokensV2SQL); err != nil {
			return fmt.Errorf("migrate tokens v2: %w", err)
		}
	}
	columns, err := authTokenColumns(ctx, tx)
	if err != nil {
		return fmt.Errorf("inspect token columns: %w", err)
	}
	if tableSQL != "" && !columns["secret"] {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE auth_tokens ADD COLUMN secret TEXT NOT NULL DEFAULT ''`); err != nil {
			return fmt.Errorf("migrate token secrets: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, authTokensIndexSQL); err != nil {
		return fmt.Errorf("migrate token indexes: %w", err)
	}
	now := time.Now().Unix()
	if _, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO schema_migrations(version, applied_at)
VALUES(1, ?), (?, ?)`, now, tokenSchemaVersion, now); err != nil {
		return fmt.Errorf("record token migration: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit token migration: %w", err)
	}
	return nil
}

func authTokensSchema(ctx context.Context, tx *sql.Tx) (string, error) {
	var tableSQL string
	err := tx.QueryRowContext(ctx,
		`SELECT COALESCE((
SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'auth_tokens'
), '')`).
		Scan(&tableSQL)
	return tableSQL, err
}

func authTokenColumns(ctx context.Context, tx *sql.Tx) (map[string]bool, error) {
	rows, err := tx.QueryContext(ctx, `PRAGMA table_info(auth_tokens)`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	columns := make(map[string]bool)
	for rows.Next() {
		var (
			cid        int
			name       string
			dataType   string
			notNull    int
			defaultV   any
			primaryKey int
		)
		if err := rows.Scan(&cid, &name, &dataType, &notNull, &defaultV, &primaryKey); err != nil {
			return nil, err
		}
		columns[strings.ToLower(name)] = true
	}
	return columns, rows.Err()
}

func isLegacyAuthTokensSchema(tableSQL string) bool {
	normalized := strings.ToLower(tableSQL)
	return strings.Contains(normalized, "check") &&
		strings.Contains(normalized, "'read'") &&
		strings.Contains(normalized, "'admin'") &&
		!strings.Contains(normalized, "'write'")
}

// Load 把所有未吊销令牌载入内存；服务启动和写入后调用。
func (s *Store) Load(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx,
		`SELECT token_hash, role FROM auth_tokens WHERE revoked_at IS NULL`)
	if err != nil {
		return fmt.Errorf("load tokens: %w", err)
	}
	defer rows.Close()
	active := make(map[string]string)
	for rows.Next() {
		var hash, role string
		if err := rows.Scan(&hash, &role); err != nil {
			return fmt.Errorf("scan token: %w", err)
		}
		active[hash] = role
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate tokens: %w", err)
	}
	s.mu.Lock()
	s.active = active
	s.mu.Unlock()
	return nil
}

func (s *Store) reload(ctx context.Context) error {
	if s.loadActive != nil {
		return s.loadActive(ctx)
	}
	return s.Load(ctx)
}

// Authenticate 返回令牌对应的权限；明文不会写入数据库。
func (s *Store) Authenticate(token string) (string, bool) {
	if token == "" {
		return "", false
	}
	hash := hashToken(token)
	s.mu.RLock()
	role, ok := s.active[hash]
	s.mu.RUnlock()
	return role, ok
}

// List 返回全部令牌元数据，包括已吊销记录。
func (s *Store) List(ctx context.Context) ([]Token, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, name, role, token_prefix, CASE WHEN secret <> '' THEN 1 ELSE 0 END,
       created_at, COALESCE(revoked_at, 0)
FROM auth_tokens
ORDER BY created_at DESC, id`)
	if err != nil {
		return nil, fmt.Errorf("list tokens: %w", err)
	}
	defer rows.Close()
	items := make([]Token, 0)
	for rows.Next() {
		var item Token
		var canCopy int
		if err := rows.Scan(&item.ID, &item.Name, &item.Role, &item.Prefix, &canCopy, &item.CreatedAt, &item.RevokedAt); err != nil {
			return nil, fmt.Errorf("scan token list: %w", err)
		}
		item.CanCopy = canCopy != 0
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate token list: %w", err)
	}
	return items, nil
}

// Create 生成 256 位随机令牌，只保存 SHA-256 哈希，并返回一次明文。
func (s *Store) Create(ctx context.Context, name, role string) (Issued, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > nameLimit {
		return Issued{}, ErrInvalidName
	}
	if role != RoleRead && role != RoleWrite && role != RoleAdmin {
		return Issued{}, ErrInvalidRole
	}
	secret := randomToken()
	id := randomID()
	now := time.Now().Unix()
	item := Token{
		ID:        id,
		Name:      name,
		Role:      role,
		Secret:    secret,
		Prefix:    preview(secret),
		CanCopy:   true,
		CreatedAt: now,
	}
	encrypted, err := s.encryptSecret(secret)
	if err != nil {
		return Issued{}, err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.db.ExecContext(ctx, `
INSERT INTO auth_tokens(id, name, role, token_hash, secret, token_prefix, created_at)
VALUES(?,?,?,?,?,?,?)`,
		item.ID, item.Name, item.Role, hashToken(secret), encrypted, item.Prefix, item.CreatedAt); err != nil {
		return Issued{}, fmt.Errorf("insert token: %w", err)
	}
	if err := s.Load(ctx); err != nil {
		return Issued{}, err
	}
	item.Secret = ""
	return Issued{Token: item, Secret: secret}, nil
}

// Revoke 吊销令牌并立即从内存认证表移除；重复吊销保持成功。
func (s *Store) Revoke(ctx context.Context, id string) (Token, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	var item Token
	var tokenHash string
	var canCopy int
	err := s.db.QueryRowContext(ctx, `
SELECT id, name, role, token_hash, token_prefix, CASE WHEN secret <> '' THEN 1 ELSE 0 END,
       created_at, COALESCE(revoked_at, 0)
FROM auth_tokens WHERE id = ?`, id).
		Scan(&item.ID, &item.Name, &item.Role, &tokenHash, &item.Prefix, &canCopy, &item.CreatedAt, &item.RevokedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Token{}, ErrNotFound
	}
	if err != nil {
		return Token{}, fmt.Errorf("find token: %w", err)
	}
	now := time.Now().Unix()
	if item.RevokedAt == 0 {
		item.RevokedAt = now
	}
	item.CanCopy = canCopy != 0
	if _, err := s.db.ExecContext(ctx,
		`UPDATE auth_tokens SET revoked_at = COALESCE(revoked_at, ?) WHERE id = ?`,
		now, id); err != nil {
		return Token{}, fmt.Errorf("revoke token: %w", err)
	}
	s.mu.Lock()
	delete(s.active, tokenHash)
	s.mu.Unlock()
	if err := s.reload(ctx); err != nil {
		return Token{}, err
	}
	return item, nil
}

// Secret returns the copyable plaintext for an active token. New rows are
// encrypted with a local 0600 key; legacy hash-only rows cannot be recovered.
func (s *Store) Secret(ctx context.Context, id string) (string, error) {
	var (
		stored    string
		revokedAt sql.NullInt64
	)
	err := s.db.QueryRowContext(ctx,
		`SELECT secret, revoked_at FROM auth_tokens WHERE id = ?`, id).
		Scan(&stored, &revokedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", fmt.Errorf("read token secret: %w", err)
	}
	if revokedAt.Valid {
		return "", ErrRevoked
	}
	if strings.TrimSpace(stored) == "" {
		return "", ErrSecretUnavailable
	}
	secret, err := s.decryptSecret(stored)
	if err != nil {
		return "", err
	}
	return secret, nil
}

func loadSecretKey(path string) ([]byte, error) {
	key, err := os.ReadFile(path)
	if err == nil {
		if len(key) != 32 {
			return nil, errors.New("token key must contain exactly 32 bytes")
		}
		return key, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	key = make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, key); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return loadSecretKey(path)
		}
		return nil, err
	}
	if _, err := file.Write(key); err != nil {
		file.Close()
		return nil, err
	}
	if err := file.Close(); err != nil {
		return nil, err
	}
	return key, nil
}

func (s *Store) encryptSecret(secret string) (string, error) {
	block, err := aes.NewCipher(s.secretKey)
	if err != nil {
		return "", fmt.Errorf("create token cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("create token GCM: %w", err)
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", fmt.Errorf("generate token nonce: %w", err)
	}
	payload := gcm.Seal(nil, nonce, []byte(secret), nil)
	return "enc:v1:" + base64.RawURLEncoding.EncodeToString(append(nonce, payload...)), nil
}

func (s *Store) decryptSecret(stored string) (string, error) {
	if !strings.HasPrefix(stored, "enc:v1:") {
		// Version 2 initially stored plaintext. Keep it readable so upgrades do
		// not strand tokens created before encryption was added.
		if strings.HasPrefix(stored, tokenPrefix) {
			return stored, nil
		}
		return "", ErrSecretUnavailable
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(stored, "enc:v1:"))
	if err != nil {
		return "", ErrSecretUnavailable
	}
	block, err := aes.NewCipher(s.secretKey)
	if err != nil {
		return "", fmt.Errorf("create token cipher: %w", err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", fmt.Errorf("create token GCM: %w", err)
	}
	if len(raw) < gcm.NonceSize() {
		return "", ErrSecretUnavailable
	}
	secret, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	if err != nil {
		return "", ErrSecretUnavailable
	}
	return string(secret), nil
}

func hashToken(token string) string {
	hash := sha256.Sum256([]byte(token))
	return hex.EncodeToString(hash[:])
}

func randomToken() string {
	buf := make([]byte, 32)
	_, _ = rand.Read(buf)
	return tokenPrefix + base64.RawURLEncoding.EncodeToString(buf)
}

func randomID() string {
	buf := make([]byte, 16)
	_, _ = rand.Read(buf)
	return hex.EncodeToString(buf)
}

func preview(token string) string {
	const length = 13
	if len(token) <= length {
		return token
	}
	return token[:length]
}
