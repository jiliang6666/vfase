// Package userstore persists Jellyfin-compatible users, user data and playback sessions.
//
// The data lives in users.db, separate from the rebuildable catalog. The API is the
// only writer, and all mutations are committed transactionally.
package userstore

import (
	"context"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"

	"vfast/internal/model"
)

// DefaultUserID is the stable 32-hex identity exposed to Jellyfin clients.
const DefaultUserID = "7f1b6d8d8b8f4a49a6f7666508f0ad14"

// DefaultUserName is the single local compatibility account.
const DefaultUserName = "vfast"

// ErrNotFound indicates that a user, session or user-data row does not exist.
var ErrNotFound = errors.New("not found")

const schemaSQL = `
CREATE TABLE IF NOT EXISTS vfast_users (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  password TEXT NOT NULL DEFAULT '',
  disabled INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS vfast_user_tokens (
  token_hash TEXT PRIMARY KEY,
  user_id TEXT NOT NULL,
  created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_vfast_user_tokens_user ON vfast_user_tokens(user_id);

CREATE TABLE IF NOT EXISTS jellyfin_user_data (
  user_id TEXT NOT NULL,
  item_id TEXT NOT NULL,
  playback_position_ticks INTEGER NOT NULL DEFAULT 0,
  play_count INTEGER NOT NULL DEFAULT 0,
  played INTEGER NOT NULL DEFAULT 0,
  is_favorite INTEGER NOT NULL DEFAULT 0,
  last_played_date TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL,
  PRIMARY KEY (user_id, item_id)
);
CREATE INDEX IF NOT EXISTS idx_jellyfin_user_data_resume
  ON jellyfin_user_data(user_id, playback_position_ticks, updated_at DESC);
CREATE INDEX IF NOT EXISTS idx_jellyfin_user_data_favorite
  ON jellyfin_user_data(user_id, is_favorite);

CREATE TABLE IF NOT EXISTS jellyfin_playback_sessions (
  play_session_id TEXT PRIMARY KEY,
  user_id TEXT NOT NULL,
  item_id TEXT NOT NULL,
  device_id TEXT NOT NULL DEFAULT '',
  client TEXT NOT NULL DEFAULT '',
  playlist_item_id TEXT NOT NULL DEFAULT '',
  position_ticks INTEGER NOT NULL DEFAULT 0,
  paused INTEGER NOT NULL DEFAULT 0,
  play_method TEXT NOT NULL DEFAULT '',
  started_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_jellyfin_sessions_active
  ON jellyfin_playback_sessions(user_id, updated_at DESC);

CREATE TABLE IF NOT EXISTS jellyfin_playback_events (
  event_id TEXT PRIMARY KEY,
  user_id TEXT NOT NULL,
  item_id TEXT NOT NULL,
  play_session_id TEXT NOT NULL DEFAULT '',
  playlist_item_id TEXT NOT NULL DEFAULT '',
  kind TEXT NOT NULL,
  position_ticks INTEGER NOT NULL DEFAULT 0,
  at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_jellyfin_events_item
  ON jellyfin_playback_events(user_id, item_id, at DESC);
`

// User is a compatibility account.
type User struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Disabled  bool   `json:"disabled"`
	CreatedAt int64  `json:"created_at"`
	UpdatedAt int64  `json:"updated_at"`
}

// Session is an active playback session.
type Session struct {
	PlaySessionID  string `json:"play_session_id"`
	UserID         string `json:"user_id"`
	ItemID         string `json:"item_id"`
	DeviceID       string `json:"device_id"`
	Client         string `json:"client"`
	PlaylistItemID string `json:"playlist_item_id"`
	PositionTicks  int64  `json:"position_ticks"`
	Paused         bool   `json:"paused"`
	PlayMethod     string `json:"play_method"`
	StartedAt      int64  `json:"started_at"`
	UpdatedAt      int64  `json:"updated_at"`
}

// Stats describes persisted user behavior.
type Stats struct {
	Users      int `json:"users"`
	Favorites  int `json:"favorites"`
	Played     int `json:"played"`
	Resume     int `json:"resume"`
	PlayCount  int `json:"play_count"`
	Active     int `json:"active_sessions"`
	PlayEvents int `json:"play_events"`
}

