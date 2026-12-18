package api

import (
	"net/http"
	"net/url"
	"sort"
	"strings"

	"vfast/internal/index"
	"vfast/internal/model"
)

const (
	defaultSearchLimit = 20
	maxSearchLimit     = 100
)

type searchPersonView struct {
	model.Person
	MovieCount int             `json:"movie_count"`
	HasImage   bool            `json:"has_image"`
	UserData   *model.UserData `json:"user_data,omitempty"`
}

type nativeSearchResponse struct {
	Query       string             `json:"query"`
	LibraryIDs  []string           `json:"library_ids,omitempty"`
	Items       []itemView         `json:"items"`
	TotalItems  int                `json:"total_items"`
	People      []searchPersonView `json:"people"`
	TotalPeople int                `json:"total_people"`
}

// handleSearch 处理 GET /api/v1/search。
//
// 权限：read。跨可见媒体库一次检索影片与人物，按匹配度（精确 > 前缀 > 名称包含 > 元数据包含）
// 排序返回，并附带人物在所选库范围内的影片计数，消除客户端 N×M 核对请求。
func (s *Server) handleSearch(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	query := r.URL.Query()
	term := strings.TrimSpace(query.Get("q"))
	if term == "" {
		respondError(w, CodeInvalidParam)
		return
	}
	libraries, _, libCode := s.parseValidatedLibraries(query.Get("library"))
	if libCode != CodeOK {
		respondError(w, libCode)
		return
	}
	itemType := strings.TrimSpace(query.Get("type"))
	if !validItemType(itemType) {
		respondError(w, CodeInvalidParam)
		return
	}
	personTypes := splitCSV(query.Get("person_type"))

	itemLimit, code := parseSearchLimit(query, "item_limit", "movie_limit", defaultSearchLimit)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	personLimit, code := parseSearchLimit(query, "person_limit", "actor_limit", defaultSearchLimit)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	userID, code := s.nativeReadUserID(r, false)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	var flags map[string]model.UserData
	if userID != "" {
		var err error
		flags, err = s.users.AllUserData(r.Context(), userID)
		if err != nil {
			respondError(w, CodeInternal)
			return
		}
	}

	termLower := strings.ToLower(term)

	// 1. 检索条目并顺带统计所选范围内每个人物的出演影片数。
	type rankedItem struct {
		item model.Item
		rank int
	}
	matchedItems := make([]rankedItem, 0)
	personMovieCounts := make(map[string]int)
	personInScope := make(map[string]struct{})
	scopedPeople := len(libraries) > 0 || itemType != "" || len(personTypes) > 0

	ix.ForEachMatch(index.Query{
		LibraryIDs: libraries,
		Type:       itemType,
	}, func(item *model.Item) bool {
		seenPeople := make(map[string]struct{}, len(item.People))
		for _, credit := range item.People {
			if credit.PersonID == "" {
				continue
			}
			if len(personTypes) > 0 && !nativeContainsFold(personTypes, credit.Type) {
				continue
			}
			if _, dup := seenPeople[credit.PersonID]; dup {
				continue
			}
			seenPeople[credit.PersonID] = struct{}{}
			personInScope[credit.PersonID] = struct{}{}
			if item.Type == model.TypeMovie {
				personMovieCounts[credit.PersonID]++
			}
		}
		if itemLimit > 0 {
			if rank, ok := rankItemSearchMatch(item, termLower); ok {
				matchedItems = append(matchedItems, rankedItem{item: *item, rank: rank})
			}
		}
		return true
	})

	sort.SliceStable(matchedItems, func(i, j int) bool {
		if matchedItems[i].rank != matchedItems[j].rank {
			return matchedItems[i].rank < matchedItems[j].rank
		}
		if matchedItems[i].item.ProductionYear != matchedItems[j].item.ProductionYear {
			return matchedItems[i].item.ProductionYear > matchedItems[j].item.ProductionYear
		}
		if matchedItems[i].item.DateCreated != matchedItems[j].item.DateCreated {
			return matchedItems[i].item.DateCreated > matchedItems[j].item.DateCreated
		}
		li := strings.ToLower(matchedItems[i].item.Name)
		lj := strings.ToLower(matchedItems[j].item.Name)
		if li != lj {
			return li < lj
		}
		return matchedItems[i].item.ID < matchedItems[j].item.ID
	})

	totalItems := len(matchedItems)
	itemsOut := make([]itemView, 0, min(totalItems, itemLimit))
	for i := 0; i < totalItems && i < itemLimit; i++ {
		view := viewItem(matchedItems[i].item)
		canDelete := s.nativeCanDelete(r, view.Item)
		view.CanDelete = &canDelete
		if userID != "" {
			view.UserData = nativeUserDataOrDefault(flags, userID, view.ID)
		}
		itemsOut = append(itemsOut, view)
	}

	// 2. 检索人物。
	type rankedPerson struct {
		person     model.Person
		rank       int
		movieCount int
	}
	matchedPeople := make([]rankedPerson, 0)
	if personLimit > 0 {
		ix.ForEachPerson(func(person *model.Person) bool {
			if scopedPeople {
				if _, ok := personInScope[person.ID]; !ok {
					return true
				}
			}
			if rank, ok := rankPersonSearchMatch(person, termLower); ok {
				matchedPeople = append(matchedPeople, rankedPerson{
					person:     *person,
					rank:       rank,
					movieCount: personMovieCounts[person.ID],
				})
			}
			return true
		})
	}

	sort.SliceStable(matchedPeople, func(i, j int) bool {
		if matchedPeople[i].rank != matchedPeople[j].rank {
			return matchedPeople[i].rank < matchedPeople[j].rank
		}
		if matchedPeople[i].movieCount != matchedPeople[j].movieCount {
			return matchedPeople[i].movieCount > matchedPeople[j].movieCount
		}
		li := strings.ToLower(matchedPeople[i].person.Name)
		lj := strings.ToLower(matchedPeople[j].person.Name)
		if li != lj {
			return li < lj
		}
		return matchedPeople[i].person.ID < matchedPeople[j].person.ID
	})

	totalPeople := len(matchedPeople)
	peopleOut := make([]searchPersonView, 0, min(totalPeople, personLimit))
	for i := 0; i < totalPeople && i < personLimit; i++ {
		entry := matchedPeople[i]
		view := searchPersonView{
			Person:     entry.person,
			MovieCount: entry.movieCount,
			HasImage:   strings.TrimSpace(entry.person.ImagePath) != "",
		}
		if userID != "" {
			view.UserData = nativeUserDataOrDefault(flags, userID, entry.person.ID)
		}
		peopleOut = append(peopleOut, view)
	}

	respondOK(w, nativeSearchResponse{
		Query:       term,
		LibraryIDs:  libraries,
		Items:       itemsOut,
		TotalItems:  totalItems,
		People:      peopleOut,
		TotalPeople: totalPeople,
	})
}

