package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vfast/internal/model"
	"vfast/internal/userstore"
)

func TestJellyfinHelpers(t *testing.T) {
	env := newTestEnv(t)
	now := time.Now().Unix()
	item := model.Item{
		ID: "item", Name: "Name", Type: model.TypeMovie, Path: "/media/item.mkv",
		Folder: "/media", Container: "mkv", ProviderIDs: map[string]string{"AVScrape": "X-1"},
		Tags: []string{"tag"}, Genres: []string{"Drama"},
		Studios: []string{"Studio"}, People: []model.ItemPerson{{PersonID: "person", Name: "Actor", Type: model.RoleActor}},
		Images: []model.Image{
			{Type: model.ImagePrimary, ETag: "primary", Index: 0},
			{Type: model.ImageBackdrop, ETag: "backdrop0", Index: 0},
			{Type: model.ImageBackdrop, ETag: "backdrop1", Index: 1},
		},
	}
	dto := env.srv.jellyfinItem(item, "", nil)
	if dto.ImageTags["Primary"] != "primary" || len(dto.BackdropImageTags) != 2 || dto.UserData != nil {
		t.Fatalf("item dto = %+v", dto)
	}
	if sources := env.srv.jellyfinSources(item); len(sources) != 1 || sources[0].ID != item.ID {
		t.Fatalf("sources = %+v", sources)
	}
	if noPath := env.srv.jellyfinSources(model.Item{ID: "empty"}); len(noPath) != 0 {
		t.Fatalf("empty sources = %+v", noPath)
	}
	person := env.srv.jellyfinPersonItem(model.Person{ID: "p", Name: "Person", UpdatedAt: now}, "", nil)
	if person.Type != "Person" || person.UserData != nil {
		t.Fatalf("person dto = %+v", person)
	}
	if dateString(0) != "" || dateString(now) == "" {
		t.Fatal("dateString")
	}
	if !containsAny([]string{"a"}, nil) || !containsAny([]string{"a", "b"}, []string{"B"}) ||
		containsAny([]string{"a"}, []string{"c"}) || !containsInt([]int{1, 2}, 2) ||
		containsInt([]int{1}, 3) {
		t.Fatal("contains helpers")
	}
	r := httptest.NewRequest(http.MethodGet, "/x?b=true&i=bad&f=bad&i=7&f=1.5", nil)
	if !queryBool(r, "b", false) || queryBool(r, "missing", true) != true ||
		queryInt(r, "i", 3) != 3 || queryFloat(r, "f", 1) != 1 {
		t.Fatal("query helpers")
	}
	if page, total := paginate([]int{1, 2, 3}, -1, 2); total != 3 || len(page) != 2 {
		t.Fatalf("paginate negative = %+v %d", page, total)
	}
	if page, total := paginate([]int{1, 2}, 5, 0); total != 2 || len(page) != 0 {
		t.Fatalf("paginate past end = %+v %d", page, total)
	}

	items := []jellyfinItem{
		{ID: "b", Name: "B", SortName: "B", DateCreated: "2024", PremiereDate: "2023", ProductionYear: 2020, RunTimeTicks: 20},
		{ID: "a", Name: "A", SortName: "A", DateCreated: "2025", PremiereDate: "2024", ProductionYear: 2021, RunTimeTicks: 10},
	}
	for _, sortBy := range []string{"Random", "DateCreated", "DatePlayed", "PremiereDate", "ProductionYear", "Runtime", "SortName"} {
		copyItems := append([]jellyfinItem(nil), items...)
		sortJellyfinItems(copyItems, sortBy, "Descending", nil)
		if len(copyItems) != 2 {
			t.Fatalf("sort %s = %+v", sortBy, copyItems)
		}
	}
	if got := imageFilename(model.ImageBackdrop, 0); got != "fanart.jpg" {
		t.Fatalf("backdrop name = %s", got)
	}
	if got := imageFilename(model.ImageBackdrop, 1); got != "fanart2.jpg" {
		t.Fatalf("backdrop index name = %s", got)
	}
	if got := imageFilename(model.ImageLogo, 2); got != "logo2.jpg" {
		t.Fatalf("logo name = %s", got)
	}
	for _, kind := range []string{model.ImagePrimary, model.ImageBackdrop, model.ImageThumb, model.ImageBanner,
		model.ImageLandscape, model.ImageLogo, model.ImageClearArt, model.ImageDiscArt} {
		if canonicalImageType(strings.ToLower(kind)) != kind {
			t.Fatalf("canonical type %s", kind)
		}
	}
	if canonicalImageType("bogus") != "" {
		t.Fatal("bogus image type accepted")
	}
	if client, device := parseMediaBrowserAuthorization(`Client="C", DeviceId="D"`); client != "C" || device != "D" {
		t.Fatalf("authorization = %s/%s", client, device)
	}
	if client, device := parseMediaBrowserAuthorization("garbage"); client != "" || device != "" {
		t.Fatal("garbage authorization")
	}
	if jellyfinPersonID(" Actor ") != jellyfinPersonID("actor") {
		t.Fatal("person id is not normalized")
	}
	if _, err := mergeJellyfinItem(item, map[string]json.RawMessage{"Name": json.RawMessage(`1`)}); err == nil {
		t.Fatal("invalid Name accepted")
	}
	if merged, err := mergeJellyfinItem(item, map[string]json.RawMessage{
		"People": json.RawMessage(`[{"Name":"NoId","Type":"Director"}]`),
	}); err != nil || merged.People[0].PersonID == "" {
		t.Fatalf("merged people = %+v err=%v", merged.People, err)
	}
	meta := sidecarMetadata(model.Item{Name: "M", People: []model.ItemPerson{
		{Name: "Director", Type: model.RoleDirector}, {Name: "Writer", Type: model.RoleWriter},
		{Name: "Actor", Type: model.RoleActor},
	}})
	if len(meta.Director) != 1 || len(meta.Writer) != 1 || len(meta.Actor) != 1 {
		t.Fatalf("sidecar people = %+v", meta)
	}
}

