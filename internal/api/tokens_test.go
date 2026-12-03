package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"vfast/internal/config"
	"vfast/internal/tokenstore"
)

type tokenIssuePayload struct {
	Item  tokenstore.Token `json:"item"`
	Token string           `json:"token"`
}

type tokenListPayload struct {
	Items []tokenstore.Token `json:"items"`
}

func TestTokenManagement(t *testing.T) {
	env := newTestEnv(t)
	base := env.server.URL

	for _, check := range []struct {
		method, path, token, ctype, body string
		status, code                     int
	}{
		{http.MethodGet, "/api/v1/tokens", "", "", "", http.StatusUnauthorized, CodeUnauthorized},
		{http.MethodGet, "/api/v1/tokens?api_key=admin-token", "", "", "", http.StatusUnauthorized, CodeUnauthorized},
		{http.MethodGet, "/api/v1/tokens", "read-token", "", "", http.StatusForbidden, CodeForbidden},
		{http.MethodGet, "/api/v1/tokens/missing/secret", "read-token", "", "", http.StatusForbidden, CodeForbidden},
		{http.MethodPost, "/api/v1/tokens", "read-token", "application/json", `{}`, http.StatusForbidden, CodeForbidden},
		{http.MethodDelete, "/api/v1/tokens/missing", "read-token", "", "", http.StatusForbidden, CodeForbidden},
		{http.MethodPost, "/api/v1/tokens", "admin-token", "text/plain", `{}`, http.StatusUnsupportedMediaType, CodeUnsupportedMedia},
		{http.MethodPost, "/api/v1/tokens", "admin-token", "", "", http.StatusUnsupportedMediaType, CodeUnsupportedMedia},
		{http.MethodPost, "/api/v1/tokens", "admin-token", "application/json", `{`, http.StatusBadRequest, CodeInvalidBody},
		{http.MethodPost, "/api/v1/tokens", "admin-token", "application/json", `{}{}`, http.StatusBadRequest, CodeInvalidBody},
		{http.MethodPost, "/api/v1/tokens", "admin-token", "application/json", `{"name":"x","role":"read","extra":1}`, http.StatusBadRequest, CodeInvalidBody},
		{http.MethodPost, "/api/v1/tokens", "admin-token", "application/json", `{"name":" ","role":"read"}`, http.StatusBadRequest, CodeInvalidParam},
		{http.MethodPost, "/api/v1/tokens", "admin-token", "application/json", `{"name":"x","role":"owner"}`, http.StatusBadRequest, CodeInvalidParam},
	} {
		status, body := doRawRequest(t, check.method, base+check.path, check.token, check.ctype, strings.NewReader(check.body))
		if status != check.status || body.Code != check.code {
			t.Fatalf("%s %s = %d/%d, want %d/%d", check.method, check.path, status, body.Code, check.status, check.code)
		}
	}
	status, body := doRawRequest(t, http.MethodPost, base+"/api/v1/tokens", "admin-token",
		"application/json", strings.NewReader(`{"name":"`+strings.Repeat("x", 9<<10)+`","role":"read"}`))
	if status != http.StatusRequestEntityTooLarge || body.Code != CodeBodyTooLarge {
		t.Fatalf("oversized token body = %d/%d", status, body.Code)
	}

	status, body = doRawRequest(t, http.MethodPost, base+"/api/v1/tokens", "admin-token",
		"application/json", strings.NewReader(`{"name":"NAS 只读","role":"read"}`))
	if status != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("create read token = %d/%d %s", status, body.Code, body.Data)
	}
	var read tokenIssuePayload
	if err := json.Unmarshal(body.Data, &read); err != nil || read.Token == "" ||
		read.Item.Name != "NAS 只读" || read.Item.Role != tokenstore.RoleRead || read.Item.RevokedAt != 0 {
		t.Fatalf("create read token payload = %+v, %v", read, err)
	}
	if !strings.HasPrefix(read.Token, "vfast_") {
		t.Fatalf("unexpected token format = %q", read.Token)
	}
	status, body = doRawRequest(t, http.MethodGet, base+"/api/v1/items", read.Token, "", nil)
	if status != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("generated read token = %d/%d", status, body.Code)
	}
	status, body = doRawRequest(t, http.MethodPost, base+"/api/v1/scan", read.Token,
		"application/json", strings.NewReader(`{}`))
	if status != http.StatusForbidden || body.Code != CodeForbidden {
		t.Fatalf("generated read token admin endpoint = %d/%d", status, body.Code)
	}

	status, body = doRawRequest(t, http.MethodPost, base+"/api/v1/tokens", "admin-token",
		"application/json", strings.NewReader(`{"name":"自动化","role":"admin"}`))
	if status != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("create admin token = %d/%d", status, body.Code)
	}
	var admin tokenIssuePayload
	if err := json.Unmarshal(body.Data, &admin); err != nil || admin.Token == "" {
		t.Fatalf("create admin token payload = %+v, %v", admin, err)
	}
	status, body = doRawRequest(t, http.MethodGet, base+"/api/v1/settings", admin.Token, "", nil)
	if status != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("generated admin token = %d/%d", status, body.Code)
	}

	status, body = doRawRequest(t, http.MethodGet, base+"/api/v1/tokens", "admin-token", "", nil)
	if status != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("list tokens = %d/%d", status, body.Code)
	}
	var list tokenListPayload
	if err := json.Unmarshal(body.Data, &list); err != nil || len(list.Items) != 2 {
		t.Fatalf("list tokens payload = %+v, %v", list, err)
	}
	if len(list.Items) != 2 || !list.Items[0].CanCopy || !list.Items[1].CanCopy {
		t.Fatalf("token list copyable metadata: %s", body.Data)
	}
	if strings.Contains(string(body.Data), read.Token) || strings.Contains(string(body.Data), admin.Token) {
		t.Fatalf("token list leaked plaintext: %s", body.Data)
	}

	status, body = doRawRequest(t, http.MethodGet, base+"/api/v1/tokens/"+read.Item.ID+"/secret", "admin-token", "", nil)
	if status != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("read token secret = %d/%d %s", status, body.Code, body.Data)
	}
	var secret struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body.Data, &secret); err != nil || secret.Token != read.Token {
		t.Fatalf("read token secret payload = %+v, %v", secret, err)
	}
	status, body = doRawRequest(t, http.MethodGet, base+"/api/v1/tokens/missing/secret", "admin-token", "", nil)
	if status != http.StatusNotFound || body.Code != CodeNotFound {
		t.Fatalf("missing token secret = %d/%d", status, body.Code)
	}

	status, body = doRawRequest(t, http.MethodDelete, base+"/api/v1/tokens/missing", "admin-token", "", nil)
	if status != http.StatusNotFound || body.Code != CodeNotFound {
		t.Fatalf("revoke missing token = %d/%d", status, body.Code)
	}
	status, body = doRawRequest(t, http.MethodDelete, base+"/api/v1/tokens/"+read.Item.ID, "admin-token", "", nil)
	if status != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("revoke read token = %d/%d", status, body.Code)
	}
	status, body = doRawRequest(t, http.MethodGet, base+"/api/v1/items", read.Token, "", nil)
	if status != http.StatusUnauthorized || body.Code != CodeInvalidToken {
		t.Fatalf("revoked token authentication = %d/%d", status, body.Code)
	}
	status, body = doRawRequest(t, http.MethodGet, base+"/api/v1/tokens/"+read.Item.ID+"/secret", "admin-token", "", nil)
	if status != http.StatusConflict || body.Code != CodeConflict {
		t.Fatalf("revoked token secret = %d/%d", status, body.Code)
	}
	status, body = doRawRequest(t, http.MethodDelete, base+"/api/v1/tokens/"+read.Item.ID, "admin-token", "", nil)
	if status != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("repeat revoke = %d/%d", status, body.Code)
	}
	status, body = doRawRequest(t, http.MethodGet, base+"/api/v1/tokens", "admin-token", "", nil)
	if status != http.StatusOK || !strings.Contains(string(body.Data), `"revoked_at":`) {
		t.Fatalf("revoked token list = %d/%d %s", status, body.Code, body.Data)
	}
}

