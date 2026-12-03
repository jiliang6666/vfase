package api

import (
	"net/http"
	"testing"
)

func TestDashboardStoreFailures(t *testing.T) {
	env := newTestEnv(t)
	if err := env.srv.users.Close(); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/v1/users", "/api/v1/movies"} {
		resp, body := doRequest(t, http.MethodGet, env.server.URL+path, "read-token", "")
		if resp.StatusCode != http.StatusInternalServerError || body.Code != CodeInternal {
			t.Fatalf("%s = %d/%d", path, resp.StatusCode, body.Code)
		}
	}
}