func TestJellyfinFilterAndWriteValidationBranches(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	_, raw := jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/Items?Limit=1&IncludeItemTypes=Movie", "admin-token", "")
	item := decodeJSON[jellyfinItemPage](t, raw).Items[0]
	personID := item.People[0].ID
	for _, query := range []string{
		"/Items?HasSubtitles=false&IncludeItemTypes=Movie",
		"/Items?HasSubtitles=true&IncludeItemTypes=Movie",
		"/Items?HasOverview=false&IncludeItemTypes=Movie",
		"/Items?PersonIds=" + personID + "&PersonTypes=Actor",
		"/Items?Person=API%20Actor",
		"/Items?Person=Other",
		"/Items?ParentId=missing",
		"/Items?StudioIds=missing",
		"/Persons?SearchTerm=API&IsFavorite=false",
	} {
		resp, body := jellyfinRequest(t, http.MethodGet, env.server.URL+query, "admin-token", "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s = %d %s", query, resp.StatusCode, body)
		}
	}
	for _, payload := range []string{
		`{"Name":1}`,
		`{"OriginalTitle":1}`,
		`{"SortName":1}`,
		`{"Overview":1}`,
		`{"OfficialRating":1}`,
		`{"PremiereDate":1}`,
		`{"ProductionYear":"x"}`,
		`{"RunTimeTicks":"x"}`,
		`{"CommunityRating":"x"}`,
		`{"ProviderIds":[]}`,
		`{"Tags":{}}`,
		`{"Genres":{}}`,
		`{"Studios":{}}`,
		`{"People":{}}`,
	} {
		resp, _ := jellyfinRequest(t, http.MethodPost, env.server.URL+"/Items/"+item.ID+"?api_key=admin-token", "", payload)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("payload %s = %d", payload, resp.StatusCode)
		}
	}
	resp, _ := jellyfinRequest(t, http.MethodPost, env.server.URL+"/Items/missing?api_key=admin-token", "", `{}`)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing metadata item = %d", resp.StatusCode)
	}
	resp, _ = jellyfinRequest(t, http.MethodPost, env.server.URL+"/Items/"+personID+"?api_key=admin-token", "",
		`{"Name":"API Actor Updated","Overview":"Person overview"}`)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("person metadata = %d", resp.StatusCode)
	}
	resp, raw = jellyfinRequest(t, http.MethodGet, env.server.URL+"/Persons/API%20Actor%20Updated", "admin-token", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("updated person = %d %s", resp.StatusCode, raw)
	}
}

