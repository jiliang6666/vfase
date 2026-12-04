package api

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vfast/internal/userstore"
)

func jellyfinRequest(t *testing.T, method, url, token, body string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("X-Emby-Token", token)
	}
	req.Header.Set("Authorization", `MediaBrowser Client="AVScrape", Device="Mac", DeviceId="device-1", Version="test"`)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, raw
}

func decodeJSON[T any](t *testing.T, raw []byte) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return value
}

func TestJellyfinCompatibilityReadSurface(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)

	resp, raw := jellyfinRequest(t, http.MethodGet, env.server.URL+"/System/Info", "", "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthorized system info = %d %s", resp.StatusCode, raw)
	}
	resp, raw = jellyfinRequest(t, http.MethodGet, env.server.URL+"/System/Info", "admin-token", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("system info = %d %s", resp.StatusCode, raw)
	}
	info := decodeJSON[map[string]any](t, raw)
	if !strings.HasPrefix(fmt.Sprint(info["Version"]), "10.11") {
		t.Fatalf("version = %v", info["Version"])
	}
	resp, raw = jellyfinRequest(t, http.MethodGet, env.server.URL+"/System/Configuration", "admin-token", "")
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte("MinResumePct")) {
		t.Fatalf("configuration = %d %s", resp.StatusCode, raw)
	}

	resp, raw = jellyfinRequest(t, http.MethodGet, env.server.URL+"/Users?IsDisabled=false", "admin-token", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("users = %d %s", resp.StatusCode, raw)
	}
	users := decodeJSON[[]jellyfinUser](t, raw)
	if len(users) != 1 || users[0].ID != userstore.DefaultUserID {
		t.Fatalf("users = %+v", users)
	}
	resp, raw = jellyfinRequest(t, http.MethodPost, env.server.URL+"/Users/AuthenticateByName", "admin-token",
		`{"Username":"vfast","Pw":""}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("authenticate = %d %s", resp.StatusCode, raw)
	}
	auth := decodeJSON[jellyfinAuthResult](t, raw)
	if auth.AccessToken == "" || auth.User.ID != userstore.DefaultUserID {
		t.Fatalf("auth = %+v", auth)
	}
	resp, raw = jellyfinRequest(t, http.MethodGet, env.server.URL+"/Users/Me", auth.AccessToken, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("me = %d %s", resp.StatusCode, raw)
	}

	resp, raw = jellyfinRequest(t, http.MethodGet, env.server.URL+"/UserViews", auth.AccessToken, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("views = %d %s", resp.StatusCode, raw)
	}
	views := decodeJSON[jellyfinItemPage](t, raw)
	if len(views.Items) != 1 || views.Items[0].CollectionType != "movies" {
		t.Fatalf("views = %+v", views)
	}
	libraryID := views.Items[0].ID

	resp, raw = jellyfinRequest(t, http.MethodGet, env.server.URL+"/Studios?ParentId="+libraryID, auth.AccessToken, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("studios = %d %s", resp.StatusCode, raw)
	}
	studios := decodeJSON[jellyfinItemPageStudio](t, raw)
	if len(studios.Items) != 1 || studios.Items[0].Name != "Studio A" {
		t.Fatalf("studios = %+v", studios)
	}

	query := "/Items?Recursive=true&IncludeItemTypes=Movie&CollapseBoxSetItems=false" +
		"&StartIndex=0&Limit=10&SortBy=DateCreated,SortName&SortOrder=Descending,Ascending" +
		"&EnableTotalRecordCount=true&EnableUserData=true&EnableImages=true" +
		"&Fields=Overview,Genres,People,Studios,DateCreated,ProviderIds,Tags,CanDelete" +
		"&SearchTerm=API&ParentId=" + libraryID + "&Genres=Drama&Years=2023&MinCommunityRating=0" +
		"&IsFavorite=false&HasOverview=true&StudioIds=" + studios.Items[0].ID +
		"&PersonTypes=Actor&UserId=" + auth.User.ID
	resp, raw = jellyfinRequest(t, http.MethodGet, env.server.URL+query, auth.AccessToken, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("items = %d %s", resp.StatusCode, raw)
	}
	page := decodeJSON[jellyfinItemPage](t, raw)
	if len(page.Items) != 1 || page.TotalRecordCount != 1 {
		t.Fatalf("items = %+v", page)
	}
	item := page.Items[0]
	if item.ID == "" || item.UserData == nil || item.UserData.PlayCount != 0 ||
		!item.CanDelete || item.ImageTags["Primary"] == "" || len(item.People) != 1 {
		t.Fatalf("item DTO = %+v", item)
	}
	resp, raw = jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/Items?Ids="+item.ID+"&IncludeItemTypes=Movie&UserId="+auth.User.ID, auth.AccessToken, "")
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte(item.ID)) {
		t.Fatalf("items by ids = %d %s", resp.StatusCode, raw)
	}
	resp, raw = jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/Items?Ids="+item.People[0].ID+"&IncludeItemTypes=Person", auth.AccessToken, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("person items = %d %s", resp.StatusCode, raw)
	}
	personPage := decodeJSON[jellyfinItemPage](t, raw)
	if len(personPage.Items) != 1 || personPage.Items[0].Type != "Person" {
		t.Fatalf("person items = %+v", personPage)
	}

	for _, path := range []string{
		"/Items/Filters?ParentId=" + libraryID + "&IncludeItemTypes=Movie",
		"/Items/" + item.ID + "?UserId=" + auth.User.ID,
		"/Users/" + auth.User.ID + "/Items/" + item.ID,
		"/Items/" + item.ID + "/Similar?Limit=10",
		"/Items/" + item.ID + "/Ancestors",
		"/Persons?PersonTypes=Actor&EnableImages=true&EnableUserData=true",
		"/Persons/Alice",
		"/Users/" + auth.User.ID + "/Views",
		"/Library/MediaFolders",
		"/ScheduledTasks?isEnabled=true",
		"/ScheduledTasks/" + jellyfinRefreshTaskID,
	} {
		resp, raw = jellyfinRequest(t, http.MethodGet, env.server.URL+path, "admin-token", "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("%s = %d %s", path, resp.StatusCode, raw)
		}
	}
	resp, _ = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/api-docs", "read-token", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("api docs = %d", resp.StatusCode)
	}

	resp, raw = jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/Items/"+item.ID+"/Images/Backdrop/0?api_key=read-token", "", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("backdrop image = %d %s", resp.StatusCode, raw)
	}
	resp, raw = jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/Persons/Alice/Images/Primary?api_key=read-token", "", "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing person image = %d %s", resp.StatusCode, raw)
	}
	resp, raw = jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/openapi.json?api_key=read-token", "", "")
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte(`"openapi"`)) {
		t.Fatalf("openapi = %d %s", resp.StatusCode, raw)
	}
}

func TestJellyfinReadKeyCannotMintMediaWriteToken(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)

	resp, raw := jellyfinRequest(t, http.MethodPost, env.server.URL+"/Users/AuthenticateByName", "read-token",
		`{"Username":"vfast","Pw":""}`)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("read key authenticate = %d %s", resp.StatusCode, raw)
	}

	resp, raw = jellyfinRequest(t, http.MethodPost, env.server.URL+"/Users/AuthenticateByName", "admin-token",
		`{"Username":"vfast","Pw":""}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("admin authenticate = %d %s", resp.StatusCode, raw)
	}
	auth := decodeJSON[jellyfinAuthResult](t, raw)
	_, raw = jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/Items?Limit=1&IncludeItemTypes=Movie", "admin-token", "")
	item := decodeJSON[jellyfinItemPage](t, raw).Items[0]
	mediaPath := item.MediaSources[0].Path

	resp, raw = jellyfinRequest(t, http.MethodDelete,
		env.server.URL+"/Items/"+item.ID, auth.AccessToken, "")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("user token delete = %d %s", resp.StatusCode, raw)
	}
	if _, err := os.Stat(mediaPath); err != nil {
		t.Fatalf("media file changed after forbidden delete: %v", err)
	}

	resp, raw = jellyfinRequest(t, http.MethodPost,
		env.server.URL+"/Items/"+item.ID, auth.AccessToken, `{"Name":"forbidden"}`)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("user token metadata update = %d %s", resp.StatusCode, raw)
	}
	resp, raw = jellyfinRequest(t, http.MethodPost,
		env.server.URL+"/Items/"+item.ID+"/Images/Primary/0", auth.AccessToken, "not-base64")
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("user token image upload = %d %s", resp.StatusCode, raw)
	}

	resp, raw = jellyfinRequest(t, http.MethodPost,
		env.server.URL+"/UserFavoriteItems/"+item.ID+"?UserId="+auth.User.ID, auth.AccessToken, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("user token favorite = %d %s", resp.StatusCode, raw)
	}
}

