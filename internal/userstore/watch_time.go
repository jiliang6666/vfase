package userstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	maxWatchSampleGap = 60 * time.Second
	watchSampleJitter = time.Second
	ticksPerMillis    = 10_000
)

type SessionProgress struct {
	PositionTicks *int64
	Paused        *bool
	PlayMethod    *string
}

// WatchInterval 是一次确认有效的观看区间明细。
type WatchInterval struct {
	ID                  int64  `json:"id"`
	UserID              string `json:"user_id"`
	ItemID              string `json:"item_id"`
	PlaySessionID       string `json:"play_session_id"`
	StartedAtMS         int64  `json:"started_at_ms"`
	EndedAtMS           int64  `json:"ended_at_ms"`
	StartPositionTicks  int64  `json:"start_position_ticks"`
	EndPositionTicks    int64  `json:"end_position_ticks"`
	WatchedMilliseconds int64  `json:"watched_milliseconds"`
	Client              string `json:"client"`
	DeviceID            string `json:"device_id"`
	PlayMethod          string `json:"play_method"`
	Source              string `json:"source"`
}

// ItemPlaybackSummary 按条目汇总用户播放状态（播放次数、已看、收藏、最近观看时间）。
type ItemPlaybackSummary struct {
	PlayCount      int
	Played         bool
	IsFavorite     bool
	LastPlayedDate string
}

// ItemPlaybackSummaries 按条目汇总播放次数、已看、收藏和最近观看时间。
// userID 为空时汇总所有用户。
func (s *Store) ItemPlaybackSummaries(ctx context.Context, userID string) (map[string]ItemPlaybackSummary, error) {
	query := `
SELECT item_id,
       COALESCE(SUM(play_count), 0),
       COALESCE(MAX(played), 0),
       COALESCE(MAX(is_favorite), 0),
       COALESCE(MAX(last_played_date), '')
FROM jellyfin_user_data`
	var args []any
	if userID != "" {
		query += " WHERE user_id = ?"
		args = append(args, userID)
	}
	query += " GROUP BY item_id"
	rows, err := s.reader().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read item playback summaries: %w", err)
	}
	defer rows.Close()
	summaries := make(map[string]ItemPlaybackSummary)
	for rows.Next() {
		var itemID string
		var summary ItemPlaybackSummary
		var played, favorite int
		if err := rows.Scan(&itemID, &summary.PlayCount, &played, &favorite, &summary.LastPlayedDate); err != nil {
			return nil, fmt.Errorf("scan item playback summaries: %w", err)
		}
		summary.Played = played != 0
		summary.IsFavorite = favorite != 0
		summaries[itemID] = summary
	}
	return summaries, rows.Err()
}

// WatchTotals 按影片汇总观看毫秒数。userID 为空时汇总所有用户。
func (s *Store) WatchTotals(ctx context.Context, userID string) (map[string]int64, error) {
	query := `
SELECT item_id, COALESCE(SUM(watched_milliseconds), 0)
FROM playback_watch_intervals`
	var args []any
	if userID != "" {
		query += " WHERE user_id = ?"
		args = append(args, userID)
	}
	query += " GROUP BY item_id"
	rows, err := s.reader().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read watch totals: %w", err)
	}
	defer rows.Close()
	totals := make(map[string]int64)
	for rows.Next() {
		var itemID string
		var milliseconds int64
		if err := rows.Scan(&itemID, &milliseconds); err != nil {
			return nil, fmt.Errorf("scan watch totals: %w", err)
		}
		totals[itemID] = milliseconds
	}
	return totals, rows.Err()
}

// WatchUserTotals 按用户汇总观看毫秒数。userID 为空时汇总所有用户。
func (s *Store) WatchUserTotals(ctx context.Context, userID string) (map[string]int64, error) {
	query := `
SELECT user_id, COALESCE(SUM(watched_milliseconds), 0)
FROM playback_watch_intervals`
	var args []any
	if userID != "" {
		query += " WHERE user_id = ?"
		args = append(args, userID)
	}
	query += " GROUP BY user_id"
	rows, err := s.reader().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("read watch user totals: %w", err)
	}
	defer rows.Close()
	totals := make(map[string]int64)
	for rows.Next() {
		var id string
		var milliseconds int64
		if err := rows.Scan(&id, &milliseconds); err != nil {
			return nil, fmt.Errorf("scan watch user totals: %w", err)
		}
		totals[id] = milliseconds
	}
	return totals, rows.Err()
}

