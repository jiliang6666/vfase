package api

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"strings"
	"testing"

	"vfast/internal/model"
)

func TestNativeMetadataValidation(t *testing.T) {
	env := newNativeTestEnv(t)
	item := env.addItem(t, model.Item{ID: "meta-edge"})
	url := env.server.URL + "/api/v1/items/" + item.ID + "/metadata"
	cases := []struct {
		body string
		code int
	}{
		{`{"name":1}`, CodeInvalidParam},
		{`{"production_year":"x"}`, CodeInvalidParam},
		{`{"runtime_ticks":-1}`, CodeOutOfRange},
		{`{"community_rating":11}`, CodeOutOfRange},
		{`{"genres":1}`, CodeInvalidParam},
		{`{"provider_ids":[]}`, CodeInvalidParam},
		{`{"provider_ids":{"":"x"}}`, CodeInvalidParam},
		{`{"people":"x"}`, CodeInvalidParam},
		{`{"people":[null]}`, CodeInvalidParam},
		{`{"people":[{}]}`, CodeInvalidParam},
		{`{"people":[{"name":""}]}`, CodeInvalidParam},
		{`{"people":[{"name":"A","sort_order":-1}]}`, CodeOutOfRange},
		{`{"people":[{"name":"A","type":1}]}`, CodeInvalidParam},
		{`{"people":[{"name":"A","role":1}]}`, CodeInvalidParam},
		{`{"people":[{"name":"A","person_id":1}]}`, CodeInvalidParam},
		{`{"people":[{"name":"A","sort_order":"x"}]}`, CodeInvalidParam},
		{`{"people":[{"name":"A","extra":1}]}`, CodeInvalidBody},
	}
	for _, tc := range cases {
		body := []byte(tc.body)
		nativeExpectCode(t, http.MethodPut, url, "application/json", body, tc.code)
	}
	nativeExpectCode(t, http.MethodPut, url, "application/json", []byte(`{"overview":null}`), CodeInvalidParam)
	resp, envelope := nativeDo(t, http.MethodPut, url, "application/json",
		[]byte(`{"genres":null,"tags":null,"studios":null,"provider_ids":null,"people":null}`))
	if resp.StatusCode != http.StatusOK || envelope.Code != CodeOK {
		t.Fatalf("null metadata collections = %d/%+v", resp.StatusCode, envelope)
	}
}

func TestNativeImageEdge(t *testing.T) {
	env := newNativeTestEnv(t)
	item := env.addItem(t, model.Item{ID: "image-edge"})
	base := env.server.URL + "/api/v1/items/" + item.ID + "/images/Primary"
	nativeExpectCode(t, http.MethodPost, base+"?index=x", "image/png", []byte("x"), CodeInvalidParam)
	nativeExpectCode(t, http.MethodDelete, base+"?index=-1", "", nil, CodeOutOfRange)
	nativeExpectCode(t, http.MethodDelete, base, "", nil, CodeNotFound)
	nativeExpectCode(t, http.MethodDelete,
		env.server.URL+"/api/v1/items/"+item.ID+"/images/Unknown", "", nil, CodeInvalidParam)

	outside := env.addItem(t, model.Item{ID: "image-outside", LibraryID: "unknown"})
	outsideURL := env.server.URL + "/api/v1/items/" + outside.ID + "/images/Primary"
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, img); err != nil {
		t.Fatal(err)
	}
	nativeExpectCode(t, http.MethodPost, outsideURL, "image/png", encoded.Bytes(), CodeForbidden)
}

func TestNativeLookupIntersection(t *testing.T) {
	env := newNativeTestEnv(t)
	item := env.addItem(t, model.Item{
		ID: "lookup-edge", Path: env.root + "/lookup-edge/LOOK-001.mkv",
		ProviderIDs: map[string]string{"tmdb": "7", "imdb": "tt7"},
	})
	second := env.addItem(t, model.Item{
		ID: "lookup-edge-second", Path: env.root + "/lookup-edge/SECOND.mkv",
		ProviderIDs: map[string]string{"tmdb": "7"},
	})
	url := env.server.URL + "/api/v1/items/lookup"
	payload, _ := json.Marshal(map[string]any{
		"provider_ids": []map[string]string{{"TMDB": "7", "IMDB": "TT7"}},
	})
	_, envelope := nativeDo(t, http.MethodPost, url, "application/json", payload)
	if envelope.Code != CodeOK || !strings.Contains(string(envelope.Data), item.ID) ||
		strings.Contains(string(envelope.Data), second.ID) {
		t.Fatalf("lookup intersection = %+v", envelope)
	}
	payload, _ = json.Marshal(map[string]any{
		"provider_ids": []map[string]string{{"tmdb": "7", "imdb": "missing"}},
	})
	_, envelope = nativeDo(t, http.MethodPost, url, "application/json", payload)
	if envelope.Code != CodeOK || strings.Contains(string(envelope.Data), item.ID) ||
		!strings.Contains(string(envelope.Data), `"missing"`) {
		t.Fatalf("lookup empty intersection = %+v", envelope)
	}

	longCode := strings.Repeat("x", 1025)
	payload, _ = json.Marshal(map[string]any{"codes": []string{longCode}})
	nativeExpectCode(t, http.MethodPost, url, "application/json", payload, CodeOutOfRange)
	paths := make([]string, nativeLookupMaxEntries+1)
	for index := range paths {
		paths[index] = "p"
	}
	payload, _ = json.Marshal(map[string]any{"paths": paths})
	nativeExpectCode(t, http.MethodPost, url, "application/json", payload, CodeOutOfRange)
	nativeExpectCode(t, http.MethodPost, url, "application/json", []byte(`{"paths":"x"}`), CodeInvalidParam)
}

