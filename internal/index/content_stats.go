package index

import (
	"path/filepath"
	"regexp"
	"strings"

	"vfast/internal/model"
)

// ContentStats 是面向媒体库内容的规模统计。
type ContentStats struct {
	// PlayableItems 是可播放的视频条目数：电影和分集，不包含剧集容器。
	PlayableItems int `json:"playable_items"`
	// Titles 是电影与剧集标题数；同一剧集的分集只计一次。
	Titles int `json:"titles"`
}

var (
	namedEpisodePattern    = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:s\d{1,2}e\d{1,3}|ep?[-_. ]?\d{1,3})(?:[^0-9]|$)`)
	numberedEpisodePattern = regexp.MustCompile(`(?:^|[\s._-])\d{1,3}\s*[-–—]\s*`)
	chineseEpisodePattern  = regexp.MustCompile(`第\s*\d{1,3}\s*[集话話]`)
)

// ContentSummary 返回全索引的可播放条目与标题数（O(1) 读取预计算结果）。
func (ix *Index) ContentSummary() ContentStats {
	if ix == nil {
		return ContentStats{}
	}
	return ix.contentSummary
}

// ContentSummaryForLibrary 返回单个媒体库的可播放条目与标题数（O(1) 读取预计算结果）。
func (ix *Index) ContentSummaryForLibrary(libraryID string) ContentStats {
	if ix == nil {
		return ContentStats{}
	}
	return ix.contentByLibrary[strings.TrimSpace(libraryID)]
}

func (ix *Index) buildContentSummaries() {
	ix.contentTitleKeys = make([]string, len(ix.items))
	for position := range ix.items {
		if ix.removed.contains(position) {
			continue
		}
		if key, ok := contentTitleKey(&ix.items[position]); ok {
			ix.contentTitleKeys[position] = key
		}
	}
	ix.recomputeContentSummariesFromKeys()
}

func (ix *Index) recomputeContentSummariesFromKeys() {
	global := ContentStats{}
	globalSeries := make(map[string]struct{})
	byLib := make(map[string]ContentStats, len(ix.libraryBits))
	libSeries := make(map[string]map[string]struct{}, len(ix.libraryBits))

	for position := range ix.items {
		if ix.removed.contains(position) {
			continue
		}
		item := &ix.items[position]
		playable := playableType(item.Type)
		key := ""
		if position < len(ix.contentTitleKeys) {
			key = ix.contentTitleKeys[position]
		}
		if playable {
			global.PlayableItems++
		}
		isMovieKey := strings.HasPrefix(key, "movie:")
		if key != "" {
			if isMovieKey {
				global.Titles++
			} else if _, seen := globalSeries[key]; !seen {
				globalSeries[key] = struct{}{}
				global.Titles++
			}
		}
		libID := item.LibraryID
		if libID == "" {
			continue
		}
		libStats := byLib[libID]
		if playable {
			libStats.PlayableItems++
		}
		if key != "" {
			if isMovieKey {
				libStats.Titles++
			} else {
				seenMap := libSeries[libID]
				if seenMap == nil {
					seenMap = make(map[string]struct{})
					libSeries[libID] = seenMap
				}
				if _, seen := seenMap[key]; !seen {
					seenMap[key] = struct{}{}
					libStats.Titles++
				}
			}
		}
		byLib[libID] = libStats
	}
	ix.contentSummary = global
	ix.contentByLibrary = byLib
}

func playableType(itemType string) bool {
	return strings.EqualFold(itemType, model.TypeMovie) ||
		strings.EqualFold(itemType, model.TypeEpisode)
}

// contentTitleKey 为内容标题生成归并键。
//
// 新索引中的 Episode 使用 Series 字段归并；旧库把分集写成了 Movie，
// 因此同目录下带集号的文件按目录归并，避免一部剧被重复计数。
func contentTitleKey(item *model.Item) (string, bool) {
	switch {
	case strings.EqualFold(item.Type, model.TypeSeries):
		if item.Path != "" && item.Path == item.Folder {
			return "series-id:" + item.ID, true
		}
		return "series:" + seriesIdentity(item, false), true
	case strings.EqualFold(item.Type, model.TypeEpisode):
		if item.SeriesID != "" {
			return "series-id:" + item.SeriesID, true
		}
		return "series:" + seriesIdentity(item, true), true
	case strings.EqualFold(item.Type, model.TypeMovie):
		if legacyEpisode(item) {
			if folder := contentFolder(item); folder != "" {
				return "series:" + normalizeContentValue(folder), true
			}
		}
		return "movie:" + item.ID, true
	default:
		return "", false
	}
}

func seriesIdentity(item *model.Item, episode bool) string {
	if series := normalizeContentValue(item.Series); series != "" {
		return series
	}
	if !episode {
		if name := normalizeContentValue(item.Name); name != "" {
			return name
		}
	}
	if folder := contentFolder(item); folder != "" {
		return normalizeContentValue(folder)
	}
	if name := normalizeContentValue(item.Name); name != "" {
		return name
	}
	return item.ID
}

func legacyEpisode(item *model.Item) bool {
	if !strings.EqualFold(item.Type, model.TypeMovie) {
		return false
	}
	for _, value := range []string{item.Name, filepath.Base(item.Path)} {
		if episodeMarker(value) {
			return true
		}
	}
	return false
}

func episodeMarker(value string) bool {
	value = strings.TrimSpace(value)
	return value != "" &&
		(namedEpisodePattern.MatchString(value) ||
			numberedEpisodePattern.MatchString(value) ||
			chineseEpisodePattern.MatchString(value))
}

func contentFolder(item *model.Item) string {
	if folder := strings.TrimSpace(item.Folder); folder != "" {
		return filepath.Clean(folder)
	}
	if path := strings.TrimSpace(item.Path); path != "" {
		return filepath.Clean(filepath.Dir(path))
	}
	return ""
}

func normalizeContentValue(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}
