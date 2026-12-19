package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/userstore"
)

func seedScrapeNativeAPIFixture(t *testing.T) (*testEnv, string) {
	t.Helper()
	env := newTestEnv(t)
	ctx := context.Background()
	userID := userstore.DefaultUserID

	libBRoot := filepath.Join(filepath.Dir(env.root), "media-b")
	if err := os.MkdirAll(libBRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	resp, body := doRequest(t, http.MethodPut, env.server.URL+"/api/v1/library-settings/lib-b", "admin-token",
		`{"name":"Lib B","enabled":true,"roots":["`+filepath.ToSlash(libBRoot)+`"]}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("register lib-b failed: status=%d code=%d msg=%s", resp.StatusCode, body.Code, body.Message)
	}

	now := time.Now().UTC()
	d1 := now.Add(-1 * 24 * time.Hour).Format(time.RFC3339)
	d2 := now.Add(-2 * 24 * time.Hour).Format(time.RFC3339)
	d3 := now.Add(-3 * 24 * time.Hour).Format(time.RFC3339)
	d4 := now.Add(-4 * 24 * time.Hour).Format(time.RFC3339)
	d5 := now.Add(-5 * 24 * time.Hour).Format(time.RFC3339)

	items := []model.Item{
		{
			ID: "ns-m1", LibraryID: "lib", Type: model.TypeMovie,
			Name: "Alpha", OriginalTitle: "ABC-101", SortName: "Alpha",
			Overview: "Fav watched seed action movie", ProductionYear: 2024,
			PremiereDate: "2024-06-01", CommunityRating: 8.8, RuntimeTicks: 36_000_000_000,
			Path: "/media/lib/ABC-101/ABC-101.mp4", DateCreated: d4,
			Genres: []string{"Action"}, Tags: []string{"4K", "Spotlight"}, Studios: []string{"StudioA"},
			ProviderIDs: map[string]string{"code": "ABC-101"},
			People: []model.ItemPerson{
				{PersonID: "act-a", Name: "Alice Star", Type: model.RoleActor},
				{PersonID: "dir-1", Name: "Director Fav", Type: model.RoleDirector},
			},
		},
		{
			ID: "ns-m2", LibraryID: "lib", Type: model.TypeMovie,
			Name: "Alpha Sequel", OriginalTitle: "ABC-102", SortName: "Alpha Sequel",
			Overview: "Unwatched action candidate in lib", ProductionYear: 2020,
			PremiereDate: "2020-05-01", CommunityRating: 8.5, RuntimeTicks: 36_000_000_000,
			Path: "/media/lib/ABC-102/ABC-102.mp4", DateCreated: d1,
			Genres: []string{"Action"}, Tags: []string{"4K"}, Studios: []string{"StudioA"},
			ProviderIDs: map[string]string{"code": "ABC-102"},
			People: []model.ItemPerson{
				{PersonID: "act-a", Name: "Alice Star", Type: model.RoleActor},
			},
		},
		{
			ID: "ns-m3", LibraryID: "lib-b", Type: model.TypeMovie,
			Name: "The Alpha Documentary", OriginalTitle: "XYZ-201", SortName: "The Alpha Documentary",
			Overview: "Resume unwatched movie in lib-b with rare keyword zephyr", ProductionYear: 2021,
			PremiereDate: "2021-03-01", CommunityRating: 8.1, RuntimeTicks: 36_000_000_000,
			Path: "/media/lib-b/XYZ-201/XYZ-201.mp4", DateCreated: d2,
			Genres: []string{"Drama"}, Tags: []string{"Indie"}, Studios: []string{"StudioB"},
			ProviderIDs: map[string]string{"code": "XYZ-201"},
			People: []model.ItemPerson{
				{PersonID: "act-b", Name: "Bob OnlyB", Type: model.RoleActor},
			},
		},
		{
			ID: "ns-m4", LibraryID: "lib-b", Type: model.TypeMovie,
			Name: "Classic Gem", OriginalTitle: "GEM-301", SortName: "Classic Gem",
			Overview: "Old high-rated classic starring Alice", ProductionYear: 2018,
			PremiereDate: "2018-01-01", CommunityRating: 9.2, RuntimeTicks: 36_000_000_000,
			Path: "/media/lib-b/sub/GEM-301.mp4", DateCreated: d3,
			Genres: []string{"Romance"}, Tags: []string{"Classic"}, Studios: []string{"StudioC"},
			ProviderIDs: map[string]string{"code": "GEM-301"},
			People: []model.ItemPerson{
				{PersonID: "act-a", Name: "Alice Star", Type: model.RoleActor},
				{PersonID: "act-b", Name: "Bob OnlyB", Type: model.RoleActor},
			},
		},
		{
			ID: "ns-m5", LibraryID: "lib-b", Type: model.TypeMovie,
			Name: "Diverse Pick", OriginalTitle: "DIV-401", SortName: "Diverse Pick",
			Overview: "Totally different genre comedy", ProductionYear: 2025,
			PremiereDate: "2025-02-01", CommunityRating: 6.5, RuntimeTicks: 36_000_000_000,
			Path: "/media/lib-b2/DIV-401.mp4", DateCreated: d5,
			Genres: []string{"Comedy"}, Tags: []string{"Light"}, Studios: []string{"StudioD"},
			ProviderIDs: map[string]string{"code": "DIV-401"},
			People: []model.ItemPerson{
				{PersonID: "act-c", Name: "Alice Prefix", Type: model.RoleActor},
			},
		},
		{
			ID: "ns-ep1", LibraryID: "lib", Type: model.TypeEpisode,
			Name: "Alpha Episode 1", ProductionYear: 2024,
			Path: "/media/lib/Series/S01E01.mp4", DateCreated: d1,
			RuntimeTicks: 18_000_000_000,
			People: []model.ItemPerson{
				{PersonID: "act-a", Name: "Alice Star", Type: model.RoleActor},
			},
		},
	}
	people := []model.Person{
		{
			ID: "act-a", Name: "Alice Star", OriginalName: "アリス",
			Overview: "Top star bio", BirthDate: "1995-05-01", Gender: "Female",
			ImagePath: "/tmp/alice.jpg", Tags: []string{"VIP", "Star"}, UpdatedAt: 1760000100,
		},
		{
			ID: "act-b", Name: "Bob OnlyB", OriginalName: "ボブ",
			Overview: "Only in lib-b", Tags: []string{"zephyr-actor"}, UpdatedAt: 1760000200,
		},
		{
			ID: "act-c", Name: "Alice Prefix", OriginalName: "Alice",
			Overview: "Has Alice in original name", UpdatedAt: 1760000300,
		},
		{
			ID: "dir-1", Name: "Director Fav", Overview: "Director bio", UpdatedAt: 1760000400,
		},
	}
	env.srv.index.Store(index.Build(items, people))

	r5 := 5.0
	for _, ud := range []model.UserData{
		{UserID: userID, ItemID: "ns-m1", Played: true, IsFavorite: true, PlayCount: 4, Rating: &r5, LastPlayedDate: d1},
		{UserID: userID, ItemID: "ns-m3", Played: false, PlaybackPositionTicks: 9_000_000_000, PlayCount: 1, LastPlayedDate: d2},
		{UserID: userID, ItemID: "ns-ep1", Played: false, PlaybackPositionTicks: 4_500_000_000, PlayCount: 1, LastPlayedDate: d1},
		{UserID: userID, ItemID: "act-a", IsFavorite: true},
		{UserID: userID, ItemID: "dir-1", IsFavorite: true},
	} {
		if err := env.srv.users.PutUserData(ctx, ud); err != nil {
			t.Fatal(err)
		}
	}
	insertWatchStatisticsTestIntervals(t, &nativeTestEnv{srv: env.srv}, []watchStatisticsTestInterval{
		{UserID: userID, ItemID: "ns-m1", Milliseconds: 600_000},
		{UserID: userID, ItemID: "ns-m4", Milliseconds: 300_000},
	})
	return env, userID
}

func TestHandleHome(t *testing.T) {
	env, userID := seedScrapeNativeAPIFixture(t)

	// Cross-library aggregation
	resp, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/home?library=lib,lib-b&user_id="+userID, "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("home status=%d code=%d msg=%s", resp.StatusCode, body.Code, body.Message)
	}
	var payload nativeHomeResponse
	if err := json.Unmarshal(body.Data, &payload); err != nil {
		t.Fatalf("unmarshal home: %v", err)
	}
	if payload.Stats.TotalItems != 5 || payload.Stats.WatchedItems != 1 || payload.Stats.UnwatchedItems != 4 || payload.Stats.FavoriteItems != 1 || payload.Stats.ResumeCount != 1 {
		t.Fatalf("unexpected stats: %+v", payload.Stats)
	}
	if len(payload.LatestUnwatched) != 4 || payload.LatestUnwatched[0].ID != "ns-m2" || payload.LatestUnwatched[1].ID != "ns-m3" {
		t.Fatalf("unexpected latest_unwatched order: %+v", payload.LatestUnwatched)
	}
	if payload.LatestUnwatched[0].UserData == nil || payload.LatestUnwatched[0].CanDelete == nil {
		t.Fatalf("expected user_data and can_delete on home items")
	}
	if len(payload.RecentlyPlayed) != 2 || payload.RecentlyPlayed[0].ID != "ns-m1" || payload.RecentlyPlayed[1].ID != "ns-m3" {
		t.Fatalf("unexpected recently_played: %+v", payload.RecentlyPlayed)
	}
	if len(payload.Resume) != 1 || payload.Resume[0].Item.ID != "ns-m3" || payload.Resume[0].ProgressPct != 25 {
		t.Fatalf("unexpected resume: %+v", payload.Resume)
	}

	// Scoped to single library + limit truncation
	resp, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/home?library=lib&limit=1&resume_limit=1", "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("home single lib failed: %d %d", resp.StatusCode, body.Code)
	}
	var single nativeHomeResponse
	_ = json.Unmarshal(body.Data, &single)
	if single.Stats.TotalItems != 2 || single.Stats.ResumeCount != 0 || len(single.LatestUnwatched) != 1 || single.LatestUnwatched[0].ID != "ns-m2" {
		t.Fatalf("unexpected single lib home: %+v", single)
	}

	// Type=Episode
	resp, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/home?type=Episode", "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("home episode failed: %d %d", resp.StatusCode, body.Code)
	}
	var ep nativeHomeResponse
	_ = json.Unmarshal(body.Data, &ep)
	if ep.Stats.TotalItems != 1 || ep.Stats.ResumeCount != 1 || len(ep.Resume) != 1 || ep.Resume[0].Item.ID != "ns-ep1" {
		t.Fatalf("unexpected episode home: %+v", ep)
	}

	// Error branches
	for _, tc := range []struct {
		query string
		code  int
	}{
		{"?library=missing", CodeLibraryNotFound},
		{"?user_id=no-such-user", CodeInvalidParam},
		{"?type=BadType", CodeInvalidParam},
		{"?limit=bad", CodeInvalidParam},
		{"?limit=201", CodeOutOfRange},
		{"?resume_limit=0", CodeOutOfRange},
	} {
		_, errBody := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/home"+tc.query, "read-token", "")
		if errBody.Code != tc.code {
			t.Fatalf("home %s code=%d want %d", tc.query, errBody.Code, tc.code)
		}
	}

	// Nil index guard
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/home", nil)
	(&Server{}).handleHome(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("nil index status=%d want 500", rec.Code)
	}
}

func TestHandleHomeMixedDateFormatsAndUpdatedAtFallback(t *testing.T) {
	env := newTestEnv(t)
	userID := userstore.DefaultUserID
	libBRoot := filepath.Join(filepath.Dir(env.root), "media-b-dates")
	if err := os.MkdirAll(libBRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	resp, body := doRequest(t, http.MethodPut, env.server.URL+"/api/v1/library-settings/lib-b", "admin-token",
		`{"name":"Lib B","enabled":true,"roots":["`+filepath.ToSlash(libBRoot)+`"]}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("register lib-b failed: status=%d code=%d msg=%s", resp.StatusCode, body.Code, body.Message)
	}
	items := []model.Item{
		{ID: "hm-space", LibraryID: "lib", Type: model.TypeMovie, Name: "Space Format", DateCreated: "2026-12-16 21:35:44", UpdatedAt: 100},
		{ID: "hm-notz", LibraryID: "lib", Type: model.TypeMovie, Name: "No TZ T Format", DateCreated: "2026-11-01T12:00:00", UpdatedAt: 100},
		{ID: "hm-rfc", LibraryID: "lib-b", Type: model.TypeMovie, Name: "RFC3339 Format", DateCreated: "2026-10-06T18:51:54Z", UpdatedAt: 100},
		{ID: "hm-fallback", LibraryID: "lib-b", Type: model.TypeMovie, Name: "UpdatedAt Fallback", UpdatedAt: 1797457168},
	}
	env.srv.index.Store(index.Build(items, nil))

	resp, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/home?library=lib,lib-b&user_id="+userID, "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("home status=%d code=%d msg=%s", resp.StatusCode, body.Code, body.Message)
	}
	var home nativeHomeResponse
	if err := json.Unmarshal(body.Data, &home); err != nil {
		t.Fatalf("unmarshal home: %v", err)
	}
	want := []string{"hm-fallback", "hm-space", "hm-notz", "hm-rfc"}
	if len(home.LatestUnwatched) != len(want) {
		t.Fatalf("latest_unwatched len=%d want %d", len(home.LatestUnwatched), len(want))
	}
	for i, id := range want {
		if home.LatestUnwatched[i].ID != id {
			t.Fatalf("latest_unwatched[%d]=%s want %s (full order: %+v)", i, home.LatestUnwatched[i].ID, id, []string{
				home.LatestUnwatched[0].ID, home.LatestUnwatched[1].ID, home.LatestUnwatched[2].ID, home.LatestUnwatched[3].ID,
			})
		}
	}
}

