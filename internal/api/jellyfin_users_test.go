package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"vfast/internal/model"
	"vfast/internal/tokenstore"
	"vfast/internal/userstore"
)

func TestJellyfinImportedUserWriteKey(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	ctx := context.Background()
	key, err := env.srv.tokens.Create(ctx, "compat writer", tokenstore.RoleWrite)
	if err != nil {
		t.Fatal(err)
	}
	const id = "abc123abc123abc123abc123abc123ab"
	item := env.srv.currentIndex().AllItems()[0]
	_, err = env.srv.users.ImportHistory(ctx, []userstore.HistoryImport{{
		User:  userstore.HistoryUser{ID: id, Name: "Imported"},
		Items: []model.UserData{{ItemID: item.ID, IsFavorite: true}},
	}}, userstore.HistoryAll)
	if err != nil {
		t.Fatal(err)
	}
	base := env.server.URL
	keyQuery := "?api_key=" + key.Secret
	resp, raw := jellyfinRequest(t, http.MethodGet, base+"/Users"+keyQuery+"&IsDisabled=false", "", "")
	users := decodeJSON[[]jellyfinUser](t, raw)
	if resp.StatusCode != http.StatusOK || len(users) != 2 || users[1].ID != id {
		t.Fatalf("writer user list = %d %s", resp.StatusCode, raw)
	}
	dataPath := "/UserItems/" + item.ID + "/UserData"
	userQuery := keyQuery + "&UserId=" + id
	resp, raw = jellyfinRequest(t, http.MethodGet, base+dataPath+userQuery, "", "")
	if resp.StatusCode != http.StatusOK || !decodeJSON[jellyfinUserData](t, raw).IsFavorite {
		t.Fatalf("writer read = %d %s", resp.StatusCode, raw)
	}
	resp, raw = jellyfinRequest(t, http.MethodPost, base+dataPath+keyQuery, "", `{"UserId":"`+id+`","Played":true}`)
	if resp.StatusCode != http.StatusOK || !decodeJSON[jellyfinUserData](t, raw).Played {
		t.Fatalf("writer update = %d %s", resp.StatusCode, raw)
	}
	data, err := env.srv.users.UserData(ctx, id, item.ID)
	if err != nil || !data.Played {
		t.Fatalf("imported user data = %+v, %v", data, err)
	}
	resp, raw = jellyfinRequest(t, http.MethodPost, base+"/Items/"+item.ID+"/PlaybackInfo"+keyQuery, "", `{"UserId":"`+id+`"}`)
	playback := decodeJSON[struct{ UserID, PlaySessionID string }](t, raw)
	if resp.StatusCode != http.StatusOK || playback.UserID != id || playback.PlaySessionID == "" {
		t.Fatalf("writer playback = %d %s", resp.StatusCode, raw)
	}
	start := `{"UserId":"` + id + `","ItemId":"` + item.ID + `","PlaySessionId":"` + playback.PlaySessionID + `"}`
	report := `{"UserId":"` + id + `","PlaySessionId":"` + playback.PlaySessionID + `","PositionTicks":30}`
	for _, call := range []struct{ path, body string }{
		{"/Sessions/Playing" + keyQuery, start},
		{"/Sessions/Playing/Progress" + userQuery, report},
		{"/Sessions/Playing/Ping" + userQuery + "&PlaySessionId=" + playback.PlaySessionID, ""},
		{"/Sessions/Playing/Stopped" + keyQuery, report},
	} {
		resp, raw := jellyfinRequest(t, http.MethodPost, base+call.path, "", call.body)
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("writer playback report = %d %s", resp.StatusCode, raw)
		}
	}
	data, err = env.srv.users.UserData(ctx, id, item.ID)
	if err != nil || data.PlaybackPositionTicks != 30 || data.PlayCount != 1 {
		t.Fatalf("writer playback result = %+v, %v", data, err)
	}
	for _, path := range []string{dataPath, "/Items/" + item.ID + "/PlaybackInfo", "/Sessions/Playing"} {
		resp, _ = jellyfinRequest(t, http.MethodPost, base+path+"?UserId="+id, "read-token", `{}`)
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("reader POST %s = %d", path, resp.StatusCode)
		}
	}
}