// Store is a users.db handle dedicated to compatibility data.
type Store struct {
	db      *sql.DB
	writeMu sync.Mutex
}

// Open opens or creates users.db.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create users dir: %w", err)
	}
	dsn := fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)", path)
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
	return &Store{db: db}, nil
}

// Close closes the database.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	return s.db.Close()
}

// Migrate creates the compatibility tables and the default account.
func (s *Store) Migrate(ctx context.Context) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.db.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("migrate user store: %w", err)
	}
	now := time.Now().Unix()
	_, err := s.db.ExecContext(ctx, `
INSERT INTO vfast_users(id, name, password, disabled, created_at, updated_at)
VALUES(?, ?, '', 0, ?, ?)
ON CONFLICT(id) DO UPDATE SET name = excluded.name`,
		DefaultUserID, DefaultUserName, now, now)
	if err != nil {
		return fmt.Errorf("ensure default user: %w", err)
	}
	return nil
}

// Users returns enabled compatibility users in stable order.
func (s *Store) Users(ctx context.Context) ([]User, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT id, name, disabled, created_at, updated_at
FROM vfast_users WHERE disabled = 0 ORDER BY name, id`)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	defer rows.Close()
	var users []User
	for rows.Next() {
		var user User
		if err := rows.Scan(&user.ID, &user.Name, &user.Disabled, &user.CreatedAt, &user.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan user: %w", err)
		}
		users = append(users, user)
	}
	return users, rows.Err()
}

// User returns one enabled user.
func (s *Store) User(ctx context.Context, id string) (User, error) {
	var user User
	err := s.db.QueryRowContext(ctx, `
SELECT id, name, disabled, created_at, updated_at
FROM vfast_users WHERE id = ? AND disabled = 0`, id).
		Scan(&user.ID, &user.Name, &user.Disabled, &user.CreatedAt, &user.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("find user: %w", err)
	}
	return user, nil
}

// Authenticate checks the local compatibility account. Passwords are intentionally
// passwordless until the multi-user phase; an unknown name or non-empty password fails.
func (s *Store) Authenticate(ctx context.Context, name, password string) (User, error) {
	name = strings.TrimSpace(name)
	var user User
	var storedPassword string
	err := s.db.QueryRowContext(ctx, `
SELECT id, name, password, disabled, created_at, updated_at
FROM vfast_users WHERE name = ? COLLATE NOCASE`, name).
		Scan(&user.ID, &user.Name, &storedPassword, &user.Disabled, &user.CreatedAt, &user.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) || user.Disabled || password != storedPassword {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("authenticate user: %w", err)
	}
	return user, nil
}

// IssueToken creates a user access token and stores only its SHA-256 hash.
func (s *Store) IssueToken(ctx context.Context, userID string) (string, error) {
	token, err := randomHex(32)
	if err != nil {
		return "", err
	}
	if _, err := s.db.ExecContext(ctx, `
INSERT INTO vfast_user_tokens(token_hash, user_id, created_at) VALUES(?,?,?)`,
		hashToken(token), userID, time.Now().Unix()); err != nil {
		return "", fmt.Errorf("issue user token: %w", err)
	}
	return token, nil
}

// ValidateToken returns the user associated with a user access token.
func (s *Store) ValidateToken(ctx context.Context, token string) (User, error) {
	if strings.TrimSpace(token) == "" {
		return User{}, ErrNotFound
	}
	var userID string
	err := s.db.QueryRowContext(ctx, `
SELECT t.user_id FROM vfast_user_tokens t
JOIN vfast_users u ON u.id = t.user_id AND u.disabled = 0
WHERE t.token_hash = ?`, hashToken(token)).Scan(&userID)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("validate user token: %w", err)
	}
	return s.User(ctx, userID)
}

// UserData returns a specific row, or zero-valued defaults when none exists.
func (s *Store) UserData(ctx context.Context, userID, itemID string) (model.UserData, error) {
	value := model.UserData{UserID: userID, ItemID: itemID}
	var played, favorite int
	err := s.db.QueryRowContext(ctx, `
SELECT playback_position_ticks, play_count, played, is_favorite, last_played_date, updated_at
FROM jellyfin_user_data WHERE user_id = ? AND item_id = ?`, userID, itemID).
		Scan(&value.PlaybackPositionTicks, &value.PlayCount, &played, &favorite,
			&value.LastPlayedDate, &value.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return value, nil
	}
	if err != nil {
		return model.UserData{}, fmt.Errorf("read user data: %w", err)
	}
	value.Played = played != 0
	value.IsFavorite = favorite != 0
	return value, nil
}

// AllUserData returns every row for a user keyed by item ID.
func (s *Store) AllUserData(ctx context.Context, userID string) (map[string]model.UserData, error) {
	rows, err := s.db.QueryContext(ctx, `
SELECT item_id, playback_position_ticks, play_count, played, is_favorite,
       last_played_date, updated_at
FROM jellyfin_user_data WHERE user_id = ?`, userID)
	if err != nil {
		return nil, fmt.Errorf("list user data: %w", err)
	}
	defer rows.Close()
	result := make(map[string]model.UserData)
	for rows.Next() {
		var value model.UserData
		var played, favorite int
		value.UserID = userID
		if err := rows.Scan(&value.ItemID, &value.PlaybackPositionTicks, &value.PlayCount,
			&played, &favorite, &value.LastPlayedDate, &value.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan user data: %w", err)
		}
		value.Played = played != 0
		value.IsFavorite = favorite != 0
		result[value.ItemID] = value
	}
	return result, rows.Err()
}

// PutUserData writes a complete user-data row.
func (s *Store) PutUserData(ctx context.Context, value model.UserData) error {
	if value.UserID == "" || value.ItemID == "" {
		return errors.New("user id and item id are required")
	}
	if value.UpdatedAt == 0 {
		value.UpdatedAt = time.Now().Unix()
	}
	_, err := s.db.ExecContext(ctx, `
INSERT INTO jellyfin_user_data(
  user_id, item_id, playback_position_ticks, play_count, played, is_favorite,
  last_played_date, updated_at
) VALUES(?,?,?,?,?,?,?,?)
ON CONFLICT(user_id, item_id) DO UPDATE SET
  playback_position_ticks = excluded.playback_position_ticks,
  play_count = excluded.play_count,
  played = excluded.played,
  is_favorite = excluded.is_favorite,
  last_played_date = excluded.last_played_date,
  updated_at = excluded.updated_at`,
		value.UserID, value.ItemID, value.PlaybackPositionTicks, value.PlayCount,
		boolInt(value.Played), boolInt(value.IsFavorite), value.LastPlayedDate, value.UpdatedAt)
	if err != nil {
		return fmt.Errorf("write user data: %w", err)
	}
	return nil
}

// SetFavorite updates only the favorite flag.
func (s *Store) SetFavorite(ctx context.Context, userID, itemID string, favorite bool) error {
	value, err := s.UserData(ctx, userID, itemID)
	if err != nil {
		return err
	}
	value.IsFavorite = favorite
	return s.PutUserData(ctx, value)
}

// PutUserDataPatch applies fields present in a playback report without erasing
// fields the client intentionally omitted.
func (s *Store) PutUserDataPatch(ctx context.Context, userID, itemID string, patch model.UserData,
	hasPosition, hasPlayed, hasFavorite, hasPlayCount bool) (model.UserData, error) {
	value, err := s.UserData(ctx, userID, itemID)
	if err != nil {
		return model.UserData{}, err
	}
	if hasPosition {
		value.PlaybackPositionTicks = max(0, patch.PlaybackPositionTicks)
	}
	if hasPlayed {
		value.Played = patch.Played
		if value.Played {
			value.PlaybackPositionTicks = 0
		}
	}
	if hasFavorite {
		value.IsFavorite = patch.IsFavorite
	}
	if hasPlayCount {
		value.PlayCount = max(0, patch.PlayCount)
	}
	if patch.LastPlayedDate != "" {
		value.LastPlayedDate = patch.LastPlayedDate
	}
	if err := s.PutUserData(ctx, value); err != nil {
		return model.UserData{}, err
	}
	return value, nil
}

// SetPlayed updates the watched state and clears the resume position.
func (s *Store) SetPlayed(ctx context.Context, userID, itemID string, played bool) (model.UserData, error) {
	value, err := s.UserData(ctx, userID, itemID)
	if err != nil {
		return model.UserData{}, err
	}
	value.Played = played
	value.PlaybackPositionTicks = 0
	if err := s.PutUserData(ctx, value); err != nil {
		return model.UserData{}, err
	}
	return value, nil
}

// Resume returns items with unfinished playback in most-recent order.
func (s *Store) Resume(ctx context.Context, userID string, limit int) ([]model.UserData, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := s.db.QueryContext(ctx, `
SELECT item_id, playback_position_ticks, play_count, played, is_favorite,
       last_played_date, updated_at
FROM jellyfin_user_data
WHERE user_id = ? AND playback_position_ticks > 0
ORDER BY updated_at DESC, item_id LIMIT ?`, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("list resume: %w", err)
	}
	defer rows.Close()
	var result []model.UserData
	for rows.Next() {
		value := model.UserData{UserID: userID}
		var played, favorite int
		if err := rows.Scan(&value.ItemID, &value.PlaybackPositionTicks, &value.PlayCount,
			&played, &favorite, &value.LastPlayedDate, &value.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan resume: %w", err)
		}
		value.Played = played != 0
		value.IsFavorite = favorite != 0
		result = append(result, value)
	}
	return result, rows.Err()
}

// StartSession records a playback start, increments PlayCount once per playlist
// item, and upserts the active session.
func (s *Store) StartSession(ctx context.Context, session Session) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if session.PlaySessionID == "" || session.UserID == "" || session.ItemID == "" {
		return errors.New("play session, user and item are required")
	}
	now := time.Now().Unix()
	if session.StartedAt == 0 {
		session.StartedAt = now
	}
	session.UpdatedAt = now
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin playback start: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
INSERT INTO jellyfin_playback_sessions(
  play_session_id, user_id, item_id, device_id, client, playlist_item_id,
  position_ticks, paused, play_method, started_at, updated_at
) VALUES(?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(play_session_id) DO UPDATE SET
  user_id=excluded.user_id, item_id=excluded.item_id, device_id=excluded.device_id,
  client=excluded.client, playlist_item_id=excluded.playlist_item_id,
  position_ticks=excluded.position_ticks, paused=excluded.paused,
  play_method=excluded.play_method, updated_at=excluded.updated_at`,
		session.PlaySessionID, session.UserID, session.ItemID, session.DeviceID,
		session.Client, session.PlaylistItemID, max(0, session.PositionTicks),
		boolInt(session.Paused), session.PlayMethod, session.StartedAt, session.UpdatedAt); err != nil {
		return fmt.Errorf("start playback session: %w", err)
	}
	eventKey := session.PlaylistItemID
	if eventKey == "" {
		eventKey = session.PlaySessionID
	}
	eventID := session.UserID + ":" + session.ItemID + ":" + eventKey
	result, err := tx.ExecContext(ctx, `
INSERT OR IGNORE INTO jellyfin_playback_events(
  event_id, user_id, item_id, play_session_id, playlist_item_id, kind, position_ticks, at
) VALUES(?,?,?,?,?,'start',?,?)`,
		eventID, session.UserID, session.ItemID, session.PlaySessionID,
		session.PlaylistItemID, max(0, session.PositionTicks), now)
	if err != nil {
		return fmt.Errorf("record playback start: %w", err)
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read playback start result: %w", err)
	}
	if inserted > 0 {
		_, err = tx.ExecContext(ctx, `
INSERT INTO jellyfin_user_data(
  user_id, item_id, playback_position_ticks, play_count, played, is_favorite,
  last_played_date, updated_at
) VALUES(?,?,?,1,0,0,?,?)
ON CONFLICT(user_id, item_id) DO UPDATE SET
  play_count = jellyfin_user_data.play_count + 1,
  last_played_date = excluded.last_played_date,
  updated_at = excluded.updated_at`,
			session.UserID, session.ItemID, max(0, session.PositionTicks),
			time.Unix(now, 0).UTC().Format(time.RFC3339), now)
		if err != nil {
			return fmt.Errorf("increment play count: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit playback start: %w", err)
	}
	return nil
}

