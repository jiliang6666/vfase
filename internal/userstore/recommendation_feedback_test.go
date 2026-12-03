package userstore

import (
	"context"
	"fmt"
	"math"
	"testing"
	"time"

	"vfast/internal/model"
)

func TestRecordImpressionsDeduplicatesAndIncrements(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	before := time.Now().Unix()

	if err := store.RecordImpressions(ctx, "seed-a", []string{"item-a", "item-a", "item-b"}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordImpressions(ctx, "seed-a", []string{"item-a", "item-b", "item-a"}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordImpressions(ctx, "seed-b", []string{"item-a"}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordImpressions(ctx, "", []string{"ignored"}); err != nil {
		t.Fatalf("empty source: %v", err)
	}
	if err := store.RecordImpressions(ctx, "seed-a", nil); err != nil {
		t.Fatalf("empty items: %v", err)
	}
	after := time.Now().Unix()

	rows, err := store.db.QueryContext(ctx, `
SELECT source_item_id, item_id, count, last_at
FROM recommendation_impressions
ORDER BY source_item_id, item_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type impressionRow struct {
		source string
		item   string
		count  int64
		lastAt int64
	}
	var got []impressionRow
	for rows.Next() {
		var row impressionRow
		if err := rows.Scan(&row.source, &row.item, &row.count, &row.lastAt); err != nil {
			t.Fatal(err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	want := []impressionRow{
		{source: "seed-a", item: "item-a", count: 2},
		{source: "seed-a", item: "item-b", count: 2},
		{source: "seed-b", item: "item-a", count: 1},
	}
	if len(got) != len(want) {
		t.Fatalf("impressions = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i].source != want[i].source || got[i].item != want[i].item || got[i].count != want[i].count {
			t.Fatalf("impression[%d] = %+v, want %+v", i, got[i], want[i])
		}
		if got[i].lastAt < before || got[i].lastAt > after {
			t.Fatalf("last_at = %d, want between %d and %d", got[i].lastAt, before, after)
		}
	}
}

func TestRebuildRecommendationFeedbackSmoothingOrderingAndAttribution(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	for i := 0; i < 3; i++ {
		if err := store.RecordImpressions(ctx, "seed-a", []string{"candidate-a"}); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		if err := store.RecordImpressions(ctx, "seed-a", []string{"candidate-b"}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.RecordImpressions(ctx, "seed-a", []string{"candidate-c"}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordImpressions(ctx, "seed-b", []string{"candidate-a", "candidate-c"}); err != nil {
		t.Fatal(err)
	}

	store.playbackNow = func() time.Time { return time.Unix(1_760_000_000, 0) }
	for _, playlistID := range []string{"rec-a-1", "rec-a-2"} {
		if err := store.StartSession(ctx, Session{
			PlaySessionID:  playlistID,
			UserID:         DefaultUserID,
			ItemID:         "candidate-a",
			PlaylistItemID: playlistID,
			Recommendation: &model.Recommendation{
				ID: playlistID, SourceItemID: "seed-a", ItemID: "candidate-a", Rank: 1,
			},
		}, nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.StartSession(ctx, Session{
		PlaySessionID:  "rec-c",
		UserID:         DefaultUserID,
		ItemID:         "candidate-c",
		PlaylistItemID: "rec-c",
		Recommendation: &model.Recommendation{
			ID: "rec-c", SourceItemID: "seed-a", ItemID: "candidate-c", Rank: 2,
		},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.StartSession(ctx, Session{
		PlaySessionID:  "plain-b",
		UserID:         DefaultUserID,
		ItemID:         "candidate-b",
		PlaylistItemID: "plain-b",
	}, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.StartSession(ctx, Session{
		PlaySessionID:  "unseen",
		UserID:         DefaultUserID,
		ItemID:         "unseen-item",
		PlaylistItemID: "unseen",
		Recommendation: &model.Recommendation{
			ID: "unseen", SourceItemID: "unseen-seed", ItemID: "unseen-item", Rank: 1,
		},
	}, nil); err != nil {
		t.Fatal(err)
	}

	if _, err := store.db.ExecContext(ctx, `
INSERT INTO jellyfin_playback_events(
  event_id, user_id, item_id, play_session_id, playlist_item_id, kind, position_ticks, at
) VALUES('progress-event', ?, 'candidate-b', 'progress-session', 'progress-playlist', 'progress', 0, ?)`,
		DefaultUserID, time.Now().Unix()); err != nil {
		t.Fatal(err)
	}
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO jellyfin_recommendation_attributions(
  event_id, recommendation_id, source_item_id, rank
) VALUES('progress-event', 'progress-rec', 'seed-a', 1)`); err != nil {
		t.Fatal(err)
	}

	before := time.Now().Unix()
	snapshot, err := store.RebuildRecommendationFeedback(ctx)
	if err != nil {
		t.Fatal(err)
	}
	after := time.Now().Unix()
	if snapshot.GeneratedAt < before || snapshot.GeneratedAt > after {
		t.Fatalf("generated_at = %d, want between %d and %d", snapshot.GeneratedAt, before, after)
	}

	wantItems := []FeedbackStats{
		{ItemID: "candidate-a", Impressions: 4, Clicks: 2, Score: 0.5},
		{ItemID: "candidate-b", Impressions: 2, Clicks: 0, Score: 0.25},
		{ItemID: "candidate-c", Impressions: 2, Clicks: 1, Score: 0.5},
	}
	if len(snapshot.Items) != len(wantItems) {
		t.Fatalf("items = %+v, want %+v", snapshot.Items, wantItems)
	}
	for i := range wantItems {
		if snapshot.Items[i].ItemID != wantItems[i].ItemID ||
			snapshot.Items[i].Impressions != wantItems[i].Impressions ||
			snapshot.Items[i].Clicks != wantItems[i].Clicks ||
			math.Abs(snapshot.Items[i].Score-wantItems[i].Score) > 1e-12 {
			t.Fatalf("item[%d] = %+v, want %+v", i, snapshot.Items[i], wantItems[i])
		}
	}

	wantSeeds := []SeedStats{
		{SourceItemID: "seed-a", Impressions: 6, Clicks: 3, CTR: 0.5},
		{SourceItemID: "seed-b", Impressions: 2, Clicks: 0, CTR: 0.25},
	}
	if len(snapshot.Seeds) != len(wantSeeds) {
		t.Fatalf("seeds = %+v, want %+v", snapshot.Seeds, wantSeeds)
	}
	for i := range wantSeeds {
		if snapshot.Seeds[i].SourceItemID != wantSeeds[i].SourceItemID ||
			snapshot.Seeds[i].Impressions != wantSeeds[i].Impressions ||
			snapshot.Seeds[i].Clicks != wantSeeds[i].Clicks ||
			math.Abs(snapshot.Seeds[i].CTR-wantSeeds[i].CTR) > 1e-12 {
			t.Fatalf("seed[%d] = %+v, want %+v", i, snapshot.Seeds[i], wantSeeds[i])
		}
	}

	acceptance, err := store.RecommendationAcceptance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(acceptance) != 3 || math.Abs(acceptance["candidate-a"]-0.5) > 1e-12 ||
		math.Abs(acceptance["candidate-b"]-0.25) > 1e-12 {
		t.Fatalf("acceptance = %+v", acceptance)
	}
}

func TestRecommendationFeedbackSeedCandidateIsolation(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	if err := store.RecordImpressions(ctx, "seed-a", []string{"item-a"}); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordImpressions(ctx, "seed-b", []string{"item-b"}); err != nil {
		t.Fatal(err)
	}
	if err := store.StartSession(ctx, Session{
		PlaySessionID:  "isolation-session",
		UserID:         DefaultUserID,
		ItemID:         "item-a",
		PlaylistItemID: "isolation-playlist",
		Recommendation: &model.Recommendation{
			ID: "isolation-rec", SourceItemID: "seed-a", ItemID: "item-a", Rank: 1,
		},
	}, nil); err != nil {
		t.Fatal(err)
	}

	snapshot, err := store.RebuildRecommendationFeedback(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Items) != 2 ||
		snapshot.Items[0] != (FeedbackStats{ItemID: "item-a", Impressions: 1, Clicks: 1, Score: 2.0 / 3.0}) ||
		snapshot.Items[1] != (FeedbackStats{ItemID: "item-b", Impressions: 1, Clicks: 0, Score: 1.0 / 3.0}) {
		t.Fatalf("items changed across candidate/seed boundaries: %+v", snapshot.Items)
	}
	if len(snapshot.Seeds) != 2 ||
		snapshot.Seeds[0] != (SeedStats{SourceItemID: "seed-a", Impressions: 1, Clicks: 1, CTR: 2.0 / 3.0}) ||
		snapshot.Seeds[1] != (SeedStats{SourceItemID: "seed-b", Impressions: 1, Clicks: 0, CTR: 1.0 / 3.0}) {
		t.Fatalf("seeds changed across candidate/seed boundaries: %+v", snapshot.Seeds)
	}
}

func TestRecommendationFeedbackEmptyAndLimitBounds(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	emptyRebuild, err := store.RebuildRecommendationFeedback(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if emptyRebuild.GeneratedAt == 0 || len(emptyRebuild.Items) != 0 || len(emptyRebuild.Seeds) != 0 {
		t.Fatalf("empty rebuild = %+v", emptyRebuild)
	}
	emptyAcceptance, err := store.RecommendationAcceptance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if emptyAcceptance == nil || len(emptyAcceptance) != 0 {
		t.Fatalf("empty acceptance = %+v", emptyAcceptance)
	}
	emptyFeedback, err := store.RecommendationFeedback(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if emptyFeedback.GeneratedAt != 0 || len(emptyFeedback.Items) != 0 || len(emptyFeedback.Seeds) != 0 {
		t.Fatalf("empty feedback = %+v", emptyFeedback)
	}

	for i := 0; i < 205; i++ {
		if err := store.RecordImpressions(ctx, fmt.Sprintf("seed-%03d", i), []string{fmt.Sprintf("item-%03d", i)}); err != nil {
			t.Fatal(err)
		}
	}
	rebuilt, err := store.RebuildRecommendationFeedback(ctx)
	if err != nil {
		t.Fatal(err)
	}
	acceptance, err := store.RecommendationAcceptance(ctx)
	if err != nil || len(acceptance) != 205 {
		t.Fatalf("acceptance size = %d, err=%v", len(acceptance), err)
	}
	if math.Abs(acceptance["item-000"]-1.0/3.0) > 1e-12 {
		t.Fatalf("empty-click score = %v", acceptance["item-000"])
	}

	tests := []struct {
		limit int
		want  int
	}{
		{limit: -1, want: 50},
		{limit: 0, want: 50},
		{limit: 1, want: 1},
		{limit: 50, want: 50},
		{limit: 200, want: 200},
		{limit: 201, want: 50},
	}
	for _, test := range tests {
		got, err := store.RecommendationFeedback(ctx, test.limit)
		if err != nil {
			t.Fatalf("limit %d: %v", test.limit, err)
		}
		if len(got.Items) != test.want || len(got.Seeds) != test.want {
			t.Fatalf("limit %d sizes = items:%d seeds:%d, want %d",
				test.limit, len(got.Items), len(got.Seeds), test.want)
		}
		if got.GeneratedAt != rebuilt.GeneratedAt {
			t.Fatalf("limit %d generated_at = %d, want %d", test.limit, got.GeneratedAt, rebuilt.GeneratedAt)
		}
	}
}

func TestRecommendationFeedbackClosedStoreErrors(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordImpressions(ctx, "seed", []string{"item"}); err == nil {
		t.Fatal("record impressions on closed store should fail")
	}
	if _, err := store.RebuildRecommendationFeedback(ctx); err == nil {
		t.Fatal("rebuild on closed store should fail")
	}
	if _, err := store.RecommendationAcceptance(ctx); err == nil {
		t.Fatal("acceptance on closed store should fail")
	}
	if _, err := store.RecommendationFeedback(ctx, 10); err == nil {
		t.Fatal("feedback on closed store should fail")
	}
	if err := store.RecordImpressions(ctx, "", nil); err != nil {
		t.Fatalf("no-op impressions on closed store: %v", err)
	}
}
