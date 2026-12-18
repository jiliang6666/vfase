package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/userstore"
)

func seedStaleAndStatsFixture(t *testing.T) (*testEnv, string) {
	t.Helper()
	env := newTestEnv(t)
	ctx := context.Background()
	userID := userstore.DefaultUserID

	now := time.Now().UTC()
	old400d := now.Add(-400 * 24 * time.Hour).Format(time.RFC3339)
	old300d := now.Add(-300 * 24 * time.Hour).Format(time.RFC3339)
	old250d := now.Add(-250 * 24 * time.Hour).Format(time.RFC3339)
	recent5d := now.Add(-5 * 24 * time.Hour).Format(time.RFC3339)

	items := []model.Item{
		{
			// 收藏种子影片（高匹配画像锚点）
			ID: "st-fav", LibraryID: "lib", Type: model.TypeMovie, Name: "ABC-001 Fav Movie",
			OriginalTitle: "ABC-001", Overview: "Fav overview", ProductionYear: 2024,
			PremiereDate: "2024-06-01", CommunityRating: 8.8, RuntimeTicks: 36_000_000_000,
			SizeBytes: 2_000_000_000, DateCreated: old300d,
			Genres: []string{"Action"}, Tags: []string{"4K", "发行商：AlphaPub"}, Studios: []string{"StudioA"},
			Series: "AlphaSeries",
			Images: []model.Image{{Type: model.ImagePrimary, Path: "/tmp/fav.jpg"}},
			People: []model.ItemPerson{
				{PersonID: "act-fav", Name: "FavActor", Type: model.RoleActor},
				{PersonID: "act-co", Name: "CoActor", Type: model.RoleActor},
			},
		},
		{
			// 久未观看 + 高匹配最爱画像（曾于 300 天前播放，同标签/题材/演员）
			ID: "st-high-aff", LibraryID: "lib", Type: model.TypeMovie, Name: "ABC-002 High Affinity Old",
			OriginalTitle: "ABC-002", Overview: "High aff", ProductionYear: 2021,
			PremiereDate: "2021-05-01", CommunityRating: 8.2, RuntimeTicks: 36_000_000_000,
			SizeBytes: 1_500_000_000, DateCreated: old400d,
			Genres: []string{"Action"}, Tags: []string{"4K", "发行商：AlphaPub"}, Studios: []string{"StudioA"},
			Series: "AlphaSeries",
			Images: []model.Image{{Type: model.ImagePrimary, Path: "/tmp/m2.jpg"}},
			People: []model.ItemPerson{
				{PersonID: "act-fav", Name: "FavActor", Type: model.RoleActor},
				{PersonID: "act-co", Name: "CoActor", Type: model.RoleActor},
				{PersonID: "act-co", Name: "CoActor Dup", Type: model.RoleActor},
			},
		},
		{
			// 久未观看 + 低匹配最爱画像（从未观看，入库 400 天，无重合标签/演员）
			ID: "st-cold-never", LibraryID: "lib", Type: model.TypeMovie, Name: "ZZZ-999 Cold Never Played",
			OriginalTitle: "ZZZ-999", Overview: "Cold movie", ProductionYear: 2019,
			PremiereDate: "2019-03-01", CommunityRating: 6.1, RuntimeTicks: 72_000_000_000,
			SizeBytes: 5_000_000_000, DateCreated: old400d,
			Genres: []string{"Documentary"}, Tags: []string{"silent"}, Studios: []string{"StudioCold"},
			Images: []model.Image{{Type: model.ImagePrimary, Path: "/tmp/m3.jpg"}},
			People: []model.ItemPerson{
				{PersonID: "act-cold", Name: "ColdActor", Type: model.RoleActor},
			},
		},
		{
			// 久未观看 + 低匹配最爱画像（250 天前看过 1 次）
			ID: "st-cold-played", LibraryID: "lib", Type: model.TypeMovie, Name: "ZZZ-998 Cold Played Old",
			OriginalTitle: "ZZZ-998", Overview: "Cold played", ProductionYear: 2018,
			PremiereDate: "2018-08-01", CommunityRating: 5.5, RuntimeTicks: 36_000_000_000,
			SizeBytes: 3_000_000_000, DateCreated: old400d,
			Genres: []string{"History"}, Tags: []string{"mono"}, Studios: []string{"StudioCold"},
			Images: []model.Image{{Type: model.ImagePrimary, Path: "/tmp/m4.jpg"}},
			People: []model.ItemPerson{
				{PersonID: "act-cold", Name: "ColdActor", Type: model.RoleActor},
			},
		},
		{
			// 最近 5 天刚看过（不应出现在久未观看中）
			ID: "st-recent", LibraryID: "lib", Type: model.TypeMovie, Name: "NEW-100 Recent Watched",
			OriginalTitle: "NEW-100", Overview: "Recent", ProductionYear: 2025,
			PremiereDate: "2025-01-10", CommunityRating: 7.4, RuntimeTicks: 36_000_000_000,
			SizeBytes: 1_000_000_000, DateCreated: recent5d,
			Genres: []string{"Drama"}, Studios: []string{"StudioRecent"},
			Images: []model.Image{{Type: model.ImagePrimary, Path: "/tmp/m5.jpg"}},
			People: []model.ItemPerson{
				{PersonID: "act-recent", Name: "RecentActor", Type: model.RoleActor},
			},
		},
		{
			// 遗珠候选：未看、非收藏、高口碑 + 收藏演员 + 沉淀老片，且缺失 overview/code 测试体检
			ID: "st-gem", LibraryID: "lib", Type: model.TypeMovie, Name: "Hidden Gem Movie",
			ProductionYear: 2020, PremiereDate: "2020-02-02", CommunityRating: 8.9,
			RuntimeTicks: 36_000_000_000, SizeBytes: 1_200_000_000, DateCreated: recent5d,
			Genres: []string{"Drama"}, Studios: []string{"StudioGem"},
			People: []model.ItemPerson{
				{PersonID: "act-fav", Name: "FavActor", Type: model.RoleActor},
			},
		},
	}

	people := []model.Person{
		{ID: "act-fav", Name: "FavActor", OriginalName: "人気女優", ImagePath: "/img/fav.jpg"},
		{ID: "act-co", Name: "CoActor", OriginalName: "共演女優"},
		{ID: "act-cold", Name: "ColdActor", OriginalName: "冷門女優"},
		{ID: "act-recent", Name: "RecentActor"},
	}

	env.srv.index.Store(index.Build(items, people))

	ratingFive := 5.0
	for _, ud := range []model.UserData{
		{UserID: userID, ItemID: "st-fav", Played: true, IsFavorite: true, PlayCount: 4, LastPlayedDate: recent5d, Rating: &ratingFive},
		{UserID: userID, ItemID: "st-high-aff", Played: true, PlayCount: 2, LastPlayedDate: old300d},
		{UserID: userID, ItemID: "st-cold-played", Played: true, PlayCount: 1, LastPlayedDate: old250d},
		{UserID: userID, ItemID: "st-recent", Played: true, PlayCount: 3, LastPlayedDate: recent5d},
		{UserID: userID, ItemID: "act-fav", IsFavorite: true},
	} {
		if err := env.srv.users.PutUserData(ctx, ud); err != nil {
			t.Fatal(err)
		}
	}
	insertWatchStatisticsTestIntervals(t, &nativeTestEnv{srv: env.srv}, []watchStatisticsTestInterval{
		{UserID: userID, ItemID: "st-fav", Milliseconds: 60000},
	})
	return env, userID
}

