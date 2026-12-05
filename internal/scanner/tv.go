package scanner

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"vfast/internal/catalog"
	"vfast/internal/model"
	"vfast/internal/sidecar"
)

var (
	seasonDirPattern       = regexp.MustCompile(`(?i)^season[ ._-]*([0-9]+)$`)
	seasonEpisodePattern   = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])s([0-9]{1,2})e([0-9]{1,3})(?:[^0-9]|$)`)
	shortEpisodePattern    = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])e(?:p)?[ ._-]*([0-9]{1,3})(?:[^0-9]|$)`)
	numberedEpisodePattern = regexp.MustCompile(`\s-\s([0-9]{1,3})(?:\s|$)`)
	numericEpisodePattern  = regexp.MustCompile(`^([0-9]{1,3})$`)
	multiEpisodePattern    = regexp.MustCompile(`(?i)s[0-9]{1,2}e[0-9]{1,3}(?:e|-e?)[0-9]{1,3}(?:[^0-9]|$)`)
)

type tvEpisode struct {
	seriesPath    string
	seriesName    string
	seriesID      string
	seasonID      string
	seasonNumber  *int
	episodeNumber *int
	containerType string
	document      dirEntry
	multiEpisode  bool
}

func (tv tvEpisode) groupingKey() string {
	if tv.seriesID == "" || tv.containerType != "" || tv.seasonNumber == nil || tv.episodeNumber == nil || tv.multiEpisode {
		return ""
	}
	return fmt.Sprintf("%s:%d:%d", tv.seriesID, *tv.seasonNumber, *tv.episodeNumber)
}

func (tv tvEpisode) fingerprint() string {
	if tv.seriesPath == "" {
		return ""
	}
	number := func(value *int) string {
		if value == nil {
			return ""
		}
		return strconv.Itoa(*value)
	}
	return fmt.Sprintf("%s|%s|%s|%s|%s|%s|%s|%d|%d", tv.seriesID, tv.seasonID,
		tv.containerType, tv.seriesName, number(tv.seasonNumber), number(tv.episodeNumber),
		tv.document.path, tv.document.size, tv.document.mtime)
}

