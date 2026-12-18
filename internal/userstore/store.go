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
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"

	"vfast/internal/model"
)

// DefaultUserID is the stable 32-hex identity exposed to Jellyfin clients.
const DefaultUserID = "7f1b6d8d8b8f4a49a6f7666508f0ad14"

// DefaultUserName is the built-in local compatibility account.
const DefaultUserName = "vfast"

const sessionIdleTTL = 10 * time.Minute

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

CREATE TABLE IF NOT EXISTS jellyfin_history_users (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL,
  last_login_date TEXT NOT NULL,
  last_activity_date TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS jellyfin_history_baselines (
  user_id TEXT NOT NULL,
  item_id TEXT NOT NULL,
  snapshot TEXT NOT NULL,
  PRIMARY KEY (user_id, item_id)
);

CREATE TABLE IF NOT EXISTS jellyfin_user_data (
  user_id TEXT NOT NULL,
  item_id TEXT NOT NULL,
  playback_position_ticks INTEGER NOT NULL DEFAULT 0,
  play_count INTEGER NOT NULL DEFAULT 0,
  played INTEGER NOT NULL DEFAULT 0,
  is_favorite INTEGER NOT NULL DEFAULT 0,
  last_played_date TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL,
  rating_half_steps INTEGER CHECK (rating_half_steps BETWEEN 2 AND 10),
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

CREATE TABLE IF NOT EXISTS playback_watch_samples (
  play_session_id TEXT PRIMARY KEY REFERENCES jellyfin_playback_sessions(play_session_id) ON DELETE CASCADE,
  observed_at_ms INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS playback_watch_intervals (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  user_id TEXT NOT NULL,
  item_id TEXT NOT NULL,
  play_session_id TEXT NOT NULL DEFAULT '',
  started_at_ms INTEGER NOT NULL,
  ended_at_ms INTEGER NOT NULL,
  start_position_ticks INTEGER NOT NULL DEFAULT 0,
  end_position_ticks INTEGER NOT NULL DEFAULT 0,
  watched_milliseconds INTEGER NOT NULL,
  client TEXT NOT NULL DEFAULT '',
  device_id TEXT NOT NULL DEFAULT '',
  play_method TEXT NOT NULL DEFAULT '',
  source TEXT NOT NULL DEFAULT 'report'
);
CREATE INDEX IF NOT EXISTS idx_playback_watch_intervals_item
  ON playback_watch_intervals(item_id, watched_milliseconds DESC);
CREATE INDEX IF NOT EXISTS idx_playback_watch_intervals_user
  ON playback_watch_intervals(user_id, watched_milliseconds DESC);
CREATE INDEX IF NOT EXISTS idx_playback_watch_intervals_session
  ON playback_watch_intervals(play_session_id);
CREATE INDEX IF NOT EXISTS idx_playback_watch_intervals_started
  ON playback_watch_intervals(started_at_ms DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_playback_watch_intervals_user_started
  ON playback_watch_intervals(user_id, started_at_ms DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_playback_watch_intervals_user_item_started
  ON playback_watch_intervals(user_id, item_id, started_at_ms DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_playback_watch_intervals_user_item_ms
  ON playback_watch_intervals(user_id, item_id, watched_milliseconds);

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
CREATE INDEX IF NOT EXISTS idx_jellyfin_events_user_at
  ON jellyfin_playback_events(user_id, at DESC, event_id);

CREATE TABLE IF NOT EXISTS jellyfin_recommendation_attributions (
  event_id TEXT PRIMARY KEY REFERENCES jellyfin_playback_events(event_id) ON DELETE CASCADE,
  recommendation_id TEXT NOT NULL,
  source_item_id TEXT NOT NULL DEFAULT '',
  rank INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_jellyfin_recommendation_attributions_recommendation
  ON jellyfin_recommendation_attributions(recommendation_id);

CREATE TABLE IF NOT EXISTS recommendation_impressions (
  source_item_id TEXT NOT NULL,
  item_id TEXT NOT NULL,
  count INTEGER NOT NULL DEFAULT 0,
  last_at INTEGER NOT NULL,
  PRIMARY KEY(source_item_id, item_id)
);

CREATE TABLE IF NOT EXISTS recommendation_feedback (
  item_id TEXT PRIMARY KEY,
  impressions INTEGER NOT NULL,
  clicks INTEGER NOT NULL,
  score REAL NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS recommendation_seed_stats (
  source_item_id TEXT PRIMARY KEY,
  impressions INTEGER NOT NULL,
  clicks INTEGER NOT NULL,
  ctr REAL NOT NULL,
  updated_at INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS recommendation_daily_cache (
  user_id TEXT NOT NULL,
  day TEXT NOT NULL,
  scope TEXT NOT NULL,
  payload TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  PRIMARY KEY(user_id, day, scope)
);
CREATE INDEX IF NOT EXISTS idx_recommendation_daily_cache_day
  ON recommendation_daily_cache(day);

CREATE TABLE IF NOT EXISTS recommendation_dislikes (
  id TEXT PRIMARY KEY,
  user_id TEXT NOT NULL,
  target_type TEXT NOT NULL,
  target_key TEXT NOT NULL,
  target_label TEXT NOT NULL DEFAULT '',
  action TEXT NOT NULL DEFAULT 'hide',
  weight REAL NOT NULL DEFAULT 0.35,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL,
  UNIQUE(user_id, target_type, target_key)
);
CREATE INDEX IF NOT EXISTS idx_recommendation_dislikes_user
  ON recommendation_dislikes(user_id, updated_at DESC, id);

CREATE TABLE IF NOT EXISTS admin_task_runs (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  task TEXT NOT NULL,
  trigger TEXT NOT NULL,
  status TEXT NOT NULL,
  started_at INTEGER NOT NULL,
  finished_at INTEGER NOT NULL DEFAULT 0,
  message TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_admin_task_runs_task
  ON admin_task_runs(task, started_at DESC);

CREATE TABLE IF NOT EXISTS smart_playlists (
  id TEXT PRIMARY KEY,
  user_id TEXT NOT NULL,
  name TEXT NOT NULL,
  library_id TEXT NOT NULL DEFAULT '',
  rules_json TEXT NOT NULL,
  created_at INTEGER NOT NULL,
  updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_smart_playlists_user
  ON smart_playlists(user_id, updated_at DESC, id);
`

// User is a compatibility account.
type User struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Disabled    bool   `json:"disabled"`
	CreatedAt   int64  `json:"created_at"`
	UpdatedAt   int64  `json:"updated_at"`
	HasPassword bool   `json:"-"`
}

// Session is an active playback session.
type Session struct {
	PlaySessionID  string                `json:"play_session_id"`
	UserID         string                `json:"user_id"`
	ItemID         string                `json:"item_id"`
	DeviceID       string                `json:"device_id"`
	Client         string                `json:"client"`
	PlaylistItemID string                `json:"playlist_item_id"`
	PositionTicks  int64                 `json:"position_ticks"`
	Paused         bool                  `json:"paused"`
	PlayMethod     string                `json:"play_method"`
	StartedAt      int64                 `json:"started_at"`
	UpdatedAt      int64                 `json:"updated_at"`
	Recommendation *model.Recommendation `json:"recommendation,omitempty"`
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

// TaskRun is one recorded execution of a scheduled administrator task.
type TaskRun struct {
	ID         int64  `json:"id"`
	Task       string `json:"task"`
	Trigger    string `json:"trigger"`
	Status     string `json:"status"`
	StartedAt  int64  `json:"started_at"`
	FinishedAt int64  `json:"finished_at,omitempty"`
	Message    string `json:"message,omitempty"`
}

// UserDataPatch contains only fields the caller explicitly wants to change.
// Nil pointers preserve the existing value.
type UserDataPatch struct {
	PlaybackPositionTicks *int64
	Played                *bool
	IsFavorite            *bool
	PlayCount             *int
	LastPlayedDate        *string
	RatingSet             bool
	Rating                *float64
}

const (
	writeCacheSize  = -16384
	readCacheSize   = -8192
	maxReadConnsCap = 8
)

var (
	writePragmas = fmt.Sprintf("_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=cache_size(%d)&_pragma=temp_store(MEMORY)&_pragma=synchronous(NORMAL)", writeCacheSize)
	readPragmas  = fmt.Sprintf("_pragma=busy_timeout(5000)&_pragma=query_only(1)&_pragma=foreign_keys(1)&_pragma=cache_size(%d)&_pragma=temp_store(MEMORY)", readCacheSize)
)

// Store is a users.db handle dedicated to compatibility data.
type Store struct {
	db          *sql.DB
	readDB      *sql.DB
	writeMu     sync.Mutex
	eventSeq    atomic.Uint64
	playbackNow func() time.Time
}

// Open opens or creates users.db.
func Open(path string) (*Store, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, fmt.Errorf("create users dir: %w", err)
	}
	dsn := fmt.Sprintf("file:%s?%s", path, writePragmas)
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
	store := &Store{db: db, readDB: db, playbackNow: time.Now}
	trimmed := strings.TrimSpace(path)
	if trimmed == ":memory:" || strings.HasPrefix(trimmed, "file::memory:") || strings.Contains(trimmed, "mode=memory") {
		return store, nil
	}
	readConns := min(maxReadConnsCap, max(2, runtime.NumCPU()))
	readDB, err := sql.Open("sqlite", fmt.Sprintf("file:%s?mode=ro&%s", path, readPragmas))
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("open users read pool: %w", err)
	}
	readDB.SetMaxOpenConns(readConns)
	readDB.SetMaxIdleConns(readConns)
	if err := readDB.Ping(); err != nil {
		readDB.Close()
		db.Close()
		return nil, fmt.Errorf("ping users read pool: %w", err)
	}
	store.readDB = readDB
	return store, nil
}

func (s *Store) reader() *sql.DB {
	if s.readDB != nil {
		return s.readDB
	}
	return s.db
}

// Close closes the database.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	var readErr error
	if s.readDB != nil && s.readDB != s.db {
		readErr = s.readDB.Close()
	}
	return errors.Join(readErr, s.db.Close())
}

// Migrate creates the compatibility tables and the default account.
func (s *Store) Migrate(ctx context.Context) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if _, err := s.db.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("migrate user store: %w", err)
	}
	if err := ensureUserDataRatingColumn(ctx, s.db); err != nil {
		return err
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

func ensureUserDataRatingColumn(ctx context.Context, db *sql.DB) error {
	rows, err := db.QueryContext(ctx, `PRAGMA table_info(jellyfin_user_data)`)
	if err != nil {
		return fmt.Errorf("inspect user data schema: %w", err)
	}
	found := false
	for rows.Next() {
		var cid, notNull, primaryKey int
		var name, columnType string
		var defaultValue sql.NullString
		if err := rows.Scan(&cid, &name, &columnType, &notNull, &defaultValue, &primaryKey); err != nil {
			rows.Close()
			return fmt.Errorf("scan user data schema: %w", err)
		}
		if name == "rating_half_steps" {
			found = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("read user data schema: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close user data schema: %w", err)
	}
	if found {
		return nil
	}
	if _, err := db.ExecContext(ctx, `
ALTER TABLE jellyfin_user_data
ADD COLUMN rating_half_steps INTEGER CHECK (rating_half_steps BETWEEN 2 AND 10)`); err != nil {
		return fmt.Errorf("add user data rating column: %w", err)
	}
	return nil
}

// Users returns enabled compatibility users in stable order.
func (s *Store) Users(ctx context.Context) ([]User, error) {
	rows, err := s.reader().QueryContext(ctx, `
SELECT id, name, disabled, created_at, updated_at, password <> ''
FROM vfast_users WHERE disabled = 0 ORDER BY name, id`)
	if err != nil {
		return nil, fmt.Errorf("list users: %w", err)
	}
	defer rows.Close()
	var users []User
	for rows.Next() {
		var user User
		if err := rows.Scan(&user.ID, &user.Name, &user.Disabled, &user.CreatedAt, &user.UpdatedAt, &user.HasPassword); err != nil {
			return nil, fmt.Errorf("scan user: %w", err)
		}
		users = append(users, user)
	}
	return users, rows.Err()
}

// User returns one enabled user.
func (s *Store) User(ctx context.Context, id string) (User, error) {
	var user User
	err := s.reader().QueryRowContext(ctx, `
SELECT id, name, disabled, created_at, updated_at, password <> ''
FROM vfast_users WHERE id = ? AND disabled = 0`, id).
		Scan(&user.ID, &user.Name, &user.Disabled, &user.CreatedAt, &user.UpdatedAt, &user.HasPassword)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("find user: %w", err)
	}
	return user, nil
}

// Authenticate verifies the password of an enabled local account.
func (s *Store) Authenticate(ctx context.Context, name, password string) (User, error) {
	name = strings.TrimSpace(name)
	var user User
	var storedPassword string
	err := s.db.QueryRowContext(ctx, `
SELECT id, name, password, disabled, created_at, updated_at
FROM vfast_users WHERE name = ? COLLATE NOCASE ORDER BY name = ? DESC, id`, name, name).
		Scan(&user.ID, &user.Name, &storedPassword, &user.Disabled, &user.CreatedAt, &user.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	if err != nil {
		return User{}, fmt.Errorf("authenticate user: %w", err)
	}
	if user.Disabled || (storedPassword == "" && user.ID != DefaultUserID) || !localPasswordMatches(storedPassword, password) {
		return User{}, ErrNotFound
	}
	user.HasPassword = storedPassword != ""
	return user, nil
}

// IssueToken creates a user access token and stores only its SHA-256 hash.
func (s *Store) IssueToken(ctx context.Context, userID string) (string, error) {
	token, err := randomHex(32)
	if err != nil {
		return "", err
	}
	result, err := s.db.ExecContext(ctx, `
INSERT INTO vfast_user_tokens(token_hash, user_id, created_at)
SELECT ?, id, ? FROM vfast_users WHERE id = ? AND disabled = 0`,
		hashToken(token), time.Now().Unix(), userID)
	if err != nil {
		return "", fmt.Errorf("issue user token: %w", err)
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return "", errors.Join(ErrNotFound, err)
	}
	return token, nil
}

// ValidateToken returns the user associated with a user access token.
func (s *Store) ValidateToken(ctx context.Context, token string) (User, error) {
	if strings.TrimSpace(token) == "" {
		return User{}, ErrNotFound
	}
	var userID string
	err := s.reader().QueryRowContext(ctx, `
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
	return readUserData(ctx, s.reader(), userID, itemID)
}

func readUserData(ctx context.Context, db interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, userID, itemID string) (model.UserData, error) {
	value := model.UserData{UserID: userID, ItemID: itemID}
	var played, favorite int
	var rating sql.NullInt64
	err := db.QueryRowContext(ctx, `
SELECT playback_position_ticks, play_count, played, is_favorite, last_played_date, updated_at,
       COALESCE((SELECT SUM(watched_milliseconds) FROM playback_watch_intervals
                 WHERE user_id = jellyfin_user_data.user_id AND item_id = jellyfin_user_data.item_id), 0),
       rating_half_steps
FROM jellyfin_user_data
WHERE user_id = ? AND item_id = ?`, userID, itemID).
		Scan(&value.PlaybackPositionTicks, &value.PlayCount, &played, &favorite,
			&value.LastPlayedDate, &value.UpdatedAt, &value.WatchedMilliseconds, &rating)
	if errors.Is(err, sql.ErrNoRows) {
		return value, nil
	}
	if err != nil {
		return model.UserData{}, fmt.Errorf("read user data: %w", err)
	}
	value.Played = played != 0
	value.IsFavorite = favorite != 0
	value.Rating = ratingFromHalfSteps(rating)
	return value, nil
}

// AllUserData returns every row for a user keyed by item ID.
func (s *Store) AllUserData(ctx context.Context, userID string) (map[string]model.UserData, error) {
	rows, err := s.reader().QueryContext(ctx, `
SELECT item_id, playback_position_ticks, play_count, played, is_favorite,
       last_played_date, updated_at,
       COALESCE((SELECT SUM(watched_milliseconds) FROM playback_watch_intervals
                 WHERE user_id = jellyfin_user_data.user_id AND item_id = jellyfin_user_data.item_id), 0),
       rating_half_steps
FROM jellyfin_user_data
WHERE user_id = ?`, userID)
	if err != nil {
		return nil, fmt.Errorf("list user data: %w", err)
	}
	defer rows.Close()
	result := make(map[string]model.UserData)
	for rows.Next() {
		var value model.UserData
		var played, favorite int
		var rating sql.NullInt64
		value.UserID = userID
		if err := rows.Scan(&value.ItemID, &value.PlaybackPositionTicks, &value.PlayCount,
			&played, &favorite, &value.LastPlayedDate, &value.UpdatedAt, &value.WatchedMilliseconds,
			&rating); err != nil {
			return nil, fmt.Errorf("scan user data: %w", err)
		}
		value.Played = played != 0
		value.IsFavorite = favorite != 0
		value.Rating = ratingFromHalfSteps(rating)
		result[value.ItemID] = value
	}
	return result, rows.Err()
}

func (s *Store) UserFlags(ctx context.Context, userID string) (map[string]model.UserData, error) {
	rows, err := s.reader().QueryContext(ctx, `
SELECT item_id, played, is_favorite, last_played_date
FROM jellyfin_user_data
WHERE user_id = ? AND (played != 0 OR is_favorite != 0 OR last_played_date != '')`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	flags := make(map[string]model.UserData)
	for rows.Next() {
		var value model.UserData
		if err := rows.Scan(&value.ItemID, &value.Played, &value.IsFavorite, &value.LastPlayedDate); err != nil {
			return nil, err
		}
		flags[value.ItemID] = value
	}
	return flags, rows.Err()
}

// userDataQueryChunk 限制单条 IN 查询的条目数，避免触及 SQLite 参数上限。
const userDataQueryChunk = 400

// UserDataByItemIDs 只读取指定条目在某个用户下的用户数据，避免整表加载。
//
// 条目按固定大小分块查询后合并；重复 ID 会被忽略，不存在的条目不会出现在结果中。
// 即使 itemIDs 为空也会执行一次轻量查询，保持存储不可用时返回错误的既有语义。
func (s *Store) UserDataByItemIDs(ctx context.Context, userID string, itemIDs []string) (map[string]model.UserData, error) {
	unique := make([]string, 0, len(itemIDs))
	seen := make(map[string]struct{}, len(itemIDs))
	for _, itemID := range itemIDs {
		if itemID == "" {
			continue
		}
		if _, ok := seen[itemID]; ok {
			continue
		}
		seen[itemID] = struct{}{}
		unique = append(unique, itemID)
	}
	if len(unique) == 0 {
		var empty int
		if err := s.reader().QueryRowContext(ctx,
			`SELECT COUNT(*) FROM jellyfin_user_data WHERE user_id = ? AND 0`, userID).Scan(&empty); err != nil {
			return nil, fmt.Errorf("list user data by ids: %w", err)
		}
		return map[string]model.UserData{}, nil
	}

	result := make(map[string]model.UserData, len(unique))
	for start := 0; start < len(unique); start += userDataQueryChunk {
		end := min(start+userDataQueryChunk, len(unique))
		chunk := unique[start:end]
		placeholders := strings.Repeat("?,", len(chunk))
		placeholders = placeholders[:len(placeholders)-1]
		args := make([]any, 0, len(chunk)+1)
		args = append(args, userID)
		for _, itemID := range chunk {
			args = append(args, itemID)
		}
		rows, err := s.reader().QueryContext(ctx, `
SELECT item_id, playback_position_ticks, play_count, played, is_favorite,
       last_played_date, updated_at,
       COALESCE((SELECT SUM(watched_milliseconds) FROM playback_watch_intervals
                 WHERE user_id = jellyfin_user_data.user_id AND item_id = jellyfin_user_data.item_id), 0),
       rating_half_steps
FROM jellyfin_user_data
WHERE user_id = ? AND item_id IN (`+placeholders+`)`, args...)
		if err != nil {
			return nil, fmt.Errorf("list user data by ids: %w", err)
		}
		for rows.Next() {
			var value model.UserData
			var played, favorite int
			var rating sql.NullInt64
			value.UserID = userID
			if err := rows.Scan(&value.ItemID, &value.PlaybackPositionTicks, &value.PlayCount,
				&played, &favorite, &value.LastPlayedDate, &value.UpdatedAt, &value.WatchedMilliseconds,
				&rating); err != nil {
				rows.Close()
				return nil, fmt.Errorf("scan user data by ids: %w", err)
			}
			value.Played = played != 0
			value.IsFavorite = favorite != 0
			value.Rating = ratingFromHalfSteps(rating)
			result[value.ItemID] = value
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, fmt.Errorf("scan user data by ids: %w", err)
		}
	}
	return result, nil
}

// PutUserData writes a complete user-data row.
func (s *Store) PutUserData(ctx context.Context, value model.UserData) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	return putUserData(ctx, s.db, value)
}

func putUserData(ctx context.Context, db interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}, value model.UserData) error {
	if value.UserID == "" || value.ItemID == "" {
		return errors.New("user id and item id are required")
	}
	if value.UpdatedAt == 0 {
		value.UpdatedAt = time.Now().Unix()
	}
	rating, err := ratingHalfSteps(value.Rating)
	if err != nil {
		return err
	}
	_, err = db.ExecContext(ctx, `
INSERT INTO jellyfin_user_data(
  user_id, item_id, playback_position_ticks, play_count, played, is_favorite,
  last_played_date, updated_at, rating_half_steps
) VALUES(?,?,?,?,?,?,?,?,?)
ON CONFLICT(user_id, item_id) DO UPDATE SET
  playback_position_ticks = excluded.playback_position_ticks,
  play_count = excluded.play_count,
  played = excluded.played,
  is_favorite = excluded.is_favorite,
  last_played_date = excluded.last_played_date,
  updated_at = excluded.updated_at,
  rating_half_steps = excluded.rating_half_steps`,
		value.UserID, value.ItemID, value.PlaybackPositionTicks, value.PlayCount,
		boolInt(value.Played), boolInt(value.IsFavorite), value.LastPlayedDate, value.UpdatedAt, rating)
	if err != nil {
		return fmt.Errorf("write user data: %w", err)
	}
	return nil
}

// SetFavorite updates only the favorite flag.
func (s *Store) SetFavorite(ctx context.Context, userID, itemID string, favorite bool) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	value, err := s.UserData(ctx, userID, itemID)
	if err != nil {
		return err
	}
	value.IsFavorite = favorite
	return putUserData(ctx, s.db, value)
}

// PutUserDataPatch applies fields present in a playback report without erasing
// fields the client intentionally omitted.
func (s *Store) PutUserDataPatch(ctx context.Context, userID, itemID string, patch model.UserData,
	hasPosition, hasPlayed, hasFavorite, hasPlayCount bool) (model.UserData, error) {
	changes := UserDataPatch{}
	if hasPosition {
		changes.PlaybackPositionTicks = &patch.PlaybackPositionTicks
	}
	if hasPlayed {
		changes.Played = &patch.Played
	}
	if hasFavorite {
		changes.IsFavorite = &patch.IsFavorite
	}
	if hasPlayCount {
		changes.PlayCount = &patch.PlayCount
	}
	if patch.LastPlayedDate != "" {
		changes.LastPlayedDate = &patch.LastPlayedDate
	}
	return s.ApplyUserDataPatch(ctx, userID, itemID, changes)
}

// ApplyUserDataPatch updates only the requested fields and returns the stored row.
// A zero playback position is valid and clears resume state.
func (s *Store) ApplyUserDataPatch(ctx context.Context, userID, itemID string, changes UserDataPatch) (model.UserData, error) {
	if userID == "" || itemID == "" {
		return model.UserData{}, errors.New("user id and item id are required")
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return model.UserData{}, fmt.Errorf("begin user data patch: %w", err)
	}
	defer tx.Rollback()
	value, err := readUserData(ctx, tx, userID, itemID)
	if err != nil {
		return model.UserData{}, err
	}
	if changes.PlaybackPositionTicks != nil {
		value.PlaybackPositionTicks = max(0, *changes.PlaybackPositionTicks)
	}
	if changes.Played != nil {
		value.Played = *changes.Played
		if value.Played {
			value.PlaybackPositionTicks = 0
		}
	}
	if changes.IsFavorite != nil {
		value.IsFavorite = *changes.IsFavorite
	}
	if changes.PlayCount != nil {
		value.PlayCount = max(0, *changes.PlayCount)
	}
	if changes.LastPlayedDate != nil {
		value.LastPlayedDate = strings.TrimSpace(*changes.LastPlayedDate)
	}
	if changes.RatingSet {
		if _, err := ratingHalfSteps(changes.Rating); err != nil {
			return model.UserData{}, err
		}
		value.Rating = cloneRating(changes.Rating)
	}
	value.UpdatedAt = time.Now().Unix()
	if err := putUserData(ctx, tx, value); err != nil {
		return model.UserData{}, err
	}
	if err := tx.Commit(); err != nil {
		return model.UserData{}, fmt.Errorf("commit user data patch: %w", err)
	}
	return value, nil
}

// SetPlayed updates the watched state and clears the resume position.
func (s *Store) SetPlayed(ctx context.Context, userID, itemID string, played bool) (model.UserData, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	value, err := s.UserData(ctx, userID, itemID)
	if err != nil {
		return model.UserData{}, err
	}
	value.Played = played
	value.PlaybackPositionTicks = 0
	if err := putUserData(ctx, s.db, value); err != nil {
		return model.UserData{}, err
	}
	return value, nil
}

// Resume returns items with unfinished playback in most-recent order.
func (s *Store) Resume(ctx context.Context, userID string, limit int) ([]model.UserData, error) {
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	result := make([]model.UserData, 0, limit)
	err := s.VisitResume(ctx, userID, func(value model.UserData) (bool, error) {
		result = append(result, value)
		return len(result) < limit, nil
	})
	return result, err
}

// ResumeAll returns every unfinished item. Callers that need index-aware
// filtering must do so before applying their pagination limit.
func (s *Store) ResumeAll(ctx context.Context, userID string) ([]model.UserData, error) {
	var result []model.UserData
	err := s.VisitResume(ctx, userID, func(value model.UserData) (bool, error) {
		result = append(result, value)
		return true, nil
	})
	return result, err
}

// VisitResume streams unfinished playback records in (updated_at DESC,
// item_id ASC) order. Returning false from visit stops iteration. The
// implementation keyset-paginates so callers that filter against the index do
// not need to load an unbounded result set into memory.
func (s *Store) VisitResume(ctx context.Context, userID string, visit func(model.UserData) (bool, error)) error {
	if visit == nil {
		return errors.New("visit resume callback is nil")
	}
	const batchSize = 256
	baseQuery := `
SELECT item_id, playback_position_ticks, play_count, played, is_favorite,
       last_played_date, updated_at, rating_half_steps
FROM jellyfin_user_data
WHERE user_id = ? AND playback_position_ticks > 0 AND played = 0
`
	var lastUpdated int64
	var lastItemID string
	first := true
	for {
		query := baseQuery
		args := []any{userID}
		if !first {
			query += ` AND (updated_at < ? OR (updated_at = ? AND item_id > ?))`
			args = append(args, lastUpdated, lastUpdated, lastItemID)
		}
		query += ` ORDER BY updated_at DESC, item_id LIMIT ?`
		args = append(args, batchSize)

		rows, err := s.reader().QueryContext(ctx, query, args...)
		if err != nil {
			return fmt.Errorf("list resume: %w", err)
		}
		count := 0
		for rows.Next() {
			value := model.UserData{UserID: userID}
			var played, favorite int
			var rating sql.NullInt64
			if err := rows.Scan(&value.ItemID, &value.PlaybackPositionTicks, &value.PlayCount,
				&played, &favorite, &value.LastPlayedDate, &value.UpdatedAt, &rating); err != nil {
				rows.Close()
				return fmt.Errorf("scan resume: %w", err)
			}
			count++
			value.Played = played != 0
			value.IsFavorite = favorite != 0
			value.Rating = ratingFromHalfSteps(rating)
			lastUpdated, lastItemID = value.UpdatedAt, value.ItemID
			keepGoing, err := visit(value)
			if err != nil {
				rows.Close()
				return err
			}
			if !keepGoing {
				rows.Close()
				return nil
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if count < batchSize {
			return nil
		}
		first = false
	}
}

// StartSession records a playback start, increments PlayCount once per playlist
// item, and upserts the active session.
func (s *Store) StartSession(ctx context.Context, session Session, positionTicks *int64) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	if session.PlaySessionID == "" || session.UserID == "" || session.ItemID == "" {
		return errors.New("play session, user and item are required")
	}
	receivedAt := s.playbackNow()
	now := receivedAt.Unix()
	if positionTicks != nil {
		session.PositionTicks = max(0, *positionTicks)
	}
	if session.StartedAt == 0 {
		session.StartedAt = now
	}
	session.UpdatedAt = now
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin playback start: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `DELETE FROM jellyfin_playback_sessions WHERE updated_at < ?`,
		now-int64(sessionIdleTTL/time.Second)); err != nil {
		return fmt.Errorf("purge stale playback sessions: %w", err)
	}
	result, err := tx.ExecContext(ctx, `
INSERT INTO jellyfin_playback_sessions(
  play_session_id, user_id, item_id, device_id, client, playlist_item_id,
  position_ticks, paused, play_method, started_at, updated_at
) VALUES(?,?,?,?,?,?,?,?,?,?,?)
ON CONFLICT(play_session_id) DO UPDATE SET
  item_id=excluded.item_id, device_id=excluded.device_id,
  client=excluded.client, playlist_item_id=excluded.playlist_item_id,
  position_ticks=excluded.position_ticks, paused=excluded.paused,
  play_method=excluded.play_method, updated_at=excluded.updated_at
WHERE jellyfin_playback_sessions.user_id=excluded.user_id`,
		session.PlaySessionID, session.UserID, session.ItemID, session.DeviceID,
		session.Client, session.PlaylistItemID, max(0, session.PositionTicks),
		boolInt(session.Paused), session.PlayMethod, session.StartedAt, session.UpdatedAt)
	if err != nil {
		return fmt.Errorf("start playback session: %w", err)
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		return errors.Join(ErrNotFound, err)
	}
	if err := saveWatchSample(ctx, tx, session.PlaySessionID, receivedAt, positionTicks != nil); err != nil {
		return err
	}
	eventKey := session.PlaylistItemID
	if eventKey == "" {
		eventKey = session.PlaySessionID
	}
	eventID := session.UserID + ":" + session.ItemID + ":" + eventKey
	result, err = tx.ExecContext(ctx, `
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
		if session.Recommendation != nil {
			if _, err := tx.ExecContext(ctx, `
INSERT INTO jellyfin_recommendation_attributions(
  event_id, recommendation_id, source_item_id, rank
) VALUES(?,?,?,?)`,
				eventID, session.Recommendation.ID, session.Recommendation.SourceItemID,
				session.Recommendation.Rank); err != nil {
				return fmt.Errorf("record recommendation attribution: %w", err)
			}
		}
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
func (s *Store) UpdateSession(ctx context.Context, playSessionID string, progress SessionProgress) error {
	return s.UpdateUserSession(ctx, "", playSessionID, progress)
}

// UpdateUserSession optionally restricts an update to the supplied account.
func (s *Store) UpdateUserSession(ctx context.Context, userID, playSessionID string, progress SessionProgress) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	receivedAt := s.playbackNow()
	now := receivedAt.Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin playback progress: %w", err)
	}
	defer tx.Rollback()
	previous, observedAt, err := readWatchSample(ctx, tx, playSessionID)
	if err != nil {
		return err
	}
	if userID != "" && userID != previous.UserID {
		return ErrNotFound
	}
	session := previous
	if progress.PositionTicks != nil {
		session.PositionTicks = max(0, *progress.PositionTicks)
	}
	if progress.Paused != nil {
		session.Paused = *progress.Paused
	}
	if progress.PlayMethod != nil {
		session.PlayMethod = *progress.PlayMethod
	}
	if progress.PositionTicks != nil || previous.Paused != session.Paused {
		if err := saveWatchSample(ctx, tx, playSessionID, receivedAt, progress.PositionTicks != nil); err != nil {
			return err
		}
	}
	if err := recordWatchTime(ctx, tx, previous, observedAt, receivedAt, progress.PositionTicks); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `
UPDATE jellyfin_playback_sessions SET
  position_ticks=?, paused=?, play_method=?, updated_at=?
WHERE play_session_id=?`,
		max(0, session.PositionTicks), boolInt(session.Paused), session.PlayMethod,
		now, session.PlaySessionID)
	if err != nil {
		return fmt.Errorf("update playback session: %w", err)
	}
	progressID := fmt.Sprintf("%s:progress:%d:%d", session.PlaySessionID, time.Now().UnixNano(), s.eventSeq.Add(1))
	if _, err := tx.ExecContext(ctx, `
INSERT INTO jellyfin_playback_events(
  event_id, user_id, item_id, play_session_id, playlist_item_id, kind, position_ticks, at
) VALUES(?,?,?,?,?,'progress',?,?)`,
		progressID, session.UserID, session.ItemID,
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
func (s *Store) StopSession(ctx context.Context, playSessionID string, positionTicks *int64) error {
	return s.StopUserSession(ctx, "", playSessionID, positionTicks)
}

// StopUserSession stops playback only if an existing session belongs to the supplied account.
func (s *Store) StopUserSession(ctx context.Context, userID, playSessionID string, positionTicks *int64) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	receivedAt := s.playbackNow()
	now := receivedAt.Unix()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin playback stop: %w", err)
	}
	defer tx.Rollback()
	session, observedAt, err := readWatchSample(ctx, tx, playSessionID)
	if errors.Is(err, ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if userID != "" && userID != session.UserID {
		return ErrNotFound
	}
	if err := recordWatchTime(ctx, tx, session, observedAt, receivedAt, positionTicks); err != nil {
		return err
	}
	position := session.PositionTicks
	if positionTicks != nil {
		position = max(0, *positionTicks)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM jellyfin_playback_sessions WHERE play_session_id = ?`,
		playSessionID); err != nil {
		return fmt.Errorf("stop playback session: %w", err)
	}
	stopID := fmt.Sprintf("%s:stop:%d:%d", playSessionID, time.Now().UnixNano(), s.eventSeq.Add(1))
	if _, err := tx.ExecContext(ctx, `
INSERT INTO jellyfin_playback_events(
  event_id, user_id, item_id, play_session_id, playlist_item_id, kind, position_ticks, at
) VALUES(?,?,?,?,?,'stop',?,?)`,
		stopID, session.UserID, session.ItemID, playSessionID,
		session.PlaylistItemID, position, now); err != nil {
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
		session.UserID, session.ItemID, position, now); err != nil {
		return fmt.Errorf("save stopped position: %w", err)
	}
	return tx.Commit()
}

// PingSession refreshes an active session, returning ErrNotFound when it expired.
func (s *Store) PingSession(ctx context.Context, playSessionID string) error {
	return s.PingUserSession(ctx, "", playSessionID)
}

// PingUserSession optionally restricts a heartbeat to the supplied account.
func (s *Store) PingUserSession(ctx context.Context, userID, playSessionID string) error {
	result, err := s.db.ExecContext(ctx, `
UPDATE jellyfin_playback_sessions SET updated_at=? WHERE play_session_id=? AND (?='' OR user_id=?)`,
		time.Now().Unix(), playSessionID, userID, userID)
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
	cutoff := s.playbackNow().Add(-sessionIdleTTL).Unix()
	query := `SELECT play_session_id, user_id, item_id, device_id, client, playlist_item_id,
	                 position_ticks, paused, play_method, started_at, updated_at
	          FROM jellyfin_playback_sessions WHERE updated_at >= ?`
	args := []any{cutoff}
	if deviceID != "" {
		query += " AND device_id = ?"
		args = append(args, deviceID)
	}
	if userID != "" {
		query += " AND user_id = ?"
		args = append(args, userID)
	}
	query += " ORDER BY updated_at DESC, play_session_id"
	rows, err := s.reader().QueryContext(ctx, query, args...)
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

// RecommendationAttribution 是一条推荐播放归因记录。
type RecommendationAttribution struct {
	RecommendationID string `json:"recommendation_id"`
	SourceItemID     string `json:"source_item_id"`
	ItemID           string `json:"item_id"`
	Rank             int    `json:"rank"`
	PlaySessionID    string `json:"play_session_id"`
	At               int64  `json:"at"`
}

// RecommendationAttributionWithUserData 是包含目标条目观看数据与个人评分的推荐归因。
type RecommendationAttributionWithUserData struct {
	RecommendationAttribution
	UserData model.UserData `json:"user_data"`
}

// RecommendationAttributions 返回某用户最近的推荐播放归因，按时间倒序。
func (s *Store) RecommendationAttributions(ctx context.Context, userID string, limit int) ([]RecommendationAttribution, error) {
	if userID == "" {
		userID = DefaultUserID
	}
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := s.reader().QueryContext(ctx, `
SELECT a.recommendation_id, a.source_item_id, e.item_id, a.rank, e.play_session_id, e.at
FROM jellyfin_recommendation_attributions a
JOIN jellyfin_playback_events e ON e.event_id = a.event_id
WHERE e.user_id = ?
ORDER BY e.at DESC, e.event_id
LIMIT ?`, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("list recommendation attributions: %w", err)
	}
	defer rows.Close()
	var result []RecommendationAttribution
	for rows.Next() {
		var value RecommendationAttribution
		if err := rows.Scan(&value.RecommendationID, &value.SourceItemID, &value.ItemID,
			&value.Rank, &value.PlaySessionID, &value.At); err != nil {
			return nil, fmt.Errorf("scan recommendation attribution: %w", err)
		}
		result = append(result, value)
	}
	return result, rows.Err()
}

// RecommendationAttributionsWithUserData 用单条 SQL 联查推荐归因、用户数据与观看时长，消除 1+N 查询。
func (s *Store) RecommendationAttributionsWithUserData(ctx context.Context, userID string, limit int) ([]RecommendationAttributionWithUserData, error) {
	if userID == "" {
		userID = DefaultUserID
	}
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	rows, err := s.reader().QueryContext(ctx, `
SELECT a.recommendation_id, a.source_item_id, e.item_id, a.rank, e.play_session_id, e.at,
       COALESCE(ud.playback_position_ticks, 0), COALESCE(ud.play_count, 0),
       COALESCE(ud.played, 0), COALESCE(ud.is_favorite, 0),
       COALESCE(ud.last_played_date, ''), COALESCE(ud.updated_at, 0),
       COALESCE((SELECT SUM(watched_milliseconds) FROM playback_watch_intervals
                 WHERE user_id = e.user_id AND item_id = e.item_id), 0),
       ud.rating_half_steps
FROM jellyfin_recommendation_attributions a
JOIN jellyfin_playback_events e ON e.event_id = a.event_id
LEFT JOIN jellyfin_user_data ud ON ud.user_id = e.user_id AND ud.item_id = e.item_id
WHERE e.user_id = ?
ORDER BY e.at DESC, e.event_id
LIMIT ?`, userID, limit)
	if err != nil {
		return nil, fmt.Errorf("list recommendation attributions with user data: %w", err)
	}
	defer rows.Close()
	var result []RecommendationAttributionWithUserData
	for rows.Next() {
		var value RecommendationAttributionWithUserData
		var played, favorite int
		var rating sql.NullInt64
		if err := rows.Scan(
			&value.RecommendationID, &value.SourceItemID, &value.ItemID,
			&value.Rank, &value.PlaySessionID, &value.At,
			&value.UserData.PlaybackPositionTicks, &value.UserData.PlayCount,
			&played, &favorite, &value.UserData.LastPlayedDate, &value.UserData.UpdatedAt,
			&value.UserData.WatchedMilliseconds, &rating,
		); err != nil {
			return nil, fmt.Errorf("scan recommendation attribution: %w", err)
		}
		value.UserData.UserID = userID
		value.UserData.ItemID = value.ItemID
		value.UserData.Played = played != 0
		value.UserData.IsFavorite = favorite != 0
		value.UserData.Rating = ratingFromHalfSteps(rating)
		result = append(result, value)
	}
	return result, rows.Err()
}

// Session returns one active session.
func (s *Store) Session(ctx context.Context, playSessionID string) (Session, error) {
	var session Session
	var paused int
	err := s.reader().QueryRowContext(ctx, `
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
	cutoff := s.playbackNow().Add(-sessionIdleTTL).Unix()
	queries := []struct {
		query string
		dest  *int
		args  []any
	}{
		{query: `SELECT (SELECT COUNT(*) FROM vfast_users WHERE disabled = 0) +
		         (SELECT COUNT(*) FROM jellyfin_history_users)`, dest: &stats.Users},
		{query: `SELECT COUNT(*) FROM jellyfin_user_data WHERE is_favorite = 1`, dest: &stats.Favorites},
		{query: `SELECT COUNT(*) FROM jellyfin_user_data WHERE played = 1`, dest: &stats.Played},
		{query: `SELECT COUNT(*) FROM jellyfin_user_data WHERE playback_position_ticks > 0`, dest: &stats.Resume},
		{query: `SELECT COALESCE(SUM(play_count), 0) FROM jellyfin_user_data`, dest: &stats.PlayCount},
		{query: `SELECT COUNT(*) FROM jellyfin_playback_sessions WHERE updated_at >= ?`, dest: &stats.Active, args: []any{cutoff}},
		{query: `SELECT COUNT(*) FROM jellyfin_playback_events`, dest: &stats.PlayEvents},
	}
	for _, item := range queries {
		if err := s.reader().QueryRowContext(ctx, item.query, item.args...).Scan(item.dest); err != nil {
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

func ratingHalfSteps(rating *float64) (sql.NullInt64, error) {
	if rating == nil {
		return sql.NullInt64{}, nil
	}
	value := *rating
	scaled := value * 2
	if math.IsNaN(value) || math.IsInf(value, 0) || value < 1 || value > 5 ||
		math.Abs(scaled-math.Round(scaled)) > 1e-9 {
		return sql.NullInt64{}, errors.New("rating must be between 1 and 5 in half-star increments")
	}
	return sql.NullInt64{Int64: int64(math.Round(scaled)), Valid: true}, nil
}

func ratingFromHalfSteps(rating sql.NullInt64) *float64 {
	if !rating.Valid {
		return nil
	}
	value := float64(rating.Int64) / 2
	return &value
}

func cloneRating(rating *float64) *float64 {
	if rating == nil {
		return nil
	}
	value := *rating
	return &value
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
