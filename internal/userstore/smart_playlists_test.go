package userstore

import (
	"context"
	"path/filepath"
	"testing"
)

func TestSmartPlaylistCRUD(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "users.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if err := store.Migrate(ctx); err != nil {
		t.Fatal(err)
	}

	// Empty list & empty user
	if list, err := store.ListSmartPlaylists(ctx, " "); err != nil || len(list) != 0 {
		t.Fatalf("empty user list = %v, err = %v", list, err)
	}
	if _, found, err := store.GetSmartPlaylist(ctx, ""); err != nil || found {
		t.Fatalf("empty id get = found:%v err:%v", found, err)
	}
	if deleted, err := store.DeleteSmartPlaylist(ctx, ""); err != nil || deleted {
		t.Fatalf("empty id delete = deleted:%v err:%v", deleted, err)
	}

	// Invalid create & update
	if _, err := store.CreateSmartPlaylist(ctx, SmartPlaylist{UserID: "", Name: "X"}); err == nil {
		t.Fatalf("expected error for missing user_id")
	}
	if _, _, err := store.UpdateSmartPlaylist(ctx, SmartPlaylist{ID: "", Name: "X"}); err == nil {
		t.Fatalf("expected error for missing id")
	}
	if _, found, err := store.UpdateSmartPlaylist(ctx, SmartPlaylist{ID: "sp_missing", Name: "X"}); err != nil || found {
		t.Fatalf("missing update = found:%v err:%v", found, err)
	}

	// Create
	yFrom, yTo := 2020, 2025
	minRating := 7.5
	bustMin := 85.0
	played := false
	created, err := store.CreateSmartPlaylist(ctx, SmartPlaylist{
		UserID:    DefaultUserID,
		Name:      "Favorites 2020+",
		LibraryID: "lib-a",
		Rules: SmartPlaylistRules{
			Actors:             []SmartPlaylistActor{{ID: "act-1", Name: "Alice"}},
			Genres:             []string{"Action"},
			Tags:               []string{"4K"},
			Studios:            []string{"StudioA"},
			YearFrom:           &yFrom,
			YearTo:             &yTo,
			MinRating:          &minRating,
			Played:             &played,
			FavoriteActorsOnly: true,
			ActorMeasurements: &ActorMeasurementCriteria{
				BustMin: &bustMin,
				Cups:    []string{"E"},
			},
			Sort:  "added",
			Order: "desc",
		},
	})
	if err != nil {
		t.Fatalf("create failed: %v", err)
	}
	if created.ID == "" || created.CreatedAt == 0 || created.UpdatedAt == 0 {
		t.Fatalf("unexpected created record: %+v", created)
	}
	if created.Rules.ActorMeasurements.IsEmpty() {
		t.Fatalf("expected non-empty measurements")
	}
	if !((*ActorMeasurementCriteria)(nil)).IsEmpty() {
		t.Fatalf("nil measurements should be empty")
	}

	// Get & List
	got, found, err := store.GetSmartPlaylist(ctx, created.ID)
	if err != nil || !found {
		t.Fatalf("get failed: found=%v err=%v", found, err)
	}
	if got.Name != "Favorites 2020+" || got.LibraryID != "lib-a" || len(got.Rules.Actors) != 1 || !got.Rules.FavoriteActorsOnly {
		t.Fatalf("unexpected fetched playlist: %+v", got)
	}
	list, err := store.ListSmartPlaylists(ctx, DefaultUserID)
	if err != nil || len(list) != 1 || list[0].ID != created.ID {
		t.Fatalf("list failed: %+v err=%v", list, err)
	}

	// Update
	updated, found, err := store.UpdateSmartPlaylist(ctx, SmartPlaylist{
		ID:        created.ID,
		Name:      "Renamed Playlist",
		LibraryID: "lib-a,lib-b",
		Rules: SmartPlaylistRules{
			FavoritesOnly: true,
			Sort:          "popular",
			Order:         "desc",
		},
	})
	if err != nil || !found {
		t.Fatalf("update failed: found=%v err=%v", found, err)
	}
	if updated.Name != "Renamed Playlist" || updated.LibraryID != "lib-a,lib-b" || !updated.Rules.FavoritesOnly {
		t.Fatalf("unexpected updated playlist: %+v", updated)
	}

	// Delete & idempotent re-delete
	deleted, err := store.DeleteSmartPlaylist(ctx, created.ID)
	if err != nil || !deleted {
		t.Fatalf("delete failed: deleted=%v err=%v", deleted, err)
	}
	deletedAgain, err := store.DeleteSmartPlaylist(ctx, created.ID)
	if err != nil || deletedAgain {
		t.Fatalf("second delete should be false: deleted=%v err=%v", deletedAgain, err)
	}
	if _, found, err := store.GetSmartPlaylist(ctx, created.ID); err != nil || found {
		t.Fatalf("deleted playlist should not be found: found=%v err=%v", found, err)
	}

	// Duplicate ID insert fails & corrupted JSON read fails
	fixed, err := store.CreateSmartPlaylist(ctx, SmartPlaylist{ID: "sp_fixed", UserID: DefaultUserID, Name: "Fixed"})
	if err != nil || fixed.ID != "sp_fixed" {
		t.Fatalf("fixed create failed: %+v err=%v", fixed, err)
	}
	if _, err := store.CreateSmartPlaylist(ctx, SmartPlaylist{ID: "sp_fixed", UserID: DefaultUserID, Name: "Dup"}); err == nil {
		t.Fatalf("expected duplicate primary key error")
	}
	if _, err := store.db.ExecContext(ctx, `UPDATE smart_playlists SET rules_json = '{bad' WHERE id = 'sp_fixed'`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.GetSmartPlaylist(ctx, "sp_fixed"); err == nil {
		t.Fatalf("expected unmarshal error on GetSmartPlaylist")
	}
	if _, err := store.ListSmartPlaylists(ctx, DefaultUserID); err == nil {
		t.Fatalf("expected unmarshal error on ListSmartPlaylists")
	}

	// Closed store error paths
	_ = store.Close()
	if _, err := store.ListSmartPlaylists(ctx, DefaultUserID); err == nil {
		t.Fatalf("expected error on closed store list")
	}
	if _, _, err := store.GetSmartPlaylist(ctx, "sp_fixed"); err == nil {
		t.Fatalf("expected error on closed store get")
	}
	if _, err := store.DeleteSmartPlaylist(ctx, "sp_fixed"); err == nil {
		t.Fatalf("expected error on closed store delete")
	}
}