func discoverTV(root string, walk *walkResult, lib Library, primary string, state map[string]catalog.ItemState) (map[string]tvEpisode, []candidate) {
	episodes := make(map[string]tvEpisode)
	containers := make(map[string]candidate)
	seriesDocuments := make(map[string]dirEntry)
	for folder, docs := range walk.documents {
		if doc := tvDocument(docs, primary, "tvshow"); doc.path != "" {
			seriesDocuments[folder] = doc
		}
	}
	seriesNames := make(map[string]string)
	previousEpisodes := make(map[string]catalog.ItemState)
	for _, previous := range state {
		if previous.Type == model.TypeEpisode {
			previousEpisodes[previous.Path] = previous
		}
	}
	for folder, videos := range walk.media {
		seriesFolder, seasonFolder, directorySeason := tvFolders(root, folder, seriesDocuments)
		for _, video := range videos {
			stem := strings.TrimSuffix(filepath.Base(video.path), filepath.Ext(video.path))
			doc := tvDocument(walk.documents[folder], primary, stem)
			sharedDoc := false
			if doc.path == "" && len(videos) == 1 {
				doc = tvDocument(walk.documents[folder], primary, "episodedetails", "episodicedetails")
				sharedDoc = doc.path != ""
			}
			meta, parseErr := readTVDocument(doc)
			season, episode := tvNumbers(stem, seriesFolder != "", directorySeason)
			previous := previousEpisodes[normalizePath(video.path)]
			keepEpisode := parseErr != nil && previous.Type == model.TypeEpisode
			if keepEpisode {
				season, episode = previous.SeasonNumber, previous.EpisodeNumber
			}
			if meta != nil {
				if meta.SeasonNumber != nil {
					season = meta.SeasonNumber
				}
				if meta.EpisodeNumber != nil {
					episode = meta.EpisodeNumber
				}
			}
			if episode == nil && !sharedDoc && !keepEpisode && (meta == nil || meta.ItemType != model.TypeEpisode) {
				continue
			}
			showPath := seriesFolder
			if showPath == "" {
				showPath = folder
			}
			if season == nil {
				season = tvNumber("1")
			}
			seriesID := shortHash("series:" + lib.ID + ":" + normalizePath(showPath))
			seasonID := shortHash("season:" + seriesID + ":" + strconv.Itoa(*season))
			showDoc := seriesDocuments[showPath]
			showName, known := seriesNames[showPath]
			if !known {
				showName = displayName(filepath.Base(showPath))
				if showMeta, _ := readTVDocument(showDoc); showMeta != nil && showMeta.Title != "" {
					showName = showMeta.Title
				}
				seriesNames[showPath] = showName
			}
			episodes[video.path] = tvEpisode{
				seriesPath: showPath, seriesID: seriesID, seriesName: showName, seasonID: seasonID,
				seasonNumber: season, episodeNumber: episode, document: doc,
				multiEpisode: multiEpisodePattern.MatchString(stem),
			}
			if _, exists := containers[seriesID]; !exists {
				containers[seriesID] = tvContainer(walk, root, showPath, seriesID, tvEpisode{
					seriesPath: showPath, seriesName: showName, containerType: model.TypeSeries, document: showDoc,
				})
			}
			seasonPath, seasonStem := showPath, "season-"+strconv.Itoa(*season)
			if directorySeason != nil && *directorySeason == *season && seasonFolder != showPath {
				seasonPath, seasonStem = seasonFolder, "season"
			}
			if existing, ok := containers[seasonID]; ok {
				oldPath := existing.folder
				if oldPath != showPath && (seasonPath == showPath || oldPath <= seasonPath) {
					continue
				}
			}
			seasonDoc := tvDocument(walk.documents[seasonPath], primary, seasonStem)
			containers[seasonID] = tvContainer(walk, root, seasonPath, seasonID, tvEpisode{
				seriesPath: showPath, seriesName: showName, seriesID: seriesID, seasonNumber: season,
				containerType: model.TypeSeason, document: seasonDoc,
			})
		}
	}
	list := make([]candidate, 0, len(containers))
	for _, c := range containers {
		list = append(list, c)
	}
	return episodes, list
}

func tvContainer(walk *walkResult, root, folder, identity string, tv tvEpisode) candidate {
	c := candidate{
		root: root, folder: folder, identity: identity, tv: tv,
		video: dirEntry{path: folder}, incomplete: walk.hasIncompleteWithin(folder),
	}
	if info, err := os.Stat(folder); err == nil {
		c.video.created = fileCreatedAt(folder, info)
	}
	if tv.document.path != "" {
		c.docs = []dirEntry{tv.document}
		c.video.mtime = tv.document.mtime
	}
	if folder != tv.seriesPath || tv.containerType == model.TypeSeries {
		c.images = walk.images[folder]
		c.extrafanart = walk.images[filepath.Join(folder, "extrafanart")]
	}
	return c
}

func tvFolders(root, folder string, seriesDocuments map[string]dirEntry) (series, seasonFolder string, season *int) {
	for dir := folder; pathWithin(root, dir); dir = filepath.Dir(dir) {
		if seriesDocuments[dir].path != "" {
			return dir, seasonFolder, season
		}
		if matches := seasonDirPattern.FindStringSubmatch(filepath.Base(dir)); season == nil && len(matches) > 0 {
			season = tvNumber(matches[1])
			seasonFolder = dir
			if dir != root {
				series = filepath.Dir(dir)
			}
		}
		if season == nil && strings.EqualFold(filepath.Base(dir), "Specials") && dir != root {
			series, seasonFolder, season = filepath.Dir(dir), dir, tvNumber("0")
		}
		if dir == root || dir == filepath.Dir(dir) {
			break
		}
	}
	return series, seasonFolder, season
}

func tvNumbers(stem string, inSeries bool, directorySeason *int) (*int, *int) {
	if matches := seasonEpisodePattern.FindStringSubmatch(stem); len(matches) > 0 {
		return tvNumber(matches[1]), tvNumber(matches[2])
	}
	if inSeries || directorySeason != nil {
		for _, pattern := range []*regexp.Regexp{shortEpisodePattern, numberedEpisodePattern, numericEpisodePattern} {
			if matches := pattern.FindStringSubmatch(stem); len(matches) > 0 {
				return directorySeason, tvNumber(matches[1])
			}
		}
	}
	return directorySeason, nil
}

