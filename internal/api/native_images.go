package api

import (
	"bytes"
	"errors"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"vfast/internal/index"
	"vfast/internal/model"
)

// handleNativeItemImageUpload 处理原始图片字节上传，并写回条目图片索引。
func (s *Server) handleNativeItemImageUpload(w http.ResponseWriter, r *http.Request) {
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
	kind := canonicalImageType(r.PathValue("type"))
	if kind == "" {
		respondError(w, CodeInvalidParam)
		return
	}
	imgIndex, code := nativeImageIndex(r.URL.Query().Get("index"))
	if code != CodeOK {
		respondError(w, code)
		return
	}
	mediaType := nativeMediaType(r)
	switch mediaType {
	case "image/jpeg", "image/png", "image/gif":
	default:
		respondError(w, CodeUnsupportedMedia)
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, nativeImageBodyLimit))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			respondError(w, CodeBodyTooLarge)
		} else {
			respondError(w, CodeInvalidParam)
		}
		return
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		respondError(w, CodeInvalidParam)
		return
	}
	if nativeImageConfigMIME(format) != mediaType {
		respondError(w, CodeUnsupportedMedia)
		return
	}
	if config.Width <= 0 || config.Height <= 0 ||
		int64(config.Width)*int64(config.Height) > nativeImageMaxPixels {
		respondError(w, CodeInvalidParam)
		return
	}
	decoded, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		respondError(w, CodeInvalidParam)
		return
	}
	bounds := decoded.Bounds()
	if bounds.Dx() <= 0 || bounds.Dy() <= 0 {
		respondError(w, CodeInvalidParam)
		return
	}
	name := nativeImageFilename(kind, imgIndex, mediaType)
	path := filepath.Join(item.Folder, name)
	if !s.pathWithinLibrary(item.LibraryID, path) {
		respondError(w, CodeForbidden)
		return
	}
	if err := atomicWriteFile(path, data, 0o644); err != nil {
		respondError(w, CodeInternal)
		return
	}
	info, err := os.Stat(path)
	if err != nil {
		respondError(w, CodeInternal)
		return
	}
	imageValue := model.Image{
		ItemID: item.ID, Type: kind, Index: imgIndex, Path: path,
		SizeBytes: info.Size(), MtimeNS: info.ModTime().UnixNano(),
		Width: bounds.Dx(), Height: bounds.Dy(),
		ETag: shortETag(path, info.Size(), info.ModTime().UnixNano()), Source: "api",
	}
	images := make([]model.Image, 0, len(item.Images)+1)
	replaced := false
	previousPath := ""
	for _, existing := range item.Images {
		sameSlot := strings.EqualFold(existing.Type, kind) && existing.Index == imgIndex
		if sameSlot {
			if !replaced {
				previousPath = existing.Path
				images = append(images, imageValue)
			}
			replaced = true
			continue
		}
		// 同一路径已属于另一个图片槽时只保留新上传的槽，避免删除文件后
		// 留下指向不存在文件的重复索引。
		if sameFilePath(existing.Path, path) {
			continue
		}
		images = append(images, existing)
	}
	if !replaced {
		images = append(images, imageValue)
	}
	if previousPath != "" && previousPath != path && s.pathWithinLibrary(item.LibraryID, previousPath) {
		if err := os.Remove(previousPath); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.log.Warn("remove replaced image failed", "item_id", item.ID, "path", previousPath, "error", err)
		}
	}
	item.Images = images
	item.UpdatedAt = time.Now().Unix()
	if s.scanner == nil {
		respondError(w, CodeInternal)
		return
	}
	stored, err := s.scanner.PersistItemWithRevision(r.Context(), item)
	if err != nil {
		respondError(w, CodeInternal)
		return
	}
	item = stored
	s.thumbnails.EvictItem(item.ID)
	s.applyItemMutation(index.Mutation{Upsert: &item})
	respondOK(w, imageValue)
}

func nativeImageConfigMIME(format string) string {
	switch strings.ToLower(format) {
	case "jpeg":
		return "image/jpeg"
	case "png":
		return "image/png"
	case "gif":
		return "image/gif"
	default:
		return ""
	}
}

// nativeImageFilename 保留上传格式的扩展名，避免把 PNG/GIF 字节写成 .jpg
// 后由静态文件服务返回错误的 Content-Type。
func nativeImageFilename(kind string, index int, mediaType string) string {
	name := imageFilename(kind, index)
	extension := filepath.Ext(name)
	switch mediaType {
	case "image/png":
		extension = ".png"
	case "image/gif":
		extension = ".gif"
	}
	return strings.TrimSuffix(name, filepath.Ext(name)) + extension
}

// handleNativeItemImageDelete 删除条目的一张约定图片并更新图片索引。
func (s *Server) handleNativeItemImageDelete(w http.ResponseWriter, r *http.Request) {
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
	kind := canonicalImageType(r.PathValue("type"))
	if kind == "" {
		respondError(w, CodeInvalidParam)
		return
	}
	imgIndex, code := nativeImageIndex(r.URL.Query().Get("index"))
	if code != CodeOK {
		respondError(w, code)
		return
	}
	var target model.Image
	found := false
	for _, existing := range item.Images {
		if strings.EqualFold(existing.Type, kind) && existing.Index == imgIndex {
			target = existing
			found = true
			break
		}
	}
	if !found {
		respondError(w, CodeNotFound)
		return
	}
	if target.Path == "" || !s.pathWithinLibrary(item.LibraryID, target.Path) {
		respondError(w, CodeForbidden)
		return
	}
	if info, err := os.Stat(target.Path); err == nil && info.IsDir() {
		respondError(w, CodeConflict)
		return
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		respondError(w, CodeInternal)
		return
	}
	if err := os.Remove(target.Path); err != nil && !errors.Is(err, os.ErrNotExist) {
		respondError(w, CodeInternal)
		return
	}
	images := make([]model.Image, 0, len(item.Images))
	for _, existing := range item.Images {
		if sameFilePath(existing.Path, target.Path) {
			continue
		}
		images = append(images, existing)
	}
	item.Images = images
	item.UpdatedAt = time.Now().Unix()
	if s.scanner == nil {
		respondError(w, CodeInternal)
		return
	}
	stored, err := s.scanner.PersistItemWithRevision(r.Context(), item)
	if err != nil {
		respondError(w, CodeInternal)
		return
	}
	item = stored
	s.thumbnails.EvictItem(item.ID)
	s.applyItemMutation(index.Mutation{Upsert: &item})
	respondOK(w, map[string]any{
		"deleted": true, "item_id": item.ID, "type": kind,
		"index": imgIndex, "path": target.Path,
	})
}

func sameFilePath(left, right string) bool {
	if left == "" || right == "" {
		return false
	}
	return strings.EqualFold(filepath.Clean(left), filepath.Clean(right))
}

func nativeImageIndex(raw string) (int, int) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, CodeOK
	}
	index, err := strconv.Atoi(raw)
	if err != nil {
		return 0, CodeInvalidParam
	}
	if index < 0 {
		return 0, CodeOutOfRange
	}
	return index, CodeOK
}