func TestJellyfinPlaybackAndStorageErrorBranches(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	_, raw := jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/Items?Limit=1&IncludeItemTypes=Movie", "admin-token", "")
	item := decodeJSON[jellyfinItemPage](t, raw).Items[0]

	resp, _ := jellyfinRequest(t, http.MethodPost, env.server.URL+"/Items/missing/PlaybackInfo", "admin-token", `{}`)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing playback item = %d", resp.StatusCode)
	}
	resp, _ = jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/Videos/"+item.ID+"/stream?MediaSourceId=missing&api_key=admin-token", "", "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing stream source = %d", resp.StatusCode)
	}
	resp, _ = jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/Videos/missing/stream?api_key=admin-token", "", "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing stream item = %d", resp.StatusCode)
	}
	resp, _ = jellyfinRequest(t, http.MethodPost, env.server.URL+"/Sessions/Playing/Progress?api_key=admin-token",
		"", `{"PlaySessionId":"missing"}`)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing progress session = %d", resp.StatusCode)
	}
	resp, _ = jellyfinRequest(t, http.MethodPost, env.server.URL+"/Sessions/Playing/Stopped?api_key=admin-token",
		"", `{}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing stopped id = %d", resp.StatusCode)
	}
	resp, _ = jellyfinRequest(t, http.MethodPost, env.server.URL+"/Sessions/Playing/Ping?api_key=admin-token", "", "")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("missing ping id = %d", resp.StatusCode)
	}
	resp, _ = jellyfinRequest(t, http.MethodPost,
		env.server.URL+"/Sessions/Playing/Ping?PlaySessionId=missing&api_key=admin-token", "", "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("unknown ping id = %d", resp.StatusCode)
	}
	resp, _ = jellyfinRequest(t, http.MethodPost, env.server.URL+"/Sessions/Playing?api_key=admin-token",
		"", `{}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("empty session start = %d", resp.StatusCode)
	}
	resp, _ = jellyfinRequest(t, http.MethodPost, env.server.URL+"/Sessions/Playing?api_key=admin-token",
		"", `{"ItemId":"missing","PlaySessionId":"s"}`)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing session item = %d", resp.StatusCode)
	}

	originalUsers := env.srv.users
	env.srv.users = nil
	for _, path := range []string{
		"/Users", "/UserItems/" + item.ID + "/UserData", "/Sessions",
	} {
		resp, body := jellyfinRequest(t, http.MethodGet, env.server.URL+path+"?api_key=admin-token", "", "")
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("%s with no user store = %d %s", path, resp.StatusCode, body)
		}
	}
	env.srv.users = originalUsers
}

func TestJellyfinCredentialAndPersonImageBranches(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	_, raw := jellyfinRequest(t, http.MethodGet, env.server.URL+"/Items?Limit=1&IncludeItemTypes=Movie", "admin-token", "")
	item := decodeJSON[jellyfinItemPage](t, raw).Items[0]
	personID := item.People[0].ID
	person, _ := env.srv.currentIndex().Person(personID)
	person.ImagePath = filepath.Join(env.root, "API-001", "poster.png")
	if err := env.store.UpsertPerson(context.Background(), person); err != nil {
		t.Fatal(err)
	}
	if err := env.srv.ReloadIndex(context.Background()); err != nil {
		t.Fatal(err)
	}
	resp, raw := jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/Persons/"+url.PathEscape(person.Name)+"/Images/Primary?api_key=read-token", "", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("person image = %d %s", resp.StatusCode, raw)
	}
	resp, _ = jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/Items/"+personID+"/Images/Primary?api_key=read-token", "", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("person item image = %d", resp.StatusCode)
	}
	resp, _ = jellyfinRequest(t, http.MethodGet, env.server.URL+"/Persons/missing", "admin-token", "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing person = %d", resp.StatusCode)
	}
	resp, _ = jellyfinRequest(t, http.MethodGet, env.server.URL+"/Items/missing/Ancestors", "admin-token", "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing ancestors = %d", resp.StatusCode)
	}
	resp, _ = jellyfinRequest(t, http.MethodGet, env.server.URL+"/Items/missing/Images/Primary", "admin-token", "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing image item = %d", resp.StatusCode)
	}
	resp, _ = jellyfinRequest(t, http.MethodGet, env.server.URL+"/Items/"+item.ID+"/Images/Primary/missing?api_key=read-token", "", "")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad image index = %d", resp.StatusCode)
	}

	result := jellyfinResultFromScan(&ScanTask{ID: "failed", Status: "failed", StartedAt: 1, FinishedAt: 2, Error: "boom"})
	if result == nil || result.Status != "Failed" || result.ErrorMessage != "boom" {
		t.Fatalf("failed task = %+v", result)
	}

	credential, outcome := env.srv.jellyfinCredential(httptest.NewRequest(http.MethodGet, "/", nil))
	if outcome != authMissing || credential.level != accessNone {
		t.Fatalf("missing credential = %+v %d", credential, outcome)
	}
	request := httptest.NewRequest(http.MethodGet, "/?api_key=wrong", nil)
	if _, outcome := env.srv.jellyfinCredential(request); outcome != authInvalid {
		t.Fatalf("invalid credential = %d", outcome)
	}
	rec := httptest.NewRecorder()
	env.srv.requireJellyfin(accessAdmin, func(http.ResponseWriter, *http.Request) {})(
		rec, httptest.NewRequest(http.MethodGet, "/?api_key=read-token", nil))
	if rec.Code != http.StatusForbidden {
		t.Fatalf("forbidden compatibility = %d", rec.Code)
	}
}

