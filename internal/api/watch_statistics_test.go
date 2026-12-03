package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"vfast/internal/model"
	"vfast/internal/userstore"
)

func TestWatchStatisticsAggregatesMoviesAndActors(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	item := env.srv.currentIndex().AllItems()[0]
	ctx := context.Background()
	startPosition := int64(0)
	if err := env.srv.users.StartSession(ctx, userstore.Session{
		PlaySessionID: "watch-statistics", UserID: userstore.DefaultUserID, ItemID: item.ID,
		Client: "TestClient", DeviceID: "device-1", PlayMethod: "DirectPlay",
	}, &startPosition); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1200 * time.Millisecond)
	position := int64(12_000_000)
	if err := env.srv.users.UpdateSession(ctx, "watch-statistics", userstore.SessionProgress{
		PositionTicks: &position,
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.srv.users.StopSession(ctx, "watch-statistics", &position); err != nil {
		t.Fatal(err)
	}

	_, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/playback/statistics", "read-token", "")
	var stats struct {
		UserID string `json:"user_id"`
		Movies []struct {
			ID                  string `json:"id"`
			Name                string `json:"name"`
			WatchedMilliseconds int64  `json:"watched_milliseconds"`
		} `json:"movies"`
		Actors []struct {
			ID                  string `json:"id"`
			Name                string `json:"name"`
			WatchedMilliseconds int64  `json:"watched_milliseconds"`
		} `json:"actors"`
	}
	if err := json.Unmarshal(body.Data, &stats); err != nil {
		t.Fatal(err)
	}
	if len(stats.Movies) != 1 || stats.Movies[0].ID != item.ID ||
		stats.Movies[0].WatchedMilliseconds <= 0 || stats.Movies[0].Name != item.Name {
		t.Fatalf("movies = %+v", stats.Movies)
	}
	if len(stats.Actors) != 1 || stats.Actors[0].Name != "Alice" ||
		stats.Actors[0].WatchedMilliseconds != stats.Movies[0].WatchedMilliseconds {
		t.Fatalf("actors = %+v", stats.Actors)
	}

	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/playback/statistics?limit=0", "read-token", "")
	if body.Code != CodeOutOfRange {
		t.Fatalf("invalid limit code = %d", body.Code)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/playback/statistics?limit=abc", "read-token", "")
	if body.Code != CodeInvalidParam {
		t.Fatalf("invalid limit format code = %d", body.Code)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/playback/statistics", "", "")
	if body.Code == CodeOK {
		t.Fatalf("statistics without token should be rejected")
	}
}

func TestWatchIntervalsListsDetailRows(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	item := env.srv.currentIndex().AllItems()[0]
	ctx := context.Background()
	startPosition := int64(0)
	if err := env.srv.users.StartSession(ctx, userstore.Session{
		PlaySessionID: "watch-intervals", UserID: userstore.DefaultUserID, ItemID: item.ID,
		Client: "TestClient", DeviceID: "device-2", PlayMethod: "Transcode",
	}, &startPosition); err != nil {
		t.Fatal(err)
	}
	time.Sleep(1200 * time.Millisecond)
	position := int64(12_000_000)
	if err := env.srv.users.UpdateSession(ctx, "watch-intervals", userstore.SessionProgress{
		PositionTicks: &position,
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.srv.users.StopSession(ctx, "watch-intervals", &position); err != nil {
		t.Fatal(err)
	}

	_, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/playback/intervals", "read-token", "")
	var intervals struct {
		Items []struct {
			ID                  int64  `json:"id"`
			UserID              string `json:"user_id"`
			ItemID              string `json:"item_id"`
			PlaySessionID       string `json:"play_session_id"`
			WatchedMilliseconds int64  `json:"watched_milliseconds"`
			Client              string `json:"client"`
			DeviceID            string `json:"device_id"`
			PlayMethod          string `json:"play_method"`
			Source              string `json:"source"`
		} `json:"items"`
		Total int `json:"total"`
	}
	if err := json.Unmarshal(body.Data, &intervals); err != nil {
		t.Fatal(err)
	}
	if len(intervals.Items) == 0 || intervals.Total == 0 {
		t.Fatalf("intervals = %+v", intervals)
	}
	first := intervals.Items[0]
	if first.UserID != userstore.DefaultUserID || first.ItemID != item.ID ||
		first.PlaySessionID != "watch-intervals" || first.WatchedMilliseconds <= 0 ||
		first.Client != "TestClient" || first.DeviceID != "device-2" ||
		first.PlayMethod != "Transcode" || first.Source != "report" {
		t.Fatalf("interval = %+v", first)
	}

	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/playback/intervals?item_id="+item.ID, "read-token", "")
	if err := json.Unmarshal(body.Data, &intervals); err != nil {
		t.Fatal(err)
	}
	if len(intervals.Items) == 0 {
		t.Fatalf("filtered intervals = %+v", intervals)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/playback/intervals?limit=0", "read-token", "")
	if body.Code != CodeOutOfRange {
		t.Fatalf("invalid interval limit code = %d", body.Code)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/playback/intervals?offset=-1", "read-token", "")
	if body.Code != CodeOutOfRange {
		t.Fatalf("invalid interval offset code = %d", body.Code)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/playback/intervals?limit=bad", "read-token", "")
	if body.Code != CodeInvalidParam {
		t.Fatalf("non-int interval limit code = %d", body.Code)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/playback/intervals?offset=bad", "read-token", "")
	if body.Code != CodeInvalidParam {
		t.Fatalf("non-int interval offset code = %d", body.Code)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/playback/intervals?UserId="+userstore.DefaultUserID+"&offset=0&limit=5", "read-token", "")
	if body.Code != CodeOK {
		t.Fatalf("UserId filter interval code = %d", body.Code)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/playback/statistics?UserId="+userstore.DefaultUserID+"&limit=1", "read-token", "")
	if body.Code != CodeOK {
		t.Fatalf("UserId filter statistics code = %d", body.Code)
	}
	originalUsers := env.srv.users
	env.srv.users = nil
	defer func() { env.srv.users = originalUsers }()
	rec := httptest.NewRecorder()
	env.srv.handleWatchIntervals(rec, httptest.NewRequest(http.MethodGet, "/api/v1/playback/intervals", nil))
	var nilEnv envelopeBody
	_ = json.Unmarshal(rec.Body.Bytes(), &nilEnv)
	if nilEnv.Code != CodeInternal {
		t.Fatalf("nil users intervals code = %d, want %d", nilEnv.Code, CodeInternal)
	}
	rec = httptest.NewRecorder()
	env.srv.handleWatchStatistics(rec, httptest.NewRequest(http.MethodGet, "/api/v1/playback/statistics", nil))
	nilEnv = envelopeBody{}
	_ = json.Unmarshal(rec.Body.Bytes(), &nilEnv)
	if nilEnv.Code != CodeInternal {
		t.Fatalf("nil users statistics code = %d, want %d", nilEnv.Code, CodeInternal)
	}
}

type watchStatisticsTestInterval struct {
	UserID       string
	ItemID       string
	Milliseconds int64
}

func newWatchStatisticsHandlerServer(t *testing.T, env *nativeTestEnv) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/playback/statistics", env.srv.handleWatchStatistics)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return server
}

func insertWatchStatisticsTestIntervals(t *testing.T, env *nativeTestEnv, intervals []watchStatisticsTestInterval) {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(env.srv.cfg.DataDir, "users.db")+
		"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		db.Close()
		t.Fatal(err)
	}
	for index, interval := range intervals {
		if _, err := tx.Exec(`
INSERT INTO playback_watch_intervals(
  user_id, item_id, started_at_ms, ended_at_ms, watched_milliseconds
) VALUES(?,?,?,?,?)`,
			interval.UserID, interval.ItemID, 1000+index, 2000+index, interval.Milliseconds); err != nil {
			tx.Rollback()
			db.Close()
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func getWatchStatisticsTestResponse(t *testing.T, url string) (*http.Response, envelopeBody, struct {
	UserID string                 `json:"user_id"`
	Movies []watchStatisticsMovie `json:"movies"`
	Actors []watchStatisticsActor `json:"actors"`
}) {
	t.Helper()
	response, envelope := doRequest(t, http.MethodGet, url, "", "")
	var payload struct {
		UserID string                 `json:"user_id"`
		Movies []watchStatisticsMovie `json:"movies"`
		Actors []watchStatisticsActor `json:"actors"`
	}
	if envelope.Code == CodeOK {
		if err := json.Unmarshal(envelope.Data, &payload); err != nil {
			t.Fatal(err)
		}
	}
	return response, envelope, payload
}

func TestWatchStatisticsUserFilteringAndActorDedup(t *testing.T) {
	env := newNativeTestEnv(t)
	movieA := env.addItem(t, model.Item{
		ID: "watch-movie-a", Name: "Movie A",
		People: []model.ItemPerson{
			{PersonID: "actor-1", Name: "Shared Actor", Type: model.RoleActor},
			{Name: "Bob", Type: model.RoleActor},
			{PersonID: "director-1", Name: "Director One", Type: model.RoleDirector},
		},
	})
	movieB := env.addItem(t, model.Item{
		ID: "watch-movie-b", Name: "Movie B",
		People: []model.ItemPerson{
			{PersonID: "actor-1", Name: "Shared Actor", Type: model.RoleActor},
			{PersonID: "actor-carol", Name: "Carol", Type: model.RoleActor},
		},
	})
	series := env.addItem(t, model.Item{
		ID: "watch-series", Name: "Series", Type: model.TypeSeries,
		People: []model.ItemPerson{
			{PersonID: "actor-1", Name: "Shared Actor", Type: model.RoleActor},
			{PersonID: "series-actor", Name: "Series Actor", Type: model.RoleActor},
		},
	})
	insertWatchStatisticsTestIntervals(t, env, []watchStatisticsTestInterval{
		{UserID: userstore.DefaultUserID, ItemID: movieA.ID, Milliseconds: 3000},
		{UserID: "watch-user-b", ItemID: movieA.ID, Milliseconds: 1000},
		{UserID: userstore.DefaultUserID, ItemID: movieB.ID, Milliseconds: 5000},
		{UserID: "watch-user-b", ItemID: movieB.ID, Milliseconds: 2000},
		{UserID: userstore.DefaultUserID, ItemID: series.ID, Milliseconds: 10000},
	})
	server := newWatchStatisticsHandlerServer(t, env)
	baseURL := server.URL + "/api/v1/playback/statistics"

	response, envelope, all := getWatchStatisticsTestResponse(t, baseURL)
	if response.StatusCode != http.StatusOK || envelope.Code != CodeOK {
		t.Fatalf("all users statistics = %d/%+v", response.StatusCode, envelope)
	}
	if all.UserID != "" || len(all.Movies) != 2 ||
		all.Movies[0].ID != movieB.ID || all.Movies[0].WatchedMilliseconds != 7000 ||
		all.Movies[1].ID != movieA.ID || all.Movies[1].WatchedMilliseconds != 4000 {
		t.Fatalf("all users movies = %+v", all)
	}
	if len(all.Actors) != 3 ||
		all.Actors[0].ID != "actor-1" || all.Actors[0].Name != "Shared Actor" ||
		all.Actors[0].WatchedMilliseconds != 11000 ||
		all.Actors[1].ID != "actor-carol" || all.Actors[1].WatchedMilliseconds != 7000 ||
		all.Actors[2].ID != "Bob" || all.Actors[2].WatchedMilliseconds != 4000 {
		t.Fatalf("all users actors = %+v", all.Actors)
	}
	for _, actor := range all.Actors {
		if actor.ID == "director-1" || actor.ID == "series-actor" {
			t.Fatalf("non-actor or non-movie contribution leaked: %+v", all.Actors)
		}
	}

	_, envelope, defaultUser := getWatchStatisticsTestResponse(t, baseURL+"?user_id="+userstore.DefaultUserID)
	if envelope.Code != CodeOK || defaultUser.UserID != userstore.DefaultUserID ||
		len(defaultUser.Movies) != 2 ||
		defaultUser.Movies[0].ID != movieB.ID || defaultUser.Movies[0].WatchedMilliseconds != 5000 ||
		defaultUser.Movies[1].ID != movieA.ID || defaultUser.Movies[1].WatchedMilliseconds != 3000 ||
		len(defaultUser.Actors) != 3 ||
		defaultUser.Actors[0].ID != "actor-1" || defaultUser.Actors[0].WatchedMilliseconds != 8000 ||
		defaultUser.Actors[1].ID != "actor-carol" || defaultUser.Actors[1].WatchedMilliseconds != 5000 ||
		defaultUser.Actors[2].ID != "Bob" || defaultUser.Actors[2].WatchedMilliseconds != 3000 {
		t.Fatalf("default user statistics = %+v", defaultUser)
	}

	_, envelope, limited := getWatchStatisticsTestResponse(t, baseURL+"?user_id=watch-user-b&limit=1")
	if envelope.Code != CodeOK || limited.UserID != "watch-user-b" ||
		len(limited.Movies) != 1 || limited.Movies[0].ID != movieB.ID ||
		limited.Movies[0].WatchedMilliseconds != 2000 ||
		len(limited.Actors) != 1 || limited.Actors[0].ID != "actor-1" ||
		limited.Actors[0].WatchedMilliseconds != 3000 {
		t.Fatalf("limited user statistics = %+v", limited)
	}

	_, envelope, missing := getWatchStatisticsTestResponse(t, baseURL+"?user_id=missing&limit=200")
	if envelope.Code != CodeOK || missing.UserID != "missing" ||
		len(missing.Movies) != 0 || len(missing.Actors) != 0 {
		t.Fatalf("missing user statistics = %+v", missing)
	}
	_, envelope, alias := getWatchStatisticsTestResponse(t, baseURL+"?UserId="+userstore.DefaultUserID)
	if envelope.Code != CodeOK || alias.UserID != userstore.DefaultUserID || len(alias.Movies) != 2 {
		t.Fatalf("UserId alias statistics = %+v", alias)
	}

	for _, check := range []struct {
		raw  string
		code int
	}{
		{raw: "abc", code: CodeInvalidParam},
		{raw: "0", code: CodeOutOfRange},
		{raw: "201", code: CodeOutOfRange},
	} {
		response, envelope, _ := getWatchStatisticsTestResponse(t, baseURL+"?limit="+check.raw)
		if response.StatusCode != http.StatusBadRequest || envelope.Code != check.code {
			t.Fatalf("limit=%s = %d/%+v, want %d", check.raw, response.StatusCode, envelope, check.code)
		}
	}
}

func TestWatchStatisticsDefaultLimit(t *testing.T) {
	env := newNativeTestEnv(t)
	items := make([]model.Item, 0, 25)
	intervals := make([]watchStatisticsTestInterval, 0, 25)
	for index := 0; index < 25; index++ {
		id := fmt.Sprintf("limit-movie-%02d", index)
		items = append(items, model.Item{
			ID: id, LibraryID: "lib", RootPath: env.root, Type: model.TypeMovie,
			Name: fmt.Sprintf("Movie %02d", index),
			Path: filepath.Join(env.root, id, id+".mkv"), Folder: filepath.Join(env.root, id),
			Fingerprint: "limit-" + id, UpdatedAt: 1,
			People: []model.ItemPerson{
				{PersonID: "shared-actor", Name: "Shared Actor", Type: model.RoleActor},
				{PersonID: fmt.Sprintf("unique-actor-%02d", index),
					Name: fmt.Sprintf("Unique Actor %02d", index), Type: model.RoleActor},
			},
		})
		intervals = append(intervals, watchStatisticsTestInterval{
			UserID: userstore.DefaultUserID, ItemID: id, Milliseconds: 1000,
		})
	}
	if err := env.store.UpsertItems(context.Background(), items); err != nil {
		t.Fatal(err)
	}
	if err := env.srv.ReloadIndex(context.Background()); err != nil {
		t.Fatal(err)
	}
	insertWatchStatisticsTestIntervals(t, env, intervals)
	server := newWatchStatisticsHandlerServer(t, env)
	baseURL := server.URL + "/api/v1/playback/statistics"

	_, envelope, payload := getWatchStatisticsTestResponse(t, baseURL)
	if envelope.Code != CodeOK || len(payload.Movies) != 20 || len(payload.Actors) != 20 {
		t.Fatalf("default limit payload = %+v", payload)
	}
	if payload.Actors[0].ID != "shared-actor" || payload.Actors[0].WatchedMilliseconds != 25000 {
		t.Fatalf("shared actor aggregate = %+v", payload.Actors)
	}

	_, envelope, payload = getWatchStatisticsTestResponse(t, baseURL+"?limit=200")
	if envelope.Code != CodeOK || len(payload.Movies) != 25 || len(payload.Actors) != 26 {
		t.Fatalf("limit=200 payload = %+v", payload)
	}
}
