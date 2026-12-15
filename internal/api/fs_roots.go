package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/text/unicode/norm"

	"vfast/internal/config"
)

const (
	workspaceRootsFilename    = "workspace_roots.json"
	workspaceRootsLoadMessage = "无法读取 workspace_roots.json，请检查工作目录配置后重启服务。"
)

type workspaceRootSettings struct {
	overrides []config.WorkspaceRoot
	deleted   map[string]struct{}
	effective []config.WorkspaceRoot
	loadErr   error
}

type workspaceRootRecord struct {
	ID      string `json:"id"`
	Name    string `json:"name,omitempty"`
	Path    string `json:"path,omitempty"`
	Deleted bool   `json:"deleted,omitempty"`
}

type workspaceRootInput struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

type fsRootView struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Path      string `json:"path"`
	Kind      string `json:"kind"`
	LibraryID string `json:"library_id,omitempty"`
	Exists    bool   `json:"exists"`
}

type workspaceRootView struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	Path   string `json:"path"`
	Exists bool   `json:"exists"`
}

func upsertWorkspaceRoot(roots []config.WorkspaceRoot, value config.WorkspaceRoot) []config.WorkspaceRoot {
	for i, root := range roots {
		if root.ID == value.ID {
			roots[i] = value
			return roots
		}
	}
	return append(roots, value)
}

func removeWorkspaceRoot(roots []config.WorkspaceRoot, id string) []config.WorkspaceRoot {
	out := make([]config.WorkspaceRoot, 0, len(roots))
	for _, root := range roots {
		if root.ID != id {
			out = append(out, root)
		}
	}
	return out
}

func mergeWorkspaceRoots(base, overrides []config.WorkspaceRoot, deleted map[string]struct{}) []config.WorkspaceRoot {
	merged := make([]config.WorkspaceRoot, 0, len(base)+len(overrides))
	for _, root := range base {
		if _, removed := deleted[root.ID]; !removed {
			merged = append(merged, root)
		}
	}
	for _, root := range overrides {
		if _, removed := deleted[root.ID]; removed {
			continue
		}
		merged = upsertWorkspaceRoot(merged, root)
	}
	return merged
}

func (s *Server) loadWorkspaceRootSettings() *workspaceRootSettings {
	value := &workspaceRootSettings{
		effective: append([]config.WorkspaceRoot(nil), s.cfg.WorkspaceRoots...),
		deleted:   make(map[string]struct{}),
	}
	raw, err := os.ReadFile(filepath.Join(s.cfg.DataDir, workspaceRootsFilename))
	if errors.Is(err, os.ErrNotExist) {
		return value
	}
	if err == nil {
		var records []workspaceRootRecord
		err = json.Unmarshal(raw, &records)
		if err == nil {
			seen := make(map[string]struct{}, len(records))
			for _, rec := range records {
				if _, dup := seen[rec.ID]; dup {
					err = errors.New("工作目录配置中存在重复 ID")
					break
				}
				seen[rec.ID] = struct{}{}
				if rec.Deleted {
					value.deleted[rec.ID] = struct{}{}
					continue
				}
				value.overrides = append(value.overrides, config.WorkspaceRoot{
					ID:   rec.ID,
					Name: rec.Name,
					Path: norm.NFC.String(filepath.Clean(rec.Path)),
				})
			}
		}
	}
	if err == nil {
		err = config.ValidateWorkspaceRoots(value.overrides)
	}
	if err == nil {
		merged := mergeWorkspaceRoots(value.effective, value.overrides, value.deleted)
		if err = config.ValidateWorkspaceRoots(merged); err == nil {
			value.effective = merged
			return value
		}
	}
	value.loadErr = err
	s.log.Warn("load workspace root settings failed", "error", err)
	return value
}