func TestJellyfinTokenAndSessionErrors(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	env.srv.users = nil
	for _, call := range []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodPost, "/Users/AuthenticateByName", `{"Username":"vfast","Pw":""}`},
		{http.MethodPost, "/Sessions/Playing", `{"ItemId":"x","PlaySessionId":"s"}`},
	} {
		resp, _ := jellyfinRequest(t, call.method, env.server.URL+call.path+"?api_key=admin-token", "", call.body)
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("%s without users = %d", call.path, resp.StatusCode)
		}
	}
}

func TestJellyfinUserDataMutationBranches(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	_, raw := jellyfinRequest(t, http.MethodPost, env.server.URL+"/Users/AuthenticateByName", "admin-token",
		`{"Username":"vfast","Pw":""}`)
	token := decodeJSON[jellyfinAuthResult](t, raw).AccessToken
	_, raw = jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/Items?Limit=1&IncludeItemTypes=Movie", "admin-token", "")
	item := decodeJSON[jellyfinItemPage](t, raw).Items[0]

	resp, raw := jellyfinRequest(t, http.MethodPost,
		env.server.URL+"/UserItems/"+item.ID+"/UserData?UserId=7f1b6d8d8b8f4a49a6f7666508f0ad14&api_key="+token,
		"", `{"PlaybackPositionTicks":77,"Played":false,"IsFavorite":true,"PlayCount":2,"LastPlayedDate":"2026-01-01T00:00:00Z"}`)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), `"PlaybackPositionTicks":77`) {
		t.Fatalf("user data post = %d %s", resp.StatusCode, raw)
	}
	resp, _ = jellyfinRequest(t, http.MethodPost,
		env.server.URL+"/UserItems/"+item.ID+"/UserData?UserId=7f1b6d8d8b8f4a49a6f7666508f0ad14&api_key="+token,
		"", `{`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad user data body = %d", resp.StatusCode)
	}
	resp, _ = jellyfinRequest(t, http.MethodPost,
		env.server.URL+"/UserItems/"+item.ID+"/UserData?UserId=7f1b6d8d8b8f4a49a6f7666508f0ad14&api_key="+token,
		"", `{"PlayCount":-1}`)
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("negative play count = %d", resp.StatusCode)
	}
	resp, _ = jellyfinRequest(t, http.MethodPost,
		env.server.URL+"/UserItems/missing/UserData?UserId=7f1b6d8d8b8f4a49a6f7666508f0ad14&api_key="+token,
		"", `{}`)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing user data item = %d", resp.StatusCode)
	}
	for _, path := range []string{
		"/UserFavoriteItems/missing", "/UserPlayedItems/missing",
	} {
		resp, _ := jellyfinRequest(t, http.MethodPost,
			env.server.URL+path+"?UserId=7f1b6d8d8b8f4a49a6f7666508f0ad14&api_key="+token, "", "")
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s missing = %d", path, resp.StatusCode)
		}
	}
	env.srv.users = nil
	for _, path := range []string{
		"/Users/Me", "/Users/Me",
	} {
		resp, _ = jellyfinRequest(t, http.MethodGet, env.server.URL+path+"?api_key=admin-token", "", "")
		if resp.StatusCode != http.StatusServiceUnavailable && resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("%s no store = %d", path, resp.StatusCode)
		}
	}
}