func TestHandleDiscovery(t *testing.T) {
	env, userID := seedScrapeNativeAPIFixture(t)

	// First call builds daily cache and returns deduplicated rows
	resp, body := doRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/discovery?library=lib,lib-b&user_id="+userID+"&limit=10&shuffle_seed=42&track=false",
		"read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("discovery failed: status=%d code=%d msg=%s", resp.StatusCode, body.Code, body.Message)
	}
	var first nativeDiscoveryResponse
	if err := json.Unmarshal(body.Data, &first); err != nil {
		t.Fatalf("unmarshal discovery: %v", err)
	}
	if first.Day == "" || first.SeedCount != 1 {
		t.Fatalf("unexpected discovery header: day=%q seed_count=%d", first.Day, first.SeedCount)
	}
	if len(first.Rewatch) != 1 || first.Rewatch[0].Item.ID != "ns-m1" {
		t.Fatalf("expected ns-m1 in rewatch, got %+v", first.Rewatch)
	}
	seen := map[string]string{}
	checkUnique := func(rowName string, rows []nativeRecommendationItemView) {
		for _, entry := range rows {
			if prev, dup := seen[entry.Item.ID]; dup {
				t.Fatalf("duplicate item %s in %s and %s", entry.Item.ID, prev, rowName)
			}
			seen[entry.Item.ID] = rowName
			if entry.Item.UserData == nil || entry.Item.CanDelete == nil {
				t.Fatalf("expected user_data and can_delete on %s item %s", rowName, entry.Item.ID)
			}
		}
	}
	checkUnique("daily", first.Daily)
	checkUnique("diverse", first.Diverse)
	checkUnique("rewatch", first.Rewatch)
	checkUnique("gems", first.Gems)
	if len(first.Daily)+len(first.Diverse)+len(first.Gems) == 0 {
		t.Fatalf("expected non-empty unwatched discovery rows")
	}

	// Second call hits daily cache and stays consistent
	resp, body = doRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/discovery?library=lib,lib-b&user_id="+userID+"&track=false",
		"read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("discovery second call failed: %d %d", resp.StatusCode, body.Code)
	}
	var second nativeDiscoveryResponse
	_ = json.Unmarshal(body.Data, &second)
	if len(second.Daily) != len(first.Daily) {
		t.Fatalf("daily cache mismatch: first=%d second=%d", len(first.Daily), len(second.Daily))
	}

	// Limit=1 caps every row so later rows still get remaining items
	resp, body = doRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/discovery?library=lib,lib-b&user_id="+userID+"&limit=1&track=false",
		"read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("discovery limit=1 failed: %d %d", resp.StatusCode, body.Code)
	}
	var capped nativeDiscoveryResponse
	_ = json.Unmarshal(body.Data, &capped)
	if len(capped.Daily) > 1 || len(capped.Diverse) > 1 || len(capped.Rewatch) > 1 || len(capped.Gems) > 1 {
		t.Fatalf("limit=1 not respected: daily=%d diverse=%d rewatch=%d gems=%d",
			len(capped.Daily), len(capped.Diverse), len(capped.Rewatch), len(capped.Gems))
	}

	// Error branches
	for _, tc := range []struct {
		query string
		code  int
	}{
		{"?library=missing", CodeLibraryNotFound},
		{"?user_id=missing", CodeInvalidParam},
		{"?min_rating=9", CodeInvalidParam},
		{"?limit=bad", CodeInvalidParam},
	} {
		_, errBody := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/discovery"+tc.query, "read-token", "")
		if errBody.Code != tc.code {
			t.Fatalf("discovery %s code=%d want %d", tc.query, errBody.Code, tc.code)
		}
	}

	// Nil index guard
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/discovery", nil)
	(&Server{}).handleDiscovery(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("nil index status=%d want 500", rec.Code)
	}
}

