package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"vfast/internal/model"
	"vfast/internal/userstore"
)

const historyTestUser = "0123456789abcdef0123456789abcdef"

func TestJellyfinHistorySync(t *testing.T) {
	env := newTestEnv(t)
	endpoint := env.server.URL + "/api/v1/jellyfin/history-sync"
	var phase atomic.Int32
	var calls atomic.Int32
	actorName := ""
	lastPlayed := "2025-05-04T12:13:00Z"
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.Header.Get("X-Emby-Token") != "source-secret" || r.URL.Query().Has("api_key") {
			http.Error(w, "invalid source request", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/proxy/System/Info":
			fmt.Fprint(w, `{"Id":"jellyfin-test-server"}`)
		case "/proxy/Users":
			fmt.Fprintf(w, `[{"Id":"%s","Name":"History user","LastActivityDate":%q},{"Id":"disabled","Policy":{"IsDisabled":true}}]`, historyTestUser, lastPlayed)
		case "/proxy/Items":
			query := r.URL.Query()
			if query.Get("UserId") != historyTestUser || query.Get("EnableUserData") != "true" ||
				query.Get("Fields") != "Path,ProviderIds" || query.Get("IncludeItemTypes") != "Movie,Episode" {
				t.Errorf("unexpected item query: %v", query)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			switch query.Get("StartIndex") {
			case "0":
				jellyfinWriteJSON(w, http.StatusOK, map[string]any{"Items": []historySourceItem{{
					ID: "remote", Name: "API-001", Type: "Movie", Path: env.root + "/API-001/API-001.mkv",
					UserData: &jellyfinUserData{PlayCount: 2 + int(phase.Load()), IsFavorite: true,
						PlaybackPositionTicks: 7000000, LastPlayedDate: &lastPlayed},
				}}, "TotalRecordCount": 2})
			case "1":
				if phase.Load() == 3 {
					http.Error(w, "source-secret", http.StatusUnauthorized)
					return
				}
				fmt.Fprint(w, `{"Items":[{"Id":"other","Type":"Movie","Name":"Missing","UserData":{"Played":true}}],"TotalRecordCount":2}`)
			default:
				t.Errorf("unexpected page: %v", query)
				w.WriteHeader(http.StatusBadRequest)
			}
		case "/proxy/Persons":
			query := r.URL.Query()
			if query.Get("UserId") != historyTestUser || query.Get("IsFavorite") != "true" ||
				query.Get("EnableUserData") != "true" || query.Get("StartIndex") != "" ||
				query.Get("Limit") != strconv.Itoa(historyPersonLimit) {
				t.Errorf("unexpected persons query: %v", query)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			jellyfinWriteJSON(w, http.StatusOK, map[string]any{"Items": []historySourcePerson{
				{ID: "person-local", Name: actorName, UserData: &jellyfinUserData{IsFavorite: true}},
				{ID: "person-missing", Name: "Missing Actor", UserData: &jellyfinUserData{IsFavorite: true}},
			}, "TotalRecordCount": 2})
		default:
			t.Errorf("unexpected source request: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer source.Close()
	payload := fmt.Sprintf(`{"url":%q,"api_key":"source-secret"}`, source.URL+"/proxy")
	sync := func(token, body string, want int) historySyncResult {
		t.Helper()
		resp, envelope := doRequest(t, http.MethodPost, endpoint, token, body)
		defer resp.Body.Close()
		if resp.StatusCode != want || strings.Contains(string(envelope.Data), "source-secret") {
			t.Fatalf("sync got %d %+v, want HTTP %d", resp.StatusCode, envelope, want)
		}
		return decodeJSON[historySyncResult](t, envelope.Data)
	}
	sync("", payload, http.StatusUnauthorized)
	sync("read-token", payload, http.StatusForbidden)
	sync("admin-token", `{`, http.StatusBadRequest)
	sync("admin-token", strings.Repeat("x", 8193), http.StatusRequestEntityTooLarge)
	sync("admin-token", `{"url":"file:///etc","api_key":"source-secret"}`, http.StatusBadRequest)
	for _, fields := range []string{`[]`, `null`, `{}`, `["favorites","unknown"]`} {
		sync("admin-token", strings.TrimSuffix(payload, "}")+`,"fields":`+fields+`}`, http.StatusBadRequest)
	}
	sync("admin-token", payload, http.StatusConflict)
	if calls.Load() != 0 {
		t.Fatal("invalid or unauthorized request contacted source")
	}
	profilesOnly := strings.TrimSuffix(payload, "}") + `,"fields":["user_profiles"]}`
	if result := sync("admin-token", profilesOnly, http.StatusOK); result != (historySyncResult{Users: 1}) || calls.Load() != 2 {
		t.Fatalf("profile-only sync before scan: %+v, %d requests", result, calls.Load())
	}
	env.scan(t)
	actorName = env.srv.currentIndex().AllPeople()[0].Name
	env.srv.historySyncMu.Lock()
	sync("admin-token", payload, http.StatusConflict)
	env.srv.historySyncMu.Unlock()
	result := sync("admin-token", payload, http.StatusOK)
	if result.Users != 1 || result.Matched != 1 || result.Written != 2 || result.Unmatched != 1 ||
		result.PeopleMatched != 1 || result.PeopleUnmatched != 1 {
		t.Fatalf("import: %+v", result)
	}
	_, raw := jellyfinRequest(t, http.MethodGet, env.server.URL+"/Users", "admin-token", "")
	users := decodeJSON[[]jellyfinUser](t, raw)
	if len(users) != 2 || users[1].Name != "History user" || users[1].LastActivityDate != lastPlayed {
		t.Fatalf("administrator user list: %+v", users)
	}
	_, raw = jellyfinRequest(t, http.MethodGet, env.server.URL+"/Users", "read-token", "")
	if len(decodeJSON[[]jellyfinUser](t, raw)) != 1 {
		t.Fatalf("reader was given access to imported profiles: %s", raw)
	}
	importedID := users[1].ID
	itemID := env.srv.currentIndex().AllItems()[0].ID
	personID := env.srv.currentIndex().AllPeople()[0].ID
	dataURL := env.server.URL + "/UserItems/" + itemID + "/UserData?UserId=" + importedID
	resp, raw := jellyfinRequest(t, http.MethodGet, dataURL, "admin-token", "")
	data := decodeJSON[jellyfinUserData](t, raw)
	if resp.StatusCode != 200 || data.PlayCount != 2 || !data.IsFavorite || data.PlaybackPositionTicks != 7000000 ||
		data.LastPlayedDate == nil || *data.LastPlayedDate != lastPlayed {
		t.Fatalf("read imported history: %d %+v", resp.StatusCode, data)
	}
	resp, _ = jellyfinRequest(t, http.MethodGet, dataURL, "read-token", "")
	if resp.StatusCode == 200 {
		t.Fatal("read token can access imported data")
	}
	resp, raw = jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/Persons?IsFavorite=true&UserId="+importedID, "admin-token", "")
	people := decodeJSON[jellyfinItemPage](t, raw)
	if resp.StatusCode != http.StatusOK || people.TotalRecordCount != 1 ||
		people.Items[0].ID != personID || people.Items[0].UserData == nil || !people.Items[0].UserData.IsFavorite {
		t.Fatalf("favorite persons: %d %+v", resp.StatusCode, people)
	}
	_, overviewBody := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/overview?user_id="+importedID, "read-token", "")
	var overview overviewData
	if err := json.Unmarshal(overviewBody.Data, &overview); err != nil {
		t.Fatal(err)
	}
	if overview.FavoriteActorCount != 1 || len(overview.FavoriteActors) != 1 {
		t.Fatalf("favorite actors overview: %+v", overview.FavoriteActors)
	}
	resp, _ = jellyfinRequest(t, http.MethodPost, env.server.URL+"/Users/AuthenticateByName", "admin-token",
		`{"Username":"History user","Pw":""}`)
	if resp.StatusCode != 401 {
		t.Fatal("imported account can log in without credentials")
	}
	result = sync("admin-token", payload, http.StatusOK)
	if result.Written != 0 || result.Unchanged != 2 {
		t.Fatalf("repeat: %+v", result)
	}
	phase.Store(1)
	if result = sync("admin-token", payload, http.StatusOK); result.Written != 1 {
		t.Fatalf("update: %+v", result)
	}
	if err := env.srv.users.SetFavorite(context.Background(), importedID, itemID, false); err != nil {
		t.Fatal(err)
	}
	phase.Store(2)
	if result = sync("admin-token", payload, http.StatusOK); result.Preserved != 1 || result.Written != 1 {
		t.Fatalf("preserve local: %+v", result)
	}
	phase.Store(3)
	sync("admin-token", payload, http.StatusBadGateway)
	value, err := env.srv.users.UserData(context.Background(), importedID, itemID)
	if err != nil || value.PlayCount != 4 || value.IsFavorite {
		t.Fatalf("stored user data: %+v %v", value, err)
	}
}

func TestHistorySourceFailures(t *testing.T) {
	var response atomic.Value
	response.Store(`{"Id":"test-server"}`)
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, response.Load().(string))
	}))
	client, err := newHistorySource(source.URL, "secret")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct{ body, want string }{
		{`{`, "无效"},
		{`{"Items":[],"TotalRecordCount":1}`, "提前结束"},
		{`{"Items":[{"Id":"a"},{"Id":"a"}],"TotalRecordCount":2}`, "重复"},
		{`{"Items":[{"Id":"a"}],"TotalRecordCount":0}`, "无效"},
	}
	for _, test := range tests {
		response.Store(test.body)
		if _, err := client.items(context.Background(), historyTestUser); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Fatalf("source response %s produced %v, want %s", test.body, err, test.want)
		}
	}
	peopleTests := []struct{ body, want string }{
		{`{`, "无效"},
		{`{"Items":[],"TotalRecordCount":1}`, "截断"},
		{`{"Items":[{"Id":"a"},{"Id":"a"}],"TotalRecordCount":2}`, "重复"},
		{`{"Items":[{"Id":"a"}],"TotalRecordCount":0}`, "无效"},
	}
	for _, test := range peopleTests {
		response.Store(test.body)
		if _, err := client.favoritePeople(context.Background(), historyTestUser); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Fatalf("persons response %s produced %v, want %s", test.body, err, test.want)
		}
	}
	source.Close()
	if err := client.get(context.Background(), "System/Info", nil, &struct{}{}); err == nil {
		t.Fatal("closed source accepted")
	}
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/next", http.StatusFound)
	}))
	defer redirect.Close()
	client, err = newHistorySource(redirect.URL, "secret")
	if err != nil {
		t.Fatal(err)
	}
	if err := client.get(context.Background(), "System/Info", nil, &struct{}{}); err == nil || !strings.Contains(err.Error(), "302") {
		t.Fatalf("redirect error = %v", err)
	}
}

