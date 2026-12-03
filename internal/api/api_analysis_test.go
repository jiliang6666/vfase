package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"vfast/internal/config"
	"vfast/internal/feature"
	"vfast/internal/featurestore"
	"vfast/internal/index"
	"vfast/internal/model"
)

func TestItemSimilarAndAnalysisStatus(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	addSecondItem(t, env)

	snapshot, err := env.store.LoadSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Items) != 2 {
		t.Fatalf("items = %d", len(snapshot.Items))
	}
	analysisStore, err := featurestore.Open(filepath.Join(filepath.Dir(env.root), "analysis.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := analysisStore.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	first := snapshot.Items[0]
	second := snapshot.Items[1]
	if err := analysisStore.Save(context.Background(), feature.Feature{
		ItemID:      first.ID,
		Fingerprint: first.Fingerprint,
		Version:     feature.Version,
		Visual:      []float32{1, 0, 0},
		Rhythm:      []float32{1, 0},
		Audio:       []float32{1, 0},
		FramePHash:  []uint64{0xffffffffffffffff, 0xaaaaaaaaaaaaaaaa},
		Status:      "ok",
	}); err != nil {
		t.Fatal(err)
	}
	if err := analysisStore.Save(context.Background(), feature.Feature{
		ItemID:      second.ID,
		Fingerprint: second.Fingerprint,
		Version:     feature.Version,
		Visual:      []float32{0, 1, 0},
		Rhythm:      []float32{0, 1},
		Audio:       []float32{0, 1},
		FramePHash:  []uint64{0x0f0f0f0f0f0f0f0f, 0xf0f0f0f0f0f0f0f0},
		Status:      "ok",
	}); err != nil {
		t.Fatal(err)
	}
	analysisStore.Close()
	if err := env.srv.ReloadIndex(context.Background()); err != nil {
		t.Fatal(err)
	}

	_, body := doRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/items/"+first.ID+"/similar?limit=10", "read-token", "")
	if body.Code != 0 {
		t.Fatalf("similar code = %d", body.Code)
	}
	var payload struct {
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
		Items []struct {
			Item struct {
				ID string `json:"id"`
			} `json:"item"`
			Score       float64 `json:"score"`
			VisualScore float64 `json:"visual_score"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body.Data, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Item.ID != first.ID || len(payload.Items) != 1 {
		t.Fatalf("similar payload = %+v", payload)
	}
	if payload.Items[0].Item.ID != second.ID || payload.Items[0].Score <= 0 {
		t.Fatalf("similar item = %+v", payload.Items[0])
	}

	_, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/analysis/status", "read-token", "")
	if body.Code != 0 {
		t.Fatalf("analysis status code = %d", body.Code)
	}
	var status struct {
		Enabled bool `json:"enabled"`
		Total   int  `json:"total"`
		OK      int  `json:"ok"`
	}
	if err := json.Unmarshal(body.Data, &status); err != nil {
		t.Fatal(err)
	}
	if !status.Enabled || status.Total != 2 || status.OK != 2 {
		t.Fatalf("analysis status = %+v", status)
	}

	_, body = doRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/items/"+first.ID+"/similar?limit=x", "read-token", "")
	if body.Code != CodeInvalidParam {
		t.Fatalf("bad limit = %d", body.Code)
	}
	_, body = doRequest(t, http.MethodGet,
		env.server.URL+"/api/v1/items/missing/similar", "read-token", "")
	if body.Code != CodeNotFound {
		t.Fatalf("missing item = %d", body.Code)
	}
}

func TestItemSimilarLibraryFilter(t *testing.T) {
	items := []model.Item{
		{ID: "query", LibraryID: "source", Tags: []string{"shared"}},
		{ID: "global-best", LibraryID: "source", Tags: []string{"shared"}},
		{ID: "target-item", LibraryID: "target"},
	}
	srv := newBareServer(nil, nil, index.Build(items, nil), 4)
	srv.cfg.Tokens.Read = "read-token"
	srv.librarySettings.Store(&librarySettings{effective: []config.Library{
		{ID: "source"}, {ID: "target"}, {ID: "empty"},
	}})
	server := httptest.NewServer(srv.Handler())
	t.Cleanup(server.Close)

	cases := []struct {
		name      string
		query     string
		candidate string
	}{
		{name: "unfiltered", candidate: "global-best"},
		{name: "empty parameter", query: "&library_id=", candidate: "global-best"},
		{name: "same library", query: "&library_id=source", candidate: "global-best"},
		{name: "different library", query: "&library_id=target", candidate: "target-item"},
		{name: "empty library", query: "&library_id=empty"},
	}
	path := server.URL + "/api/v1/items/query/similar?limit=1"
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			resp, body := doRequest(t, http.MethodGet, path+testCase.query, "read-token", "")
			if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
				t.Fatalf("status = %d, body = %+v", resp.StatusCode, body)
			}
			var payload struct {
				Item  itemView          `json:"item"`
				Items []similarItemView `json:"items"`
			}
			if err := json.Unmarshal(body.Data, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.Item.ID != "query" || payload.Item.LibraryID != "source" {
				t.Fatalf("unexpected query item: %+v", payload.Item)
			}
			if testCase.candidate == "" {
				if payload.Items == nil || len(payload.Items) != 0 {
					t.Fatalf("expected empty array, got %s", body.Data)
				}
			} else if len(payload.Items) != 1 || payload.Items[0].Item.ID != testCase.candidate {
				t.Fatalf("expected candidate %q, got %s", testCase.candidate, body.Data)
			}
		})
	}

	resp, body := doRequest(t, http.MethodGet, path+"&library_id=unknown", "read-token", "")
	if resp.StatusCode != http.StatusNotFound || body.Code != CodeLibraryNotFound {
		t.Fatalf("unknown library status = %d, code = %d", resp.StatusCode, body.Code)
	}
}
