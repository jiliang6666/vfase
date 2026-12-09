package userstore

import (
	"context"
	"testing"
	"time"
)

func TestDailyRecommendationCacheRoundTrip(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	today := time.Now().Local().Format(time.DateOnly)

	if _, found, err := store.DailyRecommendation(ctx, "user-a", today, "daily|"); err != nil || found {
		t.Fatalf("missing cache: found=%v err=%v", found, err)
	}
	if err := store.SaveDailyRecommendation(ctx, "user-a", today, "daily|", []byte(`{"items":[]}`)); err != nil {
		t.Fatal(err)
	}
	payload, found, err := store.DailyRecommendation(ctx, "user-a", today, "daily|")
	if err != nil || !found {
		t.Fatalf("cache: found=%v err=%v", found, err)
	}
	if string(payload) != `{"items":[]}` {
		t.Fatalf("payload = %s", payload)
	}

	// 同一天同一范围再次写入会覆盖旧内容。
	if err := store.SaveDailyRecommendation(ctx, "user-a", today, "daily|", []byte(`{"items":[1]}`)); err != nil {
		t.Fatal(err)
	}
	payload, _, err = store.DailyRecommendation(ctx, "user-a", today, "daily|")
	if err != nil {
		t.Fatal(err)
	}
	if string(payload) != `{"items":[1]}` {
		t.Fatalf("payload = %s", payload)
	}

	// 换一天、换一个范围、换一个用户都会重新计算。
	if _, found, err := store.DailyRecommendation(ctx, "user-a", "2026-03-02", "daily|"); err != nil || found {
		t.Fatalf("other day: found=%v err=%v", found, err)
	}
	if _, found, err := store.DailyRecommendation(ctx, "user-a", today, "daily|lib2"); err != nil || found {
		t.Fatalf("other scope: found=%v err=%v", found, err)
	}
	if _, found, err := store.DailyRecommendation(ctx, "user-b", today, "daily|"); err != nil || found {
		t.Fatalf("other user: found=%v err=%v", found, err)
	}
}

func TestDailyRecommendationCacheIgnoresEmptyInput(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	today := time.Now().Local().Format(time.DateOnly)

	if err := store.SaveDailyRecommendation(ctx, "", today, "daily|", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveDailyRecommendation(ctx, "user-a", "", "daily|", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveDailyRecommendation(ctx, "user-a", today, "", []byte("x")); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveDailyRecommendation(ctx, "user-a", today, "daily|", nil); err != nil {
		t.Fatal(err)
	}
	for _, key := range []struct{ user, day, scope string }{
		{"", today, "daily|"},
		{"user-a", "", "daily|"},
		{"user-a", today, ""},
	} {
		if _, found, err := store.DailyRecommendation(ctx, key.user, key.day, key.scope); err != nil || found {
			t.Fatalf("cache %v: found=%v err=%v", key, found, err)
		}
	}
}

func TestDailyRecommendationCachePrunesOldDays(t *testing.T) {
	store := openTestStore(t)
	ctx := context.Background()
	old := time.Now().Local().AddDate(0, 0, -dailyRecommendationRetentionDays-1).Format(time.DateOnly)
	fresh := time.Now().Local().Format(time.DateOnly)

	if err := store.SaveDailyRecommendation(ctx, "user-a", old, "daily|", []byte("old")); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveDailyRecommendation(ctx, "user-a", fresh, "daily|", []byte("fresh")); err != nil {
		t.Fatal(err)
	}
	if _, found, err := store.DailyRecommendation(ctx, "user-a", old, "daily|"); err != nil || found {
		t.Fatalf("old cache: found=%v err=%v", found, err)
	}
	if _, found, err := store.DailyRecommendation(ctx, "user-a", fresh, "daily|"); err != nil || !found {
		t.Fatalf("fresh cache: found=%v err=%v", found, err)
	}
}
