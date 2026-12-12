package api

import (
	"io/fs"
	"net/http"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"

	"vfast/internal/config"
	"vfast/internal/model"
)

type storageRootSummary struct {
	Path       string `json:"path"`
	Accessible bool   `json:"accessible"`
	TotalBytes int64  `json:"total_bytes,omitempty"`
	FreeBytes  int64  `json:"free_bytes,omitempty"`
	UsedBytes  int64  `json:"used_bytes,omitempty"`
	MediaBytes int64  `json:"media_bytes"`
	ItemCount  int    `json:"item_count"`
	Error      string `json:"error,omitempty"`
}

type storageLibrarySummary struct {
	LibraryID        string               `json:"library_id"`
	Name             string               `json:"name"`
	Enabled          bool                 `json:"enabled"`
	ItemCount        int                  `json:"item_count"`
	MediaSourceCount int                  `json:"media_source_count"`
	MediaBytes       int64                `json:"media_bytes"`
	Roots            []storageRootSummary `json:"roots"`
}

type storageLargeItem struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Type         string `json:"type"`
	LibraryID    string `json:"library_id"`
	Path         string `json:"path"`
	SizeBytes    int64  `json:"size_bytes"`
	Container    string `json:"container,omitempty"`
	RuntimeTicks int64  `json:"runtime_ticks,omitempty"`
}

type orphanMediaEntry struct {
	ID            string   `json:"id"`
	Name          string   `json:"name"`
	Type          string   `json:"type"`
	LibraryID     string   `json:"library_id"`
	Path          string   `json:"path"`
	SizeBytes     int64    `json:"size_bytes"`
	MissingFields []string `json:"missing_fields,omitempty"`
}

type orphanSidecarEntry struct {
	LibraryID string `json:"library_id"`
	RootPath  string `json:"root_path"`
	Path      string `json:"path"`
	SizeBytes int64  `json:"size_bytes"`
	Kind      string `json:"kind"`
}

type healthWarning struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Path    string `json:"path,omitempty"`
}

// handleDiagnosticsStorage 处理 GET /api/v1/diagnostics/storage。
//
// 权限：read。返回各媒体库与根目录的磁盘空间、媒体占用以及体积最大的条目排行。
func (s *Server) handleDiagnosticsStorage(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	query := r.URL.Query()
	filterLib := strings.TrimSpace(query.Get("library"))
	libs, code := s.resolveDiagnosticLibraries(filterLib)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	topLimit := 20
	if raw := query.Get("top_limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		if v < 1 || v > 200 {
			respondError(w, CodeOutOfRange)
			return
		}
		topLimit = v
	}

	libSet := make(map[string]struct{}, len(libs))
	for _, lib := range libs {
		libSet[lib.ID] = struct{}{}
	}

	type rootAgg struct {
		bytes int64
		items int
	}
	type libAgg struct {
		bytes   int64
		items   int
		sources int
		roots   map[string]*rootAgg
	}
	aggs := make(map[string]*libAgg, len(libs))
	for _, lib := range libs {
		aggs[lib.ID] = &libAgg{roots: make(map[string]*rootAgg, len(lib.Roots))}
	}

	allItems := ix.AllItems()
	largest := make([]storageLargeItem, 0, min(len(allItems), topLimit*2))
	var totalMediaBytes int64
	totalItems := 0
	totalSources := 0

	for _, item := range allItems {
		if item.IsTVContainer() || item.Path == "" {
			continue
		}
		if _, ok := libSet[item.LibraryID]; !ok {
			continue
		}
		size := diagnosticItemSize(item)
		sourceCount := len(item.Sources)
		if sourceCount == 0 {
			sourceCount = 1
		}
		totalMediaBytes += size
		totalItems++
		totalSources += sourceCount

		agg := aggs[item.LibraryID]
		agg.bytes += size
		agg.items++
		agg.sources += sourceCount
		rootKey := filepath.Clean(item.RootPath)
		ra := agg.roots[rootKey]
		if ra == nil {
			ra = &rootAgg{}
			agg.roots[rootKey] = ra
		}
		ra.bytes += size
		ra.items++

		largest = append(largest, storageLargeItem{
			ID:           item.ID,
			Name:         item.Name,
			Type:         item.Type,
			LibraryID:    item.LibraryID,
			Path:         item.Path,
			SizeBytes:    size,
			Container:    item.Container,
			RuntimeTicks: item.RuntimeTicks,
		})
	}

	sort.Slice(largest, func(i, j int) bool {
		if largest[i].SizeBytes != largest[j].SizeBytes {
			return largest[i].SizeBytes > largest[j].SizeBytes
		}
		return largest[i].ID < largest[j].ID
	})
	if len(largest) > topLimit {
		largest = largest[:topLimit]
	}

	libSummaries := make([]storageLibrarySummary, 0, len(libs))
	for _, lib := range libs {
		agg := aggs[lib.ID]
		roots := make([]storageRootSummary, 0, len(lib.Roots))
		for _, root := range lib.Roots {
			clean := filepath.Clean(root)
			rs := storageRootSummary{Path: clean}
			if ra := agg.roots[clean]; ra != nil {
				rs.MediaBytes = ra.bytes
				rs.ItemCount = ra.items
			}
			total, free, err := statfsVolume(clean)
			if err != nil {
				rs.Accessible = false
				rs.Error = err.Error()
			} else {
				rs.Accessible = true
				rs.TotalBytes = total
				rs.FreeBytes = free
				if total >= free {
					rs.UsedBytes = total - free
				}
			}
			roots = append(roots, rs)
		}
		libSummaries = append(libSummaries, storageLibrarySummary{
			LibraryID:        lib.ID,
			Name:             lib.Name,
			Enabled:          lib.IsEnabled(),
			ItemCount:        agg.items,
			MediaSourceCount: agg.sources,
			MediaBytes:       agg.bytes,
			Roots:            roots,
		})
	}

	respondOK(w, map[string]any{
		"libraries":           libSummaries,
		"total_media_bytes":   totalMediaBytes,
		"total_items":         totalItems,
		"total_media_sources": totalSources,
		"largest_items":       largest,
	})
}

