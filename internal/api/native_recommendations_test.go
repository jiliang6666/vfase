package api

import (
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"vfast/internal/index"
	"vfast/internal/model"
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
