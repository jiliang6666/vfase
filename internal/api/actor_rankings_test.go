package api

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"

	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/userstore"
)

func getActorRankingsResponse(t *testing.T, url, token string) (int, envelopeBody, actorRankingResponse) {
	t.Helper()
	status, body := doRawRequest(t, http.MethodGet, url, token, "", nil)
	var payload actorRankingResponse
	if body.Code == CodeOK && len(body.Data) > 0 {
		if err := json.Unmarshal(body.Data, &payload); err != nil {
			t.Fatalf("unmarshal actor rankings: %v", err)
		}
	}
	return status, body, payload
}

func seedActorRankingsFixture(t *testing.T) *testEnv {
	t.Helper()
	env := newTestEnv(t)
	ctx := context.Background()

	// Alice: 2 movies, high play count (10 plays), moderate watch time (60 min = 1.0 h), favorited actor
	// Bob:   1 movie,  moderate play count (4 plays), high watch time (180 min = 3.0 h)
	// Carol: 4 movies, 0 plays, 0 watch time (tests movie_count weight & only_watched filter)
	// Dave:  no PersonID credit, 1 movie (tests name fallback & dedup)
	// Director: should be excluded (not RoleActor)
	// Episode: should be excluded (only Movie counted)
	items := []model.Item{
		{
			ID: "rk-m1", LibraryID: "lib-a", Type: model.TypeMovie, Name: "Movie 1", CommunityRating: 8.0,
			People: []model.ItemPerson{
				{PersonID: "actor-alice", Name: "Alice", Type: model.RoleActor},
				{PersonID: "actor-alice", Name: "Alice Duplicate", Type: model.RoleActor},
				{PersonID: "dir-1", Name: "Director X", Type: model.RoleDirector},
			},
		},
		{
			ID: "rk-m2", LibraryID: "lib-a", Type: model.TypeMovie, Name: "Movie 2", CommunityRating: 9.0,
			People: []model.ItemPerson{
				{PersonID: "actor-alice", Name: "Alice", Type: model.RoleActor},
				{PersonID: "actor-carol", Name: "Carol", Type: model.RoleActor},
			},
		},
		{
			ID: "rk-m3", LibraryID: "lib-a", Type: model.TypeMovie, Name: "Movie 3", CommunityRating: 7.5,
			People: []model.ItemPerson{
				{PersonID: "actor-bob", Name: "Bob", Type: model.RoleActor},
			},
		},
		{
			ID: "rk-m4", LibraryID: "lib-b", Type: model.TypeMovie, Name: "Movie 4",
			People: []model.ItemPerson{
				{PersonID: "actor-carol", Name: "Carol", Type: model.RoleActor},
			},
		},
		{
			ID: "rk-m5", LibraryID: "lib-b", Type: model.TypeMovie, Name: "Movie 5",
			People: []model.ItemPerson{
				{PersonID: "actor-carol", Name: "Carol", Type: model.RoleActor},
			},
		},
		{
			ID: "rk-m6", LibraryID: "lib-b", Type: model.TypeMovie, Name: "Movie 6",
			People: []model.ItemPerson{
				{PersonID: "actor-carol", Name: "Carol", Type: model.RoleActor},
				{Name: "Dave", Type: model.RoleActor},
				{Name: "   ", Type: model.RoleActor},
			},
		},
		{
			ID: "rk-ep1", LibraryID: "lib-a", Type: model.TypeEpisode, Name: "Episode 1",
			People: []model.ItemPerson{
				{PersonID: "actor-bob", Name: "Bob", Type: model.RoleActor},
			},
		},
	}
	people := []model.Person{
		{ID: "actor-alice", Name: "Alice", OriginalName: "アリス", ImagePath: "/img/alice.jpg"},
		{ID: "actor-bob", Name: "Bob", OriginalName: "ボブ"},
		{ID: "actor-carol", Name: "Carol"},
		{ID: "dir-1", Name: "Director X"},
	}
	env.srv.index.Store(index.Build(items, people))

	// User data for DefaultUserID
	for _, ud := range []model.UserData{
		{UserID: userstore.DefaultUserID, ItemID: "rk-m1", PlayCount: 6, Played: true, IsFavorite: true, LastPlayedDate: "2026-03-01T10:00:00Z"},
		{UserID: userstore.DefaultUserID, ItemID: "rk-m2", PlayCount: 2, Played: false, IsFavorite: false, LastPlayedDate: "2026-03-05T10:00:00Z"},
		{UserID: userstore.DefaultUserID, ItemID: "rk-m3", PlayCount: 4, Played: true, IsFavorite: false, LastPlayedDate: "2026-02-20T10:00:00Z"},
		{UserID: userstore.DefaultUserID, ItemID: "actor-alice", IsFavorite: true},
		// Second user adds extra plays to rk-m1 and rk-m6
		{UserID: "user-2", ItemID: "rk-m1", PlayCount: 2, Played: true, LastPlayedDate: "2026-03-10T10:00:00Z"},
		{UserID: "user-2", ItemID: "rk-m6", PlayCount: 1, Played: false, LastPlayedDate: "2026-01-01T00:00:00Z"},
	} {
		if err := env.srv.users.PutUserData(ctx, ud); err != nil {
			t.Fatal(err)
		}
	}

	// Watch intervals:
	// rk-m1: 30 min (default) + 30 min (user-2) = 60 min (3,600,000 ms)
	// rk-m3: 180 min (default) = 10,800,000 ms (3.0 hours)
	// rk-ep1: 60 min (episode should be ignored)
	insertWatchStatisticsTestIntervals(t, &nativeTestEnv{srv: env.srv}, []watchStatisticsTestInterval{
		{UserID: userstore.DefaultUserID, ItemID: "rk-m1", Milliseconds: 30 * 60 * 1000},
		{UserID: "user-2", ItemID: "rk-m1", Milliseconds: 30 * 60 * 1000},
		{UserID: userstore.DefaultUserID, ItemID: "rk-m3", Milliseconds: 180 * 60 * 1000},
		{UserID: userstore.DefaultUserID, ItemID: "rk-ep1", Milliseconds: 60 * 60 * 1000},
	})
	return env
}