// UpdateSession updates progress for an active session and its user data.
func (s *Store) UpdateSession(ctx context.Context, session Session) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	now := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin playback progress: %w", err)
	}
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `
UPDATE jellyfin_playback_sessions SET
  position_ticks=?, paused=?, play_method=?, updated_at=?
WHERE play_session_id=?`,
		max(0, session.PositionTicks), boolInt(session.Paused), session.PlayMethod,
		now, session.PlaySessionID)
	if err != nil {
		return fmt.Errorf("update playback session: %w", err)
	}
	if count, _ := result.RowsAffected(); count == 0 {
		return ErrNotFound
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO jellyfin_playback_events(
  event_id, user_id, item_id, play_session_id, playlist_item_id, kind, position_ticks, at
) VALUES(?,?,?,?,?,'progress',?,?)`,
		fmt.Sprintf("%s:%d", session.PlaySessionID, now), session.UserID, session.ItemID,
		session.PlaySessionID, session.PlaylistItemID, max(0, session.PositionTicks), now); err != nil {
		return fmt.Errorf("record playback progress: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO jellyfin_user_data(
  user_id, item_id, playback_position_ticks, play_count, played, is_favorite,
  last_played_date, updated_at
) VALUES(?,?,?,0,0,0,'',?)
ON CONFLICT(user_id, item_id) DO UPDATE SET
  playback_position_ticks=excluded.playback_position_ticks,
  last_played_date=CASE WHEN excluded.last_played_date <> '' THEN excluded.last_played_date
                        ELSE jellyfin_user_data.last_played_date END,
  updated_at=excluded.updated_at`,
		session.UserID, session.ItemID, max(0, session.PositionTicks), now); err != nil {
		return fmt.Errorf("save playback progress: %w", err)
	}
	return tx.Commit()
}

