package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"vfast/internal/config"
	"vfast/internal/index"
	"vfast/internal/model"
)

type duplicateCleanupPlanRequest struct {
	Library       string   `json:"library"`
	KeepItemID    string   `json:"keep_item_id"`
	DeleteItemIDs []string `json:"delete_item_ids"`
}

// handleDuplicates 处理 GET /api/v1/duplicates。
//
// 权限：read。支持 library、mode(all|visual|metadata)、min_score(0.5–1.0)、
// max_phash_distance(0–32)、limit(1–200)、offset(>=0)。
func (s *Server) handleDuplicates(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	query := r.URL.Query()
	libraries := splitCSV(query.Get("library"))
	for _, libID := range libraries {
		if _, ok := s.libraryByID(libID); !ok {
			respondError(w, CodeLibraryNotFound)
			return
		}
	}
	mode := strings.ToLower(strings.TrimSpace(query.Get("mode")))
	switch mode {
	case "", "all", "visual", "metadata":
	default:
		respondError(w, CodeInvalidParam)
		return
	}
	minScore := 0.90
	if raw := query.Get("min_score"); raw != "" {
		v, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		if v < 0.5 || v > 1.0 {
			respondError(w, CodeOutOfRange)
			return
		}
		minScore = v
	}
	maxPhash := 8
	if raw := query.Get("max_phash_distance"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		if v < 0 || v > 32 {
			respondError(w, CodeOutOfRange)
			return
		}
		maxPhash = v
	}
	limit := 50
	if raw := query.Get("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		if v < 1 || v > 200 {
			respondError(w, CodeOutOfRange)
			return
		}
		limit = v
	}
	offset := 0
	if raw := query.Get("offset"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		if v < 0 {
			respondError(w, CodeOutOfRange)
			return
		}
		offset = v
	}

	report := ix.FindDuplicates(index.DuplicateOptions{
		LibraryIDs:       libraries,
		Mode:             mode,
		MinVisualScore:   minScore,
		MaxPhashDistance: maxPhash,
	})
	groups := report.Groups
	if offset >= len(groups) {
		groups = []index.DuplicateGroup{}
	} else {
		end := min(offset+limit, len(groups))
		groups = groups[offset:end]
	}
	respondOK(w, map[string]any{
		"groups":                groups,
		"total_groups":          report.TotalGroups,
		"total_duplicate_items": report.TotalDuplicateItems,
		"reclaimable_bytes":     report.ReclaimableBytes,
		"series_candidates":     report.SeriesCandidates,
		"offset":                offset,
		"limit":                 limit,
	})
}

// handleDuplicateCleanupPlan 处理 POST /api/v1/duplicates/cleanup-plan。
//
// 权限：admin Bearer。为待清理的重复条目生成两阶段文件维护计划，
// 返回的计划需由调用方确认后通过 POST /api/v1/plans/{id}/apply 执行。
func (s *Server) handleDuplicateCleanupPlan(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if contentType != "application/json" {
		respondError(w, CodeUnsupportedMedia)
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	var req *duplicateCleanupPlanRequest
	err := decoder.Decode(&req)
	if err == nil {
		if trailing := decoder.Decode(new(json.RawMessage)); trailing != io.EOF {
			if trailing == nil {
				trailing = errors.New("extra JSON value")
			}
			err = trailing
		}
	}
	if err != nil || req == nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			respondError(w, CodeBodyTooLarge)
		} else {
			respondError(w, CodeInvalidBody)
		}
		return
	}
	if len(req.DeleteItemIDs) == 0 {
		respondError(w, CodeMissingParam)
		return
	}
	if len(req.DeleteItemIDs) > 128 {
		respondError(w, CodeOutOfRange)
		return
	}
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	if req.KeepItemID != "" {
		if _, ok := ix.Item(req.KeepItemID); !ok {
			respondError(w, CodeNotFound)
			return
		}
		if slices.Contains(req.DeleteItemIDs, req.KeepItemID) {
			respondCode(w, CodeInvalidParam, map[string]string{"error": "keep_item_id 不能同时出现在 delete_item_ids 中。"})
			return
		}
	}

	libraryID := strings.TrimSpace(req.Library)
	seen := make(map[string]struct{}, len(req.DeleteItemIDs))
	steps := make([]maintenanceInput, 0, len(req.DeleteItemIDs))
	for _, id := range req.DeleteItemIDs {
		id = strings.TrimSpace(id)
		if id == "" {
			respondError(w, CodeInvalidParam)
			return
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		item, ok := ix.Item(id)
		if !ok {
			respondError(w, CodeNotFound)
			return
		}
		if libraryID == "" {
			libraryID = item.LibraryID
		} else if item.LibraryID != libraryID {
			respondCode(w, CodeInvalidParam, map[string]string{"error": "同一次清理计划仅支持单个媒体库内的条目。"})
			return
		}
		steps = append(steps, maintenanceInput{
			Kind:   "delete_duplicate",
			ItemID: id,
		})
	}

	plan, code := s.previewMaintenance(r.Context(), maintenanceRequest{
		Library: libraryID,
		Steps:   steps,
	})
	if code != CodeOK {
		respondError(w, code)
		return
	}
	plan.actor = s.maintenanceActor(r)
	if err := s.saveMaintenancePlan(r.Context(), plan); err != nil {
		s.log.Error("save duplicate cleanup plan", "error", err)
		respondError(w, CodeInternal)
		return
	}
	respondOK(w, plan)
}

func (s *Server) expandDeleteDuplicate(ctx context.Context, item model.Item, lib config.Library, step maintenanceStep, entries []fs.DirEntry) []maintenanceStep {
	root := step.meta.SourceRoot
	folder := filepath.Dir(item.Path)
	stem := strings.TrimSuffix(filepath.Base(item.Path), filepath.Ext(item.Path))

	knownVideos := map[string]bool{filepath.Clean(item.Path): true}
	for _, source := range item.Sources {
		if source.Path != "" {
			knownVideos[filepath.Clean(source.Path)] = true
		}
	}
	dedicated := folder != root && item.Type == model.TypeMovie
	for _, entry := range entries {
		if entry.IsDir() || knownVideos[filepath.Join(folder, entry.Name())] {
			continue
		}
		if maintenanceIsVideo(entry.Name()) {
			dedicated = false
			break
		}
	}
	if dedicated {
		step.From = folder
		step.To = ""
		step.meta.Note = "清理重复影片目录及附属文件"
		return []maintenanceStep{s.inspectMaintenanceStep(ctx, step, lib, lib)}
	}

	paths := make([]string, 0, len(knownVideos)+4)
	for path := range knownVideos {
		paths = append(paths, path)
	}
	slices.Sort(paths)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		full := filepath.Join(folder, entry.Name())
		if knownVideos[full] {
			continue
		}
		if maintenanceRelated(entry.Name(), stem) != "" {
			paths = append(paths, full)
		}
	}
	steps := make([]maintenanceStep, 0, len(paths))
	for _, path := range paths {
		candidate := step
		candidate.From = path
		candidate.To = ""
		candidate.meta.Note = "清理重复影片文件"
		steps = append(steps, s.inspectMaintenanceStep(ctx, candidate, lib, lib))
	}
	return steps
}
