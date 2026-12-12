package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"vfast/internal/feature"
	"vfast/internal/model"
)

var trickplayOnDemand = make(chan struct{}, 4)

func (s *Server) handleItemTrickplay(w http.ResponseWriter, r *http.Request) {
	s.serveItemTrickplay(w, r, false)
}

func (s *Server) handleItemTrickplaySprite(w http.ResponseWriter, r *http.Request) {
	s.serveItemTrickplay(w, r, true)
}

func (s *Server) itemTrickplayEntry(extractor *feature.Extractor, item model.Item) (feature.TrickplayEntry, error) {
	return extractor.TrickplayEntry(filepath.Join(s.cfg.DataDir, "cache", "trickplay"), item.ID, item.Fingerprint, item.Path)
}

func (s *Server) serveItemTrickplay(w http.ResponseWriter, r *http.Request, sprite bool) {
	w.Header().Set("Cache-Control", "private, no-store")
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	item, ok := ix.Item(r.PathValue("id"))
	if !ok || item.Path == "" {
		respondError(w, CodeNotFound)
		return
	}
	extractor := s.currentExtractor()
	entry, err := s.itemTrickplayEntry(extractor, item)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			respondError(w, CodeNotFound)
		} else {
			respondError(w, CodeInternal)
		}
		return
	}
	if sprite && r.PathValue("file") != entry.SpriteName() {
		respondError(w, CodeNotFound)
		return
	}
	file, err := entry.OpenFile(sprite)
	if err != nil {
		if _, genErr := s.generateItemTrickplay(r.Context(), extractor, item, entry, sprite); genErr != nil {
			if errors.Is(genErr, feature.ErrTrickplaySourceChanged) {
				respondError(w, CodeNotFound)
			} else {
				respondError(w, CodeInternal)
			}
			return
		}
		file, err = entry.OpenFile(sprite)
	}
	var fallback []byte
	if err == nil {
		defer file.Close()
	} else {
		fallback, err = s.generateItemTrickplay(r.Context(), extractor, item, entry, sprite)
		if err != nil {
			if errors.Is(err, feature.ErrTrickplaySourceChanged) {
				respondError(w, CodeNotFound)
			} else {
				respondError(w, CodeInternal)
			}
			return
		}
	}
	w.Header().Set("X-Content-Type-Options", "nosniff")
	if sprite {
		w.Header().Set("Content-Type", "image/jpeg")
		w.Header().Set("Cache-Control", "private, no-cache")
		w.Header().Set("ETag", `"`+entry.SpriteName()+`"`)
		if file != nil {
			http.ServeContent(w, r, entry.SpriteName(), time.Time{}, file)
			return
		}
		http.ServeContent(w, r, entry.SpriteName(), time.Time{}, bytes.NewReader(fallback))
		return
	}
	w.Header().Set("Content-Type", "text/vtt; charset=utf-8")
	if bearerToken(r) == "" {
		if key := r.URL.Query().Get("api_key"); key != "" {
			if file != nil {
				if readData, readErr := io.ReadAll(io.LimitReader(file, 64<<10)); readErr == nil {
					fallback = readData
				}
			}
			name := entry.SpriteName()
			fallback = bytes.ReplaceAll(fallback, []byte(name+"#"), []byte(appendAPIKeyQuery(name, key)+"#"))
			http.ServeContent(w, r, "track.vtt", time.Time{}, bytes.NewReader(fallback))
			return
		}
	}
	if file != nil {
		http.ServeContent(w, r, "track.vtt", time.Time{}, file)
		return
	}
	http.ServeContent(w, r, "track.vtt", time.Time{}, bytes.NewReader(fallback))
}