// handleDiagnosticsHealth 处理 GET /api/v1/diagnostics/health。
//
// 权限：read。返回媒体库元数据完整度统计、孤儿媒体文件（无 sidecar）与孤儿 sidecar（无视频）。
func (s *Server) handleDiagnosticsHealth(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	query := r.URL.Query()
	filterLib := strings.TrimSpace(query.Get("library"))
	libs, code := s.resolveDiagnosticLibraries(filterLib)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	limit := 50
	if raw := query.Get("limit"); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		if v < 1 || v > 500 {
			respondError(w, CodeOutOfRange)
			return
		}
		limit = v
	}
	includeOrphanSidecars := true
	if raw := strings.TrimSpace(query.Get("include_orphan_sidecars")); raw != "" {
		parsed, err := strconv.ParseBool(raw)
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		includeOrphanSidecars = parsed
	}

	libSet := make(map[string]struct{}, len(libs))
	for _, lib := range libs {
		libSet[lib.ID] = struct{}{}
	}

	totalItems := 0
	completeItems := 0
	incompleteItems := 0
	missingByField := make(map[string]int)
	orphanMedia := make([]orphanMediaEntry, 0)

	for _, item := range ix.AllItems() {
		if item.IsTVContainer() || item.Path == "" {
			continue
		}
		if _, ok := libSet[item.LibraryID]; !ok {
			continue
		}
		totalItems++
		missing := model.MissingFields(item)
		if len(missing) == 0 {
			completeItems++
		} else {
			incompleteItems++
			for _, field := range missing {
				missingByField[field]++
			}
		}
		if strings.TrimSpace(item.NFOPath) == "" {
			orphanMedia = append(orphanMedia, orphanMediaEntry{
				ID:            item.ID,
				Name:          item.Name,
				Type:          item.Type,
				LibraryID:     item.LibraryID,
				Path:          item.Path,
				SizeBytes:     diagnosticItemSize(item),
				MissingFields: missing,
			})
		}
	}
	sort.Slice(orphanMedia, func(i, j int) bool {
		return orphanMedia[i].Path < orphanMedia[j].Path
	})
	orphanMediaCount := len(orphanMedia)
	if len(orphanMedia) > limit {
		orphanMedia = orphanMedia[:limit]
	}

	orphanSidecars := make([]orphanSidecarEntry, 0)
	warnings := make([]healthWarning, 0)
	if includeOrphanSidecars {
		for _, lib := range libs {
			for _, root := range lib.Roots {
				found, warn := scanOrphanSidecars(lib.ID, filepath.Clean(root))
				orphanSidecars = append(orphanSidecars, found...)
				if warn != nil {
					warnings = append(warnings, *warn)
				}
			}
		}
	}
	sort.Slice(orphanSidecars, func(i, j int) bool {
		return orphanSidecars[i].Path < orphanSidecars[j].Path
	})
	orphanSidecarCount := len(orphanSidecars)
	if len(orphanSidecars) > limit {
		orphanSidecars = orphanSidecars[:limit]
	}

	payload := map[string]any{
		"summary": map[string]any{
			"total_items":          totalItems,
			"complete_items":       completeItems,
			"incomplete_items":     incompleteItems,
			"orphan_media_count":   orphanMediaCount,
			"orphan_sidecar_count": orphanSidecarCount,
			"missing_by_field":     missingByField,
		},
		"orphan_media":    orphanMedia,
		"orphan_sidecars": orphanSidecars,
	}
	if len(warnings) > 0 {
		payload["warnings"] = warnings
	}
	respondOK(w, payload)
}

