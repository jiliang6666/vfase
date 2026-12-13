package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/userstore"
)

func handlerResponse(t *testing.T, handler http.HandlerFunc, target string) []byte {
	t.Helper()
	recorder := httptest.NewRecorder()
	handler(recorder, httptest.NewRequest(http.MethodGet, target, nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s = %d %s", target, recorder.Code, recorder.Body.String())
	}
	return recorder.Body.Bytes()
}

func TestJellyfinFilterAndStudioBitmapScope(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{
		ID: "a-movie", LibraryID: "lib", Name: "A Movie", Genres: []string{"Drama"},
		Tags: []string{"tag-a"}, Studios: []string{"Studio A"}, ProductionYear: 2020,
	})
	env.addItem(t, model.Item{
		ID: "b-movie", LibraryID: "lib2", Name: "B Movie", Genres: []string{"Comedy"},
		Tags: []string{"tag-b"}, Studios: []string{"Studio B"}, ProductionYear: 2021,
	})
	env.addItem(t, model.Item{
		ID: "a-series", LibraryID: "lib", Type: model.TypeSeries, Name: "A Series",
		Genres: []string{"Series Genre"}, Tags: []string{"series-tag"}, ProductionYear: 2022,
	})
	libraryID := userstore.PublicLibraryID("lib")

	filters := decodeJSON[jellyfinFilterOptions](t, handlerResponse(t, env.srv.handleJellyfinFilters,
		"/Items/Filters?ParentId="+libraryID+"&IncludeItemTypes=Movie"))
	if !reflect.DeepEqual(filters.Genres, []string{"Drama"}) ||
		!reflect.DeepEqual(filters.Tags, []string{"tag-a"}) ||
		!reflect.DeepEqual(filters.Years, []int{2020}) {
		t.Fatalf("scoped filters = %+v", filters)
	}

	seriesFilters := decodeJSON[jellyfinFilterOptions](t, handlerResponse(t, env.srv.handleJellyfinFilters,
		"/Items/Filters?IncludeItemTypes=Series"))
	if !reflect.DeepEqual(seriesFilters.Genres, []string{"Series Genre"}) ||
		!reflect.DeepEqual(seriesFilters.Years, []int{2022}) {
		t.Fatalf("type filters = %+v", seriesFilters)
	}

	studios := decodeJSON[jellyfinItemPageStudio](t, handlerResponse(t, env.srv.handleJellyfinStudios,
		"/Studios?ParentId="+libraryID))
	if len(studios.Items) != 1 || studios.Items[0].Name != "Studio A" {
		t.Fatalf("library studios = %+v", studios)
	}
	allStudios := decodeJSON[jellyfinItemPageStudio](t, handlerResponse(t, env.srv.handleJellyfinStudios, "/Studios"))
	if len(allStudios.Items) != 2 || allStudios.Items[0].Name != "Studio A" || allStudios.Items[1].Name != "Studio B" {
		t.Fatalf("all studios = %+v", allStudios)
	}
}

