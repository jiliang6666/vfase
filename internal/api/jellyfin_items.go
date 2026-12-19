package api

import (
	"fmt"
	"net/http"
	"sort"
	"strings"

	"vfast/internal/index"
	"vfast/internal/model"
)

func (s *Server) handleJellyfinItems(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		jellyfinError(w, http.StatusServiceUnavailable, "index unavailable")
		return
	}
	query := r.URL.Query()
	enableImages := true
	if value, set := optionalBool(r, "EnableImages"); set {
		enableImages = value
	}
	enableUserData := true
	if value, set := optionalBool(r, "EnableUserData"); set {
		enableUserData = value
	}
	user, hasUser := s.jellyfinUserForRequest(r, "")
	userID := ""
	if hasUser {
		userID = user.ID
	}
	includeTypes := splitCSV(query.Get("IncludeItemTypes"))
	ids := splitCSV(query.Get("Ids"))
	idsSet := make(map[string]struct{}, len(ids))
	for _, id := range ids {
		idsSet[id] = struct{}{}
	}
	parent, parentFound := s.publicLibrary(query.Get("ParentId"))
	var tvParent model.Item
	recursive, _ := optionalBool(r, "Recursive")
	if query.Get("ParentId") != "" && !parentFound {
		item, found := ix.Item(query.Get("ParentId"))
		if !found || !item.IsTVContainer() {
			jellyfinWriteJSON(w, http.StatusOK, jellyfinItemPage{Items: []jellyfinItem{}})
			return
		}
		tvParent, parent = item, item.LibraryID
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
	itemCandidates := make([]*model.Item, 0)
	if includeItems {
		itemQuery := index.Query{Genres: genres, Tags: tags, Studios: studioNames}
		yearsUseIndex := len(years) > 0
		for _, year := range years {
			if year <= 0 {
				yearsUseIndex = false
				break
			}
		}
		if yearsUseIndex {
			itemQuery.Years = years
		}
		if parent != "" {
			itemQuery.LibraryIDs = []string{parent}
		}
		if types := jellyfinItemQueryTypes(includeTypes); len(types) > 0 {
			itemQuery.Types = types
		}
		matchesIndexFilters := func(item *model.Item) bool {
			if parent != "" && item.LibraryID != parent {
				return false
			}
			if tvParent.ID != "" {
				if tvParent.Type == model.TypeSeason && item.SeasonID != tvParent.ID {
					return false
				}
				if tvParent.Type == model.TypeSeries && (item.SeriesID != tvParent.ID || (!recursive && item.Type != model.TypeSeason)) {
					return false
				}
			}
			if tvParent.ID == "" && parentFound && !recursive && len(includeTypes) == 0 && item.SeriesID != "" {
				return false
			}
			if item.IsTVContainer() && containsFold(includeTypes, "Video") && !containsFold(includeTypes, item.Type) {
				return false
			}
			if len(includeTypes) > 0 && !containsFold(includeTypes, item.Type) && !containsFold(includeTypes, "Video") {
				return false
			}
			if len(genres) > 0 && !containsAny(item.Genres, genres) {
				return false
			}
			if len(tags) > 0 && !containsAny(item.Tags, tags) {
				return false
			}
			if len(studioNames) > 0 && !containsAny(item.Studios, studioNames) {
				return false
			}
			if len(years) > 0 && !containsInt(years, item.ProductionYear) {
				return false
			}
			return true
		}
		collectItem := func(item *model.Item) {
			if !matchesIndexFilters(item) {
				return
			}
			if minimumRating > 0 && item.CommunityRating < minimumRating {
				return
			}
			if hasOverviewSet && (strings.TrimSpace(item.Overview) != "") != hasOverview {
				return
			}
			if hasSubtitlesSet && hasLocalSubtitle(*item) != hasSubtitles {
				return
			}
			if !matchesPeople(*item, personIDs, personName, personTypes) {
				return
			}
			if search != "" && !matchesSearch(*item, search) {
				return
			}
			itemCandidates = append(itemCandidates, item)
		}
		if len(idsSet) > 0 {
			for id := range idsSet {
				if item, ok := ix.ItemPtr(id); ok {
					collectItem(item)
				}
			}
		} else if search != "" {
			ix.ForEachSearchCandidate(itemQuery, search, func(item *model.Item) bool {
				collectItem(item)
				return true
			})
		} else {
			ix.ForEachMatch(itemQuery, func(item *model.Item) bool {
				collectItem(item)
				return true
			})
		}
	}
	personCandidates := make([]*model.Person, 0)
	if tvParent.ID == "" && includePeople && (len(includeTypes) == 0 || containsFold(includeTypes, "Person")) {
		collectPerson := func(person *model.Person) {
			if search != "" && !strings.Contains(strings.ToLower(person.Name+" "+person.OriginalName), search) {
				return
			}
			if parent != "" && !s.personInLibrary(ix, person.ID, parent) {
				return
			}
			if personName != "" && !strings.EqualFold(person.Name, personName) {
				return
			}
			personCandidates = append(personCandidates, person)
		}
		if len(idsSet) > 0 {
			for id := range idsSet {
				if person, ok := ix.Person(id); ok {
					p := person
					collectPerson(&p)
				}
			}
		} else if search != "" {
			ix.ForEachPersonSearchCandidate(search, func(person *model.Person) bool {
				collectPerson(person)
				return true
			})
		} else {
			ix.ForEachPerson(func(person *model.Person) bool {
				collectPerson(person)
				return true
			})
		}
	}

	needsUserData := hasPlayedSet || hasFavoriteSet || jellyfinSortUsesUserData(query.Get("SortBy"))
	var userData map[string]model.UserData
	if needsUserData && userID != "" && s.users != nil {
		candidateIDs := make([]string, 0, len(itemCandidates)+len(personCandidates))
		for _, item := range itemCandidates {
			candidateIDs = append(candidateIDs, item.ID)
		}
		for _, person := range personCandidates {
			candidateIDs = append(candidateIDs, person.ID)
		}
		userData, _ = s.users.UserDataByItemIDs(r.Context(), userID, candidateIDs)
	}
	if hasPlayedSet || hasFavoriteSet {
		filtered := itemCandidates[:0]
		for _, item := range itemCandidates {
			data := userData[item.ID]
			if hasPlayedSet && data.Played != isPlayed {
				continue
			}
			if hasFavoriteSet && data.IsFavorite != isFavorite {
				continue
			}
			filtered = append(filtered, item)
		}
		itemCandidates = filtered
	}
	if hasFavoriteSet {
		filtered := personCandidates[:0]
		for _, person := range personCandidates {
			if userData[person.ID].IsFavorite != isFavorite {
				continue
			}
			filtered = append(filtered, person)
		}
		personCandidates = filtered
	}

	entries := make([]jellyfinListEntry, 0, len(itemCandidates)+len(personCandidates))
	for index, item := range itemCandidates {
		entries = append(entries, jellyfinListEntryFromItem(index, item))
	}
	for index, person := range personCandidates {
		entries = append(entries, jellyfinListEntryFromPerson(index, person))
	}
	if tvParent.ID != "" && (query.Get("SortBy") == "" || strings.EqualFold(query.Get("SortBy"), "IndexNumber")) {
		sortJellyfinListEntriesTV(entries, query.Get("SortOrder"))
	} else {
		sortJellyfinListEntries(entries, query.Get("SortBy"), query.Get("SortOrder"), userData)
	}
	start := queryInt(r, "StartIndex", 0)
	limit := queryInt(r, "Limit", 112)
	sortFields := splitCSV(query.Get("SortBy"))
	if len(sortFields) > 0 && strings.EqualFold(sortFields[0], "Random") {
		start = 0
	}
	pageEntries, total := paginate(entries, start, limit)
	canTranscode := s.transcoder != nil && s.transcoder.Status().Capabilities.Available
	page := make([]jellyfinItem, 0, len(pageEntries))
	for _, entry := range pageEntries {
		dto := s.jellyfinListItem(entry, itemCandidates, personCandidates, canTranscode)
		if !enableImages {
			dto.ImageTags, dto.BackdropImageTags, dto.PrimaryImageAspectRatio = nil, nil, 0
		}
		page = append(page, dto)
	}
	if enableUserData && userID != "" {
		if userData == nil {
			pageIDs := make([]string, 0, len(page))
			for _, item := range page {
				pageIDs = append(pageIDs, item.ID)
			}
			if s.users != nil {
				userData, _ = s.users.UserDataByItemIDs(r.Context(), userID, pageIDs)
			}
		}
		attachJellyfinUserData(page, userID, userData)
	}
	if strings.EqualFold(strings.TrimSpace(query.Get("EnableTotalRecordCount")), "false") &&
		strings.EqualFold(strings.TrimSpace(query.Get("SortBy")), "Random") {
		total = 0
	}
	jellyfinWriteJSON(w, http.StatusOK, jellyfinItemPage{Items: page, TotalRecordCount: total, StartIndex: max(0, start)})
}

