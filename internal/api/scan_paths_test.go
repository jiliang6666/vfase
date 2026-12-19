package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHandleScanPathsSuccessAndErrors(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)

	root := env.root
	outsideDir := filepath.Dir(root)
	movieDir := filepath.Join(root, "PATH-001")
	if err := os.MkdirAll(movieDir, 0o755); err != nil {
		t.Fatal(err)
	}
	videoPath := filepath.Join(movieDir, "PATH-001.mkv")
	if err := os.WriteFile(videoPath, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	nfoPath := filepath.Join(movieDir, "PATH-001.nfo")
	if err := os.WriteFile(nfoPath, []byte("<movie><title>Path Scanned One</title><actor><name>PathActor</name><type>Actor</type></actor></movie>"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Add via omitted library (longest-root resolution) + admin token.
	reqBody, _ := json.Marshal(map[string]any{"paths": []string{movieDir}})
	status, body := doRawRequest(t, http.MethodPost, env.server.URL+"/api/v1/scan/paths",
		"admin-token", "application/json", strings.NewReader(string(reqBody)))
	if status != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("scan paths add = %d/%d", status, body.Code)
	}
	var res scanPathsResponse
	if err := json.Unmarshal(body.Data, &res); err != nil {
		t.Fatal(err)
	}
	if res.LibraryID != "lib" || res.Stats.Added != 1 || len(res.ChangedIDs) != 1 || len(res.Items) != 1 {
		t.Fatalf("unexpected scan paths response: %+v", res)
	}
	addedID := res.ChangedIDs[0]

	// 2. Newly added item AND actor must be immediately visible in memory index.
	status, itemBody := doRawRequest(t, http.MethodGet, env.server.URL+"/api/v1/items/"+addedID, "read-token", "", nil)
	if status != http.StatusOK || itemBody.Code != CodeOK {
		t.Fatalf("get added item = %d/%d", status, itemBody.Code)
	}
	status, searchBody := doRawRequest(t, http.MethodGet, env.server.URL+"/api/v1/items?q=PathActor", "read-token", "", nil)
	if status != http.StatusOK || searchBody.Code != CodeOK || !strings.Contains(string(searchBody.Data), addedID) {
		t.Fatalf("search newly added actor failed: %d/%d data=%s", status, searchBody.Code, searchBody.Data)
	}

	// 3. Delete folder on disk and sync deletion via POST /api/v1/scan/paths with explicit library_id.
	if err := os.RemoveAll(movieDir); err != nil {
		t.Fatal(err)
	}
	delReq, _ := json.Marshal(map[string]any{"library_id": "lib", "paths": []string{movieDir}})
	status, delBody := doRawRequest(t, http.MethodPost, env.server.URL+"/api/v1/scan/paths",
		"admin-token", "application/json", strings.NewReader(string(delReq)))
	if status != http.StatusOK || delBody.Code != CodeOK {
		t.Fatalf("scan paths delete = %d/%d", status, delBody.Code)
	}
	status, goneBody := doRawRequest(t, http.MethodGet, env.server.URL+"/api/v1/items/"+addedID, "read-token", "", nil)
	if status != http.StatusNotFound || goneBody.Code != CodeNotFound {
		t.Fatalf("deleted item still present: %d/%d", status, goneBody.Code)
	}

	// 4. Error branches.
	for _, tc := range []struct {
		name        string
		token       string
		contentType string
		payload     string
		wantStatus  int
		wantCode    int
	}{
		{"read_forbidden", "read-token", "application/json", `{"paths":["` + root + `"]}`, http.StatusForbidden, CodeForbidden},
		{"bad_content_type", "admin-token", "text/plain", `{}`, http.StatusUnsupportedMediaType, CodeUnsupportedMedia},
		{"invalid_json", "admin-token", "application/json", `{bad`, http.StatusBadRequest, CodeInvalidBody},
		{"empty_paths", "admin-token", "application/json", `{"paths":[]}`, http.StatusBadRequest, CodeMissingParam},
		{"relative_path", "admin-token", "application/json", `{"paths":["relative/dir"]}`, http.StatusBadRequest, CodeInvalidParam},
		{"missing_library", "admin-token", "application/json", `{"library":"missing","paths":["` + root + `"]}`, http.StatusNotFound, CodeLibraryNotFound},
		{"outside_root", "admin-token", "application/json", `{"library":"lib","paths":["` + outsideDir + `"]}`, http.StatusBadRequest, CodePathUnavailable},
		{"missing_unknown_path", "admin-token", "application/json", `{"paths":["` + filepath.Join(root, "NoSuch") + `"]}`, http.StatusBadRequest, CodePathUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, b := doRawRequest(t, http.MethodPost, env.server.URL+"/api/v1/scan/paths",
				tc.token, tc.contentType, strings.NewReader(tc.payload))
			if st != tc.wantStatus || b.Code != tc.wantCode {
				t.Fatalf("got %d/%d, want %d/%d", st, b.Code, tc.wantStatus, tc.wantCode)
			}
		})
	}

	// 5. Running scan conflict -> 1301 CodeScanRunning.
	env.srv.tasks.mu.Lock()
	env.srv.tasks.running["lib"] = "running-task"
	env.srv.tasks.mu.Unlock()
	st, conflictBody := doRawRequest(t, http.MethodPost, env.server.URL+"/api/v1/scan/paths",
		"admin-token", "application/json", strings.NewReader(`{"library":"lib","paths":["`+root+`"]}`))
	env.srv.tasks.mu.Lock()
	delete(env.srv.tasks.running, "lib")
	env.srv.tasks.mu.Unlock()
	if st != http.StatusConflict || conflictBody.Code != CodeScanRunning {
		t.Fatalf("running conflict = %d/%d", st, conflictBody.Code)
	}
}
