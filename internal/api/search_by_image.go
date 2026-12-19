package api

import (
	"encoding/base64"
	"errors"
	"io"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"vfast/internal/feature"
)

const (
	searchImageBodyLimit    = 12 << 20
	searchImageDecodedLimit = 8 << 20
)

type imageSearchItemView struct {
	Item              itemView `json:"item"`
	Score             float64  `json:"score"`
	VisualScore       float64  `json:"visual_score"`
	PHashDistance     int      `json:"phash_distance"`
	MatchedFrameIndex int      `json:"matched_frame_index"`
	FrameCount        int      `json:"frame_count"`
	EstimatedFraction float64  `json:"estimated_fraction,omitempty"`
}

// handleSearchByImage handles POST /api/v1/search/by-image (zero-model screenshot search).
func (s *Server) handleSearchByImage(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}

	userID, userCode := s.nativeReadUserID(r, false)
	if userCode != CodeOK {
		respondError(w, userCode)
		return
	}

	query := r.URL.Query()
	libraries := splitCSV(firstNonEmpty(query.Get("library"), query.Get("library_id")))
	limit := 20
	limitSet := false
	if rawLimit := strings.TrimSpace(query.Get("limit")); rawLimit != "" {
		parsed, err := strconv.Atoi(rawLimit)
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		limit = parsed
		limitSet = true
	}

	var imageBytes []byte
	mediaType := nativeMediaType(r)
	switch {
	case strings.HasPrefix(mediaType, "image/"):
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, searchImageDecodedLimit+1))
		if err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				respondError(w, CodeBodyTooLarge)
				return
			}
			respondError(w, CodeInvalidParam)
			return
		}
		if len(raw) > searchImageDecodedLimit {
			respondError(w, CodeBodyTooLarge)
			return
		}
		imageBytes = raw
	case nativeJSONContentType(r):
		raw, code := nativeReadJSONObject(w, r, searchImageBodyLimit)
		if code != CodeOK {
			respondError(w, code)
			return
		}
		if nativeRejectUnknownFields(raw, "image", "library", "library_id", "user_id", "limit") {
			respondError(w, CodeInvalidBody)
			return
		}
		if v, exists := raw["user_id"]; exists && userID == "" {
			parsedUser, err := nativeStringValue(v, "user_id")
			if err != nil {
				respondError(w, CodeInvalidParam)
				return
			}
			userID = strings.TrimSpace(parsedUser)
			if userID != "" && !s.dashboardUserExists(r, userID) {
				respondCode(w, CodeInvalidParam, map[string]string{"error": "用户不存在。"})
				return
			}
		}
		if len(libraries) == 0 {
			for _, key := range []string{"library", "library_id"} {
				if v, exists := raw[key]; exists {
					parsedLib, err := nativeStringValue(v, key)
					if err != nil {
						respondError(w, CodeInvalidParam)
						return
					}
					if libs := splitCSV(parsedLib); len(libs) > 0 {
						libraries = libs
						break
					}
				}
			}
		}
		if v, exists := raw["limit"]; exists && !limitSet {
			parsedLimit, err := nativeIntValue(v, "limit")
			if err != nil {
				respondError(w, CodeInvalidParam)
				return
			}
			limit = parsedLimit
		}
		rawImg, exists := raw["image"]
		if !exists {
			respondError(w, CodeInvalidParam)
			return
		}
		imgB64, err := nativeStringValue(rawImg, "image")
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		imgB64 = stripDataURLPrefix(imgB64)
		if imgB64 == "" {
			respondError(w, CodeInvalidParam)
			return
		}
		if base64.StdEncoding.DecodedLen(len(imgB64)) > searchImageDecodedLimit {
			respondError(w, CodeBodyTooLarge)
			return
		}
		decoded, err := decodeFlexBase64(imgB64)
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		if len(decoded) > searchImageDecodedLimit {
			respondError(w, CodeBodyTooLarge)
			return
		}
		imageBytes = decoded
	default:
		respondError(w, CodeUnsupportedMedia)
		return
	}

	if limit < 1 || limit > 200 {
		respondError(w, CodeOutOfRange)
		return
	}
	for _, libID := range libraries {
		if _, ok := s.libraryByID(libID); !ok {
			respondError(w, CodeLibraryNotFound)
			return
		}
	}

	var opts feature.Options
	if s.currentExtractor() != nil {
		analysis := s.currentSettings().Analysis
		opts = feature.Options{Frames: analysis.Frames, Width: analysis.Width, Height: analysis.Height}
	}
	queryVisual, queryPHash, err := feature.ExtractImageQuery(imageBytes, opts)
	if err != nil {
		if errors.Is(err, feature.ErrQueryImageTooLarge) {
			respondError(w, CodeBodyTooLarge)
		} else {
			respondError(w, CodeInvalidParam)
		}
		return
	}

	hits, scanned := ix.SearchByImage(queryVisual, queryPHash, libraries, limit)
	views := make([]imageSearchItemView, 0, len(hits))
	ids := make([]string, 0, len(hits))
	for _, hit := range hits {
		v := viewItem(hit.Item)
		ids = append(ids, hit.Item.ID)
		frac := 0.0
		if hit.FrameCount > 0 {
			frac = math.Round(((float64(hit.MatchedFrameIndex)+0.5)/float64(hit.FrameCount))*1000) / 1000
		}
		views = append(views, imageSearchItemView{
			Item:              v,
			Score:             hit.Score,
			VisualScore:       hit.VisualScore,
			PHashDistance:     hit.PHashDistance,
			MatchedFrameIndex: hit.MatchedFrameIndex,
			FrameCount:        hit.FrameCount,
			EstimatedFraction: frac,
		})
	}
	if userID != "" && s.users != nil && len(ids) > 0 {
		data, err := s.users.UserDataByItemIDs(r.Context(), userID, ids)
		if err != nil {
			respondError(w, CodeInternal)
			return
		}
		for i, id := range ids {
			views[i].Item.UserData = nativeUserDataOrDefault(data, userID, id)
		}
	}

	respondOK(w, map[string]any{
		"items":               views,
		"total":               len(views),
		"analyzed_candidates": scanned,
		"elapsed_ms":          time.Since(started).Milliseconds(),
	})
}

func stripDataURLPrefix(value string) string {
	trimmed := strings.TrimSpace(value)
	if strings.HasPrefix(trimmed, "data:") {
		if comma := strings.IndexByte(trimmed, ','); comma >= 0 {
			return strings.TrimSpace(trimmed[comma+1:])
		}
	}
	return trimmed
}

func decodeFlexBase64(s string) ([]byte, error) {
	if out, err := base64.StdEncoding.DecodeString(s); err == nil {
		return out, nil
	}
	return base64.RawStdEncoding.DecodeString(s)
}