func TestActorRankingsWeightsStatsAndSummary(t *testing.T) {
	env := seedActorRankingsFixture(t)

	// 1. Default weights (0.50 play_count, 0.35 watched_minutes, 0.15 movie_count), all users.
	// Alice: plays=10/10 (50), min=60/180 (11.6667), movies=2/4 (7.5) => 69.1667
	// Bob:   plays=4/10  (20), min=180/180 (35),     movies=1/4 (3.75) => 58.75
	// Carol: plays=3/10  (15), min=0 (0),            movies=4/4 (15)   => 30.0 (2 from rk-m2 + 1 from rk-m6)
	// Dave:  plays=1/10  (5),  min=0 (0),            movies=1/4 (3.75) => 8.75
	status, body, resp := getActorRankingsResponse(t, env.server.URL+"/api/v1/people/rankings", "read-token")
	if status != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("default rankings status=%d code=%d", status, body.Code)
	}
	if resp.Total != 4 || len(resp.Items) != 4 || resp.HasMore || resp.Page != 1 || resp.TotalPages != 1 {
		t.Fatalf("unexpected pagination: %+v", resp)
	}
	if resp.Weights.PlayCount != 0.5 || resp.Weights.WatchedMinutes != 0.35 || resp.Weights.MovieCount != 0.15 {
		t.Fatalf("unexpected weights: %+v", resp.Weights)
	}
	// Verify order: Alice, Bob, Carol, Dave
	wantOrder := []string{"Alice", "Bob", "Carol", "Dave"}
	for i, name := range wantOrder {
		if resp.Items[i].Name != name || resp.Items[i].Rank != i+1 {
			t.Fatalf("item[%d] = %+v, want name=%s rank=%d", i, resp.Items[i], name, i+1)
		}
	}
	alice := resp.Items[0]
	if alice.ID != "actor-alice" || alice.OriginalName != "アリス" || !alice.HasImage || !alice.IsFavorite ||
		alice.MovieCount != 2 || alice.PlayedMovieCount != 1 || alice.FavoriteMovieCount != 1 ||
		alice.PlayCount != 10 || alice.WatchedMilliseconds != 3_600_000 ||
		alice.WatchedMinutes != 60 || alice.WatchedHours != 1 ||
		alice.AverageRating != 8.5 || alice.LastPlayedDate != "2026-03-10T10:00:00Z" {
		t.Fatalf("unexpected alice metrics: %+v", alice)
	}
	if math.Abs(alice.Score-69.1667) > 0.001 {
		t.Fatalf("alice score = %v, want ~69.1667", alice.Score)
	}
	bob := resp.Items[1]
	if bob.WatchedMinutes != 180 || bob.WatchedHours != 3 || bob.PlayCount != 4 || bob.MovieCount != 1 {
		t.Fatalf("unexpected bob metrics: %+v", bob)
	}
	// Summary should deduplicate movies (6 movies total, total plays = 8+2+4+1 = 15, total watched = 240 min = 4 h)
	if resp.Summary.TotalActors != 4 || resp.Summary.ActiveActors != 4 || resp.Summary.FavoriteActors != 1 ||
		resp.Summary.TotalMovies != 6 || resp.Summary.TotalPlayCount != 15 ||
		resp.Summary.TotalWatchedMilliseconds != 240*60*1000 ||
		resp.Summary.TotalWatchedMinutes != 240 || resp.Summary.TotalWatchedHours != 4 {
		t.Fatalf("unexpected summary: %+v", resp.Summary)
	}

	// 2. Weight 100% on watched_minutes => Bob (#1) > Alice (#2)
	status, body, byMinutes := getActorRankingsResponse(t,
		env.server.URL+"/api/v1/people/rankings?play_count_weight=0&watched_minutes_weight=1&movie_count_weight=0", "read-token")
	if status != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("minutes weight status=%d code=%d", status, body.Code)
	}
	if byMinutes.Items[0].Name != "Bob" || byMinutes.Items[0].Score != 100 ||
		byMinutes.Items[1].Name != "Alice" || math.Abs(byMinutes.Items[1].Score-33.3333) > 0.001 {
		t.Fatalf("minutes weight order = %+v", byMinutes.Items)
	}

	// 3. Weight 100% on movie_count => Carol (#1, 4 movies) > Alice (#2, 2 movies)
	status, body, byMovies := getActorRankingsResponse(t,
		env.server.URL+"/api/v1/people/rankings?play_count_weight=0&watched_minutes_weight=0&movie_count_weight=10", "read-token")
	if status != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("movie_count weight status=%d code=%d", status, body.Code)
	}
	if byMovies.Weights.MovieCount != 1 || byMovies.Items[0].Name != "Carol" || byMovies.Items[0].Score != 100 ||
		byMovies.Items[1].Name != "Alice" || byMovies.Items[1].Score != 50 {
		t.Fatalf("movie_count weight order = %+v, weights=%+v", byMovies.Items, byMovies.Weights)
	}

	// 4. Weight 100% on play_count => Alice (#1) > Bob (#2) > Carol (#3) > Dave (#4)
	status, body, byPlays := getActorRankingsResponse(t,
		env.server.URL+"/api/v1/people/rankings?play_count_weight=1&watched_minutes_weight=0&movie_count_weight=0", "read-token")
	if status != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("play_count weight status=%d code=%d", status, body.Code)
	}
	if byPlays.Items[0].Name != "Alice" || byPlays.Items[0].Score != 100 || byPlays.Items[1].Name != "Bob" {
		t.Fatalf("play_count weight order = %+v", byPlays.Items)
	}
}