func TestJellyfinUserDataPlaybackAndScheduledRefresh(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	_, raw := jellyfinRequest(t, http.MethodPost, env.server.URL+"/Users/AuthenticateByName", "admin-token",
		`{"Username":"vfast","Pw":""}`)
	auth := decodeJSON[jellyfinAuthResult](t, raw)
	_, raw = jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/Items?Limit=1&IncludeItemTypes=Movie", "admin-token", "")
	item := decodeJSON[jellyfinItemPage](t, raw).Items[0]

	resp, raw := jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/UserItems/"+item.ID+"/UserData?UserId="+auth.User.ID, auth.AccessToken, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("user data = %d %s", resp.StatusCode, raw)
	}
	resp, raw = jellyfinRequest(t, http.MethodPost,
		env.server.URL+"/UserFavoriteItems/"+item.ID+"?UserId="+auth.User.ID, auth.AccessToken, "")
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte(`"IsFavorite":true`)) {
		t.Fatalf("favorite = %d %s", resp.StatusCode, raw)
	}
	resp, raw = jellyfinRequest(t, http.MethodDelete,
		env.server.URL+"/Users/"+auth.User.ID+"/FavoriteItems/"+item.ID, auth.AccessToken, "")
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte(`"IsFavorite":false`)) {
		t.Fatalf("unfavorite = %d %s", resp.StatusCode, raw)
	}
	resp, raw = jellyfinRequest(t, http.MethodPost,
		env.server.URL+"/UserPlayedItems/"+item.ID+"?UserId="+auth.User.ID, auth.AccessToken, "")
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte(`"Played":true`)) {
		t.Fatalf("played = %d %s", resp.StatusCode, raw)
	}
	resp, raw = jellyfinRequest(t, http.MethodDelete,
		env.server.URL+"/Users/"+auth.User.ID+"/PlayedItems/"+item.ID, auth.AccessToken, "")
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte(`"Played":false`)) {
		t.Fatalf("unplayed = %d %s", resp.StatusCode, raw)
	}

	playSession := "play-" + item.ID
	resp, raw = jellyfinRequest(t, http.MethodPost,
		env.server.URL+"/Items/"+item.ID+"/PlaybackInfo?UserId="+auth.User.ID, auth.AccessToken,
		`{"UserId":"`+auth.User.ID+`","DeviceProfile":{"Name":"AVScrape"}}`)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte("MediaSources")) ||
		!bytes.Contains(raw, []byte("PlaySessionId")) {
		t.Fatalf("playback info = %d %s", resp.StatusCode, raw)
	}
	resp, raw = jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/Items?Limit=1&IncludeItemTypes=Movie", "admin-token", "")
	mediaSource := decodeJSON[jellyfinItemPage](t, raw).Items[0].MediaSources[0]
	req, _ := http.NewRequest(http.MethodGet,
		env.server.URL+"/Videos/"+item.ID+"/stream?Static=true&MediaSourceId="+mediaSource.ID+"&api_key=admin-token", nil)
	req.Header.Set("Range", "bytes=0-1")
	streamResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	streamData, _ := io.ReadAll(streamResp.Body)
	streamResp.Body.Close()
	if streamResp.StatusCode != http.StatusPartialContent || string(streamData) != "vi" {
		t.Fatalf("stream = %d %q", streamResp.StatusCode, streamData)
	}

	resp, raw = jellyfinRequest(t, http.MethodPost, env.server.URL+"/Sessions/Playing?UserId="+auth.User.ID,
		auth.AccessToken, `{"ItemId":"`+item.ID+`","PlaySessionId":"`+playSession+
			`","PlaylistItemId":"viewing-1","PositionTicks":0,"PlayMethod":"DirectPlay"}`)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("session start = %d %s", resp.StatusCode, raw)
	}
	resp, raw = jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/Sessions?deviceId=device-1&UserId="+auth.User.ID, auth.AccessToken, "")
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte("viewing-1")) {
		t.Fatalf("sessions = %d %s", resp.StatusCode, raw)
	}
	resp, raw = jellyfinRequest(t, http.MethodPost, env.server.URL+"/Sessions/Playing/Progress?UserId="+auth.User.ID,
		auth.AccessToken, `{"ItemId":"`+item.ID+`","PlaySessionId":"`+playSession+
			`","PositionTicks":120000000,"PlayMethod":"DirectPlay"}`)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("progress = %d %s", resp.StatusCode, raw)
	}
	resp, raw = jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/UserItems/"+item.ID+"/UserData?UserId="+auth.User.ID, auth.AccessToken, "")
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte(`"PlaybackPositionTicks":120000000`)) ||
		!bytes.Contains(raw, []byte(`"PlayCount":1`)) {
		t.Fatalf("progress user data = %d %s", resp.StatusCode, raw)
	}
	resp, raw = jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/UserItems/Resume?ParentId="+userstore.PublicLibraryID("lib")+"&Limit=5&UserId="+auth.User.ID,
		auth.AccessToken, "")
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte(item.ID)) {
		t.Fatalf("resume = %d %s", resp.StatusCode, raw)
	}
	resp, raw = jellyfinRequest(t, http.MethodPost,
		env.server.URL+"/Sessions/Playing/Ping?PlaySessionId="+playSession+"&UserId="+auth.User.ID,
		auth.AccessToken, "")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("ping = %d %s", resp.StatusCode, raw)
	}
	resp, raw = jellyfinRequest(t, http.MethodDelete,
		env.server.URL+"/Videos/ActiveEncodings?PlaySessionId="+playSession, auth.AccessToken, "")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("stop encoding = %d %s", resp.StatusCode, raw)
	}
	resp, raw = jellyfinRequest(t, http.MethodPost, env.server.URL+"/Sessions/Playing/Stopped?UserId="+auth.User.ID,
		auth.AccessToken, `{"ItemId":"`+item.ID+`","PlaySessionId":"`+playSession+`","PositionTicks":180000000}`)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("stopped = %d %s", resp.StatusCode, raw)
	}
	resp, raw = jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/Sessions?deviceId=device-1&UserId="+auth.User.ID, auth.AccessToken, "")
	if resp.StatusCode != http.StatusOK || bytes.Contains(raw, []byte("viewing-1")) {
		t.Fatalf("stopped session still active = %d %s", resp.StatusCode, raw)
	}

	resp, raw = jellyfinRequest(t, http.MethodPost,
		env.server.URL+"/ScheduledTasks/Running/"+jellyfinRefreshTaskID, "admin-token", "")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("scheduled refresh = %d %s", resp.StatusCode, raw)
	}
	resp, raw = jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/ScheduledTasks/"+jellyfinRefreshTaskID, "admin-token", "")
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte("RefreshLibrary")) {
		t.Fatalf("scheduled status = %d %s", resp.StatusCode, raw)
	}
}