func TestStaleMoviesEndpoint(t *testing.T) {
	env, userID := seedStaleAndStatsFixture(t)

	// 默认参数（inactive_days=180, profile_source=favorites, exclude_favorites=true）
	status, body := doRawRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/movies/stale?user_id="+userID, "read-token", "", nil)
	if status != http.StatusOK || body.Code != 0 {
		t.Fatalf("stale movies = %d/%d (%s)", status, body.Code, string(body.Data))
	}
	var resp staleMoviesResponse
	if err := json.Unmarshal(body.Data, &resp); err != nil {
		t.Fatal(err)
	}
	if !resp.HasProfile || resp.EffectiveProfile != "favorites" {
		t.Fatalf("expected active favorites profile, got %+v", resp)
	}
	if resp.Total != 3 {
		t.Fatalf("expected 3 stale movies (high-aff, cold-never, cold-played), got %d", resp.Total)
	}
	// 按 cold_score 降序，低亲和度且最久未看的 cold-never 应排在高亲和度 high-aff 之前。
	if resp.Items[0].Item.ID == "st-high-aff" {
		t.Fatalf("expected cold movie before high-affinity movie, got order: %s, %s, %s",
			resp.Items[0].Item.ID, resp.Items[1].Item.ID, resp.Items[2].Item.ID)
	}
	if resp.Summary.ReclaimableBytes != 9_500_000_000 {
		t.Fatalf("unexpected reclaimable_bytes = %d", resp.Summary.ReclaimableBytes)
	}
	if len(resp.Items[0].Reasons) == 0 {
		t.Fatalf("expected non-empty reasons")
	}

	// max_affinity 过滤高匹配影片；exclude_favorite_actors 过滤收藏演员参演影片。
	status, body = doRawRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/movies/stale?user_id="+userID+"&max_affinity=0.4&exclude_favorite_actors=true&sort=affinity&order=asc",
		"read-token", "", nil)
	if status != http.StatusOK || body.Code != 0 {
		t.Fatalf("stale movies max_affinity = %d/%d", status, body.Code)
	}
	var lowAff staleMoviesResponse
	if err := json.Unmarshal(body.Data, &lowAff); err != nil {
		t.Fatal(err)
	}
	if lowAff.Total != 2 {
		t.Fatalf("expected 2 low-affinity movies, got %d", lowAff.Total)
	}
	for _, entry := range lowAff.Items {
		if entry.Item.ID == "st-high-aff" {
			t.Fatalf("st-high-aff should be excluded by max_affinity/exclude_favorite_actors")
		}
	}

	// include_never_played=false 排除从未观看的 st-cold-never。
	status, body = doRawRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/movies/stale?user_id="+userID+"&include_never_played=false&sort=inactive_days&limit=1&offset=1",
		"read-token", "", nil)
	if status != http.StatusOK || body.Code != 0 {
		t.Fatalf("stale movies include_never_played=false = %d/%d", status, body.Code)
	}
	var playedOnly staleMoviesResponse
	if err := json.Unmarshal(body.Data, &playedOnly); err != nil {
		t.Fatal(err)
	}
	if playedOnly.Total != 2 || len(playedOnly.Items) != 1 || playedOnly.HasMore {
		t.Fatalf("unexpected playedOnly pagination: total=%d items=%d hasMore=%v",
			playedOnly.Total, len(playedOnly.Items), playedOnly.HasMore)
	}

	// 验证其他排序方式、搜索与 profile_source。
	for _, query := range []string{
		"profile_source=watched&sort=size_bytes",
		"profile_source=both&sort=added&q=Cold",
		"profile_source=auto&sort=name&order=desc&exclude_favorites=false",
	} {
		status, body = doRawRequest(t, http.MethodGet,
			env.server.URL+"/api/v1/movies/stale?user_id="+userID+"&"+query, "read-token", "", nil)
		if status != http.StatusOK || body.Code != 0 {
			t.Fatalf("stale movies query %q = %d/%d", query, status, body.Code)
		}
	}

	// 参数校验错误分支。
	errCases := []struct {
		query string
		code  int
	}{
		{"user_id=no-such-user", CodeInvalidParam},
		{"library=missing", CodeLibraryNotFound},
		{"inactive_days=bad", CodeInvalidParam},
		{"inactive_days=0", CodeOutOfRange},
		{"inactive_days=9999", CodeOutOfRange},
		{"include_never_played=maybe", CodeInvalidParam},
		{"exclude_favorites=maybe", CodeInvalidParam},
		{"exclude_favorite_actors=maybe", CodeInvalidParam},
		{"max_affinity=abc", CodeInvalidParam},
		{"max_affinity=1.2", CodeOutOfRange},
		{"profile_source=invalid", CodeInvalidParam},
		{"sort=bogus", CodeInvalidParam},
		{"order=sideways", CodeInvalidParam},
		{"limit=bad", CodeInvalidParam},
		{"limit=999", CodeOutOfRange},
		{"offset=bad", CodeInvalidParam},
		{"offset=-1", CodeOutOfRange},
	}
	for _, tc := range errCases {
		_, body = doRawRequest(t, http.MethodGet, env.server.URL+"/api/v1/movies/stale?"+tc.query, "read-token", "", nil)
		if body.Code != tc.code {
			t.Fatalf("stale movies %q code = %d, want %d", tc.query, body.Code, tc.code)
		}
	}
}