func TestJellyfinHistoryMatching(t *testing.T) {
	matcher := newHistoryMatcher([]model.Item{
		{ID: "movie", Type: model.TypeMovie, Name: "Movie", Path: "/local/Movie.mkv", ProviderIDs: map[string]string{"IMDb": "tt1"}},
		{ID: "other", Type: model.TypeMovie, Name: "Other", Path: "/local/Other.mkv", ProviderIDs: map[string]string{"Tmdb": "2"}},
		{ID: "series", Type: model.TypeSeries, Name: "Series", Path: "/local/Series"},
		{ID: "episode", Type: model.TypeEpisode, Path: "/local/Series/episode.mkv"},
	})
	watched := &jellyfinUserData{Played: true}
	var result historySyncResult
	records := matcher.records([]historySourceItem{
		{ID: "provider", Type: "Movie", ProviderIDs: map[string]string{"imdb": "TT1"}, UserData: watched},
		{ID: "filename", Name: "Other", Path: `Z:\Other.mkv`, UserData: watched},
		{ID: "conflict", Type: "Movie", ProviderIDs: map[string]string{"imdb": "tt1", "tmdb": "2"}, UserData: watched},
		{ID: "title-only", Name: "Movie", UserData: watched},
	}, &result, userstore.HistoryAll)
	if len(records) != 2 || records[0].ItemID != "movie" || records[1].ItemID != "other" ||
		result.Matched != 2 || result.Unmatched != 1 || result.Ambiguous != 1 {
		t.Fatalf("match: %+v %+v", result, records)
	}
	result = historySyncResult{}
	records = matcher.records([]historySourceItem{
		{ID: "exact", Path: "/local/Movie.mkv", UserData: watched},
		{ID: "second", Name: "Movie", Path: "/server/Movie.mkv", UserData: watched},
	}, &result, userstore.HistoryAll)
	if len(records) != 0 || result.Ambiguous != 2 {
		t.Fatalf("remote duplicate matched: %+v %+v", result, records)
	}
	result = historySyncResult{}
	records = matcher.records([]historySourceItem{
		{ID: "episode", Type: "Episode", Path: "/local/Series/episode.mkv", UserData: watched},
		{ID: "favorite", Type: "Episode", Path: "/missing.mkv", UserData: &jellyfinUserData{IsFavorite: true}},
	}, &result, userstore.HistoryPlayed)
	if len(records) != 1 || records[0].ItemID != "episode" || !records[0].Played ||
		result.Matched != 1 || result.Unmatched != 0 {
		t.Fatalf("selected episode history: %+v %+v", result, records)
	}
}