func TestJellyfinWriteAndDeleteSurface(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	_, raw := jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/Items?Limit=1&IncludeItemTypes=Movie", "admin-token", "")
	item := decodeJSON[jellyfinItemPage](t, raw).Items[0]

	resp, raw := jellyfinRequest(t, http.MethodPost, env.server.URL+"/Items/"+item.ID, "admin-token",
		`{"Name":"更新后的影片","Overview":"新的简介","Tags":["tag-a"],"Genres":["Drama","Mystery"],`+
			`"Studios":[{"Name":"Studio B"}],"People":[{"Id":"`+item.People[0].ID+
			`","Name":"Alice","Type":"Actor","Role":"Lead"}],"ProviderIds":{"AVScrape":"API-001"}}`)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("metadata write = %d %s", resp.StatusCode, raw)
	}
	resp, raw = jellyfinRequest(t, http.MethodGet, env.server.URL+"/Items/"+item.ID, "admin-token", "")
	if resp.StatusCode != http.StatusOK || !bytes.Contains(raw, []byte("更新后的影片")) ||
		!bytes.Contains(raw, []byte("Studio B")) || !bytes.Contains(raw, []byte("tag-a")) {
		t.Fatalf("metadata read = %d %s", resp.StatusCode, raw)
	}
	nfo, err := os.ReadFile(filepath.Join(env.root, "API-001", "API-001.nfo"))
	if err != nil || !bytes.Contains(nfo, []byte("更新后的影片")) {
		t.Fatalf("nfo = %s err=%v", nfo, err)
	}

	img := image.NewRGBA(image.Rect(0, 0, 2, 3))
	img.Set(1, 1, color.RGBA{R: 255, A: 255})
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, img); err != nil {
		t.Fatal(err)
	}
	body := base64.StdEncoding.EncodeToString(encoded.Bytes())
	resp, raw = jellyfinRequest(t, http.MethodPost, env.server.URL+"/Items/"+item.ID+"/Images/Primary/0",
		"admin-token", body)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("image upload = %d %s", resp.StatusCode, raw)
	}
	resp, raw = jellyfinRequest(t, http.MethodGet,
		env.server.URL+"/Items/"+item.ID+"/Images/Primary?api_key=read-token", "", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("uploaded image = %d %s", resp.StatusCode, raw)
	}
	resp, raw = jellyfinRequest(t, http.MethodPost, env.server.URL+"/Items/"+item.ID+"/Images/Primary/0",
		"admin-token", "not-base64")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad image upload = %d %s", resp.StatusCode, raw)
	}

	resp, raw = jellyfinRequest(t, http.MethodDelete, env.server.URL+"/Items/"+item.ID, "admin-token", "")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("delete = %d %s", resp.StatusCode, raw)
	}
	resp, _ = jellyfinRequest(t, http.MethodGet, env.server.URL+"/Items/"+item.ID, "admin-token", "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("deleted item status = %d", resp.StatusCode)
	}
	if _, err := os.Stat(filepath.Join(env.root, "API-001", "API-001.mkv")); !os.IsNotExist(err) {
		t.Fatalf("media file still exists: %v", err)
	}
}

