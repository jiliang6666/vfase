// Package thumbnail builds and caches downscaled item images.
package thumbnail

import (
	"bytes"
	"container/list"
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	"image/jpeg"
	_ "image/png"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/bradfitz/resizejpeg"
	"golang.org/x/image/draw"
)

const (
	// MaxDimension is the largest width or height accepted by the HTTP API.
	MaxDimension = 8192

	defaultCapacity     = 2048
	jpegQuality         = 85
	maxTargetPixels     = 20_000_000
	maxSourcePixels     = 200_000_000
	maxBuildWorkersHard = 8
)

// Request describes one thumbnail lookup. Source metadata participates in the
// cache key, so a rescan or source update naturally invalidates old entries.
type Request struct {
	ItemID          string
	Type            string
	Index           int
	SourcePath      string
	SourceETag      string
	SourceMTimeNS   int64
	SourceSizeBytes int64
	SourceWidth     int
	SourceHeight    int
	MaxWidth        int
	MaxHeight       int
}

// Result points at either a generated cache file or the original source.
type Result struct {
	Path    string
	MTimeNS int64
}

// Cache stores generated JPEG thumbnails on disk and keeps a bounded LRU of
// recently used cache paths both in memory and on disk.
type Cache struct {
	root     string
	capacity int
	diskMu   sync.RWMutex
	buildSem chan struct{}

	mu       sync.Mutex
	clearGen uint64
	order    *list.List
	entries  map[string]*list.Element
	itemKeys map[string]map[string]struct{}
	inflight map[string]*flight
}

type cacheEntry struct {
	key     string
	itemID  string
	path    string
	mtimeNS int64
}

type flight struct {
	done   chan struct{}
	result Result
	err    error
}

// New creates a thumbnail cache rooted at root. A non-positive capacity uses
// the default of 2048 entries.
func New(root string, capacity int) *Cache {
	if capacity <= 0 {
		capacity = defaultCapacity
	}
	workers := min(maxBuildWorkersHard, max(2, runtime.NumCPU()))
	cache := &Cache{
		root:     filepath.Clean(root),
		capacity: capacity,
		buildSem: make(chan struct{}, workers),
		order:    list.New(),
		entries:  make(map[string]*list.Element),
		itemKeys: make(map[string]map[string]struct{}),
		inflight: make(map[string]*flight),
	}
	cache.removeLegacyFiles()
	return cache
}

// Get returns a cached thumbnail, generates one, or falls back to the source
// path when the image cannot be decoded or the cache cannot be written.
func (c *Cache) Get(req Request) (Result, error) {
	source := Result{Path: req.SourcePath, MTimeNS: req.SourceMTimeNS}
	if c == nil || (req.MaxWidth <= 0 && req.MaxHeight <= 0) {
		return source, nil
	}
	key := cacheKey(req)
	cachePath := filepath.Join(c.root, cacheFileName(req))

	c.diskMu.RLock()
	if result, ok := c.fromMemory(key); ok {
		c.diskMu.RUnlock()
		return result, nil
	}
	if result, ok := existingResult(cachePath); ok {
		c.rememberForItem(req.ItemID, key, result)
		c.diskMu.RUnlock()
		return result, nil
	}
	startGen := c.currentClearGen()
	c.diskMu.RUnlock()

	return c.buildOnce(key, cachePath, req, startGen)
}

// EvictItem removes cached thumbnails associated with itemID from both memory
// and disk. Safe to call on a nil Cache.
func (c *Cache) EvictItem(itemID string) {
	if c == nil || itemID == "" {
		return
	}
	c.diskMu.Lock()
	defer c.diskMu.Unlock()

	var toRemove []string
	c.mu.Lock()
	keys := c.itemKeys[itemID]
	for key := range keys {
		if elem, ok := c.entries[key]; ok {
			entry := elem.Value.(*cacheEntry)
			if c.isOwnedCacheFile(entry.path) {
				toRemove = append(toRemove, entry.path)
			}
			c.removeLocked(elem)
		}
	}
	delete(c.itemKeys, itemID)
	c.mu.Unlock()

	for _, path := range toRemove {
		_ = os.Remove(path)
	}

	prefix := itemCachePrefix(itemID) + "-"
	entries, err := os.ReadDir(c.root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".jpg") {
			continue
		}
		_ = os.Remove(filepath.Join(c.root, name))
	}
}

