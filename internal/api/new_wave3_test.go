package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vfast/internal/feature"
	"vfast/internal/index"
)

func makeTestPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x * 4) % 256),
				G: uint8((y * 5) % 256),
				B: uint8((x + y) % 256),
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPersonImageThumbnailResizeAndEviction(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)

	snapshot, err := env.store.LoadSnapshot(context.Background())
	if err != nil || len(snapshot.People) == 0 {
		t.Fatalf("load snapshot people: %d, err=%v", len(snapshot.People), err)
	}
	person := snapshot.People[0]
	avatarPath := filepath.Join(env.root, "person-avatar.png")
	if err := os.WriteFile(avatarPath, makeTestPNG(t, 16, 20), 0o644); err != nil {
		t.Fatal(err)
	}
	person.ImagePath = avatarPath
	if err := env.srv.scanner.UpdatePerson(context.Background(), person); err != nil {
		t.Fatal(err)
	}
	env.srv.applyItemMutation(index.Mutation{Person: &person})

	base := env.server.URL + "/api/v1/people/" + person.ID + "/images/Primary?api_key=read-token"
	resp, raw := thumbRequest(t, base+"&maxWidth=8", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("resized person image status = %d: %s", resp.StatusCode, raw)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || cfg.Width != 8 {
		t.Fatalf("person thumbnail width = %d (err=%v), want 8", cfg.Width, err)
	}
	etag := resp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("missing resized person ETag")
	}

	notMod, _ := thumbRequest(t, base+"&maxWidth=8", etag)
	if notMod.StatusCode != http.StatusNotModified {
		t.Fatalf("conditional person thumbnail status = %d, want 304", notMod.StatusCode)
	}

	// Jellyfin /Persons/{name}/Images/Primary?maxWidth=6 also resizes.
	jfURL := env.server.URL + "/Persons/" + url.PathEscape(person.Name) + "/Images/Primary?api_key=read-token&maxWidth=6"
	jfResp, jfRaw := thumbRequest(t, jfURL, "")
	if jfResp.StatusCode != http.StatusOK {
		t.Fatalf("jellyfin resized person status = %d", jfResp.StatusCode)
	}
	jfCfg, _, err := image.DecodeConfig(bytes.NewReader(jfRaw))
	if err != nil || jfCfg.Width != 6 {
		t.Fatalf("jellyfin person width = %d err=%v, want 6", jfCfg.Width, err)
	}

	// Invalid & out-of-range dimension errors.
	_, badDim := doRequest(t, http.MethodGet, base+"&maxWidth=bad", "read-token", "")
	if badDim.Code != CodeInvalidParam {
		t.Fatalf("invalid maxWidth code = %d, want %d", badDim.Code, CodeInvalidParam)
	}
	_, oobDim := doRequest(t, http.MethodGet, base+"&maxHeight=99999", "read-token", "")
	if oobDim.Code != CodeOutOfRange {
		t.Fatalf("oob maxHeight code = %d, want %d", oobDim.Code, CodeOutOfRange)
	}

	// Updating person metadata evicts cached person thumbnails.
	if env.srv.thumbnails.MemoryBytes() == 0 {
		t.Fatal("expected person thumbnail in RAM before metadata update")
	}
	respUpd, bodyUpd := doRequest(t, http.MethodPut, env.server.URL+"/api/v1/people/"+person.ID+"/metadata", "admin-token", `{"overview":"updated bio"}`)
	if respUpd.StatusCode != http.StatusOK || bodyUpd.Code != CodeOK {
		t.Fatalf("update person metadata = %d/%d", respUpd.StatusCode, bodyUpd.Code)
	}
	if env.srv.thumbnails.MemoryBytes() != 0 {
		t.Fatalf("expected person thumbnail RAM evicted after metadata update, got %d", env.srv.thumbnails.MemoryBytes())
	}
}