func TestJellyfinMetadataUpdatePreservesSidecarExtensions(t *testing.T) {
	env := newTestEnv(t)
	nfoPath := filepath.Join(env.root, "API-001", "API-001.nfo")
	if err := os.WriteFile(nfoPath, []byte(preservedSidecarNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	env.scan(t)
	items := env.srv.currentIndex().AllItems()
	if len(items) != 1 {
		t.Fatalf("items = %d", len(items))
	}
	resp, raw := jellyfinRequest(t, http.MethodPost,
		env.server.URL+"/Items/"+items[0].ID, "admin-token", `{"Overview":"Jellyfin overview"}`)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("jellyfin metadata update = %d %s", resp.StatusCode, raw)
	}
	data, err := os.ReadFile(nfoPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, wanted := range []string{
		"Jellyfin overview", "preserved tagline", "2024-01-02 03:04:05",
		"BluRay", "https://example.com/actor.jpg", "<customtag>keep-me</customtag>",
	} {
		if !strings.Contains(string(data), wanted) {
			t.Fatalf("jellyfin update lost %q:\n%s", wanted, data)
		}
	}
}

func TestJellyfinErrorBranches(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	cases := []struct {
		method string
		path   string
		body   string
		code   int
	}{
		{http.MethodPost, "/Users/AuthenticateByName", "{", http.StatusBadRequest},
		{http.MethodPost, "/Users/AuthenticateByName", `{"Username":"vfast","Pw":"bad"}`, http.StatusUnauthorized},
		{http.MethodGet, "/Items/missing", "", http.StatusNotFound},
		{http.MethodGet, "/Items/missing/Similar", "", http.StatusOK},
		{http.MethodGet, "/Persons/Missing", "", http.StatusNotFound},
		{http.MethodGet, "/Items?IsFavorite=true", "", http.StatusBadRequest},
		{http.MethodGet, "/ScheduledTasks/missing", "", http.StatusNotFound},
		{http.MethodPost, "/ScheduledTasks/Running/missing", "", http.StatusNotFound},
		{http.MethodGet, "/Videos/missing/stream?api_key=read-token", "", http.StatusNotFound},
		{http.MethodPost, "/UserItems/missing/UserData?UserId=" + userstore.DefaultUserID, "{}", http.StatusNotFound},
		{http.MethodPost, "/Sessions/Playing", "{}", http.StatusBadRequest},
		{http.MethodPost, "/Sessions/Playing/Ping", "", http.StatusBadRequest},
	}
	for _, tc := range cases {
		resp, raw := jellyfinRequest(t, tc.method, env.server.URL+tc.path, "admin-token", tc.body)
		if resp.StatusCode != tc.code {
			t.Errorf("%s %s = %d want %d body=%s", tc.method, tc.path, resp.StatusCode, tc.code, raw)
		}
	}
	resp, _ := jellyfinRequest(t, http.MethodGet, env.server.URL+"/System/Info", "wrong", "")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("bad token = %d", resp.StatusCode)
	}
}

func TestAPIDocumentationCoversAVScrapeJellyfinSurface(t *testing.T) {
	docs := apiDocumentation()
	seen := make(map[string]bool)
	for _, route := range docs {
		key := route.Method + " " + route.Path
		if seen[key] {
			t.Fatalf("duplicate documentation route %s", key)
		}
		seen[key] = true
		if route.Group == "" || route.Summary == "" || route.Auth == "" || route.Response == "" {
			t.Fatalf("incomplete documentation: %+v", route)
		}
		if len(route.Responses) == 0 {
			t.Fatalf("%s: missing responses", key)
		}
		success := false
		for _, response := range route.Responses {
			success = success || response.Status >= 200 && response.Status < 300
			if response.Description == "" || response.Status < 200 || response.Status >= 600 {
				t.Errorf("%s: invalid response %+v", key, response)
			}
			if response.Example != "" && strings.HasPrefix(response.ContentType, "application/json") &&
				!json.Valid([]byte(response.Example)) {
				t.Errorf("%s: invalid JSON response example for %d", key, response.Status)
			}
			if response.Status == http.StatusNoContent && (response.ContentType != "" || response.Example != "") {
				t.Errorf("%s: 204 response includes a body", key)
			}
		}
		if !success {
			t.Errorf("%s: missing a success response", key)
		}
		if route.RequestExample != "" && strings.HasPrefix(route.RequestContentType, "application/json") &&
			!json.Valid([]byte(route.RequestExample)) {
			t.Errorf("%s: invalid JSON request example", key)
		}
		headers := make(map[string]bool)
		for _, header := range route.RequestHeaders {
			headers[strings.ToLower(header.Name)] = true
			if header.Name == "" || header.Description == "" {
				t.Errorf("%s: incomplete request header %+v", key, header)
			}
		}
		if route.Auth != "无" && route.Auth != "页面内令牌" && !headers["authorization"] && !headers["x-emby-token"] {
			t.Errorf("%s: missing authentication header", key)
		}
		if route.RequestContentType != "" && !headers["content-type"] {
			t.Errorf("%s: missing Content-Type header", key)
		}
		for _, parameter := range route.Parameters {
			if parameter.Name == "" || parameter.Type == "" || parameter.Description == "" ||
				(parameter.In != "path" && parameter.In != "query" && parameter.In != "body") {
				t.Errorf("%s: incomplete parameter %+v", key, parameter)
			}
			if parameter.In == "path" && (!parameter.Required || !strings.Contains(route.Path, "{"+parameter.Name+"}")) {
				t.Errorf("%s: invalid path parameter %+v", key, parameter)
			}
		}
		for _, pathPart := range strings.Split(route.Path, "/") {
			if !strings.HasPrefix(pathPart, "{") || !strings.HasSuffix(pathPart, "}") {
				continue
			}
			pathName := strings.Trim(pathPart, "{}")
			found := false
			for _, parameter := range route.Parameters {
				found = found || parameter.In == "path" && parameter.Name == pathName
			}
			if !found {
				t.Errorf("%s: missing path parameter %s", key, pathName)
			}
		}
	}
	required := []string{
		"GET /System/Info",
		"GET /System/Configuration",
		"GET /Users",
		"GET /Users/Me",
		"POST /Users/AuthenticateByName",
		"GET /UserViews",
		"GET /Users/{userId}/Views",
		"GET /Library/MediaFolders",
		"GET /UserItems/Resume",
		"GET /Users/{userId}/Items/Resume",
		"GET /Items",
		"GET /Items/Filters",
		"GET /Items/{id}",
		"GET /Users/{userId}/Items/{id}",
		"GET /Items/{id}/Similar",
		"GET /Items/{id}/Ancestors",
		"GET /Items/{id}/Images/{type}",
		"GET /Items/{id}/Images/{type}/{index}",
		"POST /Items/{id}/Images/{type}/{index}",
		"POST /Items/{id}",
		"DELETE /Items/{id}",
		"GET /Persons",
		"GET /Persons/{name}",
		"GET /Persons/{name}/Images/{type}",
		"GET /Studios",
		"GET /UserItems/{itemId}/UserData",
		"POST /UserItems/{itemId}/UserData",
		"POST /UserFavoriteItems/{id}",
		"DELETE /UserFavoriteItems/{id}",
		"POST /Users/{userId}/FavoriteItems/{id}",
		"DELETE /Users/{userId}/FavoriteItems/{id}",
		"POST /UserPlayedItems/{id}",
		"DELETE /UserPlayedItems/{id}",
		"POST /Users/{userId}/PlayedItems/{id}",
		"DELETE /Users/{userId}/PlayedItems/{id}",
		"POST /Items/{id}/PlaybackInfo",
		"GET /Videos/{id}/stream",
		"POST /Sessions/Playing",
		"POST /Sessions/Playing/Progress",
		"POST /Sessions/Playing/Stopped",
		"POST /Sessions/Playing/Ping",
		"GET /Sessions",
		"DELETE /Videos/ActiveEncodings",
		"GET /ScheduledTasks",
		"GET /ScheduledTasks/{id}",
		"POST /ScheduledTasks/Running/{id}",
	}
	for _, route := range required {
		if !seen[route] {
			t.Errorf("missing documented AV Scrape route %s", route)
		}
	}
}
