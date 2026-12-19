package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"vfast/internal/config"
)

const (
	librarySettingsFilename    = "libraries.json"
	librarySettingsLoadMessage = "无法读取 libraries.json，请检查媒体库配置后重启服务。"
)

type librarySettings struct {
	overrides []config.Library
	deleted   map[string]struct{}
	effective []config.Library
	loadErr   error
}

type librarySettingsRecord struct {
	ID        string   `json:"id"`
	Name      string   `json:"name,omitempty"`
	Enabled   *bool    `json:"enabled,omitempty"`
	Roots     []string `json:"roots,omitempty"`
	CoverMode string   `json:"cover_mode,omitempty"`
	Deleted   bool     `json:"deleted,omitempty"`
}

type librarySettingsInput struct {
	Name      string   `json:"name"`
	Enabled   *bool    `json:"enabled"`
	Roots     []string `json:"roots"`
	CoverMode string   `json:"cover_mode,omitempty"`
}

func upsertLibrary(libraries []config.Library, value config.Library) []config.Library {
	for i, library := range libraries {
		if library.ID == value.ID {
			libraries[i] = value
			return libraries
		}
	}
	return append(libraries, value)
}

func removeLibrary(libraries []config.Library, id string) []config.Library {
	out := make([]config.Library, 0, len(libraries))
	for _, library := range libraries {
		if library.ID != id {
			out = append(out, library)
		}
	}
	return out
}

func cloneDeletedLibraries(values map[string]struct{}) map[string]struct{} {
	cloned := make(map[string]struct{}, len(values))
	for id := range values {
		cloned[id] = struct{}{}
	}
	return cloned
}

func mergeLibraries(base, overrides []config.Library, deleted map[string]struct{}) []config.Library {
	merged := make([]config.Library, 0, len(base)+len(overrides))
	for _, library := range base {
		if _, removed := deleted[library.ID]; !removed {
			merged = append(merged, library)
		}
	}
	for _, library := range overrides {
		if _, removed := deleted[library.ID]; removed {
			continue
		}
		merged = upsertLibrary(merged, library)
	}
	return merged
}

func (s *Server) loadLibrarySettings() *librarySettings {
	value := &librarySettings{
		effective: s.cfg.Libraries,
		deleted:   make(map[string]struct{}),
	}
	raw, err := os.ReadFile(filepath.Join(s.cfg.DataDir, librarySettingsFilename))
	if errors.Is(err, os.ErrNotExist) {
		return value
	}
	if err == nil {
		var records []librarySettingsRecord
		err = json.Unmarshal(raw, &records)
		if err == nil {
			seen := make(map[string]struct{}, len(records))
			for _, record := range records {
				if _, duplicate := seen[record.ID]; duplicate {
					err = errors.New("媒体库设置中存在重复 ID")
					break
				}
				seen[record.ID] = struct{}{}
				if record.Deleted {
					value.deleted[record.ID] = struct{}{}
					continue
				}
				value.overrides = append(value.overrides, config.Library{
					ID: record.ID, Name: record.Name, Enabled: record.Enabled, Roots: record.Roots, CoverMode: record.CoverMode,
				})
			}
		}
	}
	if err == nil {
		err = config.ValidateLibraries(value.overrides)
	}
	if err == nil {
		merged := mergeLibraries(value.effective, value.overrides, value.deleted)
		if err = config.ValidateLibraries(merged); err == nil {
			value.effective = merged
			return value
		}
	}
	value.loadErr = err
	s.log.Warn("load library settings failed", "error", err)
	return value
}

func saveLibrarySettings(dataDir string, overrides []config.Library, deleted map[string]struct{}) error {
	records := make([]librarySettingsRecord, 0, len(overrides)+len(deleted))
	for _, library := range overrides {
		records = append(records, librarySettingsRecord{
			ID: library.ID, Name: library.Name, Enabled: library.Enabled, Roots: library.Roots, CoverMode: library.CoverMode,
		})
	}
	ids := make([]string, 0, len(deleted))
	for id := range deleted {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		records = append(records, librarySettingsRecord{ID: id, Deleted: true})
	}
	raw, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(dataDir, ".libraries-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(append(raw, '\n'))
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(dataDir, librarySettingsFilename))
}

