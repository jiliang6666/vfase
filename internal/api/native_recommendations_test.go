package api

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/userstore"
)

type similarPayload struct {
	Items []similarItemView `json:"items"`
}

func similarItems(t *testing.T, env *nativeTestEnv, query string) similarPayload {
	t.Helper()
	body := nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/items/rating-seed/similar?"+query, "", nil, CodeOK)
	var payload similarPayload
	if err := json.Unmarshal(body.Data, &payload); err != nil {
		t.Fatal(err)
	}
	return payload
}

func similarOrder(payload similarPayload) []string {
	ids := make([]string, 0, len(payload.Items))
	for _, item := range payload.Items {
		ids = append(ids, item.Item.ID)
	}
	return ids
}

func TestSimilarityWeightOverridesUseIndependentChannels(t *testing.T) {
	tests := []struct {
		name         string
		rating       string
		feedback     string
		wantRating   float64
		wantFeedback float64
		wantCode     int
	}{
		{name: "same value", rating: "0.5", feedback: "0.5", wantRating: 0.5, wantFeedback: 0.5, wantCode: CodeOK},
		{name: "different values", rating: "0.2", feedback: "0.7", wantRating: 0.2, wantFeedback: 0.7, wantCode: CodeOK},
		{name: "rating invalid", rating: "abc", feedback: "0.4", wantRating: 0, wantFeedback: 0, wantCode: CodeInvalidParam},
		{name: "feedback out of range", rating: "0.3", feedback: "1.2", wantRating: 0.3, wantFeedback: 0, wantCode: CodeOutOfRange},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			weights := index.DefaultSimilarityWeights()
			query := url.Values{}
			if test.rating != "" {
				query.Set("rating_weight", test.rating)
			}
			if test.feedback != "" {
				query.Set("feedback_weight", test.feedback)
			}
			if code := applySimilarityWeightOverrides(query, &weights); code != test.wantCode {
				t.Fatalf("code = %d, want %d", code, test.wantCode)
			}
			if weights.Rating != test.wantRating || weights.Feedback != test.wantFeedback {
				t.Fatalf("weights = rating:%v feedback:%v, want rating:%v feedback:%v",
					weights.Rating, weights.Feedback, test.wantRating, test.wantFeedback)
			}
		})
	}
}

func TestSimilarRatingChannelAndFilter(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "rating-seed", Tags: []string{"shared"}})
	env.addItem(t, model.Item{ID: "rating-high", Tags: []string{"shared"}})
	env.addItem(t, model.Item{ID: "rating-low", Tags: []string{"shared"}})
	env.addItem(t, model.Item{ID: "rating-unrated", Tags: []string{"shared"}})
	base := env.server.URL + "/api/v1/items/"
	nativeExpectCode(t, http.MethodPut, base+"rating-high/user-data", "application/json",
		[]byte(`{"rating":5}`), CodeOK)
	nativeExpectCode(t, http.MethodPut, base+"rating-low/user-data", "application/json",
		[]byte(`{"rating":1}`), CodeOK)

	unweighted := similarItems(t, env, "limit=10&track=false")
	for _, item := range unweighted.Items {
		if item.Item.ID == "rating-seed" {
			t.Fatalf("seed must not be a candidate: %+v", similarOrder(unweighted))
		}
	}

	weighted := similarItems(t, env, "limit=10&track=false&rating_weight=0.6")
	order := similarOrder(weighted)
	position := make(map[string]int, len(order))
	for index, id := range order {
		position[id] = index
	}
	if position["rating-high"] >= position["rating-unrated"] || position["rating-unrated"] >= position["rating-low"] {
		t.Fatalf("rating order = %v, want high > unrated > low", order)
	}
	scores := make(map[string]float64, len(weighted.Items))
	for _, item := range weighted.Items {
		scores[item.Item.ID] = item.RatingScore
	}
	if scores["rating-high"] != 1 || scores["rating-unrated"] != 0.5 || scores["rating-low"] != 0 {
		t.Fatalf("rating scores = %v", scores)
	}
	zeroWeight := similarOrder(similarItems(t, env, "limit=10&track=false&rating_weight=0"))
	if len(zeroWeight) != len(order) {
		t.Fatalf("zero weight result = %v", zeroWeight)
	}

	filtered := similarOrder(similarItems(t, env, "limit=10&track=false&min_rating=4"))
	if len(filtered) != 1 || filtered[0] != "rating-high" {
		t.Fatalf("min_rating result = %v", filtered)
	}
	exact := similarOrder(similarItems(t, env, "limit=10&track=false&rating=1"))
	if len(exact) != 1 || exact[0] != "rating-low" {
		t.Fatalf("exact rating result = %v", exact)
	}
	rangeFilter := similarOrder(similarItems(t, env, "limit=10&track=false&min_rating=4.5&max_rating=5"))
	if len(rangeFilter) != 1 || rangeFilter[0] != "rating-high" {
		t.Fatalf("range rating result = %v", rangeFilter)
	}

	for query, want := range map[string]int{
		"limit=10&track=false&rating_weight=abc":         CodeInvalidParam,
		"limit=10&track=false&rating_weight=1.5":         CodeOutOfRange,
		"limit=10&track=false&feedback_weight=-0.1":      CodeOutOfRange,
		"limit=10&track=false&rating=2.25":               CodeInvalidParam,
		"limit=10&track=false&min_rating=5&max_rating=4": CodeInvalidParam,
		"limit=10&track=false&user_id=missing-user":      CodeInvalidParam,
	} {
		nativeExpectCode(t, http.MethodGet,
			env.server.URL+"/api/v1/items/rating-seed/similar?"+query, "", nil, want)
	}
}

