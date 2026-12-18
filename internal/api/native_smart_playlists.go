package api

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/userstore"
)

const (
	smartPlaylistBodyLimit  = 64 << 10
	smartPlaylistMaxNameLen = 60
	smartPlaylistMaxValues  = 20
	ticksPerMinute          = int64(60 * 10_000_000)
)

var smartPlaylistWriteFields = []string{"user_id", "name", "library_id", "rules"}

type smartPlaylistUpsertPayload struct {
	UserID    string                       `json:"user_id,omitempty"`
	Name      string                       `json:"name"`
	LibraryID string                       `json:"library_id,omitempty"`
	Rules     userstore.SmartPlaylistRules `json:"rules"`
}

// handleSmartPlaylistsList 处理 GET /api/v1/smart-playlists。
//
// 权限：read。列出指定用户的服务端持久化智能片单。
func (s *Server) handleSmartPlaylistsList(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		respondError(w, CodeInternal)
		return
	}
	userID, code := s.nativeReadUserID(r, true)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	items, err := s.users.ListSmartPlaylists(r.Context(), userID)
	if err != nil {
		respondError(w, CodeInternal)
		return
	}
	respondOK(w, map[string]any{
		"user_id": userID,
		"items":   items,
	})
}

// handleSmartPlaylistCreate 处理 POST /api/v1/smart-playlists。
//
// 权限：write Bearer。创建并持久化一条跨端共享的智能片单。
func (s *Server) handleSmartPlaylistCreate(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		respondError(w, CodeInternal)
		return
	}
	payload, code := s.parseSmartPlaylistPayload(w, r, true)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	created, err := s.users.CreateSmartPlaylist(r.Context(), userstore.SmartPlaylist{
		UserID:    payload.UserID,
		Name:      payload.Name,
		LibraryID: payload.LibraryID,
		Rules:     payload.Rules,
	})
	if err != nil {
		respondError(w, CodeInternal)
		return
	}
	respondOK(w, map[string]any{"item": created})
}

// handleSmartPlaylistGet 处理 GET /api/v1/smart-playlists/{id}。
func (s *Server) handleSmartPlaylistGet(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		respondError(w, CodeInternal)
		return
	}
	item, found, err := s.users.GetSmartPlaylist(r.Context(), r.PathValue("id"))
	if err != nil {
		respondError(w, CodeInternal)
		return
	}
	if !found {
		respondError(w, CodeNotFound)
		return
	}
	respondOK(w, map[string]any{"item": item})
}

// handleSmartPlaylistUpdate 处理 PUT /api/v1/smart-playlists/{id}。
func (s *Server) handleSmartPlaylistUpdate(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		respondError(w, CodeInternal)
		return
	}
	payload, code := s.parseSmartPlaylistPayload(w, r, false)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	updated, found, err := s.users.UpdateSmartPlaylist(r.Context(), userstore.SmartPlaylist{
		ID:        r.PathValue("id"),
		Name:      payload.Name,
		LibraryID: payload.LibraryID,
		Rules:     payload.Rules,
	})
	if err != nil {
		respondError(w, CodeInternal)
		return
	}
	if !found {
		respondError(w, CodeNotFound)
		return
	}
	respondOK(w, map[string]any{"item": updated})
}

// handleSmartPlaylistDelete 处理 DELETE /api/v1/smart-playlists/{id}。
func (s *Server) handleSmartPlaylistDelete(w http.ResponseWriter, r *http.Request) {
	if s.users == nil {
		respondError(w, CodeInternal)
		return
	}
	id := r.PathValue("id")
	deleted, err := s.users.DeleteSmartPlaylist(r.Context(), id)
	if err != nil {
		respondError(w, CodeInternal)
		return
	}
	if !deleted {
		respondError(w, CodeNotFound)
		return
	}
	respondOK(w, map[string]any{"id": id, "deleted": true})
}

