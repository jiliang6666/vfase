package api

import (
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"vfast/internal/model"
	"vfast/internal/userstore"
)

func (s *Server) handleJellyfinItems(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "index unavailable")
		return
	}
	query := r.URL.Query()
	user, hasUser := s.jellyfinUserForRequest(r, "")
	userID := ""
	if hasUser {
		userID = user.ID
	}
	userData, _ := s.jellyfinUserDataMap(r, userID)
	includeTypes := splitCSV(query.Get("IncludeItemTypes"))
	ids := splitCSV(query.Get("Ids"))
	idsSet := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		idsSet[id] = struct{}{}
	}
	parent, parentFound := s.publicLibrary(query.Get("ParentId"))
	if query.Get("ParentId") != "" && !parentFound {
		jellyfinWriteJSON(w, http.StatusOK, jellyfinItemPage{Items: []jellyfinItem{}, TotalRecordCount: 0})
		return
	}
	studioNames := make([]string, 0)
	for _, id := range splitCSV(query.Get("StudioIds")) {
		if name, ok := s.studioNameByPublicID(id, ix); ok {
			studioNames = append(studioNames, name)
		}
	}
	personIDs := splitCSV(query.Get("PersonIds"))
	personName := strings.ToLower(strings.TrimSpace(query.Get("Person")))
	personTypes := splitCSV(query.Get("PersonTypes"))
	hasOverview, hasOverviewSet := optionalBool(r, "HasOverview")
	hasSubtitles, hasSubtitlesSet := optionalBool(r, "HasSubtitles")
	isPlayed, hasPlayedSet := optionalBool(r, "IsPlayed")
	isFavorite, hasFavoriteSet := optionalBool(r, "IsFavorite")
	credential, _ := s.jellyfinCredential(r)
	explicitUser := query.Get("UserId")
	if explicitUser == "" {
		explicitUser = credential.userID
	}
	if (hasPlayedSet || hasFavoriteSet) && explicitUser == "" {
		jellyfinError(w, http.StatusBadRequest, "UserId is required for user filters")
		return
	}
	genres := splitCSV(query.Get("Genres"))
	tags := splitCSV(query.Get("Tags"))
	years := parseInts(query.Get("Years"))
	minimumRating := queryFloat(r, "MinCommunityRating", 0)
	search := strings.ToLower(strings.TrimSpace(query.Get("SearchTerm")))
	includePeople := len(includeTypes) == 0 || containsFold(includeTypes, "Person")
	includeItems := len(includeTypes) == 0 || !onlyPeople(includeTypes)
	items := make([]jellyfinItem, 0)
	if includeItems {
		for _, item := range ix.AllItems() {
			if len(includeTypes) > 0 && !containsFold(includeTypes, item.Type) && !containsFold(includeTypes, "Video") {
				continue
			}
			if len(idsSet) > 0 {
				if _, ok := idsSet[item.ID]; !ok {
					continue
				}
			}
			if parent != "" && item.LibraryID != parent {
				continue
			}
			if search != "" && !matchesSearch(item, search) {
				continue
			}
			if len(genres) > 0 && !containsAny(item.Genres, genres) {
				continue
			}
			if len(tags) > 0 && !containsAny(item.Tags, tags) {
				continue
			}
			if len(studioNames) > 0 && !containsAny(item.Studios, studioNames) {
				continue
			}
			if len(years) > 0 && !containsInt(years, item.ProductionYear) {
				continue
			}
			if minimumRating > 0 && item.CommunityRating < minimumRating {
				continue
			}
			if hasOverviewSet && (strings.TrimSpace(item.Overview) != "") != hasOverview {
				continue
			}
			if hasSubtitlesSet && hasLocalSubtitle(item) != hasSubtitles {
				continue
			}
			if !matchesPeople(item, personIDs, personName, personTypes) {
				continue
			}
			if hasPlayedSet || hasFavoriteSet {
				data := userData[item.ID]
				if hasPlayedSet && data.Played != isPlayed {
					continue
				}
				if hasFavoriteSet && data.IsFavorite != isFavorite {
					continue
				}
			}
			items = append(items, s.jellyfinItem(item, userID, userData))
		}
	}
	if includePeople && (len(includeTypes) == 0 || containsFold(includeTypes, "Person")) {
		for _, person := range ix.AllPeople() {
			if len(idsSet) > 0 {
				if _, ok := idsSet[person.ID]; !ok {
					continue
				}
			}
			if search != "" && !strings.Contains(strings.ToLower(person.Name+" "+person.OriginalName), search) {
				continue
			}
			if parent != "" && !s.personInLibrary(ix, person.ID, parent) {
				continue
			}
			if personName != "" && !strings.EqualFold(person.Name, personName) {
				continue
			}
			if hasFavoriteSet {
				data := userData[person.ID]
				if data.IsFavorite != isFavorite {
					continue
				}
			}
			items = append(items, s.jellyfinPersonItem(person, userID, userData))
		}
	}
	sortJellyfinItems(items, query.Get("SortBy"), query.Get("SortOrder"), userData)
	start := queryInt(r, "StartIndex", 0)
	limit := queryInt(r, "Limit", 112)
	sortFields := splitCSV(query.Get("SortBy"))
	if len(sortFields) > 0 && strings.EqualFold(sortFields[0], "Random") {
		start = 0
	}
	page, total := paginate(items, start, limit)
	if strings.EqualFold(strings.TrimSpace(query.Get("EnableTotalRecordCount")), "false") &&
		strings.EqualFold(strings.TrimSpace(query.Get("SortBy")), "Random") {
		total = 0
	}
	jellyfinWriteJSON(w, http.StatusOK, jellyfinItemPage{Items: page, TotalRecordCount: total})
}

