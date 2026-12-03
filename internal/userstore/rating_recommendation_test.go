package userstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vfast/internal/model"
)

func TestRatingMigrationPreservesLegacyUserData(t *testing.T) {
	ctx := context.Background()
	database := filepath.Join(t.TempDir(), "users.db")
	legacy, err := sql.Open("sqlite", database)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := legacy.Exec(`
CREATE TABLE jellyfin_user_data (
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
INSERT INTO jellyfin_user_data VALUES(
  'legacy-user', 'legacy-item', 123, 4, 1, 1, '2025-01-02T03:04:05Z', 456
)`); err != nil {
		legacy.Close()
		t.Fatal(err)
	}
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	store, err := Open(database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatalf("repeat migration: %v", err)
	}
	value, err := store.UserData(ctx, "legacy-user", "legacy-item")
	if err != nil {
		t.Fatal(err)
	}
	if value.PlaybackPositionTicks != 123 || value.PlayCount != 4 || !value.Played ||
		!value.IsFavorite || value.LastPlayedDate != "2025-01-02T03:04:05Z" ||
		value.UpdatedAt != 456 || value.Rating != nil {
		t.Fatalf("legacy row after migration = %+v", value)
	}

	rating := 4.5
	value, err = store.ApplyUserDataPatch(ctx, "legacy-user", "legacy-item", UserDataPatch{
		RatingSet: true, Rating: &rating,
	})
	if err != nil {
		t.Fatal(err)
	}
	if value.Rating == nil || *value.Rating != 4.5 || value.PlayCount != 4 || !value.IsFavorite {
		t.Fatalf("rating after migration = %+v", value)
	}
}