// DimensionETag derives a stable ETag for a requested thumbnail size. Requests
// without a size limit retain the source ETag unchanged.
func DimensionETag(sourceETag string, maxWidth, maxHeight int) string {
	if maxWidth <= 0 && maxHeight <= 0 {
		return sourceETag
	}
	sum := sha1.Sum([]byte(fmt.Sprintf("%s|%d|%d", sourceETag, maxWidth, maxHeight)))
	return hex.EncodeToString(sum[:])[:32]
}

func cacheKey(req Request) string {
	sum := sha1.Sum([]byte(fmt.Sprintf(
		"%s\x00%s\x00%d\x00%d\x00%d\x00%s\x00%s\x00%d\x00%d\x00%d\x00%d",
		req.ItemID, req.Type, req.Index, req.MaxWidth, req.MaxHeight,
		req.SourceETag, req.SourcePath, req.SourceMTimeNS, req.SourceSizeBytes,
		req.SourceWidth, req.SourceHeight,
	)))
	return hex.EncodeToString(sum[:])
}

func itemCachePrefix(itemID string) string {
	sum := sha1.Sum([]byte(itemID))
	return hex.EncodeToString(sum[:])
}

func cacheFileName(req Request) string {
	return itemCachePrefix(req.ItemID) + "-" + cacheKey(req) + ".jpg"
}

func (c *Cache) currentClearGen() uint64 {
	c.mu.Lock()
	gen := c.clearGen
	c.mu.Unlock()
	return gen
}

func (c *Cache) acquireBuildSlot() {
	if c.buildSem != nil {
		c.buildSem <- struct{}{}
	}
}

func (c *Cache) releaseBuildSlot() {
	if c.buildSem != nil {
		<-c.buildSem
	}
}

func (c *Cache) buildOnce(key, cachePath string, req Request, startGen uint64) (Result, error) {
	c.mu.Lock()
	if pending, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		<-pending.done
		return pending.result, pending.err
	}
	pending := &flight{done: make(chan struct{})}
	c.inflight[key] = pending
	c.mu.Unlock()

	result, err, evicted := c.buildAndRemember(key, cachePath, req, startGen)
	for _, path := range evicted {
		_ = os.Remove(path)
	}

	c.mu.Lock()
	delete(c.inflight, key)
	pending.result = result
	pending.err = err
	close(pending.done)
	c.mu.Unlock()
	return result, err
}

func (c *Cache) buildAndRemember(key, cachePath string, req Request, startGen uint64) (Result, error, []string) {
	c.acquireBuildSlot()
	encoded, sourceFallback, shouldWrite, err := c.renderForBuild(req)
	c.releaseBuildSlot()
	if err != nil || !shouldWrite {
		return sourceFallback, err, nil
	}

	c.diskMu.RLock()
	defer c.diskMu.RUnlock()
	if c.currentClearGen() != startGen {
		return sourceFallback, nil, nil
	}
	if err := writeJPEGBytes(cachePath, encoded); err != nil {
		return sourceFallback, err, nil
	}
	result, ok := existingResult(cachePath)
	if !ok {
		return sourceFallback, fmt.Errorf("thumbnail cache file missing after write: %s", cachePath), nil
	}
	c.mu.Lock()
	evicted := c.rememberLockedItem(req.ItemID, key, result)
	c.mu.Unlock()
	return result, nil, evicted
}

func (c *Cache) renderForBuild(req Request) ([]byte, Result, bool, error) {
	source := Result{Path: req.SourcePath, MTimeNS: req.SourceMTimeNS}
	width, height := req.SourceWidth, req.SourceHeight
	if width <= 0 || height <= 0 {
		cfg, err := decodeConfig(req.SourcePath)
		if err != nil {
			return nil, source, false, err
		}
		width, height = cfg.Width, cfg.Height
	}

	targetWidth, targetHeight, resize := fitDimensions(width, height, req.MaxWidth, req.MaxHeight)
	if !resize {
		return nil, source, false, nil
	}
	// 超大目标或超大源图直接回退原图，避免一次缩放占用数百 MB 内存。
	if int64(width)*int64(height) > maxSourcePixels ||
		int64(targetWidth)*int64(targetHeight) > maxTargetPixels {
		return nil, source, false, nil
	}
	encoded, err := encodeScaledJPEG(req.SourcePath, targetWidth, targetHeight)
	if err != nil {
		return nil, source, false, err
	}
	return encoded, source, true, nil
}

