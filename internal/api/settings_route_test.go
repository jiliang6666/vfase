package api

import (
	"net/http"
	"testing"
)

func TestSettingsRouteMethods(t *testing.T) {
	env := newTestEnv(t)
	response, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/settings", "admin-token", "")
	if response.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("GET settings = %d/%d", response.StatusCode, body.Code)
	}
	response, body = doRequest(t, http.MethodPut, env.server.URL+"/api/v1/settings", "read-token", "{}")
	if response.StatusCode != http.StatusForbidden || body.Code != CodeForbidden {
		t.Fatalf("PUT settings with read token = %d/%d", response.StatusCode, body.Code)
	}
	response, body = doRequest(t, http.MethodPut, env.server.URL+"/api/v1/settings", "admin-token", "{")
	if response.StatusCode != http.StatusBadRequest || body.Code != CodeInvalidBody {
		t.Fatalf("PUT invalid settings = %d/%d", response.StatusCode, body.Code)
	}
	response, body = doRequest(t, http.MethodDelete, env.server.URL+"/api/v1/settings", "admin-token", "")
	if response.StatusCode != http.StatusMethodNotAllowed || body.Code != CodeMethodNotAllowed {
		t.Fatalf("DELETE settings = %d/%d", response.StatusCode, body.Code)
	}
}