func TestUserDataRatingPatchAndReadPaths(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	position := int64(123)
	playCount := 2
	favorite := true
	rating := 1.5
	value, err := store.ApplyUserDataPatch(ctx, DefaultUserID, "item", UserDataPatch{
		PlaybackPositionTicks: &position,
		PlayCount:             &playCount,
		IsFavorite:            &favorite,
		RatingSet:             true,
		Rating:                &rating,
	})
	if err != nil {
		t.Fatal(err)
	}
	if value.Rating == nil || *value.Rating != 1.5 {
		t.Fatalf("patched rating = %+v", value)
	}

	all, err := store.AllUserData(ctx, DefaultUserID)
	if err != nil || all["item"].Rating == nil || *all["item"].Rating != 1.5 {
		t.Fatalf("all user data rating = %+v %v", all, err)
	}
	resume, err := store.Resume(ctx, DefaultUserID, 10)
	if err != nil || len(resume) != 1 || resume[0].Rating == nil || *resume[0].Rating != 1.5 {
		t.Fatalf("resume rating = %+v %v", resume, err)
	}

	updated := 4.0
	value, err = store.ApplyUserDataPatch(ctx, DefaultUserID, "item", UserDataPatch{
		RatingSet: true, Rating: &updated,
	})
	if err != nil {
		t.Fatal(err)
	}
	if value.Rating == nil || *value.Rating != 4 || value.PlaybackPositionTicks != position ||
		value.PlayCount != playCount || !value.IsFavorite {
		t.Fatalf("rating-only patch changed other fields = %+v", value)
	}

	position = 456
	value, err = store.ApplyUserDataPatch(ctx, DefaultUserID, "item", UserDataPatch{
		PlaybackPositionTicks: &position,
	})
	if err != nil {
		t.Fatal(err)
	}
	if value.Rating == nil || *value.Rating != 4 || value.PlaybackPositionTicks != position {
		t.Fatalf("progress patch changed rating = %+v", value)
	}

	value, err = store.ApplyUserDataPatch(ctx, DefaultUserID, "item", UserDataPatch{RatingSet: true})
	if err != nil {
		t.Fatal(err)
	}
	if value.Rating != nil || value.PlaybackPositionTicks != position ||
		value.PlayCount != playCount || !value.IsFavorite {
		t.Fatalf("rating clear changed other fields = %+v", value)
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(encoded), `"rating"`) {
		t.Fatalf("unrated user data serialized rating: %s", encoded)
	}

	rating = 2.5
	if _, err := store.ApplyUserDataPatch(ctx, DefaultUserID, "item", UserDataPatch{
		RatingSet: true, Rating: &rating,
	}); err != nil {
		t.Fatal(err)
	}
	value, err = store.UserData(ctx, DefaultUserID, "item")
	if err != nil {
		t.Fatal(err)
	}
	encoded, err = json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"rating":2.5`) {
		t.Fatalf("rated user data omitted rating: %s", encoded)
	}
}

func TestUserDataRatingValidation(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	for _, valid := range []float64{1, 1.5, 4.5, 5} {
		rating := valid
		if _, err := store.ApplyUserDataPatch(ctx, DefaultUserID, "item", UserDataPatch{
			RatingSet: true, Rating: &rating,
		}); err != nil {
			t.Fatalf("valid rating %.1f: %v", valid, err)
		}
		value, err := store.UserData(ctx, DefaultUserID, "item")
		if err != nil || value.Rating == nil || *value.Rating != valid {
			t.Fatalf("round trip rating %.1f = %+v %v", valid, value, err)
		}
	}
	for _, invalid := range []float64{0.5, 5.5, 4.3, math.NaN(), math.Inf(1)} {
		rating := invalid
		if _, err := store.ApplyUserDataPatch(ctx, DefaultUserID, "item", UserDataPatch{
			RatingSet: true, Rating: &rating,
		}); err == nil {
			t.Fatalf("invalid rating %v was accepted", invalid)
		}
	}
	value, err := store.UserData(ctx, DefaultUserID, "item")
	if err != nil || value.Rating == nil || *value.Rating != 5 {
		t.Fatalf("invalid ratings changed stored rating = %+v %v", value, err)
	}
}

func TestRatingSurvivesPlaybackHistoryAndFavoriteUpdates(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	rating := 3.5
	if _, err := store.ApplyUserDataPatch(ctx, DefaultUserID, "item", UserDataPatch{
		RatingSet: true, Rating: &rating,
	}); err != nil {
		t.Fatal(err)
	}
	checkRating := func(want float64) {
		t.Helper()
		value, err := store.UserData(ctx, DefaultUserID, "item")
		if err != nil || value.Rating == nil || *value.Rating != want {
			t.Fatalf("rating = %+v %v, want %.1f", value, err, want)
		}
	}
	if err := store.SetFavorite(ctx, DefaultUserID, "item", true); err != nil {
		t.Fatal(err)
	}
	checkRating(3.5)
	if _, err := store.SetPlayed(ctx, DefaultUserID, "item", true); err != nil {
		t.Fatal(err)
	}
	checkRating(3.5)
	position := int64(45)
	if _, err := store.PutUserDataPatch(ctx, DefaultUserID, "item", model.UserData{
		PlaybackPositionTicks: position,
	}, true, false, false, false); err != nil {
		t.Fatal(err)
	}
	checkRating(3.5)

	if _, err := store.ImportHistory(ctx, []HistoryImport{{
		User: HistoryUser{ID: DefaultUserID, Name: DefaultUserName},
		Items: []model.UserData{{
			ItemID: "item", PlayCount: 7, Played: true, IsFavorite: true,
		}},
	}}, HistoryAll); err != nil {
		t.Fatal(err)
	}
	checkRating(3.5)

	session := Session{
		PlaySessionID: "rating-session", UserID: DefaultUserID, ItemID: "item",
		PlaylistItemID: "rating-playlist",
	}
	if err := store.StartSession(ctx, session, nil); err != nil {
		t.Fatal(err)
	}
	checkRating(3.5)
	next := int64(90)
	if err := store.UpdateSession(ctx, session.PlaySessionID, SessionProgress{PositionTicks: &next}); err != nil {
		t.Fatal(err)
	}
	checkRating(3.5)
	if err := store.StopSession(ctx, session.PlaySessionID, &next); err != nil {
		t.Fatal(err)
	}
	checkRating(3.5)
}

func TestRecommendationAttributionIsDurableAndFirstStartWins(t *testing.T) {
	ctx := context.Background()
	database := filepath.Join(t.TempDir(), "users.db")
	store, err := Open(database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	startedAt := time.Unix(1_700_000_000, 0)
	store.playbackNow = func() time.Time { return startedAt }
	first := model.Recommendation{
		ID: "recommendation-1", SourceItemID: "source-1", ItemID: "target", Rank: 2,
	}
	session := Session{
		PlaySessionID: "recommendation-session", UserID: DefaultUserID, ItemID: "target",
		DeviceID: "device", Client: "client", PlaylistItemID: "playlist-1",
		Recommendation: &first,
	}
	if err := store.StartSession(ctx, session, nil); err != nil {
		t.Fatal(err)
	}
	second := model.Recommendation{
		ID: "recommendation-2", SourceItemID: "source-2", ItemID: "target", Rank: 9,
	}
	session.Recommendation = &second
	if err := store.StartSession(ctx, session, nil); err != nil {
		t.Fatal(err)
	}

	var recommendationID, sourceItemID, userID, itemID, playSessionID, kind string
	var rank int
	var eventAt int64
	err = store.db.QueryRowContext(ctx, `
SELECT a.recommendation_id, a.source_item_id, a.rank,
       e.user_id, e.item_id, e.play_session_id, e.at, e.kind
FROM jellyfin_recommendation_attributions a
JOIN jellyfin_playback_events e ON e.event_id = a.event_id
WHERE e.item_id = ?`, "target").Scan(
		&recommendationID, &sourceItemID, &rank, &userID, &itemID, &playSessionID, &eventAt, &kind)
	if err != nil {
		t.Fatal(err)
	}
	if recommendationID != first.ID || sourceItemID != first.SourceItemID || rank != first.Rank ||
		userID != DefaultUserID || itemID != session.ItemID ||
		playSessionID != session.PlaySessionID || eventAt != startedAt.Unix() || kind != "start" {
		t.Fatalf("attribution = %q %q %d %q %q %q %d %q", recommendationID, sourceItemID,
			rank, userID, itemID, playSessionID, eventAt, kind)
	}
	value, err := store.UserData(ctx, DefaultUserID, session.ItemID)
	if err != nil || value.PlayCount != 1 {
		t.Fatalf("play count after retry = %+v %v", value, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(database)
	if err != nil {
		t.Fatal(err)
	}
	var attributionCount int
	if err := store.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM jellyfin_recommendation_attributions`).Scan(&attributionCount); err != nil {
		t.Fatal(err)
	}
	if attributionCount != 1 {
		t.Fatalf("attribution count after reopen = %d", attributionCount)
	}

	noRecommendation := Session{
		PlaySessionID: "no-recommendation-session", UserID: DefaultUserID, ItemID: "plain",
		PlaylistItemID: "playlist-2",
	}
	if err := store.StartSession(ctx, noRecommendation, nil); err != nil {
		t.Fatal(err)
	}
	retry := model.Recommendation{ID: "late", SourceItemID: "source", ItemID: "plain", Rank: 1}
	noRecommendation.Recommendation = &retry
	if err := store.StartSession(ctx, noRecommendation, nil); err != nil {
		t.Fatal(err)
	}
	var lateAttributions int
	if err := store.db.QueryRowContext(ctx, `
SELECT COUNT(*) FROM jellyfin_recommendation_attributions a
JOIN jellyfin_playback_events e ON e.event_id = a.event_id
WHERE e.item_id = 'plain'`).Scan(&lateAttributions); err != nil {
		t.Fatal(err)
	}
	if lateAttributions != 0 {
		t.Fatalf("retry added attribution to an earlier start: %d", lateAttributions)
	}
}