func TestMovieRatingFilterAndSort(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "movie-high"})
	env.addItem(t, model.Item{ID: "movie-low"})
	env.addItem(t, model.Item{ID: "movie-unrated"})
	base := env.server.URL + "/api/v1/items/"
	nativeExpectCode(t, http.MethodPut, base+"movie-high/user-data", "application/json",
		[]byte(`{"rating":5}`), CodeOK)
	nativeExpectCode(t, http.MethodPut, base+"movie-low/user-data", "application/json",
		[]byte(`{"rating":1}`), CodeOK)

	movieIDs := func(query string) []string {
		t.Helper()
		body := nativeExpectCode(t, http.MethodGet, env.server.URL+"/api/v1/movies?"+query, "", nil, CodeOK)
		var page struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}
		if err := json.Unmarshal(body.Data, &page); err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			ids = append(ids, item.ID)
		}
		return ids
	}
	if ids := movieIDs("rating=5"); len(ids) != 1 || ids[0] != "movie-high" {
		t.Fatalf("rating=5 result = %v", ids)
	}
	if ids := movieIDs("min_rating=1&max_rating=4.5"); len(ids) != 1 || ids[0] != "movie-low" {
		t.Fatalf("rating range result = %v", ids)
	}
	if ids := movieIDs("sort=rating&order=desc"); len(ids) != 3 || ids[0] != "movie-high" || ids[2] != "movie-unrated" {
		t.Fatalf("sort=rating result = %v", ids)
	}
	for query, want := range map[string]int{
		"rating=2.25":               CodeInvalidParam,
		"rating=6":                  CodeInvalidParam,
		"min_rating=5&max_rating=4": CodeInvalidParam,
	} {
		nativeExpectCode(t, http.MethodGet, env.server.URL+"/api/v1/movies?"+query, "", nil, want)
	}
}

func TestRecommendationFeedbackRebuildAndChannel(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "feedback-seed", Tags: []string{"shared"}})
	env.addItem(t, model.Item{ID: "feedback-clicked", Tags: []string{"shared"}})
	env.addItem(t, model.Item{ID: "feedback-shown", Tags: []string{"shared"}})

	first := similarItemsWithSeed(t, env, "feedback-seed", "limit=10")
	if len(first.Items) != 2 {
		t.Fatalf("first similar = %+v", similarOrder(first))
	}
	similarItemsWithSeed(t, env, "feedback-seed", "limit=10")

	feedbackURL := env.server.URL + "/api/v1/recommendations/feedback"
	nativeExpectCode(t, http.MethodGet, feedbackURL+"?limit=0", "", nil, CodeOutOfRange)
	empty := nativeExpectCode(t, http.MethodGet, feedbackURL, "", nil, CodeOK)
	var emptySnapshot struct {
		Items []struct {
			ItemID string `json:"item_id"`
		} `json:"items"`
	}
	if err := json.Unmarshal(empty.Data, &emptySnapshot); err != nil {
		t.Fatal(err)
	}
	if len(emptySnapshot.Items) != 0 {
		t.Fatalf("feedback before rebuild = %s", empty.Data)
	}

	clicked := first.Items[0]
	record := map[string]any{
		"event": "start", "play_session_id": "feedback-session", "item_id": clicked.Item.ID,
		"recommendation": clicked.Recommendation,
	}
	if _, envelope := nativeJSONDo(t, http.MethodPost,
		env.server.URL+"/api/v1/playback/report", record); envelope.Code != CodeOK {
		t.Fatalf("feedback start = %+v", envelope)
	}

	rebuilt := nativeExpectCode(t, http.MethodPost,
		env.server.URL+"/api/v1/recommendations/feedback/rebuild", "", nil, CodeOK)
	var snapshot struct {
		Items []struct {
			ItemID      string  `json:"item_id"`
			Impressions int64   `json:"impressions"`
			Clicks      int64   `json:"clicks"`
			Score       float64 `json:"score"`
		} `json:"items"`
		Seeds []struct {
			SourceItemID string  `json:"source_item_id"`
			Impressions  int64   `json:"impressions"`
			Clicks       int64   `json:"clicks"`
			CTR          float64 `json:"ctr"`
		} `json:"seeds"`
		GeneratedAt int64 `json:"generated_at"`
	}
	if err := json.Unmarshal(rebuilt.Data, &snapshot); err != nil {
		t.Fatal(err)
	}
	if snapshot.GeneratedAt <= 0 || len(snapshot.Seeds) != 1 || len(snapshot.Items) != 2 {
		t.Fatalf("rebuilt snapshot = %s", rebuilt.Data)
	}
	// 两次 similar 调用各返回 2 个候选，因此每个候选与种子各累计 4 次曝光。
	if snapshot.Seeds[0].SourceItemID != "feedback-seed" || snapshot.Seeds[0].Impressions != 4 ||
		snapshot.Seeds[0].Clicks != 1 || math.Abs(snapshot.Seeds[0].CTR-1.0/3.0) > 1e-9 {
		t.Fatalf("seed stats = %+v", snapshot.Seeds[0])
	}
	var clickedScore float64
	for _, item := range snapshot.Items {
		if item.ItemID == clicked.Item.ID {
			clickedScore = item.Score
			if item.Impressions != 2 || item.Clicks != 1 {
				t.Fatalf("clicked stats = %+v", item)
			}
		}
	}
	if math.Abs(clickedScore-0.5) > 1e-9 {
		t.Fatalf("clicked score = %v", clickedScore)
	}

	read := nativeExpectCode(t, http.MethodGet, feedbackURL+"?limit=10", "", nil, CodeOK)
	if !strings.Contains(string(read.Data), `"generated_at":`) {
		t.Fatalf("feedback read = %s", read.Data)
	}

	weighted := similarItemsWithSeed(t, env, "feedback-seed", "limit=10&track=false&feedback_weight=1")
	if len(weighted.Items) != 2 || weighted.Items[0].Item.ID != clicked.Item.ID {
		t.Fatalf("feedback channel order = %v", similarOrder(weighted))
	}
	if weighted.Items[0].FeedbackScore <= weighted.Items[1].FeedbackScore {
		t.Fatalf("feedback scores = %+v", weighted.Items)
	}
}

