package api

// evictItemCaches 清理条目关联的图片缩略图缓存。
func (s *Server) evictItemCaches(itemIDs []string) {
	if s == nil || s.thumbnails == nil {
		return
	}
	for _, itemID := range itemIDs {
		if itemID == "" {
			continue
		}
		s.thumbnails.EvictItem(itemID)
	}
}
