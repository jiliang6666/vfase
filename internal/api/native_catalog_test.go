package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"testing"

	"vfast/internal/model"
	"vfast/internal/userstore"
)

func TestNativeCatalogClient(t *testing.T) {
	env := newNativeTestEnv(t)
	env.srv.cfg.Tokens.Admin = "native-admin"
	env.srv.cfg.Tokens.Read = "native-read"
	server := httptest.NewServer(env.srv.Handler())
	t.Cleanup(server.Close)
	base := server.URL + "/api/v1"
	userID := userstore.DefaultUserID
	env.addItem(t, model.Item{
		ID: "alpha", Name: "Alpha", CommunityRating: 8.25, RuntimeTicks: 800,
		DateCreated: "2025-12-01T00:00:00Z", PremiereDate: "2024-01-01T00:00:00Z",
		Overview: "overview", Genres: []string{"Drama"},
		People: []model.ItemPerson{{PersonID: "alice", Name: "Alice", Type: model.RoleActor}},
	})
	env.addItem(t, model.Item{ID: "beta", Name: "Beta", CommunityRating: 9.5, RuntimeTicks: 900, DateCreated: "2025-01-01T00:00:00Z"})
	gamma := env.addItem(t, model.Item{ID: "gamma", Name: "Gamma", CommunityRating: 9, RuntimeTicks: 700})
	env.addItem(t, model.Item{ID: "series", Type: model.TypeSeries})
	third, second := 3, 2
	env.addItem(t, model.Item{ID: "season-z", Type: model.TypeSeason, SeriesID: "series", SeasonNumber: &second})
	env.addItem(t, model.Item{ID: "season-a", Type: model.TypeSeason, SeriesID: "series", SeasonNumber: &third})
	env.addItem(t, model.Item{ID: "episode", Type: model.TypeEpisode, SeriesID: "series", SeasonID: "season-z"})
	if err := env.srv.users.PutUserData(context.Background(), model.UserData{
		UserID: userID, ItemID: "beta", IsFavorite: true, Played: true,
		LastPlayedDate: "2026-02-01T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.srv.users.PutUserData(context.Background(), model.UserData{
		UserID: userID, ItemID: "alpha", LastPlayedDate: "2026-01-01T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		query, want string
		total       int
	}{
		{"ids=beta,alpha,alpha,missing&sort=rating&order=desc&limit=1&offset=1&user_id=" + userID, "alpha", 2},
		{"type=movie&min_rating=8.5&max_rating=9.25&min_runtime_ticks=650&max_runtime_ticks=750&offset=0", "gamma", 1},
		{"ids=alpha,beta&sort=runtime&order=desc&offset=0", "beta", 2},
		{"ids=alpha,beta&sort=added&order=desc&offset=0", "alpha", 2},
		{"type=movie&favorite=true&played=true&offset=0&user_id=" + userID, "beta", 1},
		{"type=movie&played=false&offset=1&user_id=" + userID, "gamma", 2},
		{"type=movie&person_name=Alice&person_type=Actor&offset=0", "alpha", 1},
		{"type=movie&person_ids=alice&person_type=Actor&offset=0", "alpha", 1},
		{"type=movie&sort=played&order=desc&offset=0&user_id=" + userID, "beta", 3},
		{"type=movie&has_overview=true&offset=0", "alpha", 1},
		{"type=movie&has_subtitles=false&offset=0", "alpha", 3},
		{"type=movie&sort=premiere&order=desc&offset=0", "alpha", 3},
		{"type=movie&sort=name&order=asc&offset=0", "alpha", 3},
		{"type=movie&sort=random&offset=0", "alpha", 3},
		{"type=Season&offset=0", "season-a", 2},
		{"parent_id=series&sort=index&offset=0", "season-z", 2},
		{"parent_id=season-z&offset=0", "episode", 1},
		{"parent_id=missing&offset=0", "", 0},
	} {
		t.Run(test.query, func(t *testing.T) {
			_, body := doRequest(t, http.MethodGet, base+"/items?"+test.query, "native-read", "")
			page := decodeJSON[struct {
				Items []itemView
				Total *int
			}](t, body.Data)
			if body.Code != 0 || page.Total == nil || *page.Total != test.total ||
				(test.want == "" && len(page.Items) != 0) ||
				(test.want != "" && (len(page.Items) == 0 || page.Items[0].ID != test.want)) {
				t.Fatalf("unexpected item page: %s", body.Data)
			}
			if strings.Contains(test.query, "user_id=") && !strings.Contains(string(body.Data), `"user_data":`) {
				t.Fatalf("missing page user data: %s", body.Data)
			}
		})
	}
	for _, test := range []struct {
		query string
		code  int
	}{
		{"offset=0&cursor=invalid", CodePaginationConflict},
		{"offset=-1", CodeOutOfRange},
		{"offset=", CodeInvalidParam},
		{"favorite=true", CodeInvalidParam},
		{"played=maybe&user_id=" + userID, CodeInvalidParam},
		{"has_overview=maybe", CodeInvalidParam},
		{"sort=played", CodeInvalidParam},
		{"user_id=missing", CodeInvalidParam},
		{"min_rating=NaN", CodeInvalidParam},
		{"min_runtime_ticks=20&max_runtime_ticks=10", CodeOutOfRange},
	} {
		_, body := doRequest(t, http.MethodGet, base+"/items?"+test.query, "native-read", "")
		if body.Code != test.code {
			t.Errorf("%s returned code %d, want %d", test.query, body.Code, test.code)
		}
	}

	_, body := doRequest(t, http.MethodGet, base+"/items/beta/user-data?user_id="+userID, "native-read", "")
	if data := decodeJSON[model.UserData](t, body.Data); body.Code != 0 || !data.Played || !data.IsFavorite {
		t.Fatalf("unexpected user data: %s", body.Data)
	}
	_, body = doRequest(t, http.MethodDelete, base+"/items/gamma", "native-read", "")
	if body.Code != CodeForbidden {
		t.Fatalf("read token deleted media: code %d", body.Code)
	}
	_, body = doRequest(t, http.MethodDelete, base+"/items/series", "native-admin", "")
	if body.Code != CodeMethodNotAllowed {
		t.Fatalf("series deletion returned code %d", body.Code)
	}
	_, body = doRequest(t, http.MethodDelete, base+"/items/gamma", "native-admin", "")
	if body.Code != CodeOK {
		t.Fatalf("delete returned code %d", body.Code)
	}
	if _, err := os.Stat(gamma.Path); !os.IsNotExist(err) {
		t.Fatalf("deleted media still exists: %v", err)
	}
	_, body = doRequest(t, http.MethodGet, base+"/items/gamma", "native-read", "")
	if body.Code != CodeNotFound {
		t.Fatalf("deleted item still indexed: code %d", body.Code)
	}

	_, body = doRequest(t, http.MethodGet, base+"/items/alpha?view=playback_state&user_id="+userID, "native-read", "")
	var lightweight map[string]any
	if err := json.Unmarshal(body.Data, &lightweight); err != nil {
		t.Fatal(err)
	}
	if body.Code != 0 || len(lightweight) != 6 || lightweight["user_data"] == nil {
		t.Fatalf("unexpected playback projection: %s", body.Data)
	}
	_, body = doRequest(t, http.MethodGet, base+"/genres?library=lib&type=Movie", "native-read", "")
	if !strings.Contains(string(body.Data), `"value":"Drama"`) {
		t.Fatalf("filtered genres = %s", body.Data)
	}
	_, body = doRequest(t, http.MethodGet, base+"/people?person_type=Actor&favorite=false&offset=0&user_id="+userID, "native-read", "")
	if !strings.Contains(string(body.Data), `"name":"Alice"`) {
		t.Fatalf("actor list = %s", body.Data)
	}
	_, body = doRequest(t, http.MethodPut, base+"/people/alice/metadata", "native-admin",
		`{"overview":"updated","birth_date":"1990-01-02","tags":["lead"],"provider_ids":{"tmdb":"42"}}`)
	if body.Code != 0 {
		t.Fatalf("person metadata = %s", body.Data)
	}
	_, body = doRequest(t, http.MethodGet, base+"/people/alice", "native-read", "")
	if !strings.Contains(string(body.Data), `"overview":"updated"`) ||
		!strings.Contains(string(body.Data), `"tags":["lead"]`) ||
		!strings.Contains(string(body.Data), `"provider_ids":{"tmdb":"42"}`) {
		t.Fatalf("person metadata readback = %s", body.Data)
	}
	_, body = doRequest(t, http.MethodPut, base+"/people/alice/user-data", "native-admin",
		`{"is_favorite":true}`)
	if body.Code != 0 {
		t.Fatalf("person favorite = %s", body.Data)
	}
	_, body = doRequest(t, http.MethodGet, base+"/people?person_type=Actor&favorite=true&offset=0&user_id="+userID, "native-read", "")
	if !strings.Contains(string(body.Data), `"name":"Alice"`) {
		t.Fatalf("favorite actor list = %s", body.Data)
	}
}

func TestNativeCatalogErrorBranches(t *testing.T) {
	env := newNativeTestEnv(t)
	env.srv.cfg.Tokens.Admin = "native-admin"
	env.srv.cfg.Tokens.Read = "native-read"
	server := httptest.NewServer(env.srv.Handler())
	t.Cleanup(server.Close)
	base := server.URL + "/api/v1"
	env.addItem(t, model.Item{
		ID: "actor-movie", Name: "Actor Movie", Type: model.TypeMovie,
		People: []model.ItemPerson{{PersonID: "actor-id", Name: "Actor", Type: model.RoleActor}},
	})
	env.addItem(t, model.Item{
		ID: "director-only", Name: "Director Only", Type: model.TypeMovie,
		People: []model.ItemPerson{{PersonID: "director-id", Name: "Alice", Type: model.RoleDirector}},
	})
	env.addItem(t, model.Item{ID: "series", Type: model.TypeSeries})

	for _, test := range []struct {
		method, path, token, body string
		code                      int
	}{
		{http.MethodGet, "/items/missing?view=playback_state", "native-read", "", CodeNotFound},
		{http.MethodGet, "/items/missing?view=unknown", "native-read", "", CodeNotFound},
		{http.MethodGet, "/people/missing", "native-read", "", CodeNotFound},
		{http.MethodGet, "/people/missing/items", "native-read", "", CodeNotFound},
		{http.MethodGet, "/people/actor-id/items?limit=0", "native-read", "", CodeInvalidParam},
		{http.MethodGet, "/people/actor-id/items?user_id=missing", "native-read", "", CodeInvalidParam},
		{http.MethodGet, "/people?favorite=true", "native-read", "", CodeInvalidParam},
		{http.MethodGet, "/people?favorite=maybe&user_id=" + userstore.DefaultUserID, "native-read", "", CodeInvalidParam},
		{http.MethodGet, "/people/actor-id/user-data?user_id=missing", "native-read", "", CodeInvalidParam},
		{http.MethodPut, "/people/missing/metadata", "native-admin", `{"overview":"missing"}`, CodeNotFound},
		{http.MethodGet, "/genres?type=Bogus", "native-read", "", CodeInvalidParam},
		{http.MethodDelete, "/items/missing", "native-admin", "", CodeNotFound},
		{http.MethodGet, "/items/actor-movie?view=unknown", "native-read", "", CodeInvalidParam},
		{http.MethodDelete, "/items/actor-movie", "native-read", "", CodeForbidden},
		{http.MethodGet, "/people/missing/user-data", "native-read", "", CodeNotFound},
		{http.MethodPut, "/people/actor-id/metadata", "native-admin", "", CodeUnsupportedMedia},
		{http.MethodPut, "/people/actor-id/metadata", "native-admin", "{", CodeInvalidBody},
		{http.MethodPut, "/people/actor-id/metadata", "native-admin", `{"overview":1}`, CodeInvalidParam},
		{http.MethodPut, "/people/actor-id/metadata", "native-admin", `{"unknown":true}`, CodeInvalidBody},
		{http.MethodPut, "/people/actor-id/metadata", "native-admin", `{"tags":{}}`, CodeInvalidParam},
		{http.MethodPut, "/people/actor-id/metadata", "native-admin", `{"provider_ids":{"": "x"}}`, CodeInvalidParam},
		{http.MethodPut, "/people/actor-id/user-data", "native-admin", `{"unknown":true}`, CodeInvalidBody},
		{http.MethodPut, "/people/actor-id/user-data", "native-admin", `{"rating":0}`, CodeInvalidParam},
		{http.MethodPut, "/people/actor-id/user-data", "native-admin", `{"user_id":1}`, CodeInvalidParam},
		{http.MethodPut, "/people/actor-id/user-data", "native-admin", `{"playback_position_ticks":-1}`, CodeInvalidParam},
		{http.MethodPut, "/people/actor-id/user-data", "native-admin", `{"playback_position_ticks":"1"}`, CodeInvalidParam},
		{http.MethodPut, "/people/actor-id/user-data", "native-admin", `{"played":"yes"}`, CodeInvalidParam},
		{http.MethodPut, "/people/actor-id/user-data", "native-admin", `{"is_favorite":"yes"}`, CodeInvalidParam},
		{http.MethodPut, "/people/actor-id/user-data", "native-admin", `{"play_count":-1}`, CodeInvalidParam},
		{http.MethodPut, "/people/actor-id/user-data", "native-admin", `{"play_count":"1"}`, CodeInvalidParam},
		{http.MethodPut, "/people/actor-id/user-data", "native-admin", `{"last_played_date":"not-a-date"}`, CodeInvalidParam},
		{http.MethodPut, "/people/actor-id/user-data", "native-admin", `{"last_played_date":1}`, CodeInvalidParam},
		{http.MethodPut, "/people/actor-id/user-data", "native-admin", `{}`, CodeInvalidParam},
		{http.MethodGet, "/items/missing/user-data", "native-read", "", CodeNotFound},
		{http.MethodGet, "/items/actor-movie/user-data?user_id=missing", "native-read", "", CodeInvalidParam},
	} {
		_, body := doRequest(t, test.method, base+test.path, test.token, test.body)
		if body.Code != test.code {
			t.Errorf("%s %s returned code %d, want %d: %s", test.method, test.path, body.Code, test.code, body.Data)
		}
	}

	_, body := doRequest(t, http.MethodGet, base+"/people/actor-id/user-data?user_id="+userstore.DefaultUserID, "native-read", "")
	if body.Code != 0 || !strings.Contains(string(body.Data), `"item_id":"actor-id"`) {
		t.Fatalf("person user data = %s", body.Data)
	}
	_, body = doRequest(t, http.MethodGet, base+"/genres?library=lib&type=Movie", "native-read", "")
	if body.Code != 0 {
		t.Fatalf("filtered genres = %s", body.Data)
	}
	for _, path := range []string{
		"/people/actor-id?user_id=" + userstore.DefaultUserID,
		"/people/actor-id/items?user_id=" + userstore.DefaultUserID,
		"/items/actor-movie/user-data?user_id=" + userstore.DefaultUserID,
		"/items/actor-id/user-data?user_id=" + userstore.DefaultUserID,
	} {
		_, body = doRequest(t, http.MethodGet, base+path, "native-read", "")
		if body.Code != 0 {
			t.Fatalf("GET %s = %s", path, body.Data)
		}
	}
	for path, want := range map[string]bool{
		"/items/actor-movie": true,
		"/items/series":      false,
	} {
		_, body = doRequest(t, http.MethodGet, base+path, "native-admin", "")
		if body.Code != 0 || !strings.Contains(string(body.Data), `"can_delete":`+strconv.FormatBool(want)) {
			t.Fatalf("GET %s can_delete = %s", path, body.Data)
		}
	}
	_, body = doRequest(t, http.MethodGet, base+"/items/actor-movie", "native-read", "")
	if body.Code != 0 || !strings.Contains(string(body.Data), `"can_delete":false`) {
		t.Fatalf("read-token can_delete = %s", body.Data)
	}
	_, body = doRequest(t, http.MethodGet, base+"/items/actor-movie/user-data", "native-read", "")
	if body.Code != 0 {
		t.Fatalf("default item user data = %s", body.Data)
	}
	for _, query := range []string{
		"type=movie&person_ids=director-id",
		"type=movie&person_name=Alice",
	} {
		_, body = doRequest(t, http.MethodGet, base+"/items?"+query, "native-read", "")
		if body.Code != 0 || strings.Contains(string(body.Data), `"id":"director-only"`) {
			t.Fatalf("non-actor person filter %q = %s", query, body.Data)
		}
	}
	_, body = doRequest(t, http.MethodGet, base+"/items?type=movie&person_ids=director-id&person_type=Director", "native-read", "")
	if body.Code != 0 || !strings.Contains(string(body.Data), `"id":"director-only"`) {
		t.Fatalf("explicit director filter = %s", body.Data)
	}
	scanner := env.srv.scanner
	env.srv.scanner = nil
	_, body = doRequest(t, http.MethodPut, base+"/people/actor-id/metadata", "native-admin", `{"overview":"scanner missing"}`)
	env.srv.scanner = scanner
	if body.Code != CodeInternal {
		t.Fatalf("person metadata without scanner = %s", body.Data)
	}

	outside := env.addItem(t, model.Item{ID: "outside"})
	outside.Path = t.TempDir() + "/outside.mkv"
	outside.Sources = nil
	if err := env.store.UpsertItems(context.Background(), []model.Item{outside}); err != nil {
		t.Fatal(err)
	}
	if err := env.srv.ReloadIndex(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, body = doRequest(t, http.MethodDelete, base+"/items/outside", "native-admin", "")
	if body.Code != CodeForbidden {
		t.Fatalf("outside path delete = %s", body.Data)
	}
	_, body = doRequest(t, http.MethodGet, base+"/items/outside", "native-admin", "")
	if body.Code != 0 || !strings.Contains(string(body.Data), `"can_delete":false`) {
		t.Fatalf("outside can_delete = %s", body.Data)
	}
	noPath := env.addItem(t, model.Item{ID: "no-path"})
	noPath.Path, noPath.Sources = "", nil
	if err := env.store.UpsertItems(context.Background(), []model.Item{noPath}); err != nil {
		t.Fatal(err)
	}
	if err := env.srv.ReloadIndex(context.Background()); err != nil {
		t.Fatal(err)
	}
	_, body = doRequest(t, http.MethodGet, base+"/items/no-path", "native-admin", "")
	if body.Code != 0 || !strings.Contains(string(body.Data), `"can_delete":false`) {
		t.Fatalf("no-path can_delete = %s", body.Data)
	}
	_, body = doRequest(t, http.MethodDelete, base+"/items/no-path", "native-admin", "")
	if body.Code != CodeNotFound {
		t.Fatalf("no-path delete = %s", body.Data)
	}
	missing := env.addItem(t, model.Item{ID: "missing-file"})
	if err := os.Remove(missing.Path); err != nil {
		t.Fatal(err)
	}
	_, body = doRequest(t, http.MethodGet, base+"/items/missing-file", "native-admin", "")
	if body.Code != 0 || !strings.Contains(string(body.Data), `"can_delete":true`) {
		t.Fatalf("missing-file can_delete = %s", body.Data)
	}
	_, body = doRequest(t, http.MethodDelete, base+"/items/missing-file", "native-admin", "")
	if body.Code != 0 {
		t.Fatalf("missing file delete = %s", body.Data)
	}
	env.addItem(t, model.Item{ID: "unknown-library", LibraryID: "unknown"})
	_, body = doRequest(t, http.MethodGet, base+"/items/unknown-library", "native-admin", "")
	if body.Code != 0 || !strings.Contains(string(body.Data), `"can_delete":false`) {
		t.Fatalf("unknown-library can_delete = %s", body.Data)
	}
	_, body = doRequest(t, http.MethodDelete, base+"/items/unknown-library", "native-admin", "")
	if body.Code != CodeNotFound {
		t.Fatalf("unknown-library delete = %s", body.Data)
	}
	directory := env.addItem(t, model.Item{ID: "directory-path"})
	if err := os.Remove(directory.Path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(directory.Path, 0o755); err != nil {
		t.Fatal(err)
	}
	_, body = doRequest(t, http.MethodGet, base+"/items/directory-path", "native-admin", "")
	if body.Code != 0 || !strings.Contains(string(body.Data), `"can_delete":false`) {
		t.Fatalf("directory can_delete = %s", body.Data)
	}
	_, body = doRequest(t, http.MethodDelete, base+"/items/directory-path", "native-admin", "")
	if body.Code != CodeForbidden {
		t.Fatalf("directory delete = %s", body.Data)
	}
}
