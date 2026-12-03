package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"vfast/internal/feature"
	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/settings"
)

func TestAdminSettings(t *testing.T) {
	env := newTestEnv(t)
	base := env.server.URL
	for _, path := range []string{"/admin", "/admin/"} {
		resp, err := http.Get(base + path)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != http.StatusOK ||
			resp.Header.Get("Cache-Control") != "no-store" || !strings.Contains(string(raw), "定时任务") ||
			!strings.Contains(string(raw), "访问令牌") {
			t.Fatalf("management page %s = %d, %v", path, resp.StatusCode, err)
		}
	}

	for _, check := range []struct {
		method, path, token, body string
		code                      int
	}{
		{"GET", "/settings", "", "", CodeUnauthorized},
		{"GET", "/settings?api_key=admin-token", "", "", CodeUnauthorized},
		{"GET", "/settings", "read-token", "", CodeForbidden},
		{"PUT", "/settings", "read-token", "{}", CodeForbidden},
		{"POST", "/analysis/backfill", "read-token", "{}", CodeForbidden},
		{"PUT", "/settings", "admin-token", "{}", CodeInvalidParam},
		{"PUT", "/settings", "admin-token", `{"analysis":{"ffmpeg":"/tmp/file"}}`, CodeInvalidBody},
		{"PUT", "/settings", "admin-token", `{}{}`, CodeInvalidBody},
		{"PUT", "/settings", "admin-token", strings.Repeat(" ", 17<<10), CodeBodyTooLarge},
	} {
		_, body := doRequest(t, check.method, base+"/api/v1"+check.path, check.token, check.body)
		if body.Code != check.code {
			t.Fatalf("%s %s = %d, want %d", check.method, check.path, body.Code, check.code)
		}
	}

	_, body := doRequest(t, http.MethodGet, base+"/api/v1/settings", "admin-token", "")
	var payload struct {
		Settings  settings.Settings         `json:"settings"`
		Schedules map[string]ScheduleStatus `json:"schedules"`
		Timezone  string                    `json:"timezone"`
	}
	if err := json.Unmarshal(body.Data, &payload); err != nil || payload.Timezone == "" || payload.Settings.Schedules.Scan.Enabled {
		t.Fatalf("initial settings = %+v, %v", payload, err)
	}

	value := payload.Settings
	value.Analysis.Frames = 12
	value.Analysis.BackfillOnStart = true
	value.Similarity = index.SimilarityWeights{Tag: 1}
	value.Schedules.Scan = settings.Schedule{Enabled: true, Mode: "interval", IntervalMinutes: 7}
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	_, body = doRequest(t, http.MethodPut, base+"/api/v1/settings", "admin-token", string(raw))
	if err := json.Unmarshal(body.Data, &payload); err != nil || body.Code != CodeOK ||
		payload.Settings != value || payload.Schedules["scan"].NextRunAt == 0 || !env.srv.BackfillOnStart() {
		t.Fatalf("saved settings = code %d, %+v, %v", body.Code, payload, err)
	}
	path := env.srv.cfg.DataDir
	if stored, err := settings.Load(path, env.srv.cfg.Analysis); err != nil || stored != value {
		t.Fatalf("stored settings = %+v, %v", stored, err)
	}
	reopened := New(env.srv.cfg, env.store, env.srv.log)
	defer reopened.Close()
	if reopened.currentSettings() != value || !reopened.BackfillOnStart() {
		t.Fatal("settings were not loaded on restart")
	}

	target := model.Item{ID: "query", Tags: []string{"outdoor"}}
	visual := model.Item{ID: "visual"}
	tag := model.Item{ID: "tag", Tags: []string{"outdoor"}}
	features := []feature.Feature{
		{ItemID: target.ID, Status: "ok", Version: feature.Version, Visual: []float32{1, 0}},
		{ItemID: visual.ID, Status: "ok", Version: feature.Version, Visual: []float32{1, 0}},
	}
	env.srv.index.Store(index.BuildWithFeatures([]model.Item{target, visual, tag}, nil, features))
	_, body = doRequest(t, http.MethodGet, base+"/api/v1/items/query/similar?limit=1", "read-token", "")
	var similar struct {
		Items []struct{ Item model.Item } `json:"items"`
	}
	if err := json.Unmarshal(body.Data, &similar); err != nil || len(similar.Items) != 1 || similar.Items[0].Item.ID != tag.ID {
		t.Fatalf("similar with saved weights = %s, %v", body.Data, err)
	}
	_, body = doRequest(t, http.MethodPost, base+"/api/v1/analysis/backfill", "admin-token", "{}")
	if body.Code != CodeOK || string(body.Data) != `{"queued":0}` {
		t.Fatalf("backfill = %+v", body)
	}

	if err := os.Remove(settings.Path(path)); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(settings.Path(path), 0o700); err != nil {
		t.Fatal(err)
	}
	value.Analysis.Frames = 13
	raw, _ = json.Marshal(value)
	_, body = doRequest(t, http.MethodPut, base+"/api/v1/settings", "admin-token", string(raw))
	if body.Code != CodeInternal || env.srv.currentSettings().Analysis.Frames != 12 ||
		!strings.Contains(string(body.Data), "数据目录权限") {
		t.Fatalf("failed save applied changes: %+v", body)
	}
}