func TestJellyfinCreateLocalUserHandler(t *testing.T) {
	env := newTestEnv(t)
	key, err := env.srv.tokens.Create(context.Background(), "compat writer", tokenstore.RoleWrite)
	if err != nil {
		t.Fatal(err)
	}
	var created jellyfinUser
	for _, call := range []struct {
		token, body string
		want        int
	}{
		{"", `{"Name":"Guest","Password":"example password"}`, http.StatusUnauthorized},
		{"read-token", `{"Name":"Guest","Password":"example password"}`, http.StatusForbidden},
		{key.Secret, `{"Name":"Guest","Password":"example password"}`, http.StatusForbidden},
		{"admin-token", `{"Name":"Guest"}`, http.StatusBadRequest},
		{"admin-token", `{"Name":"Guest","Password":"example password"}`, http.StatusOK},
		{"admin-token", `{"Name":"GUEST","Password":"another password"}`, http.StatusConflict},
	} {
		resp, raw := jellyfinRequest(t, http.MethodPost, env.server.URL+"/Users/New", call.token, call.body)
		if resp.StatusCode != call.want {
			t.Fatalf("create account status = %d want %d: %s", resp.StatusCode, call.want, raw)
		}
		if call.want == http.StatusOK {
			created = decodeJSON[jellyfinUser](t, raw)
			if created.Name != "Guest" || !created.HasPassword || created.ID == "" {
				t.Fatalf("create account profile = %+v", created)
			}
		}
	}
	resp, raw := jellyfinRequest(t, http.MethodPost, env.server.URL+"/Users/AuthenticateByName", key.Secret,
		`{"Username":"guest","Pw":"example password"}`)
	login := decodeJSON[jellyfinAuthResult](t, raw)
	if resp.StatusCode != http.StatusOK || login.User.ID != created.ID || login.AccessToken == "" {
		t.Fatalf("new account cannot log in: %d %s", resp.StatusCode, raw)
	}
	resp, _ = jellyfinRequest(t, http.MethodPost, env.server.URL+"/Users/New", login.AccessToken,
		`{"Name":"Another user","Password":"example password"}`)
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("user token create account = %d", resp.StatusCode)
	}
}