func parseSearchLimit(query url.Values, primary, alias string, fallback int) (int, int) {
	raw := strings.TrimSpace(query.Get(primary))
	if raw == "" {
		raw = strings.TrimSpace(query.Get(alias))
	}
	return nativeClampLimit(raw, fallback, 0, maxSearchLimit)
}

func rankItemSearchMatch(item *model.Item, termLower string) (int, bool) {
	best := 4
	checkPrimary := func(value string) {
		lower := strings.ToLower(strings.TrimSpace(value))
		if lower == "" {
			return
		}
		if lower == termLower {
			best = min(best, 0)
		} else if strings.HasPrefix(lower, termLower) {
			best = min(best, 1)
		} else if strings.Contains(lower, termLower) {
			best = min(best, 2)
		}
	}
	checkPrimary(item.Name)
	checkPrimary(item.OriginalTitle)
	checkPrimary(item.SortName)
	for _, value := range item.ProviderIDs {
		if strings.EqualFold(strings.TrimSpace(value), termLower) {
			best = 0
			break
		}
	}
	if best < 4 {
		return best, true
	}
	if strings.Contains(strings.ToLower(item.Overview), termLower) ||
		strings.Contains(strings.ToLower(item.Series), termLower) ||
		strings.Contains(strings.ToLower(item.Path), termLower) {
		return 3, true
	}
	for _, list := range [][]string{item.Genres, item.Tags, item.Studios} {
		for _, value := range list {
			if strings.Contains(strings.ToLower(value), termLower) {
				return 3, true
			}
		}
	}
	for _, credit := range item.People {
		if strings.Contains(strings.ToLower(credit.Name), termLower) {
			return 3, true
		}
	}
	return 0, false
}

func rankPersonSearchMatch(person *model.Person, termLower string) (int, bool) {
	best := 4
	for _, field := range []string{person.Name, person.OriginalName} {
		lower := strings.ToLower(strings.TrimSpace(field))
		if lower == "" {
			continue
		}
		if lower == termLower {
			best = min(best, 0)
		} else if strings.HasPrefix(lower, termLower) {
			best = min(best, 1)
		} else if strings.Contains(lower, termLower) {
			best = min(best, 2)
		}
	}
	if best < 4 {
		return best, true
	}
	if strings.Contains(strings.ToLower(person.Overview), termLower) {
		return 3, true
	}
	for _, tag := range person.Tags {
		if strings.Contains(strings.ToLower(tag), termLower) {
			return 3, true
		}
	}
	return 0, false
}
