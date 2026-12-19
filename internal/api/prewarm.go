package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"vfast/internal/model"
	"vfast/internal/mp4fix"
	"vfast/internal/thumbnail"
)

const prewarmBodyLimit = 64 << 10

// handleItemPrewarm handles POST /api/v1/items/{id}/prewarm.
// Warms MP4 hev1->hvc1 atom offsets in memory and prebuilds the primary 480px
// poster thumbnail so detail opening and playback start feel instantaneous.
func (s *Server) handleItemPrewarm(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	itemID := r.PathValue("id")

	var sourceID string
	warmThumbnail := true
	if r.Body != nil && r.ContentLength != 0 {
		rawBody, err := io.ReadAll(http.MaxBytesReader(w, r.Body, prewarmBodyLimit))
		if err != nil {
			respondError(w, nativeJSONReadErrorCode(err))
			return
		}
		if len(bytes.TrimSpace(rawBody)) > 0 {
			if !nativeJSONContentType(r) {
				respondError(w, CodeUnsupportedMedia)
				return
			}
			var raw map[string]json.RawMessage
			dec := json.NewDecoder(bytes.NewReader(rawBody))
			if err := dec.Decode(&raw); err != nil || raw == nil {
				respondError(w, CodeInvalidBody)
				return
			}
			var trailing json.RawMessage
			if err := dec.Decode(&trailing); err == nil || !errors.Is(err, io.EOF) {
				respondError(w, CodeInvalidBody)
				return
			}
			if nativeRejectUnknownFields(raw, "media_source_id", "warm_thumbnail") {
				respondError(w, CodeInvalidBody)
				return
			}
			if v, exists := raw["media_source_id"]; exists {
				parsed, err := nativeStringValue(v, "media_source_id")
				if err != nil {
					respondError(w, CodeInvalidParam)
					return
				}
				sourceID = strings.TrimSpace(parsed)
			}
			if v, exists := raw["warm_thumbnail"]; exists {
				parsed, err := nativeBoolValue(v, "warm_thumbnail")
				if err != nil {
					respondError(w, CodeInvalidParam)
					return
				}
				warmThumbnail = parsed
			}
		}
	}

	item, source, code := s.resolveItemMediaSource(itemID, sourceID)
	if code != CodeOK {
		respondError(w, code)
		return
	}

	mp4Offsets := 0
	faststartReady := false
	keyframeCount := 0
	if mp4fix.IsPatchablePath(source.Path) {
		if file, err := os.Open(source.Path); err == nil {
			if info, statErr := file.Stat(); statErr == nil && !info.IsDir() {
				if plan, fsErr := faststartCache.Locate(file, source.Path, info.Size(), info.ModTime()); fsErr == nil && plan != nil {
					faststartReady = true
				}
				if offsets, locErr := hev1PatchCache.Locate(file, source.Path, info.Size(), info.ModTime()); locErr == nil {
					mp4Offsets = len(offsets)
				}
			}
			_ = file.Close()
		}
		if kfs, _ := mediaKeyframeCache.load(source.Path); len(kfs) > 0 {
			keyframeCount = len(kfs)
		}
	}

	thumbnailWarmed := false
	if warmThumbnail && s.thumbnails != nil {
		for _, img := range item.Images {
			if strings.EqualFold(img.Type, model.ImagePrimary) {
				if _, err := s.thumbnails.Get(thumbnail.Request{
					ItemID:          item.ID,
					Type:            strings.ToLower(img.Type),
					Index:           img.Index,
					SourcePath:      img.Path,
					SourceETag:      img.ETag,
					SourceMTimeNS:   img.MtimeNS,
					SourceSizeBytes: img.SizeBytes,
					SourceWidth:     img.Width,
					SourceHeight:    img.Height,
					MaxWidth:        480,
				}); err == nil {
					thumbnailWarmed = true
				}
				break
			}
		}
	}

	respondOK(w, map[string]any{
		"item_id":             item.ID,
		"media_source_id":     source.ID,
		"mp4_patched_offsets": mp4Offsets,
		"faststart_ready":     faststartReady,
		"keyframe_count":      keyframeCount,
		"thumbnail_warmed":    thumbnailWarmed,
		"elapsed_ms":          time.Since(started).Milliseconds(),
	})
}
