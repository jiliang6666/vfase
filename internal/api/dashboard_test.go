package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/userstore"
)

func TestOverviewAndMovieRecords(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	item := env.srv.currentIndex().AllItems()[0]
	if err := env.srv.users.PutUserData(context.Background(), model.UserData{
		UserID: userstore.DefaultUserID, ItemID: item.ID, PlaybackPositionTicks: item.RuntimeTicks / 2,
		PlayCount: 2, IsFavorite: true, LastPlayedDate: "2026-01-01T00:00:00Z",
	}); err != nil {
		t.Fatal(err)
	}
	_, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/overview", "read-token", "")
	var overview struct {
		Items     int `json:"items"`
		Movies    int `json:"movies"`
		Actors    int `json:"actors"`
		Tags      int `json:"tags"`
		Studios   int `json:"studios"`
		Favorites int `json:"favorites"`
		Resume    int `json:"resume"`
		Years     []struct {
			Name  string
			Count int
		}
		Libraries []struct {
			ID, Name      string
			Items, Movies int
		}
	}
	if err := json.Unmarshal(body.Data, &overview); err != nil {
		t.Fatal(err)
	}
	if overview.Items != 1 || overview.Movies != 1 || overview.Actors != 1 ||
		overview.Tags != len(env.srv.currentIndex().Values("tags")) || overview.Studios != 1 ||
		overview.Favorites != 1 || overview.Resume != 1 ||
		len(overview.Years) != 1 || overview.Years[0].Name == "" ||
		len(overview.Libraries) != 1 || overview.Libraries[0].Movies != 1 {
		t.Fatalf("overview = %+v", overview)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/movies?favorite=true&sort=progress", "read-token", "")
	var movies struct {
		Items []struct {
			ID       string         `json:"id"`
			Progress float64        `json:"progress_pct"`
			UserData model.UserData `json:"user_data"`
		}
		Summary map[string]int
	}
	if err := json.Unmarshal(body.Data, &movies); err != nil {
		t.Fatal(err)
	}
	if len(movies.Items) != 1 || movies.Items[0].ID != item.ID || movies.Items[0].Progress != 50 ||
		movies.Items[0].UserData.PlayCount != 2 || movies.Summary["favorites"] != 1 {
		t.Fatalf("movies = %+v", movies)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/movies?watched=true", "read-token", "")
	if err := json.Unmarshal(body.Data, &movies); err != nil || len(movies.Items) != 0 {
		t.Fatalf("watched filter = %+v %v", movies, err)
	}

	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/users", "read-token", "")
	var users struct {
		Items []struct{ ID, Name string }
	}
	if err := json.Unmarshal(body.Data, &users); err != nil || len(users.Items) == 0 ||
		users.Items[0].ID != userstore.DefaultUserID {
		t.Fatalf("users = %+v %v", users, err)
	}

	for _, check := range []struct {
		method, token, payload string
		code                   int
	}{
		{http.MethodPut, "read-token", `{"played":true}`, CodeForbidden},
		{http.MethodPut, "admin-token", `{"user_id":"missing","played":true}`, CodeInvalidParam},
		{http.MethodPut, "admin-token", `{}`, CodeInvalidParam},
		{http.MethodPut, "admin-token", `{"last_played_date":"bad"}`, CodeInvalidParam},
		{http.MethodPut, "admin-token", `{"play_count":-1}`, CodeInvalidParam},
	} {
		_, body = doRequest(t, check.method, env.server.URL+"/api/v1/movies/"+item.ID, check.token, check.payload)
		if body.Code != check.code {
			t.Fatalf("movie update %s = %d/%+v, want %d", check.payload, body.Code, body, check.code)
		}
	}
	_, body = doRequest(t, http.MethodPut, env.server.URL+"/api/v1/movies/missing", "admin-token", `{"played":true}`)
	if body.Code != CodeNotFound {
		t.Fatalf("missing movie update = %+v", body)
	}
	payload := fmt.Sprintf(`{"user_id":%q,"playback_position_ticks":1200000000,"played":false,`+
		`"is_favorite":false,"play_count":4,"last_played_date":"2026-02-03T04:05:06Z"}`,
		userstore.DefaultUserID)
	_, body = doRequest(t, http.MethodPut, env.server.URL+"/api/v1/movies/"+item.ID, "admin-token", payload)
	if body.Code != CodeOK {
		t.Fatalf("movie update = %+v", body)
	}
	var updated struct {
		UserData model.UserData `json:"user_data"`
	}
	if err := json.Unmarshal(body.Data, &updated); err != nil || updated.UserData.PlayCount != 4 ||
		updated.UserData.PlaybackPositionTicks != 1200000000 || updated.UserData.IsFavorite ||
		updated.UserData.LastPlayedDate != "2026-02-03T04:05:06Z" {
		t.Fatalf("updated movie = %+v, %v", updated, err)
	}
}

func TestContentStatisticsEndpoints(t *testing.T) {
	env := newTestEnv(t)
	env.srv.index.Store(index.Build([]model.Item{
		{ID: "legacy-1", LibraryID: "lib", Type: model.TypeMovie, Name: "第 01 集", Folder: "/tv/show", Path: "/tv/show/第 01 集.mkv"},
		{ID: "legacy-2", LibraryID: "lib", Type: model.TypeMovie, Name: "第 02 集", Folder: "/tv/show", Path: "/tv/show/第 02 集.mkv"},
		{ID: "standalone", LibraryID: "lib", Type: model.TypeMovie, Name: "Standalone", Folder: "/movies/standalone", Path: "/movies/standalone/Standalone.mkv"},
		{ID: "series", LibraryID: "lib", Type: model.TypeSeries, Name: "Typed Show", Folder: "/tv/typed"},
		{ID: "episode-1", LibraryID: "lib", Type: model.TypeEpisode, Series: "Typed Show", Name: "Pilot", Folder: "/tv/typed/Season 1", Path: "/tv/typed/Season 1/E01.mkv"},
		{ID: "episode-2", LibraryID: "lib", Type: model.TypeEpisode, Series: "Typed Show", Name: "Second", Folder: "/tv/typed/Season 1", Path: "/tv/typed/Season 1/E02.mkv"},
		{ID: "movie", LibraryID: "lib", Type: model.TypeMovie, Name: "Movie", Folder: "/movies/movie", Path: "/movies/movie/Movie.mkv"},
	}, nil))

	_, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/status", "read-token", "")
	var status struct {
		Items         int `json:"items"`
		PlayableItems int `json:"playable_items"`
		Titles        int `json:"titles"`
	}
	if err := json.Unmarshal(body.Data, &status); err != nil {
		t.Fatal(err)
	}
	if status.Items != 7 || status.PlayableItems != 6 || status.Titles != 4 {
		t.Fatalf("status content stats = %+v", status)
	}

	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/overview", "read-token", "")
	var overview overviewData
	if err := json.Unmarshal(body.Data, &overview); err != nil {
		t.Fatal(err)
	}
	if overview.Items != 7 || overview.PlayableItems != 6 || overview.Titles != 4 ||
		len(overview.Libraries) != 1 || overview.Libraries[0].PlayableItems != 6 ||
		overview.Libraries[0].Titles != 4 {
		t.Fatalf("overview content stats = %+v", overview)
	}

	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/libraries/lib/stats", "read-token", "")
	var library struct {
		Items         int `json:"items"`
		PlayableItems int `json:"playable_items"`
		Titles        int `json:"titles"`
	}
	if err := json.Unmarshal(body.Data, &library); err != nil {
		t.Fatal(err)
	}
	if library.Items != 7 || library.PlayableItems != 6 || library.Titles != 4 {
		t.Fatalf("library content stats = %+v", library)
	}

	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/settings", "admin-token", "")
	var settings struct {
		Runtime struct {
			Items         int `json:"items"`
			PlayableItems int `json:"playable_items"`
			Titles        int `json:"titles"`
		} `json:"runtime"`
	}
	if err := json.Unmarshal(body.Data, &settings); err != nil {
		t.Fatal(err)
	}
	if settings.Runtime.Items != 7 || settings.Runtime.PlayableItems != 6 || settings.Runtime.Titles != 4 {
		t.Fatalf("settings content stats = %+v", settings.Runtime)
	}
}

func TestSchedulesStatusManualRunAndHistory(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	_, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/schedules", "read-token", "")
	var before struct {
		Items []struct {
			Name    string `json:"name"`
			History []struct{ Status string }
		}
	}
	if err := json.Unmarshal(body.Data, &before); err != nil || len(before.Items) != 2 {
		t.Fatalf("schedules = %+v %v", before, err)
	}
	resp, body := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/schedules/analysis/run", "admin-token", "{}")
	if resp.StatusCode != 200 || body.Code != 0 {
		t.Fatalf("manual run = %d %+v", resp.StatusCode, body)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/schedules", "read-token", "")
	var after struct {
		Items []struct {
			Name    string `json:"name"`
			History []struct {
				Trigger string `json:"trigger"`
				Status  string `json:"status"`
				Message string `json:"message"`
			} `json:"history"`
		}
	}
	if err := json.Unmarshal(body.Data, &after); err != nil {
		t.Fatal(err)
	}
	for _, item := range after.Items {
		if item.Name == "analysis" && len(item.History) > 0 &&
			item.History[0].Trigger == "manual" && item.History[0].Status == "queued" {
			return
		}
	}
	t.Fatalf("manual history missing: %+v", after)
}

func TestScheduleRunAuthorizationConflictAndStoreFailure(t *testing.T) {
	env := newTestEnv(t)
	base := env.server.URL
	for _, check := range []struct {
		path, token  string
		status, code int
	}{
		{"/api/v1/schedules/missing/run", "admin-token", http.StatusNotFound, CodeNotFound},
		{"/api/v1/schedules/scan/run", "read-token", http.StatusForbidden, CodeForbidden},
	} {
		resp, body := doRequest(t, http.MethodPost, base+check.path, check.token, `{}`)
		if resp.StatusCode != check.status || body.Code != check.code {
			t.Fatalf("%s = %d/%d", check.path, resp.StatusCode, body.Code)
		}
	}
	env.srv.scheduleMu.Lock()
	task := env.srv.schedules["scan"]
	task.status.Running = true
	env.srv.schedules["scan"] = task
	env.srv.scheduleMu.Unlock()
	resp, body := doRequest(t, http.MethodPost, base+"/api/v1/schedules/scan/run", "admin-token", `{}`)
	if resp.StatusCode != http.StatusConflict || body.Code != CodeConflict {
		t.Fatalf("busy schedule = %d/%d", resp.StatusCode, body.Code)
	}

	if err := env.srv.users.Close(); err != nil {
		t.Fatal(err)
	}
	resp, body = doRequest(t, http.MethodGet, base+"/api/v1/schedules", "read-token", "")
	if resp.StatusCode != http.StatusInternalServerError || body.Code != CodeInternal {
		t.Fatalf("schedules with closed store = %d/%d", resp.StatusCode, body.Code)
	}
}
