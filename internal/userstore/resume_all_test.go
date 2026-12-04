package userstore

import (
	"context"
	"fmt"
	"testing"
)

func TestResumeAllReturnsEveryUnfinishedItemForOneUser(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	tx, err := store.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	const total = 300
	for i := 0; i < total; i++ {
		if _, err := tx.ExecContext(ctx, `
INSERT INTO jellyfin_user_data(user_id, item_id, playback_position_ticks, updated_at)
VALUES(?, ?, 1, 500)`, DefaultUserID, fmt.Sprintf("resume-%03d", i)); err != nil {
			_ = tx.Rollback()
			t.Fatal(err)
		}
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO jellyfin_user_data(user_id, item_id, playback_position_ticks, updated_at)
VALUES(?, 'other-user-item', 1, 999)`, "other-user"); err != nil {
		_ = tx.Rollback()
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}

	values, err := store.ResumeAll(ctx, DefaultUserID)
	if err != nil {
		t.Fatal(err)
	}
	if len(values) != total {
		t.Fatalf("resume all count = %d, want %d", len(values), total)
	}
	for i, value := range values {
		want := fmt.Sprintf("resume-%03d", i)
		if value.ItemID != want || value.UserID != DefaultUserID {
			t.Fatalf("resume all[%d] = %+v, want %s", i, value, want)
		}
	}

	other, err := store.ResumeAll(ctx, "other-user")
	if err != nil {
		t.Fatal(err)
	}
	if len(other) != 1 || other[0].ItemID != "other-user-item" {
		t.Fatalf("other user resume = %+v", other)
	}
	if missing, err := store.ResumeAll(ctx, "missing"); err != nil || len(missing) != 0 {
		t.Fatalf("resume all for a user without data = %+v, %v", missing, err)
	}

	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ResumeAll(ctx, DefaultUserID); err == nil {
		t.Fatal("resume all on closed store should fail")
	}
}

func TestResumeAllPropagatesInvalidQuery(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	if _, err := store.db.ExecContext(ctx, `DROP TABLE jellyfin_user_data`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.ResumeAll(ctx, DefaultUserID); err == nil {
		t.Fatal("resume all with dropped table should fail")
	}
}
