package api

import (
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"vfast/internal/model"
	"vfast/internal/userstore"
)

func nativeOffset(query url.Values) (int, int) {
	if !query.Has("offset") {
		return 0, CodeOK
	}
	if query.Get("cursor") != "" {
		return 0, CodePaginationConflict
	}
	offset, err := strconv.Atoi(query.Get("offset"))
	if err != nil {
		return 0, CodeInvalidParam
	}
	if offset < 0 {
		return 0, CodeOutOfRange
	}
	return offset, CodeOK
}

func nativeOptionalQueryBool(query url.Values, key string) (*bool, int) {
	switch query.Get(key) {
	case "true":
		value := true
		return &value, CodeOK
	case "false":
		value := false
		return &value, CodeOK
	default:
		if query.Has(key) {
			return nil, CodeInvalidParam
		}
		return nil, CodeOK
	}
}

func (s *Server) nativeReadUserID(r *http.Request, useDefault bool) (string, int) {
	userID := strings.TrimSpace(r.URL.Query().Get("user_id"))
	if userID == "" {
		if !useDefault {
			return "", CodeOK
		}
		userID = userstore.DefaultUserID
	}
	if s.users == nil {
		return "", CodeInternal
	}
	if !s.dashboardUserExists(r, userID) {
		return "", CodeInvalidParam
	}
	return userID, CodeOK
}

func nativeUserDataOrDefault(data map[string]model.UserData, userID, id string) *model.UserData {
	value, exists := data[id]
	if !exists {
		value = model.UserData{UserID: userID, ItemID: id}
	}
	return &value
}

type nativeItemSelection struct {
	userID   string
	match    func(*model.Item) bool
	orderKey func(*model.Item) string
}