func fitDimensions(width, height, maxWidth, maxHeight int) (int, int, bool) {
	if width <= 0 || height <= 0 || (maxWidth <= 0 && maxHeight <= 0) {
		return width, height, false
	}
	if (maxWidth <= 0 || width <= maxWidth) && (maxHeight <= 0 || height <= maxHeight) {
		return width, height, false
	}
	if maxWidth > 0 && maxHeight > 0 {
		if int64(width)*int64(maxHeight) > int64(height)*int64(maxWidth) {
			return maxWidth, scaleDimension(height, maxWidth, width), true
		}
		return scaleDimension(width, maxHeight, height), maxHeight, true
	}
	if maxWidth > 0 {
		return maxWidth, scaleDimension(height, maxWidth, width), true
	}
	return scaleDimension(width, maxHeight, height), maxHeight, true
}

func scaleDimension(value, target, source int) int {
	if value <= 0 || target <= 0 || source <= 0 {
		return value
	}
	scaled := int(math.Round(float64(value) * float64(target) / float64(source)))
	if scaled < 1 {
		return 1
	}
	return scaled
}

func decodeConfig(path string) (image.Config, error) {
	file, err := os.Open(path)
	if err != nil {
		return image.Config{}, err
	}
	defer file.Close()
	cfg, _, err := image.DecodeConfig(file)
	return cfg, err
}

func (c *Cache) writeJPEG(cachePath, sourcePath string, width, height int) error {
	encoded, err := encodeScaledJPEG(sourcePath, width, height)
	if err != nil {
		return err
	}
	return writeJPEGBytes(cachePath, encoded)
}

func encodeScaledJPEG(sourcePath string, width, height int) ([]byte, error) {
	if encoded, ok := encodeScaledJPEGFast(sourcePath, width, height); ok {
		return encoded, nil
	}
	return encodeScaledJPEGGeneric(sourcePath, width, height)
}

// encodeScaledJPEGFast uses the JPEG decoder's reduced IDCT path, avoiding a
// full-resolution pixel buffer just to discard most of it during thumbnailing.
func encodeScaledJPEGFast(sourcePath string, width, height int) ([]byte, bool) {
	file, err := os.Open(sourcePath)
	if err != nil {
		return nil, false
	}
	defer file.Close()
	var magic [3]byte
	if count, err := file.Read(magic[:]); err != nil || count != len(magic) ||
		magic[0] != 0xff || magic[1] != 0xd8 || magic[2] != 0xff {
		return nil, false
	}
	if _, err := file.Seek(0, 0); err != nil {
		return nil, false
	}
	scaled, err := resizejpeg.DecodeThumbnail(file, width, height, &resizejpeg.ResizeOptions{
		Filter: resizejpeg.CatmullRom, ThumbnailHeadroom: 2, Workers: 1,
		AllowFullDecode: true, MaxSourcePixels: maxSourcePixels,
	})
	if err != nil {
		return nil, false
	}
	var buffer bytes.Buffer
	if err := jpeg.Encode(&buffer, scaled, &jpeg.Options{Quality: jpegQuality}); err != nil {
		return nil, false
	}
	return buffer.Bytes(), true
}

