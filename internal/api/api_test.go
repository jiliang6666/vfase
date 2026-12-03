package api

import (
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vfast/internal/catalog"
	"vfast/internal/config"
)

const testNFO = `<?xml version="1.0" encoding="utf-8" standalone="yes"?>
<movie>
  <title>API-001 影片</title>
  <plot>简介文本</plot>
  <year>2023</year>
  <runtime>90</runtime>
  <studio>Studio A</studio>
  <genre>Drama</genre>
  <actor><name>Alice</name><role>Lead</role><order>0</order></actor>
</movie>`

type testEnv struct {
	server *httptest.Server
	srv    *Server
	store  *catalog.Store
	root   string
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "media")
	folder := filepath.Join(root, "API-001")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "API-001.mkv"), []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "API-001.nfo"), []byte(testNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 4, 5))
	img.Set(0, 0, color.RGBA{G: 255, A: 255})
	file, err := os.Create(filepath.Join(folder, "poster.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(file, img); err != nil {
		t.Fatal(err)
	}
	file.Close()
	fanart, err := os.Create(filepath.Join(folder, "fanart.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(fanart, img); err != nil {
		t.Fatal(err)
	}
	fanart.Close()

	store, err := catalog.Open(filepath.Join(dir, "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}

	cfg := config.Config{
		Listen:      "127.0.0.1:0",
		DataDir:     dir,
		ScanOnStart: false,
		Tokens:      config.Tokens{Read: "read-token", Admin: "admin-token"},
		Libraries:   []config.Library{{ID: "lib", Name: "Lib", Roots: []string{root}}},
		Sidecar:     config.Sidecar{Primary: "nfo", Emit: []string{"nfo"}},
		Scan:        config.Scan{Workers: 2},
	}
	srv := New(cfg, store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := srv.ReloadIndex(context.Background()); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		ts.Close()
		srv.Close()
		store.Close()
	})
	return &testEnv{server: ts, srv: srv, store: store, root: root}
}

type envelopeBody struct {
	Code    int             `json:"code"`
	Data    json.RawMessage `json:"data"`
	Message string          `json:"message"`
}

func doRequest(t *testing.T, method, url, token string, body string) (*http.Response, envelopeBody) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var envelope envelopeBody
	if resp.Header.Get("Content-Type") == "application/json; charset=utf-8" {
		raw, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		_ = json.Unmarshal(raw, &envelope)
		resp.Body = io.NopCloser(strings.NewReader(string(raw)))
	}
	return resp, envelope
}

func (e *testEnv) scan(t *testing.T) {
	t.Helper()
	resp, env := doRequest(t, http.MethodPost, e.server.URL+"/api/v1/scan", "admin-token", "{}")
	if resp.StatusCode != http.StatusOK || env.Code != 0 {
		t.Fatalf("start scan: %d %+v", resp.StatusCode, env)
	}
	var task ScanTask
	if err := json.Unmarshal(env.Data, &task); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, env = doRequest(t, http.MethodGet, e.server.URL+"/api/v1/scan/"+task.ID, "read-token", "")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("scan status: %d %+v", resp.StatusCode, env)
		}
		if err := json.Unmarshal(env.Data, &task); err != nil {
			t.Fatal(err)
		}
		if task.Status == "succeeded" {
			return
		}
		if task.Status == "failed" {
			t.Fatalf("scan failed: %s", task.Error)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("scan timed out: %+v", task)
}

func TestAuthAndItems(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)

	resp, _ := doRequest(t, http.MethodGet, env.server.URL+"/health", "", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health = %d", resp.StatusCode)
	}

	resp, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items", "", "")
	if resp.StatusCode != http.StatusUnauthorized || body.Code != CodeUnauthorized {
		t.Fatalf("missing token: %d/%d", resp.StatusCode, body.Code)
	}
	resp, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items", "wrong", "")
	if resp.StatusCode != http.StatusUnauthorized || body.Code != CodeInvalidToken {
		t.Fatalf("bad token: %d/%d", resp.StatusCode, body.Code)
	}

	resp, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items?limit=10", "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != 0 {
		t.Fatalf("items: %d %+v", resp.StatusCode, body)
	}
	var list struct {
		Items []struct {
			ID             string   `json:"id"`
			Name           string   `json:"name"`
			MetadataStatus string   `json:"metadata_status"`
			MissingFields  []string `json:"missing_fields"`
			People         []struct {
				Name string `json:"name"`
			} `json:"people"`
		} `json:"items"`
		NextCursor string `json:"next_cursor"`
	}
	if err := json.Unmarshal(body.Data, &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Items) != 1 || list.Items[0].Name != "API-001 影片" {
		t.Fatalf("unexpected items: %+v", list.Items)
	}
	if list.Items[0].MetadataStatus != "complete" {
		t.Errorf("status = %q missing=%v", list.Items[0].MetadataStatus, list.Items[0].MissingFields)
	}
	if len(list.Items[0].People) != 1 || list.Items[0].People[0].Name != "Alice" {
		t.Errorf("people = %+v", list.Items[0].People)
	}
	itemID := list.Items[0].ID

	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items?cursor=not-base64", "read-token", "")
	if body.Code != CodeInvalidCursor {
		t.Fatalf("invalid cursor code = %d", body.Code)
	}

	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items/"+itemID, "read-token", "")
	if body.Code != 0 {
		t.Fatalf("detail code = %d", body.Code)
	}
	var detail map[string]interface{}
	_ = json.Unmarshal(body.Data, &detail)
	if detail["name"] != "API-001 影片" {
		t.Errorf("detail = %+v", detail)
	}

	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items/"+itemID+"/related", "read-token", "")
	if body.Code != 0 {
		t.Fatalf("related code = %d", body.Code)
	}

	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/people", "read-token", "")
	if body.Code != 0 {
		t.Fatalf("people code = %d", body.Code)
	}

	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/genres", "read-token", "")
	if body.Code != 0 || !strings.Contains(string(body.Data), "Drama") {
		t.Fatalf("genres = %s", body.Data)
	}

	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/changes?since=0", "read-token", "")
	if body.Code != 0 || !strings.Contains(string(body.Data), itemID) {
		t.Fatalf("changes = %s", body.Data)
	}

	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/incomplete", "read-token", "")
	if body.Code != 0 {
		t.Fatalf("incomplete = %d", body.Code)
	}
}