func tvNumber(value string) *int {
	number, err := strconv.Atoi(value)
	if err != nil || number < 0 {
		return nil
	}
	return &number
}

func tvDocument(docs []dirEntry, primary string, stems ...string) dirEntry {
	secondary := sidecar.SourceJSON
	if primary == secondary {
		secondary = sidecar.SourceNFO
	}
	for _, format := range []string{primary, secondary} {
		for _, stem := range stems {
			for _, doc := range docs {
				ext := filepath.Ext(doc.path)
				if strings.EqualFold(ext, "."+format) &&
					normalizeKey(strings.TrimSuffix(filepath.Base(doc.path), ext)) == normalizeKey(stem) {
					return doc
				}
			}
		}
	}
	return dirEntry{}
}

func readTVDocument(doc dirEntry) (*sidecar.Metadata, error) {
	if doc.path == "" {
		return nil, nil
	}
	return readSidecarMetadata(doc.path)
}

func tvSidecarStem(item model.Item) string {
	if item.NFOPath != "" && (item.IsTVContainer() || item.Type == model.TypeEpisode) {
		return strings.TrimSuffix(filepath.Base(item.NFOPath), filepath.Ext(item.NFOPath))
	}
	switch item.Type {
	case model.TypeSeries:
		return "tvshow"
	case model.TypeSeason:
		if item.SeasonNumber == nil {
			return "season"
		}
		base := filepath.Base(item.Folder)
		matches := seasonDirPattern.FindStringSubmatch(base)
		if *item.SeasonNumber == 0 && strings.EqualFold(base, "Specials") {
			return "season"
		}
		if len(matches) > 0 {
			if number := tvNumber(matches[1]); number != nil && *number == *item.SeasonNumber {
				return "season"
			}
		}
		return "season-" + strconv.Itoa(*item.SeasonNumber)
	case model.TypeEpisode:
		return strings.TrimSuffix(filepath.Base(item.Path), filepath.Ext(item.Path))
	default:
		return ""
	}
}

func tvImages(c candidate) []model.Image {
	stem := normalizeKey(strings.TrimSuffix(filepath.Base(c.video.path), filepath.Ext(c.video.path)))
	indexes := make(map[string]int)
	var images []model.Image
	for _, entry := range c.images {
		base := normalizeKey(strings.TrimSuffix(filepath.Base(entry.path), filepath.Ext(entry.path)))
		kind := folderImageKind(base)
		if c.tv.containerType == "" {
			switch {
			case base == stem:
				kind = model.ImagePrimary
			case strings.HasPrefix(base, stem+"-"), strings.HasPrefix(base, stem+"_"):
				if kind == model.ImageThumb {
					kind = model.ImagePrimary
				}
			default:
				continue
			}
		} else if !strings.HasPrefix(base, stem+"-") && !strings.HasPrefix(base, stem+"_") {
			kind = ""
			for _, image := range folderImageNames {
				if base == image.name {
					kind = image.kind
					break
				}
			}
		}
		if kind != "" {
			images = append(images, newImage(entry, kind, indexes[kind], "folder"))
			indexes[kind]++
		}
	}
	return images
}

func applyTVMetadata(meta *sidecar.Metadata, item model.Item) {
	switch item.Type {
	case model.TypeSeries, model.TypeSeason, model.TypeEpisode:
		meta.ItemType = item.Type
		if meta.SeasonNumber == nil {
			meta.SeasonNumber = item.SeasonNumber
		}
		if meta.EpisodeNumber == nil {
			meta.EpisodeNumber = item.EpisodeNumber
		}
	}
}

func tvContainerMayBeIncomplete(item catalog.ItemState, incomplete map[string]struct{}) bool {
	if item.Type != model.TypeSeries && item.Type != model.TypeSeason {
		return false
	}
	for folder := range incomplete {
		if pathWithin(item.Path, folder) {
			return true
		}
	}
	return false
}