// StopSession removes the active session and records its final position.
func (s *Store) StopSession(ctx context.Context, playSessionID string, positionTicks int64) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	now := time.Now().Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin playback stop: %w", err)
	}
	defer tx.Rollback()
	var session Session
	err = tx.QueryRowContext(ctx, `
SELECT play_session_id, user_id, item_id, device_id, client, playlist_item_id,
       position_ticks, paused, play_method, started_at, updated_at
FROM jellyfin_playback_sessions WHERE play_session_id = ?`, playSessionID).
		Scan(&session.PlaySessionID, &session.UserID, &session.ItemID, &session.DeviceID,
			&session.Client, &session.PlaylistItemID, &session.PositionTicks,
			&session.Paused, &session.PlayMethod, &session.StartedAt, &session.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("find playback session: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM jellyfin_playback_sessions WHERE play_session_id = ?`,
		playSessionID); err != nil {
		return fmt.Errorf("stop playback session: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO jellyfin_playback_events(
  event_id, user_id, item_id, play_session_id, playlist_item_id, kind, position_ticks, at
) VALUES(?,?,?,?,?,'stop',?,?)`,
		playSessionID+":stop", session.UserID, session.ItemID, playSessionID,
		session.PlaylistItemID, max(0, positionTicks), now); err != nil {
		return fmt.Errorf("record playback stop: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO jellyfin_user_data(
  user_id, item_id, playback_position_ticks, play_count, played, is_favorite,
  last_played_date, updated_at
) VALUES(?,?,?,0,0,0,'',?)
ON CONFLICT(user_id, item_id) DO UPDATE SET
  playback_position_ticks=excluded.playback_position_ticks,
  updated_at=excluded.updated_at`,
		session.UserID, session.ItemID, max(0, positionTicks), now); err != nil {
		return fmt.Errorf("save stopped position: %w", err)
	}
	return tx.Commit()
}