func TestActorRankingsPaginationFilteringAndSorting(t *testing.T) {
	env := seedActorRankingsFixture(t)

	// Page-based pagination
	_, _, page1 := getActorRankingsResponse(t, env.server.URL+"/api/v1/people/rankings?limit=2&page=1", "read-token")
	if len(page1.Items) != 2 || page1.Total != 4 || page1.Page != 1 || page1.TotalPages != 2 || !page1.HasMore ||
		page1.Items[0].Rank != 1 || page1.Items[1].Rank != 2 {
		t.Fatalf("page1 = %+v", page1)
	}
	_, _, page2 := getActorRankingsResponse(t, env.server.URL+"/api/v1/people/rankings?limit=2&page=2", "read-token")
	if len(page2.Items) != 2 || page2.Offset != 2 || page2.Page != 2 || page2.HasMore ||
		page2.Items[0].Rank != 3 || page2.Items[1].Rank != 4 {
		t.Fatalf("page2 = %+v", page2)
	}
	// Out-of-bounds offset returns empty slice (not null)
	_, _, page3 := getActorRankingsResponse(t, env.server.URL+"/api/v1/people/rankings?limit=2&offset=10", "read-token")
	if len(page3.Items) != 0 || page3.HasMore || page3.Total != 4 {
		t.Fatalf("page3 = %+v", page3)
	}

	// Single user filter (UserId alias)
	_, _, singleUser := getActorRankingsResponse(t, env.server.URL+"/api/v1/people/rankings?UserId="+userstore.DefaultUserID+"&only_watched=true", "read-token")
	// For DefaultUserID: Bob (4 plays, 180 min => 63.75) edges out Alice (8 plays, 30 min => 63.3333),
	// Carol (2 plays from rk-m2), Dave (0 plays, excluded by only_watched).
	if singleUser.UserID != userstore.DefaultUserID || singleUser.Total != 3 {
		t.Fatalf("singleUser = %+v", singleUser)
	}
	if singleUser.Items[0].Name != "Bob" || singleUser.Items[0].WatchedMinutes != 180 ||
		singleUser.Items[1].Name != "Alice" || singleUser.Items[1].PlayCount != 8 || singleUser.Items[1].WatchedMinutes != 30 {
		t.Fatalf("singleUser order = %+v", singleUser.Items)
	}

	// Library filter
	_, _, libB := getActorRankingsResponse(t, env.server.URL+"/api/v1/people/rankings?library=lib-b", "read-token")
	if libB.Total != 2 || len(libB.LibraryIDs) != 1 || libB.LibraryIDs[0] != "lib-b" {
		t.Fatalf("lib-b = %+v", libB)
	}

	// Search by original name
	_, _, searchOrig := getActorRankingsResponse(t, env.server.URL+"/api/v1/people/rankings?q=%E3%82%A2%E3%83%AA%E3%82%B9", "read-token")
	if searchOrig.Total != 1 || searchOrig.Items[0].Name != "Alice" {
		t.Fatalf("search original_name = %+v", searchOrig)
	}

	// Favorite filter
	_, _, favOnly := getActorRankingsResponse(t, env.server.URL+"/api/v1/people/rankings?favorite=true", "read-token")
	if favOnly.Total != 1 || favOnly.Items[0].Name != "Alice" {
		t.Fatalf("favorite filter = %+v", favOnly)
	}

	// min_plays & min_movies
	_, _, minFiltered := getActorRankingsResponse(t, env.server.URL+"/api/v1/people/rankings?min_plays=4&min_movies=2", "read-token")
	if minFiltered.Total != 1 || minFiltered.Items[0].Name != "Alice" {
		t.Fatalf("min_plays/min_movies = %+v", minFiltered)
	}

	// Explicit sorts
	_, _, byName := getActorRankingsResponse(t, env.server.URL+"/api/v1/people/rankings?sort=name", "read-token")
	if byName.Order != "asc" || byName.Items[0].Name != "Alice" || byName.Items[3].Name != "Dave" {
		t.Fatalf("sort=name = %+v", byName)
	}
	_, _, byNameDesc := getActorRankingsResponse(t, env.server.URL+"/api/v1/people/rankings?sort=name&order=desc", "read-token")
	if byNameDesc.Items[0].Name != "Dave" {
		t.Fatalf("sort=name desc = %+v", byNameDesc.Items[0])
	}
	for _, sortKind := range []string{"play_count", "watched_minutes", "watched_hours", "watched_milliseconds", "movie_count", "played_movie_count", "last_played"} {
		status, body, sorted := getActorRankingsResponse(t, env.server.URL+"/api/v1/people/rankings?sort="+sortKind, "read-token")
		if status != http.StatusOK || body.Code != CodeOK || sorted.Total != 4 {
			t.Fatalf("sort=%s failed: status=%d code=%d total=%d", sortKind, status, body.Code, sorted.Total)
		}
	}
}

