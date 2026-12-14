package userstore

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"vfast/internal/model"
)

func TestPlaybackWatchTimeUsesActiveProgress(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	now := time.Unix(1000, 0)
	store.playbackNow = func() time.Time { return now }
	session := Session{PlaySessionID: "session", UserID: DefaultUserID, ItemID: "movie"}
	position := int64(600) * ticksPerMillis * 1000
	if err := store.StartSession(ctx, session, &position); err != nil {
		t.Fatal(err)
	}
	expectTime := func(expected int64) {
		t.Helper()
		data, err := store.UserData(ctx, DefaultUserID, session.ItemID)
		if err != nil || data.WatchedMilliseconds != expected {
			t.Fatalf("watched milliseconds = %d, want %d, err = %v", data.WatchedMilliseconds, expected, err)
		}
	}
	expectTime(0)

	paused, playing := true, false
	for _, report := range []struct {
		name        string
		elapsed     time.Duration
		positionMS  int64
		paused      *bool
		wantTotalMS int64
	}{
		{"normal progress after resume", 2500 * time.Millisecond, 602500, nil, 2500},
		{"pause boundary", 1500 * time.Millisecond, 604000, &paused, 4000},
		{"paused", 10 * time.Second, 604000, &paused, 4000},
		{"resume boundary", 2 * time.Second, 605000, &playing, 4000},
		{"forward seek", time.Second, 800000, nil, 4000},
		{"backward seek", 2 * time.Second, 100000, nil, 4000},
		{"replay after seek", 4 * time.Second, 104000, nil, 8000},
		{"duplicate position", 2 * time.Second, 104000, nil, 8000},
		{"buffering during sample", 4 * time.Second, 106000, nil, 10000},
		{"long missing gap", 61 * time.Second, 167000, nil, 10000},
		{"nearby sample with jitter", 1500 * time.Millisecond, 169000, nil, 11500},
	} {
		now = now.Add(report.elapsed)
		position = report.positionMS * ticksPerMillis
		if err := store.UpdateSession(ctx, session.PlaySessionID, SessionProgress{PositionTicks: &position, Paused: report.paused}); err != nil {
			t.Fatalf("%s: %v", report.name, err)
		}
		data, err := store.UserData(ctx, DefaultUserID, session.ItemID)
		if err != nil || data.WatchedMilliseconds != report.wantTotalMS {
			t.Fatalf("%s: watched milliseconds = %d, want %d, err = %v", report.name, data.WatchedMilliseconds, report.wantTotalMS, err)
		}
	}

	now = now.Add(time.Second)
	if err := store.PingSession(ctx, session.PlaySessionID); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	position += 2000 * ticksPerMillis
	if err := store.StopSession(ctx, session.PlaySessionID, &position); err != nil {
		t.Fatal(err)
	}
	if err := store.StopSession(ctx, session.PlaySessionID, &position); err != nil {
		t.Fatal(err)
	}
	expectTime(13500)
	var samples int
	if err := store.db.QueryRow(`SELECT COUNT(*) FROM playback_watch_samples`).Scan(&samples); err != nil || samples != 0 {
		t.Fatalf("samples after stop = %d, err = %v", samples, err)
	}
}