func TestHandleSearch(t *testing.T) {
	env, userID := seedScrapeNativeAPIFixture(t)

	// Ranking: exact ("Alpha") > prefix ("Alpha Sequel") > substring ("The Alpha Documentary")
	resp, body := doRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/search?q=Alpha&library=lib,lib-b&type=Movie&user_id="+userID,
		"read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("search failed: status=%d code=%d msg=%s", resp.StatusCode, body.Code, body.Message)
	}
	var payload nativeSearchResponse
	if err := json.Unmarshal(body.Data, &payload); err != nil {
		t.Fatalf("unmarshal search: %v", err)
	}
	if payload.TotalItems != 3 || len(payload.Items) != 3 {
		t.Fatalf("expected 3 items, got total=%d len=%d", payload.TotalItems, len(payload.Items))
	}
	if payload.Items[0].ID != "ns-m1" || payload.Items[1].ID != "ns-m2" || payload.Items[2].ID != "ns-m3" {
		t.Fatalf("unexpected ranking order: %s, %s, %s", payload.Items[0].ID, payload.Items[1].ID, payload.Items[2].ID)
	}
	if payload.Items[0].UserData == nil || !payload.Items[0].UserData.IsFavorite {
		t.Fatalf("expected user_data on search item")
	}

	// People ranking & library scoping: "Alice" exact match on OriginalName ("Alice" on act-c) vs prefix ("Alice Star")
	resp, body = doRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/search?q=Alice&library=lib,lib-b&person_type=Actor&user_id="+userID,
		"read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("search people failed: %d %d", resp.StatusCode, body.Code)
	}
	var peopleRes nativeSearchResponse
	_ = json.Unmarshal(body.Data, &peopleRes)
	if peopleRes.TotalPeople != 2 || peopleRes.People[0].ID != "act-c" || peopleRes.People[1].ID != "act-a" {
		t.Fatalf("unexpected people ranking: %+v", peopleRes.People)
	}
	if peopleRes.People[1].MovieCount != 3 || !peopleRes.People[1].HasImage || peopleRes.People[1].UserData == nil || !peopleRes.People[1].UserData.IsFavorite {
		t.Fatalf("unexpected act-a search view: %+v", peopleRes.People[1])
	}

	// Scoped to lib only: hides Bob OnlyB (only in lib-b) and updates act-a movie_count to 2
	resp, body = doRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/search?q=Bob&library=lib&person_type=Actor",
		"read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("search lib-scoped Bob failed: %d %d", resp.StatusCode, body.Code)
	}
	var scopedBob nativeSearchResponse
	_ = json.Unmarshal(body.Data, &scopedBob)
	if scopedBob.TotalPeople != 0 || scopedBob.TotalItems != 0 {
		t.Fatalf("Bob should not leak into lib: %+v", scopedBob)
	}

	// Metadata search (overview/tag) & zero limits
	resp, body = doRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/search?q=zephyr&movie_limit=5&actor_limit=5",
		"read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("search metadata failed: %d %d", resp.StatusCode, body.Code)
	}
	var metaRes nativeSearchResponse
	_ = json.Unmarshal(body.Data, &metaRes)
	if metaRes.TotalItems != 1 || metaRes.Items[0].ID != "ns-m3" || metaRes.TotalPeople != 1 || metaRes.People[0].ID != "act-b" {
		t.Fatalf("unexpected metadata search: %+v", metaRes)
	}

	// ProviderID exact code match & limit=0 skips section
	resp, body = doRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/search?q=GEM-301&item_limit=1&person_limit=0",
		"read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("search code failed: %d %d", resp.StatusCode, body.Code)
	}
	var codeRes nativeSearchResponse
	_ = json.Unmarshal(body.Data, &codeRes)
	if codeRes.TotalItems != 1 || codeRes.Items[0].ID != "ns-m4" || codeRes.TotalPeople != 0 {
		t.Fatalf("unexpected code search: %+v", codeRes)
	}

	// Error branches
	for _, tc := range []struct {
		query string
		code  int
	}{
		{"", CodeInvalidParam},
		{"?q=%20%20%20", CodeInvalidParam},
		{"?q=Alpha&library=missing", CodeLibraryNotFound},
		{"?q=Alpha&type=Bad", CodeInvalidParam},
		{"?q=Alpha&user_id=missing", CodeInvalidParam},
		{"?q=Alpha&item_limit=bad", CodeInvalidParam},
		{"?q=Alpha&item_limit=101", CodeOutOfRange},
		{"?q=Alpha&person_limit=-1", CodeOutOfRange},
	} {
		_, errBody := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/search"+tc.query, "read-token", "")
		if errBody.Code != tc.code {
			t.Fatalf("search %s code=%d want %d", tc.query, errBody.Code, tc.code)
		}
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/v1/search?q=a", nil)
	(&Server{}).handleSearch(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("nil index status=%d want 500", rec.Code)
	}
}

