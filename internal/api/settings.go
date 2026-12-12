package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"vfast/internal/feature"
	"vfast/internal/featurestore"
	"vfast/internal/index"
	"vfast/internal/settings"
)

func (s *Server) currentSettings() settings.Settings {
	s.settingsMu.RLock()
	defer s.settingsMu.RUnlock()
	return s.runtimeSettings
}

func (s *Server) BackfillOnStart() bool {
	return s.currentSettings().Analysis.BackfillOnStart
}

func (s *Server) currentExtractor() *feature.Extractor {
	if s.featureExtract != nil {
		return s.featureExtract
	}
	analysis := s.currentSettings().Analysis
	return feature.NewExtractor(feature.Options{
		FFmpeg:         s.cfg.Analysis.FFmpeg,
		FFprobe:        s.cfg.Analysis.FFprobe,
		Frames:         analysis.Frames,
		Width:          analysis.Width,
		Height:         analysis.Height,
		CommandTimeout: time.Duration(analysis.TimeoutSeconds) * time.Second,
	})
}

func (s *Server) handleSettingsGet(w http.ResponseWriter, r *http.Request) {
	respondOK(w, s.settingsPayload(r))
}

func (s *Server) handleSettingsPut(w http.ResponseWriter, r *http.Request) {
	var value settings.Settings
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10))
	decoder.DisallowUnknownFields()
	err := decoder.Decode(&value)
	if err == nil {
		var extra json.RawMessage
		err = decoder.Decode(&extra)
		if err == io.EOF {
			err = nil
		} else if err == nil {
			err = errors.New("extra JSON value")
		}
	}
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			respondError(w, CodeBodyTooLarge)
		} else {
			respondError(w, CodeInvalidBody)
		}
		return
	}
	value.ApplyPlaybackDefaults()
	value.ApplyBackupDefaults()
	if err := value.Validate(); err != nil {
		respondCode(w, CodeInvalidParam, map[string]string{"error": err.Error()})
		return
	}
	s.settingsWriteMu.Lock()
	defer s.settingsWriteMu.Unlock()
	if err := settings.Save(s.cfg.DataDir, value); err != nil {
		s.log.Warn("save runtime settings failed", "error", err)
		respondCode(w, CodeInternal, map[string]string{
			"error": "无法写入运行时设置，请检查数据目录权限、磁盘空间或只读挂载。",
		})
		return
	}
	s.settingsMu.Lock()
	s.runtimeSettings = value
	s.settingsMu.Unlock()
	if s.transcoder != nil {
		s.transcoder.UpdatePolicy(value.Playback)
	}
	s.configureSchedules(value.Schedules, time.Now())
	if value.Analysis.AutoNew || value.Schedules.Analysis.Enabled {
		s.startAnalysisWorkers()
	}
	respondOK(w, s.settingsPayload(r))
}

func (s *Server) handleAnalysisBackfill(w http.ResponseWriter, r *http.Request) {
	if s.analysis == nil || s.currentIndex() == nil {
		respondError(w, CodeConflict)
		return
	}
	queued, err := s.requestAnalysisBackfill(r.Context(), true)
	if errors.Is(err, featurestore.ErrAnalysisRunning) {
		respondOK(w, map[string]any{"queued": 0, "skipped": "analysis_running"})
		return
	}
	if err != nil {
		s.log.Warn("analysis backfill failed", "error", err)
		respondError(w, CodeInternal)
		return
	}
	respondOK(w, map[string]int{"queued": queued})
}

func (s *Server) settingsPayload(r *http.Request) map[string]any {
	runtime := map[string]any{"analysis_available": s.analysis != nil}
	if ix := s.currentIndex(); ix != nil {
		stats := ix.Stats()
		content := ix.ContentSummary()
		runtime["items"] = stats.Items
		runtime["playable_items"] = content.PlayableItems
		runtime["titles"] = content.Titles
		runtime["people"] = stats.People
		runtime["libraries"] = stats.Libraries
		runtime["analyzed"] = stats.Analyzed
		runtime["types"] = stats.Types
		runtime["index_version"] = ix.Version()
	}
	if lastScan, err := s.store.LastScanAt(r.Context()); err == nil {
		runtime["last_scan_at"] = lastScan
	}
	if s.users != nil {
		if stats, err := s.users.Stats(r.Context()); err == nil {
			runtime["behavior"] = stats
		}
	}
	if s.transcoder != nil {
		runtime["playback"] = s.transcoder.Status()
	}
	if s.analysis != nil {
		ctx := r.Context()
		if stats, err := s.analysis.Stats(ctx); err == nil {
			runtime["feature_total"] = stats.Total
			runtime["feature_ok"] = stats.OK
			runtime["feature_failed"] = stats.Failed
		}
		if pending, err := s.analysis.PendingJobs(ctx); err == nil {
			runtime["pending"] = pending
		}
	}
	now := time.Now()
	zone := now.Location().String()
	if zone == "Local" {
		zone = now.Format("MST")
	}
	level, _ := s.credentialLevel(r)
	return map[string]any{
		"settings":           s.currentSettings(),
		"schedules":          s.scheduleStatuses(),
		"default_similarity": index.DefaultSimilarityWeights(),
		"timezone":           zone + now.Format(" (UTC-07:00)"),
		"runtime":            runtime,
		"can_manage_tokens":  level == accessAdmin,
	}
}