func TestTokenManagementUnavailableStore(t *testing.T) {
	server := newBareServer(nil, nil, nil, 1)
	server.cfg = config.Config{Tokens: config.Tokens{Read: "read-token", Admin: "admin-token"}}
	ts := httptest.NewServer(server.Handler())
	defer ts.Close()
	for _, check := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/api/v1/tokens", ""},
		{http.MethodGet, "/api/v1/tokens/id/secret", ""},
		{http.MethodPost, "/api/v1/tokens", `{}`},
		{http.MethodDelete, "/api/v1/tokens/id", ""},
	} {
		status, body := doRawRequest(t, check.method, ts.URL+check.path,
			"admin-token", "application/json", strings.NewReader(check.body))
		if status != http.StatusInternalServerError || body.Code != CodeInternal {
			t.Fatalf("%s %s = %d/%d", check.method, check.path, status, body.Code)
		}
	}
}

func TestTokenStoreQueryFailures(t *testing.T) {
	env := newTestEnv(t)
	issued, err := env.srv.tokens.Create(context.Background(), "closed", tokenstore.RoleRead)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.srv.tokens.Close(); err != nil {
		t.Fatal(err)
	}
	base := env.server.URL
	for _, check := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/api/v1/tokens", ""},
		{http.MethodGet, "/api/v1/tokens/" + issued.Token.ID + "/secret", ""},
		{http.MethodPost, "/api/v1/tokens", `{"name":"x","role":"read"}`},
		{http.MethodDelete, "/api/v1/tokens/" + issued.Token.ID, ""},
	} {
		status, raw := doRawRequest(t, check.method, base+check.path, "admin-token",
			"application/json", strings.NewReader(check.body))
		if status != http.StatusInternalServerError || raw.Code != CodeInternal {
			t.Fatalf("%s %s = %d/%d", check.method, check.path, status, raw.Code)
		}
	}
}