func TestItemImageETag(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)

	_, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items?limit=1", "read-token", "")
	var list struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body.Data, &list); err != nil || len(list.Items) != 1 {
		t.Fatalf("list: %v %+v", err, list)
	}
	url := env.server.URL + "/api/v1/items/" + list.Items[0].ID + "/images/Primary"
	resp, err := http.Get(url + "?api_key=read-token")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("image status = %d", resp.StatusCode)
	}
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("missing etag")
	}
	req, _ := http.NewRequest(http.MethodGet, url+"?api_key=read-token", nil)
	req.Header.Set("If-None-Match", etag)
	condResp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	condResp.Body.Close()
	if condResp.StatusCode != http.StatusNotModified {
		t.Fatalf("conditional status = %d", condResp.StatusCode)
	}
}

func TestEventHubReplay(t *testing.T) {
	hub := NewEventHub()
	ch, cancel := hub.Subscribe()
	defer cancel()
	hub.Publish("scan.progress", map[string]int{"processed": 1})
	hub.Publish("scan.finished", map[string]int{"processed": 2})
	first := <-ch
	second := <-ch
	if first.Type != "scan.progress" || second.ID != first.ID+1 {
		t.Fatalf("events = %+v %+v", first, second)
	}
	replay := hub.Since(first.ID)
	if len(replay) != 1 || replay[0].Type != "scan.finished" {
		t.Fatalf("replay = %+v", replay)
	}
}