func similarItemsWithSeed(t *testing.T, env *nativeTestEnv, seed, query string) similarPayload {
	t.Helper()
	body := nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/items/"+seed+"/similar?"+query, "", nil, CodeOK)
	var payload similarPayload
	if err := json.Unmarshal(body.Data, &payload); err != nil {
		t.Fatal(err)
	}
	return payload
}

type recommendationPayload struct {
	UserID    string `json:"user_id"`
	Mode      string `json:"mode"`
	SeedCount int    `json:"seed_count"`
	Total     int    `json:"total"`
	Offset    int    `json:"offset"`
	Seeds     []struct {
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
		Rating *float64 `json:"rating"`
		Weight float64  `json:"weight"`
		Source string   `json:"source"`
	} `json:"seeds"`
	Items []struct {
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
		Recommendation *model.Recommendation `json:"recommendation"`
		Score          float64               `json:"score"`
		RatingScore    float64               `json:"rating_score"`
		FeedbackScore  float64               `json:"feedback_score"`
		SeedMatches    int                   `json:"seed_matches"`
		Reasons        []string              `json:"reasons"`
	} `json:"items"`
	NextCursor string `json:"next_cursor"`
}

func recommendationItems(t *testing.T, env *nativeTestEnv, query string) recommendationPayload {
	t.Helper()
	body := nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/recommendations?"+query, "", nil, CodeOK)
	var payload recommendationPayload
	if err := json.Unmarshal(body.Data, &payload); err != nil {
		t.Fatal(err)
	}
	return payload
}

func recommendationOrder(payload recommendationPayload) []string {
	ids := make([]string, 0, len(payload.Items))
	for _, item := range payload.Items {
		ids = append(ids, item.Item.ID)
	}
	return ids
}

func markPlayed(t *testing.T, env *nativeTestEnv, id string, payload string) {
	t.Helper()
	nativeExpectCode(t, http.MethodPut, env.server.URL+"/api/v1/items/"+id+"/user-data",
		"application/json", []byte(payload), CodeOK)
}

func TestNativeRecommendationsUseWatchedHistory(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "watched-a", Tags: []string{"night"}, Genres: []string{"Drama"}})
	env.addItem(t, model.Item{ID: "watched-b", Tags: []string{"night"}, Genres: []string{"Drama"}})
	env.addItem(t, model.Item{ID: "candidate", Tags: []string{"night"}, Genres: []string{"Drama"}})
	env.addItem(t, model.Item{ID: "other", Tags: []string{"day"}, Genres: []string{"Comedy"}})
	markPlayed(t, env, "watched-a", `{"played":true,"rating":5}`)
	markPlayed(t, env, "watched-b", `{"played":true}`)

	payload := recommendationItems(t, env, "limit=10&track=false")
	if payload.SeedCount != 2 || len(payload.Seeds) != 2 {
		t.Fatalf("seeds = %d (%+v)", payload.SeedCount, payload.Seeds)
	}
	if payload.Seeds[0].Item.ID != "watched-a" || payload.Seeds[0].Weight != 0.6 {
		t.Fatalf("seed order = %+v", payload.Seeds)
	}
	if payload.Seeds[0].Source != "watched" {
		t.Fatalf("seed source = %+v", payload.Seeds[0])
	}
	order := recommendationOrder(payload)
	if len(order) != 2 {
		t.Fatalf("order = %v, want 2 candidates", order)
	}
	if order[0] != "candidate" {
		t.Fatalf("order = %v, want candidate first", order)
	}
	for _, id := range order {
		if id == "watched-a" || id == "watched-b" {
			t.Fatalf("watched item must not be recommended: %v", order)
		}
	}
	first := payload.Items[0]
	if first.Recommendation.ItemID != first.Item.ID || first.Recommendation.Rank != 1 {
		t.Fatalf("recommendation = %+v", first.Recommendation)
	}
	if first.Recommendation.SourceItemID != "watched-a" && first.Recommendation.SourceItemID != "watched-b" {
		t.Fatalf("source item = %q", first.Recommendation.SourceItemID)
	}
	if first.SeedMatches != 2 {
		t.Fatalf("seed matches = %d, want 2", first.SeedMatches)
	}
	if len(first.Reasons) == 0 {
		t.Fatalf("reasons = %v", first.Reasons)
	}
}

func TestNativeRecommendationsUseFavoritesAsSeeds(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "favorite", Tags: []string{"night"}})
	env.addItem(t, model.Item{ID: "candidate", Tags: []string{"night"}})
	markPlayed(t, env, "favorite", `{"is_favorite":true}`)

	payload := recommendationItems(t, env, "limit=10&track=false")
	if payload.SeedCount != 1 || payload.Seeds[0].Source != "favorite" {
		t.Fatalf("seeds = %+v", payload.Seeds)
	}
	if payload.Seeds[0].Weight != 1 {
		t.Fatalf("favorite weight = %v", payload.Seeds[0].Weight)
	}
	order := recommendationOrder(payload)
	if len(order) != 1 || order[0] != "candidate" {
		t.Fatalf("order = %v", order)
	}
}

