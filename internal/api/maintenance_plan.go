package api

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"

	"vfast/internal/config"
	"vfast/internal/model"
)

type maintenanceRequest struct {
	Library string             `json:"library"`
	Steps   []maintenanceInput `json:"steps"`
}

type maintenanceInput struct {
	Kind          string   `json:"kind"`
	ItemID        string   `json:"item_id"`
	NewName       string   `json:"new_name"`
	TargetLibrary string   `json:"target_library"`
	TargetRoot    string   `json:"target_root"`
	TargetPath    string   `json:"target_path"`
	Path          string   `json:"path"`
	Targets       []string `json:"targets"`
}

func maintenanceName(name string) bool {
	return name != "" && len(name) <= 255 && strings.TrimSpace(name) == name &&
		!strings.HasPrefix(name, ".") && !strings.ContainsAny(name, "/\\:") &&
		strings.IndexFunc(name, unicode.IsControl) < 0
}

func maintenanceLocalPath(path string) bool {
	if !filepath.IsLocal(path) {
		return false
	}
	for _, name := range strings.Split(path, "/") {
		if !maintenanceName(name) {
			return false
		}
	}
	return true
}

func (s *Server) maintenanceLibrary(id string) (config.Library, bool) {
	lib, ok := s.libraryByID(id)
	if !ok || !lib.IsEnabled() || len(lib.Roots) == 0 {
		return config.Library{}, false
	}
	// Library settings currently override display fields and roots. Their
	// persisted records must not mask the file-maintenance policy in config.
	for _, base := range s.cfg.Libraries {
		if base.ID == id {
			lib.ProtectedPatterns = base.ProtectedPatterns
			lib.CleanupPolicy = base.CleanupPolicy
			lib.AllowCrossVolume = base.AllowCrossVolume
			break
		}
	}
	return lib, true
}

func (s *Server) previewMaintenance(ctx context.Context, input maintenanceRequest) (*maintenancePlan, int) {
	if input.Library == "" || len(input.Steps) == 0 {
		return nil, CodeMissingParam
	}
	if len(input.Steps) > 128 {
		return nil, CodeOutOfRange
	}
	if s.librarySettings.Load().loadErr != nil {
		return nil, CodeInternal
	}
	lib, ok := s.maintenanceLibrary(input.Library)
	if !ok {
		return nil, CodeLibraryNotFound
	}
	ix := s.currentIndex()
	if ix == nil {
		return nil, CodeInternal
	}
	p := &maintenancePlan{ID: "plan-" + randomID(), Library: lib.ID, Status: "ready", CreatedAt: time.Now().Unix(),
		Steps: []maintenanceStep{}, Conflicts: []maintenanceConflict{}}
	for group, request := range input.Steps {
		target := lib
		if request.TargetLibrary != "" && request.Kind == "move" {
			target, ok = s.maintenanceLibrary(request.TargetLibrary)
			if !ok {
				return nil, CodeLibraryNotFound
			}
		}
		if code := request.validate(); code != CodeOK {
			return nil, code
		}
		var item model.Item
		if request.Kind != "mkdir" {
			item, ok = ix.Item(request.ItemID)
			if !ok || item.LibraryID != lib.ID {
				return nil, CodeNotFound
			}
		}
		steps, err := s.expandMaintenance(ctx, request, item, lib, target)
		if err != nil {
			steps = []maintenanceStep{{Kind: request.Kind, ItemID: request.ItemID, From: item.Path,
				meta: maintenanceStepMeta{Conflict: maintenanceCode(err), TargetLibrary: target.ID}}}
		}
		if len(p.Steps)+len(steps) > 4096 {
			return nil, CodeOutOfRange
		}
		for i := range steps {
			st := &steps[i]
			st.ID = "step-" + randomID()
			st.Seq, st.State, st.meta.Group = len(p.Steps)+i, "pending", group
			if st.meta.Conflict == 0 && maintenanceOverlap(*st, p.Steps, steps[:i]) {
				st.meta.Conflict = CodePlanCollision
			}
			st.Note, st.Bytes = st.meta.Note, st.meta.Bytes
			p.Summary.Bytes += st.Bytes
			if st.meta.Conflict != 0 {
				p.Conflicts = append(p.Conflicts, maintenanceConflict{st.ID, st.meta.Conflict, codeMessages[st.meta.Conflict], "skip"})
			}
		}
		p.Steps = append(p.Steps, steps...)
	}
	if len(p.Steps) == 0 {
		return nil, CodeInvalidParam
	}
	p.Summary.Steps, p.Summary.Conflicts = len(p.Steps), len(p.Conflicts)
	return p, CodeOK
}

