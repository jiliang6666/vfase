package userstore

import (
	"context"
	"database/sql"
	"fmt"
	"time"
)

// FeedbackStats is the aggregated feedback for one recommended item.
type FeedbackStats struct {
	ItemID      string  `json:"item_id"`
	Impressions int64   `json:"impressions"`
	Clicks      int64   `json:"clicks"`
	Score       float64 `json:"score"`
}

// SeedStats is the aggregated feedback for one recommendation seed.
type SeedStats struct {
	SourceItemID string  `json:"source_item_id"`
	Impressions  int64   `json:"impressions"`
	Clicks       int64   `json:"clicks"`
	CTR          float64 `json:"ctr"`
}

// FeedbackSnapshot contains the current recommendation feedback aggregates.
type FeedbackSnapshot struct {
	Items       []FeedbackStats `json:"items"`
	Seeds       []SeedStats     `json:"seeds"`
	GeneratedAt int64           `json:"generated_at"`
}

// RecordImpressions records one exposure for each distinct item shown for a seed.
func (s *Store) RecordImpressions(ctx context.Context, sourceItemID string, itemIDs []string) error {
	if sourceItemID == "" || len(itemIDs) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(itemIDs))
	unique := make([]string, 0, len(itemIDs))
	for _, itemID := range itemIDs {
		if _, ok := seen[itemID]; ok {
			continue
		}
		seen[itemID] = struct{}{}
		unique = append(unique, itemID)
	}

	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin recommendation impressions: %w", err)
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	for _, itemID := range unique {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO recommendation_impressions(source_item_id, item_id, count, last_at)
VALUES(?, ?, 1, ?)
ON CONFLICT(source_item_id, item_id) DO UPDATE SET
  count = recommendation_impressions.count + 1,
  last_at = excluded.last_at`,
			sourceItemID, itemID, now); err != nil {
			return fmt.Errorf("record recommendation impression for item %q from source %q: %w",
				itemID, sourceItemID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit recommendation impressions: %w", err)
	}
	return nil
}

// RebuildRecommendationFeedback replaces both aggregate tables from raw
// impressions and attributed playback starts.
func (s *Store) RebuildRecommendationFeedback(ctx context.Context) (FeedbackSnapshot, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return FeedbackSnapshot{}, fmt.Errorf("begin recommendation feedback rebuild: %w", err)
	}
	defer tx.Rollback()

	if _, err := tx.ExecContext(ctx, `DELETE FROM recommendation_feedback`); err != nil {
		return FeedbackSnapshot{}, fmt.Errorf("clear recommendation feedback: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM recommendation_seed_stats`); err != nil {
		return FeedbackSnapshot{}, fmt.Errorf("clear recommendation seed stats: %w", err)
	}

	now := time.Now().Unix()
	if _, err := tx.ExecContext(ctx, `
WITH impression_totals AS (
  SELECT item_id, SUM(count) AS impressions
  FROM recommendation_impressions
  GROUP BY item_id
),
attributed_clicks AS (
  SELECT e.item_id AS item_id, COUNT(*) AS clicks
  FROM jellyfin_recommendation_attributions a
  JOIN jellyfin_playback_events e ON e.event_id = a.event_id
  WHERE e.kind = 'start'
  GROUP BY e.item_id
)
INSERT INTO recommendation_feedback(item_id, impressions, clicks, score, updated_at)
SELECT i.item_id, i.impressions, COALESCE(c.clicks, 0),
       (COALESCE(c.clicks, 0) + 1.0) / (i.impressions + 2.0), ?
FROM impression_totals i
LEFT JOIN attributed_clicks c ON c.item_id = i.item_id`, now); err != nil {
		return FeedbackSnapshot{}, fmt.Errorf("rebuild recommendation feedback: %w", err)
	}

	if _, err := tx.ExecContext(ctx, `
WITH impression_totals AS (
  SELECT source_item_id, SUM(count) AS impressions
  FROM recommendation_impressions
  GROUP BY source_item_id
),
attributed_clicks AS (
  SELECT a.source_item_id AS source_item_id, COUNT(*) AS clicks
  FROM jellyfin_recommendation_attributions a
  JOIN jellyfin_playback_events e ON e.event_id = a.event_id
  WHERE e.kind = 'start'
  GROUP BY a.source_item_id
)
INSERT INTO recommendation_seed_stats(source_item_id, impressions, clicks, ctr, updated_at)
SELECT i.source_item_id, i.impressions, COALESCE(c.clicks, 0),
       (COALESCE(c.clicks, 0) + 1.0) / (i.impressions + 2.0), ?
FROM impression_totals i
LEFT JOIN attributed_clicks c ON c.source_item_id = i.source_item_id`, now); err != nil {
		return FeedbackSnapshot{}, fmt.Errorf("rebuild recommendation seed stats: %w", err)
	}

	snapshot, err := readFeedbackSnapshot(ctx, tx, 0)
	if err != nil {
		return FeedbackSnapshot{}, err
	}
	snapshot.GeneratedAt = now
	if err := tx.Commit(); err != nil {
		return FeedbackSnapshot{}, fmt.Errorf("commit recommendation feedback rebuild: %w", err)
	}
	return snapshot, nil
}