// jellyfinListEntry 保存排序和分页所需的最小字段，避免为整库候选构建完整 DTO。
type jellyfinListEntry struct {
	id                string
	sortName          string
	sortKey           string
	dateCreated       string
	premiereDate      string
	productionYear    int
	runtimeTicks      int64
	indexNumber       int
	parentIndexNumber int
	itemIndex         int
	personIndex       int
}

func jellyfinListEntryFromItem(index int, item *model.Item) jellyfinListEntry {
	entry := jellyfinListEntry{
		id: item.ID, sortName: item.SortName,
		dateCreated: jellyfinTimestamp(item.DateCreated), premiereDate: item.PremiereDate,
		productionYear: item.ProductionYear, runtimeTicks: item.RuntimeTicks,
		indexNumber: -1, parentIndexNumber: -1, itemIndex: index, personIndex: -1,
	}
	if entry.sortName == "" {
		entry.sortName = item.Name
	}
	switch item.Type {
	case model.TypeSeason:
		entry.indexNumber = jellyfinTVNumber(item.SeasonNumber)
	case model.TypeEpisode:
		entry.indexNumber = jellyfinTVNumber(item.EpisodeNumber)
		entry.parentIndexNumber = jellyfinTVNumber(item.SeasonNumber)
	}
	return entry
}