// handleSmartPlaylistItems 处理 GET /api/v1/smart-playlists/{id}/items。
//
// 权限：read。按智能片单规则实时求值并返回分页影片列表（支持收藏演员与三围/罩杯规则），
// 消除客户端先拉全量演员再拼超长 person_ids 的查询开销。
func (s *Server) handleSmartPlaylistItems(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil || s.users == nil {
		respondError(w, CodeInternal)
		return
	}
	playlist, found, err := s.users.GetSmartPlaylist(r.Context(), r.PathValue("id"))
	if err != nil {
		respondError(w, CodeInternal)
		return
	}
	if !found {
		respondError(w, CodeNotFound)
		return
	}
	query := r.URL.Query()
	userID := strings.TrimSpace(query.Get("user_id"))
	if userID == "" {
		userID = playlist.UserID
	}
	if !s.dashboardUserExists(r, userID) {
		respondError(w, CodeInvalidParam)
		return
	}
	limit, code := nativeClampLimit(query.Get("limit"), 50, 1, 500)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	offset := 0
	if raw := strings.TrimSpace(query.Get("offset")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		if v < 0 {
			respondError(w, CodeOutOfRange)
			return
		}
		offset = v
	}

	sortBy := strings.ToLower(strings.TrimSpace(query.Get("sort")))
	if sortBy == "" {
		sortBy = playlist.Rules.Sort
	}
	if sortBy == "" {
		sortBy = "added"
	}
	if !validSmartPlaylistSort(sortBy) {
		respondError(w, CodeInvalidParam)
		return
	}
	order := strings.ToLower(strings.TrimSpace(query.Get("order")))
	if order == "" {
		order = playlist.Rules.Order
	}
	if order == "" {
		order = "desc"
	}
	if order != "asc" && order != "desc" {
		respondError(w, CodeInvalidParam)
		return
	}

	flags, err := s.users.AllUserData(r.Context(), userID)
	if err != nil {
		respondError(w, CodeInternal)
		return
	}

	rules := playlist.Rules
	libraries := splitCSV(playlist.LibraryID)
	actorIDs := make([]string, 0, len(rules.Actors))
	for _, a := range rules.Actors {
		if id := strings.TrimSpace(a.ID); id != "" {
			actorIDs = append(actorIDs, id)
		}
	}

	var measuredActorIDs map[string]struct{}
	if rules.ActorMeasurements != nil && !rules.ActorMeasurements.IsEmpty() {
		measuredActorIDs = make(map[string]struct{})
		ix.ForEachPerson(func(person *model.Person) bool {
			if matchesMeasurementCriteria(parsePersonMeasurements(person), rules.ActorMeasurements) {
				measuredActorIDs[person.ID] = struct{}{}
			}
			return true
		})
	}

	var minTicks, maxTicks int64
	hasMinRuntime := rules.RuntimeMinutesMin != nil
	if hasMinRuntime {
		minTicks = int64(*rules.RuntimeMinutesMin) * ticksPerMinute
	}
	hasMaxRuntime := rules.RuntimeMinutesMax != nil
	if hasMaxRuntime {
		maxTicks = int64(*rules.RuntimeMinutesMax) * ticksPerMinute
	}

	var orderKey func(*model.Item) string
	switch sortBy {
	case "played":
		orderKey = func(item *model.Item) string {
			parsed, err := time.Parse(time.RFC3339Nano, flags[item.ID].LastPlayedDate)
			if err != nil {
				return "00000000000000000000"
			}
			return strconv.FormatInt(parsed.Unix()+1_000_000_000_000, 10)
		}
	case "popular":
		orderKey = func(item *model.Item) string {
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

	match := func(item *model.Item) bool {
		if rules.YearFrom != nil && item.ProductionYear < *rules.YearFrom {
			return false
		}
		if rules.YearTo != nil && (item.ProductionYear <= 0 || item.ProductionYear > *rules.YearTo) {
			return false
		}
		if rules.MinRating != nil && item.CommunityRating < *rules.MinRating {
			return false
		}
		if hasMinRuntime && item.RuntimeTicks < minTicks {
			return false
		}
		if hasMaxRuntime && (item.RuntimeTicks <= 0 || item.RuntimeTicks > maxTicks) {
			return false
		}
		ud := flags[item.ID]
		if rules.Played != nil && ud.Played != *rules.Played {
			return false
		}
		if rules.FavoritesOnly && !ud.IsFavorite {
			return false
		}
		if len(actorIDs) > 0 && !nativePersonMatches(item.People, actorIDs, nil, "") {
			return false
		}
		if rules.FavoriteActorsOnly && !nativeHasFavoriteActor(item.People, flags) {
			return false
		}
		if measuredActorIDs != nil {
			matched := false
			for _, credit := range item.People {
				if !strings.EqualFold(strings.TrimSpace(credit.Type), model.RoleActor) {
					continue
				}
				if _, ok := measuredActorIDs[credit.PersonID]; ok {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		}
		return true
	}

	page, err := ix.Items(index.Query{
		LibraryIDs: libraries,
		Type:       model.TypeMovie,
		Genres:     rules.Genres,
		Tags:       rules.Tags,
		Studios:    rules.Studios,
		Sort:       sortBy,
		Order:      order,
		Limit:      limit,
		Offset:     offset,
		Match:      match,
		OrderKey:   orderKey,
		WithTotal:  true,
	})
	if err != nil {
		respondError(w, CodeInternal)
		return
	}
	views := viewItems(page.Items)
	for i := range views {
		canDelete := s.nativeCanDelete(r, views[i].Item)
		views[i].CanDelete = &canDelete
		views[i].UserData = nativeUserDataOrDefault(flags, userID, views[i].ID)
	}
	respondOK(w, map[string]any{
		"playlist": playlist,
		"items":    views,
		"total":    page.Total,
		"offset":   offset,
		"limit":    limit,
	})
}

func (s *Server) parseSmartPlaylistPayload(w http.ResponseWriter, r *http.Request, resolveUser bool) (smartPlaylistUpsertPayload, int) {
	var payload smartPlaylistUpsertPayload
	raw, code := nativeReadJSONObject(w, r, smartPlaylistBodyLimit)
	if code != CodeOK {
		return payload, code
	}
	if nativeRejectUnknownFields(raw, smartPlaylistWriteFields...) {
		return payload, CodeInvalidBody
	}
	encoded, _ := json.Marshal(raw)
	if err := json.Unmarshal(encoded, &payload); err != nil {
		return payload, CodeInvalidParam
	}
	payload.Name = strings.TrimSpace(payload.Name)
	nameLen := utf8.RuneCountInString(payload.Name)
	if nameLen < 1 || nameLen > smartPlaylistMaxNameLen {
		return payload, CodeInvalidParam
	}
	if resolveUser {
		userID := strings.TrimSpace(payload.UserID)
		if userID == "" {
			userID = userstore.DefaultUserID
		}
		if !s.dashboardUserExists(r, userID) {
			return payload, CodeInvalidParam
		}
		payload.UserID = userID
	}
	libraries, _, libCode := s.parseValidatedLibraries(payload.LibraryID)
	if libCode != CodeOK {
		return payload, libCode
	}
	payload.LibraryID = strings.Join(libraries, ",")

	validatedRules, rCode := validateSmartPlaylistRules(payload.Rules)
	if rCode != CodeOK {
		return payload, rCode
	}
	payload.Rules = validatedRules
	return payload, CodeOK
}

func validateSmartPlaylistRules(rules userstore.SmartPlaylistRules) (userstore.SmartPlaylistRules, int) {
	if rules.YearFrom != nil && (*rules.YearFrom < 1800 || *rules.YearFrom > 2100) {
		return rules, CodeOutOfRange
	}
	if rules.YearTo != nil && (*rules.YearTo < 1800 || *rules.YearTo > 2100) {
		return rules, CodeOutOfRange
	}
	if rules.YearFrom != nil && rules.YearTo != nil && *rules.YearFrom > *rules.YearTo {
		return rules, CodeOutOfRange
	}
	if rules.MinRating != nil && (math.IsNaN(*rules.MinRating) || math.IsInf(*rules.MinRating, 0) || *rules.MinRating < 0 || *rules.MinRating > 10) {
		return rules, CodeOutOfRange
	}
	if rules.RuntimeMinutesMin != nil && (*rules.RuntimeMinutesMin < 0 || *rules.RuntimeMinutesMin > 600) {
		return rules, CodeOutOfRange
	}
	if rules.RuntimeMinutesMax != nil && (*rules.RuntimeMinutesMax < 0 || *rules.RuntimeMinutesMax > 600) {
		return rules, CodeOutOfRange
	}
	if rules.RuntimeMinutesMin != nil && rules.RuntimeMinutesMax != nil && *rules.RuntimeMinutesMin > *rules.RuntimeMinutesMax {
		return rules, CodeOutOfRange
	}

	var ok bool
	if rules.Genres, ok = normalizeSmartPlaylistValues(rules.Genres); !ok {
		return rules, CodeOutOfRange
	}
	if rules.Tags, ok = normalizeSmartPlaylistValues(rules.Tags); !ok {
		return rules, CodeOutOfRange
	}
	if rules.Studios, ok = normalizeSmartPlaylistValues(rules.Studios); !ok {
		return rules, CodeOutOfRange
	}
	if len(rules.Actors) > smartPlaylistMaxValues {
		return rules, CodeOutOfRange
	}
	seenActors := make(map[string]struct{}, len(rules.Actors))
	cleanActors := make([]userstore.SmartPlaylistActor, 0, len(rules.Actors))
	for _, actor := range rules.Actors {
		id := strings.TrimSpace(actor.ID)
		if id == "" {
			return rules, CodeInvalidParam
		}
		key := strings.ToLower(id)
		if _, dup := seenActors[key]; dup {
			continue
		}
		seenActors[key] = struct{}{}
		cleanActors = append(cleanActors, userstore.SmartPlaylistActor{
			ID:   id,
			Name: strings.TrimSpace(actor.Name),
		})
	}
	rules.Actors = cleanActors

	if rules.ActorMeasurements != nil {
		validated, mCode := validateMeasurementCriteria(rules.ActorMeasurements)
		if mCode != CodeOK {
			return rules, mCode
		}
		rules.ActorMeasurements = validated
	}

	rules.Sort = strings.ToLower(strings.TrimSpace(rules.Sort))
	if rules.Sort != "" && !validSmartPlaylistSort(rules.Sort) {
		return rules, CodeInvalidParam
	}
	rules.Order = strings.ToLower(strings.TrimSpace(rules.Order))
	if rules.Order != "" && rules.Order != "asc" && rules.Order != "desc" {
		return rules, CodeInvalidParam
	}
	return rules, CodeOK
}

func normalizeSmartPlaylistValues(values []string) ([]string, bool) {
	seen := make(map[string]struct{}, len(values))
	out := make([]string, 0, len(values))
	for _, raw := range values {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		if strings.Contains(v, "|") || utf8.RuneCountInString(v) > 100 {
			return nil, false
		}
		key := strings.ToLower(v)
		if _, dup := seen[key]; dup {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, v)
	}
	if len(out) > smartPlaylistMaxValues {
		return nil, false
	}
	return out, true
}

func validSmartPlaylistSort(sortBy string) bool {
	switch sortBy {
	case "name", "added", "year", "rating", "runtime", "index", "premiere", "random", "played", "popular":
		return true
	default:
		return false
	}
}