func TestStalePeopleEndpoint(t *testing.T) {
	env, userID := seedStaleAndStatsFixture(t)

	// ColdActor 2 部影片（最近观看 250 天前，低画像匹配）；CoActor 参演了 st-fav 被 exclude_with_favorite_movies=true 排除；
	// FavActor 被 exclude_favorites=true 排除；RecentActor 5 天前看过被排除。
	status, body := doRawRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/people/stale?user_id="+userID, "read-token", "", nil)
	if status != http.StatusOK || body.Code != 0 {
		t.Fatalf("stale people = %d/%d", status, body.Code)
	}
	var resp staleActorsResponse
	if err := json.Unmarshal(body.Data, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Total != 1 || len(resp.Items) != 1 || resp.Items[0].ID != "act-cold" {
		t.Fatalf("expected only act-cold, got %+v", resp.Items)
	}
	if resp.Items[0].MovieCount != 2 || resp.Items[0].TotalSizeBytes != 8_000_000_000 {
		t.Fatalf("unexpected cold actor stats: %+v", resp.Items[0])
	}
	if resp.Summary.ReclaimableBytes != 8_000_000_000 || resp.Summary.TotalMovies != 2 {
		t.Fatalf("unexpected summary: %+v", resp.Summary)
	}
	if resp.Items[0].AffinityScore == nil || resp.Items[0].MaxMovieAffinity == nil {
		t.Fatalf("expected affinity scores on cold actor")
	}

	// 验证排序、搜索、min_movies 与筛选参数。
	for _, query := range []string{
		"exclude_favorites=false&exclude_with_favorite_movies=false&sort=affinity",
		"sort=inactive_days&order=asc&q=Cold",
		"sort=size_bytes&min_movies=2",
		"sort=movie_count&max_affinity=0.5",
		"sort=name&limit=1&offset=0",
	} {
		status, body = doRawRequest(t, http.MethodGet,
			env.server.URL+"/api/v1/people/stale?user_id="+userID+"&"+query, "read-token", "", nil)
		if status != http.StatusOK || body.Code != 0 {
			t.Fatalf("stale people %q = %d/%d", query, status, body.Code)
		}
	}

	// 无画像用户（profile_source=auto 且新建空用户）。
	emptyUser, err := env.srv.users.CreateUser(context.Background(), "empty-stale-user", "secret")
	if err != nil {
		t.Fatal(err)
	}
	status, body = doRawRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/people/stale?user_id="+emptyUser.ID+"&profile_source=auto&inactive_days=180",
		"read-token", "", nil)
	if status != http.StatusOK || body.Code != 0 {
		t.Fatalf("empty user stale people = %d/%d", status, body.Code)
	}
	var noProfile staleActorsResponse
	if err := json.Unmarshal(body.Data, &noProfile); err != nil {
		t.Fatal(err)
	}
	if noProfile.HasProfile || noProfile.EffectiveProfile != "none" || noProfile.Total == 0 {
		t.Fatalf("expected fallback without profile, got %+v", noProfile)
	}

	// 错误分支。
	for _, tc := range []struct {
		query string
		code  int
	}{
		{"min_movies=0", CodeOutOfRange},
		{"min_movies=abc", CodeInvalidParam},
		{"exclude_with_favorite_movies=bad", CodeInvalidParam},
		{"sort=added", CodeInvalidParam},
		{"library=missing", CodeLibraryNotFound},
	} {
		_, body = doRawRequest(t, http.MethodGet, env.server.URL+"/api/v1/people/stale?"+tc.query, "read-token", "", nil)
		if body.Code != tc.code {
			t.Fatalf("stale people %q code = %d, want %d", tc.query, body.Code, tc.code)
		}
	}
}