// PingSession refreshes an active session, returning ErrNotFound when it expired.
func (s *Store) PingSession(ctx context.Context, playSessionID string) error {
	result, err := s.db.ExecContext(ctx, `
UPDATE jellyfin_playback_sessions SET updated_at=? WHERE play_session_id=?`,
		time.Now().Unix(), playSessionID)
	if err != nil {
		return fmt.Errorf("ping playback session: %w", err)
	}
	if count, _ := result.RowsAffected(); count == 0 {
		return ErrNotFound
	}
	return nil
}

// Sessions returns active sessions, optionally filtered by device and user.
func (s *Store) Sessions(ctx context.Context, deviceID, userID string) ([]Session, error) {
	query := `SELECT play_session_id, user_id, item_id, device_id, client, playlist_item_id,
	                 position_ticks, paused, play_method, started_at, updated_at
	          FROM jellyfin_playback_sessions WHERE 1=1`
	var args []any
	if deviceID != "" {
		query += " AND device_id = ?"
		args = append(args, deviceID)
	}
	if userID != "" {
		query += " AND user_id = ?"
		args = append(args, userID)
	}
	query += " ORDER BY updated_at DESC, play_session_id"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list playback sessions: %w", err)
	}
	defer rows.Close()
	var sessions []Session
	for rows.Next() {
		var session Session
		var paused int
		if err := rows.Scan(&session.PlaySessionID, &session.UserID, &session.ItemID,
			&session.DeviceID, &session.Client, &session.PlaylistItemID,
			&session.PositionTicks, &paused, &session.PlayMethod,
			&session.StartedAt, &session.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan playback session: %w", err)
		}
		session.Paused = paused != 0
		sessions = append(sessions, session)
	}
	return sessions, rows.Err()
}