func TestNativeRecommendationsExcludeWatchedItems(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "watched-a", Tags: []string{"night"}})
	env.addItem(t, model.Item{ID: "started", Tags: []string{"night"}})
	env.addItem(t, model.Item{ID: "fresh", Tags: []string{"night"}})
	markPlayed(t, env, "watched-a", `{"played":true}`)
	markPlayed(t, env, "started", `{"playback_position_ticks":1000}`)

	order := recommendationOrder(recommendationItems(t, env, "limit=10&track=false"))
	for _, id := range order {
		if id == "started" || id == "watched-a" {
			t.Fatalf("watched item must be excluded: %v", order)
		}
	}
	if len(order) != 1 || order[0] != "fresh" {
		t.Fatalf("order = %v, want only fresh", order)
	}
	included := recommendationOrder(recommendationItems(t, env, "limit=10&track=false&include_watched=true"))
	if len(included) != 2 {
		t.Fatalf("include_watched order = %v", included)
	}
}

func TestNativeRecommendationsPaginate(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "watched-a", Tags: []string{"night"}})
	for _, id := range []string{"c1", "c2", "c3"} {
		env.addItem(t, model.Item{ID: id, Tags: []string{"night"}})
	}
	markPlayed(t, env, "watched-a", `{"played":true}`)

	first := recommendationItems(t, env, "limit=2&track=false")
	if len(first.Items) != 2 || first.NextCursor == "" {
		t.Fatalf("first page = %+v", first)
	}
	second := recommendationItems(t, env, "limit=2&track=false&cursor="+first.NextCursor)
	if len(second.Items) != 1 || second.NextCursor != "" {
		t.Fatalf("second page = %+v", second)
	}
	seen := map[string]bool{}
	for _, id := range append(recommendationOrder(first), recommendationOrder(second)...) {
		if seen[id] {
			t.Fatalf("duplicate across pages: %s", id)
		}
		seen[id] = true
	}
	if len(seen) != 3 {
		t.Fatalf("paged ids = %v", seen)
	}
	nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/recommendations?limit=2&cursor=broken", "", nil, CodeInvalidCursor)
}

func TestNativeRecommendationsWithoutWatchedItems(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "fresh", Tags: []string{"night"}})
	payload := recommendationItems(t, env, "limit=10&track=false")
	if payload.SeedCount != 0 || len(payload.Items) != 0 {
		t.Fatalf("payload = %+v", payload)
	}
}

func TestNativeRecommendationsParameterErrors(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "watched-a", Tags: []string{"night"}})
	markPlayed(t, env, "watched-a", `{"played":true}`)

	for query, want := range map[string]int{
		"limit=abc":              CodeInvalidParam,
		"limit=0":                CodeOutOfRange,
		"limit=201":              CodeOutOfRange,
		"seed_limit=abc":         CodeInvalidParam,
		"seed_limit=0":           CodeOutOfRange,
		"user_id=missing-user":   CodeInvalidParam,
		"library_id=missing-lib": CodeLibraryNotFound,
		"include_watched=maybe":  CodeInvalidParam,
	} {
		nativeExpectCode(t, http.MethodGet,
			env.server.URL+"/api/v1/recommendations?"+query, "", nil, want)
	}
}

func TestNativeItemRecommendations(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "seed", Tags: []string{"night"}, Genres: []string{"Drama"}})
	env.addItem(t, model.Item{ID: "similar", Tags: []string{"night"}, Genres: []string{"Drama"}})
	env.addItem(t, model.Item{ID: "other", Tags: []string{"day"}, Genres: []string{"Comedy"}})
	markPlayed(t, env, "similar", `{"played":true}`)

	body := nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/items/seed/recommendations?limit=10&track=false", "", nil, CodeOK)
	var payload struct {
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
		Items []struct {
			Item struct {
				ID string `json:"id"`
			} `json:"item"`
			Recommendation model.Recommendation `json:"recommendation"`
		} `json:"items"`
		NextCursor string `json:"next_cursor"`
	}
	if err := json.Unmarshal(body.Data, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Item.ID != "seed" {
		t.Fatalf("item = %+v", payload.Item)
	}
	if len(payload.Items) != 1 || payload.Items[0].Item.ID != "other" {
		t.Fatalf("items = %+v", payload.Items)
	}
	if payload.Items[0].Recommendation.SourceItemID != "seed" {
		t.Fatalf("recommendation = %+v", payload.Items[0].Recommendation)
	}
	if payload.Items[0].Recommendation.Rank != 1 {
		t.Fatalf("rank = %d", payload.Items[0].Recommendation.Rank)
	}

	included := nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/items/seed/recommendations?limit=10&track=false&include_watched=true", "", nil, CodeOK)
	if err := json.Unmarshal(included.Data, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Items) != 2 {
		t.Fatalf("include_watched items = %+v", payload.Items)
	}

	nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/items/missing/recommendations", "", nil, CodeNotFound)
	nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/items/seed/recommendations?limit=x", "", nil, CodeInvalidParam)
	nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/items/seed/recommendations?cursor=broken", "", nil, CodeInvalidCursor)
}