func jellyfinListEntryFromPerson(index int, person *model.Person) jellyfinListEntry {
	return jellyfinListEntry{
		id: person.ID, sortName: person.Name,
		dateCreated: dateString(person.UpdatedAt),
		indexNumber: -1, parentIndexNumber: -1, itemIndex: -1, personIndex: index,
	}
}

func (s *Server) jellyfinListItem(entry jellyfinListEntry, items []*model.Item,
	people []*model.Person, canTranscode bool,
) jellyfinItem {
	if entry.itemIndex >= 0 && entry.itemIndex < len(items) {
		return s.jellyfinItemWithCapability(*items[entry.itemIndex], "", nil, canTranscode)
	}
	if entry.personIndex >= 0 && entry.personIndex < len(people) {
		return s.jellyfinPersonItem(*people[entry.personIndex], "", nil)
	}
	return jellyfinItem{}
}

func sortJellyfinListEntries(entries []jellyfinListEntry, sortBy, order string, userData map[string]model.UserData) {
	fields := splitCSV(sortBy)
	if len(fields) == 0 {
		fields = []string{"SortName"}
	}
	desc := len(splitCSV(order)) > 0 && strings.EqualFold(splitCSV(order)[0], "Descending")
	primary := fields[0]
	if strings.EqualFold(primary, "Random") {
		sort.Slice(entries, func(i, j int) bool { return entries[i].id < entries[j].id })
		return
	}
	switch strings.ToLower(primary) {
	case "datecreated":
		for i := range entries {
			entries[i].sortKey = entries[i].dateCreated
		}
	case "dateplayed":
		for i := range entries {
			entries[i].sortKey = userData[entries[i].id].LastPlayedDate
		}
	case "premieredate":
		for i := range entries {
			entries[i].sortKey = entries[i].premiereDate
		}
	case "productionyear":
		for i := range entries {
			entries[i].sortKey = fmt.Sprintf("%08d", entries[i].productionYear)
		}
	case "runtime":
		for i := range entries {
			entries[i].sortKey = fmt.Sprintf("%020d", entries[i].runtimeTicks)
		}
	default:
		for i := range entries {
			entries[i].sortKey = strings.ToLower(entries[i].sortName)
		}
	}
	sort.SliceStable(entries, func(i, j int) bool {
		left, right := entries[i].sortKey, entries[j].sortKey
		if left == right {
			if entries[i].sortName != entries[j].sortName {
				return entries[i].sortName < entries[j].sortName
			}
			return entries[i].id < entries[j].id
		}
		if desc {
			return left > right
		}
		return left < right
	})
}

