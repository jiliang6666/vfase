package scanner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"vfast/internal/catalog"
	"vfast/internal/model"
)

var (
	// ErrInvalidScanPath indicates empty, blank, or relative scan paths.
	ErrInvalidScanPath = errors.New("invalid scan path")
	// ErrScanPathOutsideRoot indicates a scan path is not inside any configured library root.
	ErrScanPathOutsideRoot = errors.New("scan path outside library roots")
	// ErrScanPathUnavailable indicates a scan target or library root is inaccessible or missing.
	ErrScanPathUnavailable = errors.New("scan path unavailable")
)

// PathScanResult is the synchronous result of scanning a targeted subset of paths
// inside a single library.
type PathScanResult struct {
	LibraryID string `json:"library_id"`
	Result
	ChangedItems []model.Item `json:"items,omitempty"`
}

// LongestMatchingRoot returns the longest configured library root containing
// targetPath along with its Unicode-NFC cleaned path.
func LongestMatchingRoot(roots []string, targetPath string) (matchedRoot, cleanTarget string, ok bool) {
	trimmed := strings.TrimSpace(targetPath)
	if trimmed == "" || !filepath.IsAbs(trimmed) {
		return "", "", false
	}
	cleanTarget = normalizePath(trimmed)
	bestLen := -1
	for _, root := range roots {
		cleanRoot := normalizePath(root)
		if cleanRoot == "" {
			continue
		}
		if pathWithin(cleanRoot, cleanTarget) && len(cleanRoot) > bestLen {
			matchedRoot = cleanRoot
			bestLen = len(cleanRoot)
			ok = true
		}
	}
	return matchedRoot, cleanTarget, ok
}

type pathScanScope struct {
	target    string
	folder    string
	isDir     bool
	isVideo   bool
	isTVShow  bool
	isMissing bool
}

func (sc pathScanScope) matchesCandidate(c candidate) bool {
	if sc.isMissing {
		return false
	}
	if sc.isDir {
		if pathWithin(sc.target, c.video.path) || pathWithin(sc.target, c.folder) {
			return true
		}
		if c.tv.seriesPath != "" {
			if c.tv.document.path != "" && pathWithin(sc.target, c.tv.document.path) {
				return true
			}
			for _, img := range c.images {
				if pathWithin(sc.target, img.path) {
					return true
				}
			}
		}
		return false
	}
	if sc.isVideo {
		if normalizePath(c.video.path) == sc.target {
			return true
		}
		for _, v := range c.versions {
			if normalizePath(v.path) == sc.target {
				return true
			}
		}
		return false
	}
	if sc.isTVShow {
		return normalizePath(c.tv.document.path) == sc.target ||
			(c.tv.containerType == model.TypeSeries && normalizePath(c.folder) == sc.folder)
	}
	if c.tv.containerType != "" {
		return normalizePath(c.tv.document.path) == sc.target || normalizePath(c.folder) == sc.folder
	}
	return normalizePath(c.folder) == sc.folder
}

func (sc pathScanScope) allowsDelete(existing catalog.ItemState) bool {
	if existing.Path == "" {
		return false
	}
	existingPath := normalizePath(existing.Path)
	if sc.isMissing || sc.isDir {
		return pathWithin(sc.target, existingPath)
	}
	if sc.isVideo {
		return existingPath == sc.target
	}
	if sc.isTVShow {
		return existingPath == sc.folder && existing.Type == model.TypeSeries
	}
	if existing.Type == model.TypeSeason {
		return existingPath == sc.folder || normalizePath(existing.NFOPath) == sc.target
	}
	return normalizePath(filepath.Dir(existingPath)) == sc.folder
}