func onlyPeople(values []string) bool {
	if len(values) == 0 {
		return false
	}
	for _, value := range values {
		if !strings.EqualFold(value, "Person") {
			return false
		}
	}
	return true
}

func optionalBool(r *http.Request, key string) (bool, bool) {
	value := strings.ToLower(strings.TrimSpace(r.URL.Query().Get(key)))
	if value == "" {
		return false, false
	}
	return value == "true" || value == "1", true
}

func queryFloat(r *http.Request, key string, fallback float64) float64 {
	value := strings.TrimSpace(r.URL.Query().Get(key))
	if value == "" {
		return fallback
	}
	var number float64
	if _, err := fmt.Sscanf(value, "%f", &number); err != nil {
		return fallback
	}
	return number
}

func containsInt(values []int, wanted int) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

func matchesSearch(item model.Item, term string) bool {
	parts := []string{strings.ToLower(item.Name), strings.ToLower(item.OriginalTitle),
		strings.ToLower(item.SortName), strings.ToLower(item.Overview)}
	for key, value := range item.ProviderIDs {
		parts = append(parts, strings.ToLower(key), strings.ToLower(value))
	}
	for _, person := range item.People {
		parts = append(parts, strings.ToLower(person.Name))
	}
	for _, value := range parts {
		if strings.Contains(value, term) {
			return true
		}
	}
	return false
}

func matchesPeople(item model.Item, ids []string, name string, types []string) bool {
	if len(ids) == 0 && name == "" {
		return true
	}
	for _, person := range item.People {
		if len(types) > 0 && !containsFold(types, person.Type) {
			continue
		}
		if len(ids) > 0 && containsFold(ids, person.PersonID) {
			return true
		}
		if name != "" && strings.EqualFold(person.Name, name) {
			return true
		}
	}
	return false
}

