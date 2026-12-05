package api

import (
	"net/http"
	"sort"
	"strings"

	"vfast/internal/index"
	"vfast/internal/model"
)

// handleJellyfinLatest 处理 GET /Items/Latest 与旧版用户路径。
//
// 行为对齐 Jellyfin：按 DateCreated、SortName、ProductionYear 倒序；
// 有用户时默认隐藏已看条目；剧集默认按 Series 分组并返回 ChildCount。
func (s *Server) handleJellyfinLatest(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "index unavailable")
		return
	}
	query := r.URL.Query()
	user, hasUser := s.jellyfinUserForRequest(r, "")
	if !hasUser && (r.PathValue("userId") != "" || query.Get("UserId") != "") {
		jellyfinError(w, http.StatusNotFound, "user not found")
		return
	}
	userID := ""
	if hasUser {
		userID = user.ID
	}

	parentID := strings.TrimSpace(query.Get("ParentId"))
	parent, parentFound := s.publicLibrary(parentID)
	var tvParent model.Item
	if parentID != "" && !parentFound {
		item, ok := ix.Item(parentID)
		if !ok || !item.IsTVContainer() {
			jellyfinWriteJSON(w, http.StatusOK, []jellyfinItem{})
			return
		}
		tvParent, parent = item, item.LibraryID
	}

	includeTypes := latestItemTypes(ix, parent, parentFound, tvParent, query.Get("IncludeItemTypes"))
	isPlayed, isPlayedSet := optionalBool(r, "IsPlayed")
	if isPlayedSet && userID == "" {
		jellyfinError(w, http.StatusBadRequest, "UserId is required for user filters")
		return
	}
	if !isPlayedSet && userID != "" {
		isPlayed, isPlayedSet = false, true
	}
	limit := queryInt(r, "Limit", 20)
	if limit < 1 {
		limit = 20
	}
	if limit > index.MaxLimit {
		limit = index.MaxLimit
	}
	groupItems, groupSet := optionalBool(r, "GroupItems")
	if !groupSet {
		groupItems = true
	}

	itemQuery := index.Query{
		Types: includeTypes, Sort: index.SortAdded, Order: "desc", Limit: limit * 5,
	}
	if parent != "" {
		itemQuery.LibraryIDs = []string{parent}
	}
	page, err := ix.Items(itemQuery)
	if err != nil {
		jellyfinError(w, http.StatusInternalServerError, "query failed")
		return
	}
	candidates := make([]model.Item, 0, len(page.Items))
	for _, item := range page.Items {
		if tvParent.ID != "" && !latestItemMatchesParent(item, tvParent) {
			continue
		}
		candidates = append(candidates, item)
	}

	var userData map[string]model.UserData
	if userID != "" && s.users != nil {
		ids := make([]string, 0, len(candidates))
		for _, item := range candidates {
			ids = append(ids, item.ID)
		}
		userData, _ = s.users.UserDataByItemIDs(r.Context(), userID, ids)
	}
	if isPlayedSet {
		filtered := candidates[:0]
		for _, item := range candidates {
			if userData[item.ID].Played == isPlayed {
				filtered = append(filtered, item)
			}
		}
		candidates = filtered
	}
	sort.SliceStable(candidates, func(i, j int) bool {
		left, right := candidates[i], candidates[j]
		if leftAt, rightAt := addedAt(left), addedAt(right); leftAt != rightAt {
			return leftAt > rightAt
		}
		leftName := strings.ToLower(firstNonEmpty(left.SortName, left.Name))
		rightName := strings.ToLower(firstNonEmpty(right.SortName, right.Name))
		if leftName != rightName {
			return leftName > rightName
		}
		if left.ProductionYear != right.ProductionYear {
			return left.ProductionYear > right.ProductionYear
		}
		return left.ID < right.ID
	})

	result := make([]jellyfinItem, 0, limit)
	groupPositions := make(map[string]int)
	groupChildCounts := make(map[string]int)
	for _, item := range candidates {
		if len(result) >= limit {
			break
		}
		if groupItems && item.Type == model.TypeEpisode && item.SeriesID != "" {
			if position, ok := groupPositions[item.SeriesID]; ok {
				groupChildCounts[item.SeriesID]++
				result[position].ChildCount = groupChildCounts[item.SeriesID]
				continue
			}
			if series, ok := ix.Item(item.SeriesID); ok {
				groupPositions[item.SeriesID] = len(result)
				groupChildCounts[item.SeriesID] = 1
				dto := s.jellyfinItem(series, userID, userData)
				dto.ChildCount = 1
				result = append(result, dto)
				continue
			}
		}
		result = append(result, s.jellyfinItem(item, userID, userData))
	}
	jellyfinWriteJSON(w, http.StatusOK, result)
}

func latestItemTypes(ix *index.Index, parent string, parentFound bool, tvParent model.Item, raw string) []string {
	requested := splitCSV(raw)
	if len(requested) > 0 {
		expanded := make([]string, 0, len(requested)+1)
		seen := make(map[string]struct{}, len(requested)+1)
		add := func(value string) {
			key := strings.ToLower(value)
			if _, ok := seen[key]; ok {
				return
			}
			seen[key] = struct{}{}
			expanded = append(expanded, value)
		}
		for _, value := range requested {
			if strings.EqualFold(value, "Video") {
				add(model.TypeMovie)
				add(model.TypeEpisode)
				continue
			}
			add(value)
		}
		return expanded
	}
	if tvParent.ID != "" {
		return []string{model.TypeEpisode}
	}
	if parentFound && parent != "" {
		hasMovies := latestIndexHasType(ix, parent, model.TypeMovie)
		hasTV := latestIndexHasType(ix, parent, model.TypeEpisode) || latestIndexHasType(ix, parent, model.TypeSeries)
		switch {
		case hasMovies && hasTV:
			return []string{model.TypeMovie, model.TypeEpisode}
		case hasTV:
			return []string{model.TypeEpisode}
		default:
			return []string{model.TypeMovie}
		}
	}
	return []string{model.TypeMovie, model.TypeEpisode}
}

func latestIndexHasType(ix *index.Index, libraryID, itemType string) bool {
	page, err := ix.Items(index.Query{LibraryIDs: []string{libraryID}, Type: itemType, Limit: 1})
	return err == nil && len(page.Items) > 0
}

func latestItemMatchesParent(item, parent model.Item) bool {
	switch parent.Type {
	case model.TypeSeries:
		return item.SeriesID == parent.ID
	case model.TypeSeason:
		return item.SeasonID == parent.ID
	default:
		return false
	}
}