func TestWatchStatsEndpoint(t *testing.T) {
	env, userID := seedStaleAndStatsFixture(t)

	status, body := doRawRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/stats/watch?user_id="+userID+"&library=lib&tz_offset=480&limit=10",
		"read-token", "", nil)
	if status != http.StatusOK || body.Code != 0 {
		t.Fatalf("watch stats = %d/%d", status, body.Code)
	}
	var resp watchStatsResponse
	if err := json.Unmarshal(body.Data, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.MovieCount != 6 || resp.WatchedMovieCount != 4 || resp.FavoriteMovieCount != 1 {
		t.Fatalf("unexpected watch counts: %+v", resp)
	}
	if resp.TotalPlays != 10 || resp.WatchedMilliseconds != 60000 {
		t.Fatalf("unexpected plays/watched_ms: plays=%d ms=%d", resp.TotalPlays, resp.WatchedMilliseconds)
	}
	if len(resp.HourlyLastPlayed) != 24 || len(resp.MonthlyLastPlayed) == 0 {
		t.Fatalf("expected monthly and 24-hour distributions: %+v", resp)
	}
	if len(resp.ActorRanking) < 2 || resp.ActorRanking[0].ActorID != "act-co" || resp.ActorRanking[0].Plays != 6 ||
		resp.ActorRanking[1].ActorID != "act-fav" || resp.ActorRanking[1].Plays != 6 || !resp.ActorRanking[1].IsFavorite {
		t.Fatalf("expected act-co and act-fav tied at 6 plays, got %+v", resp.ActorRanking)
	}
	// 验证发行商优先读取“发行商：AlphaPub”，而非工作室 StudioA。
	if len(resp.PublisherRanking) == 0 || resp.PublisherRanking[0].Name != "AlphaPub" || resp.PublisherRanking[0].Plays != 6 {
		t.Fatalf("expected AlphaPub top publisher with 6 plays, got %+v", resp.PublisherRanking)
	}

	// 错误分支。
	for _, tc := range []struct {
		query string
		code  int
	}{
		{"user_id=unknown", CodeInvalidParam},
		{"library=missing", CodeLibraryNotFound},
		{"tz_offset=abc", CodeInvalidParam},
		{"tz_offset=900", CodeOutOfRange},
		{"limit=abc", CodeInvalidParam},
		{"limit=500", CodeOutOfRange},
	} {
		_, body = doRawRequest(t, http.MethodGet, env.server.URL+"/api/v1/stats/watch?"+tc.query, "read-token", "", nil)
		if body.Code != tc.code {
			t.Fatalf("watch stats %q code = %d, want %d", tc.query, body.Code, tc.code)
		}
	}
}

func TestRecommendationsGemsMode(t *testing.T) {
	env, userID := seedStaleAndStatsFixture(t)

	status, body := doRawRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/recommendations?mode=gems&user_id="+userID+"&shuffle_seed=7&limit=10&offset=0",
		"read-token", "", nil)
	if status != http.StatusOK || body.Code != 0 {
		t.Fatalf("gems recommendations = %d/%d", status, body.Code)
	}
	var resp nativeRecommendationView
	if err := json.Unmarshal(body.Data, &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Mode != "gems" || resp.Total != 1 || len(resp.Items) != 1 {
		t.Fatalf("expected 1 gem (st-gem), got mode=%s total=%d items=%d", resp.Mode, resp.Total, len(resp.Items))
	}
	if resp.Items[0].Item.ID != "st-gem" || resp.Items[0].Score <= 0.5 || len(resp.Items[0].Reasons) < 2 {
		t.Fatalf("unexpected gem entry: %+v", resp.Items[0])
	}

	// shuffle_seed 非法返回 1001。
	_, body = doRawRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/recommendations?mode=gems&shuffle_seed=bad", "read-token", "", nil)
	if body.Code != CodeInvalidParam {
		t.Fatalf("bad shuffle_seed code = %d, want %d", body.Code, CodeInvalidParam)
	}
}

