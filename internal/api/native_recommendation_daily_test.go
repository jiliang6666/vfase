package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"vfast/internal/index"
	"vfast/internal/model"
)

type dailyRecommendationPayload struct {
	UserID    string `json:"user_id"`
	Mode      string `json:"mode"`
	SeedCount int    `json:"seed_count"`
	Day       string `json:"day"`
	Total     int    `json:"total"`
	Offset    int    `json:"offset"`
	Items     []struct {
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
		Reasons []string `json:"reasons"`
	} `json:"items"`
}

// dailyRecommendation 查询今日推荐接口并返回解析后的响应。
func dailyRecommendation(t *testing.T, env *nativeTestEnv, query string) dailyRecommendationPayload {
	t.Helper()
	body := nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/recommendations?"+query, "", nil, CodeOK)
	var payload dailyRecommendationPayload
	if err := json.Unmarshal(body.Data, &payload); err != nil {
		t.Fatal(err)
	}
	return payload
}

// dailyRecommendationOrder 返回今日推荐的条目顺序。
func dailyRecommendationOrder(payload dailyRecommendationPayload) []string {
	ids := make([]string, 0, len(payload.Items))
	for _, item := range payload.Items {
		ids = append(ids, item.Item.ID)
	}
	return ids
}

// withRecommendationDay 把推荐接口读取的“今天”固定下来。
func withRecommendationDay(t *testing.T, day time.Time) {
	t.Helper()
	previous := recommendationNow
	recommendationNow = func() time.Time { return day }
	t.Cleanup(func() { recommendationNow = previous })
}

// seedDailyTestEnv 造一批口味相同的影片，并看完其中一部作为口味种子。
func seedDailyTestEnv(t *testing.T, count int) *nativeTestEnv {
	t.Helper()
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "daily-seed", Tags: []string{"night"}, Genres: []string{"Drama"}})
	for position := 0; position < count; position++ {
		env.addItem(t, model.Item{
			ID:     fmt.Sprintf("daily-%02d", position),
			Tags:   []string{"night"},
			Genres: []string{"Drama"},
		})
	}
	markPlayed(t, env, "daily-seed", `{"played":true,"rating":5}`)
	return env
}

func TestDailyRecommendationIsStableWithinDay(t *testing.T) {
	env := seedDailyTestEnv(t, 40)
	first := dailyRecommendation(t, env, "mode=daily&track=false")
	second := dailyRecommendation(t, env, "mode=daily&track=false")

	if first.Mode != "daily" {
		t.Fatalf("mode = %q, want daily", first.Mode)
	}
	if first.Day == "" {
		t.Fatalf("day is empty: %+v", first)
	}
	if first.Day != second.Day {
		t.Fatalf("day = %q and %q, want same", first.Day, second.Day)
	}
	if len(first.Items) != dailyRecommendationLimit {
		t.Fatalf("items = %d, want %d", len(first.Items), dailyRecommendationLimit)
	}
	if first.Total < len(first.Items) {
		t.Fatalf("total = %d, want at least %d", first.Total, len(first.Items))
	}
	order := dailyRecommendationOrder(first)
	repeat := dailyRecommendationOrder(second)
	if len(order) != len(repeat) {
		t.Fatalf("length = %d and %d, want same", len(order), len(repeat))
	}
	for position := range order {
		if order[position] != repeat[position] {
			t.Fatalf("order = %v and %v, want same", order, repeat)
		}
	}
	for _, id := range order {
		if id == "daily-seed" {
			t.Fatalf("seed appears in daily list: %v", order)
		}
	}
}

func TestDailyRecommendationKeepsCacheWhenProfileChanges(t *testing.T) {
	env := seedDailyTestEnv(t, 40)
	first := dailyRecommendationOrder(dailyRecommendation(t, env, "mode=daily&track=false"))

	// 当天又看了一部不在今日列表里的影片，口味画像随之变化，但当天结果不应重新洗牌。
	inFirst := make(map[string]struct{}, len(first))
	for _, id := range first {
		inFirst[id] = struct{}{}
	}
	watchedOutside := ""
	for i := 0; i < 40; i++ {
		candidate := fmt.Sprintf("daily-%02d", i)
		if _, exists := inFirst[candidate]; !exists {
			watchedOutside = candidate
			break
		}
	}
	if watchedOutside == "" {
		t.Fatalf("no candidate outside daily list: %v", first)
	}
	markPlayed(t, env, watchedOutside, `{"played":true}`)
	second := dailyRecommendationOrder(dailyRecommendation(t, env, "mode=daily&track=false"))
	if len(first) != len(second) {
		t.Fatalf("length = %d and %d, want same", len(first), len(second))
	}
	for position := range first {
		if first[position] != second[position] {
			t.Fatalf("order = %v and %v, want same", first, second)
		}
	}
}

func TestDailyRecommendationDropsWatchedItems(t *testing.T) {
	env := seedDailyTestEnv(t, 40)
	first := dailyRecommendation(t, env, "mode=daily&track=false")
	if len(first.Items) == 0 {
		t.Fatal("daily list is empty")
	}
	watched := first.Items[0].Item.ID
	markPlayed(t, env, watched, `{"played":true}`)

	second := dailyRecommendationOrder(dailyRecommendation(t, env, "mode=daily&track=false"))
	for _, id := range second {
		if id == watched {
			t.Fatalf("watched item %q still in daily list: %v", watched, second)
		}
	}
	if len(second) != len(first.Items) {
		t.Fatalf("items = %d, want %d", len(second), len(first.Items))
	}
}