func TestJellyfinHistoryMatchesAnAlternateVersionPath(t *testing.T) {
	matcher := newHistoryMatcher([]model.Item{
		{ID: "shared", Type: model.TypeMovie, Path: "/movies/Example/Example.mkv", Sources: []model.MediaSource{
			{Path: "/movies/Example/Example.mkv"},
			{Path: "/movies/Example/Example - 2160p.mkv"},
		}},
	})
	for _, path := range []string{"/movies/Example/Example.mkv", "/movies/Example/Example - 2160p.mkv"} {
		if id, ambiguous := matcher.match(historySourceItem{Type: model.TypeMovie, Path: path}); id != "shared" || ambiguous {
			t.Fatalf("match %s: id=%q ambiguous=%v", path, id, ambiguous)
		}
	}
}

func TestJellyfinHistoryMatchesVersionInSameFolder(t *testing.T) {
	matcher := newHistoryMatcher([]model.Item{
		{ID: "snos", Type: model.TypeMovie, Name: "SNOS-316",
			Path: "/media/japan/木村愛心/SNOS-316/SNOS-316.mp4", RootPath: "/media/japan"},
		{ID: "snos-alt", Type: model.TypeMovie, Name: "SNOS-316",
			Path: "/media/japan/木村愛心/SNOS-316/SNOS-316-uncensored.mp4", RootPath: "/media/japan"},
	})
	id, ambiguous := matcher.match(historySourceItem{
		Type: "Movie", Name: "SNOS-316",
		Path: "/japan/木村愛心/SNOS-316/SNOS-316.mp4",
	})
	if id != "snos" || ambiguous {
		t.Fatalf("match version: id=%q ambiguous=%v", id, ambiguous)
	}
}