func (r maintenanceInput) validate() int {
	if r.Kind != "mkdir" && r.ItemID == "" {
		return CodeMissingParam
	}
	switch r.Kind {
	case "rename":
		if !maintenanceName(r.NewName) {
			return CodePlanPath
		}
	case "move":
		if r.TargetPath != "" && !maintenanceLocalPath(r.TargetPath) {
			return CodePlanPath
		}
	case "mkdir":
		if !maintenanceLocalPath(r.Path) {
			return CodePlanPath
		}
	case "cleanup":
		if len(r.Targets) == 0 {
			return CodeMissingParam
		}
		for _, category := range r.Targets {
			switch category {
			case "subtitle", "sample", "stale_nfo", "temporary", "temp":
			default:
				return CodePlanDeleteDenied
			}
		}
	case "delete_duplicate":
		// ItemID 已在上方校验非空。
	default:
		return CodeInvalidParam
	}
	return CodeOK
}

func maintenanceOverlap(step maintenanceStep, previous ...[]maintenanceStep) bool {
	for _, steps := range previous {
		for _, prior := range steps {
			if prior.meta.Conflict != 0 {
				continue
			}
			for _, a := range []string{prior.From, prior.To} {
				for _, b := range []string{step.From, step.To} {
					if a == "" || b == "" {
						continue
					}
					_, below := maintenanceRelative(a, b)
					_, above := maintenanceRelative(b, a)
					// mkdir reserves its own path and can be followed by writes beneath it.
					if a == b || below && prior.Kind != "mkdir" || above {
						return true
					}
				}
			}
		}
	}
	return false
}

func (s *Server) expandMaintenance(ctx context.Context, r maintenanceInput, item model.Item, lib, target config.Library) ([]maintenanceStep, error) {
	step := maintenanceStep{Kind: r.Kind, ItemID: r.ItemID}
	step.meta.TargetLibrary = target.ID
	if r.Kind == "mkdir" {
		step.meta.TargetRoot = filepath.Clean(lib.Roots[0])
		if r.TargetRoot != "" {
			if !maintenanceExplicitRoot(lib, r.TargetRoot) {
				return nil, maintenanceFailure(CodePlanPath)
			}
			step.meta.TargetRoot = r.TargetRoot
		}
		step.To = filepath.Join(step.meta.TargetRoot, r.Path)
		return []maintenanceStep{s.inspectMaintenanceStep(ctx, step, lib, target)}, nil
	}
	step.From = item.Path
	step.meta.SourceRoot = maintenanceRootPath(lib, item.Path)
	rel, valid := maintenanceRelative(step.meta.SourceRoot, item.Path)
	if step.meta.SourceRoot == "" || !valid {
		return nil, maintenanceFailure(CodePlanPath)
	}
	root, err := maintenanceOpenRoot(step.meta.SourceRoot)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	parent, err := maintenanceDirectory(root, filepath.Dir(rel))
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	entries, err := parent.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	if r.Kind == "cleanup" {
		if lib.CleanupPolicy != nil {
			for _, category := range r.Targets {
				if !maintenanceCleanupAllowed(lib, category) {
					return nil, maintenanceFailure(CodePlanDeleteDenied)
				}
			}
		}
		return s.expandCleanup(ctx, r, item, lib, step, entries), nil
	}
	if r.Kind == "delete_duplicate" {
		return s.expandDeleteDuplicate(ctx, item, lib, step, entries), nil
	}

	folder := filepath.Dir(item.Path)
	stem := strings.TrimSuffix(filepath.Base(item.Path), filepath.Ext(item.Path))
	knownVideos := map[string]bool{filepath.Clean(item.Path): true}
	for _, source := range item.Sources {
		if source.Path == "" {
			continue
		}
		knownVideos[filepath.Clean(source.Path)] = true
	}
	multiVersion := len(knownVideos) > 1
	dedicated := folder != step.meta.SourceRoot && item.Type == model.TypeMovie
	for _, entry := range entries {
		if entry.IsDir() || knownVideos[filepath.Join(folder, entry.Name())] {
			continue
		}
		if maintenanceIsVideo(entry.Name()) && (multiVersion || maintenanceCategory(entry.Name(), stem, true) != "sample") {
			dedicated = false
		}
	}
	step.meta.TargetRoot = step.meta.SourceRoot
	if r.Kind == "move" {
		if target.ID != lib.ID {
			step.meta.TargetRoot = filepath.Clean(target.Roots[0])
		}
		if r.TargetRoot != "" {
			if !maintenanceExplicitRoot(target, r.TargetRoot) {
				return nil, maintenanceFailure(CodePlanPath)
			}
			step.meta.TargetRoot = r.TargetRoot
		}
	}
	dest := step.meta.TargetRoot
	if r.TargetPath != "" && r.Kind == "move" {
		dest = filepath.Join(dest, r.TargetPath)
	}
	if multiVersion {
		if r.Kind != "move" || !dedicated {
			step.meta.Conflict = CodePlanState
			step.meta.Note = "多版本条目必须整目录移动并保留目录名和版本文件名"
			return []maintenanceStep{step}, nil
		}
		for path := range knownVideos {
			if filepath.Dir(path) != folder {
				step.meta.Conflict = CodePlanPath
				step.meta.Note = "多版本文件位于不同目录"
				return []maintenanceStep{step}, nil
			}
		}
	}
	if dedicated {
		step.From = folder
		step.To = filepath.Join(dest, filepath.Base(folder))
		if r.Kind == "rename" {
			step.To = filepath.Join(filepath.Dir(folder), r.NewName)
		}
		step.meta.Note = "同步移动目录中的媒体及其附属文件"
		step = s.inspectMaintenanceStep(ctx, step, lib, target)
		if step.meta.Conflict == 0 && multiVersion {
			for path := range knownVideos {
				if file, found := step.meta.Files[filepath.Base(path)]; !found || !fs.FileMode(file.Mode).IsRegular() {
					step.meta.Conflict = CodePlanSourceGone
					break
				}
			}
			for path, file := range step.meta.Files {
				if fs.FileMode(file.Mode).IsRegular() && maintenanceIsVideo(path) && !knownVideos[filepath.Join(folder, path)] {
					step.meta.Conflict = CodePlanState
					step.meta.Note = "目录包含其他条目的媒体文件"
					break
				}
			}
		}
		return []maintenanceStep{step}, nil
	}
	if r.Kind == "move" {
		step.To = filepath.Join(dest, filepath.Base(item.Path))
	} else {
		step.To = filepath.Join(folder, r.NewName+filepath.Ext(item.Path))
	}
	steps := []maintenanceStep{s.inspectMaintenanceStep(ctx, step, lib, target)}
	for _, entry := range entries {
		if entry.Name() == filepath.Base(item.Path) || entry.IsDir() {
			continue
		}
		suffix := maintenanceRelated(entry.Name(), stem)
		if suffix == "" {
			continue
		}
		sidecar := step
		sidecar.From = filepath.Join(folder, entry.Name())
		sidecar.To = filepath.Join(filepath.Dir(step.To), entry.Name())
		if r.Kind == "rename" {
			sidecar.To = filepath.Join(folder, r.NewName+suffix)
		}
		sidecar.meta.Note = "附属文件"
		steps = append(steps, s.inspectMaintenanceStep(ctx, sidecar, lib, target))
	}
	return steps, nil
}