func encodeScaledJPEGGeneric(sourcePath string, width, height int) ([]byte, error) {
	if width <= 0 || height <= 0 {
		return nil, fmt.Errorf("invalid thumbnail dimensions: %dx%d", width, height)
	}
	source, err := os.Open(sourcePath)
	if err != nil {
		return nil, err
	}
	decoded, _, err := image.Decode(source)
	source.Close()
	if err != nil {
		return nil, err
	}

	scaled := image.NewRGBA(image.Rect(0, 0, width, height))
	draw.Draw(scaled, scaled.Bounds(), image.NewUniform(color.White), image.Point{}, draw.Src)
	var scaler draw.Scaler = draw.CatmullRom
	sourceBounds := decoded.Bounds()
	// 大比例缩小时 CatmullRom 会为每个目标像素遍历很宽的源窗口，24MP
	// 图片通常需要数百毫秒；ApproxBiLinear 对缩略图外观几乎无差别，且
	// 能把重采样开销降一个数量级。轻度缩放仍保留 CatmullRom 质量。
	if int64(sourceBounds.Dx()) > int64(width)*4 || int64(sourceBounds.Dy()) > int64(height)*4 {
		scaler = draw.ApproxBiLinear
	}
	scaler.Scale(scaled, scaled.Bounds(), decoded, sourceBounds, draw.Over, nil)

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, scaled, &jpeg.Options{Quality: jpegQuality}); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeJPEGBytes(cachePath string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(cachePath), 0o755); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(cachePath), ".thumb-*.tmp")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer func() {
		_ = temp.Close()
		if tempPath != "" {
			_ = os.Remove(tempPath)
		}
	}()

	if _, err := temp.Write(data); err != nil {
		return err
	}
	if err := temp.Chmod(0o644); err != nil {
		return err
	}
	now := time.Now()
	if err := os.Chtimes(tempPath, now, now); err != nil {
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tempPath, cachePath); err != nil {
		return err
	}
	tempPath = ""
	return nil
}

func existingResult(path string) (Result, bool) {
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		return Result{}, false
	}
	return Result{Path: path, MTimeNS: info.ModTime().UnixNano()}, true
}

func (c *Cache) fromMemory(key string) (Result, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, ok := c.entries[key]
	if !ok {
		return Result{}, false
	}
	entry := elem.Value.(*cacheEntry)
	info, err := os.Stat(entry.path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
		c.removeLocked(elem)
		return Result{}, false
	}
	entry.mtimeNS = info.ModTime().UnixNano()
	c.order.MoveToFront(elem)
	return Result{Path: entry.path, MTimeNS: entry.mtimeNS}, true
}

func (c *Cache) remember(key string, result Result) {
	c.rememberForItem("", key, result)
}

func (c *Cache) rememberForItem(itemID, key string, result Result) {
	c.mu.Lock()
	evicted := c.rememberLockedItem(itemID, key, result)
	c.mu.Unlock()
	for _, path := range evicted {
		_ = os.Remove(path)
	}
}

func (c *Cache) rememberLockedItem(itemID, key string, result Result) []string {
	if elem, ok := c.entries[key]; ok {
		entry := elem.Value.(*cacheEntry)
		if entry.itemID == "" && itemID != "" {
			entry.itemID = itemID
			c.trackItemKeyLocked(itemID, key)
		}
		entry.path = result.Path
		entry.mtimeNS = result.MTimeNS
		c.order.MoveToFront(elem)
		return nil
	}
	elem := c.order.PushFront(&cacheEntry{key: key, itemID: itemID, path: result.Path, mtimeNS: result.MTimeNS})
	c.entries[key] = elem
	c.trackItemKeyLocked(itemID, key)
	var evicted []string
	for c.order.Len() > c.capacity {
		oldest := c.order.Back()
		oldEntry := oldest.Value.(*cacheEntry)
		if oldEntry.path != result.Path && c.isOwnedCacheFile(oldEntry.path) {
			evicted = append(evicted, oldEntry.path)
		}
		c.removeLocked(oldest)
	}
	return evicted
}

func (c *Cache) trackItemKeyLocked(itemID, key string) {
	if itemID == "" {
		return
	}
	if c.itemKeys == nil {
		c.itemKeys = make(map[string]map[string]struct{})
	}
	keys := c.itemKeys[itemID]
	if keys == nil {
		keys = make(map[string]struct{})
		c.itemKeys[itemID] = keys
	}
	keys[key] = struct{}{}
}

func (c *Cache) isOwnedCacheFile(path string) bool {
	if path == "" || c.root == "" {
		return false
	}
	return filepath.Clean(filepath.Dir(path)) == filepath.Clean(c.root) &&
		strings.HasSuffix(path, ".jpg")
}

func (c *Cache) removeLocked(elem *list.Element) {
	entry := elem.Value.(*cacheEntry)
	delete(c.entries, entry.key)
	if entry.itemID != "" {
		if keys := c.itemKeys[entry.itemID]; keys != nil {
			delete(keys, entry.key)
			if len(keys) == 0 {
				delete(c.itemKeys, entry.itemID)
			}
		}
	}
	c.order.Remove(elem)
}