func saveWorkspaceRootSettings(dataDir string, overrides []config.WorkspaceRoot, deleted map[string]struct{}) error {
	records := make([]workspaceRootRecord, 0, len(overrides)+len(deleted))
	for _, root := range overrides {
		records = append(records, workspaceRootRecord{ID: root.ID, Name: root.Name, Path: root.Path})
	}
	ids := make([]string, 0, len(deleted))
	for id := range deleted {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		records = append(records, workspaceRootRecord{ID: id, Deleted: true})
	}
	raw, err := json.MarshalIndent(records, "", "  ")
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(dataDir, ".workspace-roots-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, writeErr := file.Write(append(raw, '\n'))
	if err := errors.Join(writeErr, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(dataDir, workspaceRootsFilename))
}

func (s *Server) currentWorkspaceRoots() []config.WorkspaceRoot {
	if current := s.workspaceRoots.Load(); current != nil {
		return current.effective
	}
	return s.cfg.WorkspaceRoots
}

func pathIsDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

// allowedFSRoots 返回所有允许通过 /api/v1/fs/* 访问的根目录（启用媒体库根目录 + 工作目录白名单）。
func (s *Server) allowedFSRoots() ([]fsRootView, []workspaceRootView) {
	seen := make(map[string]struct{})
	var all []fsRootView
	var workspaces []workspaceRootView

	for _, wr := range s.currentWorkspaceRoots() {
		clean := norm.NFC.String(filepath.Clean(wr.Path))
		exists := pathIsDir(clean)
		workspaces = append(workspaces, workspaceRootView{
			ID:     wr.ID,
			Name:   wr.Name,
			Path:   clean,
			Exists: exists,
		})
		if _, dup := seen[clean]; dup {
			continue
		}
		seen[clean] = struct{}{}
		all = append(all, fsRootView{
			ID:     wr.ID,
			Name:   wr.Name,
			Path:   clean,
			Kind:   "workspace",
			Exists: exists,
		})
	}

	for _, lib := range s.currentLibraries() {
		if !lib.IsEnabled() {
			continue
		}
		for idx, rawRoot := range lib.Roots {
			clean := norm.NFC.String(filepath.Clean(rawRoot))
			if _, dup := seen[clean]; dup {
				continue
			}
			seen[clean] = struct{}{}
			name := lib.Name
			if len(lib.Roots) > 1 {
				name = lib.Name + " (" + filepath.Base(clean) + ")"
			}
			all = append(all, fsRootView{
				ID:        "lib:" + lib.ID + ":" + intToString(idx),
				Name:      name,
				Path:      clean,
				Kind:      "library",
				LibraryID: lib.ID,
				Exists:    pathIsDir(clean),
			})
		}
	}
	if all == nil {
		all = []fsRootView{}
	}
	if workspaces == nil {
		workspaces = []workspaceRootView{}
	}
	return all, workspaces
}

func intToString(n int) string {
	if n == 0 {
		return "0"
	}
	var digits [20]byte
	i := len(digits)
	for n > 0 {
		i--
		digits[i] = byte('0' + n%10)
		n /= 10
	}
	return string(digits[i:])
}

func (s *Server) workspaceRootOverlapsManaged(cleanPath string) bool {
	for _, managed := range []string{s.cfg.DataDir, s.cfg.ResolvedTranscodeDir()} {
		if managed == "" {
			continue
		}
		abs, err := filepath.Abs(managed)
		if err != nil {
			continue
		}
		abs = norm.NFC.String(filepath.Clean(abs))
		if abs == cleanPath {
			return true
		}
		if _, withinManaged := maintenanceRelative(abs, cleanPath); withinManaged {
			return true
		}
		if _, managedInsideRoot := maintenanceRelative(cleanPath, abs); managedInsideRoot {
			return true
		}
	}
	return false
}

// resolveFSPath 严格校验路径归属于任一允许根目录（优先匹配最长前缀根目录）。
// allowRootItself 为 false 时拒绝直接指向根目录本身（如删除/移动根目录）。
func (s *Server) resolveFSPath(rawPath string, allowRootItself bool) (rootPath, relPath, cleanPath string, code int) {
	if strings.TrimSpace(rawPath) == "" || strings.ContainsRune(rawPath, 0) {
		return "", "", "", CodePlanPath
	}
	clean := norm.NFC.String(filepath.Clean(rawPath))
	if !filepath.IsAbs(clean) {
		return "", "", "", CodePlanPath
	}
	roots, _ := s.allowedFSRoots()
	bestRoot := ""
	bestRel := ""
	for _, entry := range roots {
		candidateRoot := entry.Path
		if clean == candidateRoot {
			if len(candidateRoot) > len(bestRoot) {
				bestRoot = candidateRoot
				bestRel = "."
			}
			continue
		}
		if rel, ok := maintenanceRelative(candidateRoot, clean); ok {
			if len(candidateRoot) > len(bestRoot) {
				bestRoot = candidateRoot
				bestRel = rel
			}
		}
	}
	if bestRoot == "" {
		return "", "", "", CodePlanPath
	}
	if bestRel == "." && !allowRootItself {
		return "", "", "", CodePlanProtected
	}
	if bestRel != "." && s.fsPathProtected(bestRoot, clean) {
		return "", "", "", CodePlanProtected
	}
	return bestRoot, bestRel, clean, CodeOK
}

// fsPathProtected 拦截 vfast 内部数据目录、转码目录与核心状态文件，
// 同时允许刮削业务需要的目录/占位文件（.nfo-backups、.cover-*、.extrafanart-*、.xltd、.td）。
func (s *Server) fsPathProtected(root, fullPath string) bool {
	rel, ok := maintenanceRelative(root, fullPath)
	if !ok {
		return true
	}
	for _, managed := range []string{s.cfg.DataDir, s.cfg.ResolvedTranscodeDir()} {
		if managed == "" {
			continue
		}
		abs, err := filepath.Abs(managed)
		if err != nil {
			continue
		}
		abs = norm.NFC.String(filepath.Clean(abs))
		_, managedAboveRoot := maintenanceRelative(abs, root)
		if _, within := maintenanceRelative(abs, fullPath); abs == fullPath || (within && !managedAboveRoot) {
			return true
		}
	}
	for _, component := range strings.Split(rel, string(filepath.Separator)) {
		lower := strings.ToLower(component)
		if lower == "libraries.json" || lower == "settings.json" || lower == "workspace_roots.json" ||
			lower == ".token-key" ||
			lower == "users.db" || strings.HasPrefix(lower, "users.db-") ||
			lower == "catalog.db" || strings.HasPrefix(lower, "catalog.db-") ||
			lower == "analysis.db" || strings.HasPrefix(lower, "analysis.db-") {
			return true
		}
	}
	return false
}

func (s *Server) respondFSRoots(w http.ResponseWriter) {
	roots, workspaces := s.allowedFSRoots()
	respondOK(w, map[string]any{
		"roots":           roots,
		"workspace_roots": workspaces,
	})
}

func (s *Server) handleFSRootsGet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if current := s.workspaceRoots.Load(); current != nil && current.loadErr != nil {
		respondCode(w, CodeInternal, map[string]string{"error": workspaceRootsLoadMessage})
		return
	}
	s.respondFSRoots(w)
}

