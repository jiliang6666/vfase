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

func TestOverviewFavoriteListsAreCapped(t *testing.T) {
	env := newTestEnv(t)
	items := make([]model.Item, 0, dashboardFavoriteLimit+10)
	people := make([]model.Person, 0, dashboardFavoriteLimit+10)
	for i := 0; i < dashboardFavoriteLimit+10; i++ {
		id := fmt.Sprintf("m%04d", i)
		personID := fmt.Sprintf("p%04d", i)
		name := fmt.Sprintf("Movie %04d", i)
		personName := fmt.Sprintf("Actor %04d", i)
		items = append(items, model.Item{
			ID: id, Type: model.TypeMovie, Name: name, SortName: name,
			LibraryID: "lib", ProductionYear: 2020,
		})
		people = append(people, model.Person{ID: personID, Name: personName})
		if err := env.srv.users.PutUserData(context.Background(), model.UserData{
			UserID: userstore.DefaultUserID, ItemID: id, IsFavorite: true,
		}); err != nil {
			t.Fatal(err)
		}
		if err := env.srv.users.PutUserData(context.Background(), model.UserData{
			UserID: userstore.DefaultUserID, ItemID: personID, IsFavorite: true,
		}); err != nil {
			t.Fatal(err)
		}
	}
	env.srv.index.Store(index.Build(items, people))
	_, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/overview", "read-token", "")
	var overview overviewData
	if err := json.Unmarshal(body.Data, &overview); err != nil {
		t.Fatal(err)
	}
	if overview.FavoriteMovieCount != dashboardFavoriteLimit+10 ||
		len(overview.FavoriteMovies) != dashboardFavoriteLimit {
		t.Fatalf("favorite movies = %d/%d", overview.FavoriteMovieCount, len(overview.FavoriteMovies))
	}
	if overview.FavoriteActorCount != dashboardFavoriteLimit+10 ||
		len(overview.FavoriteActors) != dashboardFavoriteLimit {
		t.Fatalf("favorite actors = %d/%d", overview.FavoriteActorCount, len(overview.FavoriteActors))
	}
	for i := 1; i < len(overview.FavoriteActors); i++ {
		if overview.FavoriteActors[i-1] > overview.FavoriteActors[i] {
			t.Fatalf("favorite actors are not sorted: %+v", overview.FavoriteActors[:4])
		}
	}
}

func TestMovieStatusFilterCombinations(t *testing.T) {
	env := newTestEnv(t)
	items := dashboardItems()
	env.srv.index.Store(index.Build(items, nil))
	for _, value := range []model.UserData{
		{UserID: userstore.DefaultUserID, ItemID: "m1", PlaybackPositionTicks: 100},
		{UserID: userstore.DefaultUserID, ItemID: "m2", Played: true, PlayCount: 1},
		{UserID: userstore.DefaultUserID, ItemID: "m3"},
	} {
		if err := env.srv.users.PutUserData(context.Background(), value); err != nil {
			t.Fatal(err)
		}
	}
	for _, test := range []struct {
		status string
		want   int
	}{
		{"watched", 1},
		{"resume", 1},
		{"unplayed", 1},
		{"", 3},
	} {
		query := ""
		if test.status != "" {
			query = "?status=" + test.status
		}
		_, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/movies"+query, "read-token", "")
		var payload struct {
			Total   int            `json:"total"`
			Summary map[string]int `json:"summary"`
		}
		if err := json.Unmarshal(body.Data, &payload); err != nil {
			t.Fatal(err)
		}
		if payload.Total != test.want {
			t.Fatalf("status %q total = %d, want %d", test.status, payload.Total, test.want)
		}
	}
	_, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/movies", "read-token", "")
	var payload struct {
		Summary map[string]int `json:"summary"`
	}
	if err := json.Unmarshal(body.Data, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Summary["watched"] != 1 || payload.Summary["resume"] != 1 || payload.Summary["unplayed"] != 1 {
		t.Fatalf("summary = %+v", payload.Summary)
	}
}

func TestHistoryPersonMatcherHandlesAmbiguousAndMissingNames(t *testing.T) {
	ix := index.Build(nil, []model.Person{
		{ID: "p1", Name: "Ann Lee"},
		{ID: "p2", Name: "ann   lee"},
		{ID: "p3", Name: "Bob"},
	})
	matcher := newHistoryPersonMatcherFromIndex(ix)
	result := historySyncResult{}
	records := matcher.records([]historySourcePerson{
		{ID: "r1", Name: "ANN LEE", UserData: &jellyfinUserData{IsFavorite: true}},
		{ID: "r2", Name: "Bob", UserData: &jellyfinUserData{IsFavorite: true}},
		{ID: "r3", Name: "Nobody", UserData: &jellyfinUserData{IsFavorite: true}},
		{ID: "r4", Name: "Bob"},
		{ID: "r5", Name: "Bob", UserData: &jellyfinUserData{IsFavorite: false}},
	}, &result, userstore.HistoryFavorite)
	if result.PeopleAmbiguous != 1 || result.PeopleMatched != 1 || result.PeopleUnmatched != 1 {
		t.Fatalf("person match counters = %+v", result)
	}
	if len(records) != 1 || records[0].ItemID != "p3" || !records[0].IsFavorite {
		t.Fatalf("person records = %+v", records)
	}
	if empty := newHistoryPersonMatcherFromIndex(nil); len(empty) != 0 {
		t.Fatalf("nil index matcher = %+v", empty)
	}
}