// WatchIntervals 查询观看区间明细，支持按用户和影片过滤。
func (s *Store) WatchIntervals(ctx context.Context, userID, itemID string, limit, offset int) ([]WatchInterval, int, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	conditions := make([]string, 0, 2)
	var args []any
	if userID != "" {
		conditions = append(conditions, "user_id = ?")
		args = append(args, userID)
	}
	if itemID != "" {
		conditions = append(conditions, "item_id = ?")
		args = append(args, itemID)
	}
	where := ""
	if len(conditions) > 0 {
		where = " WHERE " + strings.Join(conditions, " AND ")
	}
	var total int
	if err := s.reader().QueryRowContext(ctx, "SELECT COUNT(*) FROM playback_watch_intervals"+where, args...).
		Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count watch intervals: %w", err)
	}
	query := `
SELECT id, user_id, item_id, play_session_id, started_at_ms, ended_at_ms,
       start_position_ticks, end_position_ticks, watched_milliseconds,
       client, device_id, play_method, source
FROM playback_watch_intervals` + where + " ORDER BY started_at_ms DESC, id DESC LIMIT ? OFFSET ?"
	rows, err := s.reader().QueryContext(ctx, query, append(append([]any{}, args...), limit, offset)...)
	if err != nil {
		return nil, 0, fmt.Errorf("list watch intervals: %w", err)
	}
	defer rows.Close()
	items := make([]WatchInterval, 0, limit)
	for rows.Next() {
		var value WatchInterval
		if err := rows.Scan(&value.ID, &value.UserID, &value.ItemID, &value.PlaySessionID,
			&value.StartedAtMS, &value.EndedAtMS, &value.StartPositionTicks, &value.EndPositionTicks,
			&value.WatchedMilliseconds, &value.Client, &value.DeviceID, &value.PlayMethod, &value.Source); err != nil {
			return nil, 0, fmt.Errorf("scan watch interval: %w", err)
		}
		items = append(items, value)
	}
	return items, total, rows.Err()
}

func readWatchSample(ctx context.Context, tx *sql.Tx, playSessionID string) (Session, int64, error) {
	session := Session{PlaySessionID: playSessionID}
	var observedAt int64
	err := tx.QueryRowContext(ctx, `
SELECT user_id, item_id, playlist_item_id, position_ticks, paused, play_method,
       client, device_id, COALESCE(observed_at_ms, 0)
FROM jellyfin_playback_sessions LEFT JOIN playback_watch_samples USING (play_session_id)
WHERE play_session_id = ?`, playSessionID).
		Scan(&session.UserID, &session.ItemID, &session.PlaylistItemID, &session.PositionTicks, &session.Paused,
			&session.PlayMethod, &session.Client, &session.DeviceID, &observedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Session{}, 0, ErrNotFound
	}
	if err != nil {
		return Session{}, 0, fmt.Errorf("read playback sample: %w", err)
	}
	return session, observedAt, nil
}

func saveWatchSample(ctx context.Context, tx *sql.Tx, playSessionID string, receivedAt time.Time, hasPosition bool) error {
	var err error
	if hasPosition {
		_, err = tx.ExecContext(ctx, `
INSERT INTO playback_watch_samples(play_session_id, observed_at_ms) VALUES(?, ?)
ON CONFLICT(play_session_id) DO UPDATE SET observed_at_ms=excluded.observed_at_ms`,
			playSessionID, receivedAt.UnixMilli())
	} else {
		_, err = tx.ExecContext(ctx, `DELETE FROM playback_watch_samples WHERE play_session_id = ?`, playSessionID)
	}
	if err != nil {
		return fmt.Errorf("save playback sample: %w", err)
	}
	return nil
}

func recordWatchTime(ctx context.Context, tx *sql.Tx, previous Session, observedAt int64, receivedAt time.Time, positionTicks *int64) error {
	if observedAt <= 0 || previous.Paused || positionTicks == nil || *positionTicks <= previous.PositionTicks {
		return nil
	}
	elapsed := receivedAt.UnixMilli() - observedAt
	advance := (*positionTicks - previous.PositionTicks) / ticksPerMillis
	if elapsed <= 0 || elapsed > maxWatchSampleGap.Milliseconds() || advance > elapsed+watchSampleJitter.Milliseconds() {
		return nil
	}
	millis := min(elapsed, advance)
	if millis == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `
INSERT INTO playback_watch_intervals(
  user_id, item_id, play_session_id, started_at_ms, ended_at_ms,
  start_position_ticks, end_position_ticks, watched_milliseconds,
  client, device_id, play_method, source
) VALUES(?,?,?,?,?,?,?,?,?,?,?,'report')`,
		previous.UserID, previous.ItemID, previous.PlaySessionID, observedAt, receivedAt.UnixMilli(),
		previous.PositionTicks, *positionTicks, millis,
		previous.Client, previous.DeviceID, previous.PlayMethod)
	if err != nil {
		return fmt.Errorf("record playback watch time: %w", err)
	}
	return nil
}
