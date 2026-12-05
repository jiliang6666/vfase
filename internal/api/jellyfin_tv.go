package api

import (
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"vfast/internal/config"
	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/userstore"
)

func (s *Server) setJellyfinTVFields(out *jellyfinItem, item model.Item) {
	switch item.Type {
	case model.TypeSeries:
		out.IsFolder, out.CanDelete = true, false
		out.ParentID = userstore.PublicLibraryID(item.LibraryID)
	case model.TypeSeason:
		out.IsFolder, out.CanDelete = true, false
		out.ParentID, out.SeriesID, out.SeriesName = item.SeriesID, item.SeriesID, item.Series
		out.IndexNumber = item.SeasonNumber
	case model.TypeEpisode:
		out.MediaType = "Video"
		out.ParentID, out.SeasonID = item.SeasonID, item.SeasonID
		out.SeriesID, out.SeriesName = item.SeriesID, item.Series
		out.IndexNumber, out.ParentIndexNumber = item.EpisodeNumber, item.SeasonNumber
		if item.SeasonID != "" {
			if ix := s.currentIndex(); ix != nil {
				if season, ok := ix.Item(item.SeasonID); ok {
					out.SeasonName = season.Name
				}
			}
		}
	}
}

func (s *Server) jellyfinLibraryItem(library config.Library) jellyfinItem {
	item := jellyfinItem{
		ID: userstore.PublicLibraryID(library.ID), Name: library.Name,
		Type: "CollectionFolder", CollectionType: "movies", IsFolder: true,
	}
	if ix := s.currentIndex(); ix != nil {
		query := index.Query{LibraryIDs: []string{library.ID}, Type: model.TypeSeries, Limit: 1}
		if page, _ := ix.Items(query); len(page.Items) > 0 {
			item.CollectionType = "tvshows"
			query.Type = model.TypeMovie
			if page, _ := ix.Items(query); len(page.Items) > 0 {
				item.CollectionType = ""
			}
		}
	}
	return item
}

func (s *Server) handleJellyfinSeasons(w http.ResponseWriter, r *http.Request) {
	s.handleJellyfinTVItems(w, r, model.TypeSeason)
}

func (s *Server) handleJellyfinEpisodes(w http.ResponseWriter, r *http.Request) {
	s.handleJellyfinTVItems(w, r, model.TypeEpisode)
}

func (s *Server) handleJellyfinTVItems(w http.ResponseWriter, r *http.Request, itemType string) {
	ix := s.currentIndex()
	if ix == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "index unavailable")
		return
	}
	series, ok := ix.Item(r.PathValue("seriesId"))
	if !ok || series.Type != model.TypeSeries {
		jellyfinError(w, http.StatusNotFound, "series not found")
		return
	}
	query := jellyfinTVQuery(r.URL.Query())
	seasonID := query.Get("SeasonId")
	if seasonID != "" {
		season, ok := ix.Item(seasonID)
		if !ok || season.Type != model.TypeSeason || season.SeriesID != series.ID {
			jellyfinError(w, http.StatusNotFound, "season not found for series")
			return
		}
	}
	season := -1
	if raw := query.Get("Season"); raw != "" {
		number, err := strconv.Atoi(raw)
		if err != nil || number < 0 {
			jellyfinError(w, http.StatusBadRequest, "invalid Season")
			return
		}
		season = number
	}
	special, specialErr := strconv.ParseBool(query.Get("IsSpecialSeason"))
	missing, _ := strconv.ParseBool(query.Get("IsMissing"))
	items := make([]jellyfinItem, 0)
	if !missing {
		ix.ForEachMatch(index.Query{LibraryIDs: []string{series.LibraryID}, Type: itemType}, func(item *model.Item) bool {
			if item.SeriesID != series.ID || (seasonID != "" && item.SeasonID != seasonID) {
				return true
			}
			number := jellyfinTVNumber(item.SeasonNumber)
			if (season < 0 || number == season) && (specialErr != nil || (number == 0) == special) {
				items = append(items, s.jellyfinItem(*item, "", nil))
			}
			return true
		})
	}
	if sortBy := query.Get("SortBy"); sortBy != "" && !strings.EqualFold(sortBy, "IndexNumber") {
		sortJellyfinItems(items, sortBy, query.Get("SortOrder"), nil)
	} else {
		sortJellyfinTVItems(items, query.Get("SortOrder"))
	}
	startItemID := query.Get("StartItemId")
	if startItemID != "" {
		i := 0
		for i < len(items) && items[i].ID != startItemID {
			i++
		}
		items = items[i:]
	}
	start, _ := strconv.Atoi(query.Get("StartIndex"))
	start = max(start, 0)
	begin := min(start, len(items))
	limit, err := strconv.Atoi(query.Get("Limit"))
	if err != nil {
		limit = len(items)
	}
	page := items[begin : begin+min(max(limit, 0), len(items)-begin)]
	if enabled, err := strconv.ParseBool(query.Get("EnableImages")); err == nil && !enabled {
		for i := range page {
			page[i].ImageTags, page[i].BackdropImageTags = nil, nil
		}
	}
	if enabled, err := strconv.ParseBool(query.Get("EnableUserData")); err != nil || enabled {
		if user, ok := s.jellyfinUserForRequest(r, query.Get("UserId")); ok && s.users != nil {
			ids := make([]string, len(page))
			for i, item := range page {
				ids[i] = item.ID
			}
			data, _ := s.users.UserDataByItemIDs(r.Context(), user.ID, ids)
			attachJellyfinUserData(page, user.ID, data)
		}
	}
	jellyfinWriteJSON(w, http.StatusOK, jellyfinItemPage{
		Items: page, TotalRecordCount: len(items), StartIndex: start,
	})
}

func jellyfinTVQuery(query url.Values) url.Values {
	for _, name := range []string{
		"Season", "SeasonId", "IsSpecialSeason", "IsMissing", "SortBy", "SortOrder", "StartItemId",
		"StartIndex", "Limit", "UserId", "EnableUserData", "EnableImages",
	} {
		if !query.Has(name) {
			camelCase := strings.ToLower(name[:1]) + name[1:]
			if query.Has(camelCase) {
				query.Set(name, query.Get(camelCase))
			}
		}
	}
	return query
}

func jellyfinTVNumber(number *int) int {
	if number == nil {
		return -1
	}
	return *number
}

func sortJellyfinTVItems(items []jellyfinItem, order string) {
	descending := strings.EqualFold(order, "Descending")
	sort.SliceStable(items, func(i, j int) bool {
		left, right := items[i], items[j]
		if descending {
			left, right = right, left
		}
		if a, b := jellyfinTVNumber(left.ParentIndexNumber), jellyfinTVNumber(right.ParentIndexNumber); a != b {
			return a < b
		}
		if a, b := jellyfinTVNumber(left.IndexNumber), jellyfinTVNumber(right.IndexNumber); a != b {
			return a < b
		}
		if left.SortName != right.SortName {
			return left.SortName < right.SortName
		}
		return left.ID < right.ID
	})
}
