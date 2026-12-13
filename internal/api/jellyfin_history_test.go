package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"vfast/internal/index"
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
			if query.Get("IsFavorite") == "true" {
				if query.Get("UserId") != historyTestUser ||
					query.Get("EnableUserData") != "true" || query.Get("StartIndex") != "" ||
					query.Get("Limit") != strconv.Itoa(historyPersonLimit) {
					t.Errorf("unexpected favorite persons query: %v", query)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				jellyfinWriteJSON(w, http.StatusOK, map[string]any{"Items": []historySourcePerson{
					{ID: "person-local", Name: actorName, UserData: &jellyfinUserData{IsFavorite: true}},
					{ID: "person-missing", Name: "Missing Actor", UserData: &jellyfinUserData{IsFavorite: true}},
				}, "TotalRecordCount": 2})
				return
			}
			if query.Get("EnableImages") != "true" || query.Get("Limit") != strconv.Itoa(historyPersonLimit) {
				t.Errorf("unexpected persons profile query: %v", query)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			jellyfinWriteJSON(w, http.StatusOK, map[string]any{"Items": []historySourcePerson{
				{
					ID: "person-local", Name: actorName, OriginalTitle: "Orig Actor",
					Overview: "Jellyfin bio", PremiereDate: "1998-03-31T00:00:00.0000000Z",
					Tags: []string{"TagA"}, ProviderIDs: map[string]string{"Tmdb": "999"},
					ImageTags: map[string]string{"Primary": "img-tag-1"},
				},
				{ID: "person-missing", Name: "Missing Actor", Overview: "Ignored"},
			}, "TotalRecordCount": 2})
		case "/proxy/Items/person-local/Images/Primary":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0})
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
		result.PeopleMatched != 1 || result.PeopleUnmatched != 1 ||
		result.PeopleProfilesUpdated != 1 || result.PeopleAvatarsSynced != 1 {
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
	personResp, personEnv := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/people/"+personID, "read-token", "")
	personResp.Body.Close()
	syncedPerson := decodeJSON[model.Person](t, personEnv.Data)
	if syncedPerson.Overview != "Jellyfin bio" || syncedPerson.BirthDate != "1998-03-31" ||
		syncedPerson.OriginalName != "Orig Actor" || syncedPerson.ImagePath == "" ||
		syncedPerson.ProviderIDs["Tmdb"] != "999" || len(syncedPerson.Tags) != 1 || syncedPerson.Tags[0] != "TagA" {
		t.Fatalf("synced person profile: %+v", syncedPerson)
	}
	imgResp, err := http.Get(env.server.URL + "/api/v1/people/" + personID + "/images/Primary?api_key=read-token")
	if err != nil {
		t.Fatal(err)
	}
	imgResp.Body.Close()
	if imgResp.StatusCode != http.StatusOK {
		t.Fatalf("synced person avatar HTTP %d", imgResp.StatusCode)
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

func TestJellyfinHistoryMatchesMultiLevelMountNFCAndMultiVersion(t *testing.T) {
	matcher := newHistoryMatcher([]model.Item{
		{
			ID: "nested-japan", Type: model.TypeMovie, Name: "SNOS-316",
			Path: "/Volumes/nas/japan/木村愛心/SNOS-316/SNOS-316.mp4", RootPath: "/Volumes/nas/japan",
		},
		{
			ID: "nested-extend", Type: model.TypeMovie, Name: "SNOS-316",
			Path: "/Volumes/nas/extend/木村愛心/SNOS-316/SNOS-316.mp4", RootPath: "/Volumes/nas/extend",
		},
		{
			ID: "nfc-movie", Type: model.TypeMovie, Name: "明里つむぎ",
			Path: "/media/japan/明里つむぎ/IPX-001/IPX-001.mp4", RootPath: "/media/japan",
		},
		{
			ID: "multi-ver", Type: model.TypeMovie, Name: "MIDV-001",
			Path: "/media/japan/MIDV-001/MIDV-001.mp4", RootPath: "/media/japan",
			Sources: []model.MediaSource{
				{Path: "/media/japan/MIDV-001/MIDV-001.mp4"},
				{Path: "/media/japan/MIDV-001/MIDV-001-C.mp4"},
			},
		},
	})
	t1 := "2025-05-01T10:00:00Z"
	t2 := "2025-06-01T10:00:00Z"
	// NFD form of "つむぎ" (ぎ = き + U+3099)
	nfdPath := "/vol1/media/japan/明里つむき\u3099/IPX-001/IPX-001.mp4"
	var result historySyncResult
	records := matcher.records([]historySourceItem{
		{
			ID: "jf-nested", Type: "Movie", Name: "不同标题",
			Path:     "/vol1/1000/japan/木村愛心/SNOS-316/SNOS-316.mp4",
			UserData: &jellyfinUserData{PlayCount: 5, Played: true},
		},
		{
			ID: "jf-nested-unwatched-dup", Type: "Movie", Name: "SNOS-316",
			Path:     "/vol1/1000/japan/木村愛心/SNOS-316/SNOS-316.mp4",
			UserData: &jellyfinUserData{},
		},
		{
			ID: "jf-nfc", Type: "Movie", Name: "明里つむき\u3099",
			Path:     nfdPath,
			UserData: &jellyfinUserData{PlayCount: 12, IsFavorite: true},
		},
		{
			ID: "jf-mv-1", Type: "Movie", Name: "MIDV-001",
			Path:     "/data/japan/MIDV-001/MIDV-001.mp4",
			UserData: &jellyfinUserData{PlayCount: 3, Played: true, LastPlayedDate: &t1},
		},
		{
			ID: "jf-mv-2", Type: "Movie", Name: "MIDV-001",
			Path:     "/data/japan/MIDV-001/MIDV-001-C.mp4",
			UserData: &jellyfinUserData{PlayCount: 4, IsFavorite: true, PlaybackPositionTicks: 900, LastPlayedDate: &t2},
		},
	}, &result, userstore.HistoryAll)
	byID := make(map[string]model.UserData, len(records))
	for _, rec := range records {
		byID[rec.ItemID] = rec
	}
	if result.Matched != 4 || result.Ambiguous != 0 || result.Unmatched != 0 {
		t.Fatalf("unexpected sync counts: %+v", result)
	}
	if byID["nested-japan"].PlayCount != 5 {
		t.Fatalf("nested-japan = %+v", byID["nested-japan"])
	}
	if byID["nfc-movie"].PlayCount != 12 || !byID["nfc-movie"].IsFavorite {
		t.Fatalf("nfc-movie = %+v", byID["nfc-movie"])
	}
	mv := byID["multi-ver"]
	if mv.PlayCount != 7 || !mv.Played || !mv.IsFavorite || mv.PlaybackPositionTicks != 900 || mv.LastPlayedDate != t2 {
		t.Fatalf("multi-ver merged = %+v", mv)
	}
}

func TestJellyfinPeopleProfilesOnlySyncPreservesExistingAndHandlesMissingImage(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	person := env.srv.currentIndex().AllPeople()[0]
	person.Overview = "Local bio"
	if err := env.srv.scanner.UpdatePerson(context.Background(), person); err != nil {
		t.Fatal(err)
	}
	env.srv.applyItemMutation(index.Mutation{Person: &person})

	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Persons":
			jellyfinWriteJSON(w, http.StatusOK, map[string]any{"Items": []historySourcePerson{
				{
					ID: "remote-p", Name: person.Name, Overview: "Remote bio",
					PremiereDate: "1999-01-02T00:00:00Z",
					ImageTags:    map[string]string{"Primary": "missing-img"},
				},
			}, "TotalRecordCount": 1})
		case "/Items/remote-p/Images/Primary":
			w.WriteHeader(http.StatusNotFound)
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer source.Close()

	body := fmt.Sprintf(`{"url":%q,"api_key":"secret","fields":["people_profiles"]}`, source.URL)
	resp, envelope := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/jellyfin/history-sync", "admin-token", body)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("people_profiles sync failed: %d %+v", resp.StatusCode, envelope)
	}
	res := decodeJSON[historySyncResult](t, envelope.Data)
	if res.PeopleProfilesUpdated != 1 || res.PeopleAvatarsSynced != 0 {
		t.Fatalf("unexpected result: %+v", res)
	}
	updated, ok := env.srv.currentIndex().Person(person.ID)
	if !ok || updated.Overview != "Local bio" || updated.BirthDate != "1999-01-02" {
		t.Fatalf("updated person = %+v", updated)
	}
}

func TestJellyfinPeopleProfileHelpersAndErrors(t *testing.T) {
	if got := personImageExt("image/jpeg; charset=utf-8", nil); got != ".jpg" {
		t.Fatalf("jpeg ext = %q", got)
	}
	if got := personImageExt("image/webp", nil); got != ".webp" {
		t.Fatalf("webp ext = %q", got)
	}
	if got := personImageExt("image/gif", nil); got != ".gif" {
		t.Fatalf("gif ext = %q", got)
	}
	if got := personImageExt("application/octet-stream", []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}); got != ".png" {
		t.Fatalf("detected png ext = %q", got)
	}
	if got := personImageExt("text/plain", []byte("hello")); got != "" {
		t.Fatalf("unsupported ext = %q", got)
	}
	if got := normalizeJellyfinBirthDate("1999"); got != "1999" {
		t.Fatalf("short birth date = %q", got)
	}
	if got := historyRootRelativeKey("/", "/media"); got != "" {
		t.Fatalf("root path key = %q", got)
	}
	if got := historyRootRelativeKey("/other/a.mp4", "/media/japan"); got != "" {
		t.Fatalf("mismatched root key = %q", got)
	}
	if got := historyRemoteRootRelativeKeys("/"); len(got) != 0 {
		t.Fatalf("root remote keys = %v", got)
	}
	if got := historyRemoteRootRelativeKeys("single.mp4"); len(got) != 0 {
		t.Fatalf("single remote keys = %v", got)
	}

	// writePersonAvatarAtomic fails when target directory is a regular file.
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := writePersonAvatarAtomic(blocker, "p1", ".png", []byte("img")); err == nil {
		t.Fatal("expected error writing avatar into file path")
	}

	var mode atomic.Int32
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load() {
		case 0:
			fmt.Fprint(w, `{"Items":[{"Id":"p1"}],"TotalRecordCount":0}`)
		case 1:
			w.Header().Set("Content-Type", "image/png")
			w.WriteHeader(http.StatusOK)
		case 2:
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("not-an-image"))
		}
	}))
	defer source.Close()
	client, err := newHistorySource(source.URL, "secret")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.allPeople(context.Background()); err == nil || !strings.Contains(err.Error(), "无效") {
		t.Fatalf("invalid allPeople err = %v", err)
	}
	mode.Store(1)
	if _, _, err := client.personPrimaryImage(context.Background(), "p1"); err == nil {
		t.Fatal("expected error for empty image body")
	}
	mode.Store(2)
	if _, _, err := client.personPrimaryImage(context.Background(), "p1"); err == nil {
		t.Fatal("expected error for unsupported image type")
	}

	// people_profiles sync returns 502 when Jellyfin /Persons fails.
	env := newTestEnv(t)
	env.scan(t)
	mode.Store(0)
	body := fmt.Sprintf(`{"url":%q,"api_key":"secret","fields":["people_profiles"]}`, source.URL)
	resp, _ := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/jellyfin/history-sync", "admin-token", body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("expected 502 on invalid /Persons, got %d", resp.StatusCode)
	}
}
