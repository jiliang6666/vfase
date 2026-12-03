package scanner

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"vfast/internal/model"
)

const probeTimeout = 15 * time.Second

// ProbeResult holds technical media metadata extracted from ffprobe.
type ProbeResult struct {
	RuntimeTicks int64
	Bitrate      int64
	Streams      []model.MediaStream
}

type ffprobeOutput struct {
	Format struct {
		Duration string `json:"duration"`
		BitRate  string `json:"bit_rate"`
	} `json:"format"`
	Streams []ffprobeStream `json:"streams"`
}

type ffprobeStream struct {
	Index        int               `json:"index"`
	CodecType    string            `json:"codec_type"`
	CodecName    string            `json:"codec_name"`
	Width        int               `json:"width"`
	Height       int               `json:"height"`
	Channels     int               `json:"channels"`
	BitRate      string            `json:"bit_rate"`
	AvgFrameRate string            `json:"avg_frame_rate"`
	RFrameRate   string            `json:"r_frame_rate"`
	Tags         map[string]string `json:"tags"`
	Disposition  struct {
		Default int `json:"default"`
	} `json:"disposition"`
}

// ProbeMedia runs ffprobe on mediaPath and normalizes stream metadata.
func ProbeMedia(ctx context.Context, ffprobePath, mediaPath string) (ProbeResult, error) {
	if strings.TrimSpace(ffprobePath) == "" || strings.TrimSpace(mediaPath) == "" {
		return ProbeResult{}, fmt.Errorf("ffprobe path or media path is empty")
	}
	probeCtx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	cmd := exec.CommandContext(probeCtx, ffprobePath,
		"-v", "error",
		"-show_streams",
		"-show_format",
		"-print_format", "json",
		mediaPath,
	)
	output, err := cmd.Output()
	if err != nil {
		return ProbeResult{}, err
	}
	return parseFFprobeJSON(output)
}

func parseFFprobeJSON(data []byte) (ProbeResult, error) {
	var parsed ffprobeOutput
	if err := json.Unmarshal(data, &parsed); err != nil {
		return ProbeResult{}, err
	}
	var out ProbeResult
	if seconds, err := strconv.ParseFloat(strings.TrimSpace(parsed.Format.Duration), 64); err == nil && seconds > 0 {
		out.RuntimeTicks = int64(math.Round(seconds * 10_000_000))
	}
	if bitrate, err := strconv.ParseInt(strings.TrimSpace(parsed.Format.BitRate), 10, 64); err == nil && bitrate > 0 {
		out.Bitrate = bitrate
	}
	for _, raw := range parsed.Streams {
		streamType := canonicalStreamType(raw.CodecType)
		if streamType == "" {
			continue
		}
		bitrate, _ := strconv.ParseInt(strings.TrimSpace(raw.BitRate), 10, 64)
		lang := tagValue(raw.Tags, "language")
		title := tagValue(raw.Tags, "title")
		stream := model.MediaStream{
			Index:            raw.Index,
			Type:             streamType,
			Codec:            strings.ToLower(strings.TrimSpace(raw.CodecName)),
			Language:         lang,
			Width:            raw.Width,
			Height:           raw.Height,
			Channels:         raw.Channels,
			Bitrate:          bitrate,
			AverageFrameRate: parseFraction(raw.AvgFrameRate),
			RealFrameRate:    parseFraction(raw.RFrameRate),
			IsDefault:        raw.Disposition.Default != 0,
		}
		if title != "" {
			stream.DisplayTitle = title
		} else {
			stream.DisplayTitle = buildStreamDisplayTitle(stream)
		}
		out.Streams = append(out.Streams, stream)
	}
	sort.Slice(out.Streams, func(i, j int) bool { return out.Streams[i].Index < out.Streams[j].Index })
	return out, nil
}

func canonicalStreamType(codecType string) string {
	switch strings.ToLower(strings.TrimSpace(codecType)) {
	case "video":
		return "Video"
	case "audio":
		return "Audio"
	case "subtitle":
		return "Subtitle"
	default:
		return ""
	}
}

func tagValue(tags map[string]string, wanted string) string {
	for k, v := range tags {
		if strings.EqualFold(k, wanted) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func parseFraction(raw string) float64 {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0
	}
	if numStr, denStr, ok := strings.Cut(raw, "/"); ok {
		num, err1 := strconv.ParseFloat(strings.TrimSpace(numStr), 64)
		den, err2 := strconv.ParseFloat(strings.TrimSpace(denStr), 64)
		if err1 != nil || err2 != nil || den <= 0 || math.IsNaN(num) || math.IsInf(num, 0) {
			return 0
		}
		value := num / den
		if value <= 0 || value > 1000 || math.IsNaN(value) || math.IsInf(value, 0) {
			return 0
		}
		return math.Round(value*1000) / 1000
	}
	value, err := strconv.ParseFloat(raw, 64)
	if err != nil || value <= 0 || value > 1000 || math.IsNaN(value) || math.IsInf(value, 0) {
		return 0
	}
	return math.Round(value*1000) / 1000
}

func buildStreamDisplayTitle(stream model.MediaStream) string {
	var parts []string
	switch stream.Type {
	case "Video":
		if stream.Height > 0 {
			parts = append(parts, fmt.Sprintf("%dp", stream.Height))
		}
		if stream.Codec != "" {
			parts = append(parts, strings.ToUpper(stream.Codec))
		}
	case "Audio":
		if stream.Language != "" {
			parts = append(parts, strings.ToUpper(stream.Language))
		}
		if stream.Codec != "" {
			parts = append(parts, strings.ToUpper(stream.Codec))
		}
		if stream.Channels > 0 {
			parts = append(parts, fmt.Sprintf("%dch", stream.Channels))
		}
	case "Subtitle":
		if stream.Language != "" {
			parts = append(parts, strings.ToUpper(stream.Language))
		}
		if stream.Codec != "" {
			parts = append(parts, strings.ToUpper(stream.Codec))
		}
	}
	return strings.Join(parts, " · ")
}

// DiscoverExternalSubtitles maps matching folder subtitle files to Subtitle MediaStreams.
func DiscoverExternalSubtitles(stem string, subs []dirEntry, nextIndex int) []model.MediaStream {
	if len(subs) == 0 || stem == "" {
		return nil
	}
	lowerStem := strings.ToLower(stem)
	var matched []dirEntry
	for _, sub := range subs {
		base := strings.ToLower(filepath.Base(sub.path))
		if strings.HasPrefix(base, lowerStem) {
			matched = append(matched, sub)
		}
	}
	sort.Slice(matched, func(i, j int) bool { return matched[i].path < matched[j].path })
	out := make([]model.MediaStream, 0, len(matched))
	for i, sub := range matched {
		ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(sub.path), "."))
		name := filepath.Base(sub.path)
		nameNoExt := strings.TrimSuffix(name, filepath.Ext(name))
		lang := ""
		if len(nameNoExt) > len(stem) {
			rest := strings.TrimLeft(nameNoExt[len(stem):], ".-_ ")
			if rest != "" {
				lang = rest
			}
		}
		stream := model.MediaStream{
			Index:        nextIndex + i,
			Type:         "Subtitle",
			Codec:        ext,
			Language:     lang,
			ExternalPath: normalizePath(sub.path),
			IsExternal:   true,
			IsDefault:    i == 0,
		}
		stream.DisplayTitle = buildStreamDisplayTitle(stream)
		if stream.DisplayTitle == "" {
			stream.DisplayTitle = name
		}
		out = append(out, stream)
	}
	return out
}
