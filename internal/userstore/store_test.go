package userstore

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"vfast/internal/model"
)

func openTestStore(t *testing.T) *Store {
	t.Helper()
	store, err := Open(filepath.Join(t.TempDir(), "users.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	return store
}

func TestDefaultUserAndTokens(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	users, err := store.Users(ctx)
	if err != nil || len(users) != 1 || users[0].ID != DefaultUserID {
		t.Fatalf("users = %+v err=%v", users, err)
	}
	if _, err := store.Authenticate(ctx, DefaultUserName, "wrong"); err != ErrNotFound {
		t.Fatalf("bad password err = %v", err)
	}
	user, err := store.Authenticate(ctx, "VFAST", "")
	if err != nil || user.ID != DefaultUserID {
		t.Fatalf("auth = %+v err=%v", user, err)
	}
	token, err := store.IssueToken(ctx, user.ID)
	if err != nil || len(token) != 64 {
		t.Fatalf("token = %q err=%v", token, err)
	}
	validated, err := store.ValidateToken(ctx, token)
	if err != nil || validated.ID != DefaultUserID {
		t.Fatalf("validate = %+v err=%v", validated, err)
	}
	if _, err := store.ValidateToken(ctx, "missing"); err != ErrNotFound {
		t.Fatalf("missing token err = %v", err)
	}
	if _, err := store.ValidateToken(ctx, "  "); err != ErrNotFound {
		t.Fatalf("empty token err = %v", err)
	}
	if _, err := store.User(ctx, "missing"); err != ErrNotFound {
		t.Fatalf("missing user err = %v", err)
	}
}

func TestUserDataByItemIDs(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	for _, value := range []model.UserData{
		{UserID: DefaultUserID, ItemID: "a", PlayCount: 1, IsFavorite: true},
		{UserID: DefaultUserID, ItemID: "b", Played: true, PlaybackPositionTicks: 10},
		{UserID: DefaultUserID, ItemID: "c", PlayCount: 3},
		{UserID: "other", ItemID: "a", PlayCount: 9},
	} {
		if err := store.PutUserData(ctx, value); err != nil {
			t.Fatal(err)
		}
	}

	empty, err := store.UserDataByItemIDs(ctx, DefaultUserID, nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("empty batch = %+v err=%v", empty, err)
	}
	got, err := store.UserDataByItemIDs(ctx, DefaultUserID, []string{"a", "c", "missing", "a", ""})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got["a"].PlayCount != 1 || !got["a"].IsFavorite || got["c"].PlayCount != 3 {
		t.Fatalf("subset = %+v", got)
	}
	if _, ok := got["b"]; ok {
		t.Fatalf("unrequested item leaked: %+v", got)
	}

	bulkIDs := make([]string, 0, userDataQueryChunk*2+3)
	for index := 0; index < userDataQueryChunk*2+3; index++ {
		bulkIDs = append(bulkIDs, fmt.Sprintf("bulk-%04d", index))
	}
	for _, itemID := range []string{"bulk-0000", "bulk-0399"} {
		if err := store.PutUserData(ctx, model.UserData{UserID: DefaultUserID, ItemID: itemID, PlayCount: 7}); err != nil {
			t.Fatal(err)
		}
	}
	bulk, err := store.UserDataByItemIDs(ctx, DefaultUserID, bulkIDs)
	if err != nil || len(bulk) != 2 || bulk["bulk-0000"].PlayCount != 7 || bulk["bulk-0399"].PlayCount != 7 {
		t.Fatalf("chunked batch len=%d err=%v", len(bulk), err)
	}

	closed := openTestStore(t)
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := closed.UserDataByItemIDs(ctx, DefaultUserID, []string{"a"}); err == nil {
		t.Fatal("closed store batch should fail")
	}
}

func TestUserFlags(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	for _, value := range []model.UserData{
		{UserID: DefaultUserID, ItemID: "favorite", IsFavorite: true},
		{UserID: DefaultUserID, ItemID: "played", Played: true},
		{UserID: DefaultUserID, ItemID: "played-at", LastPlayedDate: "2026-01-01T00:00:00Z"},
		{UserID: DefaultUserID, ItemID: "plain", PlayCount: 2},
		{UserID: "other", ItemID: "favorite", IsFavorite: true},
	} {
		if err := store.PutUserData(ctx, value); err != nil {
			t.Fatal(err)
		}
	}
	flags, err := store.UserFlags(ctx, DefaultUserID)
	if err != nil {
		t.Fatal(err)
	}
	if len(flags) != 3 || !flags["favorite"].IsFavorite || !flags["played"].Played ||
		flags["played-at"].LastPlayedDate == "" {
		t.Fatalf("flags = %+v", flags)
	}
	if _, exists := flags["plain"]; exists {
		t.Fatalf("plain row should be omitted: %+v", flags)
	}
}

func TestUserDataFavoritesPlayedAndResume(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	if value, err := store.UserData(ctx, DefaultUserID, "item"); err != nil || value.PlayCount != 0 || value.IsFavorite {
		t.Fatalf("zero user data = %+v err=%v", value, err)
	}
	value, err := store.PutUserDataPatch(ctx, DefaultUserID, "item", model.UserData{
		PlaybackPositionTicks: 123, PlayCount: 2, IsFavorite: true,
		LastPlayedDate: "2026-01-01T00:00:00Z",
	}, true, false, true, true)
	if err != nil {
		t.Fatal(err)
	}
	if value.PlaybackPositionTicks != 123 || value.PlayCount != 2 || !value.IsFavorite {
		t.Fatalf("patch = %+v", value)
	}
	if err := store.SetFavorite(ctx, DefaultUserID, "item", false); err != nil {
		t.Fatal(err)
	}
	value, _ = store.UserData(ctx, DefaultUserID, "item")
	if value.IsFavorite {
		t.Fatal("favorite should be false")
	}
	value, err = store.SetPlayed(ctx, DefaultUserID, "item", true)
	if err != nil || !value.Played || value.PlaybackPositionTicks != 0 {
		t.Fatalf("played = %+v err=%v", value, err)
	}
	if _, err := store.PutUserDataPatch(ctx, DefaultUserID, "item", model.UserData{PlayCount: -1}, false, false, false, true); err != nil {
		t.Fatal(err)
	}
	value, _ = store.UserData(ctx, DefaultUserID, "item")
	if value.PlayCount != 0 {
		t.Fatalf("negative count not clamped: %+v", value)
	}
	if _, err := store.PutUserDataPatch(ctx, DefaultUserID, "item",
		model.UserData{Played: false}, false, true, false, false); err != nil {
		t.Fatal(err)
	}
	value, _ = store.UserData(ctx, DefaultUserID, "item")
	if value.Played {
		t.Fatalf("played=false patch left watched state: %+v", value)
	}
	value, err = store.PutUserDataPatch(ctx, DefaultUserID, "item",
		model.UserData{Played: true, PlaybackPositionTicks: 99}, true, true, false, false)
	if err != nil || !value.Played || value.PlaybackPositionTicks != 0 {
		t.Fatalf("played=true patch = %+v err=%v", value, err)
	}
	if err := store.PutUserData(ctx, model.UserData{}); err == nil {
		t.Fatal("empty user data should fail")
	}
	if _, err := store.PutUserDataPatch(ctx, DefaultUserID, "resume", model.UserData{PlaybackPositionTicks: 55}, true, false, false, false); err != nil {
		t.Fatal(err)
	}
	if resume, err := store.Resume(ctx, DefaultUserID, 0); err != nil || len(resume) != 1 {
		t.Fatalf("default resume limit = %+v err=%v", resume, err)
	}
	resume, err := store.Resume(ctx, DefaultUserID, 10)
	if err != nil || len(resume) != 1 || resume[0].ItemID != "resume" {
		t.Fatalf("resume = %+v err=%v", resume, err)
	}
	all, err := store.AllUserData(ctx, DefaultUserID)
	if err != nil || len(all) != 2 {
		t.Fatalf("all = %+v err=%v", all, err)
	}
	stats, err := store.Stats(ctx)
	if err != nil || stats.Users != 1 || stats.Resume != 1 {
		t.Fatalf("stats = %+v err=%v", stats, err)
	}
}

func TestVisitResumeStreamsPastBatchBoundary(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 600; i++ {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO jellyfin_user_data(user_id, item_id, playback_position_ticks, updated_at)
VALUES(?, ?, 1, ?)`, DefaultUserID, fmt.Sprintf("missing-%03d", i), 2_000-i); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO jellyfin_user_data(user_id, item_id, playback_position_ticks, updated_at)
VALUES(?, 'valid-tail', 1, 1)`, DefaultUserID); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	var seen []string
	if err := store.VisitResume(ctx, DefaultUserID, func(value model.UserData) (bool, error) {
		seen = append(seen, value.ItemID)
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 601 || seen[len(seen)-1] != "valid-tail" {
		t.Fatalf("streamed resume = %d items, last=%q", len(seen), seen[len(seen)-1])
	}

	seen = nil
	if err := store.VisitResume(ctx, DefaultUserID, func(value model.UserData) (bool, error) {
		seen = append(seen, value.ItemID)
		return false, nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 {
		t.Fatalf("early stop returned %d items", len(seen))
	}
}

func TestVisitResumeExcludesPlayedWithResidualPosition(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	if err := store.PutUserData(ctx, model.UserData{
		UserID: DefaultUserID, ItemID: "unfinished",
		PlaybackPositionTicks: 42, UpdatedAt: 10,
	}); err != nil {
		t.Fatal(err)
	}
	// 历史同步可能导入 played=true 但仍有播放位置的记录；已看完不属于续播。
	if err := store.PutUserData(ctx, model.UserData{
		UserID: DefaultUserID, ItemID: "finished",
		PlaybackPositionTicks: 80, Played: true, UpdatedAt: 20,
	}); err != nil {
		t.Fatal(err)
	}

	var seen []string
	if err := store.VisitResume(ctx, DefaultUserID, func(value model.UserData) (bool, error) {
		seen = append(seen, value.ItemID)
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	if len(seen) != 1 || seen[0] != "unfinished" {
		t.Fatalf("resume = %v, want only unfinished", seen)
	}
	if resume, err := store.Resume(ctx, DefaultUserID, 10); err != nil ||
		len(resume) != 1 || resume[0].ItemID != "unfinished" {
		t.Fatalf("resume = %+v err=%v", resume, err)
	}
}

func TestPlaybackSessionsAndCountIdempotence(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	session := Session{
		PlaySessionID: "ps1", UserID: DefaultUserID, ItemID: "item",
		DeviceID: "dev", Client: "AVScrape", PlaylistItemID: "playlist-1",
		PositionTicks: 10, PlayMethod: "DirectPlay",
	}
	if err := store.StartSession(ctx, session, &session.PositionTicks); err != nil {
		t.Fatal(err)
	}
	if err := store.StartSession(ctx, session, &session.PositionTicks); err != nil {
		t.Fatal(err)
	}
	data, _ := store.UserData(ctx, DefaultUserID, "item")
	if data.PlayCount != 1 {
		t.Fatalf("play count = %d", data.PlayCount)
	}
	position := int64(50)
	if err := store.UpdateSession(ctx, "ps1", SessionProgress{PositionTicks: &position}); err != nil {
		t.Fatal(err)
	}
	position = 60
	if err := store.UpdateSession(ctx, "ps1", SessionProgress{PositionTicks: &position}); err != nil {
		t.Fatalf("same-second update session failed: %v", err)
	}
	active, err := store.Session(ctx, "ps1")
	if err != nil || active.PositionTicks != 60 {
		t.Fatalf("session = %+v err=%v", active, err)
	}
	if err := store.PingSession(ctx, "ps1"); err != nil {
		t.Fatal(err)
	}
	sessions, err := store.Sessions(ctx, "dev", DefaultUserID)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("sessions = %+v err=%v", sessions, err)
	}
	if err := store.UpdateSession(ctx, "missing", SessionProgress{}); err != ErrNotFound {
		t.Fatalf("missing update err = %v", err)
	}
	if err := store.PingSession(ctx, "missing"); err != ErrNotFound {
		t.Fatalf("missing ping err = %v", err)
	}
	if uid, itemID, ok := (*Store)(nil).SessionTarget(ctx, "", "ps1"); ok || uid != "" || itemID != "" {
		t.Fatalf("nil store SessionTarget = (%q, %q, %v)", uid, itemID, ok)
	}
	if _, _, ok := store.SessionTarget(ctx, "", ""); ok {
		t.Fatal("empty playSessionID SessionTarget should return false")
	}
	if uid, itemID, ok := store.SessionTarget(ctx, "", "ps1"); !ok || uid != DefaultUserID || itemID != "item" {
		t.Fatalf("wildcard SessionTarget = (%q, %q, %v)", uid, itemID, ok)
	}
	if uid, itemID, ok := store.SessionTarget(ctx, DefaultUserID, "ps1"); !ok || uid != DefaultUserID || itemID != "item" {
		t.Fatalf("user-scoped SessionTarget = (%q, %q, %v)", uid, itemID, ok)
	}
	if _, _, ok := store.SessionTarget(ctx, "other-user", "ps1"); ok {
		t.Fatal("wrong-user SessionTarget should return false")
	}
	position = 70
	if err := store.StopSession(ctx, "ps1", &position); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := store.SessionTarget(ctx, "", "ps1"); ok {
		t.Fatal("stopped SessionTarget should return false")
	}
	if err := store.StopSession(ctx, "missing", nil); err != nil {
		t.Fatalf("stop missing should be idempotent: %v", err)
	}
	data, _ = store.UserData(ctx, DefaultUserID, "item")
	if data.PlaybackPositionTicks != 70 {
		t.Fatalf("stopped position = %+v", data)
	}
	if err := store.StartSession(ctx, Session{}, nil); err == nil {
		t.Fatal("empty session should fail")
	}
}

func TestPublicIdentifiersAreStable(t *testing.T) {
	if PublicLibraryID("japan") != PublicLibraryID("japan") || len(PublicLibraryID("japan")) != 32 {
		t.Fatal("library id is not stable")
	}
	if PublicStudioID("Studio A") != PublicStudioID(" studio a ") || len(PublicStudioID("Studio A")) != 32 {
		t.Fatal("studio id is not normalized")
	}
}

func TestStoreErrorBranches(t *testing.T) {
	if _, err := Open(t.TempDir()); err == nil {
		t.Fatal("opening a directory as users.db should fail")
	}
	var nilStore *Store
	if err := nilStore.Close(); err != nil {
		t.Fatal(err)
	}
	store := openTestStore(t)
	ctx := context.Background()
	if err := store.Migrate(ctx); err != nil {
		t.Fatal("idempotent migrate failed")
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordImpressions(ctx, "seed", []string{"a"}); err == nil {
		t.Fatal("impressions on closed store should fail")
	}
	if _, err := store.RebuildRecommendationFeedback(ctx); err == nil {
		t.Fatal("rebuild feedback on closed store should fail")
	}
	if err := store.FinishTaskRun(ctx, 1, "ok", ""); err == nil {
		t.Fatal("task finish on closed store should fail")
	}
	if _, err := store.RecordTaskStart(ctx, "scan", "manual"); err == nil {
		t.Fatal("task start on closed store should fail")
	}
	if _, err := store.ImportHistory(ctx, []HistoryImport{{User: HistoryUser{Name: "u"}}}, HistoryAll); err == nil {
		t.Fatal("import history on closed store should fail")
	}
	if _, err := store.HistoryUser(ctx, DefaultUserID); err == nil {
		t.Fatal("history user on closed store should fail")
	}
	tmpFile := filepath.Join(t.TempDir(), "file")
	_ = os.WriteFile(tmpFile, []byte("x"), 0o600)
	if _, err := Open(filepath.Join(tmpFile, "sub", "users.db")); err == nil {
		t.Fatal("Open beneath file parent should fail")
	}

	// Verify legacy jellyfin_user_data schema without rating_half_steps migrates cleanly.
	legacyPath := filepath.Join(t.TempDir(), "legacy-users.db")
	legacyStore, err := Open(legacyPath)
	if err != nil {
		t.Fatal(err)
	}
	defer legacyStore.Close()
	if _, err := legacyStore.db.ExecContext(ctx, `
CREATE TABLE jellyfin_user_data (
  user_id TEXT NOT NULL,
  item_id TEXT NOT NULL,
  played INTEGER NOT NULL DEFAULT 0,
  playback_position_ticks INTEGER NOT NULL DEFAULT 0,
  play_count INTEGER NOT NULL DEFAULT 0,
  is_favorite INTEGER NOT NULL DEFAULT 0,
  last_played_date TEXT NOT NULL DEFAULT '',
  updated_at INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (user_id, item_id)
);`); err != nil {
		t.Fatal(err)
	}
	if err := legacyStore.Migrate(ctx); err != nil {
		t.Fatalf("legacy rating column migration failed: %v", err)
	}
	halfStep := 4.5
	if _, err := legacyStore.ApplyUserDataPatch(ctx, DefaultUserID, "i1", UserDataPatch{RatingSet: true, Rating: &halfStep}); err != nil {
		t.Fatalf("writing rating_half_steps after migration failed: %v", err)
	}

	if _, err := legacyStore.db.ExecContext(ctx, `DROP TABLE recommendation_feedback; DROP TABLE recommendation_seed_stats`); err != nil {
		t.Fatal(err)
	}
	if _, err := legacyStore.RecommendationFeedback(ctx, 10); err == nil {
		t.Fatal("RecommendationFeedback with dropped table should fail")
	}
	if _, err := legacyStore.RebuildRecommendationFeedback(ctx); err == nil {
		t.Fatal("RebuildRecommendationFeedback with dropped table should fail")
	}
	if err := store.Migrate(ctx); err == nil {
		t.Fatal("migrate on closed store should fail")
	}
	if _, err := store.Users(ctx); err == nil {
		t.Fatal("users on closed store should fail")
	}
	if _, err := store.User(ctx, DefaultUserID); err == nil {
		t.Fatal("user on closed store should fail")
	}
	if _, err := store.Authenticate(ctx, DefaultUserName, ""); err == nil {
		t.Fatal("authenticate on closed store should fail")
	}
	if _, err := store.IssueToken(ctx, DefaultUserID); err == nil {
		t.Fatal("issue token on closed store should fail")
	}
	if _, err := store.ValidateToken(ctx, "token"); err == nil {
		t.Fatal("validate token on closed store should fail")
	}
	if _, err := store.UserData(ctx, DefaultUserID, "item"); err == nil {
		t.Fatal("user data on closed store should fail")
	}
	if _, err := store.AllUserData(ctx, DefaultUserID); err == nil {
		t.Fatal("all user data on closed store should fail")
	}
	if err := store.PutUserData(ctx, model.UserData{UserID: DefaultUserID, ItemID: "item"}); err == nil {
		t.Fatal("put user data on closed store should fail")
	}
	if err := store.SetFavorite(ctx, DefaultUserID, "item", true); err == nil {
		t.Fatal("favorite on closed store should fail")
	}
	if _, err := store.PutUserDataPatch(ctx, DefaultUserID, "item", model.UserData{}, true, true, true, true); err == nil {
		t.Fatal("patch on closed store should fail")
	}
	if _, err := store.SetPlayed(ctx, DefaultUserID, "item", true); err == nil {
		t.Fatal("played on closed store should fail")
	}
	if _, err := store.Resume(ctx, DefaultUserID, 10); err == nil {
		t.Fatal("resume on closed store should fail")
	}
	if err := store.StartSession(ctx, Session{PlaySessionID: "s", UserID: DefaultUserID, ItemID: "item"}, nil); err == nil {
		t.Fatal("start session on closed store should fail")
	}
	if err := store.UpdateSession(ctx, "s", SessionProgress{}); err == nil {
		t.Fatal("update session on closed store should fail")
	}
	if err := store.StopSession(ctx, "s", nil); err == nil {
		t.Fatal("stop session on closed store should fail")
	}
	if err := store.PingSession(ctx, "s"); err == nil {
		t.Fatal("ping session on closed store should fail")
	}
	if _, err := store.Sessions(ctx, "", ""); err == nil {
		t.Fatal("sessions on closed store should fail")
	}
	if _, err := store.Session(ctx, "s"); err == nil {
		t.Fatal("session on closed store should fail")
	}
	if _, err := store.Stats(ctx); err == nil {
		t.Fatal("stats on closed store should fail")
	}
	if _, err := store.WatchTotals(ctx, DefaultUserID); err == nil {
		t.Fatal("watch totals on closed store should fail")
	}
	if _, err := store.WatchUserTotals(ctx, DefaultUserID); err == nil {
		t.Fatal("watch user totals on closed store should fail")
	}
	if _, _, err := store.WatchIntervals(ctx, DefaultUserID, "", 10, 0); err == nil {
		t.Fatal("watch intervals on closed store should fail")
	}
	if _, err := store.HistoryUsers(ctx); err == nil {
		t.Fatal("history users on closed store should fail")
	}
	if _, err := store.TaskRuns(ctx, "scan", 10); err == nil {
		t.Fatal("task runs on closed store should fail")
	}
	if _, err := store.RecommendationFeedback(ctx, 10); err == nil {
		t.Fatal("recommendation feedback on closed store should fail")
	}
	if _, err := store.RecommendationAcceptance(ctx); err == nil {
		t.Fatal("recommendation acceptance on closed store should fail")
	}

	errStore := openTestStore(t)
	if _, err := errStore.ApplyUserDataPatch(ctx, DefaultUserID, "", UserDataPatch{}); err == nil {
		t.Fatal("ApplyUserDataPatch with empty itemID should fail")
	}
	if err := errStore.UpdateSession(ctx, "missing", SessionProgress{}); err == nil {
		t.Fatal("UpdateSession for missing session should fail")
	}
	if err := errStore.StopSession(ctx, "missing", nil); err != nil {
		t.Fatalf("StopSession for missing session is idempotent, got %v", err)
	}
	if _, err := errStore.db.ExecContext(ctx, `
CREATE TRIGGER deny_session_update BEFORE UPDATE ON jellyfin_playback_sessions
BEGIN SELECT RAISE(ABORT, 'denied'); END;
CREATE TRIGGER deny_session_delete BEFORE DELETE ON jellyfin_playback_sessions
BEGIN SELECT RAISE(ABORT, 'denied'); END`); err != nil {
		t.Fatal(err)
	}
	if err := errStore.StartSession(ctx, Session{PlaySessionID: "s-trig", UserID: DefaultUserID, ItemID: "i1"}, nil); err != nil {
		t.Fatal(err)
	}
	if err := errStore.UpdateSession(ctx, "s-trig", SessionProgress{}); err == nil {
		t.Fatal("UpdateSession trigger abort should fail")
	}
	if err := errStore.StopSession(ctx, "s-trig", nil); err == nil {
		t.Fatal("StopSession trigger abort should fail")
	}
	if _, err := errStore.db.ExecContext(ctx, `DROP TABLE vfast_user_tokens`); err != nil {
		t.Fatal(err)
	}
	if _, err := errStore.IssueToken(ctx, DefaultUserID); err == nil {
		t.Fatal("IssueToken with dropped tokens table should fail")
	}
	if _, err := errStore.db.ExecContext(ctx, `DROP TABLE vfast_users`); err != nil {
		t.Fatal(err)
	}
	if _, err := errStore.Users(ctx); err == nil {
		t.Fatal("Users with dropped table should fail")
	}
	if _, err := errStore.db.ExecContext(ctx, `DROP TABLE admin_task_runs`); err != nil {
		t.Fatal(err)
	}
	if _, err := errStore.RecordTaskStart(ctx, "scan", "manual"); err == nil {
		t.Fatal("RecordTaskStart with dropped table should fail")
	}
	if _, err := errStore.HistoryUser(ctx, "missing-history-user"); err == nil {
		t.Fatal("HistoryUser for missing user should fail")
	}
	if errruns := errStore.PingSession(ctx, "missing"); errruns == nil {
		t.Fatal("PingSession for missing session should return error")
	}
	canceledCtx, cancelFn := context.WithCancel(ctx)
	cancelFn()
	if _, err := errStore.ApplyUserDataPatch(canceledCtx, DefaultUserID, "i1", UserDataPatch{}); err == nil {
		t.Fatal("ApplyUserDataPatch on canceled ctx should fail")
	}
	_ = errStore.FinishTaskRun(canceledCtx, 1, "ok", "")
	if err := errStore.Migrate(ctx); err != nil {
		t.Fatal("migrate after dropped tables should recreate cleanly")
	}
	if _, err := errStore.db.ExecContext(ctx, `DROP TABLE recommendation_feedback`); err != nil {
		t.Fatal(err)
	}
	if _, err := errStore.RecommendationAcceptance(ctx); err == nil {
		t.Fatal("RecommendationAcceptance with dropped feedback table should fail")
	}
	if _, err := errStore.RecommendationFeedback(ctx, 10); err == nil {
		t.Fatal("RecommendationFeedback with dropped feedback table should fail")
	}
	if _, err := errStore.RebuildRecommendationFeedback(ctx); err == nil {
		t.Fatal("RebuildRecommendationFeedback with dropped feedback table should fail")
	}
	if err := errStore.Migrate(ctx); err != nil {
		t.Fatal("re-migrate cleanly")
	}
	taskID, err := errStore.RecordTaskStart(ctx, "scan", "manual")
	if err != nil || taskID <= 0 {
		t.Fatalf("RecordTaskStart = %d, %v", taskID, err)
	}
	_ = errStore.FinishTaskRun(ctx, taskID, "ok", "done")
	if runs, err := errStore.TaskRuns(ctx, "scan", 1); err != nil || len(runs) != 1 {
		t.Fatalf("TaskRuns = %+v, %v", runs, err)
	}
	if _, err := errStore.db.ExecContext(ctx, `DROP TABLE recommendation_seed_stats`); err != nil {
		t.Fatal(err)
	}
	if _, err := errStore.RecommendationFeedback(ctx, 10); err == nil {
		t.Fatal("RecommendationFeedback with dropped seed stats should fail")
	}
	if _, err := errStore.RebuildRecommendationFeedback(ctx); err == nil {
		t.Fatal("RebuildRecommendationFeedback with dropped seed stats should fail")
	}
	if _, err := errStore.db.ExecContext(ctx, `DROP TABLE jellyfin_playback_events`); err != nil {
		t.Fatal(err)
	}
	if err := errStore.StartSession(ctx, Session{PlaySessionID: "s-no-evt", UserID: DefaultUserID, ItemID: "i1"}, nil); err == nil {
		t.Fatal("StartSession with dropped playback_events should fail")
	}
	if _, err := errStore.db.ExecContext(ctx, `DROP TABLE playback_watch_samples`); err != nil {
		t.Fatal(err)
	}
	if err := errStore.UpdateSession(ctx, "s-no-evt", SessionProgress{}); err == nil {
		t.Fatal("UpdateSession with dropped watch_samples should fail")
	}
	if _, err := errStore.db.ExecContext(ctx, `DROP TABLE recommendation_impressions`); err != nil {
		t.Fatal(err)
	}
	if _, err := errStore.RebuildRecommendationFeedback(ctx); err == nil {
		t.Fatal("RebuildRecommendationFeedback with dropped impressions should fail")
	}
	if _, err := errStore.db.ExecContext(ctx, `DROP TABLE jellyfin_user_data`); err != nil {
		t.Fatal(err)
	}
	if _, err := errStore.Resume(ctx, DefaultUserID, 10); err == nil {
		t.Fatal("Resume with dropped user_data should fail")
	}
	if _, err := errStore.AllUserData(ctx, DefaultUserID); err == nil {
		t.Fatal("AllUserData with dropped user_data should fail")
	}
	if _, err := errStore.SetPlayed(ctx, DefaultUserID, "i1", true); err == nil {
		t.Fatal("SetPlayed with dropped user_data should fail")
	}
	if err := ensureUserDataRatingColumn(ctx, errStore.db); err == nil {
		t.Fatal("ensureUserDataRatingColumn on missing table should fail")
	}
	if err := errStore.Migrate(ctx); err != nil {
		t.Fatal("re-migrate after drop should succeed")
	}
	badRating := 99.0
	if _, err := errStore.ApplyUserDataPatch(ctx, DefaultUserID, "i1", UserDataPatch{RatingSet: true, Rating: &badRating}); err == nil {
		t.Fatal("out-of-range rating patch should fail")
	}
	corruptPath := filepath.Join(t.TempDir(), "corrupt.db")
	_ = os.WriteFile(corruptPath, []byte("not-a-sqlite-db"), 0o600)
	if badStore, err := Open(corruptPath); err == nil {
		_ = badStore.Migrate(ctx)
		_ = badStore.Close()
	}
	if boolInt(true) != 1 || boolInt(false) != 0 {
		t.Fatal("boolInt")
	}
	if token, err := randomHex(1); err != nil || len(token) != 2 {
		t.Fatalf("randomHex = %q err=%v", token, err)
	}
}