func (s *Server) currentLibraries() []config.Library {
	return s.librarySettings.Load().effective
}

type librarySettingsView struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Enabled   bool     `json:"enabled"`
	Roots     []string `json:"roots"`
	CoverMode string   `json:"cover_mode"`
}

func libraryViews(libraries []config.Library) []librarySettingsView {
	items := make([]librarySettingsView, 0, len(libraries))
	for _, library := range libraries {
		items = append(items, librarySettingsView{
			ID: library.ID, Name: library.Name, Enabled: library.IsEnabled(),
			Roots: append([]string{}, library.Roots...), CoverMode: library.EffectiveCoverMode(),
		})
	}
	return items
}

func respondLibrarySettings(w http.ResponseWriter, libraries []config.Library) {
	items := libraryViews(libraries)
	respondOK(w, map[string]any{"libraries": items})
}

func (s *Server) handleLibrarySettingsGet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	s.tasks.mu.Lock()
	value := s.librarySettings.Load()
	if value.loadErr != nil {
		s.tasks.mu.Unlock()
		respondCode(w, CodeInternal, map[string]string{"error": librarySettingsLoadMessage})
		return
	}
	progress := make(map[string]LibraryScanProgress, len(value.effective))
	for _, library := range value.effective {
		if snapshot, ok := s.tasks.libraryProgress[library.ID]; ok {
			progress[library.ID] = snapshot
		}
	}
	libraries := libraryViews(value.effective)
	s.tasks.mu.Unlock()
	respondOK(w, map[string]any{"libraries": libraries, "scan_progress": progress})
}

func (s *Server) handleLibrarySettingsPut(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	var input *librarySettingsInput
	err := decoder.Decode(&input)
	if err == nil {
		var extra json.RawMessage
		err = decoder.Decode(&extra)
		if err == io.EOF {
			err = nil
		} else if err == nil {
			err = errors.New("extra JSON value")
		}
	}
	if err != nil || input == nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			respondError(w, CodeBodyTooLarge)
		} else {
			respondError(w, CodeInvalidBody)
		}
		return
	}
	name := strings.TrimSpace(input.Name)
	if name == "" || len(input.Roots) == 0 {
		respondCode(w, CodeInvalidParam, map[string]string{"error": "请输入媒体库名称和至少一个目录。"})
		return
	}
	for i, root := range input.Roots {
		input.Roots[i] = filepath.Clean(root)
	}
	library := config.Library{
		ID:        r.PathValue("id"),
		Name:      name,
		Enabled:   input.Enabled,
		Roots:     input.Roots,
		CoverMode: strings.TrimSpace(input.CoverMode),
	}
	libraries, code, detail := s.updateLibrarySettings(library)
	switch {
	case code == CodeOK:
		respondLibrarySettings(w, libraries)
	case detail != "":
		respondCode(w, code, map[string]string{"error": detail})
	default:
		respondError(w, code)
	}
}

func (s *Server) handleLibrarySettingsDelete(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	libraries, deletedItems, code, detail := s.deleteLibrarySettings(r.Context(), r.PathValue("id"))
	switch {
	case code == CodeOK:
		respondOK(w, map[string]any{"libraries": libraryViews(libraries), "deleted_items": deletedItems})
	case detail != "":
		respondCode(w, code, map[string]string{"error": detail})
	default:
		respondError(w, code)
	}
}

