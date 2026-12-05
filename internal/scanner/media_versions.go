package scanner

import (
	"fmt"
	"path/filepath"
	"regexp"
	"strings"

	"vfast/internal/catalog"
	"vfast/internal/model"
)

var mediaPartLabel = regexp.MustCompile(`(?i)(^|[ ._-])(?:cd|dvd|part|pt|disc|disk)[ ._-]*(?:[0-9]+|[a-d])$`)

func (c candidate) itemID() string {
	if c.identity != "" {
		return c.identity
	}
	return itemID(c.video.path)
}

func buildMediaSource(itemID string, video dirEntry) model.MediaSource {
	base := filepath.Base(video.path)
	extension := filepath.Ext(base)
	return model.MediaSource{
		ID: sourceID(video.path), ItemID: itemID, Name: displayName(strings.TrimSuffix(base, extension)),
		Container: strings.ToLower(strings.TrimPrefix(extension, ".")),
		Size:      video.size, Path: normalizePath(video.path),
	}
}

func versionSubtitles(c candidate, stem string) []dirEntry {
	if len(c.versions) == 0 {
		return c.subtitles
	}
	otherStems := make([]string, 0, len(c.versions))
	add := func(video dirEntry) {
		base := filepath.Base(video.path)
		other := strings.ToLower(strings.TrimSuffix(base, filepath.Ext(base)))
		if strings.HasPrefix(other, strings.ToLower(stem)) && len(other) > len(stem) {
			otherStems = append(otherStems, other)
		}
	}
	add(c.video)
	for _, video := range c.versions {
		add(video)
	}
	if len(otherStems) == 0 {
		return c.subtitles
	}
	var subtitles []dirEntry
	for _, subtitle := range c.subtitles {
		name := strings.ToLower(filepath.Base(subtitle.path))
		belongsToOtherVersion := false
		for _, other := range otherStems {
			if strings.HasPrefix(name, other) {
				belongsToOtherVersion = true
				break
			}
		}
		if !belongsToOtherVersion {
			subtitles = append(subtitles, subtitle)
		}
	}
	return subtitles
}

func versionLabel(base, stem string) (string, bool) {
	suffix, matched := strings.CutPrefix(stem, base)
	if !matched {
		return "", false
	}
	if suffix == "" {
		return "", true
	}
	suffix = strings.TrimSpace(suffix)
	if suffix == "" || !strings.ContainsRune("-._[", rune(suffix[0])) {
		return "", false
	}
	label := strings.TrimSpace(strings.TrimLeft(suffix, "-._"))
	if strings.HasPrefix(label, "[") && strings.HasSuffix(label, "]") {
		label = strings.TrimSpace(label[1 : len(label)-1])
	}
	return label, label != "" && !mediaPartLabel.MatchString(label)
}

func groupMediaVersions(candidates []candidate, state map[string]catalog.ItemState) []candidate {
	type group struct {
		positions []int
		identity  string
		path      string
		preferred bool
	}
	groups := make(map[string]*group)
	for position, c := range candidates {
		if c.incomplete {
			continue
		}
		base := filepath.Base(c.folder)
		stem := strings.TrimSuffix(filepath.Base(c.video.path), filepath.Ext(c.video.path))
		folder := normalizePath(c.folder)
		key := folder
		if c.tv.seriesPath != "" {
			episodeKey := c.tv.groupingKey()
			if episodeKey == "" || mediaPartLabel.MatchString(stem) {
				continue
			}
			key += "\x00" + episodeKey
		} else {
			if _, ok := versionLabel(base, stem); !ok || folder == normalizePath(c.root) {
				continue
			}
		}
		entry := groups[key]
		if entry == nil {
			entry = &group{}
			groups[key] = entry
		}
		entry.positions = append(entry.positions, position)
	}
	for id, previous := range state {
		folder := filepath.Dir(previous.Path)
		stem := strings.TrimSuffix(filepath.Base(previous.Path), filepath.Ext(previous.Path))
		key := folder
		preferred := id != itemID(previous.Path)
		if previous.SeriesID != "" && previous.SeasonNumber != nil && previous.EpisodeNumber != nil {
			if mediaPartLabel.MatchString(stem) {
				continue
			}
			key += fmt.Sprintf("\x00%s:%d:%d", previous.SeriesID, *previous.SeasonNumber, *previous.EpisodeNumber)
		} else if label, ok := versionLabel(filepath.Base(folder), stem); ok && previous.SeriesID == "" {
			preferred = preferred || label == ""
		} else {
			continue
		}
		entry := groups[key]
		if entry == nil {
			continue
		}
		if entry.identity == "" || (preferred && !entry.preferred) ||
			(preferred == entry.preferred && (previous.Path < entry.path ||
				(previous.Path == entry.path && id < entry.identity))) {
			entry.identity, entry.path = id, previous.Path
			entry.preferred = preferred
		}
	}
	skip := make(map[int]bool)
	for _, entry := range groups {
		first := entry.positions[0]
		primary := first
		for _, position := range entry.positions {
			path := candidates[position].video.path
			stem := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
			if normalizePath(path) == entry.path || (entry.path == "" && stem == filepath.Base(candidates[position].folder)) {
				primary = position
				break
			}
		}
		chosen := candidates[primary]
		if len(entry.positions) == 1 && (entry.identity == "" || entry.identity == itemID(chosen.video.path)) {
			continue
		}
		chosen.identity = entry.identity
		if chosen.tv.seriesPath == "" {
			chosen.versionBase = filepath.Base(chosen.folder)
		}
		for _, position := range entry.positions {
			if position != primary {
				chosen.versions = append(chosen.versions, candidates[position].video)
				if chosen.tv.document.path == "" && candidates[position].tv.document.path != "" {
					chosen.tv.document = candidates[position].tv.document
				}
			}
			if position != first {
				skip[position] = true
			}
		}
		candidates[first] = chosen
	}
	result := candidates[:0]
	for position, c := range candidates {
		if !skip[position] {
			result = append(result, c)
		}
	}
	return result
}
