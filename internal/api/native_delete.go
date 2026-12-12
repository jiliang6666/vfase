package api

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"

	"vfast/internal/index"
	"vfast/internal/model"
)

func nativeItemMediaPaths(item model.Item) []string {
	paths := make([]string, 0, len(item.Sources)+1)
	if item.Path != "" {
		paths = append(paths, item.Path)
	}
	for _, source := range item.Sources {
		if source.Path != "" {
			paths = append(paths, source.Path)
		}
	}
	unique := make([]string, 0, len(paths))
	seen := make(map[string]struct{}, len(paths))
	for _, path := range paths {
		path = filepath.Clean(path)
		if _, exists := seen[path]; !exists {
			seen[path] = struct{}{}
			unique = append(unique, path)
		}
	}
	return unique
}

func (s *Server) nativeMediaPathDeletable(item model.Item, path string) bool {
	library, ok := s.libraryByID(item.LibraryID)
	if !ok || maintenanceRootPath(library, path) == "" {
		return false
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return true
	}
	return err == nil && !info.IsDir() && info.Mode()&os.ModeSymlink == 0
}

func (s *Server) nativeCanDelete(r *http.Request, item model.Item) bool {
	if item.IsTVContainer() {
		return false
	}
	level, outcome := s.credentialLevel(r)
	if outcome != authOK || level < accessWrite {
		return false
	}
	paths := nativeItemMediaPaths(item)
	if len(paths) == 0 {
		return false
	}
	for _, path := range paths {
		if !s.nativeMediaPathDeletable(item, path) {
			return false
		}
	}
	return true
}

func (s *Server) handleNativeDeleteItem(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	item, ok := ix.Item(r.PathValue("id"))
	if !ok {
		respondError(w, CodeNotFound)
		return
	}
	if item.IsTVContainer() {
		respondError(w, CodeMethodNotAllowed)
		return
	}
	paths := nativeItemMediaPaths(item)
	if len(paths) == 0 {
		respondError(w, CodeNotFound)
		return
	}
	library, ok := s.libraryByID(item.LibraryID)
	if !ok {
		respondError(w, CodeNotFound)
		return
	}
	type mediaFile struct {
		root *os.Root
		path string
	}
	files := make([]mediaFile, 0, len(paths))
	defer func() {
		for _, file := range files {
			_ = file.root.Close()
		}
	}()
	for _, path := range paths {
		rootPath := maintenanceRootPath(library, path)
		root, err := maintenanceOpenRoot(rootPath)
		if err != nil {
			respondError(w, CodeForbidden)
			return
		}
		rel, valid := maintenanceRelative(rootPath, path)
		if !valid {
			root.Close()
			respondError(w, CodeForbidden)
			return
		}
		files = append(files, mediaFile{root, rel})
		info, statErr := root.Lstat(rel)
		switch {
		case statErr == nil && !info.Mode().IsRegular():
			respondError(w, CodeForbidden)
			return
		case statErr != nil && !errors.Is(statErr, os.ErrNotExist):
			respondError(w, CodeForbidden)
			return
		}
	}
	for _, file := range files {
		if err := file.root.Remove(file.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			respondCode(w, CodeInternal, map[string]string{"error": err.Error()})
			return
		}
	}
	if s.analysis != nil {
		_ = s.analysis.Delete(r.Context(), []string{item.ID})
	}
	if err := s.store.DeleteItems(r.Context(), []string{item.ID}); err != nil {
		respondError(w, CodeInternal)
		return
	}
	s.evictItemCaches([]string{item.ID})
	s.applyItemMutation(index.Mutation{DeleteID: item.ID})
	respondOK(w, map[string]string{"id": item.ID, "status": "deleted"})
}
