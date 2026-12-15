package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vfast/internal/catalog"
	"vfast/internal/config"
	"vfast/internal/model"
	"vfast/internal/userstore"
)

type nativeTestEnv struct {
	server *httptest.Server
	srv    *Server
	store  *catalog.Store
	root   string
	root2  string
}

func newNativeTestEnv(t *testing.T) *nativeTestEnv {
	t.Helper()
	dir := t.TempDir()
	root := filepath.Join(dir, "media")
	root2 := filepath.Join(dir, "media2")
	for _, path := range []string{root, root2} {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	store, err := catalog.Open(filepath.Join(dir, "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Listen:      "127.0.0.1:0",
		DataDir:     dir,
		ScanOnStart: false,
		Libraries: []config.Library{
			{ID: "lib", Name: "Lib", Roots: []string{root}},
			{ID: "lib2", Name: "Lib 2", Roots: []string{root2}},
		},
		Sidecar: config.Sidecar{Primary: "nfo", Emit: []string{"nfo"}},
		Scan:    config.Scan{Workers: 1},
	}
	srv := New(cfg, store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := srv.ReloadIndex(context.Background()); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /api/v1/items/{id}/metadata", srv.handleNativeItemMetadata)
	mux.HandleFunc("POST /api/v1/items/{id}/images/{type}", srv.handleNativeItemImageUpload)
	mux.HandleFunc("DELETE /api/v1/items/{id}/images/{type}", srv.handleNativeItemImageDelete)
	mux.HandleFunc("GET /api/v1/items/resume", srv.handleNativeResume)
	mux.HandleFunc("GET /api/v1/items/{id}/similar", srv.handleItemSimilar)
	mux.HandleFunc("GET /api/v1/items/{id}/recommendations", srv.handleItemRecommendations)
	mux.HandleFunc("GET /api/v1/items/{id}/series-recommendations", srv.handleItemSeriesRecommendations)
	mux.HandleFunc("GET /api/v1/movies", srv.handleMovies)
	mux.HandleFunc("PUT /api/v1/movies/{id}", srv.handleMovieUpdate)
	mux.HandleFunc("GET /api/v1/recommendations", srv.handleNativeRecommendations)
	mux.HandleFunc("GET /api/v1/recommendations/attributions", srv.handleNativeRecommendationAttributions)
	mux.HandleFunc("GET /api/v1/recommendations/feedback", srv.handleNativeRecommendationFeedback)
	mux.HandleFunc("POST /api/v1/recommendations/feedback/rebuild", srv.handleNativeRecommendationFeedbackRebuild)
	mux.HandleFunc("GET /api/v1/recommendations/dislikes", srv.handleNativeRecommendationDislikesList)
	mux.HandleFunc("POST /api/v1/recommendations/dislikes", srv.handleNativeRecommendationDislikeUpsert)
	mux.HandleFunc("DELETE /api/v1/recommendations/dislikes/{id}", srv.handleNativeRecommendationDislikeDelete)
	mux.HandleFunc("PUT /api/v1/items/{id}/user-data", srv.handleNativeItemUserDataUpdate)
	mux.HandleFunc("POST /api/v1/playback/report", srv.handleNativePlaybackReport)
	mux.HandleFunc("POST /api/v1/items/lookup", srv.handleNativeItemLookup)
	ts := httptest.NewServer(mux)
	t.Cleanup(func() {
		ts.Close()
		srv.Close()
		store.Close()
	})
	return &nativeTestEnv{server: ts, srv: srv, store: store, root: root, root2: root2}
}

func (e *nativeTestEnv) addItem(t *testing.T, item model.Item) model.Item {
	t.Helper()
	if item.ID == "" {
		t.Fatal("native test item ID is required")
	}
	if item.LibraryID == "" {
		item.LibraryID = "lib"
	}
	itemRoot := e.root
	if item.LibraryID == "lib2" {
		itemRoot = e.root2
	}
	if item.Type == "" {
		item.Type = model.TypeMovie
	}
	if item.Name == "" {
		item.Name = item.ID
	}
	if item.Folder == "" {
		item.Folder = filepath.Join(itemRoot, item.ID)
	}
	if item.Path == "" {
		item.Path = filepath.Join(item.Folder, item.ID+".mkv")
	}
	if item.RootPath == "" {
		item.RootPath = itemRoot
	}
	if item.Fingerprint == "" {
		item.Fingerprint = "native-" + item.ID
	}
	if item.UpdatedAt == 0 {
		item.UpdatedAt = time.Now().Unix()
	}
	if item.NFOPath == "" {
		item.NFOPath = filepath.Join(item.Folder, "movie.nfo")
	}
	if len(item.Sources) == 0 {
		item.Sources = []model.MediaSource{{
			ID: "source-" + item.ID, ItemID: item.ID, Name: filepath.Base(item.Path),
			Path: item.Path,
		}}
	}
	if err := os.MkdirAll(item.Folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(item.Path, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := e.store.UpsertItems(context.Background(), []model.Item{item}); err != nil {
		t.Fatal(err)
	}
	if err := e.srv.ReloadIndex(context.Background()); err != nil {
		t.Fatal(err)
	}
	return item
}

func (e *nativeTestEnv) item(t *testing.T, id string) model.Item {
	t.Helper()
	item, ok := e.srv.currentIndex().Item(id)
	if !ok {
		t.Fatalf("item %s not found", id)
	}
	return item
}

func nativeDo(t *testing.T, method, url, contentType string, body []byte) (*http.Response, envelopeBody) {
	t.Helper()
	req, err := http.NewRequest(method, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	resp.Body = io.NopCloser(bytes.NewReader(raw))
	var envelope envelopeBody
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		if err := json.Unmarshal(raw, &envelope); err != nil {
			t.Fatalf("decode envelope: %v (%s)", err, raw)
		}
	}
	return resp, envelope
}

func nativeJSONDo(t *testing.T, method, url string, body any) (*http.Response, envelopeBody) {
	t.Helper()
	raw, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	return nativeDo(t, method, url, "application/json", raw)
}

func nativeExpectCode(t *testing.T, method, url, contentType string, body []byte, want int) envelopeBody {
	t.Helper()
	_, envelope := nativeDo(t, method, url, contentType, body)
	if envelope.Code != want {
		t.Fatalf("%s %s code = %d, want %d (%+v)", method, url, envelope.Code, want, envelope)
	}
	return envelope
}

func TestNativeItemMetadata(t *testing.T) {
	env := newNativeTestEnv(t)
	item := env.addItem(t, model.Item{
		ID: "meta-1", Name: "Old", ProductionYear: 2000, CommunityRating: 5,
		RuntimeTicks: 100, Genres: []string{"Old"},
	})
	url := env.server.URL + "/api/v1/items/" + item.ID + "/metadata"

	nativeExpectCode(t, http.MethodPut, url, "text/plain", []byte(`{"name":"x"}`), CodeUnsupportedMedia)
	nativeExpectCode(t, http.MethodPut, url, "application/json", []byte(`{"unknown":true}`), CodeInvalidBody)
	nativeExpectCode(t, http.MethodPut, url, "application/json", []byte(`{"production_year":10000}`), CodeOutOfRange)
	nativeExpectCode(t, http.MethodPut, url, "application/json", []byte(`{}{}`), CodeInvalidBody)
	largeBody := []byte(`{"overview":"` + strings.Repeat("x", int(nativeMetadataBodyLimit)) + `"}`)
	nativeExpectCode(t, http.MethodPut, url, "application/json", largeBody, CodeBodyTooLarge)
	nativeExpectCode(t, http.MethodPut, env.server.URL+"/api/v1/items/missing/metadata",
		"application/json", []byte(`{"name":"x"}`), CodeNotFound)

	payload := []byte(`{
		"name":"  Updated Title  ",
		"original_title":"Original",
		"sort_name":"Sort",
		"overview":"Overview",
		"production_year":2024,
		"premiere_date":"2024-02-03",
		"community_rating":8.5,
		"official_rating":"PG-13",
		"runtime_ticks":123,
		"genres":["Drama"," Sci-Fi "],
		"tags":["tag"],
		"studios":["Studio"],
		"provider_ids":{"Tmdb":"42"},
		"people":[
			{"name":"Alice","type":"Actor","role":"Lead","sort_order":2,"person_id":"person-a"},
			{"name":"Bob"}
		]
	}`)
	resp, envelope := nativeDo(t, http.MethodPut, url, "application/json", payload)
	if resp.StatusCode != http.StatusOK || envelope.Code != CodeOK {
		t.Fatalf("metadata update = %d/%+v", resp.StatusCode, envelope)
	}
	var updated itemView
	if err := json.Unmarshal(envelope.Data, &updated); err != nil {
		t.Fatal(err)
	}
	if updated.Name != "Updated Title" || updated.ProductionYear != 2024 ||
		updated.CommunityRating != 8.5 || updated.RuntimeTicks != 123 ||
		len(updated.Genres) != 2 || updated.Genres[1] != "Sci-Fi" ||
		updated.ProviderIDs["Tmdb"] != "42" || len(updated.People) != 2 ||
		updated.People[0].PersonID != "person-a" || updated.People[1].Type != model.RoleActor {
		t.Fatalf("updated metadata = %+v", updated)
	}
	sidecar, err := os.ReadFile(item.NFOPath)
	if err != nil || !strings.Contains(string(sidecar), "Updated Title") {
		t.Fatalf("sidecar = %q, err=%v", sidecar, err)
	}
	stored := env.item(t, item.ID)
	if stored.Name != "Updated Title" || stored.SortName != "Sort" {
		t.Fatalf("stored item = %+v", stored)
	}
}

const preservedSidecarNFO = `<movie>
  <title>Preserved title</title>
  <plot>Original overview</plot>
  <tagline>preserved tagline</tagline>
  <dateadded>2024-01-02 03:04:05</dateadded>
  <format>BluRay</format>
  <actor><name>Preserved Actor</name><role>Lead</role><thumb>https://example.com/actor.jpg</thumb><order>0</order></actor>
  <customtag>keep-me</customtag>
</movie>`

func TestNativeMetadataUpdatePreservesSidecarExtensions(t *testing.T) {
	env := newTestEnv(t)
	nfoPath := filepath.Join(env.root, "API-001", "API-001.nfo")
	if err := os.WriteFile(nfoPath, []byte(preservedSidecarNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	env.scan(t)
	items := env.srv.currentIndex().AllItems()
	if len(items) != 1 {
		t.Fatalf("items = %d", len(items))
	}
	resp, envelope := doRequest(t, http.MethodPut,
		env.server.URL+"/api/v1/items/"+items[0].ID+"/metadata",
		"admin-token", `{"overview":"Native overview"}`)
	if resp.StatusCode != http.StatusOK || envelope.Code != CodeOK {
		t.Fatalf("metadata update = %d/%+v", resp.StatusCode, envelope)
	}
	data, err := os.ReadFile(nfoPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, wanted := range []string{
		"Native overview", "preserved tagline", "2024-01-02 03:04:05",
		"BluRay", "https://example.com/actor.jpg", "<customtag>keep-me</customtag>",
	} {
		if !strings.Contains(string(data), wanted) {
			t.Fatalf("native update lost %q:\n%s", wanted, data)
		}
	}
}

func TestNativeItemImages(t *testing.T) {
	env := newNativeTestEnv(t)
	item := env.addItem(t, model.Item{ID: "image-1"})
	url := env.server.URL + "/api/v1/items/" + item.ID + "/images/Primary"

	img := image.NewRGBA(image.Rect(0, 0, 3, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, img); err != nil {
		t.Fatal(err)
	}
	nativeExpectCode(t, http.MethodPost, url, "text/plain", encoded.Bytes(), CodeUnsupportedMedia)
	nativeExpectCode(t, http.MethodPost, url, "image/png", []byte("not an image"), CodeInvalidParam)
	nativeExpectCode(t, http.MethodPost,
		env.server.URL+"/api/v1/items/"+item.ID+"/images/Unknown", "image/png", encoded.Bytes(), CodeInvalidParam)

	resp, envelope := nativeDo(t, http.MethodPost, url, "image/png", encoded.Bytes())
	if resp.StatusCode != http.StatusOK || envelope.Code != CodeOK {
		t.Fatalf("image upload = %d/%+v", resp.StatusCode, envelope)
	}
	var uploaded model.Image
	if err := json.Unmarshal(envelope.Data, &uploaded); err != nil {
		t.Fatal(err)
	}
	if uploaded.Type != model.ImagePrimary || uploaded.Width != 3 || uploaded.Height != 2 ||
		uploaded.Path != filepath.Join(item.Folder, "poster.png") || uploaded.Source != "api" {
		t.Fatalf("uploaded image = %+v", uploaded)
	}
	if info, err := os.Stat(uploaded.Path); err != nil || info.Size() != int64(encoded.Len()) {
		t.Fatalf("uploaded file = %+v, err=%v", info, err)
	}
	if stored := env.item(t, item.ID); len(stored.Images) != 1 || stored.Images[0].ETag == "" {
		t.Fatalf("stored images = %+v", stored.Images)
	}

	nativeExpectCode(t, http.MethodDelete, url+"?index=-1", "", nil, CodeOutOfRange)
	nativeExpectCode(t, http.MethodDelete,
		env.server.URL+"/api/v1/items/"+item.ID+"/images/Backdrop?index=9", "", nil, CodeNotFound)
	resp, envelope = nativeDo(t, http.MethodDelete, url, "", nil)
	if resp.StatusCode != http.StatusOK || envelope.Code != CodeOK {
		t.Fatalf("image delete = %d/%+v", resp.StatusCode, envelope)
	}
	var deleted struct {
		Deleted bool `json:"deleted"`
	}
	if err := json.Unmarshal(envelope.Data, &deleted); err != nil || !deleted.Deleted {
		t.Fatalf("delete response = %+v, err=%v", deleted, err)
	}
	if _, err := os.Stat(uploaded.Path); !os.IsNotExist(err) {
		t.Fatalf("image still exists: %v", err)
	}
	if stored := env.item(t, item.ID); len(stored.Images) != 0 {
		t.Fatalf("stored images after delete = %+v", stored.Images)
	}
}

func TestNativeResume(t *testing.T) {
	env := newNativeTestEnv(t)
	movie := env.addItem(t, model.Item{ID: "resume-movie", RuntimeTicks: 1000})
	episode := env.addItem(t, model.Item{
		ID: "resume-episode", Type: model.TypeEpisode, LibraryID: "lib2", RuntimeTicks: 100,
	})
	finished := env.addItem(t, model.Item{ID: "resume-finished", RuntimeTicks: 1000})
	for _, data := range []model.UserData{
		{UserID: userstore.DefaultUserID, ItemID: movie.ID, PlaybackPositionTicks: 250, UpdatedAt: 200},
		{UserID: userstore.DefaultUserID, ItemID: episode.ID, PlaybackPositionTicks: 10, UpdatedAt: 100},
		{UserID: userstore.DefaultUserID, ItemID: "missing-item", PlaybackPositionTicks: 30, UpdatedAt: 300},
		// 历史同步可能留下 played=true 的残留进度，继续观看不能包含已看完条目。
		{UserID: userstore.DefaultUserID, ItemID: finished.ID, PlaybackPositionTicks: 100, Played: true, UpdatedAt: 400},
	} {
		if err := env.srv.users.PutUserData(context.Background(), data); err != nil {
			t.Fatal(err)
		}
	}
	_, envelope := nativeDo(t, http.MethodGet, env.server.URL+"/api/v1/items/resume?limit=1", "", nil)
	if envelope.Code != CodeOK {
		t.Fatalf("resume = %+v", envelope)
	}
	var result struct {
		Items []nativeResumeItem `json:"items"`
		Total int                `json:"total"`
	}
	if err := json.Unmarshal(envelope.Data, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 1 || result.Total != 2 || result.Items[0].Item.ID != movie.ID ||
		result.Items[0].ProgressPct != 25 || result.Items[0].UserData.PlaybackPositionTicks != 250 {
		t.Fatalf("resume result = %+v", result)
	}
	nativeExpectCode(t, http.MethodGet, env.server.URL+"/api/v1/items/resume?limit=bad", "", nil, CodeInvalidParam)
	nativeExpectCode(t, http.MethodGet, env.server.URL+"/api/v1/items/resume?limit=201", "", nil, CodeOutOfRange)
	nativeExpectCode(t, http.MethodGet, env.server.URL+"/api/v1/items/resume?user_id=missing", "", nil, CodeInvalidParam)
	nativeExpectCode(t, http.MethodGet, env.server.URL+"/api/v1/items/resume?type=bad", "", nil, CodeInvalidParam)
	_, envelope = nativeDo(t, http.MethodGet,
		env.server.URL+"/api/v1/items/resume?type=Episode&library=lib2", "", nil)
	if err := json.Unmarshal(envelope.Data, &result); err != nil || len(result.Items) != 1 ||
		result.Items[0].Item.ID != episode.ID || result.Total != 1 {
		t.Fatalf("filtered resume = %+v, err=%v", result, err)
	}
}

func TestNativeResumeScansPastFiveHundred(t *testing.T) {
	env := newNativeTestEnv(t)
	movie := env.addItem(t, model.Item{ID: "resume-tail", RuntimeTicks: 1000})
	for i := 0; i < 520; i++ {
		if err := env.srv.users.PutUserData(context.Background(), model.UserData{
			UserID: userstore.DefaultUserID, ItemID: fmt.Sprintf("missing-%03d", i),
			PlaybackPositionTicks: 1, UpdatedAt: int64(2_000 - i),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := env.srv.users.PutUserData(context.Background(), model.UserData{
		UserID: userstore.DefaultUserID, ItemID: movie.ID,
		PlaybackPositionTicks: 1, UpdatedAt: 1,
	}); err != nil {
		t.Fatal(err)
	}
	_, envelope := nativeDo(t, http.MethodGet, env.server.URL+"/api/v1/items/resume?limit=1", "", nil)
	if envelope.Code != CodeOK {
		t.Fatalf("resume = %+v", envelope)
	}
	var result struct {
		Items []nativeResumeItem `json:"items"`
		Total int                `json:"total"`
	}
	if err := json.Unmarshal(envelope.Data, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 1 || result.Items[0].Item.ID != movie.ID || result.Total != 1 {
		t.Fatalf("resume past 500 = %+v", result)
	}
}

func TestNativeItemUserData(t *testing.T) {
	env := newNativeTestEnv(t)
	item := env.addItem(t, model.Item{ID: "userdata-1"})
	url := env.server.URL + "/api/v1/items/" + item.ID + "/user-data"

	nativeExpectCode(t, http.MethodPut, url, "text/plain", []byte(`{"played":true}`), CodeUnsupportedMedia)
	nativeExpectCode(t, http.MethodPut, url, "application/json", []byte(`{"unknown":true}`), CodeInvalidBody)
	nativeExpectCode(t, http.MethodPut, url, "application/json", []byte(`{}`), CodeInvalidParam)
	nativeExpectCode(t, http.MethodPut, url, "application/json", []byte(`{"last_played_date":"bad"}`), CodeInvalidParam)
	nativeExpectCode(t, http.MethodPut, url, "application/json", []byte(`{"playback_position_ticks":-1}`), CodeInvalidParam)
	nativeExpectCode(t, http.MethodPut, url, "application/json", []byte(`{"user_id":"missing","played":true}`), CodeInvalidParam)
	nativeExpectCode(t, http.MethodPut, env.server.URL+"/api/v1/items/missing/user-data",
		"application/json", []byte(`{"played":true}`), CodeNotFound)

	payload := []byte(`{
		"playback_position_ticks":120,
		"played":false,
		"is_favorite":true,
		"play_count":3,
		"last_played_date":"2026-02-03T04:05:06.789Z"
	}`)
	resp, envelope := nativeDo(t, http.MethodPut, url, "application/json", payload)
	if resp.StatusCode != http.StatusOK || envelope.Code != CodeOK {
		t.Fatalf("user data update = %d/%+v", resp.StatusCode, envelope)
	}
	var updated model.UserData
	if err := json.Unmarshal(envelope.Data, &updated); err != nil {
		t.Fatal(err)
	}
	if updated.UserID != userstore.DefaultUserID || updated.ItemID != item.ID ||
		updated.PlaybackPositionTicks != 120 || updated.PlayCount != 3 ||
		!updated.IsFavorite || updated.Played ||
		updated.LastPlayedDate != "2026-02-03T04:05:06Z" {
		t.Fatalf("updated user data = %+v", updated)
	}
}

func TestNativePlaybackReport(t *testing.T) {
	env := newNativeTestEnv(t)
	item := env.addItem(t, model.Item{ID: "report-1"})
	url := env.server.URL + "/api/v1/playback/report"
	sessionID := "session-1"

	start := map[string]any{
		"event": "start", "play_session_id": sessionID, "item_id": item.ID,
		"position_ticks": 100, "is_paused": false, "play_method": "DirectPlay",
		"playlist_item_id": "list-1", "device_id": "dev-1", "client": "test",
	}
	resp, envelope := nativeJSONDo(t, http.MethodPost, url, start)
	if resp.StatusCode != http.StatusOK || envelope.Code != CodeOK {
		t.Fatalf("start report = %d/%+v", resp.StatusCode, envelope)
	}
	session, err := env.srv.users.Session(context.Background(), sessionID)
	if err != nil || session.PositionTicks != 100 || session.UserID != userstore.DefaultUserID {
		t.Fatalf("session after start = %+v, err=%v", session, err)
	}

	start["item_id"] = "missing"
	start["play_session_id"] = "missing-item-session"
	_, envelope = nativeJSONDo(t, http.MethodPost, url, start)
	if envelope.Code != CodeNotFound {
		t.Fatalf("missing start item = %+v", envelope)
	}
	start["item_id"] = item.ID
	start["play_session_id"] = ""
	_, envelope = nativeJSONDo(t, http.MethodPost, url, start)
	if envelope.Code != CodeInvalidParam {
		t.Fatalf("missing start session = %+v", envelope)
	}
	badPosition := map[string]any{
		"event": "start", "play_session_id": "bad-position", "item_id": item.ID,
		"position_ticks": -1,
	}
	_, envelope = nativeJSONDo(t, http.MethodPost, url, badPosition)
	if envelope.Code != CodeOutOfRange {
		t.Fatalf("negative position = %+v", envelope)
	}
	badEvent := map[string]any{"event": "seek", "play_session_id": sessionID}
	_, envelope = nativeJSONDo(t, http.MethodPost, url, badEvent)
	if envelope.Code != CodeInvalidParam {
		t.Fatalf("bad event = %+v", envelope)
	}

	progress := map[string]any{
		"event": "progress", "play_session_id": sessionID,
		"position_ticks": 200, "is_paused": true, "play_method": "Transcode",
	}
	resp, envelope = nativeJSONDo(t, http.MethodPost, url, progress)
	if resp.StatusCode != http.StatusOK || envelope.Code != CodeOK {
		t.Fatalf("progress report = %d/%+v", resp.StatusCode, envelope)
	}
	session, err = env.srv.users.Session(context.Background(), sessionID)
	if err != nil || session.PositionTicks != 200 || !session.Paused || session.PlayMethod != "Transcode" {
		t.Fatalf("session after progress = %+v, err=%v", session, err)
	}
	_, envelope = nativeJSONDo(t, http.MethodPost, url, map[string]any{
		"event": "progress", "play_session_id": "missing-session", "position_ticks": 10,
	})
	if envelope.Code != CodeNotFound {
		t.Fatalf("missing progress session = %+v", envelope)
	}

	_, envelope = nativeJSONDo(t, http.MethodPost, url, map[string]any{
		"event": "ping", "play_session_id": sessionID,
	})
	if envelope.Code != CodeOK {
		t.Fatalf("ping report = %+v", envelope)
	}
	_, envelope = nativeJSONDo(t, http.MethodPost, url, map[string]any{
		"event": "ping", "play_session_id": "missing-session",
	})
	if envelope.Code != CodeNotFound {
		t.Fatalf("missing ping session = %+v", envelope)
	}

	_, envelope = nativeJSONDo(t, http.MethodPost, url, map[string]any{
		"event": "stop", "play_session_id": sessionID, "position_ticks": 250,
	})
	if envelope.Code != CodeOK {
		t.Fatalf("stop report = %+v", envelope)
	}
	if _, err := env.srv.users.Session(context.Background(), sessionID); err == nil {
		t.Fatal("session still exists after stop")
	}
	data, err := env.srv.users.UserData(context.Background(), userstore.DefaultUserID, item.ID)
	if err != nil || data.PlaybackPositionTicks != 250 || data.PlayCount != 1 {
		t.Fatalf("user data after stop = %+v, err=%v", data, err)
	}
	_, envelope = nativeJSONDo(t, http.MethodPost, url, map[string]any{
		"event": "stop", "play_session_id": "missing-session", "position_ticks": 0,
	})
	if envelope.Code != CodeOK {
		t.Fatalf("idempotent stop = %+v", envelope)
	}
}

func TestNativeItemLookup(t *testing.T) {
	env := newNativeTestEnv(t)
	first := env.addItem(t, model.Item{
		ID: "lookup-a", Path: filepath.Join(env.root, "lookup-a", "Movie.One.2024.mkv"),
		ProviderIDs: map[string]string{"Tmdb": "123", "imdb": "tt9"},
		Sources: []model.MediaSource{{
			ID: "src-a", ItemID: "lookup-a", Path: filepath.Join(env.root, "source-alt.mkv"),
		}},
	})
	second := env.addItem(t, model.Item{
		ID: "lookup-b", Path: filepath.Join(env.root, "lookup-b", "second.mkv"),
		ProviderIDs: map[string]string{"TMDB": "123"},
	})
	baseURL := env.server.URL + "/api/v1/items/lookup"
	body := map[string]any{
		"paths": []string{
			env.root + "//lookup-a/../lookup-a/Movie.One.2024.mkv",
			filepath.Join(env.root, "source-alt.mkv"),
			filepath.Join(env.root, "missing.mkv"),
		},
		"provider_ids": []map[string]string{{"tmdb": "123"}},
		"codes":        []string{"movie.one.2024", "SECOND.MKV", "not-found"},
	}
	resp, envelope := nativeJSONDo(t, http.MethodPost, baseURL, body)
	if resp.StatusCode != http.StatusOK || envelope.Code != CodeOK {
		t.Fatalf("lookup = %d/%+v", resp.StatusCode, envelope)
	}
	var result struct {
		Items []struct {
			QueryType string          `json:"query_type"`
			Query     any             `json:"query"`
			Item      json.RawMessage `json:"item"`
		} `json:"items"`
		Missing []struct {
			QueryType string `json:"query_type"`
			Query     any    `json:"query"`
		} `json:"missing"`
	}
	if err := json.Unmarshal(envelope.Data, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Items) != 6 || len(result.Missing) != 2 ||
		result.Missing[0].QueryType != "path" || result.Missing[1].QueryType != "codes" {
		summary := make([]string, 0, len(result.Items))
		for _, match := range result.Items {
			var item model.Item
			_ = json.Unmarshal(match.Item, &item)
			summary = append(summary, match.QueryType+":"+item.ID)
		}
		t.Fatalf("lookup items=%d missing=%d matches=%v", len(result.Items), len(result.Missing), summary)
	}
	wantIDs := []string{first.ID, first.ID, first.ID, second.ID, first.ID, second.ID}
	wantTypes := []string{"path", "path", "provider_ids", "provider_ids", "codes", "codes"}
	for position, wantID := range wantIDs {
		var item model.Item
		if err := json.Unmarshal(result.Items[position].Item, &item); err != nil {
			t.Fatal(err)
		}
		if item.ID != wantID || result.Items[position].QueryType != wantTypes[position] {
			t.Fatalf("lookup item %d = %+v, want id=%s type=%s", position, result.Items[position], wantID, wantTypes[position])
		}
	}

	nativeExpectCode(t, http.MethodPost, baseURL, "application/json", []byte(`{}`), CodeInvalidParam)
	nativeExpectCode(t, http.MethodPost, baseURL, "application/json", []byte(`{"unknown":[]}`), CodeInvalidBody)
	nativeExpectCode(t, http.MethodPost, baseURL, "application/json", []byte(`{"paths":"bad"}`), CodeInvalidParam)
	manyCodes := make([]string, nativeLookupMaxEntries+1)
	for index := range manyCodes {
		manyCodes[index] = fmt.Sprintf("code-%d", index)
	}
	_, envelope = nativeJSONDo(t, http.MethodPost, baseURL, map[string]any{"codes": manyCodes})
	if envelope.Code != CodeOutOfRange {
		t.Fatalf("too many lookup entries = %+v", envelope)
	}
	_, envelope = nativeJSONDo(t, http.MethodPost, baseURL, map[string]any{
		"paths": []string{strings.Repeat("x", 1025)},
	})
	if envelope.Code != CodeOutOfRange {
		t.Fatalf("oversized lookup entry = %+v", envelope)
	}
	large := []byte(`{"paths":["` + strings.Repeat("x", int(nativeLookupBodyLimit)) + `"]}`)
	nativeExpectCode(t, http.MethodPost, baseURL, "application/json", large, CodeBodyTooLarge)
}
