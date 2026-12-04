package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"vfast/internal/catalog"
	"vfast/internal/config"
)

func TestHandleHealthReportsDegradedDependencies(t *testing.T) {
	env := newTestEnv(t)
	srv := &Server{
		store:           env.store,
		startupProblems: []string{"tokens: unavailable"},
		log:             slog.Default(),
	}
	srv.index.Store(env.srv.currentIndex())
	rec := httptest.NewRecorder()
	srv.handleHealth(rec, httptest.NewRequest(http.MethodGet, "/health", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("degraded health status = %d, body=%s", rec.Code, rec.Body.String())
	}
	var body envelopeBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Code != CodeInternal || body.Message != "degraded" {
		t.Fatalf("degraded health envelope = %+v", body)
	}
	var payload struct {
		Status     string            `json:"status"`
		Components map[string]string `json:"components"`
		Problems   []string          `json:"problems"`
	}
	if err := json.Unmarshal(body.Data, &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Status != "degraded" || payload.Components["users"] != "unavailable" ||
		payload.Components["tokens"] != "unavailable" || payload.Components["analysis"] != "unavailable" ||
		len(payload.Problems) != 1 || payload.Problems[0] != "tokens: unavailable" {
		t.Fatalf("degraded health payload = %+v", payload)
	}
}

func TestStartupErrorAndReloadFeaturesWithoutDependencies(t *testing.T) {
	boom := errors.New("startup boom")
	if got := (&Server{startupErr: boom}).StartupError(); got != boom {
		t.Fatalf("startup error = %v", got)
	}
	if err := (&Server{}).reloadFeatures(context.Background()); err != nil {
		t.Fatalf("reload without analysis = %v", err)
	}

	env := newTestEnv(t)
	ix := env.srv.currentIndex()
	if ix == nil {
		t.Fatal("test index is nil")
	}
	env.srv.index.Store(nil)
	if err := env.srv.reloadFeatures(context.Background()); err != nil {
		t.Fatalf("reload without index = %v", err)
	}
	env.srv.index.Store(ix)
	if err := env.srv.reloadFeatures(context.Background()); err != nil {
		t.Fatalf("reload with dependencies = %v", err)
	}
	if err := env.srv.analysis.Close(); err != nil {
		t.Fatal(err)
	}
	if err := env.srv.reloadFeatures(context.Background()); err == nil {
		t.Fatal("reload with closed analysis store should fail")
	}
}

func TestRecommendationHandlersReportMissingOrClosedStore(t *testing.T) {
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	missing := &Server{log: logger}
	req := httptest.NewRequest(http.MethodGet, "/?limit=10", nil)
	rec := httptest.NewRecorder()
	missing.handleNativeRecommendationFeedback(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("missing feedback store status = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	missing.handleNativeRecommendationFeedbackRebuild(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("missing rebuild store status = %d", rec.Code)
	}

	env := newTestEnv(t)
	rec = httptest.NewRecorder()
	env.srv.handleNativeRecommendationFeedback(rec, httptest.NewRequest(http.MethodGet, "/?limit=bad", nil))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid feedback limit status = %d", rec.Code)
	}
	if err := env.srv.users.Close(); err != nil {
		t.Fatal(err)
	}
	rec = httptest.NewRecorder()
	env.srv.handleNativeRecommendationFeedback(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("closed feedback store status = %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	env.srv.handleNativeRecommendationFeedbackRebuild(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("closed rebuild store status = %d", rec.Code)
	}
}

func TestDashboardUsersReportsHistoryFailure(t *testing.T) {
	env := newTestEnv(t)
	execUserStoreSQL(t, env, `DROP TABLE jellyfin_history_users`)
	resp, body := doRequest(t, http.MethodGet, env.server.URL+"/api/v1/users", "read-token", "")
	if resp.StatusCode != http.StatusInternalServerError || body.Code != CodeInternal {
		t.Fatalf("users history failure = %d/%d", resp.StatusCode, body.Code)
	}
}

func TestNewContextReportsStorageStartupFailures(t *testing.T) {
	dir := t.TempDir()
	dataFile := filepath.Join(dir, "not-a-directory")
	if err := os.WriteFile(dataFile, []byte("file"), 0o600); err != nil {
		t.Fatal(err)
	}
	store, err := catalog.Open(filepath.Join(dir, "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := NewContext(context.Background(), config.Config{DataDir: dataFile}, store, logger)
	defer srv.Close()
	if srv.StartupError() == nil {
		t.Fatal("invalid data directory should produce a startup error")
	}
	if srv.analysis != nil || srv.tokens != nil || srv.users != nil {
		t.Fatalf("failed stores should remain nil: analysis=%v tokens=%v users=%v", srv.analysis, srv.tokens, srv.users)
	}
	if len(srv.startupProblems) == 0 {
		t.Fatal("startup problems should be reported")
	}
}