func TestJellyfinItemsCandidateFiltersAndUserDataPage(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{
		ID: "item-a", LibraryID: "lib", Name: "Alpha", Genres: []string{"Drama"}, ProductionYear: 2020,
	})
	env.addItem(t, model.Item{
		ID: "item-b", LibraryID: "lib", Name: "Beta", Genres: []string{"Drama"}, ProductionYear: 2020,
	})
	env.addItem(t, model.Item{
		ID: "item-c", LibraryID: "lib", Name: "Gamma", Genres: []string{"Comedy"}, ProductionYear: 2021,
	})
	env.addItem(t, model.Item{
		ID: "item-d", LibraryID: "lib2", Name: "Delta", Genres: []string{"Drama"}, ProductionYear: 2020,
	})
	ctx := context.Background()
	for _, value := range []model.UserData{
		{UserID: userstore.DefaultUserID, ItemID: "item-a", IsFavorite: true, LastPlayedDate: "2026-02-01T00:00:00Z"},
		{UserID: userstore.DefaultUserID, ItemID: "item-b", Played: true, LastPlayedDate: "2026-03-01T00:00:00Z"},
	} {
		if err := env.srv.users.PutUserData(ctx, value); err != nil {
			t.Fatal(err)
		}
	}
	libraryID := userstore.PublicLibraryID("lib")
	token, err := env.srv.users.IssueToken(ctx, userstore.DefaultUserID)
	if err != nil {
		t.Fatal(err)
	}
	items := env.srv.requireJellyfin(accessRead, env.srv.handleJellyfinItems)
	authenticatedItems := func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("X-Emby-Token", token)
		items(w, r)
	}

	page := decodeJSON[jellyfinItemPage](t, handlerResponse(t, authenticatedItems,
		"/Items?IncludeItemTypes=Movie&ParentId="+libraryID+"&Genres=Drama&Limit=1&SortBy=DatePlayed&SortOrder=Descending"))
	if page.TotalRecordCount != 2 || len(page.Items) != 1 || page.Items[0].ID != "item-b" ||
		page.Items[0].UserData == nil || !page.Items[0].UserData.Played {
		t.Fatalf("date-played page = %+v", page)
	}

	favorites := decodeJSON[jellyfinItemPage](t, handlerResponse(t, authenticatedItems,
		"/Items?IncludeItemTypes=Movie&IsFavorite=true&UserId="+userstore.DefaultUserID))
	if favorites.TotalRecordCount != 1 || len(favorites.Items) != 1 || favorites.Items[0].ID != "item-a" ||
		favorites.Items[0].UserData == nil || !favorites.Items[0].UserData.IsFavorite {
		t.Fatalf("favorite items = %+v", favorites)
	}
	played := decodeJSON[jellyfinItemPage](t, handlerResponse(t, authenticatedItems,
		"/Items?IncludeItemTypes=Movie&IsPlayed=true&UserId="+userstore.DefaultUserID))
	if played.TotalRecordCount != 1 || len(played.Items) != 1 || played.Items[0].ID != "item-b" {
		t.Fatalf("played items = %+v", played)
	}
	secondLibrary := decodeJSON[jellyfinItemPage](t, handlerResponse(t, authenticatedItems,
		"/Items?IncludeItemTypes=Movie&ParentId="+userstore.PublicLibraryID("lib2")))
	if secondLibrary.TotalRecordCount != 1 || secondLibrary.Items[0].ID != "item-d" {
		t.Fatalf("library items = %+v", secondLibrary)
	}
	byIDs := decodeJSON[jellyfinItemPage](t, handlerResponse(t, authenticatedItems,
		"/Items?Ids=item-a,item-c&IncludeItemTypes=Movie"))
	if byIDs.TotalRecordCount != 2 || len(byIDs.Items) != 2 ||
		byIDs.Items[0].ID != "item-a" || byIDs.Items[1].ID != "item-c" ||
		byIDs.Items[0].UserData == nil || !byIDs.Items[0].UserData.IsFavorite {
		t.Fatalf("items by ids = %+v", byIDs)
	}
	byIDsFiltered := decodeJSON[jellyfinItemPage](t, handlerResponse(t, authenticatedItems,
		"/Items?Ids=item-a,item-c&IncludeItemTypes=Movie&Genres=Comedy"))
	if byIDsFiltered.TotalRecordCount != 1 || len(byIDsFiltered.Items) != 1 || byIDsFiltered.Items[0].ID != "item-c" {
		t.Fatalf("items by ids with filters = %+v", byIDsFiltered)
	}
	pageOnly := decodeJSON[jellyfinItemPage](t, handlerResponse(t, authenticatedItems,
		"/Items?IncludeItemTypes=Movie&ParentId="+libraryID+"&Limit=1"))
	if pageOnly.TotalRecordCount != 3 || len(pageOnly.Items) != 1 ||
		pageOnly.Items[0].ID != "item-a" || pageOnly.Items[0].UserData == nil {
		t.Fatalf("page-only user data = %+v", pageOnly)
	}
}

func TestDashboardEmptyCandidatesAndMissingUserStore(t *testing.T) {
	env := newNativeTestEnv(t)
	envelope := decodeJSON[envelopeBody](t, handlerResponse(t, env.srv.handleMovies, "/api/v1/movies"))
	var movies struct {
		Items   []map[string]any `json:"items"`
		Total   int              `json:"total"`
		Summary map[string]int   `json:"summary"`
	}
	if err := json.Unmarshal(envelope.Data, &movies); err != nil {
		t.Fatal(err)
	}
	if movies.Total != 0 || len(movies.Items) != 0 || movies.Summary["total"] != 0 {
		t.Fatalf("empty movies = %+v", movies)
	}

	users := env.srv.users
	env.srv.users = nil
	defer func() { env.srv.users = users }()
	if body := handlerResponse(t, env.srv.handleMovies, "/api/v1/movies"); len(body) == 0 {
		t.Fatal("movies without user store returned empty body")
	}
	overviewEnvelope := decodeJSON[envelopeBody](t, handlerResponse(t, env.srv.handleOverview, "/api/v1/overview"))
	overview := decodeJSON[overviewData](t, overviewEnvelope.Data)
	if overview.UserID != userstore.DefaultUserID || overview.Favorites != 0 {
		t.Fatalf("overview without user store = %+v", overview)
	}
}

func TestJellyfinItemsZeroYearFallback(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "unknown-year", Name: "Unknown Year"})
	env.addItem(t, model.Item{ID: "known-year", Name: "Known Year", ProductionYear: 2020})
	page := decodeJSON[jellyfinItemPage](t, handlerResponse(t, env.srv.handleJellyfinItems,
		"/Items?IncludeItemTypes=Movie&Years=0"))
	if page.TotalRecordCount != 1 || len(page.Items) != 1 || page.Items[0].ID != "unknown-year" {
		t.Fatalf("zero-year filter = %+v", page)
	}
}