func sortJellyfinListEntriesTV(entries []jellyfinListEntry, order string) {
	descending := strings.EqualFold(order, "Descending")
	sort.SliceStable(entries, func(i, j int) bool {
		left, right := entries[i], entries[j]
		if descending {
			left, right = right, left
		}
		if left.parentIndexNumber != right.parentIndexNumber {
			return left.parentIndexNumber < right.parentIndexNumber
		}
		if left.indexNumber != right.indexNumber {
			return left.indexNumber < right.indexNumber
		}
		if left.sortName != right.sortName {
			return left.sortName < right.sortName
		}
		return left.id < right.id
	})
}

func jellyfinItemQueryTypes(includeTypes []string) []string {
	if len(includeTypes) == 0 || containsFold(includeTypes, "Video") {
		return nil
	}
	types := make([]string, 0, len(includeTypes))
	for _, itemType := range includeTypes {
		if strings.EqualFold(itemType, "Person") {
			continue
		}
		types = append(types, itemType)
	}
	return types
}

func jellyfinSortUsesUserData(sortBy string) bool {
	fields := splitCSV(sortBy)
	return len(fields) > 0 && strings.EqualFold(fields[0], "DatePlayed")
}

func attachJellyfinUserData(items []jellyfinItem, userID string, userData map[string]model.UserData) {
	if userID == "" {
		return
	}
	for position := range items {
		data := jellyfinUserDataFromModel(userData[items[position].ID])
		items[position].UserData = &data
	}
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
	for _, source := range item.Sources {
		for _, stream := range source.Streams {
			if strings.EqualFold(stream.Type, "Subtitle") {
				return true
			}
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
	userData := make(map[string]model.UserData)
	if userID != "" && s.users != nil {
		if data, err := s.users.UserData(r.Context(), userID, id); err == nil {
			userData[id] = data
		}
	}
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
	ancestors := make([]jellyfinItem, 0, 3)
	for _, parentID := range []string{item.SeasonID, item.SeriesID} {
		if parent, found := ix.Item(parentID); found && parent.ID != item.ID {
			ancestors = append(ancestors, s.jellyfinItem(parent, "", nil))
		}
	}
	for _, library := range s.currentLibraries() {
		if library.ID == item.LibraryID {
			ancestors = append(ancestors, s.jellyfinLibraryItem(library))
			break
		}
	}
	jellyfinWriteJSON(w, http.StatusOK, ancestors)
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
	var matched model.Person
	found := false
	ix.ForEachPerson(func(person *model.Person) bool {
		if strings.EqualFold(person.Name, name) || person.ID == name {
			matched = *person
			found = true
			return false
		}
		return true
	})
	if found {
		clone := r.Clone(r.Context())
		clone.SetPathValue("id", matched.ID)
		s.handlePersonImage(w, clone)
		return
	}
	jellyfinError(w, http.StatusNotFound, "person not found")
}
