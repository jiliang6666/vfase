package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"vfast/internal/catalog"
	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/scanner"
)

type scanPathsRequest struct {
	Library   string   `json:"library"`
	LibraryID string   `json:"library_id"`
	Paths     []string `json:"paths"`
}

type scanPathsResponse struct {
	LibraryID  string            `json:"library_id,omitempty"`
	LibraryIDs []string          `json:"library_ids"`
	Stats      catalog.ScanStats `json:"stats"`
	ChangedIDs []string          `json:"changed_ids,omitempty"`
	RemovedIDs []string          `json:"removed_ids,omitempty"`
	Warnings   []scanner.Warning `json:"warnings,omitempty"`
	Items      []model.Item      `json:"items,omitempty"`
}

// handleScanPaths 处理 POST /api/v1/scan/paths，对指定文件或子目录做同步增量扫描并实时更新内存索引。
func (s *Server) handleScanPaths(w http.ResponseWriter, r *http.Request) {
	if contentType := r.Header.Get("Content-Type"); !strings.HasPrefix(strings.ToLower(contentType), "application/json") {
		respondError(w, CodeUnsupportedMedia)
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var body scanPathsRequest
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			respondError(w, CodeBodyTooLarge)
			return
		}
		respondError(w, CodeInvalidBody)
		return
	}
	if len(body.Paths) == 0 {
		respondError(w, CodeMissingParam)
		return
	}

	libraryID := strings.TrimSpace(body.Library)
	if libraryID == "" {
		libraryID = strings.TrimSpace(body.LibraryID)
	}

	groups, code := s.resolveScanPathGroups(libraryID, body.Paths)
	if code != CodeOK {
		respondError(w, code)
		return
	}

	reserved, lockCode := s.acquirePathScanLocks(groups)
	if lockCode != CodeOK {
		respondError(w, lockCode)
		return
	}
	defer s.releasePathScanLocks(reserved)

	scanCtx, cancel := context.WithCancel(s.scanCtx)
	stopCancel := context.AfterFunc(r.Context(), cancel)
	defer func() {
		stopCancel()
		cancel()
	}()

	started := time.Now()
	var (
		totalStats  catalog.ScanStats
		allChanged  []string
		allRemoved  []string
		allWarnings []scanner.Warning
		allItems    []model.Item
		touchedLibs = make([]string, 0, len(groups))
	)
	for _, grp := range groups {
		res, err := s.scanner.ScanPaths(scanCtx, grp.lib, grp.paths)
		if err != nil {
			respondError(w, mapPathScanError(err))
			return
		}
		touchedLibs = append(touchedLibs, grp.lib.ID)
		totalStats.Added += res.Stats.Added
		totalStats.Updated += res.Stats.Updated
		totalStats.Removed += res.Stats.Removed
		totalStats.Skipped += res.Stats.Skipped
		totalStats.Errors += res.Stats.Errors
		allChanged = append(allChanged, res.ChangedIDs...)
		allRemoved = append(allRemoved, res.RemovedIDs...)
		allWarnings = append(allWarnings, res.Warnings...)
		allItems = append(allItems, res.ChangedItems...)

		mutations := buildPathScanMutations(s.currentIndex(), res)
		s.applyItemMutations(mutations)
		if s.analysis != nil && len(res.RemovedIDs) > 0 {
			if delErr := s.analysis.Delete(scanCtx, res.RemovedIDs); delErr != nil {
				s.log.Warn("delete removed item features failed", "error", delErr)
			}
		}
		s.evictItemCaches(res.RemovedIDs)
	}
	totalStats.Elapsed = time.Since(started).Milliseconds()
	sort.Strings(allChanged)
	sort.Strings(allRemoved)

	if scanCtx.Err() == nil && s.currentSettings().Analysis.AutoNew && len(allChanged) > 0 {
		s.enqueueAnalysis(allChanged)
	}

	payload := scanPathsResponse{
		LibraryIDs: touchedLibs,
		Stats:      totalStats,
		ChangedIDs: allChanged,
		RemovedIDs: allRemoved,
		Warnings:   allWarnings,
		Items:      allItems,
	}
	if len(touchedLibs) == 1 {
		payload.LibraryID = touchedLibs[0]
	}
	s.events.Publish("scan.paths.finished", payload)
	respondOK(w, payload)
}

type pathScanGroup struct {
	lib   scanner.Library
	paths []string
}

