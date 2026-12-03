package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"vfast/internal/model"
)

func TestNativePersonalRating(t *testing.T) {
	env := newNativeTestEnv(t)
	item := env.addItem(t, model.Item{ID: "rated-item", CommunityRating: 8})
	userDataURL := env.server.URL + "/api/v1/items/" + item.ID + "/user-data"
	movieURL := env.server.URL + "/api/v1/movies/" + item.ID

	nativeExpectCode(t, http.MethodPut, userDataURL, "application/json",
		[]byte(`{"rating":1.5,"is_favorite":true}`), CodeOK)
	for _, url := range []string{userDataURL, movieURL} {
		for _, payload := range []string{`{"rating":0.5}`, `{"rating":5.5}`, `{"rating":2.25}`, `{"rating":"2.5"}`} {
			nativeExpectCode(t, http.MethodPut, url, "application/json", []byte(payload), CodeInvalidParam)
		}
	}
	nativeExpectCode(t, http.MethodPut, userDataURL, "application/json",
		[]byte(`{"playback_position_ticks":1000}`), CodeOK)

	readMovie := func() model.UserData {
		t.Helper()
		body := nativeExpectCode(t, http.MethodGet, env.server.URL+"/api/v1/movies", "", nil, CodeOK)
		var page struct {
			Items []struct {
				CommunityRating float64        `json:"community_rating"`
				UserData        model.UserData `json:"user_data"`
			} `json:"items"`
		}
		if err := json.Unmarshal(body.Data, &page); err != nil {
			t.Fatal(err)
		}
		if len(page.Items) != 1 || page.Items[0].CommunityRating != 8 {
			t.Fatalf("unexpected movie listing: %s", body.Data)
		}
		return page.Items[0].UserData
	}
	first := readMovie()
	if first.Rating == nil || *first.Rating != 1.5 || !first.IsFavorite || first.PlaybackPositionTicks != 1000 {
		t.Fatalf("rating after position update = %+v", first)
	}
	for _, step := range []struct {
		payload string
		rating  float64
	}{
		{`{"rating":1}`, 1},
		{`{"rating":2.5}`, 2.5},
		{`{"rating":5}`, 5},
	} {
		nativeExpectCode(t, http.MethodPut, movieURL, "application/json", []byte(step.payload), CodeOK)
		updated := readMovie()
		if updated.Rating == nil || *updated.Rating != step.rating || !updated.IsFavorite {
			t.Fatalf("rating for %s = %+v", step.payload, updated)
		}
	}
	nativeExpectCode(t, http.MethodPut, userDataURL, "application/json", []byte(`{"rating":null}`), CodeOK)
	cleared := readMovie()
	if cleared.Rating != nil || !cleared.IsFavorite || cleared.PlaybackPositionTicks != 1000 {
		t.Fatalf("cleared rating = %+v", cleared)
	}
}