func TestActorRankingsErrorsAndMethodNotAllowed(t *testing.T) {
	env := seedActorRankingsFixture(t)

	cases := []struct {
		query  string
		status int
		code   int
	}{
		{"?limit=0", http.StatusBadRequest, CodeOutOfRange},
		{"?limit=201", http.StatusBadRequest, CodeOutOfRange},
		{"?limit=abc", http.StatusBadRequest, CodeInvalidParam},
		{"?offset=-1", http.StatusBadRequest, CodeOutOfRange},
		{"?offset=abc", http.StatusBadRequest, CodeInvalidParam},
		{"?page=0", http.StatusBadRequest, CodeOutOfRange},
		{"?page=abc", http.StatusBadRequest, CodeInvalidParam},
		{"?offset=0&page=1", http.StatusBadRequest, CodePaginationConflict},
		{"?favorite=maybe", http.StatusBadRequest, CodeInvalidParam},
		{"?only_watched=maybe", http.StatusBadRequest, CodeInvalidParam},
		{"?min_plays=-1", http.StatusBadRequest, CodeOutOfRange},
		{"?min_plays=abc", http.StatusBadRequest, CodeInvalidParam},
		{"?min_movies=-1", http.StatusBadRequest, CodeOutOfRange},
		{"?min_movies=abc", http.StatusBadRequest, CodeInvalidParam},
		{"?play_count_weight=-0.1", http.StatusBadRequest, CodeOutOfRange},
		{"?watched_minutes_weight=bad", http.StatusBadRequest, CodeInvalidParam},
		{"?movie_count_weight=NaN", http.StatusBadRequest, CodeInvalidParam},
		{"?play_count_weight=Inf", http.StatusBadRequest, CodeInvalidParam},
		{"?play_count_weight=0&watched_minutes_weight=0&movie_count_weight=0", http.StatusBadRequest, CodeOutOfRange},
		{"?sort=unknown", http.StatusBadRequest, CodeInvalidParam},
		{"?order=sideways", http.StatusBadRequest, CodeInvalidParam},
	}
	for _, tc := range cases {
		status, body, _ := getActorRankingsResponse(t, env.server.URL+"/api/v1/people/rankings"+tc.query, "read-token")
		if status != tc.status || body.Code != tc.code {
			t.Fatalf("query %s: status=%d code=%d, want %d/%d", tc.query, status, body.Code, tc.status, tc.code)
		}
	}

	// Missing token -> 401 / 1100
	status, body, _ := getActorRankingsResponse(t, env.server.URL+"/api/v1/people/rankings", "")
	if status != http.StatusUnauthorized || body.Code != CodeUnauthorized {
		t.Fatalf("missing token: status=%d code=%d", status, body.Code)
	}

	// Wrong HTTP method -> 405 / 1008
	status, body = doRawRequest(t, http.MethodPost, env.server.URL+"/api/v1/people/rankings", "admin-token", "application/json", nil)
	if status != http.StatusMethodNotAllowed || body.Code != CodeMethodNotAllowed {
		t.Fatalf("POST rankings: status=%d code=%d, want 405/1008", status, body.Code)
	}

	// Nil users store -> 500 / 1900
	originalUsers := env.srv.users
	env.srv.users = nil
	rec := httptest.NewRecorder()
	env.srv.handlePeopleRankings(rec, httptest.NewRequest(http.MethodGet, "/api/v1/people/rankings", nil))
	var nilEnv envelopeBody
	_ = json.Unmarshal(rec.Body.Bytes(), &nilEnv)
	if nilEnv.Code != CodeInternal {
		t.Fatalf("nil users code = %d, want %d", nilEnv.Code, CodeInternal)
	}
	env.srv.users = originalUsers

	// Closed users store -> 500 / 1900
	_ = env.srv.users.Close()
	rec = httptest.NewRecorder()
	env.srv.handlePeopleRankings(rec, httptest.NewRequest(http.MethodGet, "/api/v1/people/rankings", nil))
	nilEnv = envelopeBody{}
	_ = json.Unmarshal(rec.Body.Bytes(), &nilEnv)
	if nilEnv.Code != CodeInternal {
		t.Fatalf("closed users code = %d, want %d", nilEnv.Code, CodeInternal)
	}
}

