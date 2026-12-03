package userstore

import (
	"context"
	"path/filepath"
	"testing"

	"vfast/internal/model"
)

func TestHistorySelectionHasItemData(t *testing.T) {
	value := model.UserData{Played: true, PlaybackPositionTicks: 10, PlayCount: 2,
		LastPlayedDate: "2025-01-01T00:00:00Z", IsFavorite: true}
	tests := []struct {
		selection HistorySelection
		want      bool
	}{
		{0, false},
		{HistoryProfile, false},
		{HistoryPlayed, true},
		{HistoryProgress, true},
		{HistoryPlayCount, true},
		{HistoryLastPlayed, true},
		{HistoryFavorite, true},
	}
	for _, test := range tests {
		if got := test.selection.HasItemData(value); got != test.want {
			t.Fatalf("selection %d = %v, want %v", test.selection, got, test.want)
		}
		if test.selection.HasItemData(model.UserData{}) {
			t.Fatalf("empty data matched selection %d", test.selection)
		}
	}
}

func TestImportHistoryRepeatAndReopen(t *testing.T) {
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
	snapshot := []HistoryImport{{
		User: HistoryUser{ID: "remote-account", Name: "Remote", LastLoginDate: "2025-02-03T04:05:06Z"},
		Items: []model.UserData{
			{ItemID: "viewed", PlayCount: 3, PlaybackPositionTicks: 123, LastPlayedDate: "2025-02-03T04:05:06Z"},
			{ItemID: "favorite", IsFavorite: true},
			{ItemID: "untouched"},
		},
	}}
	if changes, err := store.ImportHistory(ctx, snapshot, HistoryAll); err != nil || changes != (HistoryChanges{Written: 2}) {
		t.Fatalf("import = %+v %v", changes, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(database)
	if err != nil {
		t.Fatal(err)
	}
	profiles, err := store.HistoryUsers(ctx)
	if err != nil || len(profiles) != 1 || profiles[0] != snapshot[0].User {
		t.Fatalf("profiles after reopen = %+v %v", profiles, err)
	}
	user, err := store.HistoryUser(ctx, "remote-account")
	if err != nil || user.Name != "Remote" {
		t.Fatalf("profile lookup = %+v %v", user, err)
	}
	if changes, err := store.ImportHistory(ctx, snapshot, HistoryAll); err != nil || changes != (HistoryChanges{Unchanged: 2}) {
		t.Fatalf("repeat import = %+v %v", changes, err)
	}
	if err := store.SetFavorite(ctx, "remote-account", "favorite", false); err != nil {
		t.Fatal(err)
	}
	snapshot[0].Items[0] = model.UserData{ItemID: "viewed"}
	if changes, err := store.ImportHistory(ctx, snapshot, HistoryAll); err != nil || changes != (HistoryChanges{Written: 1, Preserved: 1}) {
		t.Fatalf("source reset and local edit = %+v %v", changes, err)
	}
	data, err := store.AllUserData(ctx, "remote-account")
	if err != nil || len(data) != 2 || data["viewed"].PlayCount != 0 || data["viewed"].PlaybackPositionTicks != 0 || data["favorite"].IsFavorite {
		t.Fatalf("history after reset and local edit = %+v %v", data, err)
	}
}

func TestImportHistoryMergesSelectedFields(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	imports := []HistoryImport{{
		User: HistoryUser{ID: "remote", Name: "Remote", LastLoginDate: "login", LastActivityDate: "active"},
		Items: []model.UserData{{
			ItemID: "movie", PlaybackPositionTicks: 10, PlayCount: 2, Played: true,
			IsFavorite: true, LastPlayedDate: "2025-02-03T04:05:06Z",
		}},
	}}
	sync := func(selection HistorySelection, want HistoryChanges) {
		t.Helper()
		if got, err := store.ImportHistory(ctx, imports, selection); err != nil || got != want {
			t.Fatalf("selection %d: got %+v %v, want %+v", selection, got, err, want)
		}
	}
	check := func(want model.UserData, profile HistoryUser) {
		t.Helper()
		got, err := store.UserData(ctx, "remote", "movie")
		got.UserID, got.ItemID, got.UpdatedAt = "", "", 0
		if err != nil || got != want {
			t.Fatalf("data = %+v %v, want %+v", got, err, want)
		}
		users, err := store.HistoryUsers(ctx)
		if err != nil || len(users) != 1 || users[0] != profile {
			t.Fatalf("profiles = %+v %v, want %+v", users, err, profile)
		}
	}
	minimal := HistoryUser{ID: "remote", Name: "Remote"}
	sync(HistoryLastPlayed, HistoryChanges{Written: 1})
	check(model.UserData{LastPlayedDate: "2025-02-03T04:05:06Z"}, minimal)
	sync(HistoryProgress, HistoryChanges{Written: 1})
	check(model.UserData{PlaybackPositionTicks: 10, LastPlayedDate: "2025-02-03T04:05:06Z"}, minimal)
	sync(HistoryProfile, HistoryChanges{})
	check(model.UserData{PlaybackPositionTicks: 10, LastPlayedDate: "2025-02-03T04:05:06Z"}, imports[0].User)
	sync(HistoryFavorite|HistoryPlayed, HistoryChanges{Written: 1})
	check(model.UserData{PlaybackPositionTicks: 10, IsFavorite: true, Played: true, LastPlayedDate: "2025-02-03T04:05:06Z"}, imports[0].User)
	if err := store.SetFavorite(ctx, "remote", "movie", false); err != nil {
		t.Fatal(err)
	}
	sync(HistoryAll, HistoryChanges{Written: 1, Preserved: 1})
	check(model.UserData{PlaybackPositionTicks: 10, PlayCount: 2, Played: true,
		LastPlayedDate: "2025-02-03T04:05:06Z"}, imports[0].User)
	sync(HistoryFavorite, HistoryChanges{Preserved: 1})

	imports[0].User.Name = "Renamed"
	imports[0].Items[0].PlaybackPositionTicks = 0
	sync(HistoryProgress, HistoryChanges{Written: 1})
	check(model.UserData{PlayCount: 2, Played: true, LastPlayedDate: "2025-02-03T04:05:06Z"},
		HistoryUser{ID: "remote", Name: "Remote", LastLoginDate: "login", LastActivityDate: "active"})
	sync(HistoryProfile, HistoryChanges{})
	check(model.UserData{PlayCount: 2, Played: true, LastPlayedDate: "2025-02-03T04:05:06Z"}, imports[0].User)
}

func TestImportHistoryProtectsLegacyAndLocalData(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	for _, itemID := range []string{"legacy", "local"} {
		if err := store.PutUserData(ctx, model.UserData{UserID: "remote", ItemID: itemID, PlayCount: 2, IsFavorite: true}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.db.ExecContext(ctx, `
INSERT INTO jellyfin_history_baselines(user_id, item_id, snapshot) VALUES('remote','legacy',?)`,
		`{"user_id":"remote","item_id":"legacy","play_count":2,"is_favorite":true,"updated_at":0}`); err != nil {
		t.Fatal(err)
	}
	imports := []HistoryImport{
		{User: HistoryUser{ID: "remote", Name: "Remote"}, Items: []model.UserData{
			{ItemID: "legacy", PlayCount: 3},
			{ItemID: "local", PlayCount: 3},
		}},
		{User: HistoryUser{ID: "no-match", Name: "Unmatched"}},
	}
	changes, err := store.ImportHistory(ctx, imports, HistoryPlayCount)
	if err != nil || changes != (HistoryChanges{Written: 1, Preserved: 1}) {
		t.Fatalf("legacy and local data: %+v %v", changes, err)
	}
	data, err := store.AllUserData(ctx, "remote")
	if err != nil || data["legacy"].PlayCount != 3 || data["local"].PlayCount != 2 ||
		!data["legacy"].IsFavorite || !data["local"].IsFavorite {
		t.Fatalf("data: %+v %v", data, err)
	}
	users, err := store.HistoryUsers(ctx)
	if err != nil || len(users) != 1 || users[0].ID != "remote" {
		t.Fatalf("profiles: %+v %v", users, err)
	}
}

func TestImportHistoryRollsBackOnWriteFailure(t *testing.T) {
	ctx := context.Background()
	store := openTestStore(t)
	if _, err := store.db.ExecContext(ctx, `
CREATE TRIGGER deny_second_baseline BEFORE INSERT ON jellyfin_history_baselines
WHEN NEW.item_id = 'denied' BEGIN SELECT RAISE(ABORT, 'denied'); END`); err != nil {
		t.Fatal(err)
	}
	input := []HistoryImport{{
		User: HistoryUser{ID: "remote", Name: "Remote"},
		Items: []model.UserData{
			{ItemID: "allowed", Played: true},
			{ItemID: "denied", Played: true},
		},
	}}
	if changes, err := store.ImportHistory(ctx, input, HistoryAll); err == nil || changes != (HistoryChanges{}) {
		t.Fatalf("failed write = %+v %v", changes, err)
	}
	users, err := store.HistoryUsers(ctx)
	if err != nil || len(users) != 0 {
		t.Fatalf("failed transaction changed users: %+v %v", users, err)
	}
	items, err := store.AllUserData(ctx, "remote")
	if err != nil || len(items) != 0 {
		t.Fatalf("failed transaction changed items: %+v %v", items, err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ImportHistory(ctx, input, HistoryAll); err == nil {
		t.Fatal("closed store accepted import")
	}
	if _, err := store.HistoryUsers(ctx); err == nil {
		t.Fatal("closed store listed history users")
	}
}
