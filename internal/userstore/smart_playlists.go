package userstore

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// SmartPlaylistActor 表示智能片单中指定的演员条目。
type SmartPlaylistActor struct {
	ID   string `json:"id"`
	Name string `json:"name,omitempty"`
}

// ActorMeasurementCriteria 表示智能片单或人物搜索中的三围与罩杯条件。
type ActorMeasurementCriteria struct {
	BustMin  *float64 `json:"bust_min,omitempty"`
	BustMax  *float64 `json:"bust_max,omitempty"`
	WaistMin *float64 `json:"waist_min,omitempty"`
	WaistMax *float64 `json:"waist_max,omitempty"`
	HipsMin  *float64 `json:"hips_min,omitempty"`
	HipsMax  *float64 `json:"hips_max,omitempty"`
	Cups     []string `json:"cups,omitempty"`
}

// IsEmpty 判断三围与罩杯条件是否全部为空。
func (c *ActorMeasurementCriteria) IsEmpty() bool {
	if c == nil {
		return true
	}
	return c.BustMin == nil && c.BustMax == nil &&
		c.WaistMin == nil && c.WaistMax == nil &&
		c.HipsMin == nil && c.HipsMax == nil &&
		len(c.Cups) == 0
}

// SmartPlaylistRules 表示服务端持久化并实时求值的智能片单规则。
type SmartPlaylistRules struct {
	Actors             []SmartPlaylistActor      `json:"actors,omitempty"`
	Genres             []string                  `json:"genres,omitempty"`
	Tags               []string                  `json:"tags,omitempty"`
	Studios            []string                  `json:"studios,omitempty"`
	YearFrom           *int                      `json:"year_from,omitempty"`
	YearTo             *int                      `json:"year_to,omitempty"`
	MinRating          *float64                  `json:"min_rating,omitempty"`
	Played             *bool                     `json:"played,omitempty"`
	FavoritesOnly      bool                      `json:"favorites_only,omitempty"`
	FavoriteActorsOnly bool                      `json:"favorite_actors_only,omitempty"`
	RuntimeMinutesMin  *int                      `json:"runtime_minutes_min,omitempty"`
	RuntimeMinutesMax  *int                      `json:"runtime_minutes_max,omitempty"`
	ActorMeasurements  *ActorMeasurementCriteria `json:"actor_measurements,omitempty"`
	Sort               string                    `json:"sort,omitempty"`
	Order              string                    `json:"order,omitempty"`
}

// SmartPlaylist 是用户的服务端持久化智能片单。
type SmartPlaylist struct {
	ID        string             `json:"id"`
	UserID    string             `json:"user_id"`
	Name      string             `json:"name"`
	LibraryID string             `json:"library_id,omitempty"`
	Rules     SmartPlaylistRules `json:"rules"`
	CreatedAt int64              `json:"created_at"`
	UpdatedAt int64              `json:"updated_at"`
}

func newSmartPlaylistID() string {
	return "sp_" + strings.ToLower(rand.Text())
}

// CreateSmartPlaylist 创建并持久化一条智能片单。
func (s *Store) CreateSmartPlaylist(ctx context.Context, input SmartPlaylist) (SmartPlaylist, error) {
	userID := strings.TrimSpace(input.UserID)
	name := strings.TrimSpace(input.Name)
	if userID == "" || name == "" {
		return SmartPlaylist{}, errors.New("smart playlist requires user_id and name")
	}
	id := strings.TrimSpace(input.ID)
	if id == "" {
		id = newSmartPlaylistID()
	}
	encoded, err := json.Marshal(input.Rules)
	if err != nil {
		return SmartPlaylist{}, fmt.Errorf("marshal smart playlist rules: %w", err)
	}
	now := time.Now().Unix()
	out := SmartPlaylist{
		ID:        id,
		UserID:    userID,
		Name:      name,
		LibraryID: strings.TrimSpace(input.LibraryID),
		Rules:     input.Rules,
		CreatedAt: now,
		UpdatedAt: now,
	}
	_, err = s.db.ExecContext(ctx, `
INSERT INTO smart_playlists (id, user_id, name, library_id, rules_json, created_at, updated_at)
VALUES (?, ?, ?, ?, ?, ?, ?)`,
		out.ID, out.UserID, out.Name, out.LibraryID, string(encoded), out.CreatedAt, out.UpdatedAt,
	)
	if err != nil {
		return SmartPlaylist{}, fmt.Errorf("insert smart playlist: %w", err)
	}
	return out, nil
}