func hasLocalSubtitle(item model.Item) bool {
	if item.Folder == "" {
		return false
	}
	entries, err := os.ReadDir(item.Folder)
	if err != nil {
		return false
	}
	stem := strings.TrimSuffix(filepath.Base(item.Path), filepath.Ext(item.Path))
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		ext := strings.ToLower(filepath.Ext(name))
		if ext != ".srt" && ext != ".ass" && ext != ".ssa" && ext != ".vtt" {
			continue
		}
		if strings.HasPrefix(strings.ToLower(name), strings.ToLower(stem)) {
			return true
		}
	}
	return false
}

func (s *Server) personInLibrary(ix interface {
	PersonItems(string, int) []model.Item
}, personID, libraryID string) bool {
	for _, item := range ix.PersonItems(personID, 10_000) {
		if item.LibraryID == libraryID {
			return true
		}
	}
	return false
}

func (s *Server) handleJellyfinItem(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "index unavailable")
		return
	}
	id := r.PathValue("id")
	user, hasUser := s.jellyfinUserForRequest(r, "")
	userID := ""
	if hasUser {
		userID = user.ID
	}
	userData, _ := s.jellyfinUserDataMap(r, userID)
	if item, ok := ix.Item(id); ok {
		jellyfinWriteJSON(w, http.StatusOK, s.jellyfinItem(item, userID, userData))
		return
	}
	if person, ok := ix.Person(id); ok {
		jellyfinWriteJSON(w, http.StatusOK, s.jellyfinPersonItem(person, userID, userData))
		return
	}
	jellyfinError(w, http.StatusNotFound, "item not found")
}

func (s *Server) handleJellyfinSimilar(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "index unavailable")
		return
	}
	user, hasUser := s.jellyfinUserForRequest(r, "")
	userID := ""
	if hasUser {
		userID = user.ID
	}
	userData, _ := s.jellyfinUserDataMap(r, userID)
	limit := queryInt(r, "Limit", 24)
	results := ix.Similar(r.PathValue("id"), limit)
	items := make([]jellyfinItem, 0, len(results))
	for _, result := range results {
		items = append(items, s.jellyfinItem(result.Item, userID, userData))
	}
	jellyfinWriteJSON(w, http.StatusOK, jellyfinItemPage{Items: items, TotalRecordCount: len(items)})
}

func (s *Server) handleJellyfinAncestors(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "index unavailable")
		return
	}
	item, ok := ix.Item(r.PathValue("id"))
	if !ok {
		jellyfinError(w, http.StatusNotFound, "item not found")
		return
	}
	for _, library := range s.currentLibraries() {
		if library.ID == item.LibraryID {
			jellyfinWriteJSON(w, http.StatusOK, []jellyfinItem{{
				ID: userstore.PublicLibraryID(library.ID), Name: library.Name,
				Type: "CollectionFolder", CollectionType: "movies", CanDelete: false,
			}})
			return
		}
	}
	jellyfinWriteJSON(w, http.StatusOK, []jellyfinItem{})
}

func (s *Server) handleJellyfinItemImage(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.currentIndex() != nil {
		if _, ok := s.currentIndex().Item(id); !ok {
			if person, exists := s.currentIndex().Person(id); exists {
				clone := r.Clone(r.Context())
				clone.SetPathValue("id", person.ID)
				s.handlePersonImage(w, clone)
				return
			}
		}
	}
	if strings.TrimSpace(r.PathValue("index")) != "" {
		query := r.URL.Query()
		query.Set("index", r.PathValue("index"))
		r.URL.RawQuery = query.Encode()
	}
	clone := r.Clone(r.Context())
	clone.SetPathValue("id", id)
	s.handleItemImage(w, clone)
}

func (s *Server) handleJellyfinPersonImage(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "index unavailable")
		return
	}
	name := r.PathValue("name")
	for _, person := range ix.AllPeople() {
		if strings.EqualFold(person.Name, name) || person.ID == name {
			clone := r.Clone(r.Context())
			clone.SetPathValue("id", person.ID)
			s.handlePersonImage(w, clone)
			return
		}
	}
	jellyfinError(w, http.StatusNotFound, "person not found")
}