func TestNativeRecommendationsRecordImpressions(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "watched-a", Tags: []string{"night"}})
	env.addItem(t, model.Item{ID: "candidate", Tags: []string{"night"}})
	markPlayed(t, env, "watched-a", `{"played":true}`)

	payload := recommendationItems(t, env, "limit=10")
	if len(payload.Items) != 1 || payload.Items[0].Item.ID != "candidate" {
		t.Fatalf("items = %+v", payload.Items)
	}
	body := nativeExpectCode(t, http.MethodPost,
		env.server.URL+"/api/v1/recommendations/feedback/rebuild", "", nil, CodeOK)
	if !strings.Contains(string(body.Data), `"item_id":"candidate"`) {
		t.Fatalf("feedback = %s", body.Data)
	}
	if !strings.Contains(string(body.Data), `"source_item_id":"watched-a"`) {
		t.Fatalf("feedback = %s", body.Data)
	}
}

func TestNativeRecommendationsUseRatingAndFeedbackChannels(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "watched-a", Tags: []string{"night"}})
	env.addItem(t, model.Item{ID: "rated-high", Tags: []string{"night"}})
	env.addItem(t, model.Item{ID: "rated-low", Tags: []string{"night"}})
	markPlayed(t, env, "watched-a", `{"played":true}`)
	markPlayed(t, env, "rated-high", `{"rating":5}`)
	markPlayed(t, env, "rated-low", `{"rating":1}`)

	payload := recommendationItems(t, env, "limit=10&track=false&rating_weight=0.6&feedback_weight=0.6")
	if len(payload.Items) != 2 {
		t.Fatalf("items = %+v", payload.Items)
	}
	if payload.Items[0].Item.ID != "rated-high" {
		t.Fatalf("order = %+v", payload.Items)
	}
	if payload.Items[0].RatingScore != 1 || payload.Items[1].RatingScore != 0 {
		t.Fatalf("rating scores = %+v", payload.Items)
	}
	if payload.Items[0].FeedbackScore != 0.5 || payload.Items[1].FeedbackScore != 0.5 {
		t.Fatalf("feedback scores = %+v", payload.Items)
	}
	if payload.SeedCount != 1 {
		t.Fatalf("seed count = %d", payload.SeedCount)
	}
}

func TestNativeRecommendationsSourceLabels(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "both", Tags: []string{"night"}})
	env.addItem(t, model.Item{ID: "favorite-only", Tags: []string{"night"}})
	env.addItem(t, model.Item{ID: "candidate", Tags: []string{"night"}})
	markPlayed(t, env, "both", `{"played":true,"is_favorite":true}`)
	markPlayed(t, env, "favorite-only", `{"is_favorite":true}`)

	payload := recommendationItems(t, env, "limit=10&track=false")
	sources := map[string]string{}
	for _, seed := range payload.Seeds {
		sources[seed.Item.ID] = seed.Source
	}
	if sources["both"] != "both" || sources["favorite-only"] != "favorite" {
		t.Fatalf("sources = %v", sources)
	}
}

func TestNativeRecommendationsWithoutUserStore(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "seed", Tags: []string{"night"}})
	env.addItem(t, model.Item{ID: "candidate", Tags: []string{"night"}})
	env.srv.users = nil

	payload := recommendationItems(t, env, "limit=10")
	if payload.SeedCount != 0 || len(payload.Items) != 0 {
		t.Fatalf("payload = %+v", payload)
	}
	body := nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/items/seed/recommendations?limit=10&track=false", "", nil, CodeOK)
	var itemPayload struct {
		Items []struct {
			Item struct {
				ID string `json:"id"`
			} `json:"item"`
		} `json:"items"`
	}
	if err := json.Unmarshal(body.Data, &itemPayload); err != nil {
		t.Fatal(err)
	}
	if len(itemPayload.Items) != 1 || itemPayload.Items[0].Item.ID != "candidate" {
		t.Fatalf("items = %+v", itemPayload.Items)
	}
}

func TestRecommendationSeedsClampRatingAndSkipContainer(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "low"})
	env.addItem(t, model.Item{ID: "high"})
	env.addItem(t, model.Item{ID: "container", Type: model.TypeSeries})
	ix := env.srv.currentIndex()
	low, high := 0.0, 5.5
	context := &recommendationContext{
		userData: map[string]model.UserData{
			"low":       {ItemID: "low", Played: true, Rating: &low},
			"high":      {ItemID: "high", Played: true, Rating: &high},
			"container": {ItemID: "container", Played: true},
		},
	}
	env.srv.recommendationSeeds(ix, context)
	if len(context.seedInputs) != 2 {
		t.Fatalf("seeds = %+v", context.seedInputs)
	}
	for _, seed := range context.seedInputs {
		if seed.Weight <= 0 || seed.Weight > 1 {
			t.Fatalf("seed weight = %v", seed.Weight)
		}
	}
	if context.seedInputs[0].ItemID != "high" {
		t.Fatalf("seed order = %+v", context.seedInputs)
	}
	if context.seedInputs[0].Weight != 0.6 {
		t.Fatalf("watched seed weight = %v, want 0.6", context.seedInputs[0].Weight)
	}
	if context.seedInputs[1].Weight != 0.3 {
		t.Fatalf("watched seed weight = %v, want 0.3", context.seedInputs[1].Weight)
	}
}

