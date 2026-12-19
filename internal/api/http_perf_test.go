package api

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/userstore"
)

func TestGzipCompressionMiddleware(t *testing.T) {
	if acceptsGzip("") || acceptsGzip("deflate, br") || acceptsGzip("gzip;q=0") {
		t.Fatal("unexpected acceptsGzip=true")
	}
	if !acceptsGzip("gzip") || !acceptsGzip("br, gzip;q=0.8") || !acceptsGzip("GZIP;q=1.0") {
		t.Fatal("expected acceptsGzip=true")
	}
	if !isCompressibleContentType("application/json; charset=utf-8") ||
		!isCompressibleContentType("application/problem+json") ||
		!isCompressibleContentType("text/vtt") ||
		isCompressibleContentType("image/jpeg") ||
		isCompressibleContentType("text/event-stream") ||
		isCompressibleContentType("") {
		t.Fatal("unexpected isCompressibleContentType result")
	}
	if shouldTryGzip(nil) {
		t.Fatal("nil request should not try gzip")
	}

	largePayload := strings.Repeat(`{"key":"value","text":"hello world"}`, 40)
	h := withGzipCompression(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/large":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(largePayload))
		case "/small":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/binary":
			w.Header().Set("Content-Type", "image/jpeg")
			_, _ = w.Write([]byte(largePayload))
		case "/preencoded":
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Content-Encoding", "br")
			_, _ = w.Write([]byte(largePayload))
		case "/nocontent":
			w.WriteHeader(http.StatusNoContent)
		case "/flush":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"chunk":1}`))
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
			_, _ = w.Write([]byte(largePayload))
		case "/flush-gz":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(largePayload))
			if fl, ok := w.(http.Flusher); ok {
				fl.Flush()
			}
		case "/api/v1/events":
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: ok\n\n"))
		case "/unwrap":
			if unwrapper, ok := w.(interface{ Unwrap() http.ResponseWriter }); !ok || unwrapper.Unwrap() == nil {
				t.Error("expected Unwrap to return underlying ResponseWriter")
			}
			w.WriteHeader(http.StatusOK)
		}
	}))

	// Large JSON is gzipped when Accept-Encoding: gzip is set.
	req := httptest.NewRequest(http.MethodGet, "/large", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected Content-Encoding=gzip, got %q", rec.Header().Get("Content-Encoding"))
	}
	if !strings.Contains(rec.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatalf("missing Vary: Accept-Encoding, got %q", rec.Header().Get("Vary"))
	}
	if rec.Body.Len() >= len(largePayload) {
		t.Fatalf("gzip did not shrink payload: %d >= %d", rec.Body.Len(), len(largePayload))
	}
	gzr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(gzr)
	_ = gzr.Close()
	if err != nil || string(plain) != largePayload {
		t.Fatalf("decompressed mismatch: err=%v len=%d", err, len(plain))
	}

	// Small payload is not gzipped, but sets Vary.
	req = httptest.NewRequest(http.MethodGet, "/small", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "" || rec.Body.String() != `{"ok":true}` {
		t.Fatalf("small payload should stay uncompressed: enc=%q body=%q", rec.Header().Get("Content-Encoding"), rec.Body.String())
	}

	// Binary, pre-encoded, 204, Range, DELETE, and SSE bypass gzip.
	for _, tc := range []struct {
		method, path, rangeHdr string
	}{
		{http.MethodGet, "/binary", ""},
		{http.MethodGet, "/preencoded", ""},
		{http.MethodGet, "/nocontent", ""},
		{http.MethodGet, "/large", "bytes=0-10"},
		{http.MethodDelete, "/large", ""},
		{http.MethodGet, "/api/v1/events", ""},
		{http.MethodGet, "/flush", ""},
		{http.MethodGet, "/unwrap", ""},
	} {
		req = httptest.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("Accept-Encoding", "gzip")
		if tc.rangeHdr != "" {
			req.Header.Set("Range", tc.rangeHdr)
		}
		rec = httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Header().Get("Content-Encoding") == "gzip" {
			t.Fatalf("%s %s should not be gzipped", tc.method, tc.path)
		}
	}

	// Flush after gzip started still outputs valid gzip stream.
	req = httptest.NewRequest(http.MethodGet, "/flush-gz", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("/flush-gz expected gzip")
	}
	gzr, err = gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	plain, err = io.ReadAll(gzr)
	_ = gzr.Close()
	if err != nil || string(plain) != largePayload {
		t.Fatalf("/flush-gz decompressed mismatch: err=%v", err)
	}
}

func TestReadEndpointsConditionalETag(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)

	client := &http.Client{}
	getWithETag := func(path, token, ifNoneMatch string) (*http.Response, []byte) {
		t.Helper()
		req, err := http.NewRequest(http.MethodGet, env.server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		return resp, body
	}

	// Verify 200 -> 304 across key read endpoints.
	for _, path := range []string{
		"/api/v1/home",
		"/api/v1/items?limit=10",
		"/api/v1/search?q=Movie",
		"/api/v1/people?limit=10",
		"/api/v1/genres",
		"/api/v1/libraries/lib/stats",
	} {
		resp1, body1 := getWithETag(path, "read-token", "")
		if resp1.StatusCode != http.StatusOK || len(body1) == 0 {
			t.Fatalf("%s first status=%d len=%d", path, resp1.StatusCode, len(body1))
		}
		etag := resp1.Header.Get("ETag")
		if etag == "" {
			t.Fatalf("%s missing ETag header", path)
		}
		resp2, body2 := getWithETag(path, "read-token", etag)
		if resp2.StatusCode != http.StatusNotModified || len(body2) != 0 {
			t.Fatalf("%s conditional status=%d len=%d", path, resp2.StatusCode, len(body2))
		}
	}

	// Mutating user data invalidates /api/v1/home ETag immediately.
	homeResp1, _ := getWithETag("/api/v1/home", "read-token", "")
	homeETag1 := homeResp1.Header.Get("ETag")
	items := env.srv.currentIndex().AllItems()
	if len(items) == 0 {
		t.Fatal("expected scanned items")
	}
	if err := env.srv.users.SetFavorite(context.Background(), userstore.DefaultUserID, items[0].ID, true); err != nil {
		t.Fatal(err)
	}
	homeResp2, homeBody2 := getWithETag("/api/v1/home", "read-token", homeETag1)
	if homeResp2.StatusCode != http.StatusOK {
		t.Fatalf("after user data update /api/v1/home status = %d, want 200", homeResp2.StatusCode)
	}
	if homeResp2.Header.Get("ETag") == homeETag1 {
		t.Fatalf("ETag did not change after user data update: %q", homeETag1)
	}
	var parsed struct {
		Code int `json:"code"`
		Data struct {
			Stats struct {
				FavoriteItems int `json:"favorite_items"`
			} `json:"stats"`
		} `json:"data"`
	}
	if err := json.Unmarshal(homeBody2, &parsed); err != nil || parsed.Code != 0 || parsed.Data.Stats.FavoriteItems != 1 {
		t.Fatalf("updated home payload = %s err=%v", string(homeBody2), err)
	}

	// Index mutation invalidates /api/v1/items and /api/v1/genres ETag.
	itemsResp1, _ := getWithETag("/api/v1/items?limit=10", "read-token", "")
	itemsETag1 := itemsResp1.Header.Get("ETag")
	updated := items[0]
	updated.ChangeRevision++
	updated.Genres = append([]string{"SciFi-ETag"}, updated.Genres...)
	env.srv.applyItemMutation(index.Mutation{Upsert: &updated})
	itemsResp2, _ := getWithETag("/api/v1/items?limit=10", "read-token", itemsETag1)
	if itemsResp2.StatusCode != http.StatusOK || itemsResp2.Header.Get("ETag") == itemsETag1 {
		t.Fatalf("after index mutation status=%d etag=%q (old=%q)", itemsResp2.StatusCode, itemsResp2.Header.Get("ETag"), itemsETag1)
	}

	// Different credential level produces a different ETag (can_delete differs).
	readHome, _ := getWithETag("/api/v1/home", "read-token", "")
	adminHome, _ := getWithETag("/api/v1/home", "admin-token", readHome.Header.Get("ETag"))
	if adminHome.StatusCode != http.StatusOK || adminHome.Header.Get("ETag") == readHome.Header.Get("ETag") {
		t.Fatalf("admin token reused read token ETag: status=%d", adminHome.StatusCode)
	}

	// Invalid cursor still returns 400 even with If-None-Match.
	badCursor, _ := getWithETag("/api/v1/items?cursor=invalid-cursor", "read-token", "*")
	if badCursor.StatusCode != http.StatusBadRequest {
		t.Fatalf("invalid cursor with If-None-Match = %d, want 400", badCursor.StatusCode)
	}
	// Valid cursor still emits ETag and supports 304.
	var page1 struct {
		Data struct {
			NextCursor string `json:"next_cursor"`
		} `json:"data"`
	}
	extraItem := model.Item{
		ID: "extra-etag-item", LibraryID: "lib", Type: model.TypeMovie, Name: "Zeta",
		Path: "/tmp/zeta.mkv", Folder: "/tmp",
	}
	env.srv.applyItemMutation(index.Mutation{Upsert: &extraItem})
	_, p1Body := getWithETag("/api/v1/items?limit=1", "read-token", "")
	if err := json.Unmarshal(p1Body, &page1); err == nil && page1.Data.NextCursor != "" {
		cResp1, _ := getWithETag("/api/v1/items?limit=1&cursor="+page1.Data.NextCursor, "read-token", "")
		cETag := cResp1.Header.Get("ETag")
		if cResp1.StatusCode != http.StatusOK || cETag == "" {
			t.Fatalf("cursor page 1 status=%d etag=%q", cResp1.StatusCode, cETag)
		}
		cResp2, _ := getWithETag("/api/v1/items?limit=1&cursor="+page1.Data.NextCursor, "read-token", cETag)
		if cResp2.StatusCode != http.StatusNotModified {
			t.Fatalf("cursor page 304 status=%d", cResp2.StatusCode)
		}
	}
}