func TestSearchByImageEndpointAndPrewarm(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)

	snapshot, err := env.store.LoadSnapshot(context.Background())
	if err != nil || len(snapshot.Items) == 0 {
		t.Fatalf("load snapshot: %d err=%v", len(snapshot.Items), err)
	}
	item := snapshot.Items[0]
	queryPNG := makeTestPNG(t, 128, 72)
	vec, phash, err := feature.ExtractImageQuery(queryPNG, feature.DefaultOptions())
	if err != nil {
		t.Fatal(err)
	}
	itemFeature := feature.Feature{
		ItemID:           item.ID,
		Fingerprint:      item.Fingerprint,
		MediaFingerprint: feature.MediaFingerprintOf(item),
		Version:          feature.Version,
		Status:           "ok",
		Visual:           vec,
		FramePHash:       []uint64{phash ^ 0xffffffffffffffff, phash},
		Audio:            []float32{1, 0},
		Rhythm:           []float32{1, 0},
		AnalyzedAt:       time.Now().Unix(),
	}
	env.srv.applyItemMutation(index.Mutation{Features: []feature.Feature{itemFeature}, FeaturesSet: true})

	// 1. JSON data URL search with user_id.
	b64 := base64.StdEncoding.EncodeToString(queryPNG)
	resp, body := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/search/by-image", "read-token",
		`{"image":"data:image/png;base64,`+b64+`","library":"`+item.LibraryID+`","limit":5}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("POST /api/v1/search/by-image JSON = %d/%d (%s)", resp.StatusCode, body.Code, body.Message)
	}
	var res struct {
		Items              []imageSearchItemView `json:"items"`
		Total              int                   `json:"total"`
		AnalyzedCandidates int                   `json:"analyzed_candidates"`
	}
	if err := json.Unmarshal(body.Data, &res); err != nil {
		t.Fatal(err)
	}
	if res.Total != 1 || len(res.Items) != 1 || res.Items[0].Item.ID != item.ID || res.Items[0].PHashDistance != 0 || res.Items[0].MatchedFrameIndex != 1 {
		t.Fatalf("unexpected search by image result: %+v", res)
	}

	// 2. Raw image/png binary search.
	status, body := doRawRequest(t, http.MethodPost, env.server.URL+"/api/v1/search/by-image?limit=1", "read-token", "image/png", bytes.NewReader(queryPNG))
	if status != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("POST /api/v1/search/by-image raw = %d/%d", status, body.Code)
	}

	// 3. Error branches for search/by-image.
	for _, tc := range []struct {
		name, ctype, body string
		want              int
	}{
		{"unsupported", "text/plain", "hi", CodeUnsupportedMedia},
		{"unknown_field", "application/json", `{"image":"` + b64 + `","extra":1}`, CodeInvalidBody},
		{"missing_image", "application/json", `{}`, CodeInvalidParam},
		{"bad_base64", "application/json", `{"image":"!!!"}`, CodeInvalidParam},
		{"bad_image_bytes", "application/json", `{"image":"` + base64.StdEncoding.EncodeToString([]byte("nope")) + `"}`, CodeInvalidParam},
		{"bad_library", "application/json", `{"image":"` + b64 + `","library":"missing"}`, CodeLibraryNotFound},
		{"oob_limit", "application/json", `{"image":"` + b64 + `","limit":999}`, CodeOutOfRange},
	} {
		_, errEnv := doRawRequest(t, http.MethodPost, env.server.URL+"/api/v1/search/by-image", "read-token", tc.ctype, strings.NewReader(tc.body))
		if errEnv.Code != tc.want {
			t.Fatalf("search/by-image %s: code = %d, want %d", tc.name, errEnv.Code, tc.want)
		}
	}

	// 4. POST /api/v1/items/{id}/prewarm.
	resp, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items/"+item.ID+"/prewarm", "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("POST prewarm empty = %d/%d", resp.StatusCode, body.Code)
	}
	var prewarmData struct {
		ItemID          string `json:"item_id"`
		ThumbnailWarmed bool   `json:"thumbnail_warmed"`
	}
	if err := json.Unmarshal(body.Data, &prewarmData); err != nil || prewarmData.ItemID != item.ID || !prewarmData.ThumbnailWarmed {
		t.Fatalf("unexpected prewarm result: %+v err=%v", prewarmData, err)
	}
	_, errEnv := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items/missing/prewarm", "read-token", `{}`)
	if errEnv.Code != CodeMediaNotFound {
		t.Fatalf("missing item prewarm code = %d, want %d", errEnv.Code, CodeMediaNotFound)
	}
	_, errEnv = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/items/"+item.ID+"/prewarm", "read-token", `{"bad":true}`)
	if errEnv.Code != CodeInvalidBody {
		t.Fatalf("prewarm unknown field code = %d, want %d", errEnv.Code, CodeInvalidBody)
	}
}

func TestMetricsEndpointAndUserDataChangedSSE(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)

	snapshot, err := env.store.LoadSnapshot(context.Background())
	if err != nil || len(snapshot.Items) == 0 {
		t.Fatalf("load snapshot: %v", err)
	}
	item := snapshot.Items[0]

	ch, cancel := env.srv.events.Subscribe()
	defer cancel()

	// Native user-data update publishes user_data.changed.
	resp, body := doRequest(t, http.MethodPut, env.server.URL+"/api/v1/items/"+item.ID+"/user-data", "admin-token",
		`{"is_favorite":true,"rating":4.5}`)
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("PUT user-data = %d/%d", resp.StatusCode, body.Code)
	}
	select {
	case ev := <-ch:
		if ev.Type != "user_data.changed" {
			t.Fatalf("SSE event = %q, want user_data.changed", ev.Type)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for user_data.changed SSE")
	}

	// Native playback start & stop publish user_data.changed.
	_, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/playback/report", "admin-token",
		`{"event":"start","play_session_id":"sse-sess","item_id":"`+item.ID+`","position_ticks":10000000}`)
	if body.Code != CodeOK {
		t.Fatalf("playback start code = %d", body.Code)
	}
	select {
	case ev := <-ch:
		if ev.Type != "user_data.changed" {
			t.Fatalf("playback start SSE event = %q", ev.Type)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for start user_data.changed SSE")
	}

	_, body = doRequest(t, http.MethodPost, env.server.URL+"/api/v1/playback/report", "admin-token",
		`{"event":"stop","play_session_id":"sse-sess","position_ticks":50000000}`)
	if body.Code != CodeOK {
		t.Fatalf("playback stop code = %d", body.Code)
	}
	select {
	case ev := <-ch:
		if ev.Type != "user_data.changed" {
			t.Fatalf("playback stop SSE event = %q", ev.Type)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for stop user_data.changed SSE")
	}

	// Metrics endpoint reflects recorded traffic, percentiles, and runtime stats.
	resp, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/metrics", "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("GET /api/v1/metrics = %d/%d", resp.StatusCode, body.Code)
	}
	var metrics struct {
		TotalRequests uint64            `json:"total_requests"`
		TopRoutes     []routeMetricView `json:"top_routes"`
	}
	if err := json.Unmarshal(body.Data, &metrics); err != nil {
		t.Fatal(err)
	}
	if metrics.TotalRequests < 3 || len(metrics.TopRoutes) == 0 {
		t.Fatalf("unexpected metrics payload: %+v", metrics)
	}
}

func TestKeyframesEndpointAndVirtualFaststart(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)

	snapshot, err := env.store.LoadSnapshot(context.Background())
	if err != nil || len(snapshot.Items) == 0 {
		t.Fatalf("load snapshot items: %d, err=%v", len(snapshot.Items), err)
	}
	item := snapshot.Items[0]

	// Missing item returns 404 / 1600.
	resp, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items/missing/keyframes", "read-token", "")
	if resp.StatusCode != http.StatusNotFound || body.Code != CodeMediaNotFound {
		t.Fatalf("missing keyframes = %d/%d", resp.StatusCode, body.Code)
	}

	// Non-MP4 fixture cleanly returns source=unavailable with empty array.
	resp, body = doRequest(t, http.MethodGet, env.server.URL+"/api/v1/items/"+item.ID+"/keyframes", "read-token", "")
	if resp.StatusCode != http.StatusOK || body.Code != CodeOK {
		t.Fatalf("GET /keyframes = %d/%d", resp.StatusCode, body.Code)
	}
	var kfResp struct {
		Count  int    `json:"count"`
		Source string `json:"source"`
	}
	if err := json.Unmarshal(body.Data, &kfResp); err != nil {
		t.Fatal(err)
	}
	if kfResp.Source == "" {
		t.Fatal("expected non-empty keyframe source")
	}

	// Synthetic trailing-moov MP4 served via mediaContent gets virtual faststart reordering.
	mp4Box := func(typ string, bodyBytes []byte) []byte {
		sz := 8 + len(bodyBytes)
		out := make([]byte, 8+len(bodyBytes))
		out[0], out[1], out[2], out[3] = byte(sz>>24), byte(sz>>16), byte(sz>>8), byte(sz)
		copy(out[4:8], typ)
		copy(out[8:], bodyBytes)
		return out
	}
	ftyp := mp4Box("ftyp", []byte("isom\x00\x00\x00\x00isom"))
	mdat := mp4Box("mdat", []byte("0123456789abcdef"))
	stsd := mp4Box("stsd", make([]byte, 8))
	stbl := mp4Box("stbl", stsd)
	moov := mp4Box("moov", mp4Box("trak", mp4Box("mdia", mp4Box("minf", stbl))))
	raw := append(append(append([]byte{}, ftyp...), mdat...), moov...)
	mp4Path := filepath.Join(env.root, "trail.mp4")
	if err := os.WriteFile(mp4Path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(mp4Path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	info, _ := f.Stat()
	reader, patched := mediaContent(f, mp4Path, info)
	if !patched {
		t.Fatal("expected trailing moov MP4 to use virtual faststart reader")
	}
	head := make([]byte, len(ftyp)+4+4)
	if _, err := reader.Read(head); err != nil {
		t.Fatal(err)
	}
	if string(head[len(ftyp)+4:len(ftyp)+8]) != "moov" {
		t.Fatalf("second box type = %q, want moov after virtual faststart", head[len(ftyp)+4:len(ftyp)+8])
	}
}