func TestRecommendationSeedWeightsFavorFavorites(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "watched"})
	env.addItem(t, model.Item{ID: "favorite"})
	env.addItem(t, model.Item{ID: "both"})
	ix := env.srv.currentIndex()
	context := &recommendationContext{
		userData: map[string]model.UserData{
			"watched":  {ItemID: "watched", Played: true},
			"favorite": {ItemID: "favorite", IsFavorite: true},
			"both":     {ItemID: "both", Played: true, IsFavorite: true},
		},
	}
	env.srv.recommendationSeeds(ix, context)
	if len(context.seedInputs) != 3 {
		t.Fatalf("seeds = %+v", context.seedInputs)
	}
	weights := map[string]float64{}
	sources := map[string]string{}
	for _, seed := range context.seedInputs {
		weights[seed.ItemID] = seed.Weight
	}
	for _, view := range context.seedViews {
		sources[view.Item.ID] = view.Source
	}
	if weights["watched"] != 0.6 {
		t.Fatalf("watched weight = %v, want 0.6", weights["watched"])
	}
	if weights["favorite"] != 1 {
		t.Fatalf("favorite weight = %v, want 1", weights["favorite"])
	}
	if weights["both"] != 1 {
		t.Fatalf("both weight = %v, want 1", weights["both"])
	}
	if sources["watched"] != "watched" || sources["favorite"] != "favorite" || sources["both"] != "both" {
		t.Fatalf("seed sources = %+v", sources)
	}
}

func TestNativeRecommendationsDiverseMode(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "watched-a", Tags: []string{"night"}})
	env.addItem(t, model.Item{ID: "similar", Tags: []string{"night"}})
	env.addItem(t, model.Item{ID: "unrelated", Tags: []string{"documentary"}})
	markPlayed(t, env, "watched-a", `{"played":true}`)

	match := recommendationOrder(recommendationItems(t, env, "limit=10&track=false"))
	if match[0] != "similar" {
		t.Fatalf("match order = %v", match)
	}
	diverse := recommendationOrder(recommendationItems(t, env, "limit=10&track=false&mode=diverse"))
	if diverse[0] != "unrelated" {
		t.Fatalf("diverse order = %v", diverse)
	}
	payload := recommendationItems(t, env, "limit=10&track=false&mode=diverse")
	if payload.Mode != "diverse" {
		t.Fatalf("mode = %q", payload.Mode)
	}
}

func TestNativeRecommendationsRewatchMode(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "rated-high", CommunityRating: 8})
	env.addItem(t, model.Item{ID: "rated-low", CommunityRating: 4})
	env.addItem(t, model.Item{ID: "personal-high", CommunityRating: 4})
	markPlayed(t, env, "rated-high", `{"played":true,"rating":5}`)
	markPlayed(t, env, "rated-low", `{"played":true,"rating":2}`)
	markPlayed(t, env, "personal-high", `{"played":true,"rating":4.5}`)

	payload := recommendationItems(t, env, "mode=rewatch&limit=10")
	if payload.Mode != "rewatch" {
		t.Fatalf("mode = %q", payload.Mode)
	}
	if payload.Total != 2 {
		t.Fatalf("total = %d, items = %+v", payload.Total, payload.Items)
	}
	if len(payload.Items) != 2 {
		t.Fatalf("items = %+v", payload.Items)
	}
	if payload.Items[0].Item.ID != "rated-high" || payload.Items[1].Item.ID != "personal-high" {
		t.Fatalf("order = %+v", payload.Items)
	}
	if payload.Items[0].Recommendation != nil {
		t.Fatalf("rewatch items must not carry a recommendation: %+v", payload.Items[0])
	}
	lowered := recommendationItems(t, env, "mode=rewatch&min_rating=2&limit=10")
	if lowered.Total != 3 {
		t.Fatalf("total = %d, items = %+v", lowered.Total, lowered.Items)
	}
	paged := recommendationItems(t, env, "mode=rewatch&limit=1&offset=1")
	if len(paged.Items) != 1 || paged.Items[0].Item.ID != "personal-high" {
		t.Fatalf("paged items = %+v", paged.Items)
	}
	if paged.Offset != 1 {
		t.Fatalf("offset = %d", paged.Offset)
	}
}

func TestNativeRecommendationsWatchlistMode(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "favorite-close", RuntimeTicks: 60000000000})
	env.addItem(t, model.Item{ID: "favorite-fresh", RuntimeTicks: 60000000000})
	env.addItem(t, model.Item{ID: "played-favorite", RuntimeTicks: 60000000000})
	markPlayed(t, env, "favorite-close", `{"is_favorite":true,"playback_position_ticks":30000000000}`)
	markPlayed(t, env, "favorite-fresh", `{"is_favorite":true}`)
	markPlayed(t, env, "played-favorite", `{"is_favorite":true,"played":true}`)

	payload := recommendationItems(t, env, "mode=watchlist&limit=10")
	if payload.Mode != "watchlist" {
		t.Fatalf("mode = %q", payload.Mode)
	}
	if payload.Total != 2 {
		t.Fatalf("total = %d", payload.Total)
	}
	if len(payload.Items) != 2 || payload.Items[0].Item.ID != "favorite-close" {
		t.Fatalf("items = %+v", payload.Items)
	}
	if payload.Items[0].Score != 0.5 {
		t.Fatalf("score = %v", payload.Items[0].Score)
	}
}