func (s *Server) handleFSWorkspaceRootPut(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	var input *workspaceRootInput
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
	id := strings.TrimSpace(r.PathValue("id"))
	name := strings.TrimSpace(input.Name)
	rawPath := strings.TrimSpace(input.Path)
	if id == "" || name == "" || rawPath == "" {
		respondCode(w, CodeInvalidParam, map[string]string{"error": "请填写工作目录 ID、名称和绝对路径。"})
		return
	}
	cleanPath := norm.NFC.String(filepath.Clean(rawPath))
	entry := config.WorkspaceRoot{ID: id, Name: name, Path: cleanPath}
	if err := config.ValidateWorkspaceRoots([]config.WorkspaceRoot{entry}); err != nil {
		respondCode(w, CodeInvalidParam, map[string]string{"error": err.Error()})
		return
	}
	if s.workspaceRootOverlapsManaged(cleanPath) {
		respondCode(w, CodePlanProtected, map[string]string{"error": "工作目录不能指向或包含 vfast 数据目录或转码目录。"})
		return
	}

	s.workspaceWriteMu.Lock()
	defer s.workspaceWriteMu.Unlock()
	current := s.workspaceRoots.Load()
	if current == nil {
		current = &workspaceRootSettings{
			effective: append([]config.WorkspaceRoot(nil), s.cfg.WorkspaceRoots...),
			deleted:   make(map[string]struct{}),
		}
	}
	if current.loadErr != nil {
		respondCode(w, CodeInternal, map[string]string{"error": workspaceRootsLoadMessage})
		return
	}
	overrides := upsertWorkspaceRoot(append([]config.WorkspaceRoot(nil), current.overrides...), entry)
	deleted := cloneDeletedLibraries(current.deleted)
	delete(deleted, id)
	if err := config.ValidateWorkspaceRoots(overrides); err != nil {
		respondCode(w, CodeInvalidParam, map[string]string{"error": err.Error()})
		return
	}
	merged := mergeWorkspaceRoots(s.cfg.WorkspaceRoots, overrides, deleted)
	if err := config.ValidateWorkspaceRoots(merged); err != nil {
		respondCode(w, CodeInvalidParam, map[string]string{"error": err.Error()})
		return
	}
	if err := saveWorkspaceRootSettings(s.cfg.DataDir, overrides, deleted); err != nil {
		s.log.Warn("save workspace root settings failed", "error", err)
		respondCode(w, CodeInternal, map[string]string{"error": "无法保存 workspace_roots.json，请检查数据目录权限。"})
		return
	}
	s.workspaceRoots.Store(&workspaceRootSettings{
		overrides: overrides,
		deleted:   deleted,
		effective: merged,
	})
	s.respondFSRoots(w)
}

func (s *Server) handleFSWorkspaceRootDelete(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		respondError(w, CodeMissingParam)
		return
	}
	s.workspaceWriteMu.Lock()
	defer s.workspaceWriteMu.Unlock()
	current := s.workspaceRoots.Load()
	if current == nil || current.loadErr != nil {
		respondCode(w, CodeInternal, map[string]string{"error": workspaceRootsLoadMessage})
		return
	}
	found := false
	for _, root := range current.effective {
		if root.ID == id {
			found = true
			break
		}
	}
	if !found {
		respondError(w, CodeNotFound)
		return
	}
	overrides := removeWorkspaceRoot(append([]config.WorkspaceRoot(nil), current.overrides...), id)
	deleted := cloneDeletedLibraries(current.deleted)
	for _, base := range s.cfg.WorkspaceRoots {
		if base.ID == id {
			deleted[id] = struct{}{}
			break
		}
	}
	merged := mergeWorkspaceRoots(s.cfg.WorkspaceRoots, overrides, deleted)
	if err := saveWorkspaceRootSettings(s.cfg.DataDir, overrides, deleted); err != nil {
		s.log.Warn("save workspace root settings failed", "error", err)
		respondCode(w, CodeInternal, map[string]string{"error": "无法保存 workspace_roots.json，请检查数据目录权限。"})
		return
	}
	s.workspaceRoots.Store(&workspaceRootSettings{
		overrides: overrides,
		deleted:   deleted,
		effective: merged,
	})
	s.respondFSRoots(w)
}