func TestEnhancedIncompletePeopleRelatedAndPopularSort(t *testing.T) {
	env, userID := seedStaleAndStatsFixture(t)

	// 1. /api/v1/incomplete 增强：按 library + issue=code,overview,cover 分页筛选。
	status, body := doRawRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/incomplete?library=lib&type=Movie&issue=code,overview,cover&offset=0&limit=10",
		"read-token", "", nil)
	if status != http.StatusOK || body.Code != 0 {
		t.Fatalf("incomplete filtered = %d/%d", status, body.Code)
	}
	var incResp struct {
		Items   []itemView     `json:"items"`
		Total   int            `json:"total"`
		Summary map[string]any `json:"summary"`
	}
	if err := json.Unmarshal(body.Data, &incResp); err != nil {
		t.Fatal(err)
	}
	if incResp.Total != 1 || len(incResp.Items) != 1 || incResp.Items[0].ID != "st-gem" {
		t.Fatalf("expected only st-gem missing code/overview/cover, got %+v", incResp)
	}
	for _, tc := range []struct {
		query string
		code  int
	}{
		{"issue=unknown", CodeInvalidParam},
		{"library=missing", CodeLibraryNotFound},
		{"type=InvalidType", CodeInvalidParam},
		{"limit=-1", CodeOutOfRange},
		{"offset=-1", CodeOutOfRange},
		{"offset=abc", CodeInvalidParam},
	} {
		_, body = doRawRequest(t, http.MethodGet, env.server.URL+"/api/v1/incomplete?"+tc.query, "read-token", "", nil)
		if body.Code != tc.code {
			t.Fatalf("incomplete %q code = %d, want %d", tc.query, body.Code, tc.code)
		}
	}

	// 2. /api/v1/people/{id}/related 增强：library + user_id + include_shared_items。
	status, body = doRawRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/people/act-fav/related?library=lib&user_id="+userID+"&include_shared_items=true&limit=10",
		"read-token", "", nil)
	if status != http.StatusOK || body.Code != 0 {
		t.Fatalf("person related enhanced = %d/%d", status, body.Code)
	}
	var relResp struct {
		TotalItems int       `json:"total_items"`
		CoActors   []coActor `json:"co_actors"`
	}
	if err := json.Unmarshal(body.Data, &relResp); err != nil {
		t.Fatal(err)
	}
	if relResp.TotalItems != 3 || len(relResp.CoActors) != 1 || relResp.CoActors[0].Person.ID != "act-co" {
		t.Fatalf("unexpected person related: %+v", relResp)
	}
	// st-high-aff 里 CoActor 有重复 credit，去重后共同作品应为 2（st-fav 和 st-high-aff）。
	if relResp.CoActors[0].Count != 2 || len(relResp.CoActors[0].SharedItems) != 2 {
		t.Fatalf("expected 2 deduplicated shared items, got count=%d items=%d",
			relResp.CoActors[0].Count, len(relResp.CoActors[0].SharedItems))
	}
	if relResp.CoActors[0].PlayCount == nil || *relResp.CoActors[0].PlayCount != 6 {
		t.Fatalf("expected shared play count 6, got %+v", relResp.CoActors[0].PlayCount)
	}
	for _, tc := range []struct {
		query string
		code  int
	}{
		{"library=missing", CodeLibraryNotFound},
		{"user_id=missing", CodeInvalidParam},
		{"include_shared_items=bad", CodeInvalidParam},
	} {
		_, body = doRawRequest(t, http.MethodGet, env.server.URL+"/api/v1/people/act-fav/related?"+tc.query, "read-token", "", nil)
		if body.Code != tc.code {
			t.Fatalf("person related %q code = %d, want %d", tc.query, body.Code, tc.code)
		}
	}

	// 3. /api/v1/people 增强：按 genre/tag/year 筛选。
	status, body = doRawRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/people?library=lib&genre=Documentary&year=2019&person_type=Actor",
		"read-token", "", nil)
	if status != http.StatusOK || body.Code != 0 {
		t.Fatalf("people filtered = %d/%d", status, body.Code)
	}
	var peopleResp struct {
		Items []personView `json:"items"`
	}
	if err := json.Unmarshal(body.Data, &peopleResp); err != nil {
		t.Fatal(err)
	}
	if len(peopleResp.Items) != 1 || peopleResp.Items[0].ID != "act-cold" {
		t.Fatalf("expected act-cold only, got %+v", peopleResp.Items)
	}
	_, body = doRawRequest(t, http.MethodGet, env.server.URL+"/api/v1/people?year=bad", "read-token", "", nil)
	if body.Code != CodeInvalidParam {
		t.Fatalf("people bad year code = %d", body.Code)
	}

	// 4. /api/v1/items?sort=popular 排序：收藏优先 -> 播放次数降序。
	status, body = doRawRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/items?type=Movie&sort=popular&order=desc&user_id="+userID+"&limit=10",
		"read-token", "", nil)
	if status != http.StatusOK || body.Code != 0 {
		t.Fatalf("items sort=popular = %d/%d", status, body.Code)
	}
	var itemsResp struct {
		Items []itemView `json:"items"`
	}
	if err := json.Unmarshal(body.Data, &itemsResp); err != nil {
		t.Fatal(err)
	}
	if len(itemsResp.Items) < 3 || itemsResp.Items[0].ID != "st-fav" || itemsResp.Items[1].ID != "st-recent" {
		t.Fatalf("expected st-fav then st-recent for popular desc, got %+v", itemsResp.Items[:min(3, len(itemsResp.Items))])
	}
	_, body = doRawRequest(t, http.MethodGet, env.server.URL+"/api/v1/items?sort=popular", "read-token", "", nil)
	if body.Code != CodeInvalidParam {
		t.Fatalf("items sort=popular without user_id = %d", body.Code)
	}

	// 5. /api/v1/people/rankings 增强：sort=favorite_movie_count & only_unwatched。
	status, body, rk := getActorRankingsResponse(t,
		env.server.URL+"/api/v1/people/rankings?user_id="+userID+"&sort=favorite_movie_count&limit=10", "read-token")
	if status != http.StatusOK || body.Code != 0 || len(rk.Items) == 0 || rk.Items[0].FavoriteMovieCount != 1 {
		t.Fatalf("rankings favorite_movie_count = %d/%d items=%+v", status, body.Code, rk.Items)
	}
	_, body, _ = getActorRankingsResponse(t,
		env.server.URL+"/api/v1/people/rankings?only_watched=true&only_unwatched=true", "read-token")
	if body.Code != CodeInvalidParam {
		t.Fatalf("conflicting watch filters code = %d", body.Code)
	}
	status, body, unwatched := getActorRankingsResponse(t,
		env.server.URL+"/api/v1/people/rankings?user_id="+userID+"&only_unwatched=true", "read-token")
	if status != http.StatusOK || body.Code != 0 || unwatched.Total != 0 {
		t.Fatalf("expected 0 unwatched actors in fixture, got %+v", unwatched)
	}
}

