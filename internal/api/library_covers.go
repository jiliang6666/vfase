package api

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"vfast/internal/config"
	"vfast/internal/index"
	"vfast/internal/model"
)

const (
	libraryCoverSlotPoster     = "poster"
	libraryCoverSlotThumb      = "thumb"
	libraryCoverSourceUpload   = "custom_upload"
	libraryCoverSourceRoot     = "custom_root"
	libraryCoverSourceItem     = "item"
	libraryCoverSameItemWindow = 20
	libraryCoverDailyPoolLimit = 64
	libraryCoversDirName       = "library_covers"
)

var libraryCoverExtensions = []string{".jpg", ".jpeg", ".png", ".webp", ".gif"}

var libraryCoverTimeLayouts = []string{
	time.RFC3339Nano,
	time.RFC3339,
	"2006-01-02T15:04:05",
	"2006-01-02 15:04:05",
	"2006-01-02",
}

// libraryCover 是 GET /api/v1/libraries 返回的媒体库封面元数据。
type libraryCover struct {
	URL    string `json:"url"`
	Source string `json:"source"`
	ItemID string `json:"item_id,omitempty"`
	Type   string `json:"type"`
	ETag   string `json:"etag"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
}

type resolvedLibraryCover struct {
	Meta       libraryCover
	Path       string
	SizeBytes  int64
	MtimeNS    int64
	CacheKeyID string
	ImageIndex int
}

func canonicalLibraryCoverSlot(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "poster", "primary":
		return libraryCoverSlotPoster
	case "thumb":
		return libraryCoverSlotThumb
	default:
		return ""
	}
}

func libraryCoverExt(mediaType string) string {
	switch mediaType {
	case "image/png":
		return ".png"
	case "image/gif":
		return ".gif"
	default:
		return ".jpg"
	}
}

func libraryCoverCacheKey(libraryID string) string {
	return "library:" + libraryID
}

func (s *Server) libraryCoversDir(libraryID string) string {
	if s.cfg.DataDir == "" {
		return ""
	}
	return filepath.Join(s.cfg.DataDir, libraryCoversDirName, libraryID)
}

func (s *Server) removeLibraryCustomCovers(libraryID string) {
	if dir := s.libraryCoversDir(libraryID); dir != "" {
		if err := os.RemoveAll(dir); err != nil && !errors.Is(err, os.ErrNotExist) && s.log != nil {
			s.log.Warn("remove library custom covers failed", "library", libraryID, "error", err)
		}
	}
	if s.thumbnails != nil {
		s.thumbnails.EvictItem(libraryCoverCacheKey(libraryID))
	}
}

func (s *Server) findCustomLibraryCover(library config.Library, slot string) *resolvedLibraryCover {
	if dir := s.libraryCoversDir(library.ID); dir != "" {
		if cover := probeLibraryCoverFile(dir, library.ID, slot, libraryCoverSourceUpload); cover != nil {
			return cover
		}
	}
	for _, root := range library.Roots {
		if cover := probeLibraryCoverFile(root, library.ID, slot, libraryCoverSourceRoot); cover != nil {
			return cover
		}
	}
	return nil
}

func probeLibraryCoverFile(dir, libraryID, slot, source string) *resolvedLibraryCover {
	for _, ext := range libraryCoverExtensions {
		path := filepath.Join(dir, slot+ext)
		info, err := os.Stat(path)
		if err != nil || info.IsDir() {
			continue
		}
		mtimeNS := info.ModTime().UnixNano()
		etag := shortETag(path, info.Size(), mtimeNS)
		width, height := probeImageDimensions(path)
		return &resolvedLibraryCover{
			Meta: libraryCover{
				URL:    "/api/v1/libraries/" + url.PathEscape(libraryID) + "/images/" + slot + "?etag=" + url.QueryEscape(etag),
				Source: source,
				Type:   slot,
				ETag:   etag,
				Width:  width,
				Height: height,
			},
			Path:       path,
			SizeBytes:  info.Size(),
			MtimeNS:    mtimeNS,
			CacheKeyID: libraryCoverCacheKey(libraryID),
			ImageIndex: 0,
		}
	}
	return nil
}

func probeImageDimensions(path string) (int, int) {
	file, err := os.Open(path)
	if err != nil {
		return 0, 0
	}
	defer file.Close()
	cfg, _, err := image.DecodeConfig(file)
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return 0, 0
	}
	return cfg.Width, cfg.Height
}

func itemPosterImage(item *model.Item) (model.Image, bool) {
	for _, img := range item.Images {
		if strings.EqualFold(img.Type, model.ImagePrimary) {
			return img, true
		}
	}
	return model.Image{}, false
}

func itemThumbImage(item *model.Item) (model.Image, bool) {
	var backdrop *model.Image
	for i := range item.Images {
		img := item.Images[i]
		if strings.EqualFold(img.Type, model.ImageThumb) {
			return img, true
		}
		if backdrop == nil && strings.EqualFold(img.Type, model.ImageBackdrop) {
			copyImg := img
			backdrop = &copyImg
		}
	}
	if backdrop != nil {
		return *backdrop, true
	}
	return model.Image{}, false
}

func itemImageToLibraryCover(item *model.Item, img model.Image) *resolvedLibraryCover {
	urlStr := "/api/v1/items/" + url.PathEscape(item.ID) + "/images/" + url.PathEscape(img.Type)
	if img.ETag != "" {
		urlStr += "?etag=" + url.QueryEscape(img.ETag)
	}
	return &resolvedLibraryCover{
		Meta: libraryCover{
			URL:    urlStr,
			Source: libraryCoverSourceItem,
			ItemID: item.ID,
			Type:   img.Type,
			ETag:   img.ETag,
			Width:  img.Width,
			Height: img.Height,
		},
		Path:       img.Path,
		SizeBytes:  img.SizeBytes,
		MtimeNS:    img.MtimeNS,
		CacheKeyID: item.ID,
		ImageIndex: img.Index,
	}
}

func itemAddedTimestamp(item *model.Item) int64 {
	raw := strings.TrimSpace(item.DateCreated)
	if raw != "" {
		if ts, ok := parseRFC3339Fast(raw); ok {
			return ts
		}
		for _, layout := range libraryCoverTimeLayouts {
			if parsed, err := time.Parse(layout, raw); err == nil {
				return parsed.Unix()
			}
		}
	}
	if item.UpdatedAt > 0 {
		return item.UpdatedAt
	}
	return 0
}

func parseRFC3339Fast(s string) (int64, bool) {
	if len(s) < 20 || s[4] != '-' || s[7] != '-' || s[10] != 'T' || s[13] != ':' || s[16] != ':' {
		return 0, false
	}
	d2 := func(i int) (int, bool) {
		a, b := s[i]-'0', s[i+1]-'0'
		if a > 9 || b > 9 {
			return 0, false
		}
		return int(a)*10 + int(b), true
	}
	y1, ok1 := d2(0)
	y2, ok2 := d2(2)
	mon, ok3 := d2(5)
	day, ok4 := d2(8)
	hr, ok5 := d2(11)
	minVal, ok6 := d2(14)
	sec, ok7 := d2(17)
	if !ok1 || !ok2 || !ok3 || !ok4 || !ok5 || !ok6 || !ok7 {
		return 0, false
	}
	year := y1*100 + y2
	if mon < 1 || mon > 12 || day < 1 || day > 31 || hr > 23 || minVal > 59 || sec > 59 {
		return 0, false
	}
	pos := 19
	if pos < len(s) && s[pos] == '.' {
		pos++
		digits := 0
		for pos < len(s) && s[pos] >= '0' && s[pos] <= '9' {
			pos++
			digits++
		}
		if digits == 0 {
			return 0, false
		}
	}
	if pos >= len(s) {
		return 0, false
	}
	tzOffset := 0
	if s[pos] == 'Z' {
		if pos+1 != len(s) {
			return 0, false
		}
	} else if s[pos] == '+' || s[pos] == '-' {
		if pos+6 != len(s) || s[pos+3] != ':' {
			return 0, false
		}
		offH, okH := d2(pos + 1)
		offM, okM := d2(pos + 4)
		if !okH || !okM || offH > 23 || offM > 59 {
			return 0, false
		}
		tzOffset = offH*3600 + offM*60
		if s[pos] == '-' {
			tzOffset = -tzOffset
		}
	} else {
		return 0, false
	}
	t := time.Date(year, time.Month(mon), day, hr, minVal, sec, 0, time.UTC)
	if int(t.Month()) != mon || t.Day() != day {
		return 0, false
	}
	return t.Unix() - int64(tzOffset), true
}

func itemNormalizedRating(item *model.Item) float64 {
	if math.IsNaN(item.CommunityRating) || item.CommunityRating <= 0 {
		return 0
	}
	return item.CommunityRating
}

func (s *Server) resolveLibraryCovers(library config.Library, candidates []*model.Item, mode string, now time.Time) (*resolvedLibraryCover, *resolvedLibraryCover) {
	poster := s.findCustomLibraryCover(library, libraryCoverSlotPoster)
	thumb := s.findCustomLibraryCover(library, libraryCoverSlotThumb)
	if poster != nil && thumb != nil {
		return poster, thumb
	}

	ordered := orderLibraryCoverCandidates(library.ID, candidates, mode, now)
	if len(ordered) == 0 {
		return poster, thumb
	}

	if poster == nil && thumb == nil {
		window := min(len(ordered), libraryCoverSameItemWindow)
		for _, item := range ordered[:window] {
			pImg, hasPoster := itemPosterImage(item)
			tImg, hasThumb := itemThumbImage(item)
			if hasPoster && hasThumb {
				return itemImageToLibraryCover(item, pImg), itemImageToLibraryCover(item, tImg)
			}
		}
	}

	if poster == nil {
		for _, item := range ordered {
			if pImg, ok := itemPosterImage(item); ok {
				poster = itemImageToLibraryCover(item, pImg)
				break
			}
		}
	}

	if thumb == nil {
		for _, item := range ordered {
			if tImg, ok := itemThumbImage(item); ok {
				thumb = itemImageToLibraryCover(item, tImg)
				break
			}
		}
	}

	// 全库没有任何横图（Thumb/Backdrop）时，才退回到竖图 Primary 兜底。
	if thumb == nil {
		if poster != nil && poster.Meta.Source == libraryCoverSourceItem {
			copyPoster := *poster
			thumb = &copyPoster
		} else {
			for _, item := range ordered {
				if pImg, ok := itemPosterImage(item); ok {
					thumb = itemImageToLibraryCover(item, pImg)
					break
				}
			}
		}
	}

	return poster, thumb
}

func orderLibraryCoverCandidates(libraryID string, items []*model.Item, mode string, now time.Time) []*model.Item {
	if len(items) == 0 {
		return nil
	}
	hasPrimaryType := false
	for _, item := range items {
		if item.Type == model.TypeMovie || item.Type == model.TypeSeries {
			hasPrimaryType = true
			break
		}
	}
	type coverSortable struct {
		item   *model.Item
		rating float64
		added  int64
	}
	entries := make([]coverSortable, 0, len(items))
	for _, item := range items {
		if hasPrimaryType && item.Type != model.TypeMovie && item.Type != model.TypeSeries {
			continue
		}
		_, hasPoster := itemPosterImage(item)
		_, hasThumb := itemThumbImage(item)
		if !hasPoster && !hasThumb {
			continue
		}
		entries = append(entries, coverSortable{
			item:   item,
			rating: itemNormalizedRating(item),
			added:  itemAddedTimestamp(item),
		})
	}
	if len(entries) == 0 {
		return nil
	}

	switch mode {
	case config.CoverModeTopRated:
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].rating != entries[j].rating {
				return entries[i].rating > entries[j].rating
			}
			if entries[i].added != entries[j].added {
				return entries[i].added > entries[j].added
			}
			return entries[i].item.ID < entries[j].item.ID
		})
	default:
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].added != entries[j].added {
				return entries[i].added > entries[j].added
			}
			return entries[i].item.ID < entries[j].item.ID
		})
	}

	filtered := make([]*model.Item, len(entries))
	for i, e := range entries {
		filtered[i] = e.item
	}

	if mode == config.CoverModeDaily && len(filtered) > 1 {
		poolSize := min(len(filtered), libraryCoverDailyPoolLimit)
		sum := sha256.Sum256([]byte(libraryID + "|" + now.Format("2006-01-02")))
		offset := int(binary.BigEndian.Uint64(sum[:8]) % uint64(poolSize))
		if offset > 0 {
			rotated := make([]*model.Item, 0, len(filtered))
			rotated = append(rotated, filtered[offset:poolSize]...)
			rotated = append(rotated, filtered[:offset]...)
			rotated = append(rotated, filtered[poolSize:]...)
			filtered = rotated
		}
	}

	return filtered
}

func (s *Server) libraryCandidates(ix *index.Index, libraryID string) []*model.Item {
	if ix == nil {
		return nil
	}
	var items []*model.Item
	ix.ForEachMatch(index.Query{LibraryIDs: []string{libraryID}}, func(item *model.Item) bool {
		items = append(items, item)
		return true
	})
	return items
}

// handleLibraryImage 处理 GET /api/v1/libraries/{id}/images/{type}。
//
// 权限：read。按自定义封面优先、自动选片兜底的规则返回媒体库 poster 或 thumb 图片，
// 支持 maxWidth/maxHeight 服务端降采样与 ETag/304 协商。
func (s *Server) handleLibraryImage(w http.ResponseWriter, r *http.Request) {
	library, ok := s.libraryByID(r.PathValue("id"))
	if !ok {
		respondError(w, CodeLibraryNotFound)
		return
	}
	slot := canonicalLibraryCoverSlot(r.PathValue("type"))
	if slot == "" {
		respondError(w, CodeInvalidParam)
		return
	}
	mode := strings.TrimSpace(r.URL.Query().Get("cover_mode"))
	if mode == "" {
		mode = library.EffectiveCoverMode()
	} else if !config.ValidCoverMode(mode) {
		respondError(w, CodeInvalidParam)
		return
	}
	maxWidth, code := parseImageDimension(r.URL.Query().Get("maxWidth"))
	if code != 0 {
		respondError(w, code)
		return
	}
	maxHeight, code := parseImageDimension(r.URL.Query().Get("maxHeight"))
	if code != 0 {
		respondError(w, code)
		return
	}

	candidates := s.libraryCandidates(s.currentIndex(), library.ID)
	poster, thumb := s.resolveLibraryCovers(library, candidates, mode, time.Now())
	chosen := poster
	if slot == libraryCoverSlotThumb {
		chosen = thumb
	}
	if chosen == nil {
		respondError(w, CodeNotFound)
		return
	}

	s.serveItemImage(w, r, chosen.CacheKeyID, model.Image{
		ItemID:    chosen.CacheKeyID,
		Type:      chosen.Meta.Type,
		Index:     chosen.ImageIndex,
		Path:      chosen.Path,
		SizeBytes: chosen.SizeBytes,
		MtimeNS:   chosen.MtimeNS,
		Width:     chosen.Meta.Width,
		Height:    chosen.Meta.Height,
		ETag:      chosen.Meta.ETag,
	}, maxWidth, maxHeight)
}

// handleLibraryImageUpload 处理 POST /api/v1/libraries/{id}/images/{type}。
//
// 权限：write Bearer。上传媒体库自定义封面（poster 或 thumb），保存到 data_dir/library_covers/<id>/。
func (s *Server) handleLibraryImageUpload(w http.ResponseWriter, r *http.Request) {
	library, ok := s.libraryByID(r.PathValue("id"))
	if !ok {
		respondError(w, CodeLibraryNotFound)
		return
	}
	slot := canonicalLibraryCoverSlot(r.PathValue("type"))
	if slot == "" {
		respondError(w, CodeInvalidParam)
		return
	}
	dir := s.libraryCoversDir(library.ID)
	if dir == "" {
		respondError(w, CodeInternal)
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
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		respondError(w, CodeInvalidParam)
		return
	}
	if nativeImageConfigMIME(format) != mediaType {
		respondError(w, CodeUnsupportedMedia)
		return
	}
	if cfg.Width <= 0 || cfg.Height <= 0 || int64(cfg.Width)*int64(cfg.Height) > nativeImageMaxPixels {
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

	if err := os.MkdirAll(dir, 0o755); err != nil {
		respondError(w, CodeInternal)
		return
	}
	ext := libraryCoverExt(mediaType)
	targetPath := filepath.Join(dir, slot+ext)
	if err := atomicWriteFile(targetPath, data, 0o644); err != nil {
		respondError(w, CodeInternal)
		return
	}
	for _, otherExt := range libraryCoverExtensions {
		if otherExt == ext {
			continue
		}
		otherPath := filepath.Join(dir, slot+otherExt)
		if err := os.Remove(otherPath); err != nil && !errors.Is(err, os.ErrNotExist) && s.log != nil {
			s.log.Warn("remove replaced library cover failed", "library", library.ID, "path", otherPath, "error", err)
		}
	}
	info, err := os.Stat(targetPath)
	if err != nil {
		respondError(w, CodeInternal)
		return
	}
	if s.thumbnails != nil {
		s.thumbnails.EvictItem(libraryCoverCacheKey(library.ID))
	}
	etag := shortETag(targetPath, info.Size(), info.ModTime().UnixNano())
	respondOK(w, libraryCover{
		URL:    "/api/v1/libraries/" + url.PathEscape(library.ID) + "/images/" + slot + "?etag=" + url.QueryEscape(etag),
		Source: libraryCoverSourceUpload,
		Type:   slot,
		ETag:   etag,
		Width:  bounds.Dx(),
		Height: bounds.Dy(),
	})
}

// handleLibraryImageDelete 处理 DELETE /api/v1/libraries/{id}/images/{type}。
//
// 权限：write Bearer。删除通过后台上传的媒体库自定义封面，不删除媒体根目录下的文件。
func (s *Server) handleLibraryImageDelete(w http.ResponseWriter, r *http.Request) {
	library, ok := s.libraryByID(r.PathValue("id"))
	if !ok {
		respondError(w, CodeLibraryNotFound)
		return
	}
	slot := canonicalLibraryCoverSlot(r.PathValue("type"))
	if slot == "" {
		respondError(w, CodeInvalidParam)
		return
	}
	dir := s.libraryCoversDir(library.ID)
	if dir == "" {
		respondError(w, CodeInternal)
		return
	}
	removed := false
	for _, ext := range libraryCoverExtensions {
		path := filepath.Join(dir, slot+ext)
		if err := os.Remove(path); err == nil {
			removed = true
		} else if !errors.Is(err, os.ErrNotExist) {
			respondError(w, CodeInternal)
			return
		}
	}
	if !removed {
		respondError(w, CodeNotFound)
		return
	}
	if s.thumbnails != nil {
		s.thumbnails.EvictItem(libraryCoverCacheKey(library.ID))
	}
	respondOK(w, map[string]any{
		"deleted":    true,
		"library_id": library.ID,
		"type":       slot,
	})
}