// Session returns one active session.
func (s *Store) Session(ctx context.Context, playSessionID string) (Session, error) {
	var session Session
	var paused int
	err := s.db.QueryRowContext(ctx, `
SELECT play_session_id, user_id, item_id, device_id, client, playlist_item_id,
       position_ticks, paused, play_method, started_at, updated_at
FROM jellyfin_playback_sessions WHERE play_session_id = ?`, playSessionID).
		Scan(&session.PlaySessionID, &session.UserID, &session.ItemID, &session.DeviceID,
			&session.Client, &session.PlaylistItemID, &session.PositionTicks,
			&paused, &session.PlayMethod, &session.StartedAt, &session.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, ErrNotFound
	}
	if err != nil {
		return Session{}, fmt.Errorf("read playback session: %w", err)
	}
	session.Paused = paused != 0
	return session, nil
}

// Stats returns persisted behavior counters.
func (s *Store) Stats(ctx context.Context) (Stats, error) {
	var stats Stats
	queries := []struct {
		query string
		dest  *int
	}{
		{`SELECT COUNT(*) FROM vfast_users WHERE disabled = 0`, &stats.Users},
		{`SELECT COUNT(*) FROM jellyfin_user_data WHERE is_favorite = 1`, &stats.Favorites},
		{`SELECT COUNT(*) FROM jellyfin_user_data WHERE played = 1`, &stats.Played},
		{`SELECT COUNT(*) FROM jellyfin_user_data WHERE playback_position_ticks > 0`, &stats.Resume},
		{`SELECT COALESCE(SUM(play_count), 0) FROM jellyfin_user_data`, &stats.PlayCount},
		{`SELECT COUNT(*) FROM jellyfin_playback_sessions`, &stats.Active},
		{`SELECT COUNT(*) FROM jellyfin_playback_events`, &stats.PlayEvents},
	}
	for _, item := range queries {
		if err := s.db.QueryRowContext(ctx, item.query).Scan(item.dest); err != nil {
			return Stats{}, fmt.Errorf("read user statistics: %w", err)
		}
	}
	return stats, nil
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func randomHex(size int) (string, error) {
	buf := make([]byte, size)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate random token: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

func hashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// PublicLibraryID derives a stable 32-hex Jellyfin library identifier.
func PublicLibraryID(id string) string {
	sum := sha1.Sum([]byte("vfast:library:" + id))
	return hex.EncodeToString(sum[:])[:32]
}

// PublicStudioID derives a stable 32-hex studio identifier from its normalized name.
func PublicStudioID(name string) string {
	sum := sha1.Sum([]byte("vfast:studio:" + strings.ToLower(strings.TrimSpace(name))))
	return hex.EncodeToString(sum[:])[:32]
}
