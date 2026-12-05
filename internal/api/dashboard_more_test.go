package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/userstore"
)

func dashboardItems() []model.Item {
	return []model.Item{
		{
			ID: "m1", Type: model.TypeMovie, Name: "Alpha", SortName: "Alpha", LibraryID: "lib1",
			ProductionYear: 2014, RuntimeTicks: 100 * 60 * 10_000_000, CommunityRating: 9,
			Genres: []string{"Horror"}, Studios: []string{"Studio A"}, Tags: []string{"x"},
			People: []model.ItemPerson{{PersonID: "alice", Name: "Alice", Type: "actor"}},
		},
		{
			ID: "m2", Type: model.TypeMovie, Name: "Beta", SortName: "Beta", LibraryID: "lib2",
			ProductionYear: 2015, RuntimeTicks: 80 * 60 * 10_000_000, CommunityRating: 7,
			Genres: []string{"Drama"}, Studios: []string{"Studio B"},
			People: []model.ItemPerson{{PersonID: "bob", Name: "Bob", Type: "actor"}},
		},
		{
			ID: "m3", Type: model.TypeMovie, Name: "Gamma", SortName: "Gamma", LibraryID: "lib1",
			ProductionYear: 2014, Genres: []string{"Drama"},
			People: []model.ItemPerson{
				{PersonID: "alice", Name: "Alice", Type: "actor"},
				{PersonID: "alice", Name: "Alice", Type: "actor"},
			},
		},
		{ID: "s1", Type: model.TypeSeries, Name: "Series", LibraryID: "lib1", ProductionYear: 2014},
	}
}

func TestDashboardStatisticsHelpers(t *testing.T) {
	items := dashboardItems()
	movies := []model.Item{items[0], items[1], items[2]}
	if !movieMatches(items[0], "alpha") || !movieMatches(items[0], "horror") ||
		!movieMatches(items[0], "studio a") || movieMatches(items[0], "missing") {
		t.Fatal("movie search matching failed")
	}
	if len(movieYearCounts(movies)) != 2 || decadeCounts(movies)[0].Name != "2010s" {
		t.Fatalf("year/decade counts = %+v / %+v", movieYearCounts(movies), decadeCounts(movies))
	}
	if got := topActorCounts(items); len(got) != 2 || got[0].Name != "Alice" || got[0].Count != 2 {
		t.Fatalf("top actors = %+v", got)
	}
	if len(limitCounts([]dashboardCount{{Name: "a"}, {Name: "b"}}, 1)) != 1 ||
		len(limitCounts([]dashboardCount{{Name: "a"}}, 3)) != 1 {
		t.Fatal("limitCounts failed")
	}
	ratings := ratingCounts([]model.Item{
		{CommunityRating: 0}, {CommunityRating: 3}, {CommunityRating: 5}, {CommunityRating: 7}, {CommunityRating: 9},
	})
	runtimes := runtimeCounts([]model.Item{
		{}, {RuntimeTicks: 30 * 60 * 10_000_000}, {RuntimeTicks: 70 * 60 * 10_000_000},
		{RuntimeTicks: 100 * 60 * 10_000_000}, {RuntimeTicks: 150 * 60 * 10_000_000},
	})
	for _, bucket := range ratings {
		if bucket.Count != 1 {
			t.Fatalf("rating buckets = %+v", ratings)
		}
	}
	for _, bucket := range runtimes {
		if bucket.Count != 1 {
			t.Fatalf("runtime buckets = %+v", runtimes)
		}
	}
	if numericName("2010s") != 2010 || numericName("bad") != 0 {
		t.Fatal("numericName failed")
	}
	if compareInt(1, 2) >= 0 || compareInt(2, 1) <= 0 || compareInt64(2, 2) != 0 {
		t.Fatal("comparison helpers failed")
	}
	for _, check := range []struct {
		value string
		want  bool
		set   bool
	}{
		{"1", true, true}, {"true", true, true}, {"yes", true, true}, {"on", true, true},
		{"0", false, true}, {"false", false, true}, {"no", false, true}, {"off", false, true},
		{"", false, false}, {"maybe", false, false},
	} {
		got, ok := movieBool(check.value)
		if got != check.want || ok != check.set {
			t.Fatalf("movieBool(%q) = %v/%v", check.value, got, ok)
		}
	}
}

