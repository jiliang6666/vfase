package userstore

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

const (
	// DislikeTargetItem 表示按单部影片屏蔽或降权。
	DislikeTargetItem = "item"
	// DislikeTargetPerson 表示按演员降权或屏蔽。
	DislikeTargetPerson = "person"
	// DislikeTargetTag 表示按标签降权或屏蔽。
	DislikeTargetTag = "tag"
	// DislikeTargetGenre 表示按类型降权或屏蔽。
	DislikeTargetGenre = "genre"

	// DislikeActionHide 表示彻底隐藏该目标对应的推荐候选。
	DislikeActionHide = "hide"
	// DislikeActionDownweight 表示对命中该目标的推荐候选施加乘性降权。
	DislikeActionDownweight = "downweight"

	// DefaultDownweightFactor 是默认的推荐降权乘数。
	DefaultDownweightFactor = 0.35
)

// RecommendationDislike 表示用户显式提交的一条推荐负反馈规则。
type RecommendationDislike struct {
	ID          string  `json:"id"`
	UserID      string  `json:"user_id"`
	TargetType  string  `json:"target_type"`
	TargetKey   string  `json:"target_key"`
	TargetLabel string  `json:"target_label,omitempty"`
	Action      string  `json:"action"`
	Weight      float64 `json:"weight"`
	CreatedAt   int64   `json:"created_at"`
	UpdatedAt   int64   `json:"updated_at"`
}

// NormalizeDislikeTargetKey 规范化负反馈目标键，保证大小写和首尾空白一致。
func NormalizeDislikeTargetKey(targetType, targetKey string) string {
	trimmed := strings.TrimSpace(targetKey)
	if targetType == DislikeTargetItem {
		return trimmed
	}
	return strings.ToLower(trimmed)
}

// ValidDislikeTargetType 检查目标类型是否合法。
func ValidDislikeTargetType(targetType string) bool {
	switch targetType {
	case DislikeTargetItem, DislikeTargetPerson, DislikeTargetTag, DislikeTargetGenre:
		return true
	default:
		return false
	}
}

// ValidDislikeAction 检查动作是否合法。
func ValidDislikeAction(action string) bool {
	return action == DislikeActionHide || action == DislikeActionDownweight
}

// DefaultDislikeAction 返回不同目标类型的默认负反馈动作。
func DefaultDislikeAction(targetType string) string {
	if targetType == DislikeTargetItem {
		return DislikeActionHide
	}
	return DislikeActionDownweight
}

func newDislikeID() string {
	var buf [12]byte
	if _, err := rand.Read(buf[:]); err == nil {
		return "rd_" + hex.EncodeToString(buf[:])
	}
	return fmt.Sprintf("rd_%d", time.Now().UnixNano())
}