func TestJellyfinHistoryMatchesRootRelativeDuplicates(t *testing.T) {
	favorite := &jellyfinUserData{IsFavorite: true}
	matcher := newHistoryMatcher([]model.Item{
		{
			ID: "dass-japan", Type: model.TypeMovie, Name: "DASS-414 弓乃りむ",
			Path: "/media/japan/弓乃りむ/DASS-414/DASS-414-C.mp4", RootPath: "/media/japan",
			ProviderIDs: map[string]string{"avscrape": "DASS-414"},
		},
		{
			ID: "dass-extend", Type: model.TypeMovie, Name: "DASS-414 弓乃りむ",
			Path: "/media/extend/弓乃りむ/DASS-414/DASS-414-C.mp4", RootPath: "/media/extend",
			ProviderIDs: map[string]string{"avscrape": "DASS-414"},
		},
		{
			ID: "mdsr", Type: model.TypeMovie, Name: "2024 05 03 妖女榨汁 淫妖出世",
			Path: "/media/domestic/共演/MDSR-0001-5 2024.05.03/2024.05.03.mp4", RootPath: "/media/domestic",
		},
	})
	var result historySyncResult
	records := matcher.records([]historySourceItem{
		{
			ID: "jf-dass", Type: "Movie", Name: "DASS-414 弓乃りむ",
			Path:        "/japan/弓乃りむ/DASS-414/DASS-414-C.mp4",
			ProviderIDs: map[string]string{"avscrape": "DASS-414"}, UserData: favorite,
		},
		{
			ID: "jf-mdsr", Type: "Movie", Name: "淫妖出世",
			Path: "/domestic/共演/MDSR-0001-5 2024.05.03/2024.05.03.mp4", UserData: favorite,
		},
	}, &result, userstore.HistoryAll)
	if len(records) != 2 || records[0].ItemID != "dass-japan" || records[1].ItemID != "mdsr" ||
		result.Matched != 2 || result.Ambiguous != 0 || result.Unmatched != 0 {
		t.Fatalf("root-relative matching: %+v %+v", result, records)
	}
}
