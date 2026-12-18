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

	type playedEntry struct {
		item     model.Item
		playedAt time.Time
		rawDate  string
	}
	type latestEntry struct {
		item      model.Item
		createdAt time.Time
		rawDate   string
	}

	var stats homeStats
	latestEntries := make([]latestEntry, 0, min(limit*2, 128))
	playedEntries := make([]playedEntry, 0, min(limit*2, 128))

	ix.ForEachMatch(index.Query{
		LibraryIDs: libraries,
		Type:       itemType,
	}, func(item *model.Item) bool {
		stats.TotalItems++
		ud := flags[item.ID]
		if ud.Played {
			stats.WatchedItems++
		} else {
			stats.UnwatchedItems++
			ts, _ := parseStaleTime(item.DateCreated)
			latestEntries = append(latestEntries, latestEntry{
				item:      *item,
				createdAt: ts,
				rawDate:   item.DateCreated,
			})
		}
		if ud.IsFavorite {
			stats.FavoriteItems++
		}
		if raw := strings.TrimSpace(ud.LastPlayedDate); raw != "" {
			ts, _ := parseStaleTime(raw)
			playedEntries = append(playedEntries, playedEntry{
				item:     *item,
				playedAt: ts,
				rawDate:  raw,
			})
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
		latestRaw = append(latestRaw, entry.item)
	}
	playedRaw := make([]model.Item, 0, len(playedEntries))
	for _, entry := range playedEntries {
		playedRaw = append(playedRaw, entry.item)
	}

	resume := make([]nativeResumeItem, 0, resumeLimit)
	err = s.users.VisitResume(r.Context(), userID, func(data model.UserData) (bool, error) {
		item, exists := ix.Item(data.ItemID)
		if !exists {
			return true, nil
		}
		if libSet != nil {
			if _, ok := libSet[item.LibraryID]; !ok {
				return true, nil
			}
		}
		if !strings.EqualFold(item.Type, itemType) {
			return true, nil
		}
		stats.ResumeCount++
		if len(resume) < resumeLimit {
			view := viewItem(item)
			canDelete := s.nativeCanDelete(r, item)
			view.CanDelete = &canDelete
			udCopy := data
			view.UserData = &udCopy
			resume = append(resume, nativeResumeItem{
				Item:        view,
				UserData:    data,
				ProgressPct: nativeProgressPercent(item, data),
			})
		}
		return true, nil
	})
	if err != nil {
		s.log.Warn("read home resume items failed", "user_id", userID, "error", err)
		respondError(w, CodeInternal)
		return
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