func TestJellyfinLocalUserSessionIsolation(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	ctx := context.Background()
	other, err := env.srv.users.CreateUser(ctx, "Other", "local password")
	if err != nil {
		t.Fatal(err)
	}
	base := env.server.URL
	login := func(body string, want int) jellyfinAuthResult {
		t.Helper()
		resp, raw := jellyfinRequest(t, http.MethodPost, base+"/Users/AuthenticateByName", "admin-token", body)
		if resp.StatusCode != want {
			t.Fatalf("login = %d %s", resp.StatusCode, raw)
		}
		return decodeJSON[jellyfinAuthResult](t, raw)
	}
	login(`{"Username":"Other","Pw":""}`, http.StatusUnauthorized)
	owner := login(`{"Username":"other","Pw":"local password"}`, http.StatusOK)
	if owner.User.ID != other.ID || !owner.User.HasPassword || owner.AccessToken == "" {
		t.Fatalf("owner login = %+v", owner.User)
	}
	defaultUser := login(`{"Username":"vfast","Pw":""}`, http.StatusOK)
	itemID := env.srv.currentIndex().AllItems()[0].ID
	dataPath := "/UserItems/" + itemID + "/UserData"
	for _, call := range []struct{ method, path, body string }{
		{http.MethodGet, "/Users/Me?UserId=" + other.ID, ""},
		{http.MethodGet, dataPath + "?UserId=" + other.ID, ""},
		{http.MethodPost, dataPath, `{"UserId":"` + other.ID + `","Played":true}`},
		{http.MethodPost, "/Users/" + other.ID + "/FavoriteItems/" + itemID, ""},
		{http.MethodPost, "/Items/" + itemID + "/PlaybackInfo", `{"UserId":"` + other.ID + `"}`},
	} {
		resp, _ := jellyfinRequest(t, call.method, base+call.path, defaultUser.AccessToken, call.body)
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("foreign user %s %s = %d", call.method, call.path, resp.StatusCode)
		}
	}
	start := `{"ItemId":"` + itemID + `","PlaySessionId":"shared","PositionTicks":10}`
	progress := `{"PlaySessionId":"shared","PositionTicks":20}`
	resp, _ := jellyfinRequest(t, http.MethodPost, base+"/Sessions/Playing", owner.AccessToken, start)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("owner start = %d", resp.StatusCode)
	}
	for _, call := range []struct{ method, path, body string }{
		{http.MethodPost, "/Sessions/Playing", start},
		{http.MethodPost, "/Sessions/Playing/Progress", progress},
		{http.MethodPost, "/Sessions/Playing/Ping?PlaySessionId=shared", ""},
		{http.MethodPost, "/Sessions/Playing/Stopped", progress},
	} {
		resp, _ := jellyfinRequest(t, call.method, base+call.path, defaultUser.AccessToken, call.body)
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("foreign session %s = %d", call.path, resp.StatusCode)
		}
	}
	session, err := env.srv.users.Session(ctx, "shared")
	if err != nil || session.UserID != other.ID || session.PositionTicks != 10 {
		t.Fatalf("owner session = %+v, %v", session, err)
	}
	resp, raw := jellyfinRequest(t, http.MethodGet, base+"/Sessions", defaultUser.AccessToken, "")
	if resp.StatusCode != http.StatusOK || len(decodeJSON[[]jellyfinSession](t, raw)) != 0 {
		t.Fatalf("foreign session list = %d %s", resp.StatusCode, raw)
	}
	resp, _ = jellyfinRequest(t, http.MethodPost, base+"/Sessions/Playing/Progress", owner.AccessToken, progress)
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("owner progress = %d", resp.StatusCode)
	}
}

func TestJellyfinLocalUserTranscodeIsolation(t *testing.T) {
	env, item, _ := prepareFakePlaybackEnv(t)
	ctx := context.Background()
	owner, err := env.srv.users.CreateUser(ctx, "Owner", "example password")
	if err != nil {
		t.Fatal(err)
	}
	ownerToken, err := env.srv.users.IssueToken(ctx, owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	otherToken, err := env.srv.users.IssueToken(ctx, userstore.DefaultUserID)
	if err != nil {
		t.Fatal(err)
	}
	const session = "shared-encoding"
	base := env.server.URL
	resp, raw := jellyfinRequest(t, http.MethodGet,
		base+"/Videos/"+item.ID+"/master.m3u8?PlaySessionId="+session, ownerToken, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("owner master playlist = %d %s", resp.StatusCode, raw)
	}
	var mainPath string
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "/Videos/") && strings.HasSuffix(line, "/main.m3u8") {
			mainPath = line
			break
		}
	}
	if mainPath == "" {
		t.Fatalf("missing main playlist: %s", raw)
	}
	resp, _ = jellyfinRequest(t, http.MethodGet, base+mainPath, otherToken, "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("foreign main playlist = %d", resp.StatusCode)
	}
	stop := base + "/Videos/ActiveEncodings?PlaySessionId=" + session
	jellyfinRequest(t, http.MethodDelete, stop, otherToken, "")
	resp, raw = jellyfinRequest(t, http.MethodGet, base+mainPath, ownerToken, "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "seg_00000.ts") {
		t.Fatalf("owner media playlist after foreign stop = %d %s", resp.StatusCode, raw)
	}
	resp, _ = jellyfinRequest(t, http.MethodDelete, stop, ownerToken, "")
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("owner stop encoding = %d", resp.StatusCode)
	}
	resp, _ = jellyfinRequest(t, http.MethodGet, base+mainPath, ownerToken, "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("owner media playlist after stop = %d", resp.StatusCode)
	}
}