func TestNativeRecommendationPlaybackReport(t *testing.T) {
	env := newNativeTestEnv(t)
	seed := env.addItem(t, model.Item{ID: "recommendation-seed", LibraryID: "lib"})
	env.addItem(t, model.Item{ID: "recommendation-first", LibraryID: "lib2"})
	env.addItem(t, model.Item{ID: "recommendation-second", LibraryID: "lib2"})

	body := nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/items/"+seed.ID+"/similar?library_id=lib2", "", nil, CodeOK)
	var recommendations struct {
		Items []similarItemView `json:"items"`
	}
	if err := json.Unmarshal(body.Data, &recommendations); err != nil || len(recommendations.Items) != 2 {
		t.Fatalf("recommendations = %s, error = %v", body.Data, err)
	}
	recommendationID := recommendations.Items[0].Recommendation.ID
	for rank, result := range recommendations.Items {
		context := result.Recommendation
		if context.ID == "" || context.ID != recommendationID || context.SourceItemID != seed.ID ||
			context.ItemID != result.Item.ID || context.Rank != rank+1 {
			t.Fatalf("recommendation context at rank %d = %+v", rank+1, context)
		}
	}
	recommendation := recommendations.Items[0].Recommendation
	report := map[string]any{
		"event": "start", "play_session_id": "recommended-session",
		"item_id": recommendation.ItemID, "recommendation": recommendation,
	}
	url := env.server.URL + "/api/v1/playback/report"
	_, envelope := nativeJSONDo(t, http.MethodPost, url, report)
	if envelope.Code != CodeOK {
		t.Fatalf("recommended start = %+v", envelope)
	}

	report["event"] = "progress"
	_, envelope = nativeJSONDo(t, http.MethodPost, url, report)
	if envelope.Code != CodeInvalidParam {
		t.Fatalf("recommendation on progress = %+v", envelope)
	}
	report["event"] = "start"
	report["item_id"] = recommendations.Items[1].Item.ID
	_, envelope = nativeJSONDo(t, http.MethodPost, url, report)
	if envelope.Code != CodeInvalidParam {
		t.Fatalf("mismatched recommendation = %+v", envelope)
	}
	report["item_id"] = recommendation.ItemID
	recommendation.Rank = 0
	report["recommendation"] = recommendation
	_, envelope = nativeJSONDo(t, http.MethodPost, url, report)
	if envelope.Code != CodeInvalidParam {
		t.Fatalf("invalid recommendation rank = %+v", envelope)
	}

	// Rate the recommended target and verify /api/v1/recommendations/attributions returns attribution + rating.
	userDataURL := env.server.URL + "/api/v1/items/" + recommendation.ItemID + "/user-data"
	nativeExpectCode(t, http.MethodPut, userDataURL, "application/json", []byte(`{"rating":4.5}`), CodeOK)

	attrBody := nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/recommendations/attributions?limit=1", "", nil, CodeOK)
	var attrResp struct {
		Items []nativeRecommendationAttributionView `json:"items"`
		Total int                                   `json:"total"`
	}
	if err := json.Unmarshal(attrBody.Data, &attrResp); err != nil {
		t.Fatal(err)
	}
	if attrResp.Total != 1 || len(attrResp.Items) != 1 ||
		attrResp.Items[0].RecommendationID != recommendationID ||
		attrResp.Items[0].SourceItemID != seed.ID ||
		attrResp.Items[0].Rating == nil || *attrResp.Items[0].Rating != 4.5 {
		t.Fatalf("attributions = %+v", attrResp)
	}

	nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/recommendations/attributions?limit=bad", "", nil, CodeInvalidParam)
	nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/recommendations/attributions?limit=201", "", nil, CodeOutOfRange)
	nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/recommendations/attributions?user_id=missing-user", "", nil, CodeInvalidParam)

	noUsers := newBareServer(nil, nil, env.srv.currentIndex(), 1)
	rec := httptest.NewRecorder()
	noUsers.handleNativeRecommendationAttributions(rec, httptest.NewRequest(http.MethodGet, "/api/v1/recommendations/attributions", nil))
	var nilEnv envelopeBody
	_ = json.Unmarshal(rec.Body.Bytes(), &nilEnv)
	if nilEnv.Code != CodeInternal {
		t.Fatalf("nil users attributions code = %d, want %d", nilEnv.Code, CodeInternal)
	}
}

func TestNativeRecommendationAttributions(t *testing.T) {
	env := newNativeTestEnv(t)
	seed := env.addItem(t, model.Item{ID: "attribution-seed", LibraryID: "lib"})
	target := env.addItem(t, model.Item{ID: "attribution-target", LibraryID: "lib2"})

	report := map[string]any{
		"event": "start", "play_session_id": "attribution-session", "item_id": target.ID,
		"recommendation": map[string]any{
			"id": "attribution-1", "source_item_id": seed.ID, "item_id": target.ID, "rank": 1,
		},
	}
	url := env.server.URL + "/api/v1/playback/report"
	if _, envelope := nativeJSONDo(t, http.MethodPost, url, report); envelope.Code != CodeOK {
		t.Fatalf("recommended start = %+v", envelope)
	}
	nativeExpectCode(t, http.MethodPut, env.server.URL+"/api/v1/items/"+target.ID+"/user-data",
		"application/json", []byte(`{"rating":3.5}`), CodeOK)

	body := nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/recommendations/attributions", "", nil, CodeOK)
	var payload struct {
		Items []struct {
			RecommendationID string         `json:"recommendation_id"`
			SourceItemID     string         `json:"source_item_id"`
			ItemID           string         `json:"item_id"`
			Rank             int            `json:"rank"`
			PlaySessionID    string         `json:"play_session_id"`
			At               int64          `json:"at"`
			Rating           *float64       `json:"rating"`
			UserData         model.UserData `json:"user_data"`
		} `json:"items"`
		Total int `json:"total"`
	}
	if err := json.Unmarshal(body.Data, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Total != 1 || len(payload.Items) != 1 {
		t.Fatalf("attributions = %s", body.Data)
	}
	first := payload.Items[0]
	if first.RecommendationID != "attribution-1" || first.SourceItemID != seed.ID ||
		first.ItemID != target.ID || first.Rank != 1 ||
		first.PlaySessionID != "attribution-session" || first.At <= 0 {
		t.Fatalf("attribution = %+v", first)
	}
	if first.Rating == nil || *first.Rating != 3.5 || first.UserData.ItemID != target.ID {
		t.Fatalf("attribution rating = %+v", first)
	}

	nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/recommendations/attributions?limit=0", "", nil, CodeOutOfRange)
	nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/recommendations/attributions?user_id=missing", "", nil, CodeInvalidParam)
}