func TestNativeRecommendationsSeriesEndpoint(t *testing.T) {
	env := newNativeTestEnv(t)
	season := 1
	episodeTwo := 2
	episodeOne := 1
	env.addItem(t, model.Item{ID: "series-ep1", Type: model.TypeEpisode, Series: "Trilogy",
		SeasonNumber: &season, EpisodeNumber: &episodeOne})
	env.addItem(t, model.Item{ID: "series-ep2", Type: model.TypeEpisode, Series: "Trilogy",
		SeasonNumber: &season, EpisodeNumber: &episodeTwo})
	env.addItem(t, model.Item{ID: "series-movie", Type: model.TypeMovie, Series: "Trilogy", ProductionYear: 1999})
	env.addItem(t, model.Item{ID: "other", Type: model.TypeMovie, Series: "Other"})
	markPlayed(t, env, "series-ep2", `{"played":true}`)

	body := nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/items/series-ep1/series-recommendations?limit=10", "", nil, CodeOK)
	var payload struct {
		Item struct {
			ID string `json:"id"`
		} `json:"item"`
		Series   string `json:"series"`
		Episodes []struct {
			Item struct {
				ID string `json:"id"`
			} `json:"item"`
			Recommendation model.Recommendation `json:"recommendation"`
		} `json:"episodes"`
		Titles []struct {
			Item struct {
				ID string `json:"id"`
			} `json:"item"`
		} `json:"titles"`
	}
	if err := json.Unmarshal(body.Data, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Series != "Trilogy" {
		t.Fatalf("series = %q", payload.Series)
	}
	if len(payload.Episodes) != 0 {
		t.Fatalf("episodes = %+v", payload.Episodes)
	}
	if len(payload.Titles) != 1 || payload.Titles[0].Item.ID != "series-movie" {
		t.Fatalf("titles = %+v", payload.Titles)
	}
	included := nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/items/series-ep1/series-recommendations?limit=10&include_watched=true", "", nil, CodeOK)
	if err := json.Unmarshal(included.Data, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Episodes) != 1 || payload.Episodes[0].Item.ID != "series-ep2" {
		t.Fatalf("episodes = %+v", payload.Episodes)
	}
	if payload.Episodes[0].Recommendation.SourceItemID != "series-ep1" {
		t.Fatalf("recommendation = %+v", payload.Episodes[0].Recommendation)
	}
	nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/items/missing/series-recommendations", "", nil, CodeNotFound)
	nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/items/series-ep1/series-recommendations?limit=x", "", nil, CodeInvalidParam)
	nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/items/series-ep1/series-recommendations?library_id=missing", "", nil, CodeLibraryNotFound)
}

func TestNativeRecommendationsExtraParameterErrors(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "watched-a"})
	markPlayed(t, env, "watched-a", `{"played":true}`)
	for query, want := range map[string]int{
		"mode=bogus":                 CodeInvalidParam,
		"quality_weight=1.5":         CodeOutOfRange,
		"freshness_weight=abc":       CodeInvalidParam,
		"freshness_half_life_days=0": CodeOutOfRange,
		"max_per_actor=99":           CodeOutOfRange,
		"offset=-1":                  CodeInvalidParam,
		"min_rating=7":               CodeInvalidParam,
	} {
		nativeExpectCode(t, http.MethodGet,
			env.server.URL+"/api/v1/recommendations?"+query, "", nil, want)
	}
}

func TestNativeRecommendationsWithoutIndex(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "watched-a"})
	env.srv.index.Store(nil)
	for _, path := range []string{
		"/api/v1/recommendations",
		"/api/v1/items/watched-a/recommendations",
		"/api/v1/items/watched-a/series-recommendations",
	} {
		nativeExpectCode(t, http.MethodGet, env.server.URL+path, "", nil, CodeInternal)
	}
}

func TestNativeRecommendationsSeedLimitAndWeights(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "watched-a", Tags: []string{"night"}})
	env.addItem(t, model.Item{ID: "watched-b", Tags: []string{"night"}})
	env.addItem(t, model.Item{ID: "candidate", Tags: []string{"night"}, CommunityRating: 7})
	markPlayed(t, env, "watched-a", `{"played":true}`)
	markPlayed(t, env, "watched-b", `{"played":true}`)

	limited := recommendationItems(t, env, "limit=10&track=false&seed_limit=1")
	if limited.SeedCount != 1 {
		t.Fatalf("seed count = %d", limited.SeedCount)
	}
	weighted := recommendationItems(t, env,
		"limit=10&track=false&quality_weight=0.5&freshness_weight=0.5&freshness_half_life_days=14")
	if len(weighted.Items) != 1 {
		t.Fatalf("items = %+v", weighted.Items)
	}
	if weighted.Items[0].Score < 0 || weighted.Items[0].Score > 1 {
		t.Fatalf("score = %v", weighted.Items[0].Score)
	}
}

func TestNativeRecommendationsRewatchEdgeCases(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "community-good", CommunityRating: 9})
	env.addItem(t, model.Item{ID: "community-low", CommunityRating: 8})
	env.addItem(t, model.Item{ID: "same-score-a", CommunityRating: 9})
	env.addItem(t, model.Item{ID: "same-score-b", CommunityRating: 9})
	markPlayed(t, env, "community-good", `{"played":true,"last_played_date":"2026-01-02T00:00:00Z"}`)
	markPlayed(t, env, "community-low", `{"played":true,"last_played_date":"2026-01-01T00:00:00Z"}`)
	markPlayed(t, env, "same-score-a", `{"played":true,"last_played_date":"2026-01-03T00:00:00Z"}`)
	markPlayed(t, env, "same-score-b", `{"played":true,"last_played_date":"2026-01-03T00:00:00Z"}`)

	payload := recommendationItems(t, env, "mode=rewatch&limit=10")
	if payload.Total != 4 {
		t.Fatalf("total = %d, items = %+v", payload.Total, payload.Items)
	}
	ids := recommendationOrder(payload)
	if ids[0] != "community-good" && ids[0] != "same-score-a" && ids[0] != "same-score-b" {
		t.Fatalf("order = %v", ids)
	}
	if ids[3] != "community-low" {
		t.Fatalf("order = %v", ids)
	}
	beyond := recommendationItems(t, env, "mode=rewatch&limit=10&offset=99")
	if len(beyond.Items) != 0 || beyond.Total != 4 {
		t.Fatalf("beyond = %+v", beyond)
	}
}