func TestSortMoviesAllModes(t *testing.T) {
	items := dashboardItems()[:3]
	data := map[string]model.UserData{
		"m1": {PlaybackPositionTicks: 20, PlayCount: 4, LastPlayedDate: "2026-01-03"},
		"m2": {PlaybackPositionTicks: 40, PlayCount: 2, LastPlayedDate: "2026-01-01"},
		"m3": {PlaybackPositionTicks: 10, PlayCount: 8, LastPlayedDate: "2026-01-02"},
	}
	for _, mode := range []string{"", "name", "year", "added", "progress", "play_count"} {
		for _, order := range []string{"asc", "desc"} {
			copyItems := append([]model.Item(nil), items...)
			sortMovies(copyItems, data, mode, order)
			if len(copyItems) != len(items) {
				t.Fatalf("sort %s/%s lost items", mode, order)
			}
		}
	}
	byName := append([]model.Item(nil), items...)
	sortMovies(byName, data, "name", "")
	if byName[0].Name != "Alpha" || byName[2].Name != "Gamma" {
		t.Fatalf("default name order = %+v", byName)
	}
}

func TestSortMoviesAddedUsesDateCreated(t *testing.T) {
	items := []model.Item{
		{ID: "old", Name: "Old", DateCreated: "2020-01-01T00:00:00Z", UpdatedAt: 300},
		{ID: "new", Name: "New", DateCreated: "2021-01-01T00:00:00Z", UpdatedAt: 100},
		{ID: "fallback", Name: "Fallback", UpdatedAt: 1_600_000_000},
	}
	sortMovies(items, nil, "added", "desc")
	if items[0].ID != "new" || items[1].ID != "fallback" || items[2].ID != "old" {
		t.Fatalf("added desc = %s, %s, %s", items[0].ID, items[1].ID, items[2].ID)
	}
}