func TestDueSchedulesDispatchOnceAndReschedule(t *testing.T) {
	env := newTestEnv(t)
	server := env.srv
	now := time.Now().Add(time.Hour).Truncate(time.Second)
	value := settings.Schedules{
		Scan:     settings.Schedule{Enabled: true, Mode: "interval", IntervalMinutes: 5},
		Analysis: settings.Schedule{Enabled: true, Mode: "interval", IntervalMinutes: 7},
	}
	server.configureSchedules(value, now)
	due := now.Add(5 * time.Minute)
	server.configureSchedules(value, now.Add(time.Minute))
	server.runDueSchedules(context.Background(), due.Add(-time.Second))
	if status := server.scheduleStatuses()["scan"]; status.LastRunAt != 0 || status.NextRunAt != due.Unix() {
		t.Fatalf("scan started early or next run drifted: %+v", status)
	}
	server.runDueSchedules(context.Background(), due)
	server.runDueSchedules(context.Background(), due)
	server.scanWG.Wait()
	server.scheduleJobs.Wait()
	if status := server.scheduleStatuses()["scan"]; status.LastRunAt == 0 ||
		status.NextRunAt != due.Add(5*time.Minute).Unix() || status.Running ||
		!strings.Contains(status.LastResult, "新增") || status.LastState != "succeeded" {
		t.Fatalf("scan schedule = %+v", status)
	}
	if len(server.tasks.tasks) != 1 {
		t.Fatalf("scheduled scans = %d", len(server.tasks.tasks))
	}

	due = now.Add(7 * time.Minute)
	ffmpeg, ffprobe := analysisToolScripts(t)
	server.featureExtract = feature.NewExtractor(feature.Options{FFmpeg: ffmpeg, FFprobe: ffprobe, Width: 32, Height: 32, Frames: 2})
	server.runDueSchedules(context.Background(), due)
	if status := server.scheduleStatuses()["analysis"]; status.LastRunAt == 0 ||
		!strings.Contains(status.LastResult, "已入队 1 条") || status.LastState != "queued" || status.Running {
		t.Fatalf("analysis schedule = %+v", status)
	}
	value.Analysis.Enabled = false
	server.configureSchedules(value, due)
	if got := server.scheduleStatuses()["analysis"]; got.NextRunAt != 0 || got.LastRunAt == 0 {
		t.Fatalf("disabled schedule = %+v", got)
	}
}

func TestScheduleReportsBusyScanAndUnavailableAnalysis(t *testing.T) {
	env := newTestEnv(t)
	server := env.srv
	server.tasks.running[""] = "test-all-libraries"
	if _, code := server.StartScan("lib"); code != CodeScanRunning {
		t.Fatalf("library scan while global scan is running = %d", code)
	}
	if got := server.executeSchedule(context.Background(), "scan", "test"); got.Message != codeMessages[CodeScanRunning] {
		t.Fatalf("busy scan status = %q", got.Message)
	}
	server.scanCancel()
	if _, code := server.StartScan(""); code != CodeConflict {
		t.Fatalf("scan accepted during shutdown = %d", code)
	}

	unavailable := newBareServer(env.store, nil, server.currentIndex(), 1)
	if got := unavailable.executeSchedule(context.Background(), "analysis", "test"); got.Message != "分析补跑入队失败" {
		t.Fatalf("unavailable analysis status = %q", got.Message)
	}
	unavailable.cfg = server.cfg
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/api/v1/analysis/backfill", nil)
	request.Header.Set("Authorization", "Bearer admin-token")
	unavailable.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusConflict {
		t.Fatalf("unavailable backfill = %d", response.Code)
	}

	if err := env.store.Close(); err != nil {
		t.Fatal(err)
	}
	_, body := doRequest(t, http.MethodPost, env.server.URL+"/api/v1/analysis/backfill", "admin-token", `{}`)
	if body.Code != CodeInternal {
		t.Fatalf("backfill with unavailable catalog = %+v", body)
	}
}

func TestInvalidSettingsOnStartupFallBackToConfig(t *testing.T) {
	env := newTestEnv(t)
	if err := os.WriteFile(settings.Path(env.srv.cfg.DataDir), []byte(`{"analysis":{"frames":0}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	reopened := New(env.srv.cfg, env.store, env.srv.log)
	defer reopened.Close()
	if reopened.currentSettings() != settings.Default(env.srv.cfg.Analysis) {
		t.Fatal("server did not use startup config after invalid settings")
	}
}
