package api

import (
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"vfast/internal/settings"
	"vfast/internal/tokenstore"
)

func TestWriteTokenPermissions(t *testing.T) {
	env := newTestEnv(t)
	base := env.server.URL + "/api/v1"
	_, body := doRequest(t, http.MethodPost, base+"/tokens", "admin-token", `{"name":"媒体库编辑","role":"write"}`)
	var issued tokenstore.Issued
	if err := json.Unmarshal(body.Data, &issued); err != nil || body.Code != CodeOK ||
		issued.Token.Role != "write" || issued.Secret == "" {
		t.Fatalf("issue write token = %d, %v", body.Code, err)
	}

	for _, credential := range []struct {
		secret   string
		canAdmin bool
	}{{"admin-token", true}, {issued.Secret, false}} {
		_, body := doRequest(t, http.MethodGet, base+"/settings", credential.secret, "")
		var data struct {
			CanManageTokens *bool `json:"can_manage_tokens"`
		}
		if err := json.Unmarshal(body.Data, &data); err != nil || body.Code != CodeOK ||
			data.CanManageTokens == nil || *data.CanManageTokens != credential.canAdmin {
			t.Errorf("settings capabilities = %d, %v, %v", body.Code, data, err)
		}
	}
	value := env.srv.currentSettings()
	value.Analysis.Frames = 12
	update, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	libraryUpdate, err := json.Marshal(map[string]any{"name": "新名称", "roots": []string{env.root}, "enabled": true})
	if err != nil {
		t.Fatal(err)
	}
	tempRoot := filepath.Join(t.TempDir(), "temp")
	tempLibrary, err := json.Marshal(map[string]any{"name": "Temp", "roots": []string{tempRoot}})
	if err != nil {
		t.Fatal(err)
	}
	_, body = doRequest(t, http.MethodPut, base+"/library-settings/temp", "admin-token", string(tempLibrary))
	if body.Code != CodeOK {
		t.Fatalf("create temp library = %d", body.Code)
	}
	for _, check := range []struct {
		method, path, token, payload string
		code                         int
	}{
		{http.MethodGet, "/items", issued.Secret, "", CodeOK},
		{http.MethodPut, "/settings", issued.Secret, string(update), CodeOK},
		{http.MethodGet, "/library-settings", issued.Secret, "", CodeOK},
		{http.MethodPut, "/library-settings/lib", issued.Secret, string(libraryUpdate), CodeOK},
		{http.MethodDelete, "/library-settings/temp", issued.Secret, "", CodeOK},
		{http.MethodPost, "/analysis/backfill", issued.Secret, `{}`, CodeOK},
		{http.MethodPost, "/scan?api_key=" + issued.Secret, "", `{"library":"missing"}`, CodeUnauthorized},
		{http.MethodPost, "/scan?api_key=admin-token", "", `{"library":"missing"}`, CodeLibraryNotFound},
		{http.MethodPost, "/scan", issued.Secret, `{"library":"missing"}`, CodeLibraryNotFound},
		{http.MethodGet, "/tokens", issued.Secret, "", CodeForbidden},
		{http.MethodPost, "/tokens", issued.Secret, `{"name":"Elevated","role":"admin"}`, CodeForbidden},
		{http.MethodDelete, "/tokens/" + issued.Token.ID, issued.Secret, "", CodeForbidden},
		{http.MethodDelete, "/tokens/" + issued.Token.ID, "admin-token", "", CodeOK},
		{http.MethodGet, "/settings", issued.Secret, "", CodeInvalidToken},
	} {
		_, body := doRequest(t, check.method, base+check.path, check.token, check.payload)
		if body.Code != check.code {
			t.Errorf("%s = %d, want %d", check.method, body.Code, check.code)
		}
	}
	stored, err := settings.Load(env.srv.cfg.DataDir, env.srv.cfg.Analysis)
	if err != nil || stored.Analysis.Frames != 12 {
		t.Errorf("settings write did not persist, err = %v", err)
	}
	library, ok := env.srv.libraryByID("lib")
	if !ok || library.Name != "新名称" {
		t.Errorf("library write did not apply: %+v", library)
	}
}