// UpsertRecommendationDislike 写入或更新一条显式推荐负反馈规则。
func (s *Store) UpsertRecommendationDislike(ctx context.Context, input RecommendationDislike) (RecommendationDislike, error) {
	userID := strings.TrimSpace(input.UserID)
	targetType := strings.TrimSpace(input.TargetType)
	targetKey := NormalizeDislikeTargetKey(targetType, input.TargetKey)
	if userID == "" || !ValidDislikeTargetType(targetType) || targetKey == "" {
		return RecommendationDislike{}, errors.New("invalid recommendation dislike input")
	}
	action := strings.TrimSpace(input.Action)
	if action == "" {
		action = DefaultDislikeAction(targetType)
	}
	if !ValidDislikeAction(action) {
		return RecommendationDislike{}, errors.New("invalid recommendation dislike action")
	}
	weight := input.Weight
	if action == DislikeActionHide {
		weight = 0
	} else {
		if weight <= 0 || math.IsNaN(weight) || math.IsInf(weight, 0) {
			weight = DefaultDownweightFactor
		}
		if weight >= 1 {
			return RecommendationDislike{}, errors.New("downweight factor must be between 0 and 1")
		}
	}
	label := strings.TrimSpace(input.TargetLabel)
	if label == "" {
		label = strings.TrimSpace(input.TargetKey)
	}
	now := time.Now().Unix()
	id := strings.TrimSpace(input.ID)
	if id == "" {
		id = newDislikeID()
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RecommendationDislike{}, fmt.Errorf("begin recommendation dislike upsert: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	_, err = tx.ExecContext(ctx, `
INSERT INTO recommendation_dislikes (
  id, user_id, target_type, target_key, target_label, action, weight, created_at, updated_at
) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
ON CONFLICT(user_id, target_type, target_key) DO UPDATE SET
  target_label = CASE WHEN excluded.target_label != '' THEN excluded.target_label ELSE recommendation_dislikes.target_label END,
  action = excluded.action,
  weight = excluded.weight,
  updated_at = excluded.updated_at`,
		id, userID, targetType, targetKey, label, action, weight, now, now,
	)
	if err != nil {
		return RecommendationDislike{}, fmt.Errorf("upsert recommendation dislike: %w", err)
	}

	var out RecommendationDislike
	err = tx.QueryRowContext(ctx, `
SELECT id, user_id, target_type, target_key, target_label, action, weight, created_at, updated_at
FROM recommendation_dislikes
WHERE user_id = ? AND target_type = ? AND target_key = ?`,
		userID, targetType, targetKey,
	).Scan(
		&out.ID, &out.UserID, &out.TargetType, &out.TargetKey,
		&out.TargetLabel, &out.Action, &out.Weight, &out.CreatedAt, &out.UpdatedAt,
	)
	if err != nil {
		return RecommendationDislike{}, fmt.Errorf("read back recommendation dislike: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return RecommendationDislike{}, fmt.Errorf("commit recommendation dislike upsert: %w", err)
	}
	return out, nil
}

// ListRecommendationDislikes 列出指定用户的显式推荐负反馈规则。
func (s *Store) ListRecommendationDislikes(ctx context.Context, userID, targetType string) ([]RecommendationDislike, error) {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		return []RecommendationDislike{}, nil
	}
	targetType = strings.TrimSpace(targetType)
	var (
		rows *sql.Rows
		err  error
	)
	if targetType != "" {
		rows, err = s.db.QueryContext(ctx, `
SELECT id, user_id, target_type, target_key, target_label, action, weight, created_at, updated_at
FROM recommendation_dislikes
WHERE user_id = ? AND target_type = ?
ORDER BY updated_at DESC, id ASC`, userID, targetType)
	} else {
		rows, err = s.db.QueryContext(ctx, `
SELECT id, user_id, target_type, target_key, target_label, action, weight, created_at, updated_at
FROM recommendation_dislikes
WHERE user_id = ?
ORDER BY updated_at DESC, id ASC`, userID)
	}
	if err != nil {
		return nil, fmt.Errorf("list recommendation dislikes: %w", err)
	}
	defer func() { _ = rows.Close() }()

	items := make([]RecommendationDislike, 0)
	for rows.Next() {
		var entry RecommendationDislike
		if err := rows.Scan(
			&entry.ID, &entry.UserID, &entry.TargetType, &entry.TargetKey,
			&entry.TargetLabel, &entry.Action, &entry.Weight, &entry.CreatedAt, &entry.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan recommendation dislike: %w", err)
		}
		items = append(items, entry)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read recommendation dislikes: %w", err)
	}
	return items, nil
}

// DeleteRecommendationDislike 按规则 ID 删除一条负反馈；不存在时返回 false。
func (s *Store) DeleteRecommendationDislike(ctx context.Context, id string) (bool, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return false, nil
	}
	res, err := s.db.ExecContext(ctx, `DELETE FROM recommendation_dislikes WHERE id = ?`, id)
	if err != nil {
		return false, fmt.Errorf("delete recommendation dislike: %w", err)
	}
	affected, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("recommendation dislike rows affected: %w", err)
	}
	return affected > 0, nil
}