func maintenanceExplicitRoot(lib config.Library, root string) bool {
	for _, configured := range lib.Roots {
		if root == filepath.Clean(configured) {
			return true
		}
	}
	return false
}

// Only stem-qualified sidecars are associated in shared directories.
func maintenanceRelated(name, stem string) string {
	if len(name) <= len(stem) || !strings.EqualFold(name[:len(stem)], stem) {
		return ""
	}
	suffix := name[len(stem):]
	if !strings.ContainsRune(".-_", rune(suffix[0])) {
		return ""
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".nfo", ".json", ".jpg", ".jpeg", ".png", ".webp", ".avif", ".gif", ".bmp",
		".srt", ".ass", ".ssa", ".vtt", ".sub", ".idx", ".sup", ".smi":
		return suffix
	default:
		return ""
	}
}

func maintenanceCategory(name, stem string, dedicated bool) string {
	name, stem = strings.ToLower(name), strings.ToLower(stem)
	related := maintenanceRelated(name, stem) != ""
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	switch ext {
	case ".srt", ".ass", ".ssa", ".vtt", ".sub", ".idx", ".sup", ".smi":
		if related || dedicated {
			return "subtitle"
		}
	case ".mp4", ".mkv", ".avi", ".mov", ".m4v", ".wmv", ".ts", ".webm":
		if base == stem+"-sample" || base == stem+".sample" || base == stem+"_sample" || dedicated && base == "sample" {
			return "sample"
		}
	case ".tmp", ".part":
		if base == stem || strings.HasPrefix(base, stem+".") {
			return "temporary"
		}
	}
	for _, prefix := range []string{stem, "movie"} {
		if prefix == "movie" && !dedicated {
			continue
		}
		switch name {
		case prefix + ".nfo.bak", prefix + ".nfo.old", prefix + ".old.nfo", prefix + "-old.nfo", prefix + ".nfo~":
			return "stale_nfo"
		}
	}
	return ""
}

func maintenanceCleanupAllowed(lib config.Library, category string) bool {
	if category == "temp" {
		category = "temporary"
	}
	return lib.CleanupPolicy == nil || slices.Contains(*lib.CleanupPolicy, category) ||
		category == "temporary" && slices.Contains(*lib.CleanupPolicy, "temp")
}

