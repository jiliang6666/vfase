package api

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vfast/internal/transcode"
)

func TestPlaybackMetricsInOverview(t *testing.T) {
	env := newTestEnv(t)
	env.srv.playbackMetrics.record(transcode.ModeDirect, time.Millisecond)
	env.srv.playbackMetrics.record(transcode.ModeDirect, 3*time.Millisecond)
	env.srv.playbackMetrics.record(transcode.ModeRemux, 4*time.Millisecond)
	env.srv.playbackMetrics.record(transcode.ModeTranscode, 9*time.Millisecond)
	env.srv.playbackMetrics.record("", time.Second)

	response, envelope := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/overview", "read-token", "")
	defer response.Body.Close()
	var result overviewData
	if err := json.Unmarshal(envelope.Data, &result); err != nil ||
		response.StatusCode != http.StatusOK || envelope.Code != CodeOK {
		t.Fatalf("overview %d, %+v, %v", response.StatusCode, envelope, err)
	}
	want := playbackMetricSnapshot{
		Direct:    playbackMetric{Count: 2, AverageMS: 2},
		Remux:     playbackMetric{Count: 1, AverageMS: 4},
		Transcode: playbackMetric{Count: 1, AverageMS: 9},
	}
	if result.PlaybackMetrics != want {
		t.Fatalf("metrics = %+v, want %+v", result.PlaybackMetrics, want)
	}
}

func TestPlaybackCacheRejectsNonDirectory(t *testing.T) {
	for _, relative := range []string{"transcode", "cache/images", "cache/trickplay"} {
		t.Run(relative, func(t *testing.T) {
			env := newTestEnv(t)
			path := filepath.Join(env.srv.cfg.DataDir, relative)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			response, envelope := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/playback/cache", "read-token", "")
			defer response.Body.Close()
			if response.StatusCode != http.StatusInternalServerError || envelope.Code != CodeInternal {
				t.Fatalf("cache response = %d/%d", response.StatusCode, envelope.Code)
			}
		})
	}
}

func TestPlaybackCacheUsageAndCleanup(t *testing.T) {
	env := newTestEnv(t)
	root := filepath.Join(env.srv.cfg.DataDir, "cache", "images")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, strings.Repeat("a", 40)+".jpg"), []byte("preview"), 0o600); err != nil {
		t.Fatal(err)
	}
	trickDir := filepath.Join(env.srv.cfg.DataDir, "cache", "trickplay")
	if err := os.MkdirAll(trickDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(trickDir, strings.Repeat("b", 64)+".zip"), []byte("zipdata123"), 0o600); err != nil {
		t.Fatal(err)
	}
	url := env.server.URL + "/api/v1/playback/cache"
	for _, check := range []struct {
		method, token    string
		code             int
		bytes, trickplay int64
	}{
		{http.MethodGet, "read-token", CodeOK, 7, 10},
		{http.MethodDelete, "read-token", CodeForbidden, 0, 0},
		{http.MethodGet, "admin-token", CodeOK, 7, 10},
		{http.MethodDelete, "admin-token", CodeOK, 0, 0},
		{http.MethodGet, "read-token", CodeOK, 0, 0},
	} {
		response, envelope := doRequest(t, check.method, url, check.token, "")
		response.Body.Close()
		if envelope.Code != check.code {
			t.Fatalf("%s cache response = %d/%d", check.method, response.StatusCode, envelope.Code)
		}
		if check.code == CodeOK {
			var usage map[string]int64
			if err := json.Unmarshal(envelope.Data, &usage); err != nil ||
				usage["thumbnail_bytes"] != check.bytes || usage["trickplay_bytes"] != check.trickplay {
				t.Fatalf("%s cache usage = %+v, %v", check.method, usage, err)
			}
		}
	}
}
