package api

import (
	"context"
	"net/http"
	"testing"

	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/userstore"
)

func TestJellyfinLatestSortsFiltersAndGroups(t *testing.T) {
	env := newTestEnv(t)
	libraryID := "lib"
	items := []model.Item{
		{ID: "movie-old", LibraryID: libraryID, Type: model.TypeMovie, Name: "Old",
			DateCreated: "2025-01-01T00:00:00Z", UpdatedAt: 9_000_000_000},
		{ID: "movie-new", LibraryID: libraryID, Type: model.TypeMovie, Name: "New",
			DateCreated: "2025-03-01T00:00:00Z", UpdatedAt: 1},
		{ID: "movie-played", LibraryID: libraryID, Type: model.TypeMovie, Name: "Played",
			DateCreated: "2025-04-01T00:00:00Z"},
		{ID: "series-a", LibraryID: libraryID, Type: model.TypeSeries, Name: "Series A",
			DateCreated: "2024-01-01T00:00:00Z"},
		{ID: "ep-a1", LibraryID: libraryID, Type: model.TypeEpisode, Name: "A1", SeriesID: "series-a",
			Series: "Series A", DateCreated: "2025-05-01T00:00:00Z"},
		{ID: "ep-a2", LibraryID: libraryID, Type: model.TypeEpisode, Name: "A2", SeriesID: "series-a",
			Series: "Series A", DateCreated: "2025-05-02T00:00:00Z"},
		{ID: "series-b", LibraryID: libraryID, Type: model.TypeSeries, Name: "Series B",
			DateCreated: "2024-01-01T00:00:00Z"},
		{ID: "ep-b1", LibraryID: libraryID, Type: model.TypeEpisode, Name: "B1", SeriesID: "series-b",
			Series: "Series B", DateCreated: "2025-04-15T00:00:00Z"},
	}
	env.srv.index.Store(index.Build(items, nil))
	if err := env.srv.users.PutUserData(context.Background(), model.UserData{
		UserID: userstore.DefaultUserID, ItemID: "movie-played", Played: true,
	}); err != nil {
		t.Fatal(err)
	}

	request := func(path string, status int) []jellyfinItem {
		t.Helper()
		resp, body := jellyfinRequest(t, http.MethodGet, env.server.URL+path, "read-token", "")
		if resp.StatusCode != status {
			t.Fatalf("GET %s = %d, want %d: %s", path, resp.StatusCode, status, body)
		}
		if status != http.StatusOK {
			return nil
		}
		return decodeJSON[[]jellyfinItem](t, body)
	}

	latest := request("/Items/Latest?Limit=10", http.StatusOK)
	if got := itemIDs(latest); !equalStrings(got, []string{"series-a", "series-b", "movie-new", "movie-old"}) {
		t.Fatalf("latest = %v", got)
	}
	if latest[0].ChildCount != 2 || latest[1].ChildCount != 1 {
		t.Fatalf("latest child counts = %d, %d", latest[0].ChildCount, latest[1].ChildCount)
	}
	if latest[0].UserData == nil || latest[0].UserData.Played {
		t.Fatalf("series user data = %+v", latest[0].UserData)
	}

	if got := itemIDs(request("/Items/Latest?Limit=10&GroupItems=false", http.StatusOK)); !equalStrings(got,
		[]string{"ep-a2", "ep-a1", "ep-b1", "movie-new", "movie-old"}) {
		t.Fatalf("ungrouped latest = %v", got)
	}
	if got := itemIDs(request("/Items/Latest?Limit=10&IncludeItemTypes=Movie", http.StatusOK)); !equalStrings(got,
		[]string{"movie-new", "movie-old"}) {
		t.Fatalf("movie latest = %v", got)
	}
	if got := itemIDs(request("/Items/Latest?Limit=10&IsPlayed=true", http.StatusOK)); !equalStrings(got,
		[]string{"movie-played"}) {
		t.Fatalf("played latest = %v", got)
	}
	if got := itemIDs(request("/Items/Latest?Limit=10&GroupItems=false&ParentId=series-a", http.StatusOK)); !equalStrings(got,
		[]string{"ep-a2", "ep-a1"}) {
		t.Fatalf("series latest = %v", got)
	}
	if got := request("/Users/"+userstore.DefaultUserID+"/Items/Latest?Limit=1", http.StatusOK); len(got) != 1 {
		t.Fatalf("legacy latest = %+v", got)
	}
	request("/Items/Latest?UserId=missing", http.StatusNotFound)
}

func TestJellyfinTimestampNormalizesSidecarDates(t *testing.T) {
	for _, test := range []struct {
		input string
		want  string
	}{
		{"2026-12-02 15:47:32", "2026-12-02T15:47:32Z"},
		{"2026-12-02T15:47:32Z", "2026-12-02T15:47:32Z"},
		{"2026-12-02", "2026-12-02T00:00:00Z"},
		{"", ""},
		{"not-a-date", "not-a-date"},
	} {
		if got := jellyfinTimestamp(test.input); got != test.want {
			t.Fatalf("jellyfinTimestamp(%q) = %q, want %q", test.input, got, test.want)
		}
	}
}

func itemIDs(items []jellyfinItem) []string {
	ids := make([]string, len(items))
	for i, item := range items {
		ids[i] = item.ID
	}
	return ids
}

func equalStrings(left, right []string) bool {
	if len(left) != len(right) {
		return false
	}
	for i := range left {
		if left[i] != right[i] {
			return false
		}
	}
	return true
}
