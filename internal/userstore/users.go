package userstore

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"
)

var (
	ErrInvalidUser = errors.New("name and password are required")
	ErrUserExists  = errors.New("user name already exists")
)

const (
	localPasswordPrefix = "pbkdf2-sha256$"
	localPasswordRounds = 600_000
)

// CreateUser creates a local login with a separate identity and a required password.
func (s *Store) CreateUser(ctx context.Context, name, password string) (User, error) {
	name = strings.TrimSpace(name)
	if name == "" || strings.TrimSpace(password) == "" {
		return User{}, ErrInvalidUser
	}
	id, err := randomHex(16)
	if err != nil {
		return User{}, err
	}
	var salt [16]byte
	rand.Read(salt[:])
	key, err := pbkdf2.Key(sha256.New, password, salt[:], localPasswordRounds, sha256.Size)
	if err != nil {
		return User{}, err
	}
	encoded := localPasswordPrefix + hex.EncodeToString(salt[:]) + "$" + hex.EncodeToString(key)
	now := time.Now().Unix()
	result, err := s.db.ExecContext(ctx, `
INSERT INTO vfast_users(id, name, password, created_at, updated_at)
SELECT ?, ?, ?, ?, ?
WHERE NOT EXISTS (SELECT 1 FROM vfast_users WHERE name = ? COLLATE NOCASE)`,
		id, name, encoded, now, now, name)
	if err != nil {
		return User{}, fmt.Errorf("create user: %w", err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return User{}, err
	}
	if count == 0 {
		return User{}, ErrUserExists
	}
	return User{ID: id, Name: name, CreatedAt: now, UpdatedAt: now, HasPassword: true}, nil
}

func localPasswordMatches(stored, password string) bool {
	encoded, hashed := strings.CutPrefix(stored, localPasswordPrefix)
	if !hashed {
		// The built-in account and older local rows use the original password field.
		want, got := sha256.Sum256([]byte(stored)), sha256.Sum256([]byte(password))
		return subtle.ConstantTimeCompare(want[:], got[:]) == 1
	}
	saltHex, keyHex, ok := strings.Cut(encoded, "$")
	salt, saltErr := hex.DecodeString(saltHex)
	want, keyErr := hex.DecodeString(keyHex)
	if !ok || saltErr != nil || keyErr != nil || len(salt) != 16 || len(want) != sha256.Size {
		return false
	}
	key, err := pbkdf2.Key(sha256.New, password, salt, localPasswordRounds, sha256.Size)
	return err == nil && subtle.ConstantTimeCompare(want, key) == 1
}