func TestJellyfinPlaybackNoSourceAndFilesystemErrors(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	_, raw := jellyfinRequest(t, http.MethodPost, env.server.URL+"/Users/AuthenticateByName", "admin-token",
		`{"Username":"vfast","Pw":""}`)
	token := decodeJSON[jellyfinAuthResult](t, raw).AccessToken
	_, raw = jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/Items?Limit=1&IncludeItemTypes=Movie", "admin-token", "")
	item := decodeJSON[jellyfinItemPage](t, raw).Items[0]
	empty := model.Item{ID: "empty-item", LibraryID: "lib", Type: model.TypeMovie, Name: "Empty",
		Folder: filepath.Join(env.root, "empty"), Path: "", UpdatedAt: 1}
	outside := model.Item{ID: "outside-item", LibraryID: "lib", Type: model.TypeMovie, Name: "Outside",
		Folder: t.TempDir(), Path: filepath.Join(t.TempDir(), "outside.mkv"), UpdatedAt: 1,
		Sources: []model.MediaSource{{ID: "outside-source", ItemID: "outside-item", Path: filepath.Join(t.TempDir(), "outside.mkv")}}}
	if err := env.store.UpsertItems(context.Background(), []model.Item{empty, outside}); err != nil {
		t.Fatal(err)
	}
	if err := env.srv.ReloadIndex(context.Background()); err != nil {
		t.Fatal(err)
	}
	resp, raw := jellyfinRequest(t, http.MethodPost,
		env.server.URL+"/Items/empty-item/PlaybackInfo?api_key="+token, "", `{}`)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "NoCompatibleStream") {
		t.Fatalf("empty playback info = %d %s", resp.StatusCode, raw)
	}
	resp, _ = jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/Videos/empty-item/stream?api_key=admin-token", "", "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("empty stream = %d", resp.StatusCode)
	}
	resp, _ = jellyfinRequest(t, http.MethodPost,
		env.server.URL+"/Items/outside-item/Images/Primary/0?api_key=admin-token", "", "not-base64")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad upload data = %d", resp.StatusCode)
	}
	resp, _ = jellyfinRequest(t, http.MethodPost,
		env.server.URL+"/Items/"+item.ID+"/Images/Bogus/0?api_key=admin-token", "", "x")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad upload type = %d", resp.StatusCode)
	}
	resp, _ = jellyfinRequest(t, http.MethodPost,
		env.server.URL+"/Items/"+item.ID+"/Images/Primary/x?api_key=admin-token", "", "x")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad upload index = %d", resp.StatusCode)
	}
	resp, _ = jellyfinRequest(t, http.MethodDelete,
		env.server.URL+"/Items/outside-item?api_key=admin-token", "", "")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("outside delete = %d", resp.StatusCode)
	}
	resp, _ = jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/Items?IncludeItemTypes=Person&ParentId="+userstore.PublicLibraryID("lib")+"&api_key=admin-token", "", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("person parent filter = %d", resp.StatusCode)
	}
	original, ok := env.srv.currentIndex().Item(item.ID)
	if !ok {
		t.Fatal("scanned item missing from index")
	}
	unscannedSubtitle := filepath.Join(original.Folder, "unscanned-stray.srt")
	if err := os.WriteFile(unscannedSubtitle, []byte("1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if hasLocalSubtitle(original) {
		t.Fatal("unscanned disk subtitle should not trigger per-item disk I/O")
	}
	original.Sources = append(original.Sources, model.MediaSource{
		Streams: []model.MediaStream{{Type: "Subtitle", IsExternal: true}},
	})
	if !hasLocalSubtitle(original) {
		t.Fatal("scanned subtitle stream not detected")
	}
	original.Sources = nil
	if hasLocalSubtitle(original) {
		t.Fatal("empty sources should not report subtitle")
	}
}