func TestPersonStatsItemsAndRankingsProfile(t *testing.T) {
	env, userID := seedScrapeNativeAPIFixture(t)

	// GET /api/v1/people/{id} with user_id across all libraries
	resp, body := doRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/people/act-a?user_id="+userID, "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("person detail failed: %d %d", resp.StatusCode, body.Code)
	}
	var pv personView
	if err := json.Unmarshal(body.Data, &pv); err != nil {
		t.Fatalf("unmarshal person: %v", err)
	}
	if pv.Stats == nil || pv.Stats.MovieCount != 3 || pv.Stats.TotalItemCount != 4 ||
		pv.Stats.PlayedMovieCount != 1 || pv.Stats.FavoriteMovieCount != 1 ||
		pv.Stats.PlayCount != 4 || pv.Stats.WatchedMilliseconds != 900_000 {
		t.Fatalf("unexpected person stats: %+v", pv.Stats)
	}

	// GET /api/v1/people/{id}?library=lib scoped
	resp, body = doRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/people/act-a?library=lib&user_id="+userID, "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("person lib-scoped failed: %d %d", resp.StatusCode, body.Code)
	}
	var pvLib personView
	_ = json.Unmarshal(body.Data, &pvLib)
	if pvLib.Stats == nil || pvLib.Stats.MovieCount != 2 || pvLib.Stats.TotalItemCount != 3 || pvLib.Stats.WatchedMilliseconds != 600_000 {
		t.Fatalf("unexpected lib-scoped person stats: %+v", pvLib.Stats)
	}

	// Error branch: unknown library on person detail
	_, errBody := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/people/act-a?library=missing", "read-token", "")
	if errBody.Code != CodeLibraryNotFound {
		t.Fatalf("person unknown library code=%d want 1700", errBody.Code)
	}

	// GET /api/v1/people/{id}/items?library=lib&limit=1 returns filtered items + total
	resp, body = doRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/people/act-a/items?library=lib&limit=1&user_id="+userID, "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("person items failed: %d %d", resp.StatusCode, body.Code)
	}
	var piResp struct {
		Items []itemView `json:"items"`
		Total int        `json:"total"`
	}
	_ = json.Unmarshal(body.Data, &piResp)
	if piResp.Total != 3 || len(piResp.Items) != 1 || piResp.Items[0].LibraryID != "lib" {
		t.Fatalf("unexpected person items response: %+v", piResp)
	}
	_, errBody = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/people/act-a/items?library=missing", "read-token", "")
	if errBody.Code != CodeLibraryNotFound {
		t.Fatalf("person items unknown library code=%d want 1700", errBody.Code)
	}

	// GET /api/v1/people/rankings includes profile fields
	_, _, rk := getActorRankingsResponse(t, env.server.URL+"/api/v1/people/rankings?user_id="+userID, "read-token")
	foundAlice := false
	for _, item := range rk.Items {
		if item.ID == "act-a" {
			foundAlice = true
			if item.Overview != "Top star bio" || item.BirthDate != "1995-05-01" || item.Gender != "Female" || len(item.Tags) != 2 || item.UpdatedAt != 1760000100 {
				t.Fatalf("missing profile fields on actor ranking item: %+v", item)
			}
		}
	}
	if !foundAlice {
		t.Fatalf("act-a not found in rankings: %+v", rk.Items)
	}
}

