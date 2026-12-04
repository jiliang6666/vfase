package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vfast/internal/index"
)

func addSecondItem(t *testing.T, env *testEnv) {
	t.Helper()
	folder := filepath.Join(env.root, "API-002")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "API-002.mkv"), []byte("video2"), 0o644); err != nil {
		t.Fatal(err)
	}
	nfo := `<?xml version="1.0" encoding="utf-8" standalone="yes"?>
<movie><title>API-002 影片</title><year>2024</year>
<actor><name>Bob</name></actor><actor><name>Alice</name></actor></movie>`
	if err := os.WriteFile(filepath.Join(folder, "API-002.nfo"), []byte(nfo), 0o644); err != nil {
		t.Fatal(err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(1, 1, color.RGBA{B: 255, A: 255})
	file, err := os.Create(filepath.Join(folder, "poster.png"))
	if err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(file, img); err != nil {
		t.Fatal(err)
	}
	file.Close()
	env.scan(t)
}

func decodeItems(t *testing.T, body json.RawMessage) []map[string]interface{} {
	t.Helper()
	var payload struct {
		Items      []map[string]interface{} `json:"items"`
		NextCursor string                   `json:"next_cursor"`
		Total      int                      `json:"total"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatal(err)
	}
	return payload.Items
}

func TestStatusLibrariesAndStats(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)

	resp, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/status", "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != 0 || !strings.Contains(string(body.Data), `"items":1`) {
		t.Fatalf("status = %d %s", resp.StatusCode, body.Data)
	}

	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/libraries", "read-token", "")
	if body.Code != 0 || !strings.Contains(string(body.Data), `"id":"lib"`) || !strings.Contains(string(body.Data), `"items":1`) {
		t.Fatalf("libraries = %s", body.Data)
	}

	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/libraries/lib/stats", "read-token", "")
	if body.Code != 0 || !strings.Contains(string(body.Data), `"movies":1`) {
		t.Fatalf("stats = %s", body.Data)
	}

	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/libraries/missing/stats", "read-token", "")
	if body.Code != CodeLibraryNotFound {
		t.Fatalf("missing library code = %d", body.Code)
	}
}

func TestItemFiltersAndCursor(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	addSecondItem(t, env)

	_, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items?limit=10&with_total=true", "read-token", "")
	items := decodeItems(t, body.Data)
	if len(items) != 2 {
		t.Fatalf("items = %d", len(items))
	}
	if !strings.Contains(string(body.Data), `"total":2`) {
		t.Fatalf("total missing: %s", body.Data)
	}

	checks := []struct {
		query string
		count int
	}{
		{"library=lib", 2},
		{"type=Movie", 2},
		{"type=Series", 0},
		{"year=2023", 1},
		{"year=2024", 1},
		{"genre=Drama", 1},
		{"studio=Studio%20A", 1},
		{"q=Alice", 2},
		{"q=API-002", 1},
		{"tag=missing", 0},
		{"sort=year&order=desc", 2},
		{"sort=added&order=asc", 2},
	}
	for _, check := range checks {
		_, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items?limit=10&"+check.query, "read-token", "")
		if body.Code != 0 {
			t.Fatalf("%s code = %d", check.query, body.Code)
		}
		if got := len(decodeItems(t, body.Data)); got != check.count {
			t.Fatalf("%s count = %d, want %d", check.query, got, check.count)
		}
	}

	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items?limit=abc", "read-token", "")
	if body.Code != CodeInvalidParam {
		t.Fatalf("bad limit code = %d", body.Code)
	}

	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items?limit=1", "read-token", "")
	var page struct {
		Items      []map[string]interface{} `json:"items"`
		NextCursor string                   `json:"next_cursor"`
	}
	if err := json.Unmarshal(body.Data, &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 || page.NextCursor == "" {
		t.Fatalf("first page = %+v", page)
	}
	firstID := page.Items[0]["id"].(string)
	_, body = doRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/items?limit=1&cursor="+url.QueryEscape(page.NextCursor), "read-token", "")
	var second struct {
		Items []map[string]interface{} `json:"items"`
	}
	if err := json.Unmarshal(body.Data, &second); err != nil || len(second.Items) != 1 {
		t.Fatalf("second page = %v %+v", err, second)
	}
	if second.Items[0]["id"].(string) == firstID {
		t.Fatalf("cursor returned duplicate item")
	}

	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items?person=missing", "read-token", "")
	if body.Code != 0 || len(decodeItems(t, body.Data)) != 0 {
		t.Fatalf("missing person filter = %s", body.Data)
	}

	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items/missing", "read-token", "")
	if body.Code != CodeNotFound {
		t.Fatalf("missing item code = %d", body.Code)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items/missing/related", "read-token", "")
	if body.Code != CodeNotFound {
		t.Fatalf("missing related code = %d", body.Code)
	}
}

func TestChangesRevisionCursor(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	addSecondItem(t, env)

	items := env.srv.currentIndex().AllItems()
	if len(items) < 2 {
		t.Fatalf("items = %d", len(items))
	}
	before := int64(0)
	var targetID string
	var beforeUpdatedAt int64
	for _, item := range items {
		if item.ChangeRevision > before {
			before = item.ChangeRevision
			targetID = item.ID
			beforeUpdatedAt = item.UpdatedAt
		}
	}
	resp, envelope := doRequest(t, http.MethodPut,
		env.server.URL+"/api/v1/items/"+targetID+"/metadata", "admin-token", `{"overview":"same-second update"}`)
	if resp.StatusCode != http.StatusOK || envelope.Code != 0 {
		t.Fatalf("metadata update = %d %+v", resp.StatusCode, envelope)
	}

	_, envelope = doRequest(t, http.MethodGet,
		fmt.Sprintf("%s/api/v1/changes?after_revision=%d", env.server.URL, before), "read-token", "")
	var revisionPayload struct {
		Items        []map[string]interface{} `json:"items"`
		NextRevision int64                    `json:"next_revision"`
	}
	if err := json.Unmarshal(envelope.Data, &revisionPayload); err != nil {
		t.Fatal(err)
	}
	if len(revisionPayload.Items) != 1 || revisionPayload.Items[0]["id"] != targetID ||
		revisionPayload.NextRevision <= before {
		t.Fatalf("revision changes = %+v", revisionPayload)
	}
	committedRevision := revisionPayload.NextRevision
	aheadRevision := committedRevision + 100
	_, envelope = doRequest(t, http.MethodGet,
		fmt.Sprintf("%s/api/v1/changes?after_revision=%d", env.server.URL, aheadRevision), "read-token", "")
	revisionPayload = struct {
		Items        []map[string]interface{} `json:"items"`
		NextRevision int64                    `json:"next_revision"`
	}{}
	if err := json.Unmarshal(envelope.Data, &revisionPayload); err != nil {
		t.Fatal(err)
	}
	if len(revisionPayload.Items) != 0 || revisionPayload.NextRevision != committedRevision {
		t.Fatalf("ahead cursor regressed watermark: %+v, want %d", revisionPayload, committedRevision)
	}

	_, envelope = doRequest(t, http.MethodGet,
		fmt.Sprintf("%s/api/v1/changes?since=%d", env.server.URL, beforeUpdatedAt), "read-token", "")
	if !strings.Contains(string(envelope.Data), targetID) {
		t.Fatalf("legacy inclusive changes missed update: %s", envelope.Data)
	}
}

func TestPeopleAndValues(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	addSecondItem(t, env)

	_, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/people?limit=10", "read-token", "")
	var people struct {
		Items []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"items"`
		Total int `json:"total"`
	}
	if err := json.Unmarshal(body.Data, &people); err != nil {
		t.Fatal(err)
	}
	if len(people.Items) != 2 || people.Total != 2 {
		t.Fatalf("people = %+v", people)
	}
	alice := people.Items[0]
	if alice.Name != "Alice" {
		alice = people.Items[1]
	}
	if alice.Name != "Alice" {
		t.Fatalf("Alice not found: %+v", people.Items)
	}

	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/people?q=Alice", "read-token", "")
	if len(decodeItems(t, body.Data)) != 1 {
		t.Fatalf("people search = %s", body.Data)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/people?limit=x", "read-token", "")
	if body.Code != CodeInvalidParam {
		t.Fatalf("people bad limit = %d", body.Code)
	}

	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/people/"+alice.ID, "read-token", "")
	if body.Code != 0 || !strings.Contains(string(body.Data), "Alice") {
		t.Fatalf("person = %s", body.Data)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/people/missing", "read-token", "")
	if body.Code != CodeNotFound {
		t.Fatalf("missing person = %d", body.Code)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/people/"+alice.ID+"/items", "read-token", "")
	if body.Code != 0 || !strings.Contains(string(body.Data), "API-001 影片") {
		t.Fatalf("person items = %s", body.Data)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/people/missing/items", "read-token", "")
	if body.Code != CodeNotFound {
		t.Fatalf("missing person items = %d", body.Code)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/people/"+alice.ID+"/related", "read-token", "")
	if body.Code != 0 {
		t.Fatalf("person related = %d", body.Code)
	}
	if !strings.Contains(string(body.Data), "Bob") || !strings.Contains(string(body.Data), "co_actors") {
		t.Fatalf("person related missing co-actor: %s", body.Data)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/people/missing/related", "read-token", "")
	if body.Code != CodeNotFound {
		t.Fatalf("missing person related = %d", body.Code)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/people/"+alice.ID+"/related?limit=x", "read-token", "")
	if body.Code != CodeInvalidParam {
		t.Fatalf("person related bad limit = %d", body.Code)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items?limit=1", "read-token", "")
	items := decodeItems(t, body.Data)
	if len(items) != 1 {
		t.Fatalf("item list = %s", body.Data)
	}
	itemID := items[0]["id"].(string)
	for _, endpoint := range []string{
		"/api/v1/items/" + itemID + "/related",
		"/api/v1/people/" + alice.ID + "/items",
		"/api/v1/people/" + alice.ID + "/related",
	} {
		for _, limit := range []string{"-1", "0", "201"} {
			_, body = doRequest(t, http.MethodGet,
				env.server.URL+endpoint+"?limit="+limit, "read-token", "")
			if body.Code != CodeInvalidParam {
				t.Fatalf("%s?limit=%s = %d, want %d", endpoint, limit, body.Code, CodeInvalidParam)
			}
		}
		for _, limit := range []string{"1", "200"} {
			_, body = doRequest(t, http.MethodGet,
				env.server.URL+endpoint+"?limit="+limit, "read-token", "")
			if body.Code != CodeOK {
				t.Fatalf("%s?limit=%s = %d %s", endpoint, limit, body.Code, body.Data)
			}
		}
	}

	for _, kind := range []string{"genres", "tags", "studios", "years"} {
		_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/"+kind, "read-token", "")
		if body.Code != 0 || !strings.Contains(string(body.Data), `"items"`) {
			t.Fatalf("%s = %s", kind, body.Data)
		}
	}
	if !strings.Contains(func() string {
		_, b := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/studios", "read-token", "")
		return string(b.Data)
	}(), "Studio A") {
		t.Fatal("studios missing value")
	}
}

func TestChangesIncompleteAndMisc(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	addSecondItem(t, env)

	_, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/changes?since=0", "read-token", "")
	if len(decodeItems(t, body.Data)) != 2 {
		t.Fatalf("changes = %s", body.Data)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/changes?since=x", "read-token", "")
	if body.Code != CodeInvalidParam {
		t.Fatalf("bad since = %d", body.Code)
	}

	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/incomplete?limit=10", "read-token", "")
	items := decodeItems(t, body.Data)
	if len(items) != 1 || items[0]["metadata_status"] != "incomplete" {
		t.Fatalf("incomplete = %+v", items)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/incomplete?limit=x", "read-token", "")
	if body.Code != CodeInvalidParam {
		t.Fatalf("bad incomplete limit = %d", body.Code)
	}

	respOpenAPI, err := http.Get(env.server.URL + "/api/v1/openapi.json?api_key=read-token")
	if err != nil {
		t.Fatal(err)
	}
	rawOpenAPI, _ := io.ReadAll(respOpenAPI.Body)
	respOpenAPI.Body.Close()
	if respOpenAPI.StatusCode != http.StatusOK || !strings.Contains(string(rawOpenAPI), `"openapi"`) {
		t.Fatalf("openapi status = %d body=%s", respOpenAPI.StatusCode, rawOpenAPI)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/no/such/route", "read-token", "")
	if body.Code != CodeNotFound {
		t.Fatalf("unknown route code = %d", body.Code)
	}

	resp, body := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items", "admin-token", "")
	if resp.StatusCode != http.StatusMethodNotAllowed || body.Code != CodeMethodNotAllowed {
		t.Fatalf("method not allowed = %d/%d", resp.StatusCode, body.Code)
	}

	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/scan/missing", "read-token", "")
	if body.Code != CodeScanNotFound {
		t.Fatalf("missing task = %d", body.Code)
	}
	_, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/scan", "admin-token", "not-json")
	if body.Code != CodeInvalidBody {
		t.Fatalf("bad scan body = %d", body.Code)
	}
	_, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/scan", "admin-token", `{"library":"missing"}`)
	if body.Code != CodeLibraryNotFound {
		t.Fatalf("missing scan library = %d", body.Code)
	}
	if _, code := env.srv.StartScan("missing"); code != CodeLibraryNotFound {
		t.Fatalf("StartScan missing = %d", code)
	}
}

func TestImagesAndETagBranches(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)

	snapshot, err := env.store.LoadSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	item := snapshot.Items[0]
	base := env.server.URL + "/api/v1/items/" + item.ID + "/images/"
	if resp, err := http.Get(base + "Primary?api_key=read-token&index=0"); err != nil || resp.StatusCode != 200 {
		t.Fatalf("primary index 0: %v %v", err, resp)
	}
	if resp, err := http.Get(base + "Primary?api_key=read-token"); err != nil || resp.StatusCode != 200 {
		t.Fatalf("primary image: %v %v", err, resp)
	}
	if resp, err := http.Get(base + "Primary?api_key=read-token&index=1"); err != nil || resp.StatusCode != 404 {
		t.Fatalf("missing index: %v %v", err, resp)
	}
	if resp, err := http.Get(base + "Nope?api_key=read-token"); err != nil || resp.StatusCode != 404 {
		t.Fatalf("missing type: %v %v", err, resp)
	}
	if resp, err := http.Get(base + "Primary?api_key=read-token&index=x"); err != nil || resp.StatusCode != 400 {
		t.Fatalf("bad index: %v %v", err, resp)
	}

	person := snapshot.People[0]
	personURL := env.server.URL + "/api/v1/people/" + person.ID + "/images/Primary?api_key=read-token"
	if resp, err := http.Get(personURL); err != nil || resp.StatusCode != 404 {
		t.Fatalf("empty person image: %v %v", err, resp)
	}

	imagePath := item.Images[0].Path
	if _, err := env.store.DB().Exec(`UPDATE people SET image_path=? WHERE id=?`, imagePath, person.ID); err != nil {
		t.Fatal(err)
	}
	if err := env.srv.ReloadIndex(context.Background()); err != nil {
		t.Fatal(err)
	}
	if resp, err := http.Get(personURL); err != nil || resp.StatusCode != 200 {
		t.Fatalf("person image: %v %v", err, resp)
	}
	if resp, err := http.Get(env.server.URL + "/api/v1/people/missing/images/Primary?api_key=read-token"); err != nil || resp.StatusCode != 404 {
		t.Fatalf("missing person image: %v %v", err, resp)
	}

	if _, err := env.store.DB().Exec(`UPDATE people SET image_path=? WHERE id=?`, filepath.Join(env.root, "gone.jpg"), person.ID); err != nil {
		t.Fatal(err)
	}
	if err := env.srv.ReloadIndex(context.Background()); err != nil {
		t.Fatal(err)
	}
	if resp, err := http.Get(personURL); err != nil || resp.StatusCode != 404 {
		t.Fatalf("broken person image: %v %v", err, resp)
	}

	if _, err := env.store.DB().Exec(`UPDATE images SET path=? WHERE item_id=?`,
		filepath.Join(env.root, "gone-item.jpg"), item.ID); err != nil {
		t.Fatal(err)
	}
	if err := env.srv.ReloadIndex(context.Background()); err != nil {
		t.Fatal(err)
	}
	if resp, err := http.Get(base + "Primary?api_key=read-token"); err != nil || resp.StatusCode != 404 {
		t.Fatalf("broken item image: %v %v", err, resp)
	}
}

func TestEventsStreamReplayAndLive(t *testing.T) {
	env := newTestEnv(t)
	env.srv.events.Publish("test.replay", map[string]string{"k": "v"})

	req, err := http.NewRequest(http.MethodGet, env.server.URL+"/api/v1/events?api_key=read-token", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Last-Event-ID", "0")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("events response = %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}

	lines := make(chan string, 64)
	go func() {
		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			lines <- scanner.Text()
		}
		close(lines)
	}()

	readEvent := func() string {
		var builder strings.Builder
		timeout := time.After(2 * time.Second)
		for {
			select {
			case line, ok := <-lines:
				if !ok {
					return builder.String()
				}
				builder.WriteString(line)
				builder.WriteByte('\n')
				if line == "" {
					return builder.String()
				}
			case <-timeout:
				return builder.String()
			}
		}
	}
	first := readEvent()
	if !strings.Contains(first, "event: test.replay") || !strings.Contains(first, `"k":"v"`) {
		t.Fatalf("replay event = %q", first)
	}

	env.srv.events.Publish("test.live", map[string]int{"n": 2})
	second := readEvent()
	if !strings.Contains(second, "event: test.live") || !strings.Contains(second, `"n":2`) {
		t.Fatalf("live event = %q", second)
	}
}

func TestHelpersAndEnvelopeFallback(t *testing.T) {
	if got := splitCSV(" a, b ,,c "); len(got) != 3 || got[0] != "a" || got[2] != "c" {
		t.Fatalf("splitCSV = %v", got)
	}
	if splitCSV("  ") != nil {
		t.Fatal("blank splitCSV should be nil")
	}
	yrs := parseInts("2020, x, 2021")
	if len(yrs) != 2 || yrs[0] != 2020 || yrs[1] != 2021 {
		t.Fatalf("parseInts = %v", yrs)
	}
	if shortETag("a", 1, 1) == shortETag("a", 1, 2) {
		t.Fatal("etag should change with mtime")
	}

	recorder := httptest.NewRecorder()
	respondCode(recorder, 9999, map[string]string{"detail": "x"})
	if recorder.Code != http.StatusInternalServerError ||
		!strings.Contains(recorder.Body.String(), "请求失败") ||
		!strings.Contains(recorder.Body.String(), `"detail":"x"`) {
		t.Fatalf("fallback envelope = %d %s", recorder.Code, recorder.Body.String())
	}

	if index.ErrInvalidCursor == nil {
		t.Fatal("invalid cursor sentinel missing")
	}
}

type bareResponse struct {
	header http.Header
	code   int
	body   bytes.Buffer
}

func (b *bareResponse) Header() http.Header            { return b.header }
func (b *bareResponse) Write(data []byte) (int, error) { return b.body.Write(data) }
func (b *bareResponse) WriteHeader(code int)           { b.code = code }

func TestHandlersWithoutIndex(t *testing.T) {
	env := newTestEnv(t)
	env.srv.index.Store(nil)

	for _, path := range []string{
		"/api/v1/items",
		"/api/v1/items/x",
		"/api/v1/items/x/related",
		"/api/v1/items/x/images/Primary",
		"/api/v1/people",
		"/api/v1/people/x",
		"/api/v1/people/x/items",
		"/api/v1/people/x/related",
		"/api/v1/people/x/images/Primary",
		"/api/v1/genres",
		"/api/v1/changes",
		"/api/v1/incomplete",
		"/api/v1/libraries/lib/stats",
	} {
		resp, body := doRequest(t, http.MethodGet, env.server.URL+path, "read-token", "")
		if resp.StatusCode != http.StatusInternalServerError || body.Code != CodeInternal {
			t.Fatalf("%s without index = %d/%d", path, resp.StatusCode, body.Code)
		}
	}
	for _, path := range []string{"/health", "/api/v1/status", "/api/v1/libraries"} {
		resp, body := doRequest(t, http.MethodGet, env.server.URL+path, "read-token", "")
		if resp.StatusCode != http.StatusOK || body.Code != 0 {
			t.Fatalf("%s without index = %d/%d", path, resp.StatusCode, body.Code)
		}
	}
}

func TestScanConflictAndEmptyBody(t *testing.T) {
	env := newTestEnv(t)
	env.srv.tasks.mu.Lock()
	env.srv.tasks.running["lib"] = "blocker"
	env.srv.tasks.mu.Unlock()
	if _, code := env.srv.StartScan("lib"); code != CodeScanRunning {
		t.Fatalf("library conflict = %d", code)
	}
	if _, code := env.srv.StartScan(""); code != CodeScanRunning {
		t.Fatalf("all-library conflict = %d", code)
	}
	env.srv.tasks.mu.Lock()
	delete(env.srv.tasks.running, "lib")
	env.srv.tasks.mu.Unlock()

	resp, body := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/scan", "admin-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != 0 {
		t.Fatalf("empty scan body = %d/%d", resp.StatusCode, body.Code)
	}
	var task ScanTask
	if err := json.Unmarshal(body.Data, &task); err != nil {
		t.Fatal(err)
	}
	waitTask(t, env, task.ID, "succeeded")
}

func TestEventEdges(t *testing.T) {
	hub := NewEventHub()
	ch, cancel := hub.Subscribe()
	defer cancel()
	for i := 0; i < 200; i++ {
		hub.Publish("drop", i)
	}
	if len(ch) == 0 {
		t.Fatal("subscriber should receive at least one event")
	}

	recorder := httptest.NewRecorder()
	writeEvent(recorder, Event{Type: "bad", Data: make(chan int)})
	if recorder.Body.Len() != 0 {
		t.Fatalf("marshal failure should write nothing: %q", recorder.Body.String())
	}

	env := newTestEnv(t)
	bare := &bareResponse{header: make(http.Header)}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/events?api_key=read-token", nil)
	env.srv.handleEvents(bare, req)
	if bare.code != http.StatusInternalServerError || !strings.Contains(bare.body.String(), `"code":1900`) {
		t.Fatalf("non-flusher response = %d %s", bare.code, bare.body.String())
	}
}

func TestAPIBranchesAndScanFailure(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)

	_, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items/missing/images/Primary", "read-token", "")
	if body.Code != CodeNotFound {
		t.Fatalf("missing item image = %d", body.Code)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/people?cursor=bad", "read-token", "")
	if body.Code != CodeInvalidCursor {
		t.Fatalf("bad people cursor = %d", body.Code)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/people/missing/items?limit=x", "read-token", "")
	if body.Code != CodeNotFound {
		t.Fatalf("missing person items with bad limit = %d", body.Code)
	}
	snapshot, err := env.store.LoadSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/people/"+snapshot.People[0].ID+"/items?limit=x", "read-token", "")
	if body.Code != CodeInvalidParam {
		t.Fatalf("bad person items limit = %d", body.Code)
	}
	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items/"+snapshot.Items[0].ID+"/related?limit=x", "read-token", "")
	if body.Code != CodeInvalidParam {
		t.Fatalf("bad related limit = %d", body.Code)
	}

	// library_id 是 library 的别名。
	resp, body := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/scan", "admin-token", `{"library_id":"lib"}`)
	if resp.StatusCode != http.StatusOK || body.Code != 0 {
		t.Fatalf("scan alias = %d %d", resp.StatusCode, body.Code)
	}
	var task ScanTask
	if err := json.Unmarshal(body.Data, &task); err != nil {
		t.Fatal(err)
	}
	waitTask(t, env, task.ID, "succeeded")

	// 根目录不可访问时扫描必须失败，而不是清空索引。
	offline := env.root + "-offline"
	if err := os.Rename(env.root, offline); err != nil {
		t.Fatal(err)
	}
	resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/scan", "admin-token", "{}")
	if resp.StatusCode != http.StatusOK || body.Code != 0 {
		t.Fatalf("failing scan start = %d %d", resp.StatusCode, body.Code)
	}
	if err := json.Unmarshal(body.Data, &task); err != nil {
		t.Fatal(err)
	}
	failed := waitTask(t, env, task.ID, "failed")
	if !strings.Contains(failed.Error, "walk") {
		t.Fatalf("scan failure reason = %q", failed.Error)
	}
	_ = os.Rename(offline, env.root)
	if snapshot, err = env.store.LoadSnapshot(context.Background()); err != nil || len(snapshot.Items) != 1 {
		t.Fatalf("failed scan changed data: %v %+v", err, snapshot.Items)
	}

	// panic 兜底返回统一信封 1900。
	recorder := httptest.NewRecorder()
	handler := env.srv.withMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("boom")
	}))
	handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/panic", nil))
	if recorder.Code != http.StatusInternalServerError || !strings.Contains(recorder.Body.String(), `"code":1900`) {
		t.Fatalf("panic response = %d %s", recorder.Code, recorder.Body.String())
	}
}

func waitTask(t *testing.T, env *testEnv, taskID, want string) ScanTask {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		_, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/scan/"+taskID, "read-token", "")
		var task ScanTask
		if err := json.Unmarshal(body.Data, &task); err != nil {
			t.Fatal(err)
		}
		if task.Status == want {
			return task
		}
		if task.Status == "failed" && want == "succeeded" {
			t.Fatalf("task failed: %s", task.Error)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("task %s did not reach %s", taskID, want)
	return ScanTask{}
}
