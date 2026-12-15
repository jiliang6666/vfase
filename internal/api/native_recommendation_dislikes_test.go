package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"vfast/internal/model"
)

func TestNativeRecommendationDislikesAPIAndFiltering(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{
		ID: "seed-1", Name: "Seed Movie",
		Tags: []string{"drama", "classic"}, Genres: []string{"Action"},
		People:          []model.ItemPerson{{PersonID: "p1", Name: "Alice", Role: "Actor"}},
		CommunityRating: 9.0,
	})
	env.addItem(t, model.Item{
		ID: "cand-1", Name: "Candidate One",
		Tags: []string{"drama", "classic"}, Genres: []string{"Action"},
		People:          []model.ItemPerson{{PersonID: "p1", Name: "Alice", Role: "Actor"}},
		CommunityRating: 9.0,
	})
	env.addItem(t, model.Item{
		ID: "cand-2", Name: "Candidate Two",
		Tags: []string{"drama", "classic", "slow"}, Genres: []string{"Action"},
		People:          []model.ItemPerson{{PersonID: "p2", Name: "Bob", Role: "Actor"}},
		CommunityRating: 8.6,
	})
	env.addItem(t, model.Item{
		ID: "cand-3", Name: "Candidate Three",
		Tags: []string{"drama", "classic"}, Genres: []string{"Action"},
		People:          []model.ItemPerson{{PersonID: "p3", Name: "Carol", Role: "Actor"}},
		CommunityRating: 8.4,
	})

	// Mark seed-1 as watched & favorite & rated 5; mark cand-1 watched & rated 4.5 for rewatch.
	nativeExpectCode(t, http.MethodPut, env.server.URL+"/api/v1/items/seed-1/user-data",
		"application/json", []byte(`{"played":true,"is_favorite":true,"rating":5}`), CodeOK)
	nativeExpectCode(t, http.MethodPut, env.server.URL+"/api/v1/items/cand-1/user-data",
		"application/json", []byte(`{"played":true,"is_favorite":false,"rating":4.5}`), CodeOK)

	// 1. Auth check via real Handler() with read token (cannot POST dislikes).
	env.srv.cfg.Tokens.Read = "read-tok"
	env.srv.cfg.Tokens.Admin = "admin-tok"
	authServer := httptest.NewServer(env.srv.Handler())
	defer authServer.Close()
	req, err := http.NewRequest(http.MethodPost, authServer.URL+"/api/v1/recommendations/dislikes",
		bytes.NewReader([]byte(`{"target_type":"item","target_key":"cand-1"}`)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer read-tok")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for read token, got %d", resp.StatusCode)
	}

	// 2. Invalid content-type, body, target_type, target_key, action, weight out of range, missing user.
	nativeExpectCode(t, http.MethodPost, env.server.URL+"/api/v1/recommendations/dislikes",
		"text/plain", []byte(`{}`), CodeUnsupportedMedia)
	nativeExpectCode(t, http.MethodPost, env.server.URL+"/api/v1/recommendations/dislikes",
		"application/json", []byte(`{bad json`), CodeInvalidBody)
	nativeExpectCode(t, http.MethodPost, env.server.URL+"/api/v1/recommendations/dislikes",
		"application/json", []byte(`{"target_type":"item","target_key":"cand-1"}{}`), CodeInvalidBody)
	nativeExpectCode(t, http.MethodPost, env.server.URL+"/api/v1/recommendations/dislikes",
		"application/json", []byte(`{"target_type":"studio","target_key":"S1"}`), CodeInvalidParam)
	nativeExpectCode(t, http.MethodPost, env.server.URL+"/api/v1/recommendations/dislikes",
		"application/json", []byte(`{"target_type":"item","target_key":"  "}`), CodeInvalidParam)
	nativeExpectCode(t, http.MethodPost, env.server.URL+"/api/v1/recommendations/dislikes",
		"application/json", []byte(`{"target_type":"tag","target_key":"slow","action":"bogus"}`), CodeInvalidParam)
	nativeExpectCode(t, http.MethodPost, env.server.URL+"/api/v1/recommendations/dislikes",
		"application/json", []byte(`{"target_type":"tag","target_key":"slow","action":"downweight","weight":1.2}`), CodeOutOfRange)
	nativeExpectCode(t, http.MethodPost, env.server.URL+"/api/v1/recommendations/dislikes",
		"application/json", []byte(`{"user_id":"missing-user","target_type":"item","target_key":"cand-1"}`), CodeInvalidParam)
	nativeExpectCode(t, http.MethodGet, env.server.URL+"/api/v1/recommendations/dislikes?target_type=invalid",
		"", nil, CodeInvalidParam)
	nativeExpectCode(t, http.MethodGet, env.server.URL+"/api/v1/recommendations/dislikes?user_id=missing-user",
		"", nil, CodeInvalidParam)

	// 3. Hide cand-1 (item) -> auto-fills label & excludes from rewatch mode.
	createdEnv := nativeExpectCode(t, http.MethodPost, env.server.URL+"/api/v1/recommendations/dislikes",
		"application/json", []byte(`{"target_type":"item","target_key":"cand-1"}`), CodeOK)
	var created struct {
		Item struct {
			ID          string  `json:"id"`
			TargetLabel string  `json:"target_label"`
			Action      string  `json:"action"`
			Weight      float64 `json:"weight"`
		} `json:"item"`
	}
	if err := json.Unmarshal(createdEnv.Data, &created); err != nil {
		t.Fatalf("decode created dislike: %v", err)
	}
	if created.Item.ID == "" || created.Item.TargetLabel != "Candidate One" || created.Item.Action != "hide" {
		t.Fatalf("unexpected created item dislike: %+v", created.Item)
	}

	rewatchEnv := nativeExpectCode(t, http.MethodGet, env.server.URL+"/api/v1/recommendations?mode=rewatch", "", nil, CodeOK)
	var rewatchResp nativeRecommendationView
	if err := json.Unmarshal(rewatchEnv.Data, &rewatchResp); err != nil {
		t.Fatalf("decode rewatch: %v", err)
	}
	for _, entry := range rewatchResp.Items {
		if entry.Item.ID == "cand-1" {
			t.Fatal("hidden item cand-1 should be excluded from rewatch")
		}
	}

	// 4. Downweight tag "slow" & person "Bob" & genre "Horror" hide/downweight branches.
	nativeExpectCode(t, http.MethodPost, env.server.URL+"/api/v1/recommendations/dislikes",
		"application/json", []byte(`{"target_type":"tag","target_key":"slow","target_label":"慢节奏"}`), CodeOK)
	personEnv := nativeExpectCode(t, http.MethodPost, env.server.URL+"/api/v1/recommendations/dislikes",
		"application/json", []byte(`{"target_type":"person","target_key":"Bob","action":"downweight","weight":0.4}`), CodeOK)
	var personCreated struct {
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
	}
	_ = json.Unmarshal(personEnv.Data, &personCreated)
	genreEnv := nativeExpectCode(t, http.MethodPost, env.server.URL+"/api/v1/recommendations/dislikes",
		"application/json", []byte(`{"target_type":"genre","target_key":"Horror","action":"hide"}`), CodeOK)
	var genreCreated struct {
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
	}
	_ = json.Unmarshal(genreEnv.Data, &genreCreated)

	dailyEnv := nativeExpectCode(t, http.MethodGet, env.server.URL+"/api/v1/recommendations?mode=daily", "", nil, CodeOK)
	var dailyResp nativeRecommendationView
	if err := json.Unmarshal(dailyEnv.Data, &dailyResp); err != nil {
		t.Fatalf("decode daily: %v", err)
	}
	if len(dailyResp.Items) != 2 {
		t.Fatalf("expected 2 daily items, got %d", len(dailyResp.Items))
	}
	if dailyResp.Items[0].Item.ID != "cand-3" {
		t.Fatalf("expected non-downweighted cand-3 ahead of cand-2 in daily, got %s", dailyResp.Items[0].Item.ID)
	}

	// Also verify /similar respects hidden cand-1 and downweighted cand-2.
	simEnv := nativeExpectCode(t, http.MethodGet, env.server.URL+"/api/v1/items/seed-1/similar?limit=10", "", nil, CodeOK)
	var simResp similarPayload
	if err := json.Unmarshal(simEnv.Data, &simResp); err != nil {
		t.Fatalf("decode similar: %v", err)
	}
	for _, entry := range simResp.Items {
		if entry.Item.ID == "cand-1" {
			t.Fatal("hidden item cand-1 should be excluded from /similar")
		}
	}
	if len(simResp.Items) >= 2 && simResp.Items[0].Item.ID != "cand-3" {
		t.Fatalf("expected cand-3 ahead of downweighted cand-2 in /similar, got %s", simResp.Items[0].Item.ID)
	}

	// 5. List dislikes.
	listEnv := nativeExpectCode(t, http.MethodGet, env.server.URL+"/api/v1/recommendations/dislikes", "", nil, CodeOK)
	var listResp struct {
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal(listEnv.Data, &listResp); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listResp.Items) != 4 {
		t.Fatalf("expected 4 dislikes, got %d", len(listResp.Items))
	}
	// Cleanup extra rules.
	nativeExpectCode(t, http.MethodDelete, env.server.URL+"/api/v1/recommendations/dislikes/"+personCreated.Item.ID, "", nil, CodeOK)
	nativeExpectCode(t, http.MethodDelete, env.server.URL+"/api/v1/recommendations/dislikes/"+genreCreated.Item.ID, "", nil, CodeOK)

	// 6. Delete (undo) cand-1 hide -> rewatch includes cand-1 again.
	nativeExpectCode(t, http.MethodDelete, env.server.URL+"/api/v1/recommendations/dislikes/"+created.Item.ID, "", nil, CodeOK)
	nativeExpectCode(t, http.MethodDelete, env.server.URL+"/api/v1/recommendations/dislikes/"+created.Item.ID, "", nil, CodeNotFound)

	rewatchAfterEnv := nativeExpectCode(t, http.MethodGet, env.server.URL+"/api/v1/recommendations?mode=rewatch", "", nil, CodeOK)
	var rewatchAfter nativeRecommendationView
	if err := json.Unmarshal(rewatchAfterEnv.Data, &rewatchAfter); err != nil {
		t.Fatalf("decode rewatch after undo: %v", err)
	}
	foundCand1 := false
	for _, entry := range rewatchAfter.Items {
		if entry.Item.ID == "cand-1" {
			foundCand1 = true
			break
		}
	}
	if !foundCand1 {
		t.Fatal("expected cand-1 back in rewatch after undoing dislike")
	}
}