func TestJellyfinItemsProjectionFlags(t *testing.T) {
	env := newNativeTestEnv(t)
	item := env.addItem(t, model.Item{
		ID: "projection-item", Name: "Projection Item",
		Images: []model.Image{{
			ItemID: "projection-item", Type: model.ImagePrimary,
			Path: "/images/projection-item/poster.jpg", ETag: "projection-poster",
		}},
	})
	if err := env.srv.users.PutUserData(context.Background(), model.UserData{
		UserID: userstore.DefaultUserID, ItemID: item.ID, IsFavorite: true,
	}); err != nil {
		t.Fatal(err)
	}

	full := decodeJSON[jellyfinItemPage](t, handlerResponse(t, env.srv.handleJellyfinItems,
		"/Items?Ids="+item.ID))
	if len(full.Items) != 1 || full.Items[0].ImageTags["Primary"] == "" ||
		full.Items[0].UserData == nil || !full.Items[0].UserData.IsFavorite {
		t.Fatalf("default projection = %+v", full.Items)
	}

	light := decodeJSON[jellyfinItemPage](t, handlerResponse(t, env.srv.handleJellyfinItems,
		"/Items?Ids="+item.ID+"&EnableImages=false&EnableUserData=false"))
	if len(light.Items) != 1 || light.Items[0].ID != item.ID {
		t.Fatalf("light projection items = %+v", light.Items)
	}
	if len(light.Items[0].ImageTags) != 0 || len(light.Items[0].BackdropImageTags) != 0 ||
		light.Items[0].UserData != nil {
		t.Fatalf("light projection retained optional fields = %+v", light.Items[0])
	}

	filtered := decodeJSON[jellyfinItemPage](t, handlerResponse(t, env.srv.handleJellyfinItems,
		"/Items?Ids="+item.ID+"&IsFavorite=true&EnableUserData=false&UserId="+userstore.DefaultUserID))
	if len(filtered.Items) != 1 || filtered.Items[0].ID != item.ID || filtered.Items[0].UserData != nil {
		t.Fatalf("filter without user data projection = %+v", filtered.Items)
	}
}

func TestWatchStatisticsIgnoresUnindexedWatchTotals(t *testing.T) {
	env := newNativeTestEnv(t)
	movie := env.addItem(t, model.Item{
		ID: "watched-movie", Name: "Watched", People: []model.ItemPerson{
			{PersonID: "actor", Name: "Actor", Type: model.RoleActor},
		},
	})
	env.addItem(t, model.Item{ID: "watched-series", Type: model.TypeSeries, Name: "Series"})
	insertWatchStatisticsTestIntervals(t, env, []watchStatisticsTestInterval{
		{UserID: userstore.DefaultUserID, ItemID: movie.ID, Milliseconds: 2000},
		{UserID: userstore.DefaultUserID, ItemID: "watched-series", Milliseconds: 3000},
		{UserID: userstore.DefaultUserID, ItemID: "missing-item", Milliseconds: 4000},
	})
	server := newWatchStatisticsHandlerServer(t, env)
	_, envelope, payload := getWatchStatisticsTestResponse(t, server.URL+"/api/v1/playback/statistics")
	if envelope.Code != CodeOK || len(payload.Movies) != 1 || payload.Movies[0].ID != movie.ID ||
		payload.Movies[0].WatchedMilliseconds != 2000 ||
		len(payload.Actors) != 1 || payload.Actors[0].WatchedMilliseconds != 2000 {
		t.Fatalf("watch statistics = %+v", payload)
	}
}

func TestHistoryMatcherFromIndexMatchesLegacy(t *testing.T) {
	items := []model.Item{
		{ID: "movie", Type: model.TypeMovie, Name: "Movie", Path: "/local/Movie.mkv", ProviderIDs: map[string]string{"IMDb": "tt1"}},
		{ID: "episode", Type: model.TypeEpisode, Name: "Episode", Path: "/local/Episode.mkv"},
		{ID: "series", Type: model.TypeSeries, Name: "Series", Path: "/local/Series"},
	}
	legacy := newHistoryMatcher(items)
	fromIndex := newHistoryMatcherFromIndex(index.Build(items, nil))
	for _, source := range []historySourceItem{
		{Type: model.TypeMovie, Path: "/local/Movie.mkv", ProviderIDs: map[string]string{"imdb": "TT1"}},
		{Type: model.TypeEpisode, Name: "Episode", Path: "/local/Episode.mkv"},
		{Type: model.TypeSeries, Path: "/local/Series"},
	} {
		id, ambiguous := legacy.match(source)
		gotID, gotAmbiguous := fromIndex.match(source)
		if id != gotID || ambiguous != gotAmbiguous {
			t.Fatalf("matcher mismatch for %+v: legacy=%q/%v index=%q/%v", source, id, ambiguous, gotID, gotAmbiguous)
		}
	}
	if len(newHistoryMatcherFromIndex(nil).keys) != 0 {
		t.Fatal("nil index matcher should be empty")
	}
}