func (s *Server) generateItemTrickplay(ctx context.Context, extractor *feature.Extractor, item model.Item, entry feature.TrickplayEntry, sprite bool) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	select {
	case trickplayOnDemand <- struct{}{}:
		defer func() { <-trickplayOnDemand }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	latest, ok := s.currentIndex().Item(item.ID)
	if !ok || latest.Fingerprint != item.Fingerprint || latest.Path != item.Path {
		return nil, feature.ErrTrickplaySourceChanged
	}
	if data, err := entry.Read(sprite); err == nil {
		return data, nil
	}
	preview, err := extractor.GenerateTrickplay(ctx, item.Path)
	if err != nil {
		return nil, err
	}
	latest, ok = s.currentIndex().Item(item.ID)
	if !ok || latest.Fingerprint != item.Fingerprint || latest.Path != item.Path {
		return nil, feature.ErrTrickplaySourceChanged
	}
	if err := entry.Save(ctx, preview); err != nil {
		return nil, err
	}
	latest, ok = s.currentIndex().Item(item.ID)
	if !ok || latest.Fingerprint != item.Fingerprint || latest.Path != item.Path {
		feature.EvictTrickplayItem(filepath.Join(s.cfg.DataDir, "cache", "trickplay"), item.ID)
		return nil, feature.ErrTrickplaySourceChanged
	}
	return entry.Read(sprite)
}

type trickplayBackfillRequest struct {
	Library string `json:"library"`
	Limit   int    `json:"limit"`
}

// handleTrickplayStatus 处理 GET /api/v1/trickplay/status。
//
// 权限：read。返回雪碧图缓存覆盖率、缓存占用、后台生成队列与 FFmpeg 可用性。
func (s *Server) handleTrickplayStatus(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	cacheDir := filepath.Join(s.cfg.DataDir, "cache", "trickplay")
	playableIDs := make(map[string]struct{})
	for _, item := range ix.AllItems() {
		if item.IsTVContainer() || item.Path == "" {
			continue
		}
		playableIDs[item.ID] = struct{}{}
	}
	totalItems := len(playableIDs)

	cachedIDs := make(map[string]struct{})
	var cacheBytes int64
	_ = filepath.WalkDir(cacheDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if info, statErr := d.Info(); statErr == nil {
			cacheBytes += info.Size()
		}
		if strings.HasSuffix(d.Name(), ".vtt") {
			// Trickplay cache files are stored under <cacheDir>/<itemID>/... or <itemID>_*.vtt.
			rel, relErr := filepath.Rel(cacheDir, p)
			if relErr == nil {
				parts := strings.Split(filepath.ToSlash(rel), "/")
				candidate := parts[0]
				if len(parts) == 1 {
					candidate, _, _ = strings.Cut(strings.TrimSuffix(candidate, ".vtt"), "_")
				}
				if _, ok := playableIDs[candidate]; ok {
					cachedIDs[candidate] = struct{}{}
				}
			}
		}
		return nil
	})
	cachedItems := len(cachedIDs)
	s.trickplayMu.Lock()
	queued := len(s.trickplayQueued)
	active := s.trickplayActive
	s.trickplayMu.Unlock()

	ffmpegAvailable := false
	if s.transcoder != nil {
		ffmpegAvailable = s.transcoder.Status().Capabilities.Available
	}
	respondOK(w, map[string]any{
		"total_items":      totalItems,
		"cached_items":     cachedItems,
		"missing_items":    totalItems - cachedItems,
		"cache_bytes":      cacheBytes,
		"queued_jobs":      queued,
		"active_jobs":      active,
		"ffmpeg_available": ffmpegAvailable,
	})
}

