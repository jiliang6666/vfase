// Package transcode 提供外挂字幕转 WebVTT 与 HLS Remux/硬件转码会话管理。
package transcode

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var (
	// ErrUnsupportedSubtitle 表示字幕格式不受支持。
	ErrUnsupportedSubtitle = errors.New("unsupported subtitle format")
	srtTimestampRe         = regexp.MustCompile(`(\d{1,2}:\d{2}:\d{2}),(\d{3})\s*-->\s*(\d{1,2}:\d{2}:\d{2}),(\d{3})(.*)`)
	assOverrideTagRe       = regexp.MustCompile(`\{[^}]*\}`)
)

// ConvertFileToWebVTT 读取磁盘上的 .vtt/.srt/.ass/.ssa 字幕并转换为 WebVTT 字节。
func ConvertFileToWebVTT(path string) ([]byte, error) {
	data, _, err := readExternalSubtitle(path)
	if err != nil {
		return nil, err
	}
	return ConvertToWebVTT(filepath.Ext(path), data)
}

// ConvertToWebVTT 将指定扩展名的字幕内容转换为标准 WebVTT。
func ConvertToWebVTT(ext string, data []byte) ([]byte, error) {
	clean := normalizeSubtitleText(data)
	switch strings.ToLower(strings.TrimPrefix(strings.TrimSpace(ext), ".")) {
	case "vtt":
		return normalizeVTT(clean), nil
	case "srt":
		return srtToVTT(clean), nil
	case "ass", "ssa":
		return assToVTT(clean)
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedSubtitle, ext)
	}
}

func normalizeSubtitleText(data []byte) string {
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	return strings.ReplaceAll(text, "\r", "\n")
}

func normalizeVTT(text string) []byte {
	trimmed := strings.TrimSpace(text)
	if strings.HasPrefix(trimmed, "WEBVTT") {
		return []byte(trimmed + "\n")
	}
	if trimmed == "" {
		return []byte("WEBVTT\n\n")
	}
	return []byte("WEBVTT\n\n" + trimmed + "\n")
}

func srtToVTT(text string) []byte {
	lines := strings.Split(text, "\n")
	var out strings.Builder
	out.WriteString("WEBVTT\n\n")
	for i := 0; i < len(lines); i++ {
		line := strings.TrimSpace(lines[i])
		if isDigits(line) && i+1 < len(lines) && srtTimestampRe.MatchString(lines[i+1]) {
			continue
		}
		if m := srtTimestampRe.FindStringSubmatch(line); m != nil {
			out.WriteString(padHour(m[1]))
			out.WriteByte('.')
			out.WriteString(m[2])
			out.WriteString(" --> ")
			out.WriteString(padHour(m[3]))
			out.WriteByte('.')
			out.WriteString(m[4])
			out.WriteString(m[5])
			out.WriteByte('\n')
			continue
		}
		out.WriteString(lines[i])
		out.WriteByte('\n')
	}
	return []byte(strings.TrimRight(out.String(), "\n") + "\n")
}

func assToVTT(text string) ([]byte, error) {
	lines := strings.Split(text, "\n")
	inEvents := false
	startIdx, endIdx, textIdx := -1, -1, -1
	var out strings.Builder
	out.WriteString("WEBVTT\n\n")
	cues := 0

	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inEvents = strings.EqualFold(line, "[Events]")
			continue
		}
		if !inEvents {
			continue
		}
		if key, rest, ok := strings.Cut(line, ":"); ok {
			switch strings.ToLower(strings.TrimSpace(key)) {
			case "format":
				cols := strings.Split(rest, ",")
				for idx, col := range cols {
					switch strings.ToLower(strings.TrimSpace(col)) {
					case "start":
						startIdx = idx
					case "end":
						endIdx = idx
					case "text":
						textIdx = idx
					}
				}
			case "dialogue":
				if startIdx < 0 || endIdx < 0 || textIdx < 0 {
					// 回退常见 ASS 事件列顺序：Layer,Start,End,Style,Name,MarginL,MarginR,MarginV,Effect,Text
					startIdx, endIdx, textIdx = 1, 2, 9
				}
				parts := splitNFields(strings.TrimSpace(rest), textIdx+1)
				if len(parts) <= textIdx {
					continue
				}
				start := formatASSTime(parts[startIdx])
				end := formatASSTime(parts[endIdx])
				if start == "" || end == "" {
					continue
				}
				cueText := cleanASSText(parts[textIdx])
				if cueText == "" {
					continue
				}
				out.WriteString(start)
				out.WriteString(" --> ")
				out.WriteString(end)
				out.WriteByte('\n')
				out.WriteString(cueText)
				out.WriteString("\n\n")
				cues++
			}
		}
	}
	if cues == 0 && !strings.Contains(strings.ToLower(text), "[events]") {
		return nil, fmt.Errorf("invalid ass/ssa subtitle: missing [Events]")
	}
	return []byte(strings.TrimRight(out.String(), "\n") + "\n"), nil
}

func splitNFields(line string, n int) []string {
	if n <= 1 {
		return []string{line}
	}
	fields := make([]string, 0, n)
	rest := line
	for i := 0; i < n-1; i++ {
		idx := strings.IndexByte(rest, ',')
		if idx < 0 {
			fields = append(fields, rest)
			return fields
		}
		fields = append(fields, strings.TrimSpace(rest[:idx]))
		rest = rest[idx+1:]
	}
	fields = append(fields, strings.TrimSpace(rest))
	return fields
}

func formatASSTime(raw string) string {
	raw = strings.TrimSpace(raw)
	hms, frac, ok := strings.Cut(raw, ".")
	if !ok {
		return ""
	}
	parts := strings.Split(hms, ":")
	if len(parts) != 3 {
		return ""
	}
	h, errH := strconv.Atoi(parts[0])
	m, errM := strconv.Atoi(parts[1])
	s, errS := strconv.Atoi(parts[2])
	cs, errCS := strconv.Atoi(frac)
	if errH != nil || errM != nil || errS != nil || errCS != nil || h < 0 || m < 0 || s < 0 || cs < 0 {
		return ""
	}
	if len(frac) == 2 {
		cs *= 10
	} else if len(frac) == 1 {
		cs *= 100
	} else if len(frac) > 3 {
		if v, err := strconv.Atoi(frac[:3]); err == nil {
			cs = v
		}
	}
	return fmt.Sprintf("%02d:%02d:%02d.%03d", h, m, s, cs)
}

func cleanASSText(raw string) string {
	cleaned := assOverrideTagRe.ReplaceAllString(raw, "")
	cleaned = strings.ReplaceAll(cleaned, `\N`, "\n")
	cleaned = strings.ReplaceAll(cleaned, `\n`, "\n")
	cleaned = strings.ReplaceAll(cleaned, `\h`, " ")
	return strings.TrimSpace(cleaned)
}

func padHour(hms string) string {
	if len(hms) == 7 {
		return "0" + hms
	}
	return hms
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
