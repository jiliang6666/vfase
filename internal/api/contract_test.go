package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func doRawRequest(t *testing.T, method, url, token, contentType string, body io.Reader) (int, envelopeBody) {
	t.Helper()
	req, err := http.NewRequest(method, url, body)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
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
	var envelope envelopeBody
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &envelope)
	}
	return resp.StatusCode, envelope
}

func TestParameterValidationContract(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)

	cases := []struct {
		path   string
		status int
		code   int
	}{
		{"/api/v1/items?year=x", http.StatusBadRequest, CodeInvalidParam},
		{"/api/v1/items?year=10000", http.StatusBadRequest, CodeOutOfRange},
		{"/api/v1/items?year=-1", http.StatusBadRequest, CodeOutOfRange},
		{"/api/v1/items?type=Bogus", http.StatusBadRequest, CodeInvalidParam},
		{"/api/v1/items?type=movie&year=2023", http.StatusOK, 0},
	}
	for _, tc := range cases {
		status, body := doRawRequest(t, http.MethodGet, env.server.URL+tc.path, "read-token", "", nil)
		if status != tc.status || body.Code != tc.code {
			t.Fatalf("%s = %d/%d, want %d/%d", tc.path, status, body.Code, tc.status, tc.code)
		}
	}

	snapshot, err := env.store.LoadSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	itemID := snapshot.Items[0].ID
	status, body := doRawRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/items/"+itemID+"/images/Primary?api_key=read-token&index=-1", "", "", nil)
	if status != http.StatusBadRequest || body.Code != CodeOutOfRange {
		t.Fatalf("negative image index = %d/%d", status, body.Code)
	}
}

func TestScanContentTypeAndBodyLimit(t *testing.T) {
	env := newTestEnv(t)

	status, body := doRawRequest(t, http.MethodPost, env.server.URL+"/api/v1/scan",
		"admin-token", "text/plain", strings.NewReader("{}"))
	if status != http.StatusUnsupportedMediaType || body.Code != CodeUnsupportedMedia {
		t.Fatalf("text/plain body = %d/%d", status, body.Code)
	}
	status, body = doRawRequest(t, http.MethodPost, env.server.URL+"/api/v1/scan",
		"admin-token", "", strings.NewReader("{}"))
	if status != http.StatusUnsupportedMediaType || body.Code != CodeUnsupportedMedia {
		t.Fatalf("missing content type = %d/%d", status, body.Code)
	}

	payload := `{"pad":"` + strings.Repeat("a", 1<<20+128) + `"}`
	status, body = doRawRequest(t, http.MethodPost, env.server.URL+"/api/v1/scan",
		"admin-token", "application/json", strings.NewReader(payload))
	if status != http.StatusRequestEntityTooLarge || body.Code != CodeBodyTooLarge {
		t.Fatalf("oversized body = %d/%d", status, body.Code)
	}

	status, body = doRawRequest(t, http.MethodPost, env.server.URL+"/api/v1/scan",
		"admin-token", "application/json; charset=utf-8", strings.NewReader("{}"))
	if status != http.StatusOK || body.Code != 0 {
		t.Fatalf("json content type = %d/%d", status, body.Code)
	}
	var task ScanTask
	if err := json.Unmarshal(body.Data, &task); err != nil {
		t.Fatal(err)
	}
	waitTask(t, env, task.ID, "succeeded")
}

func TestAuthLevels(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)

	status, body := doRawRequest(t, http.MethodPost, env.server.URL+"/api/v1/scan", "read-token", "application/json", strings.NewReader("{}"))
	if status != http.StatusForbidden || body.Code != CodeForbidden {
		t.Fatalf("read token admin endpoint = %d/%d", status, body.Code)
	}
	status, body = doRawRequest(t, http.MethodGet, env.server.URL+"/api/v1/items", "admin-token", "", nil)
	if status != http.StatusOK || body.Code != 0 {
		t.Fatalf("admin read = %d/%d", status, body.Code)
	}
	status, body = doRawRequest(t, http.MethodGet, env.server.URL+"/api/v1/items?api_key=read-token", "", "", nil)
	if status != http.StatusOK || body.Code != 0 {
		t.Fatalf("query api_key = %d/%d", status, body.Code)
	}
}

func TestParseYearsAndTypeHelpers(t *testing.T) {
	if years, code := parseYears("2020,2021"); code != 0 || len(years) != 2 {
		t.Fatalf("parseYears = %v/%d", years, code)
	}
	if _, code := parseYears("x"); code != CodeInvalidParam {
		t.Fatalf("bad year code = %d", code)
	}
	if _, code := parseYears("10000"); code != CodeOutOfRange {
		t.Fatalf("out of range year code = %d", code)
	}
	if !validItemType("") || !validItemType("movie") || !validItemType("Series") {
		t.Fatal("valid types rejected")
	}
	if validItemType("bogus") {
		t.Fatal("invalid type accepted")
	}
}