func TestItemHasCodeAndNormalizeIssueHelpers(t *testing.T) {
	if !itemHasCode(model.Item{ProviderIDs: map[string]string{"AVScrape": "SSIS-001"}}) {
		t.Fatal("avscrape provider id should match")
	}
	if !itemHasCode(model.Item{Name: "FC2-PPV-1234567 Title"}) {
		t.Fatal("FC2 code should match")
	}
	if !itemHasCode(model.Item{SortName: "010203-456"}) {
		t.Fatal("6-digit code should match")
	}
	if itemHasCode(model.Item{Name: "Just A Movie Title"}) {
		t.Fatal("plain title should not match code")
	}
	for _, alias := range []string{"overview", "missing_overview", "image", "cover", "missing_cover",
		"people", "actors", "missing_actors", "code", "missing_code", "year", "production_year",
		"genre", "runtime", "studio"} {
		if _, ok := normalizeIncompleteIssue(alias); !ok {
			t.Fatalf("alias %q should be valid", alias)
		}
	}
	if _, ok := normalizeIncompleteIssue("nope"); ok {
		t.Fatal("nope should be invalid")
	}
}

func TestStaleWatchStatsGemsAndAuditEdgeCases(t *testing.T) {
	env, userID := seedStaleAndStatsFixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	old320d := now.Add(-320 * 24 * time.Hour)
	old320dDateOnly := old320d.Format("2006-01-02")

	// 补充边界数据：仅 UpdatedAt 无 DateCreated、无时间条目、无 PersonID 演员、导演、分集、
	// 纯 Studio 无“发行商：”标签、两个高口碑遗珠与屏蔽规则、多合作演员排序。
	baseItems := env.srv.currentIndex().AllItems()
	basePeople := env.srv.currentIndex().AllPeople()
	extraItems := []model.Item{
		{
			// 仅 UpdatedAt、日期格式 YYYY-MM-DD 的最后播放、仅 Studio 发行商、无 PersonID 演员 + 导演
			ID: "edge-updated-only", LibraryID: "lib", Type: model.TypeMovie, Name: "EDGE-001 Updated Only",
			Overview: "Edge movie", ProductionYear: 2015, CommunityRating: 9.9,
			RuntimeTicks: 18_000_000_000, SizeBytes: 400_000_000,
			UpdatedAt: old320d.Unix(),
			Studios:   []string{"FallbackStudio"},
			Images:    []model.Image{{Type: model.ImageBackdrop, Path: "/tmp/back.jpg"}},
			People: []model.ItemPerson{
				{Name: "NamelessIDActor", Type: model.RoleActor},
				{Name: "   ", Type: model.RoleActor},
				{PersonID: "dir-only", Name: "DirectorOnly", Type: model.RoleDirector},
			},
		},
		{
			// 既无 DateCreated 又无 UpdatedAt，且无标签/无工作室（测试 extractItemPublisher 返回空与零时间跳过）
			ID: "edge-no-time", LibraryID: "lib", Type: model.TypeMovie, Name: "EDGE-002 No Time",
			ProductionYear: 2025, CommunityRating: 5.0,
			People: []model.ItemPerson{{PersonID: "dir-only", Name: "DirectorOnly", Type: model.RoleDirector}},
		},
		{
			// 第二个遗珠（高口碑 + 经典年份，无收藏演员，且被用于验证分页与多条排序）
			ID: "edge-gem-2", LibraryID: "lib", Type: model.TypeMovie, Name: "EDGE-003 Classic High",
			Overview: "Classic", ProductionYear: 2010, CommunityRating: 10.0,
			DateCreated: old320dDateOnly, Studios: []string{"GemStudio"},
			Images: []model.Image{{Type: model.ImagePrimary, Path: "/tmp/g2.jpg"}},
			People: []model.ItemPerson{
				{PersonID: "act-fav", Name: "FavActor", Type: model.RoleActor},
				{PersonID: "act-co2", Name: "CoActorTwo", Type: model.RoleActor},
			},
		},
		{
			// 被负反馈屏蔽的遗珠候选
			ID: "edge-gem-hidden", LibraryID: "lib", Type: model.TypeMovie, Name: "EDGE-004 Hidden Gem",
			Overview: "Hidden", ProductionYear: 2012, CommunityRating: 9.5,
			DateCreated: old320dDateOnly,
			People:      []model.ItemPerson{{PersonID: "act-fav", Name: "FavActor", Type: model.RoleActor}},
		},
		{
			// 分集：应被 /movies/stale、/people/stale、/stats/watch 与 mode=gems 忽略
			ID: "edge-ep", LibraryID: "lib", Type: model.TypeEpisode, Name: "EDGE-EP-1",
			DateCreated: old320dDateOnly,
			People:      []model.ItemPerson{{PersonID: "act-cold", Name: "ColdActor", Type: model.RoleActor}},
		},
	}
	extraPeople := []model.Person{
		{ID: "dir-only", Name: "DirectorOnly"},
		{ID: "act-co2", Name: "CoActorTwo"},
	}
	env.srv.index.Store(index.Build(append(baseItems, extraItems...), append(basePeople, extraPeople...)))

	// 给 edge-updated-only 写入播放记录（使用 YYYY-MM-DD 日期格式），并收藏 act-co2。
	if err := env.srv.users.PutUserData(ctx, model.UserData{
		UserID: userID, ItemID: "edge-updated-only", Played: true, PlayCount: 2, LastPlayedDate: old320dDateOnly,
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.srv.users.PutUserData(ctx, model.UserData{
		UserID: userID, ItemID: "act-co2", IsFavorite: true,
	}); err != nil {
		t.Fatal(err)
	}
	// 新增隐藏规则屏蔽 edge-gem-hidden。
	if _, err := env.srv.users.UpsertRecommendationDislike(ctx, userstore.RecommendationDislike{
		UserID: userID, TargetType: userstore.DislikeTargetItem, TargetKey: "edge-gem-hidden",
		TargetLabel: "Hidden", Action: userstore.DislikeActionHide,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. /api/v1/movies/stale：空收藏用户（profile_source=favorites 返回 has_profile=false）+ UserId 别名 + exclude_favorite_actors 命中导演不误排。
	emptyUser, err := env.srv.users.CreateUser(ctx, "no-fav-user", "pw")
	if err != nil {
		t.Fatal(err)
	}
	status, body := doRawRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/movies/stale?UserId="+emptyUser.ID+"&profile_source=favorites&inactive_days=180&sort=affinity&order=asc",
		"read-token", "", nil)
	if status != http.StatusOK || body.Code != 0 {
		t.Fatalf("no-fav stale movies = %d/%d", status, body.Code)
	}
	var noFavResp staleMoviesResponse
	if err := json.Unmarshal(body.Data, &noFavResp); err != nil {
		t.Fatal(err)
	}
	if noFavResp.HasProfile || noFavResp.EffectiveProfile != "none" || noFavResp.Total == 0 {
		t.Fatalf("expected no-profile stale movies, got %+v", noFavResp)
	}

	// 2. /api/v1/people/stale：覆盖无 PersonID 演员、include_never_played=false、UserId 别名。
	status, body = doRawRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/people/stale?UserId="+userID+"&include_never_played=false&inactive_days=180&limit=10",
		"read-token", "", nil)
	if status != http.StatusOK || body.Code != 0 {
		t.Fatalf("stale people include_never_played=false = %d/%d", status, body.Code)
	}
	var spResp staleActorsResponse
	if err := json.Unmarshal(body.Data, &spResp); err != nil {
		t.Fatal(err)
	}
	foundNameless := false
	for _, entry := range spResp.Items {
		if entry.ID == "NamelessIDActor" {
			foundNameless = true
		}
	}
	if !foundNameless {
		t.Fatalf("expected NamelessIDActor in stale people, got %+v", spResp.Items)
	}

	// 3. /api/v1/stats/watch：覆盖 UserId 别名、limit=1 截断、Studio 回退发行商、无 PersonID 演员。
	status, body = doRawRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/stats/watch?UserId="+userID+"&limit=1", "read-token", "", nil)
	if status != http.StatusOK || body.Code != 0 {
		t.Fatalf("watch stats limit=1 = %d/%d", status, body.Code)
	}
	var wsResp watchStatsResponse
	if err := json.Unmarshal(body.Data, &wsResp); err != nil {
		t.Fatal(err)
	}
	if len(wsResp.ActorRanking) != 1 || len(wsResp.PublisherRanking) != 1 {
		t.Fatalf("expected limit=1 rankings, got actors=%d pubs=%d", len(wsResp.ActorRanking), len(wsResp.PublisherRanking))
	}
	if got := extractItemPublisher(model.Item{}); got != "" {
		t.Fatalf("expected empty publisher, got %q", got)
	}
	if got := extractItemPublisher(model.Item{Studios: []string{"FallbackStudio"}}); got != "FallbackStudio" {
		t.Fatalf("expected FallbackStudio, got %q", got)
	}

	// 4. /api/v1/recommendations?mode=gems：验证屏蔽规则生效、多条排序与分页。
	status, body = doRawRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/recommendations?mode=gems&user_id="+userID+"&shuffle_seed=11&limit=1&offset=0",
		"read-token", "", nil)
	if status != http.StatusOK || body.Code != 0 {
		t.Fatalf("gems paginated = %d/%d", status, body.Code)
	}
	var gemResp nativeRecommendationView
	if err := json.Unmarshal(body.Data, &gemResp); err != nil {
		t.Fatal(err)
	}
	if gemResp.Total < 2 || len(gemResp.Items) != 1 {
		t.Fatalf("expected >=2 gems paginated to 1, got total=%d len=%d", gemResp.Total, len(gemResp.Items))
	}
	for _, entry := range gemResp.Items {
		if entry.Item.ID == "edge-gem-hidden" {
			t.Fatalf("hidden gem should be excluded")
		}
	}

	// 5. /api/v1/incomplete：快速路径（无筛选）+ offset>0 无 issue 筛选 + missing 别名（仅导演无演员）。
	status, body = doRawRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/incomplete?limit=2", "read-token", "", nil)
	if status != http.StatusOK || body.Code != 0 {
		t.Fatalf("incomplete fast path = %d/%d", status, body.Code)
	}
	status, body = doRawRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/incomplete?offset=1&limit=2", "read-token", "", nil)
	if status != http.StatusOK || body.Code != 0 {
		t.Fatalf("incomplete offset path = %d/%d", status, body.Code)
	}
	status, body = doRawRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/incomplete?missing=actors&limit=10", "read-token", "", nil)
	if status != http.StatusOK || body.Code != 0 {
		t.Fatalf("incomplete missing=actors = %d/%d", status, body.Code)
	}

	// 6. /api/v1/people/{id}/related：覆盖 UserId 别名、多合作演员 limit=1 截断与收藏排序。
	status, body = doRawRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/people/act-fav/related?UserId="+userID+"&include_shared_items=true&limit=1",
		"read-token", "", nil)
	if status != http.StatusOK || body.Code != 0 {
		t.Fatalf("person related limit=1 = %d/%d", status, body.Code)
	}
	var relResp struct {
		CoActors []coActor `json:"co_actors"`
	}
	if err := json.Unmarshal(body.Data, &relResp); err != nil {
		t.Fatal(err)
	}
	if len(relResp.CoActors) != 1 || relResp.CoActors[0].Person.ID != "act-co" {
		t.Fatalf("expected act-co (2 shared) first when limit=1, got %+v", relResp.CoActors)
	}

	// 7. 纯函数边界：computeColdScore、compareOptionalFloat、parseStaleTime、resolveItemAddedTime、itemHasAnyActor。
	if got := computeColdScore(-10, 180, -0.5, true); got != 60 {
		t.Fatalf("computeColdScore negative clamp = %v, want 60", got)
	}
	if got := computeColdScore(9999, 180, 1.5, true); got != 40 {
		t.Fatalf("computeColdScore upper clamp = %v, want 40", got)
	}
	if got := computeColdScore(9999, 180, 0, false); got != 100 {
		t.Fatalf("computeColdScore no profile = %v, want 100", got)
	}
	a, b := 0.2, 0.8
	if compareOptionalFloat(nil, nil) != 0 || compareOptionalFloat(nil, &a) >= 0 ||
		compareOptionalFloat(&a, nil) <= 0 || compareOptionalFloat(&a, &b) >= 0 {
		t.Fatal("compareOptionalFloat ordering mismatch")
	}
	if _, ok := parseStaleTime("not-a-date"); ok {
		t.Fatal("invalid date should fail parseStaleTime")
	}
	if tm, s := resolveItemAddedTime(model.Item{}); !tm.IsZero() || s != "" {
		t.Fatalf("empty item should have zero added time, got %v %q", tm, s)
	}
	if itemHasAnyActor(model.Item{}, nil) {
		t.Fatal("empty actor set should return false")
	}
	if itemHasAnyActor(model.Item{People: []model.ItemPerson{{PersonID: "p1", Type: model.RoleDirector}}}, map[string]struct{}{"p1": {}}) {
		t.Fatal("director should not match itemHasAnyActor")
	}

	// 8. nil index 错误兜底（500 / CodeInternal）。
	env.srv.index.Store(nil)
	for _, path := range []string{"/api/v1/movies/stale", "/api/v1/people/stale", "/api/v1/stats/watch", "/api/v1/incomplete"} {
		status, body = doRawRequest(t, http.MethodGet, env.server.URL+path, "read-token", "", nil)
		if status != http.StatusInternalServerError || body.Code != CodeInternal {
			t.Fatalf("nil index %s = %d/%d", path, status, body.Code)
		}
	}
}
