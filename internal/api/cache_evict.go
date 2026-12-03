package api

import (
	"path/filepath"

	"vfast/internal/feature"
)

// evictItemCaches 清理条目关联的图片缩略图与 Trickplay 缓存。
func (s *Server) evictItemCaches(itemIDs []string) {
	if s == nil {
		return
	}
	trickplayDir := filepath.Join(s.cfg.DataDir, "cache", "trickplay")
	for _, itemID := range itemIDs {
		if itemID == "" {
			continue
		}
		s.thumbnails.EvictItem(itemID)
		feature.EvictTrickplayItem(trickplayDir, itemID)
	}
}
