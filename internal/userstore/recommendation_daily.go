package userstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// dailyRecommendationRetentionDays 是每日推荐缓存保留的天数。
const dailyRecommendationRetentionDays = 14

// SaveDailyRecommendation 缓存当天的推荐结果。
//
// 同一用户、同一天、同一范围只保留最新一份；过期太久的缓存会被顺手清掉，
// 避免表无限增长。
func (s *Store) SaveDailyRecommendation(ctx context.Context, userID, day, scope string, payload []byte) error {
	if userID == "" || day == "" || scope == "" || len(payload) == 0 {
		return nil
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin daily recommendation write: %w", err)
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	if _, err := tx.ExecContext(ctx, `
INSERT INTO recommendation_daily_cache(user_id, day, scope, payload, created_at)
VALUES(?, ?, ?, ?, ?)
ON CONFLICT(user_id, day, scope) DO UPDATE SET
  payload = excluded.payload,
  created_at = excluded.created_at`,
		userID, day, scope, string(payload), now); err != nil {
		return fmt.Errorf("save daily recommendation: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
DELETE FROM recommendation_daily_cache WHERE day < ?`,
		dailyRecommendationRetentionStart(now)); err != nil {
		return fmt.Errorf("prune daily recommendation cache: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit daily recommendation: %w", err)
	}
	return nil
}

// DailyRecommendation 读取当天缓存的推荐结果。
//
// 没有缓存时返回 false；payload 由调用方自己编码与解码。
func (s *Store) DailyRecommendation(ctx context.Context, userID, day, scope string) ([]byte, bool, error) {
	if userID == "" || day == "" || scope == "" {
		return nil, false, nil
	}
	var payload string
	err := s.reader().QueryRowContext(ctx, `
SELECT payload FROM recommendation_daily_cache
WHERE user_id = ? AND day = ? AND scope = ?`, userID, day, scope).Scan(&payload)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read daily recommendation: %w", err)
	}
	return []byte(payload), true, nil
}

// dailyRecommendationRetentionStart 返回缓存保留窗口的起始日期。
//
// 日期串按服务进程的本地时区生成，因此这里用同样的时区换算，避免边界上
// 提前丢掉当天缓存。
func dailyRecommendationRetentionStart(now int64) string {
	return time.Unix(now, 0).Local().
		AddDate(0, 0, -dailyRecommendationRetentionDays).
		Format(time.DateOnly)
}