func TestPlaybackWatchTimeSurvivesReopenAndUserDataWrites(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "users.db")
	store, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1000, 0)
	store.playbackNow = func() time.Time { return now }
	session := Session{PlaySessionID: "session", UserID: DefaultUserID, ItemID: "movie"}
	if err := store.StartSession(ctx, session, nil); err != nil {
		t.Fatal(err)
	}
	paused, playing := true, false
	for _, report := range []SessionProgress{
		{PositionTicks: new(int64(1000 * ticksPerMillis))},
		{Paused: &paused},
		{Paused: &playing},
		{PositionTicks: new(int64(4000 * ticksPerMillis))},
		{PositionTicks: new(int64(5000 * ticksPerMillis))},
	} {
		now = now.Add(time.Second)
		if err := store.UpdateSession(ctx, session.PlaySessionID, report); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.StopSession(ctx, session.PlaySessionID, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.PutUserData(ctx, model.UserData{UserID: DefaultUserID, ItemID: session.ItemID, PlayCount: 4}); err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	data, err := store.AllUserData(ctx, DefaultUserID)
	if err != nil || data[session.ItemID].WatchedMilliseconds != 1000 || data[session.ItemID].PlayCount != 4 {
		t.Fatalf("stored user data = %+v, err = %v", data, err)
	}
}

func TestPlaybackWatchTimeWriteFailureRollsBack(test *testing.T) {
	store := openTestStore(test)
	ctx := context.Background()
	now := time.Unix(1000, 0)
	store.playbackNow = func() time.Time { return now }
	session := Session{PlaySessionID: "session", UserID: DefaultUserID, ItemID: "movie"}
	position := int64(0)
	if _, err := store.db.Exec(`
CREATE TRIGGER reject_sample BEFORE INSERT ON playback_watch_samples WHEN NEW.observed_at_ms < 1005000
BEGIN SELECT RAISE(ABORT, 'sample rejected'); END;
CREATE TRIGGER reject_watch_time BEFORE INSERT ON playback_watch_intervals
BEGIN SELECT RAISE(ABORT, 'watch time rejected'); END;`); err != nil {
		test.Fatal(err)
	}
	if err := store.StartSession(ctx, session, &position); err == nil {
		test.Fatal("start succeeded while sample writes were rejected")
	}
	if _, err := store.Session(ctx, session.PlaySessionID); err != ErrNotFound {
		test.Fatalf("failed start left a session: %v", err)
	}
	now = now.Add(5 * time.Second)
	if err := store.StartSession(ctx, session, &position); err != nil {
		test.Fatal(err)
	}
	now = now.Add(5 * time.Second)
	position = 5000 * ticksPerMillis
	if err := store.UpdateSession(ctx, session.PlaySessionID, SessionProgress{PositionTicks: &position}); err == nil {
		test.Fatal("progress succeeded while watch time writes were rejected")
	}
	if err := store.StopSession(ctx, session.PlaySessionID, &position); err == nil {
		test.Fatal("stop succeeded while watch time writes were rejected")
	}
	active, err := store.Session(ctx, session.PlaySessionID)
	if err != nil || active.PositionTicks != 0 {
		test.Fatalf("failed reports changed the active session: %+v, err = %v", active, err)
	}
	data, err := store.UserData(ctx, DefaultUserID, session.ItemID)
	if err != nil || data.WatchedMilliseconds != 0 || data.PlayCount != 1 {
		test.Fatalf("failed reports changed user data: %+v, err = %v", data, err)
	}
	if _, err := store.db.Exec(`DROP TRIGGER reject_watch_time`); err != nil {
		test.Fatal(err)
	}
	if err := store.StopSession(ctx, session.PlaySessionID, &position); err != nil {
		test.Fatal(err)
	}
	data, err = store.UserData(ctx, DefaultUserID, session.ItemID)
	if err != nil || data.WatchedMilliseconds != 5000 {
		test.Fatalf("retried stop did not record original interval: %+v, err = %v", data, err)
	}
}

func TestWatchTotalsUserTotalsAndIntervalsQueries(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	otherUserID := "second-viewer"
	now := time.Unix(2000, 0)
	store.playbackNow = func() time.Time { return now }

	recordSession := func(id, userID, itemID string, dur time.Duration) {
		t.Helper()
		pos := int64(0)
		if err := store.StartSession(ctx, Session{
			PlaySessionID: id, UserID: userID, ItemID: itemID,
			Client: "TestClient", DeviceID: "dev-" + userID, PlayMethod: "DirectPlay",
		}, &pos); err != nil {
			t.Fatal(err)
		}
		now = now.Add(dur)
		endPos := int64(dur / time.Millisecond * ticksPerMillis)
		if err := store.StopSession(ctx, id, &endPos); err != nil {
			t.Fatal(err)
		}
	}

	recordSession("s-def-1", DefaultUserID, "item-a", 3*time.Second)
	recordSession("s-def-2", DefaultUserID, "item-b", 4*time.Second)
	recordSession("s-oth-1", otherUserID, "item-a", 5*time.Second)

	allTotals, err := store.WatchTotals(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if allTotals["item-a"] != 8000 || allTotals["item-b"] != 4000 {
		t.Fatalf("all WatchTotals = %+v", allTotals)
	}
	userTotals, err := store.WatchTotals(ctx, DefaultUserID)
	if err != nil {
		t.Fatal(err)
	}
	if userTotals["item-a"] != 3000 || userTotals["item-b"] != 4000 {
		t.Fatalf("default user WatchTotals = %+v", userTotals)
	}
	emptyTotals, err := store.WatchTotals(ctx, "no-such-user")
	if err != nil || len(emptyTotals) != 0 {
		t.Fatalf("unknown WatchTotals = %+v, err=%v", emptyTotals, err)
	}

	allUserTotals, err := store.WatchUserTotals(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if allUserTotals[DefaultUserID] != 7000 || allUserTotals[otherUserID] != 5000 {
		t.Fatalf("all WatchUserTotals = %+v", allUserTotals)
	}
	singleUserTotals, err := store.WatchUserTotals(ctx, otherUserID)
	if err != nil {
		t.Fatal(err)
	}
	if len(singleUserTotals) != 1 || singleUserTotals[otherUserID] != 5000 {
		t.Fatalf("other WatchUserTotals = %+v", singleUserTotals)
	}

	rows, total, err := store.WatchIntervals(ctx, DefaultUserID, "item-a", 0, -5)
	if err != nil || total != 1 || len(rows) != 1 {
		t.Fatalf("filtered WatchIntervals = %d %+v err=%v", total, rows, err)
	}
	if rows[0].PlaySessionID != "s-def-1" || rows[0].WatchedMilliseconds != 3000 {
		t.Fatalf("unexpected WatchInterval row = %+v", rows[0])
	}
	page1, totalAll, err := store.WatchIntervals(ctx, "", "", 2, 0)
	if err != nil || totalAll != 3 || len(page1) != 2 {
		t.Fatalf("page1 WatchIntervals = total=%d len=%d err=%v", totalAll, len(page1), err)
	}
	page2, totalPage2, err := store.WatchIntervals(ctx, "", "", 2, 2)
	if err != nil || totalPage2 != 3 || len(page2) != 1 {
		t.Fatalf("page2 WatchIntervals = total=%d len=%d err=%v", totalPage2, len(page2), err)
	}

	_ = store.Close()
	if _, err := store.WatchTotals(ctx, ""); err == nil {
		t.Fatal("expected WatchTotals error on closed store")
	}
	if _, err := store.WatchUserTotals(ctx, ""); err == nil {
		t.Fatal("expected WatchUserTotals error on closed store")
	}
	if _, _, err := store.WatchIntervals(ctx, "", "", 10, 0); err == nil {
		t.Fatal("expected WatchIntervals error on closed store")
	}
	if _, err := store.ItemPlaybackSummaries(ctx, ""); err == nil {
		t.Fatal("expected ItemPlaybackSummaries error on closed store")
	}
}

func TestItemPlaybackSummaries(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	empty, err := store.ItemPlaybackSummaries(ctx, "")
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty ItemPlaybackSummaries = %+v, err=%v", empty, err)
	}

	if err := store.PutUserData(ctx, model.UserData{
		UserID:         DefaultUserID,
		ItemID:         "item-1",
		PlayCount:      3,
		Played:         true,
		IsFavorite:     false,
		LastPlayedDate: "2026-01-10T10:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutUserData(ctx, model.UserData{
		UserID:         "viewer-2",
		ItemID:         "item-1",
		PlayCount:      4,
		Played:         false,
		IsFavorite:     true,
		LastPlayedDate: "2026-02-15T12:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.PutUserData(ctx, model.UserData{
		UserID:         DefaultUserID,
		ItemID:         "person-1",
		IsFavorite:     true,
		LastPlayedDate: "",
	}); err != nil {
		t.Fatal(err)
	}

	all, err := store.ItemPlaybackSummaries(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("all summaries len = %d, want 2: %+v", len(all), all)
	}
	item1 := all["item-1"]
	if item1.PlayCount != 7 || !item1.Played || !item1.IsFavorite || item1.LastPlayedDate != "2026-02-15T12:00:00Z" {
		t.Fatalf("all item-1 = %+v", item1)
	}
	if !all["person-1"].IsFavorite || all["person-1"].PlayCount != 0 {
		t.Fatalf("all person-1 = %+v", all["person-1"])
	}

	single, err := store.ItemPlaybackSummaries(ctx, DefaultUserID)
	if err != nil {
		t.Fatal(err)
	}
	if single["item-1"].PlayCount != 3 || !single["item-1"].Played || single["item-1"].IsFavorite ||
		single["item-1"].LastPlayedDate != "2026-01-10T10:00:00Z" {
		t.Fatalf("single item-1 = %+v", single["item-1"])
	}
	other, err := store.ItemPlaybackSummaries(ctx, "viewer-2")
	if err != nil {
		t.Fatal(err)
	}
	if len(other) != 1 || other["item-1"].PlayCount != 4 || other["item-1"].Played || !other["item-1"].IsFavorite {
		t.Fatalf("viewer-2 summaries = %+v", other)
	}
}