func (s *Server) expandCleanup(ctx context.Context, r maintenanceInput, item model.Item, lib config.Library, step maintenanceStep, entries []fs.DirEntry) []maintenanceStep {
	root := step.meta.SourceRoot
	folder := filepath.Dir(item.Path)
	stem := strings.TrimSuffix(filepath.Base(item.Path), filepath.Ext(item.Path))
	dedicated := folder != root
	for _, entry := range entries {
		name := entry.Name()
		if name != filepath.Base(item.Path) && maintenanceCategory(name, stem, true) != "sample" && maintenanceIsVideo(name) {
			dedicated = false
		}
	}
	keep := map[string]bool{item.Path: true, item.NFOPath: true}
	for _, source := range item.Sources {
		keep[source.Path] = true
	}
	var steps []maintenanceStep
	for _, entry := range entries {
		path := filepath.Join(folder, entry.Name())
		if keep[path] || entry.IsDir() || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		category := maintenanceCategory(entry.Name(), stem, dedicated)
		if category == "" || !slices.Contains(r.Targets, category) && !(category == "temporary" && slices.Contains(r.Targets, "temp")) {
			continue
		}
		next := step
		next.From, next.meta.Category, next.meta.Note = path, category, category
		next = s.inspectMaintenanceStep(ctx, next, lib, lib)
		if category == "sample" && next.meta.Bytes > 100<<20 {
			next.meta.Conflict = CodePlanDeleteDenied
		}
		steps = append(steps, next)
	}
	if len(steps) == 0 {
		step.From = ""
		step.meta.Note = "没有符合条件的文件"
		step.meta.Conflict = CodePlanSkipped
		steps = append(steps, step)
	}
	return steps
}

func maintenanceIsVideo(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mkv", ".mp4", ".avi", ".mov", ".m4v", ".wmv", ".ts", ".webm", ".mpg", ".mpeg", ".m2ts", ".flv", ".rmvb", ".rm", ".divx", ".3gp", ".iso", ".strm", ".vob":
		return true
	default:
		return false
	}
}

func (s *Server) inspectMaintenanceStep(ctx context.Context, st maintenanceStep, lib, target config.Library) maintenanceStep {
	st.meta.Conflict = maintenanceCode(s.inspectMaintenancePaths(ctx, &st, lib, target))
	return st
}

func (s *Server) inspectMaintenancePaths(ctx context.Context, st *maintenanceStep, lib, target config.Library) error {
	if st.From != "" {
		source, err := maintenanceOpenRoot(st.meta.SourceRoot)
		if err != nil {
			return err
		}
		defer source.Close()
		rel, ok := maintenanceRelative(source.Name(), st.From)
		if !ok {
			return maintenanceFailure(CodePlanPath)
		}
		parent, err := maintenanceDirectory(source, filepath.Dir(rel))
		if err != nil {
			return err
		}
		parent.Close()
		st.meta.Files, st.meta.Bytes, err = s.maintenanceSnapshot(ctx, source, rel, lib, true)
		if err != nil {
			return err
		}
	}
	if st.To == "" {
		return nil
	}
	destination, err := maintenanceOpenRoot(st.meta.TargetRoot)
	if err != nil {
		return err
	}
	defer destination.Close()
	rel, ok := maintenanceRelative(destination.Name(), st.To)
	if !ok {
		return maintenanceFailure(CodePlanPath)
	}
	if s.maintenanceProtected(target, destination.Name(), st.To) {
		return maintenanceFailure(CodePlanProtected)
	}
	for path := range st.meta.Files {
		if s.maintenanceProtected(target, destination.Name(), filepath.Join(st.To, path)) {
			return maintenanceFailure(CodePlanProtected)
		}
	}
	parent, err := maintenanceDirectory(destination, filepath.Dir(rel))
	if err != nil {
		return err
	}
	defer parent.Close()
	if _, err := destination.Lstat(rel); err == nil {
		return maintenanceFailure(CodePlanCollision)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if st.From != "" {
		device, free, err := maintenanceVolume(parent)
		if err != nil {
			return err
		}
		st.meta.CrossVolume = device != st.meta.Files["."].Device
		if st.meta.CrossVolume {
			if !maintenanceAllowsCrossVolume(lib, target) {
				return maintenanceFailure(CodePlanCrossVolume)
			}
			if st.meta.Bytes > free {
				return maintenanceFailure(CodePlanNoSpace)
			}
			st.meta.Note = "跨卷复制并校验，成功后移除源"
		}
	}
	return nil
}

func maintenanceAllowsCrossVolume(source, target config.Library) bool {
	return (source.AllowCrossVolume == nil || *source.AllowCrossVolume) &&
		(target.AllowCrossVolume == nil || *target.AllowCrossVolume)
}
