package api

import (
	"container/list"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"vfast/internal/mp4fix"
)

const maxKeyframeCacheEntries = 512

type keyframeCacheValue struct {
	key       string
	size      int64
	modTime   time.Time
	timesMS   []int64
	source    string
	orderElem *list.Element
}

type keyframeCache struct {
	mu    sync.Mutex
	order *list.List
	items map[string]*keyframeCacheValue
}

func newKeyframeCache() *keyframeCache {
	return &keyframeCache{
		order: list.New(),
		items: make(map[string]*keyframeCacheValue, 64),
	}
}

var mediaKeyframeCache = newKeyframeCache()

func (c *keyframeCache) load(path string) ([]int64, string) {
	if path == "" || !mp4fix.IsPatchablePath(path) {
		return nil, "unavailable"
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return nil, "unavailable"
	}
	size := info.Size()
	modTime := info.ModTime()

	c.mu.Lock()
	if val, ok := c.items[path]; ok && val.size == size && val.modTime.Equal(modTime) {
		c.order.MoveToFront(val.orderElem)
		times := val.timesMS
		source := val.source
		c.mu.Unlock()
		return times, source
	}
	c.mu.Unlock()

	times, kfErr := mp4fix.KeyframeTimesMS(path)
	source := "mp4_stss"
	if kfErr != nil || len(times) == 0 {
		times = nil
		source = "unavailable"
	}

	c.mu.Lock()
	if existing, ok := c.items[path]; ok {
		c.order.Remove(existing.orderElem)
		delete(c.items, path)
	}
	for c.order.Len() >= maxKeyframeCacheEntries {
		oldest := c.order.Back().Value.(*keyframeCacheValue)
		c.order.Remove(oldest.orderElem)
		delete(c.items, oldest.key)
	}
	entry := &keyframeCacheValue{
		key:     path,
		size:    size,
		modTime: modTime,
		timesMS: times,
		source:  source,
	}
	entry.orderElem = c.order.PushFront(entry)
	c.items[path] = entry
	c.mu.Unlock()
	return times, source
}

// handleItemKeyframes handles GET /api/v1/items/{id}/keyframes (read access).
// Returns sorted keyframe timestamps in milliseconds directly parsed from MP4 stts/stss
// so players and scrub generators lock to identical keyframe boundaries.
func (s *Server) handleItemKeyframes(w http.ResponseWriter, r *http.Request) {
	itemID := r.PathValue("id")
	sourceID := strings.TrimSpace(firstNonEmpty(
		r.URL.Query().Get("media_source_id"),
		r.URL.Query().Get("MediaSourceId"),
	))
	item, source, code := s.resolveItemMediaSource(itemID, sourceID)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	times, srcKind := mediaKeyframeCache.load(source.Path)
	if times == nil {
		times = []int64{}
	}
	respondOK(w, map[string]any{
		"item_id":         item.ID,
		"media_source_id": source.ID,
		"keyframes_ms":    times,
		"count":           len(times),
		"source":          srcKind,
	})
}
