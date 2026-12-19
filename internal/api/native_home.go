package api

import (
	"net/http"
	"sort"
	"strings"
	"time"

	"vfast/internal/index"
	"vfast/internal/model"
)

const (
	defaultHomeSectionLimit = 56
	defaultHomeResumeLimit  = 12
	maxHomeLimit            = 200
)

type homeStats struct {
	TotalItems     int `json:"total_items"`
	WatchedItems   int `json:"watched_items"`
	UnwatchedItems int `json:"unwatched_items"`
	FavoriteItems  int `json:"favorite_items"`
	ResumeCount    int `json:"resume_count"`
}

type nativeHomeResponse struct {
	UserID          string             `json:"user_id"`
	LibraryIDs      []string           `json:"library_ids,omitempty"`
	Type            string             `json:"type"`
	Stats           homeStats          `json:"stats"`
	LatestUnwatched []itemView         `json:"latest_unwatched"`
	RecentlyPlayed  []itemView         `json:"recently_played"`
	Resume          []nativeResumeItem `json:"resume"`
}

// handleHome 处理 GET /api/v1/home。
//
// 权限：read。单次聚合跨库首页数据：最近新增未看、最近播放、续播列表与观看统计，
// 替代客户端逐库并发拼装与归并排序。
func (s *Server) handleHome(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil || s.users == nil {
		respondError(w, CodeInternal)
		return
	}
	query := r.URL.Query()
	userID, code := s.nativeReadUserID(r, true)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	libraries, libSet, libCode := s.parseValidatedLibraries(query.Get("library"))
	if libCode != CodeOK {
		respondError(w, libCode)
		return
	}
	itemType := strings.TrimSpace(query.Get("type"))
	if itemType == "" {
		itemType = model.TypeMovie
	} else if !validItemType(itemType) {
		respondError(w, CodeInvalidParam)
		return
	}
	limit, code := nativeClampLimit(query.Get("limit"), defaultHomeSectionLimit, 1, maxHomeLimit)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	resumeLimit, code := nativeClampLimit(query.Get("resume_limit"), defaultHomeResumeLimit, 1, maxHomeLimit)
	if code != CodeOK {
		respondError(w, code)
		return
	}

	flags, err := s.users.AllUserData(r.Context(), userID)
	if err != nil {
		s.log.Warn("read home user data failed", "user_id", userID, "error", err)
		respondError(w, CodeInternal)
		return
	}
	if s.checkReadETag(w, r, ix, true, userID) {
		return
	}

	type playedEntry struct {
		item     *model.Item
		playedAt time.Time
		rawDate  string
	}
	type latestEntry struct {
		item      *model.Item
		createdAt time.Time
		rawDate   string
	}
	type resumeEntry struct {
		item *model.Item
		ud   model.UserData
	}

	scopeQuery := index.Query{
		LibraryIDs: libraries,
		Type:       itemType,
	}
	stats := homeStats{
		TotalItems: ix.CountMatch(scopeQuery),
	}

	playedEntries := make([]playedEntry, 0, min(limit*2, 128))
	resumeEntries := make([]resumeEntry, 0, min(resumeLimit*2, 64))
	for itemID, ud := range flags {
		item, exists := ix.ItemPtr(itemID)
		if !exists {
			continue
		}
		if libSet != nil {
			if _, ok := libSet[item.LibraryID]; !ok {
				continue
			}
		}
		if !strings.EqualFold(item.Type, itemType) {
			continue
		}
		if ud.Played {
			stats.WatchedItems++
		} else if ud.PlaybackPositionTicks > 0 {
			stats.ResumeCount++
			resumeEntries = append(resumeEntries, resumeEntry{item: item, ud: ud})
		}
		if ud.IsFavorite {
			stats.FavoriteItems++
		}
		if raw := strings.TrimSpace(ud.LastPlayedDate); raw != "" {
			ts, _ := parseStaleTime(raw)
			playedEntries = append(playedEntries, playedEntry{
				item:     item,
				playedAt: ts,
				rawDate:  raw,
			})
		}
	}
	stats.UnwatchedItems = max(0, stats.TotalItems-stats.WatchedItems)

	latestEntries := make([]latestEntry, 0, limit+8)
	boundaryKey := ""
	ix.ForEachOrderedEntry(index.SortAdded, true, scopeQuery, func(item *model.Item, sortKey string) bool {
		if flags[item.ID].Played {
			return true
		}
		if len(latestEntries) >= limit && sortKey != boundaryKey {
			return false
		}
		ts, rawDate := resolveItemAddedTime(*item)
		latestEntries = append(latestEntries, latestEntry{
			item:      item,
			createdAt: ts,
			rawDate:   rawDate,
		})
		if len(latestEntries) == limit {
			boundaryKey = sortKey
		}
		return true
	})

	sort.SliceStable(latestEntries, func(i, j int) bool {
		if !latestEntries[i].createdAt.Equal(latestEntries[j].createdAt) {
			return latestEntries[i].createdAt.After(latestEntries[j].createdAt)
		}
		if latestEntries[i].rawDate != latestEntries[j].rawDate {
			return latestEntries[i].rawDate > latestEntries[j].rawDate
		}
		return latestEntries[i].item.ID < latestEntries[j].item.ID
	})
	if len(latestEntries) > limit {
		latestEntries = latestEntries[:limit]
	}

	sort.SliceStable(playedEntries, func(i, j int) bool {
		if !playedEntries[i].playedAt.Equal(playedEntries[j].playedAt) {
			return playedEntries[i].playedAt.After(playedEntries[j].playedAt)
		}
		if playedEntries[i].rawDate != playedEntries[j].rawDate {
			return playedEntries[i].rawDate > playedEntries[j].rawDate
		}
		return playedEntries[i].item.ID < playedEntries[j].item.ID
	})
	if len(playedEntries) > limit {
		playedEntries = playedEntries[:limit]
	}

	sort.Slice(resumeEntries, func(i, j int) bool {
		if resumeEntries[i].ud.UpdatedAt != resumeEntries[j].ud.UpdatedAt {
			return resumeEntries[i].ud.UpdatedAt > resumeEntries[j].ud.UpdatedAt
		}
		return resumeEntries[i].item.ID < resumeEntries[j].item.ID
	})
	if len(resumeEntries) > resumeLimit {
		resumeEntries = resumeEntries[:resumeLimit]
	}

	buildViews := func(items []model.Item) []itemView {
		views := viewItems(items)
		for idx := range views {
			canDelete := s.nativeCanDelete(r, views[idx].Item)
			views[idx].CanDelete = &canDelete
			views[idx].UserData = nativeUserDataOrDefault(flags, userID, views[idx].ID)
		}
		return views
	}

	latestRaw := make([]model.Item, 0, len(latestEntries))
	for _, entry := range latestEntries {
		latestRaw = append(latestRaw, *entry.item)
	}
	playedRaw := make([]model.Item, 0, len(playedEntries))
	for _, entry := range playedEntries {
		playedRaw = append(playedRaw, *entry.item)
	}

	resume := make([]nativeResumeItem, 0, len(resumeEntries))
	for _, entry := range resumeEntries {
		item := *entry.item
		view := viewItem(item)
		canDelete := s.nativeCanDelete(r, item)
		view.CanDelete = &canDelete
		udCopy := entry.ud
		view.UserData = &udCopy
		resume = append(resume, nativeResumeItem{
			Item:        view,
			UserData:    entry.ud,
			ProgressPct: nativeProgressPercent(item, entry.ud),
		})
	}

	respondOK(w, nativeHomeResponse{
		UserID:          userID,
		LibraryIDs:      libraries,
		Type:            itemType,
		Stats:           stats,
		LatestUnwatched: buildViews(latestRaw),
		RecentlyPlayed:  buildViews(playedRaw),
		Resume:          resume,
	})
}
