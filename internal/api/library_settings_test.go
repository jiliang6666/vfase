package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vfast/internal/model"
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
	if body.Code != CodeInternal || !strings.Contains(string(body.Data), "数据目录权限") {
		t.Fatalf("failed save = %d: %s", body.Code, body.Data)
	}
	if _, ok := env.srv.libraryByID("test"); ok {
		t.Fatal("failed save was applied")
	}
	files, err := filepath.Glob(filepath.Join(env.srv.cfg.DataDir, ".libraries-*.tmp"))
	if err != nil || len(files) != 0 {
		t.Fatalf("leftover temp files = %v, %v", files, err)
	}
}

func TestLibrarySettingsDelete(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	item := model.Item{
		ID: "lib-item", LibraryID: "lib", RootPath: env.root, Type: model.TypeMovie,
		Name: "Lib item", Path: filepath.Join(env.root, "lib-item.mkv"),
		Folder: env.root, Fingerprint: "fp", UpdatedAt: 1,
	}
	if err := env.store.UpsertItems(ctx, []model.Item{item}); err != nil {
		t.Fatal(err)
	}
	if err := env.srv.ReloadIndex(ctx); err != nil {
		t.Fatal(err)
	}
	thumbPath, trickplayPaths := seedItemCaches(t, env, "lib-item")
	extraRoot := filepath.Join(t.TempDir(), "extra")
	extra, err := json.Marshal(map[string]any{"name": "Extra", "roots": []string{extraRoot}})
	if err != nil {
		t.Fatal(err)
	}
	path := env.server.URL + "/api/v1/library-settings"
	_, body := doRequest(t, http.MethodPut, path+"/extra", "admin-token", string(extra))
	if body.Code != CodeOK {
		t.Fatalf("create extra library = %d: %s", body.Code, body.Data)
	}
	_, body = doRequest(t, http.MethodDelete, path+"/lib", "read-token", "")
	if body.Code != CodeForbidden {
		t.Fatalf("delete with read token = %d", body.Code)
	}
	_, body = doRequest(t, http.MethodDelete, path+"/missing", "admin-token", "")
	if body.Code != CodeLibraryNotFound {
		t.Fatalf("delete missing library = %d", body.Code)
	}
	env.srv.tasks.mu.Lock()
	env.srv.tasks.running[""] = "test"
	env.srv.tasks.mu.Unlock()
	_, body = doRequest(t, http.MethodDelete, path+"/lib", "admin-token", "")
	if body.Code != CodeConflict {
		t.Fatalf("delete during scan = %d", body.Code)
	}
	env.srv.tasks.mu.Lock()
	delete(env.srv.tasks.running, "")
	env.srv.tasks.mu.Unlock()

	_, body = doRequest(t, http.MethodDelete, path+"/lib", "admin-token", "")
	if body.Code != CodeOK || !strings.Contains(string(body.Data), `"deleted_items":1`) {
		t.Fatalf("delete library = %d: %s", body.Code, body.Data)
	}
	if _, ok := env.srv.libraryByID("lib"); ok {
		t.Fatal("deleted base library remains effective")
	}
	if _, ok := env.srv.libraryByID("extra"); !ok {
		t.Fatal("unrelated library disappeared")
	}
	for _, path := range append([]string{thumbPath}, trickplayPaths...) {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("cache remains after library delete: %s: %v", path, err)
		}
	}
	restored, err := json.Marshal(map[string]any{"name": "Restored", "roots": []string{env.root}})
	if err != nil {
		t.Fatal(err)
	}
	_, body = doRequest(t, http.MethodPut, path+"/lib", "admin-token", string(restored))
	if body.Code != CodeOK {
		t.Fatalf("restore deleted library = %d: %s", body.Code, body.Data)
	}
	if _, ok := env.srv.libraryByID("lib"); !ok {
		t.Fatal("restored library is not effective")
	}
	_, body = doRequest(t, http.MethodDelete, path+"/lib", "admin-token", "")
	if body.Code != CodeOK {
		t.Fatalf("delete restored library = %d: %s", body.Code, body.Data)
	}
	snapshot, err := env.store.LoadSnapshot(ctx)
	if err != nil || len(snapshot.Items) != 0 {
		t.Fatalf("items after library delete = %+v, %v", snapshot.Items, err)
	}
	raw, err := os.ReadFile(filepath.Join(env.srv.cfg.DataDir, librarySettingsFilename))
	if err != nil || !strings.Contains(string(raw), `"id": "lib"`) || !strings.Contains(string(raw), `"deleted": true`) {
		t.Fatalf("library tombstones = %s, %v", raw, err)
	}

	reopened := New(env.srv.cfg, env.store, env.srv.log)
	t.Cleanup(reopened.Close)
	if _, ok := reopened.libraryByID("lib"); ok {
		t.Fatal("deleted base library returned after restart")
	}
	if _, ok := reopened.libraryByID("extra"); !ok {
		t.Fatal("unrelated library missing after restart")
	}
}