// RecommendationAcceptance returns the current score for every aggregated item.
func (s *Store) RecommendationAcceptance(ctx context.Context) (map[string]float64, error) {
	rows, err := s.reader().QueryContext(ctx, `
SELECT item_id, score FROM recommendation_feedback`)
	if err != nil {
		return nil, fmt.Errorf("list recommendation acceptance: %w", err)
	}
	defer rows.Close()
	result := make(map[string]float64)
	for rows.Next() {
		var itemID string
		var score float64
		if err := rows.Scan(&itemID, &score); err != nil {
			return nil, fmt.Errorf("scan recommendation acceptance: %w", err)
		}
		result[itemID] = score
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read recommendation acceptance: %w", err)
	}
	return result, nil
}

// RecommendationFeedback reads both aggregate tables, ordered by impressions.
func (s *Store) RecommendationFeedback(ctx context.Context, limit int) (FeedbackSnapshot, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	tx, err := s.reader().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return FeedbackSnapshot{}, fmt.Errorf("begin recommendation feedback read: %w", err)
	}
	defer tx.Rollback()
	snapshot, err := readFeedbackSnapshot(ctx, tx, limit)
	if err != nil {
		return FeedbackSnapshot{}, err
	}
	if err := tx.QueryRowContext(ctx, `
SELECT COALESCE(MAX(updated_at), 0)
FROM (
  SELECT updated_at FROM recommendation_feedback
  UNION ALL
  SELECT updated_at FROM recommendation_seed_stats
)`).Scan(&snapshot.GeneratedAt); err != nil {
		return FeedbackSnapshot{}, fmt.Errorf("read recommendation feedback timestamp: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return FeedbackSnapshot{}, fmt.Errorf("commit recommendation feedback read: %w", err)
	}
	return snapshot, nil
}

type feedbackQueryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

func readFeedbackSnapshot(ctx context.Context, queryer feedbackQueryer, limit int) (FeedbackSnapshot, error) {
	items, err := readFeedbackItems(ctx, queryer, limit)
	if err != nil {
		return FeedbackSnapshot{}, err
	}
	seeds, err := readSeedStats(ctx, queryer, limit)
	if err != nil {
		return FeedbackSnapshot{}, err
	}
	return FeedbackSnapshot{Items: items, Seeds: seeds}, nil
}

func readFeedbackItems(ctx context.Context, queryer feedbackQueryer, limit int) ([]FeedbackStats, error) {
	query := `
SELECT item_id, impressions, clicks, score
FROM recommendation_feedback
ORDER BY impressions DESC, item_id`
	args := []any{}
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := queryer.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list recommendation feedback items: %w", err)
	}
	defer rows.Close()
	items := make([]FeedbackStats, 0)
	for rows.Next() {
		var item FeedbackStats
		if err := rows.Scan(&item.ItemID, &item.Impressions, &item.Clicks, &item.Score); err != nil {
			return nil, fmt.Errorf("scan recommendation feedback item: %w", err)
		}
		items = append(items, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read recommendation feedback items: %w", err)
	}
	return items, nil
}

func readSeedStats(ctx context.Context, queryer feedbackQueryer, limit int) ([]SeedStats, error) {
	query := `
SELECT source_item_id, impressions, clicks, ctr
FROM recommendation_seed_stats
ORDER BY impressions DESC, source_item_id`
	args := []any{}
	if limit > 0 {
		query += ` LIMIT ?`
		args = append(args, limit)
	}
	rows, err := queryer.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list recommendation seed stats: %w", err)
	}
	defer rows.Close()
	seeds := make([]SeedStats, 0)
	for rows.Next() {
		var seed SeedStats
		if err := rows.Scan(&seed.SourceItemID, &seed.Impressions, &seed.Clicks, &seed.CTR); err != nil {
			return nil, fmt.Errorf("scan recommendation seed stats: %w", err)
		}
		seeds = append(seeds, seed)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read recommendation seed stats: %w", err)
	}
	return seeds, nil
}
