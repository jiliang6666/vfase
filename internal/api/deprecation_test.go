package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestDeprecatedEndpointHeadersAndDocs(t *testing.T) {
	env := newTestEnv(t)

	cases := []struct {
		method    string
		path      string
		token     string
		body      string
		successor string
	}{
		{http.MethodGet, "/api/v1/items/missing/related", "read-token", "", "/api/v1/items/{id}/similar"},
		{http.MethodGet, "/api/v1/playback/statistics", "read-token", "", "/api/v1/stats/watch"},
		{http.MethodGet, "/api/v1/movies", "read-token", "", "/api/v1/items?type=Movie"},
		{http.MethodPut, "/api/v1/movies/missing", "admin-token", `{"played":true}`, "/api/v1/items/{id}/user-data"},
		{http.MethodGet, "/api/v1/overview", "read-token", "", "/api/v1/home"},
		{http.MethodGet, "/api/v1/changes?since=1", "read-token", "", "/api/v1/changes?after_revision=0"},
	}

	for _, tc := range cases {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			resp, _ := doRequest(t, tc.method, env.server.URL+tc.path, tc.token, tc.body)
			defer resp.Body.Close()
			if got := resp.Header.Get("Deprecation"); got != "true" {
				t.Fatalf("Deprecation header = %q, want %q", got, "true")
			}
			wantLink := "<" + tc.successor + `>; rel="successor-version"`
			if got := resp.Header.Get("Link"); !strings.Contains(got, wantLink) {
				t.Fatalf("Link header = %q, want substring %q", got, wantLink)
			}
		})
	}

	// Using after_revision (modern cursor) on /api/v1/changes must NOT emit Deprecation header.
	respModern, _ := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/changes?after_revision=0", "read-token", "")
	defer respModern.Body.Close()
	if got := respModern.Header.Get("Deprecation"); got != "" {
		t.Fatalf("modern /api/v1/changes?after_revision=0 emitted Deprecation=%q", got)
	}

	// Verify /api/v1/api-docs marks the 5 deprecated routes.
	docsResp, docsEnv := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/api-docs", "read-token", "")
	defer docsResp.Body.Close()
	if docsResp.StatusCode != http.StatusOK || docsEnv.Code != CodeOK {
		t.Fatalf("api-docs status=%d code=%d", docsResp.StatusCode, docsEnv.Code)
	}
	var docsPayload struct {
		Routes []apiRouteDoc `json:"routes"`
	}
	if err := json.Unmarshal(docsEnv.Data, &docsPayload); err != nil {
		t.Fatalf("unmarshal api-docs: %v", err)
	}
	foundDeprecated := map[string]apiRouteDoc{}
	for _, r := range docsPayload.Routes {
		if r.Deprecated {
			foundDeprecated[r.Method+" "+r.Path] = r
		}
	}
	for key, want := range deprecatedNativeRoutes {
		got, ok := foundDeprecated[key]
		if !ok {
			t.Fatalf("api-docs missing deprecated=true for %s", key)
		}
		if got.Successor != want.Successor || got.DeprecationNote == "" {
			t.Fatalf("api-docs %s = %+v, want successor %q", key, got, want.Successor)
		}
	}

	// Verify /api/v1/openapi.json marks deprecated:true and x-vfast-successor.
	oaResp, err := http.Get(env.server.URL + "/api/v1/openapi.json?api_key=read-token")
	if err != nil {
		t.Fatalf("get openapi: %v", err)
	}
	defer oaResp.Body.Close()
	var oa struct {
		Paths map[string]map[string]map[string]any `json:"paths"`
	}
	if err := json.NewDecoder(oaResp.Body).Decode(&oa); err != nil {
		t.Fatalf("decode openapi: %v", err)
	}
	for key, want := range deprecatedNativeRoutes {
		parts := strings.SplitN(key, " ", 2)
		op := oa.Paths[parts[1]][strings.ToLower(parts[0])]
		if op == nil {
			t.Fatalf("openapi missing %s", key)
		}
		if dep, _ := op["deprecated"].(bool); !dep {
			t.Fatalf("openapi %s deprecated != true: %+v", key, op)
		}
		if succ, _ := op["x-vfast-successor"].(string); succ != want.Successor {
			t.Fatalf("openapi %s x-vfast-successor = %q, want %q", key, succ, want.Successor)
		}
	}
}