// handleTrickplayBackfill 处理 POST /api/v1/trickplay/backfill。
//
// 权限：write Bearer。为缺少拖动预览雪碧图的条目入队后台预生成任务。
func (s *Server) handleTrickplayBackfill(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	var req trickplayBackfillRequest
	if r.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20+1))
		if err != nil {
			respondError(w, CodeInvalidBody)
			return
		}
		if len(raw) > 1<<20 {
			respondError(w, CodeBodyTooLarge)
			return
		}
		if len(bytes.TrimSpace(raw)) > 0 {
			contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if contentType != "application/json" {
				respondError(w, CodeUnsupportedMedia)
				return
			}
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&req); err != nil {
				respondError(w, CodeInvalidBody)
				return
			}
		}
	}
	libraryID := strings.TrimSpace(req.Library)
	if libraryID != "" {
		if _, ok := s.libraryByID(libraryID); !ok {
			respondError(w, CodeLibraryNotFound)
			return
		}
	}
	limit := req.Limit
	if limit == 0 {
		limit = 100
	}
	if limit < 1 || limit > 2000 {
		respondError(w, CodeOutOfRange)
		return
	}

	extractor := s.currentExtractor()
	cacheDir := filepath.Join(s.cfg.DataDir, "cache", "trickplay")
	alreadyCached := 0
	totalCandidates := 0
	toQueue := make([]model.Item, 0, min(limit, 64))
	for _, item := range ix.AllItems() {
		if item.IsTVContainer() || item.Path == "" {
			continue
		}
		if libraryID != "" && item.LibraryID != libraryID {
			continue
		}
		totalCandidates++
		entry, err := extractor.TrickplayEntry(cacheDir, item.ID, item.Fingerprint, item.Path)
		if err != nil {
			continue
		}
		if f, err := entry.OpenFile(false); err == nil {
			f.Close()
			alreadyCached++
			continue
		}
		if len(toQueue) < limit {
			toQueue = append(toQueue, item)
		}
	}

	queued := 0
	s.trickplayMu.Lock()
	if s.trickplayQueued == nil {
		s.trickplayQueued = make(map[string]struct{})
	}
	batch := make([]model.Item, 0, len(toQueue))
	for _, item := range toQueue {
		if _, exists := s.trickplayQueued[item.ID]; exists {
			continue
		}
		s.trickplayQueued[item.ID] = struct{}{}
		batch = append(batch, item)
		queued++
	}
	active := s.trickplayActive
	if len(batch) > 0 && s.analysisCtx != nil && s.analysisCtx.Err() == nil {
		s.trickplayWG.Add(1)
		go s.runTrickplayBackfillBatch(batch)
	}
	s.trickplayMu.Unlock()

	respondOK(w, map[string]any{
		"queued":           queued,
		"already_cached":   alreadyCached,
		"total_candidates": totalCandidates,
		"active_jobs":      active,
	})
}

func (s *Server) runTrickplayBackfillBatch(items []model.Item) {
	defer s.trickplayWG.Done()
	extractor := s.currentExtractor()
	for _, item := range items {
		if s.analysisCtx.Err() != nil {
			s.clearTrickplayQueued(item.ID)
			continue
		}
		s.trickplayMu.Lock()
		s.trickplayActive++
		s.trickplayMu.Unlock()

		entry, err := s.itemTrickplayEntry(extractor, item)
		if err == nil {
			_, _ = s.generateItemTrickplay(s.analysisCtx, extractor, item, entry, false)
		}

		s.trickplayMu.Lock()
		s.trickplayActive--
		delete(s.trickplayQueued, item.ID)
		s.trickplayMu.Unlock()
	}
}

func (s *Server) clearTrickplayQueued(id string) {
	s.trickplayMu.Lock()
	delete(s.trickplayQueued, id)
	s.trickplayMu.Unlock()
}

// handleItemTrickplayDelete 处理 DELETE /api/v1/items/{id}/trickplay。
//
// 权限：write Bearer。清除指定条目的雪碧图与时间轴缓存。
func (s *Server) handleItemTrickplayDelete(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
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
	feature.EvictTrickplayItem(filepath.Join(s.cfg.DataDir, "cache", "trickplay"), item.ID)
	respondOK(w, map[string]any{
		"id":      item.ID,
		"evicted": true,
	})
}
