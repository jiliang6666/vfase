package api

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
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