func (s *Server) resolveDiagnosticLibraries(filterLib string) ([]config.Library, int) {
	if filterLib != "" {
		lib, ok := s.libraryByID(filterLib)
		if !ok {
			return nil, CodeLibraryNotFound
		}
		return []config.Library{lib}, CodeOK
	}
	return s.currentLibraries(), CodeOK
}

func diagnosticItemSize(item model.Item) int64 {
	if len(item.Sources) == 0 {
		return item.SizeBytes
	}
	var sum int64
	for _, src := range item.Sources {
		sum += src.Size
	}
	if sum > 0 {
		return sum
	}
	return item.SizeBytes
}

func statfsVolume(path string) (totalBytes, freeBytes int64, err error) {
	var st unix.Statfs_t
	if err := unix.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	return int64(st.Blocks) * int64(st.Bsize), int64(st.Bavail) * int64(st.Bsize), nil
}

func scanOrphanSidecars(libraryID, root string) ([]orphanSidecarEntry, *healthWarning) {
	type dirInfo struct {
		hasVideo bool
		hasSub   bool
		sidecars []orphanSidecarEntry
	}
	dirs := make(map[string]*dirInfo)
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if path == root {
				return walkErr
			}
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			if path != root && strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			if _, ok := dirs[path]; !ok {
				dirs[path] = &dirInfo{}
			}
			if path != root {
				parent := filepath.Dir(path)
				if p := dirs[parent]; p != nil {
					p.hasSub = true
				}
			}
			return nil
		}
		if strings.HasPrefix(name, ".") {
			return nil
		}
		dir := filepath.Dir(path)
		info := dirs[dir]
		if info == nil {
			info = &dirInfo{}
			dirs[dir] = info
		}
		if maintenanceIsVideo(name) {
			info.hasVideo = true
			return nil
		}
		lower := strings.ToLower(name)
		var kind string
		switch {
		case strings.HasSuffix(lower, ".nfo"):
			kind = "nfo"
		case strings.HasSuffix(lower, ".vfast.json"):
			kind = "json"
		default:
			return nil
		}
		var size int64
		if fi, statErr := d.Info(); statErr == nil {
			size = fi.Size()
		}
		info.sidecars = append(info.sidecars, orphanSidecarEntry{
			LibraryID: libraryID,
			RootPath:  root,
			Path:      path,
			SizeBytes: size,
			Kind:      kind,
		})
		return nil
	})
	if err != nil {
		return nil, &healthWarning{
			Code:    CodePathUnavailable,
			Message: codeMessages[CodePathUnavailable],
			Path:    root,
		}
	}

	var orphans []orphanSidecarEntry
	for _, info := range dirs {
		if info.hasVideo || len(info.sidecars) == 0 {
			continue
		}
		for _, sc := range info.sidecars {
			// tvshow.nfo / season.nfo sitting in a parent folder with subdirectories is normal.
			base := strings.ToLower(filepath.Base(sc.Path))
			if info.hasSub && (base == "tvshow.nfo" || base == "season.nfo") {
				continue
			}
			orphans = append(orphans, sc)
		}
	}
	return orphans, nil
}