// UpdateSmartPlaylist 更新已存在的智能片单，不存在时返回 found=false。
func (s *Store) UpdateSmartPlaylist(ctx context.Context, input SmartPlaylist) (SmartPlaylist, bool, error) {
	id := strings.TrimSpace(input.ID)
	name := strings.TrimSpace(input.Name)
	if id == "" || name == "" {
		return SmartPlaylist{}, false, errors.New("smart playlist update requires id and name")
	}
	existing, found, err := s.GetSmartPlaylist(ctx, id)
	if err != nil || !found {
		return SmartPlaylist{}, found, err
	}
	encoded, err := json.Marshal(input.Rules)
	if err != nil {
		return SmartPlaylist{}, false, fmt.Errorf("marshal smart playlist rules: %w", err)
	}
	now := time.Now().Unix()
	updated := SmartPlaylist{
		ID:        existing.ID,
		UserID:    existing.UserID,
		Name:      name,
		LibraryID: strings.TrimSpace(input.LibraryID),
		Rules:     input.Rules,
		CreatedAt: existing.CreatedAt,
		UpdatedAt: now,
	}
	res, err := s.db.ExecContext(ctx, `
UPDATE smart_playlists
SET name = ?, library_id = ?, rules_json = ?, updated_at = ?
WHERE id = ?`,
		updated.Name, updated.LibraryID, string(encoded), updated.UpdatedAt, updated.ID,
	)
	if err != nil {
		return SmartPlaylist{}, false, fmt.Errorf("update smart playlist: %w", err)
	}
	affected, _ := res.RowsAffected()
	if affected == 0 {
		return SmartPlaylist{}, false, nil
	}
	return updated, true, nil
}

// GetSmartPlaylist 按 ID 查询智能片单。
func (s *Store) GetSmartPlaylist(ctx context.Context, id string) (SmartPlaylist, bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return SmartPlaylist{}, false, nil
	}
	var out SmartPlaylist
	var rawRules string
	err := s.reader().QueryRowContext(ctx, `
SELECT id, user_id, name, library_id, rules_json, created_at, updated_at
FROM smart_playlists
WHERE id = ?`, id).Scan(
		&out.ID, &out.UserID, &out.Name, &out.LibraryID, &rawRules, &out.CreatedAt, &out.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return SmartPlaylist{}, false, nil
	}
	if err != nil {
		return SmartPlaylist{}, false, fmt.Errorf("get smart playlist: %w", err)
	}
	if err := json.Unmarshal([]byte(rawRules), &out.Rules); err != nil {
		return SmartPlaylist{}, false, fmt.Errorf("unmarshal smart playlist rules: %w", err)
	}
	return out, true, nil
}

// ListSmartPlaylists 列出指定用户的全部智能片单，按更新时间倒序。
func (s *Store) ListSmartPlaylists(ctx context.Context, userID string) ([]SmartPlaylist, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return []SmartPlaylist{}, nil
	}
	rows, err := s.reader().QueryContext(ctx, `
SELECT id, user_id, name, library_id, rules_json, created_at, updated_at
FROM smart_playlists
WHERE user_id = ?
ORDER BY updated_at DESC, id ASC`, userID)
	if err != nil {
		return nil, fmt.Errorf("list smart playlists: %w", err)
	}
	defer rows.Close()

	list := make([]SmartPlaylist, 0)
	for rows.Next() {
		var item SmartPlaylist
		var rawRules string
		if err := rows.Scan(
			&item.ID, &item.UserID, &item.Name, &item.LibraryID, &rawRules, &item.CreatedAt, &item.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan smart playlist: %w", err)
		}
		if err := json.Unmarshal([]byte(rawRules), &item.Rules); err != nil {
			return nil, fmt.Errorf("unmarshal smart playlist rules: %w", err)
		}
		list = append(list, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate smart playlists: %w", err)
	}
	return list, nil
}

// DeleteSmartPlaylist 按 ID 删除智能片单。
func (s *Store) DeleteSmartPlaylist(ctx context.Context, id string) (bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return false, nil
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM smart_playlists WHERE id = ?`, id)
	if err != nil {
		return false, fmt.Errorf("delete smart playlist: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("smart playlist delete rows affected: %w", err)
	}
	return affected > 0, nil
}