func TestDashboardFiltersAndPagination(t *testing.T) {
	env := newTestEnv(t)
	items := dashboardItems()
	env.srv.index.Store(index.Build(items, []model.Person{{ID: "alice", Name: items[0].People[0].Name}}))
	defaultUser := userstore.DefaultUserID
	otherUser := "u2"
	for _, value := range []model.UserData{
		{UserID: defaultUser, ItemID: "m1", IsFavorite: true, PlaybackPositionTicks: 100},
		{UserID: defaultUser, ItemID: "m2", Played: true, PlayCount: 2},
		{UserID: defaultUser, ItemID: "m3", IsFavorite: true},
		{UserID: defaultUser, ItemID: "alice", IsFavorite: true},
		{UserID: otherUser, ItemID: "m2", IsFavorite: true},
	} {
		if err := env.srv.users.PutUserData(context.Background(), value); err != nil {
			t.Fatal(err)
		}
	}
	for _, query := range []struct {
		raw  string
		want int
	}{
		{"q=alpha", 1}, {"year=2014", 2}, {"genre=horror", 1}, {"studio=Studio%20A", 1},
		{"tag=x", 1}, {"library=lib2", 1}, {"favorite=true", 2}, {"resume=true", 1},
		{"status=watched", 1}, {"status=resume", 1}, {"status=unplayed", 1},
		{"watched=true", 1}, {"watched=false", 2}, {"limit=1&offset=1", 1},
		{"limit=-1", 3}, {"limit=999&offset=999", 0}, {"user_id=" + otherUser + "&favorite=true", 1},
		{"UserId=" + otherUser + "&favorite=true", 1},
		{"sort=name&order=asc", 3}, {"sort=play_count&order=desc", 3},
		{"sort=progress&order=asc", 3}, {"sort=unknown", 3},
	} {
		_, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/movies?"+query.raw, "read-token", "")
		var payload struct {
			Items   []map[string]any `json:"items"`
			Total   int              `json:"total"`
			Offset  int              `json:"offset"`
			UserID  string           `json:"user_id"`
			Summary map[string]int   `json:"summary"`
		}
		if err := json.Unmarshal(body.Data, &payload); err != nil {
			t.Fatal(err)
		}
		if len(payload.Items) != query.want {
			t.Fatalf("movies?%s count = %d, want %d; %s", query.raw, len(payload.Items), query.want, body.Data)
		}
		if payload.UserID == "" || payload.Summary == nil {
			t.Fatalf("movies?%s missing metadata: %s", query.raw, body.Data)
		}
	}
	_, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/overview?user_id="+otherUser, "read-token", "")
	var overview overviewData
	if err := json.Unmarshal(body.Data, &overview); err != nil {
		t.Fatal(err)
	}
	if overview.UserID != otherUser || overview.Favorites != 1 || overview.Movies != 3 ||
		len(overview.Years) != 2 || len(overview.Decades) != 1 || len(overview.TopActors) != 2 {
		t.Fatalf("overview by user = %+v", overview)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/overview?user_id="+defaultUser, "read-token", "")
	if err := json.Unmarshal(body.Data, &overview); err != nil {
		t.Fatal(err)
	}
	if overview.FavoriteActorCount != 1 || len(overview.FavoriteActors) != 1 ||
		overview.FavoriteActors[0] != items[0].People[0].Name {
		t.Fatalf("overview favorite actors = %+v", overview.FavoriteActors)
	}
	if overview.FavoriteMovieCount != 2 || len(overview.FavoriteMovies) != 2 {
		t.Fatalf("overview favorite movies = %+v", overview.FavoriteMovies)
	}
	resp, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/movies?status=invalid", "read-token", "")
	if resp.StatusCode != http.StatusBadRequest || body.Code != CodeInvalidParam {
		t.Fatalf("invalid movie status = %d/%d", resp.StatusCode, body.Code)
	}
}

func TestMovieUpdateValidationAndHistoryUsers(t *testing.T) {
	env := newTestEnv(t)
	items := dashboardItems()
	env.srv.index.Store(index.Build(items, nil))
	historyUser := "history-user"
	if _, err := env.srv.users.ImportHistory(context.Background(), []userstore.HistoryImport{{
		User: userstore.HistoryUser{ID: historyUser, Name: "Imported"},
	}}, userstore.HistoryAll); err != nil {
		t.Fatal(err)
	}
	_, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/users", "read-token", "")
	if !strings.Contains(string(body.Data), `"source":"local"`) ||
		!strings.Contains(string(body.Data), `"source":"jellyfin"`) ||
		!strings.Contains(string(body.Data), historyUser) {
		t.Fatalf("users merge = %s", body.Data)
	}

	for _, check := range []struct {
		method, path, ctype, payload string
		status, code                 int
	}{
		{http.MethodPut, "/api/v1/movies/m1", "text/plain", `{}`, http.StatusUnsupportedMediaType, CodeUnsupportedMedia},
		{http.MethodPut, "/api/v1/movies/m1", "application/json", `{`, http.StatusBadRequest, CodeInvalidBody},
		{http.MethodPut, "/api/v1/movies/m1", "application/json", `{}{}`, http.StatusBadRequest, CodeInvalidBody},
		{http.MethodPut, "/api/v1/movies/m1", "application/json", `{"extra":1}`, http.StatusBadRequest, CodeInvalidBody},
		{http.MethodPut, "/api/v1/movies/m1", "application/json", `{"playback_position_ticks":-1}`, http.StatusBadRequest, CodeInvalidParam},
		{http.MethodPut, "/api/v1/movies/m1", "application/json", `{"playback_position_ticks":999999999999999999}`, http.StatusBadRequest, CodeInvalidParam},
		{http.MethodPut, "/api/v1/movies/m1", "application/json", `{"play_count":1000001}`, http.StatusBadRequest, CodeInvalidParam},
		{http.MethodPut, "/api/v1/movies/s1", "application/json", `{"played":true}`, http.StatusNotFound, CodeNotFound},
	} {
		status, raw := doRawRequest(t, check.method, env.server.URL+check.path, "admin-token",
			check.ctype, strings.NewReader(check.payload))
		if status != check.status || raw.Code != check.code {
			t.Fatalf("%s %s = %d/%d, want %d/%d", check.method, check.path, status, raw.Code, check.status, check.code)
		}
	}
	oversized := `{"x":"` + strings.Repeat("x", 20<<10) + `"}`
	status, raw := doRawRequest(t, http.MethodPut, env.server.URL+"/api/v1/movies/m1",
		"admin-token", "application/json", strings.NewReader(oversized))
	if status != http.StatusRequestEntityTooLarge || raw.Code != CodeBodyTooLarge {
		t.Fatalf("oversized movie update = %d/%d", status, raw.Code)
	}

	_, body = doRequest(t, http.MethodPut, env.server.URL+"/api/v1/movies/m1", "admin-token",
		fmt.Sprintf(`{"user_id":%q,"playback_position_ticks":100,"played":true,"is_favorite":true,`+
			`"play_count":2,"last_played_date":"2026-01-01T00:00:00Z"}`, historyUser))
	if body.Code != CodeOK {
		t.Fatalf("played movie update code = %d: %s", body.Code, body.Data)
	}
	var updated struct {
		UserData model.UserData `json:"user_data"`
	}
	if err := json.Unmarshal(body.Data, &updated); err != nil || updated.UserData.PlaybackPositionTicks != 0 {
		t.Fatalf("played movie update = %s", body.Data)
	}
	_, body = doRequest(t, http.MethodPut, env.server.URL+"/api/v1/movies/m1", "admin-token",
		fmt.Sprintf(`{"user_id":%q,"last_played_date":""}`, historyUser))
	if body.Code != CodeOK || strings.Contains(string(body.Data), `"last_played_date"`) {
		t.Fatalf("clear last played = %s", body.Data)
	}
	value, err := env.srv.users.UserData(context.Background(), historyUser, "m1")
	if err != nil || value.LastPlayedDate != "" || !value.Played || !value.IsFavorite {
		t.Fatalf("stored history user data = %+v, %v", value, err)
	}
}
