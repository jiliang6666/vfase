package api

import (
	"net/http"
	"path/filepath"
	"sync"
	"time"

	"vfast/internal/feature"
	"vfast/internal/transcode"
)

type playbackMetric struct {
	Count     uint64  `json:"count"`
	AverageMS float64 `json:"average_ms"`
}

type playbackMetricSnapshot struct {
	Direct    playbackMetric `json:"direct"`
	Remux     playbackMetric `json:"remux"`
	Transcode playbackMetric `json:"transcode"`
}

type playbackMetrics struct {
	mu sync.Mutex
	playbackMetricSnapshot
}

func (metrics *playbackMetrics) record(mode transcode.Mode, elapsed time.Duration) {
	metrics.mu.Lock()
	defer metrics.mu.Unlock()
	var bucket *playbackMetric
	switch mode {
	case transcode.ModeDirect:
		bucket = &metrics.Direct
	case transcode.ModeRemux:
		bucket = &metrics.Remux
	case transcode.ModeTranscode:
		bucket = &metrics.Transcode
	default:
		return
	}
	bucket.Count++
	milliseconds := float64(elapsed) / float64(time.Millisecond)
	bucket.AverageMS += (milliseconds - bucket.AverageMS) / float64(bucket.Count)
}

func (metrics *playbackMetrics) snapshot() playbackMetricSnapshot {
	metrics.mu.Lock()
	defer metrics.mu.Unlock()
	return metrics.playbackMetricSnapshot
}

func (s *Server) handlePlaybackCache(w http.ResponseWriter, r *http.Request) {
	clean := r.Method == http.MethodDelete
	ctx := r.Context()
	transcodeBytes, err := s.transcoder.DiskCacheUsage(ctx, clean)
	if err != nil {
		s.log.Warn("transcode cache operation failed", "error", err)
		respondError(w, CodeInternal)
		return
	}
	thumbnailBytes, err := s.thumbnails.DiskCacheUsage(ctx, clean)
	if err != nil {
		s.log.Warn("thumbnail cache operation failed", "error", err)
		respondError(w, CodeInternal)
		return
	}
	trickplayBytes, err := feature.TrickplayDiskCacheUsage(filepath.Join(s.cfg.DataDir, "cache", "trickplay"), ctx, clean)
	if err != nil {
		s.log.Warn("trickplay cache operation failed", "error", err)
		respondError(w, CodeInternal)
		return
	}
	respondOK(w, map[string]int64{
		"transcode_bytes": transcodeBytes,
		"thumbnail_bytes": thumbnailBytes,
		"trickplay_bytes": trickplayBytes,
	})
}