func TestDailyRecommendationRotatesNextDay(t *testing.T) {
	env := seedDailyTestEnv(t, 40)
	base := time.Now().Local()
	orders := make([][]string, 0, 30)
	for offset := 0; offset < 30; offset++ {
		withRecommendationDay(t, base.AddDate(0, 0, offset))
		orders = append(orders, dailyRecommendationOrder(dailyRecommendation(t, env, "mode=daily&track=false")))
	}
	changed := 0
	for offset := 1; offset < len(orders); offset++ {
		if dailyOrderKey(orders[offset]) != dailyOrderKey(orders[offset-1]) {
			changed++
		}
	}
	if changed < 25 {
		t.Fatalf("changed days = %d, want at least 25", changed)
	}
}

func TestDailyRecommendationSupportsOffsetAndLibrary(t *testing.T) {
	env := seedDailyTestEnv(t, 40)
	all := dailyRecommendation(t, env, "mode=daily&limit=100&track=false")
	if len(all.Items) != dailyRecommendationWindow {
		t.Fatalf("items = %d, want %d", len(all.Items), dailyRecommendationWindow)
	}
	full := dailyRecommendation(t, env, "mode=daily&limit=10&track=false")
	if len(full.Items) != 10 {
		t.Fatalf("items = %d, want 10", len(full.Items))
	}
	offset := dailyRecommendation(t, env, "mode=daily&limit=10&offset=4&track=false")
	if offset.Offset != 4 {
		t.Fatalf("offset = %d, want 4", offset.Offset)
	}
	if len(offset.Items) != 10 {
		t.Fatalf("items = %d, want 10", len(offset.Items))
	}
	fullOrder := dailyRecommendationOrder(full)
	offsetOrder := dailyRecommendationOrder(offset)
	allOrder := dailyRecommendationOrder(all)
	for position := range fullOrder {
		if fullOrder[position] != allOrder[position] {
			t.Fatalf("order = %v, want head of %v", fullOrder, allOrder)
		}
	}
	for position := range offsetOrder {
		if allOrder[position+4] != offsetOrder[position] {
			t.Fatalf("offset order = %v, want tail of %v", offsetOrder, allOrder)
		}
	}
	beyond := dailyRecommendation(t, env, "mode=daily&limit=10&offset=1000&track=false")
	if len(beyond.Items) != 0 {
		t.Fatalf("items = %d, want 0", len(beyond.Items))
	}
	scoped := dailyRecommendation(t, env, "mode=daily&library_id=lib2&track=false")
	if len(scoped.Items) != 0 {
		t.Fatalf("scoped items = %d, want 0", len(scoped.Items))
	}
}

func TestDailyRecommendationRejectsInvalidParameters(t *testing.T) {
	env := seedDailyTestEnv(t, 5)
	nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/recommendations?mode=daily&limit=0", "", nil, CodeOutOfRange)
	nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/recommendations?mode=daily&seed_limit=0", "", nil, CodeOutOfRange)
	nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/recommendations?mode=daily&user_id=missing-user", "", nil, CodeInvalidParam)
}

func TestDailyRotationIsDeterministic(t *testing.T) {
	pool := make([]index.RecommendResult, 0, 12)
	for position := 0; position < 12; position++ {
		pool = append(pool, index.RecommendResult{Item: model.Item{ID: fmt.Sprintf("item-%02d", position)}})
	}
	first := dailyRotation(pool, "2026-03-01", 8)
	second := dailyRotation(pool, "2026-03-01", 8)
	if len(first) != 8 || len(second) != 8 {
		t.Fatalf("length = %d and %d, want 8", len(first), len(second))
	}
	for position := range first {
		if first[position].Item.ID != second[position].Item.ID {
			t.Fatalf("order = %s and %s, want same", first[position].Item.ID, second[position].Item.ID)
		}
	}
	if dailyRotation(pool, "2026-03-02", 8)[0].Item.ID == first[0].Item.ID &&
		dailyRotation(pool, "2026-03-02", 8)[3].Item.ID == first[3].Item.ID {
		t.Fatalf("rotation did not change on the next day: %v", first)
	}
	if got := dailyRotation(pool, "2026-03-01", 100); len(got) != len(pool) {
		t.Fatalf("length = %d, want %d", len(got), len(pool))
	}
	if got := dailyRotation(pool, "2026-03-01", 0); got != nil {
		t.Fatalf("rotation = %v, want nil", got)
	}
	if got := dailyRotation(nil, "2026-03-01", 8); got != nil {
		t.Fatalf("rotation = %v, want nil", got)
	}
	if offset := dailyRotationOffset("2026-03-01", 0); offset != 0 {
		t.Fatalf("offset = %d, want 0", offset)
	}
	for window := 1; window < 40; window++ {
		offset := dailyRotationOffset("2026-03-01", window)
		if offset < 0 || offset >= window {
			t.Fatalf("offset = %d, want 0..%d", offset, window-1)
		}
	}
}

// dailyOrderKey 把条目顺序拼成可比较的字符串。
func dailyOrderKey(order []string) string {
	key := ""
	for _, id := range order {
		key += id + ","
	}
	return key
}