func (s *Server) updateLibrarySettings(library config.Library) ([]config.Library, int, string) {
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	if len(s.tasks.running) != 0 || s.scanCtx.Err() != nil {
		return nil, CodeConflict, "等待正在运行的扫描结束后再保存。"
	}
	current := s.librarySettings.Load()
	if current.loadErr != nil {
		return nil, CodeInternal, librarySettingsLoadMessage
	}
	existing, exists := s.libraryByID(library.ID)
	if library.Enabled == nil && exists {
		library.Enabled = existing.Enabled
	}
	if library.CoverMode == "" && exists {
		library.CoverMode = existing.CoverMode
	}
	overrides := upsertLibrary(slices.Clone(current.overrides), library)
	deleted := cloneDeletedLibraries(current.deleted)
	delete(deleted, library.ID)
	merged := mergeLibraries(s.cfg.Libraries, overrides, deleted)
	if err := config.ValidateLibraries(merged); err != nil {
		return nil, CodeInvalidParam, err.Error()
	}
	if err := saveLibrarySettings(s.cfg.DataDir, overrides, deleted); err != nil {
		s.log.Warn("save library settings failed", "error", err)
		return nil, CodeInternal, "无法写入媒体库设置，请检查数据目录权限、磁盘空间或只读挂载。"
	}
	if !exists || existing.IsEnabled() != library.IsEnabled() || !slices.Equal(existing.Roots, library.Roots) {
		delete(s.tasks.libraryProgress, library.ID)
	}
	s.librarySettings.Store(&librarySettings{overrides: overrides, deleted: deleted, effective: merged})
	s.librarySettingsRev.Add(1)
	return merged, CodeOK, ""
}

// deleteLibrarySettings 删除媒体库配置与全部派生索引。
//
// catalog.db 是派生数据，删除后可通过重新创建同名媒体库并扫描恢复；
// 磁盘上的媒体、sidecar 与图片文件不会被删除。
func (s *Server) deleteLibrarySettings(ctx context.Context, id string) ([]config.Library, int, int, string) {
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	if len(s.tasks.running) != 0 || s.scanCtx.Err() != nil {
		return nil, 0, CodeConflict, "等待正在运行的扫描结束后再删除。"
	}
	current := s.librarySettings.Load()
	if current.loadErr != nil {
		return nil, 0, CodeInternal, librarySettingsLoadMessage
	}
	if _, ok := s.libraryByID(id); !ok {
		return nil, 0, CodeLibraryNotFound, ""
	}

	operationCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	itemIDs, err := s.scanner.DeleteLibrary(operationCtx, id)
	if err != nil {
		s.log.Warn("delete library data failed", "library", id, "error", err)
		return nil, 0, CodeInternal, ""
	}

	overrides := removeLibrary(slices.Clone(current.overrides), id)
	deleted := cloneDeletedLibraries(current.deleted)
	deleted[id] = struct{}{}
	if err := saveLibrarySettings(s.cfg.DataDir, overrides, deleted); err != nil {
		s.log.Warn("save library settings failed", "library", id, "error", err)
		if reloadErr := s.ReloadIndex(operationCtx); reloadErr != nil {
			s.log.Warn("reload index after failed library delete failed", "error", reloadErr)
		}
		return nil, 0, CodeInternal, "无法写入媒体库设置，请检查数据目录权限、磁盘空间或只读挂载。"
	}
	effective := mergeLibraries(s.cfg.Libraries, overrides, deleted)
	s.librarySettings.Store(&librarySettings{overrides: overrides, deleted: deleted, effective: effective})
	s.librarySettingsRev.Add(1)
	delete(s.tasks.libraryProgress, id)

	if s.analysis != nil && len(itemIDs) > 0 {
		if err := s.analysis.Delete(operationCtx, itemIDs); err != nil {
			s.log.Warn("delete removed library features failed", "library", id, "error", err)
		}
	}
	s.evictItemCaches(itemIDs)
	s.removeLibraryCustomCovers(id)
	if err := s.ReloadIndex(operationCtx); err != nil {
		s.log.Warn("reload index after library delete failed", "library", id, "error", err)
		return nil, len(itemIDs), CodeInternal, ""
	}
	return effective, len(itemIDs), CodeOK, ""
}