func TestNativeRecommendationsWatchlistEdgeCases(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "beyond-progress", RuntimeTicks: 100})
	env.addItem(t, model.Item{ID: "same-progress-a", RuntimeTicks: 100})
	env.addItem(t, model.Item{ID: "same-progress-b", RuntimeTicks: 100})
	markPlayed(t, env, "beyond-progress", `{"is_favorite":true,"playback_position_ticks":500}`)
	markPlayed(t, env, "same-progress-a", `{"is_favorite":true,"playback_position_ticks":50}`)
	markPlayed(t, env, "same-progress-b", `{"is_favorite":true,"playback_position_ticks":50}`)

	payload := recommendationItems(t, env, "mode=watchlist&limit=10")
	if payload.Total != 3 {
		t.Fatalf("total = %d, items = %+v", payload.Total, payload.Items)
	}
	if payload.Items[0].Item.ID != "beyond-progress" {
		t.Fatalf("order = %+v", payload.Items)
	}
	if payload.Items[0].Score != 1 {
		t.Fatalf("score = %v", payload.Items[0].Score)
	}
}

func TestNativeSeriesRecommendationsFilters(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "series-main", Type: model.TypeMovie, Series: "Trilogy", LibraryID: "lib"})
	env.addItem(t, model.Item{ID: "series-other", Type: model.TypeMovie, Series: "Trilogy", LibraryID: "lib2"})
	env.addItem(t, model.Item{ID: "plain", Type: model.TypeMovie})

	body := nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/items/series-main/series-recommendations?library_id=lib2", "", nil, CodeOK)
	var payload struct {
		Titles []struct {
			Item struct {
				ID string `json:"id"`
			} `json:"item"`
		} `json:"titles"`
	}
	if err := json.Unmarshal(body.Data, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Titles) != 1 || payload.Titles[0].Item.ID != "series-other" {
		t.Fatalf("titles = %+v", payload.Titles)
	}
	limited := nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/items/series-main/series-recommendations?limit=1", "", nil, CodeOK)
	if err := json.Unmarshal(limited.Data, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Titles) != 1 {
		t.Fatalf("titles = %+v", payload.Titles)
	}
	nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/items/series-main/series-recommendations?include_watched=maybe", "", nil, CodeInvalidParam)
	nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/items/series-main/series-recommendations?user_id=missing-user", "", nil, CodeInvalidParam)
}

func TestNativeRecommendationsListModesSkipMissingItems(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "kept", CommunityRating: 9, LibraryID: "lib"})
	env.addItem(t, model.Item{ID: "other-library", CommunityRating: 9, LibraryID: "lib2"})
	markPlayed(t, env, "kept", `{"played":true}`)
	markPlayed(t, env, "other-library", `{"played":true}`)
	if err := env.srv.users.PutUserData(context.Background(), model.UserData{
		UserID: userstore.DefaultUserID, ItemID: "removed-item", Played: true,
	}); err != nil {
		t.Fatal(err)
	}
	env.addItem(t, model.Item{ID: "favorite-only", LibraryID: "lib"})
	if err := env.srv.users.PutUserData(context.Background(), model.UserData{
		UserID: userstore.DefaultUserID, ItemID: "favorite-only", IsFavorite: true,
	}); err != nil {
		t.Fatal(err)
	}

	rewatch := recommendationItems(t, env, "mode=rewatch&limit=10")
	if rewatch.Total != 2 {
		t.Fatalf("total = %d, items = %+v", rewatch.Total, rewatch.Items)
	}
	scoped := recommendationItems(t, env, "mode=rewatch&limit=10&library_id=lib")
	if scoped.Total != 1 || scoped.Items[0].Item.ID != "kept" {
		t.Fatalf("scoped = %+v", scoped)
	}
	watchlist := recommendationItems(t, env, "mode=watchlist&limit=10")
	if watchlist.Total != 1 || watchlist.Items[0].Item.ID != "favorite-only" {
		t.Fatalf("watchlist = %+v", watchlist)
	}
	watchlistScoped := recommendationItems(t, env, "mode=watchlist&limit=10&library_id=lib2")
	if watchlistScoped.Total != 0 || len(watchlistScoped.Items) != 0 {
		t.Fatalf("watchlist scoped = %+v", watchlistScoped)
	}
}

func TestNativeSeriesRecommendationsLimitAndLibrary(t *testing.T) {
	env := newNativeTestEnv(t)
	env.addItem(t, model.Item{ID: "main", Type: model.TypeMovie, Series: "Trilogy", LibraryID: "lib"})
	env.addItem(t, model.Item{ID: "second", Type: model.TypeMovie, Series: "Trilogy", LibraryID: "lib"})
	env.addItem(t, model.Item{ID: "third", Type: model.TypeMovie, Series: "Trilogy", LibraryID: "lib2"})

	body := nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/items/main/series-recommendations?limit=5&library_id=lib", "", nil, CodeOK)
	var payload struct {
		Titles []struct {
			Item struct {
				ID string `json:"id"`
			} `json:"item"`
		} `json:"titles"`
	}
	if err := json.Unmarshal(body.Data, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Titles) != 1 || payload.Titles[0].Item.ID != "second" {
		t.Fatalf("titles = %+v", payload.Titles)
	}
	limited := nativeExpectCode(t, http.MethodGet,
		env.server.URL+"/api/v1/items/main/series-recommendations?limit=1", "", nil, CodeOK)
	if err := json.Unmarshal(limited.Data, &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Titles) != 1 {
		t.Fatalf("limited titles = %+v", payload.Titles)
	}
}