func (s *Server) nativeItemFilters(r *http.Request) (nativeItemSelection, int) {
	var selection nativeItemSelection
	query := r.URL.Query()
	parentID := strings.TrimSpace(query.Get("parent_id"))
	personIDs := splitCSV(query.Get("person_ids"))
	personTypes := splitCSV(query.Get("person_type"))
	personName := strings.TrimSpace(query.Get("person_name"))
	minRating, maxRating := float64(0), math.MaxFloat64
	minRuntime, maxRuntime := int64(0), int64(math.MaxInt64)
	hasRating := query.Has("min_rating") || query.Has("max_rating")
	hasRuntime := query.Has("min_runtime_ticks") || query.Has("max_runtime_ticks")
	for key, target := range map[string]*float64{"min_rating": &minRating, "max_rating": &maxRating} {
		if query.Has(key) {
			value, err := strconv.ParseFloat(query.Get(key), 64)
			if err != nil || math.IsNaN(value) || math.IsInf(value, 0) {
				return selection, CodeInvalidParam
			}
			*target = value
		}
	}
	for key, target := range map[string]*int64{"min_runtime_ticks": &minRuntime, "max_runtime_ticks": &maxRuntime} {
		if query.Has(key) {
			value, err := strconv.ParseInt(query.Get(key), 10, 64)
			if err != nil {
				return selection, CodeInvalidParam
			}
			*target = value
		}
	}
	if minRating < 0 || minRating > maxRating || minRuntime < 0 || minRuntime > maxRuntime {
		return selection, CodeOutOfRange
	}
	favorite, code := nativeOptionalQueryBool(query, "favorite")
	if code != CodeOK {
		return selection, code
	}
	played, code := nativeOptionalQueryBool(query, "played")
	if code != CodeOK {
		return selection, code
	}
	overview, code := nativeOptionalQueryBool(query, "has_overview")
	if code != CodeOK {
		return selection, code
	}
	subtitles, code := nativeOptionalQueryBool(query, "has_subtitles")
	if code != CodeOK {
		return selection, code
	}
	favoriteActorsOnly, code := nativeOptionalQueryBool(query, "favorite_actors_only")
	if code != CodeOK {
		return selection, code
	}
	userID, code := s.nativeReadUserID(r, false)
	if code != CodeOK {
		return selection, code
	}
	selection.userID = userID
	sortMode := strings.ToLower(strings.TrimSpace(query.Get("sort")))
	needsUserSort := sortMode == "played" || sortMode == "popular"
	needFavoriteActors := favoriteActorsOnly != nil && *favoriteActorsOnly
	if (needsUserSort || needFavoriteActors) && userID == "" {
		return selection, CodeInvalidParam
	}
	var flags map[string]model.UserData
	if favorite != nil || played != nil || needsUserSort || needFavoriteActors {
		if userID == "" {
			return selection, CodeInvalidParam
		}
		var err error
		flags, err = s.users.UserFlags(r.Context(), userID)
		if err != nil {
			return selection, CodeInternal
		}
	}
	switch sortMode {
	case "played":
		selection.orderKey = func(item *model.Item) string {
			parsed, err := time.Parse(time.RFC3339Nano, flags[item.ID].LastPlayedDate)
			if err != nil {
				return "00000000000000000000"
			}
			return strconv.FormatInt(parsed.Unix()+1_000_000_000_000, 10)
		}
	case "popular":
		selection.orderKey = func(item *model.Item) string {
			data := flags[item.ID]
			fav := 0
			if data.IsFavorite {
				fav = 1
			}
			plays := max(0, data.PlayCount)
			dateKey := "0000-00-00"
			if parsed, ok := parseStaleTime(item.PremiereDate); ok {
				dateKey = parsed.Format("2006-01-02")
			}
			title := strings.ToLower(strings.TrimSpace(item.SortName))
			if title == "" {
				title = strings.ToLower(strings.TrimSpace(item.Name))
			}
			return fmt.Sprintf("%d|%010d|%s|%s", fav, plays, dateKey, title)
		}
	}
	if parentID != "" || hasRating || hasRuntime || favorite != nil || played != nil || overview != nil || subtitles != nil || needFavoriteActors || len(personIDs) > 0 || len(personTypes) > 0 || personName != "" {
		selection.match = func(item *model.Item) bool {
			data := flags[item.ID]
			return (parentID == "" || item.Type == model.TypeSeason && item.SeriesID == parentID ||
				item.Type == model.TypeEpisode && item.SeasonID == parentID) &&
				nativePersonMatches(item.People, personIDs, personTypes, personName) &&
				(!needFavoriteActors || nativeHasFavoriteActor(item.People, flags)) &&
				(!hasRating || item.CommunityRating >= minRating && item.CommunityRating <= maxRating) &&
				(!hasRuntime || item.RuntimeTicks >= minRuntime && item.RuntimeTicks <= maxRuntime) &&
				(favorite == nil || *favorite == data.IsFavorite) &&
				(played == nil || *played == data.Played) &&
				(overview == nil || *overview == (strings.TrimSpace(item.Overview) != "")) &&
				(subtitles == nil || *subtitles == hasLocalSubtitle(*item))
		}
	}
	return selection, CodeOK
}

func nativePersonMatches(people []model.ItemPerson, ids, types []string, name string) bool {
	if len(ids) == 0 && len(types) == 0 && name == "" {
		return true
	}
	// person_ids and person_name are actor-oriented filters. Callers that want
	// directors or writers must opt in with person_type.
	if len(types) == 0 && (len(ids) > 0 || name != "") {
		types = []string{model.RoleActor}
	}
	for _, person := range people {
		if (len(ids) == 0 || nativeContainsFold(ids, person.PersonID)) &&
			(len(types) == 0 || nativeContainsFold(types, person.Type)) &&
			(name == "" || strings.EqualFold(person.Name, name)) {
			return true
		}
	}
	return false
}

func nativeHasFavoriteActor(people []model.ItemPerson, flags map[string]model.UserData) bool {
	for _, credit := range people {
		if !strings.EqualFold(strings.TrimSpace(credit.Type), model.RoleActor) {
			continue
		}
		if credit.PersonID != "" && flags[credit.PersonID].IsFavorite {
			return true
		}
	}
	return false
}

func nativeContainsFold(values []string, target string) bool {
	for _, value := range values {
		if strings.EqualFold(value, target) {
			return true
		}
	}
	return false
}

func (s *Server) handleNativeItemUserData(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	id := r.PathValue("id")
	if _, ok := ix.Item(id); !ok {
		if _, person := ix.Person(id); !person {
			respondError(w, CodeNotFound)
			return
		}
	}
	userID, code := s.nativeReadUserID(r, true)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	data, err := s.users.UserData(r.Context(), userID, id)
	if err != nil {
		respondError(w, CodeInternal)
		return
	}
	respondOK(w, data)
}
