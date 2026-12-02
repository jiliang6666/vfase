package api

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"

	"vfast/internal/feature"
	"vfast/internal/featurestore"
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
