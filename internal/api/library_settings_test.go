package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLibrarySettings(t *testing.T) {
	env := newTestEnv(t)
	path := env.server.URL + "/api/v1/library-settings"
	firstRoot := filepath.Join(t.TempDir(), "first")
	secondRoot := filepath.Join(t.TempDir(), "second")
	newLibrary, err := json.Marshal(map[string]any{
		"name": "日本", "enabled": true, "roots": []string{firstRoot, secondRoot},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		method, suffix, token, body string
		code                        int
	}{
		{http.MethodGet, "", "", "", CodeUnauthorized},
		{http.MethodGet, "", "read-token", "", CodeForbidden},
		{http.MethodGet, "?api_key=admin-token", "", "", CodeUnauthorized},
		{http.MethodPut, "/japan", "read-token", string(newLibrary), CodeForbidden},
		{http.MethodPut, "/bad.id", "admin-token", string(newLibrary), CodeInvalidParam},
		{http.MethodPut, "/japan", "admin-token", `null`, CodeInvalidBody},
		{http.MethodPut, "/japan", "admin-token", `{} {}`, CodeInvalidBody},
		{http.MethodPut, "/japan", "admin-token", `{"unknown":1}`, CodeInvalidBody},
		{http.MethodPut, "/japan", "admin-token", `{"name":"` + strings.Repeat("x", 1<<20) + `"}`, CodeBodyTooLarge},
		{http.MethodPut, "/japan", "admin-token", `{"name":"日本","roots":[]}`, CodeInvalidParam},
		{http.MethodPut, "/japan", "admin-token", `{"name":"日本","roots":["smb://nas/media"]}`, CodeInvalidParam},
		{http.MethodPut, "/japan", "admin-token", `{"name":" ","roots":["/media"]}`, CodeInvalidParam},
	} {
		_, body := doRequest(t, check.method, path+check.suffix, check.token, check.body)
		if body.Code != check.code {
			t.Errorf("%s %s = %d, want %d", check.method, check.suffix, body.Code, check.code)
		}
	}

	env.srv.tasks.mu.Lock()
	env.srv.tasks.running[""] = "test"
	env.srv.tasks.mu.Unlock()
	_, body := doRequest(t, http.MethodPut, path+"/japan", "admin-token", string(newLibrary))
	if body.Code != CodeConflict {
		t.Fatalf("write during scan = %d", body.Code)
	}
	env.srv.tasks.mu.Lock()
	delete(env.srv.tasks.running, "")
	env.srv.tasks.mu.Unlock()

	_, body = doRequest(t, http.MethodPut, path+"/japan", "admin-token", string(newLibrary))
	if body.Code != CodeOK {
		t.Fatalf("create = %d: %s", body.Code, body.Data)
	}
	if libs := env.srv.scanLibraries("japan"); len(libs) != 1 || len(libs[0].Roots) != 2 || libs[0].Roots[1] != secondRoot {
		t.Fatalf("scan roots = %+v", libs)
	}
	_, body = doRequest(t, http.MethodPut, path+"/another", "admin-token", string(newLibrary))
	if body.Code != CodeInvalidParam {
		t.Fatalf("duplicate root = %d", body.Code)
	}
	if _, ok := env.srv.libraryByID("another"); ok {
		t.Fatal("invalid library was applied")
	}

	_, body = doRequest(t, http.MethodGet, path, "admin-token", "")
	var data struct {
		Libraries []struct {
			ID      string
			Name    string
			Enabled bool
			Roots   []string
		}
	}
	if err := json.Unmarshal(body.Data, &data); err != nil || len(data.Libraries) != len(env.srv.cfg.Libraries)+1 {
		t.Fatalf("list = %s, %v", body.Data, err)
	}
	added := data.Libraries[len(data.Libraries)-1]
	if added.ID != "japan" || added.Name != "日本" || !added.Enabled || len(added.Roots) != 2 {
		t.Fatalf("added = %+v", added)
	}
	disabled, err := json.Marshal(map[string]any{"name": "日本新片", "enabled": false, "roots": []string{secondRoot}})
	if err != nil {
		t.Fatal(err)
	}
	_, body = doRequest(t, http.MethodPut, path+"/japan", "admin-token", string(disabled))
	if body.Code != CodeOK || len(env.srv.scanLibraries("japan")) != 0 {
		t.Fatalf("disable = %d", body.Code)
	}
	reopened := New(env.srv.cfg, env.store, env.srv.log)
	t.Cleanup(reopened.Close)
	library, ok := reopened.libraryByID("japan")
	if !ok || library.IsEnabled() || library.Name != "日本新片" || len(library.Roots) != 1 || library.Roots[0] != secondRoot {
		t.Fatalf("reopened library = %+v", library)
	}
}

func TestLibrarySettingsUnreadableFile(t *testing.T) {
	env := newTestEnv(t)
	if err := os.WriteFile(filepath.Join(env.srv.cfg.DataDir, "libraries.json"), []byte(`{`), 0600); err != nil {
		t.Fatal(err)
	}
	reopened := New(env.srv.cfg, env.store, env.srv.log)
	t.Cleanup(reopened.Close)
	server := httptest.NewServer(reopened.Handler())
	t.Cleanup(server.Close)
	path := server.URL + "/api/v1/library-settings"
	_, body := doRequest(t, http.MethodGet, path, "admin-token", "")
	if body.Code != CodeInternal || len(reopened.currentLibraries()) != len(env.srv.cfg.Libraries) {
		t.Fatalf("failed load = %d", body.Code)
	}
	_, body = doRequest(t, http.MethodPut, path+"/test", "admin-token", `{"name":"Test","roots":["/unused"]}`)
	if body.Code != CodeInternal {
		t.Fatalf("write after failed load = %d", body.Code)
	}
	if _, code := reopened.StartScan(""); code != CodeConflict {
		t.Fatalf("scan after failed load = %d", code)
	}
	raw, err := os.ReadFile(filepath.Join(env.srv.cfg.DataDir, "libraries.json"))
	if err != nil || string(raw) != "{" {
		t.Fatalf("original failed data = %q, %v", raw, err)
	}
}

func TestLibrarySettingsSaveFailureLeavesRuntimeUnchanged(t *testing.T) {
	env := newTestEnv(t)
	if err := os.Mkdir(filepath.Join(env.srv.cfg.DataDir, librarySettingsFilename), 0700); err != nil {
		t.Fatal(err)
	}
	_, body := doRequest(t, http.MethodPut, env.server.URL+"/api/v1/library-settings/test", "admin-token",
		`{"name":"Test","roots":["/unused"]}`)
	if body.Code != CodeInternal {
		t.Fatalf("failed save = %d", body.Code)
	}
	if _, ok := env.srv.libraryByID("test"); ok {
		t.Fatal("failed save was applied")
	}
	files, err := filepath.Glob(filepath.Join(env.srv.cfg.DataDir, ".libraries-*.tmp"))
	if err != nil || len(files) != 0 {
		t.Fatalf("leftover temp files = %v, %v", files, err)
	}
}
