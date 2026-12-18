package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"vfast/internal/index"
	"vfast/internal/model"
)

const maxBatchDeleteItems = 200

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

func (s *Server) deleteSingleItem(ctx context.Context, ix *index.Index, id string) (int, string) {
	item, ok := ix.Item(id)
	if !ok {
		return CodeNotFound, ""
	}
	if item.IsTVContainer() {
		return CodeMethodNotAllowed, ""
	}
	paths := nativeItemMediaPaths(item)
	if len(paths) == 0 {
		return CodeNotFound, ""
	}
	library, ok := s.libraryByID(item.LibraryID)
	if !ok {
		return CodeNotFound, ""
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
			return CodeForbidden, ""
		}
		rel, valid := maintenanceRelative(rootPath, path)
		if !valid {
			root.Close()
			return CodeForbidden, ""
		}
		files = append(files, mediaFile{root, rel})
		info, statErr := root.Lstat(rel)
		switch {
		case statErr == nil && !info.Mode().IsRegular():
			return CodeForbidden, ""
		case statErr != nil && !errors.Is(statErr, os.ErrNotExist):
			return CodeForbidden, ""
		}
	}
	for _, file := range files {
		if err := file.root.Remove(file.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return CodeInternal, err.Error()
		}
	}
	if s.analysis != nil {
		_ = s.analysis.Delete(ctx, []string{item.ID})
	}
	if err := s.store.DeleteItems(ctx, []string{item.ID}); err != nil {
		return CodeInternal, ""
	}
	s.evictItemCaches([]string{item.ID})
	s.applyItemMutation(index.Mutation{DeleteID: item.ID})
	return CodeOK, ""
}

func (s *Server) handleNativeDeleteItem(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	id := r.PathValue("id")
	code, msg := s.deleteSingleItem(r.Context(), ix, id)
	if code != CodeOK {
		if msg != "" {
			respondCode(w, code, map[string]string{"error": msg})
		} else {
			respondError(w, code)
		}
		return
	}
	respondOK(w, map[string]string{"id": id, "status": "deleted"})
}

type batchDeleteItemResult struct {
	ID      string `json:"id"`
	Status  string `json:"status"`
	Code    int    `json:"code,omitempty"`
	Message string `json:"message,omitempty"`
}

type batchDeleteResponse struct {
	Deleted int                     `json:"deleted"`
	Failed  int                     `json:"failed"`
	Results []batchDeleteItemResult `json:"results"`
}

// handleNativeBatchDeleteItems 处理 POST /api/v1/items/batch-delete。
//
// 权限：write Bearer。按序批量删除指定影片/分集及其媒体文件，返回逐项成功/失败明细。
func (s *Server) handleNativeBatchDeleteItems(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	raw, code := nativeReadJSONObject(w, r, nativeLookupBodyLimit)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	if nativeRejectUnknownFields(raw, "item_ids") {
		respondError(w, CodeInvalidBody)
		return
	}
	rawIDs, exists := raw["item_ids"]
	if !exists || nativeRawIsNull(rawIDs) {
		respondError(w, CodeInvalidParam)
		return
	}
	var inputIDs []string
	if err := json.Unmarshal(rawIDs, &inputIDs); err != nil {
		respondError(w, CodeInvalidParam)
		return
	}
	uniqueIDs := make([]string, 0, len(inputIDs))
	seen := make(map[string]struct{}, len(inputIDs))
	for _, rawID := range inputIDs {
		id := strings.TrimSpace(rawID)
		if id == "" {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		uniqueIDs = append(uniqueIDs, id)
	}
	if len(uniqueIDs) == 0 {
		respondError(w, CodeInvalidParam)
		return
	}
	if len(uniqueIDs) > maxBatchDeleteItems {
		respondError(w, CodeOutOfRange)
		return
	}

	deleted := 0
	failed := 0
	results := make([]batchDeleteItemResult, 0, len(uniqueIDs))
	for _, id := range uniqueIDs {
		delCode, errMsg := s.deleteSingleItem(r.Context(), s.currentIndex(), id)
		if delCode == CodeOK {
			deleted++
			results = append(results, batchDeleteItemResult{ID: id, Status: "deleted"})
		} else {
			failed++
			msg := errMsg
			if msg == "" {
				msg = codeMessages[delCode]
			}
			results = append(results, batchDeleteItemResult{
				ID:      id,
				Status:  "failed",
				Code:    delCode,
				Message: msg,
			})
		}
	}
	respondOK(w, batchDeleteResponse{
		Deleted: deleted,
		Failed:  failed,
		Results: results,
	})
}
