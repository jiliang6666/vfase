package userstore

import (
	"context"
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

func TestPlaybackSessionsAndCountIdempotence(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	session := Session{
		PlaySessionID: "ps1", UserID: DefaultUserID, ItemID: "item",
		DeviceID: "dev", Client: "AVScrape", PlaylistItemID: "playlist-1",
		PositionTicks: 10, PlayMethod: "DirectPlay",
	}
	if err := store.StartSession(ctx, session); err != nil {
		t.Fatal(err)
	}
	if err := store.StartSession(ctx, session); err != nil {
		t.Fatal(err)
	}
	data, _ := store.UserData(ctx, DefaultUserID, "item")
	if data.PlayCount != 1 {
		t.Fatalf("play count = %d", data.PlayCount)
	}
	if err := store.UpdateSession(ctx, Session{PlaySessionID: "ps1", PositionTicks: 50}); err != nil {
		t.Fatal(err)
	}
	active, err := store.Session(ctx, "ps1")
	if err != nil || active.PositionTicks != 50 {
		t.Fatalf("session = %+v err=%v", active, err)
	}
	if err := store.PingSession(ctx, "ps1"); err != nil {
		t.Fatal(err)
	}
	sessions, err := store.Sessions(ctx, "dev", DefaultUserID)
	if err != nil || len(sessions) != 1 {
		t.Fatalf("sessions = %+v err=%v", sessions, err)
	}
	if err := store.UpdateSession(ctx, Session{PlaySessionID: "missing"}); err != ErrNotFound {
		t.Fatalf("missing update err = %v", err)
	}
	if err := store.PingSession(ctx, "missing"); err != ErrNotFound {
		t.Fatalf("missing ping err = %v", err)
	}
	if err := store.StopSession(ctx, "ps1", 70); err != nil {
		t.Fatal(err)
	}
	if err := store.StopSession(ctx, "missing", 0); err != nil {
		t.Fatalf("stop missing should be idempotent: %v", err)
	}
	data, _ = store.UserData(ctx, DefaultUserID, "item")
	if data.PlaybackPositionTicks != 70 {
		t.Fatalf("stopped position = %+v", data)
	}
	if err := store.StartSession(ctx, Session{}); err == nil {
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
	if err := store.db.Close(); err != nil {
		t.Fatal(err)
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
	if err := store.StartSession(ctx, Session{PlaySessionID: "s", UserID: DefaultUserID, ItemID: "item"}); err == nil {
		t.Fatal("start session on closed store should fail")
	}
	if err := store.UpdateSession(ctx, Session{PlaySessionID: "s"}); err == nil {
		t.Fatal("update session on closed store should fail")
	}
	if err := store.StopSession(ctx, "s", 0); err == nil {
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
	if boolInt(true) != 1 || boolInt(false) != 0 {
		t.Fatal("boolInt")
	}
	if token, err := randomHex(1); err != nil || len(token) != 2 {
		t.Fatalf("randomHex = %q err=%v", token, err)
	}
}