func TestNativePlaybackReportEdges(t *testing.T) {
	env := newNativeTestEnv(t)
	item := env.addItem(t, model.Item{ID: "report-edge"})
	url := env.server.URL + "/api/v1/playback/report"
	nativeExpectCode(t, http.MethodPost, url, "text/plain", []byte(`{}`), CodeUnsupportedMedia)
	nativeExpectCode(t, http.MethodPost, url, "application/json", []byte(`{}`), CodeInvalidParam)
	nativeExpectCode(t, http.MethodPost, url, "application/json", []byte(`{"event":"start"}`), CodeInvalidParam)
	nativeExpectCode(t, http.MethodPost, url, "application/json",
		[]byte(`{"event":"start","play_session_id":"s","item_id":"missing"}`), CodeNotFound)
	nativeExpectCode(t, http.MethodPost, url, "application/json",
		[]byte(`{"event":"start","play_session_id":"s","item_id":"`+item.ID+`","user_id":"missing"}`),
		CodeInvalidParam)
	nativeExpectCode(t, http.MethodPost, url, "application/json",
		[]byte(`{"event":"start","play_session_id":"s","item_id":"`+item.ID+`","device_id":1}`),
		CodeInvalidParam)
	nativeExpectCode(t, http.MethodPost, url, "application/json",
		[]byte(`{"event":"start","play_session_id":"s","item_id":"`+item.ID+`","is_paused":1}`),
		CodeInvalidParam)
	nativeExpectCode(t, http.MethodPost, url, "application/json",
		[]byte(`{"event":"start","play_session_id":"s","item_id":"`+item.ID+`","play_method":1}`),
		CodeInvalidParam)
	nativeExpectCode(t, http.MethodPost, url, "application/json",
		[]byte(`{"event":"start","play_session_id":1,"item_id":"`+item.ID+`"}`),
		CodeInvalidParam)

	resp, envelope := nativeDo(t, http.MethodPost, url, "application/json",
		[]byte(`{"event":"stop","play_session_id":"absent"}`))
	if resp.StatusCode != http.StatusOK || envelope.Code != CodeOK {
		t.Fatalf("idempotent stop without position = %d/%+v", resp.StatusCode, envelope)
	}
}

func TestNativeResumeProgressPercent(t *testing.T) {
	if got := nativeProgressPercent(model.Item{RuntimeTicks: 0}, model.UserData{PlaybackPositionTicks: 1}); got != 0 {
		t.Fatalf("zero runtime progress = %v", got)
	}
	if got := nativeProgressPercent(model.Item{RuntimeTicks: 100}, model.UserData{Played: true}); got != 100 {
		t.Fatalf("played progress = %v", got)
	}
	if got := nativeProgressPercent(model.Item{RuntimeTicks: 100}, model.UserData{PlaybackPositionTicks: 50}); got != 50 {
		t.Fatalf("normal progress = %v", got)
	}
}

func TestNativeImageHelpers(t *testing.T) {
	if got := nativeImageFilename(model.ImagePrimary, 0, "image/jpeg"); !strings.HasSuffix(got, ".jpg") {
		t.Fatalf("jpeg filename = %q", got)
	}
	if got := nativeImageFilename(model.ImagePrimary, 0, "image/png"); !strings.HasSuffix(got, ".png") {
		t.Fatalf("png filename = %q", got)
	}
	if got := nativeImageFilename(model.ImagePrimary, 0, "image/gif"); !strings.HasSuffix(got, ".gif") {
		t.Fatalf("gif filename = %q", got)
	}
	if sameFilePath("", "poster.png") || sameFilePath("poster.jpg", "") {
		t.Fatal("empty paths must not compare equal")
	}
	if !sameFilePath("/media/./poster.png", "/media/poster.png") {
		t.Fatal("clean paths should compare equal")
	}
	if index, code := nativeImageIndex(""); index != 0 || code != CodeOK {
		t.Fatalf("default image index = %d/%d", index, code)
	}
	if _, code := nativeImageIndex("x"); code != CodeInvalidParam {
		t.Fatalf("bad image index code = %d", code)
	}
	if _, code := nativeImageIndex("-1"); code != CodeOutOfRange {
		t.Fatalf("negative image index code = %d", code)
	}
	if got := nativeMediaType(&http.Request{Header: http.Header{"Content-Type": []string{"bad;="}}}); got != "" {
		t.Fatalf("malformed media type = %q", got)
	}
	if got := nativeCleanPath("   "); got != "" {
		t.Fatalf("blank clean path = %q", got)
	}
}