func TestActorRankingsTieBreaking(t *testing.T) {
	items := []*actorRankingAccumulator{
		{item: actorRankingItem{ID: "id-2", Name: "alpha", Score: 50, PlayCount: 2, WatchedMilliseconds: 1000, MovieCount: 1}, normalizedName: "alpha"},
		{item: actorRankingItem{ID: "id-1", Name: "alpha", Score: 50, PlayCount: 2, WatchedMilliseconds: 1000, MovieCount: 1}, normalizedName: "alpha"},
		{item: actorRankingItem{ID: "id-3", Name: "Alpha", Score: 50, PlayCount: 2, WatchedMilliseconds: 1000, MovieCount: 1}, normalizedName: "alpha"},
		{item: actorRankingItem{ID: "id-4", Name: "Beta", Score: 50, PlayCount: 2, WatchedMilliseconds: 1000, MovieCount: 2}, normalizedName: "beta"},
		{item: actorRankingItem{ID: "id-5", Name: "Gamma", Score: 50, PlayCount: 2, WatchedMilliseconds: 2000, MovieCount: 1}, normalizedName: "gamma"},
		{item: actorRankingItem{ID: "id-6", Name: "Delta", Score: 50, PlayCount: 5, WatchedMilliseconds: 500, MovieCount: 1}, normalizedName: "delta"},
		{item: actorRankingItem{ID: "id-7", Name: "Epsilon", Score: 80, PlayCount: 1, WatchedMilliseconds: 100, MovieCount: 1}, normalizedName: "epsilon"},
	}
	sortActorRankings(items, "played_movie_count", "desc")
	// All have PlayedMovieCount=0, so tie-breakers decide:
	// Score desc -> PlayCount desc -> WatchedMilliseconds desc -> MovieCount desc -> normalizedName asc -> Name asc -> ID asc
	wantIDs := []string{"id-7", "id-6", "id-5", "id-4", "id-3", "id-1", "id-2"}
	for i, want := range wantIDs {
		if items[i].item.ID != want {
			t.Fatalf("pos %d = %s, want %s", i, items[i].item.ID, want)
		}
	}
}
