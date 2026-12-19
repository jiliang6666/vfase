package userstore

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"vfast/internal/model"
)

func TestUserDataSnapshotConsistencyAndRevision(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	initialRev := store.DataRevision()
	first, err := store.AllUserData(ctx, DefaultUserID)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 0 {
		t.Fatalf("initial AllUserData = %+v, want empty", first)
	}
	// Cache hit should return the same immutable snapshot map.
	second, err := store.AllUserData(ctx, DefaultUserID)
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 0 {
		t.Fatalf("cached AllUserData = %+v", second)
	}

	// PutUserData invalidates and advances revision.
	if err := store.PutUserData(ctx, model.UserData{
		UserID: DefaultUserID, ItemID: "m1", PlayCount: 2, Played: true,
	}); err != nil {
		t.Fatal(err)
	}
	rev1 := store.DataRevision()
	if rev1 <= initialRev {
		t.Fatalf("revision did not advance: %d <= %d", rev1, initialRev)
	}
	all, err := store.AllUserData(ctx, DefaultUserID)
	if err != nil || !all["m1"].Played || all["m1"].PlayCount != 2 {
		t.Fatalf("after PutUserData = %+v err=%v", all, err)
	}

	// SetFavorite invalidates only that user.
	if err := store.SetFavorite(ctx, DefaultUserID, "m1", true); err != nil {
		t.Fatal(err)
	}
	got, err := store.UserData(ctx, DefaultUserID, "m1")
	if err != nil || !got.IsFavorite {
		t.Fatalf("after SetFavorite = %+v err=%v", got, err)
	}

	// SetPlayed invalidates.
	if _, err := store.SetPlayed(ctx, DefaultUserID, "m1", false); err != nil {
		t.Fatal(err)
	}
	flags, err := store.UserFlags(ctx, DefaultUserID)
	if err != nil || flags["m1"].Played || !flags["m1"].IsFavorite {
		t.Fatalf("after SetPlayed flags = %+v err=%v", flags, err)
	}

	// Session start/update/stop invalidate user data cache.
	pos := int64(500)
	if err := store.StartSession(ctx, Session{
		PlaySessionID: "sess-snap-1",
		UserID:        DefaultUserID,
		ItemID:        "m2",
	}, &pos); err != nil {
		t.Fatal(err)
	}
	pos2 := int64(1500)
	if err := store.UpdateSession(ctx, "sess-snap-1", SessionProgress{PositionTicks: &pos2}); err != nil {
		t.Fatal(err)
	}
	m2, err := store.UserData(ctx, DefaultUserID, "m2")
	if err != nil || m2.PlaybackPositionTicks != 1500 || m2.PlayCount != 1 {
		t.Fatalf("after UpdateSession m2 = %+v err=%v", m2, err)
	}
	pos3 := int64(2500)
	if err := store.StopSession(ctx, "sess-snap-1", &pos3); err != nil {
		t.Fatal(err)
	}
	m2, err = store.UserData(ctx, DefaultUserID, "m2")
	if err != nil || m2.PlaybackPositionTicks != 2500 {
		t.Fatalf("after StopSession m2 = %+v err=%v", m2, err)
	}

	// Canceled context fails cleanly even when warm.
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := store.AllUserData(canceled, DefaultUserID); err == nil {
		t.Fatal("expected error for canceled context")
	}
	if _, err := store.UserFlags(canceled, DefaultUserID); err == nil {
		t.Fatal("expected UserFlags error for canceled context")
	}
	if _, err := store.UserData(canceled, DefaultUserID, "m1"); err == nil {
		t.Fatal("expected UserData error for canceled context")
	}
	if (*Store)(nil).DataRevision() != 0 {
		t.Fatal("nil Store DataRevision should be 0")
	}

	// Nil cache methods are no-ops.
	var nilCache *userDataCache
	if _, ok := nilCache.get(DefaultUserID); ok {
		t.Fatal("nil cache get should miss")
	}
	nilCache.storeIfFresh(DefaultUserID, 0, 0, &userDataSnapshot{})
	nilCache.invalidateUser(DefaultUserID)
	nilCache.invalidateAll(false)
	if nilCache.revision() != 0 {
		t.Fatal("nil cache revision should be 0")
	}

	// Stale load must not overwrite newer invalidation.
	g0, u0 := store.dataCache.startLoad(DefaultUserID)
	store.dataCache.invalidateUser(DefaultUserID)
	store.dataCache.storeIfFresh(DefaultUserID, g0, u0, &userDataSnapshot{
		all: map[string]model.UserData{"stale": {ItemID: "stale"}},
	})
	if _, ok := store.dataCache.get(DefaultUserID); ok {
		t.Fatal("stale snapshot should have been discarded")
	}

	// ImportHistory invalidates cached snapshot.
	if _, err := store.AllUserData(ctx, "imported-user"); err != nil {
		t.Fatal(err)
	}
	changes, err := store.ImportHistory(ctx, []HistoryImport{{
		User:  HistoryUser{ID: "imported-user", Name: "Imported"},
		Items: []model.UserData{{ItemID: "imp-1", Played: true, IsFavorite: true}},
	}}, HistoryAll)
	if err != nil || changes.Written == 0 {
		t.Fatalf("ImportHistory = %+v err=%v", changes, err)
	}
	imported, err := store.AllUserData(ctx, "imported-user")
	if err != nil || !imported["imp-1"].Played || !imported["imp-1"].IsFavorite {
		t.Fatalf("after ImportHistory = %+v err=%v", imported, err)
	}
}

func TestUserDataSnapshotConcurrentRace(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()

	var wg sync.WaitGroup
	for g := 0; g < 6; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 40; i++ {
				if id%2 == 0 {
					_ = store.PutUserData(ctx, model.UserData{
						UserID:     DefaultUserID,
						ItemID:     fmt.Sprintf("item-%d-%d", id, i%5),
						PlayCount:  i + 1,
						IsFavorite: i%2 == 0,
					})
				} else {
					all, err := store.AllUserData(ctx, DefaultUserID)
					if err != nil {
						t.Errorf("AllUserData: %v", err)
						return
					}
					for range all {
					}
					_, err = store.UserDataByItemIDs(ctx, DefaultUserID, []string{"item-0-1", "item-2-2"})
					if err != nil {
						t.Errorf("UserDataByItemIDs: %v", err)
						return
					}
				}
			}
		}(g)
	}
	wg.Wait()
}