func TestFavoriteActorsOnlyResumeMultiLibAndLookupScope(t *testing.T) {
	env, userID := seedScrapeNativeAPIFixture(t)

	// GET /api/v1/items?favorite_actors_only=true&user_id=...
	resp, body := doRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/items?type=Movie&favorite_actors_only=true&user_id="+userID+"&with_total=true",
		"read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("favorite_actors_only failed: %d %d", resp.StatusCode, body.Code)
	}
	var itemsResp struct {
		Items []itemView `json:"items"`
		Total int        `json:"total"`
	}
	_ = json.Unmarshal(body.Data, &itemsResp)
	if itemsResp.Total != 3 || len(itemsResp.Items) != 3 {
		t.Fatalf("expected 3 movies with act-a, got total=%d len=%d", itemsResp.Total, len(itemsResp.Items))
	}
	// Error branches for favorite_actors_only
	_, errBody := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items?favorite_actors_only=true", "read-token", "")
	if errBody.Code != CodeInvalidParam {
		t.Fatalf("favorite_actors_only without user_id code=%d want 1001", errBody.Code)
	}
	_, errBody = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items?favorite_actors_only=maybe&user_id="+userID, "read-token", "")
	if errBody.Code != CodeInvalidParam {
		t.Fatalf("favorite_actors_only bad bool code=%d want 1001", errBody.Code)
	}

	// GET /api/v1/items/resume?library=lib,lib-b
	resp, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items/resume?library=lib,lib-b&user_id="+userID, "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("resume multi-lib failed: %d %d", resp.StatusCode, body.Code)
	}
	var resumeResp struct {
		Items []nativeResumeItem `json:"items"`
		Total int                `json:"total"`
	}
	_ = json.Unmarshal(body.Data, &resumeResp)
	if resumeResp.Total != 2 {
		t.Fatalf("expected 2 resume items across lib,lib-b, got %d", resumeResp.Total)
	}

	// POST /api/v1/items/lookup with library & path_prefix
	resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items/lookup", "read-token",
		`{"codes":["ABC-101","GEM-301","DIV-401"],"library":"lib-b","path_prefix":"/media/lib-b"}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("scoped lookup failed: %d %d msg=%s", resp.StatusCode, body.Code, body.Message)
	}
	var lookupResp struct {
		Items   []nativeLookupMatch   `json:"items"`
		Missing []nativeLookupMissing `json:"missing"`
	}
	_ = json.Unmarshal(body.Data, &lookupResp)
	// GEM-301 is in /media/lib-b/sub (matched); ABC-101 is in lib (filtered); DIV-401 is in /media/lib-b2 (boundary-safe filtered!)
	if len(lookupResp.Items) != 1 || lookupResp.Items[0].Item.ID != "ns-m4" || len(lookupResp.Missing) != 2 {
		t.Fatalf("unexpected scoped lookup result: items=%+v missing=%+v", lookupResp.Items, lookupResp.Missing)
	}

	// Error branches for lookup scope
	_, errBody = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items/lookup", "read-token",
		`{"codes":["ABC-101"],"library":"missing"}`)
	if errBody.Code != CodeLibraryNotFound {
		t.Fatalf("lookup unknown library code=%d want 1700", errBody.Code)
	}
	_, errBody = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items/lookup", "read-token",
		`{"codes":["ABC-101"],"path_prefix":123}`)
	if errBody.Code != CodeInvalidParam {
		t.Fatalf("lookup non-string path_prefix code=%d want 1001", errBody.Code)
	}
	_, errBody = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items/lookup", "read-token",
		`{"codes":["ABC-101"],"path_prefix":"`+strings.Repeat("a", 1025)+`"}`)
	if errBody.Code != CodeOutOfRange {
		t.Fatalf("lookup long path_prefix code=%d want 1002", errBody.Code)
	}
}