func (s *Server) resolveScanPathGroups(libraryID string, rawPaths []string) ([]pathScanGroup, int) {
	if s.librarySettings.Load().loadErr != nil {
		return nil, CodeConflict
	}
	cleanedRaw := make([]string, 0, len(rawPaths))
	for _, raw := range rawPaths {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || !filepath.IsAbs(trimmed) {
			return nil, CodeInvalidParam
		}
		cleanedRaw = append(cleanedRaw, trimmed)
	}
	if libraryID != "" {
		cfgLib, ok := s.libraryByID(libraryID)
		if !ok {
			return nil, CodeLibraryNotFound
		}
		if !cfgLib.IsEnabled() {
			return nil, CodeConflict
		}
		lib := scanner.Library{ID: cfgLib.ID, Name: cfgLib.Name, Roots: cfgLib.Roots}
		cleaned := make([]string, 0, len(cleanedRaw))
		for _, trimmed := range cleanedRaw {
			if _, clean, ok := scanner.LongestMatchingRoot(lib.Roots, trimmed); !ok {
				return nil, CodePathUnavailable
			} else {
				cleaned = append(cleaned, clean)
			}
		}
		return []pathScanGroup{{lib: lib, paths: cleaned}}, CodeOK
	}

	enabled := s.scanLibraries("")
	if len(enabled) == 0 {
		return nil, CodeLibraryNotFound
	}
	byLib := make(map[string]*pathScanGroup)
	order := make([]string, 0, len(enabled))
	for _, trimmed := range cleanedRaw {
		bestIdx := -1
		bestLen := -1
		bestClean := ""
		for i, lib := range enabled {
			if root, clean, ok := scanner.LongestMatchingRoot(lib.Roots, trimmed); ok && len(root) > bestLen {
				bestIdx = i
				bestLen = len(root)
				bestClean = clean
			}
		}
		if bestIdx < 0 {
			return nil, CodePathUnavailable
		}
		lib := enabled[bestIdx]
		grp := byLib[lib.ID]
		if grp == nil {
			grp = &pathScanGroup{lib: lib}
			byLib[lib.ID] = grp
			order = append(order, lib.ID)
		}
		grp.paths = append(grp.paths, bestClean)
	}
	sort.Strings(order)
	groups := make([]pathScanGroup, 0, len(order))
	for _, id := range order {
		groups = append(groups, *byLib[id])
	}
	return groups, CodeOK
}

func (s *Server) acquirePathScanLocks(groups []pathScanGroup) ([]string, int) {
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	if s.scanCtx.Err() != nil {
		return nil, CodeConflict
	}
	if _, fullBusy := s.tasks.running[""]; fullBusy {
		return nil, CodeScanRunning
	}
	for _, grp := range groups {
		if _, busy := s.tasks.running[grp.lib.ID]; busy {
			return nil, CodeScanRunning
		}
	}
	reserved := make([]string, 0, len(groups))
	marker := "paths:" + randomID()
	for _, grp := range groups {
		s.tasks.running[grp.lib.ID] = marker
		reserved = append(reserved, grp.lib.ID)
	}
	s.scanWG.Add(1)
	return reserved, CodeOK
}

func (s *Server) releasePathScanLocks(reserved []string) {
	s.tasks.mu.Lock()
	for _, libID := range reserved {
		delete(s.tasks.running, libID)
	}
	s.tasks.mu.Unlock()
	s.scanWG.Done()
}

func buildPathScanMutations(current *index.Index, res scanner.PathScanResult) []index.Mutation {
	mutations := make([]index.Mutation, 0, len(res.RemovedIDs)+len(res.ChangedItems))
	for _, id := range res.RemovedIDs {
		mutations = append(mutations, index.Mutation{DeleteID: id})
	}
	seenPeople := make(map[string]struct{})
	for i := range res.ChangedItems {
		item := &res.ChangedItems[i]
		for _, ref := range item.People {
			if ref.PersonID == "" {
				continue
			}
			if _, seen := seenPeople[ref.PersonID]; seen {
				continue
			}
			seenPeople[ref.PersonID] = struct{}{}
			if current != nil {
				if existing, ok := current.Person(ref.PersonID); ok {
					if ref.Name != "" && existing.Name != ref.Name {
						updated := existing
						updated.Name = ref.Name
						mutations = append(mutations, index.Mutation{Person: &updated})
					}
					continue
				}
			}
			person := model.Person{
				ID:        ref.PersonID,
				Name:      ref.Name,
				UpdatedAt: item.UpdatedAt,
			}
			mutations = append(mutations, index.Mutation{Person: &person})
		}
		mutations = append(mutations, index.Mutation{Upsert: item})
	}
	return mutations
}

func mapPathScanError(err error) int {
	switch {
	case errors.Is(err, scanner.ErrInvalidScanPath):
		return CodeInvalidParam
	case errors.Is(err, scanner.ErrScanPathOutsideRoot), errors.Is(err, scanner.ErrScanPathUnavailable):
		return CodePathUnavailable
	default:
		return CodeScanFailed
	}
}