// ScanPaths incrementally scans only the requested files or subdirectories
// within lib, updating catalog.db and returning mutated items without walking
// unrelated library folders or triggering library-wide deletions.
func (s *Scanner) ScanPaths(ctx context.Context, lib Library, paths []string) (PathScanResult, error) {
	if err := ctx.Err(); err != nil {
		return PathScanResult{}, err
	}
	if len(paths) == 0 {
		return PathScanResult{}, fmt.Errorf("%w: paths is empty", ErrInvalidScanPath)
	}

	type resolvedTarget struct {
		root   string
		target string
	}
	seenTargets := make(map[string]struct{}, len(paths))
	resolved := make([]resolvedTarget, 0, len(paths))
	for _, raw := range paths {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || !filepath.IsAbs(trimmed) {
			return PathScanResult{}, fmt.Errorf("%w: %q", ErrInvalidScanPath, raw)
		}
		root, cleanTarget, ok := LongestMatchingRoot(lib.Roots, trimmed)
		if !ok {
			return PathScanResult{}, fmt.Errorf("%w: %s", ErrScanPathOutsideRoot, cleanTarget)
		}
		if _, dup := seenTargets[cleanTarget]; dup {
			continue
		}
		seenTargets[cleanTarget] = struct{}{}
		resolved = append(resolved, resolvedTarget{root: root, target: cleanTarget})
	}
	sort.Slice(resolved, func(i, j int) bool {
		if len(resolved[i].target) != len(resolved[j].target) {
			return len(resolved[i].target) < len(resolved[j].target)
		}
		return resolved[i].target < resolved[j].target
	})

	// Ensure every touched library root itself is accessible before modifying catalog state.
	checkedRoots := make(map[string]struct{}, len(lib.Roots))
	for _, rt := range resolved {
		if _, ok := checkedRoots[rt.root]; ok {
			continue
		}
		info, err := os.Stat(rt.root)
		if err != nil {
			return PathScanResult{}, fmt.Errorf("%w: root %s: %v", ErrScanPathUnavailable, rt.root, err)
		}
		if !info.IsDir() {
			return PathScanResult{}, fmt.Errorf("%w: root %s is not a directory", ErrScanPathUnavailable, rt.root)
		}
		checkedRoots[rt.root] = struct{}{}
	}

	state, err := s.store.LibraryState(ctx, lib.ID)
	if err != nil {
		return PathScanResult{}, err
	}
	movedItems := movedItemsByPath(state)

	started := time.Now()
	walksByRoot := make(map[string]*walkResult)
	incompleteDirs := make(map[string]struct{})
	var warnings []Warning
	var scopes []pathScanScope
	var coveredDirs []string

	isCoveredByDir := func(target string) bool {
		for _, dir := range coveredDirs {
			if pathWithin(dir, target) {
				return true
			}
		}
		return false
	}

	for _, rt := range resolved {
		if ctx.Err() != nil {
			return PathScanResult{}, ctx.Err()
		}
		if isCoveredByDir(rt.target) {
			continue
		}
		rootWalk := walksByRoot[rt.root]
		if rootWalk == nil {
			rootWalk = newWalkResult()
			walksByRoot[rt.root] = rootWalk
		}

		info, statErr := os.Stat(rt.target)
		switch {
		case statErr == nil && info.IsDir():
			subWalk, walkErr := walkRoot(ctx, rt.target, s.workers, nil)
			if walkErr != nil {
				return PathScanResult{}, fmt.Errorf("%w: walk %s: %v", ErrScanPathUnavailable, rt.target, walkErr)
			}
			rootWalk.mergeFrom(subWalk)
			if rt.target != rt.root {
				injectAncestorTVDocs(ctx, rt.root, rt.target, rootWalk)
			}
			coveredDirs = append(coveredDirs, rt.target)
			scopes = append(scopes, pathScanScope{target: rt.target, folder: rt.target, isDir: true})

		case statErr == nil && !info.IsDir():
			folder := normalizePath(filepath.Dir(rt.target))
			baseName := filepath.Base(rt.target)
			ext, wanted := wantedExtension(baseName)
			stem := strings.TrimSuffix(baseName, filepath.Ext(baseName))
			isTVShowDoc := (ext == "nfo" || ext == "json") && strings.EqualFold(stem, "tvshow")
			if isTVShowDoc {
				subWalk, walkErr := walkRoot(ctx, folder, s.workers, nil)
				if walkErr != nil {
					return PathScanResult{}, fmt.Errorf("%w: walk %s: %v", ErrScanPathUnavailable, folder, walkErr)
				}
				rootWalk.mergeFrom(subWalk)
			} else {
				shallow := newWalkResult()
				if _, walkErr := walkSingleDir(ctx, folder, shallow, 1, func(float64) {}); walkErr != nil {
					return PathScanResult{}, fmt.Errorf("%w: read %s: %v", ErrScanPathUnavailable, folder, walkErr)
				}
				if _, bad := shallow.incomplete[folder]; bad {
					return PathScanResult{}, fmt.Errorf("%w: %s is unreadable", ErrScanPathUnavailable, folder)
				}
				if _, bad := shallow.incomplete[rt.target]; bad {
					return PathScanResult{}, fmt.Errorf("%w: %s is unreadable", ErrScanPathUnavailable, rt.target)
				}
				rootWalk.mergeFrom(shallow)
				if folder != rt.root {
					injectAncestorTVDocs(ctx, rt.root, folder, rootWalk)
				}
			}
			scopes = append(scopes, pathScanScope{
				target:   rt.target,
				folder:   folder,
				isVideo:  wanted && videoExtensions[ext],
				isTVShow: isTVShowDoc,
			})

		case errors.Is(statErr, os.ErrNotExist):
			matchedState := false
			missingScope := pathScanScope{target: rt.target, folder: rt.target, isMissing: true}
			for _, existing := range state {
				if missingScope.allowsDelete(existing) {
					matchedState = true
					break
				}
			}
			if !matchedState {
				return PathScanResult{}, fmt.Errorf("%w: %s", ErrScanPathUnavailable, rt.target)
			}
			scopes = append(scopes, missingScope)

		default:
			return PathScanResult{}, fmt.Errorf("%w: %v", ErrScanPathUnavailable, statErr)
		}
	}

	var candidates []candidate
	for root, rootWalk := range walksByRoot {
		appendRootCandidates(&candidates, root, rootWalk, lib, s.primary, state, movedItems)
		for _, p := range rootWalk.incompletePaths() {
			incompleteDirs[p] = struct{}{}
			warnings = append(warnings, Warning{Path: p, Reason: "子目录不可读，已保留该范围内的既有条目"})
		}
	}

	filterCandidate := func(c candidate) bool {
		for _, sc := range scopes {
			if sc.matchesCandidate(c) {
				return true
			}
		}
		return false
	}
	allowDelete := func(_ string, existing catalog.ItemState) bool {
		for _, sc := range scopes {
			if sc.allowsDelete(existing) {
				return true
			}
		}
		return false
	}

	res, changedItems, err := s.ingestCandidates(ctx, lib, started, state, candidates, incompleteDirs, warnings, nil, filterCandidate, allowDelete)
	if err != nil {
		return PathScanResult{}, err
	}
	return PathScanResult{
		LibraryID:    lib.ID,
		Result:       res,
		ChangedItems: changedItems,
	}, nil
}

// injectAncestorTVDocs walks ancestor directories between target and root
// non-recursively so targeted scans of TV seasons/episodes still resolve
// tvshow.nfo / season.nfo series hierarchy.
func injectAncestorTVDocs(ctx context.Context, root, folder string, dst *walkResult) {
	for dir := normalizePath(filepath.Dir(folder)); pathWithin(root, dir); dir = normalizePath(filepath.Dir(dir)) {
		if ctx.Err() != nil {
			return
		}
		entries, err := os.ReadDir(dir)
		if err == nil {
			for _, entry := range entries {
				if entry.IsDir() || ignoredEntryName(entry.Name()) {
					continue
				}
				name := entry.Name()
				ext, wanted := wantedExtension(name)
				if !wanted || videoExtensions[ext] {
					continue
				}
				info, err := entry.Info()
				if err != nil {
					continue
				}
				dst.addFileWithExt(dir, filepath.Join(dir, name), ext, info)
			}
		}
		if dir == root {
			break
		}
	}
}