func TestRecommendationAttributionFailureRollsBackStart(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	if _, err := store.db.ExecContext(ctx, `
CREATE TRIGGER deny_recommendation_attribution
BEFORE INSERT ON jellyfin_recommendation_attributions
BEGIN SELECT RAISE(ABORT, 'denied'); END`); err != nil {
		t.Fatal(err)
	}
	recommendation := model.Recommendation{
		ID: "denied", SourceItemID: "source", ItemID: "target", Rank: 1,
	}
	err := store.StartSession(ctx, Session{
		PlaySessionID: "denied-session", UserID: DefaultUserID, ItemID: "target",
		PlaylistItemID: "denied-playlist", Recommendation: &recommendation,
	}, nil)
	if err == nil {
		t.Fatal("recommendation attribution failure was ignored")
	}
	if value, err := store.UserData(ctx, DefaultUserID, "target"); err != nil || value.PlayCount != 0 {
		t.Fatalf("failed start changed user data = %+v %v", value, err)
	}
	var sessions, events, attributions int
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jellyfin_playback_sessions`).Scan(&sessions); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jellyfin_playback_events`).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM jellyfin_recommendation_attributions`).Scan(&attributions); err != nil {
		t.Fatal(err)
	}
	if sessions != 0 || events != 0 || attributions != 0 {
		t.Fatalf("failed start left rows: sessions=%d events=%d attributions=%d", sessions, events, attributions)
	}
}

func TestRecommendationAttributionsListingAndIsolation(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	otherUserID := "other-viewer"

	empty, err := store.RecommendationAttributions(ctx, "", 10)
	if err != nil || len(empty) != 0 {
		t.Fatalf("initial attributions = %+v, err=%v", empty, err)
	}

	start := time.Unix(1_760_000_000, 0)
	store.playbackNow = func() time.Time { return start }
	if err := store.StartSession(ctx, Session{
		PlaySessionID: "rec-1", UserID: DefaultUserID, ItemID: "target-1", PlaylistItemID: "pl-1",
		Recommendation: &model.Recommendation{ID: "r1", SourceItemID: "seed-1", ItemID: "target-1", Rank: 2},
	}, nil); err != nil {
		t.Fatal(err)
	}
	start = start.Add(10 * time.Second)
	if err := store.StartSession(ctx, Session{
		PlaySessionID: "rec-2", UserID: DefaultUserID, ItemID: "target-2", PlaylistItemID: "pl-2",
		Recommendation: &model.Recommendation{ID: "r2", SourceItemID: "seed-2", ItemID: "target-2", Rank: 1},
	}, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.StartSession(ctx, Session{
		PlaySessionID: "rec-other", UserID: otherUserID, ItemID: "target-3", PlaylistItemID: "pl-3",
		Recommendation: &model.Recommendation{ID: "r3", SourceItemID: "seed-3", ItemID: "target-3", Rank: 4},
	}, nil); err != nil {
		t.Fatal(err)
	}

	got, err := store.RecommendationAttributions(ctx, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].RecommendationID != "r2" || got[1].RecommendationID != "r1" {
		t.Fatalf("default user attributions = %+v", got)
	}
	limited, err := store.RecommendationAttributions(ctx, DefaultUserID, 1)
	if err != nil || len(limited) != 1 || limited[0].PlaySessionID != "rec-2" {
		t.Fatalf("limited attributions = %+v, err=%v", limited, err)
	}
	otherGot, err := store.RecommendationAttributions(ctx, otherUserID, 10)
	if err != nil || len(otherGot) != 1 || otherGot[0].RecommendationID != "r3" {
		t.Fatalf("other user attributions = %+v, err=%v", otherGot, err)
	}

	rating := 4.5
	if _, err := store.ApplyUserDataPatch(ctx, DefaultUserID, "target-2", UserDataPatch{RatingSet: true, Rating: &rating}); err != nil {
		t.Fatal(err)
	}
	joined, err := store.RecommendationAttributionsWithUserData(ctx, "", 0)
	if err != nil || len(joined) != 2 {
		t.Fatalf("joined attributions = %+v, err=%v", joined, err)
	}
	if joined[0].RecommendationID != "r2" || joined[0].UserData.Rating == nil || *joined[0].UserData.Rating != 4.5 {
		t.Fatalf("joined[0] = %+v", joined[0])
	}
	if joined[1].RecommendationID != "r1" || joined[1].UserData.Rating != nil {
		t.Fatalf("joined[1] = %+v", joined[1])
	}

	limitedJoined, err := store.RecommendationAttributionsWithUserData(ctx, DefaultUserID, 1)
	if err != nil || len(limitedJoined) != 1 || limitedJoined[0].RecommendationID != "r2" {
		t.Fatalf("limited joined = %+v, err=%v", limitedJoined, err)
	}
	if (&Store{db: store.db}).reader() != store.db {
		t.Fatal("nil readDB should fall back to primary db")
	}

	memStore, err := Open(":memory:")
	if err != nil {
		t.Fatalf("Open(:memory:) failed: %v", err)
	}
	if memStore.reader() != memStore.db {
		t.Fatal(":memory: store should share primary db as reader")
	}
	_ = memStore.Close()
	var nilStore *Store
	if err := nilStore.Close(); err != nil {
		t.Fatalf("nil Close failed: %v", err)
	}

	_ = store.Close()
	if _, err := store.RecommendationAttributions(ctx, DefaultUserID, 10); err == nil {
		t.Fatal("expected error querying closed store")
	}
	if _, err := store.RecommendationAttributionsWithUserData(ctx, DefaultUserID, 10); err == nil {
		t.Fatal("expected joined error querying closed store")
	}
}
