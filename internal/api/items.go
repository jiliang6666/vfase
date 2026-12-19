package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"vfast/internal/catalog"
	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/userstore"
)

const (
	relatedLimitMaximum     = 200
	changesRawCacheMaxBytes = 4 << 20
)

// itemView 在条目上附加元数据完整度信息。
type itemView struct {
	model.Item
	UserData  *model.UserData `json:"user_data,omitempty"`
	CanDelete *bool           `json:"can_delete,omitempty"`
	// MissingFields 是影响刮削完整度的缺失字段列表。
	MissingFields []string `json:"missing_fields,omitempty"`
	// MetadataStatus 为 complete 或 incomplete。
	MetadataStatus string `json:"metadata_status"`
}

// viewItem 在条目上附加缺失字段与元数据完整度。
func viewItem(item model.Item) itemView {
	missing := model.MissingFields(item)
	status := "complete"
	if len(missing) > 0 {
		status = "incomplete"
	}
	return itemView{Item: item, MissingFields: missing, MetadataStatus: status}
}

// viewItems 批量转换条目视图，保持输入顺序。
func viewItems(items []model.Item) []itemView {
	out := make([]itemView, 0, len(items))
	for _, item := range items {
		out = append(out, viewItem(item))
	}
	return out
}

// handleItems 处理 GET /api/v1/items。
//
// 权限：read。支持 library/type/year/genre/tag/studio/person|person_id/q 过滤，
// sort=name|added|year，order=asc|desc，以及 limit/cursor/with_total。
// 多值参数用逗号分隔；维度内取并集，维度间取交集。
// 参数非法返回 1001，年份越界返回 1002，游标无效返回 1006，索引未建立返回 1900。
func (s *Server) handleItems(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	query := r.URL.Query()
	personID := query.Get("person")
	if personID == "" {
		personID = query.Get("person_id")
	}
	limit := 0
	if raw := query.Get("limit"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		limit = value
	}
	if !validItemType(query.Get("type")) {
		respondError(w, CodeInvalidParam)
		return
	}
	years, yearCode := parseYears(query.Get("year"))
	if yearCode != 0 {
		respondError(w, yearCode)
		return
	}
	offset, code := nativeOffset(query)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	filters, code := s.nativeItemFilters(r)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	cursorParam := query.Get("cursor")
	if cursorParam == "" && s.checkReadETag(w, r, ix, filters.userID != "", filters.userID) {
		return
	}
	withTotal := query.Has("offset") || query.Get("with_total") == "true"
	page, err := ix.Items(index.Query{
		IDs:        splitCSV(query.Get("ids")),
		LibraryIDs: splitCSV(query.Get("library")),
		Type:       query.Get("type"),
		Years:      years,
		Genres:     splitCSV(query.Get("genre")),
		Tags:       splitCSV(query.Get("tag")),
		Studios:    splitCSV(query.Get("studio")),
		PersonID:   personID,
		Query:      query.Get("q"),
		Sort:       query.Get("sort"),
		Order:      query.Get("order"),
		Limit:      limit,
		Cursor:     cursorParam,
		Offset:     offset,
		Match:      filters.match,
		OrderKey:   filters.orderKey,
		WithTotal:  withTotal,
	})
	if errors.Is(err, index.ErrInvalidCursor) {
		respondError(w, CodeInvalidCursor)
		return
	}
	if err != nil {
		respondError(w, CodeInternal)
		return
	}
	if cursorParam != "" && s.checkReadETag(w, r, ix, filters.userID != "", filters.userID) {
		return
	}
	items := viewItems(page.Items)
	for position := range items {
		canDelete := s.nativeCanDelete(r, items[position].Item)
		items[position].CanDelete = &canDelete
	}
	if filters.userID != "" && len(items) > 0 {
		ids := make([]string, len(items))
		for position, item := range items {
			ids[position] = item.ID
		}
		data, err := s.users.UserDataByItemIDs(r.Context(), filters.userID, ids)
		if err != nil {
			respondError(w, CodeInternal)
			return
		}
		for position, id := range ids {
			items[position].UserData = nativeUserDataOrDefault(data, filters.userID, id)
		}
	}
	response := struct {
		Items      []itemView `json:"items"`
		NextCursor string     `json:"next_cursor,omitempty"`
		Total      *int       `json:"total,omitempty"`
	}{Items: items, NextCursor: page.NextCursor}
	if withTotal {
		response.Total = &page.Total
	}
	if query.Has("offset") {
		response.NextCursor = ""
	}
	respondOK(w, response)
}

// handleItem 处理 GET /api/v1/items/{id}。
//
// 权限：read。返回带 metadata_status 的条目详情；不存在返回 1200。
func (s *Server) handleItem(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	item, ok := ix.Item(r.PathValue("id"))
	if !ok {
		respondError(w, CodeNotFound)
		return
	}
	view := viewItem(item)
	userID, code := s.nativeReadUserID(r, false)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	if userID != "" {
		data, err := s.users.UserData(r.Context(), userID, item.ID)
		if err != nil {
			respondError(w, CodeInternal)
			return
		}
		view.UserData = &data
	}
	if r.URL.Query().Get("view") == "playback_state" {
		respondOK(w, struct {
			ID           string          `json:"id"`
			Name         string          `json:"name"`
			Type         string          `json:"type"`
			LibraryID    string          `json:"library_id"`
			RuntimeTicks int64           `json:"runtime_ticks"`
			UserData     *model.UserData `json:"user_data,omitempty"`
		}{item.ID, item.Name, item.Type, item.LibraryID, item.RuntimeTicks, view.UserData})
		return
	}
	if r.URL.Query().Get("view") != "" {
		respondError(w, CodeInvalidParam)
		return
	}
	canDelete := s.nativeCanDelete(r, item)
	view.CanDelete = &canDelete
	respondOK(w, view)
}

// handleItemRelated 处理 GET /api/v1/items/{id}/related。
//
// 权限：read。返回条目、演职人员、相似条目与相似人物；limit 默认 20。
// 条目不存在返回 1200，limit 非法返回 1001。
func (s *Server) handleItemRelated(w http.ResponseWriter, r *http.Request) {
	markDeprecated(w, "/api/v1/items/{id}/similar")
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	limit, code := parseRelatedLimit(r.URL.Query().Get("limit"), 20)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	related := ix.WithSimilarityWeights(s.currentSettings().Similarity).Related(r.PathValue("id"), limit)
	if related.Item.ID == "" {
		respondError(w, CodeNotFound)
		return
	}
	respondOK(w, map[string]interface{}{
		"item":           viewItem(related.Item),
		"cast":           related.People,
		"similar_items":  viewItems(related.SimilarItems),
		"similar_people": related.SimilarPeople,
	})
}

type personStats struct {
	LibraryIDs          []string `json:"library_ids,omitempty"`
	MovieCount          int      `json:"movie_count"`
	TotalItemCount      int      `json:"total_item_count"`
	PlayedMovieCount    int      `json:"played_movie_count"`
	FavoriteMovieCount  int      `json:"favorite_movie_count"`
	PlayCount           int      `json:"play_count"`
	WatchedMilliseconds int64    `json:"watched_milliseconds"`
	AverageRating       float64  `json:"average_rating,omitempty"`
	LastPlayedDate      string   `json:"last_played_date,omitempty"`
}

type personView struct {
	model.Person
	UserData   *model.UserData `json:"user_data,omitempty"`
	Stats      *personStats    `json:"stats,omitempty"`
	MovieCount *int            `json:"movie_count,omitempty"`
	MatchTier  *int            `json:"match_tier,omitempty"`
}

// handlePeople 处理 GET /api/v1/people。
//
// 权限：read。支持 q/library/person_type/genre/tag/year/favorite/match_mode 及三围/罩杯过滤，
// 默认使用 limit/cursor 分页；match_mode=fuzzy 支持简繁/假名归一化与一处编辑距离分层排序。
// 参数非法返回 1001，越界返回 1002，游标无效返回 1006。
func (s *Server) handlePeople(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	query := r.URL.Query()
	limit := 0
	if raw := query.Get("limit"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		limit = value
	}
	matchMode := strings.ToLower(strings.TrimSpace(query.Get("match_mode")))
	if matchMode != "" && matchMode != "contains" && matchMode != "fuzzy" {
		respondError(w, CodeInvalidParam)
		return
	}
	measurements, mCode := parseMeasurementQueryParams(query)
	if mCode != CodeOK {
		respondError(w, mCode)
		return
	}
	personTypes := splitCSV(query.Get("person_type"))
	libraries := splitCSV(query.Get("library"))
	genres := splitCSV(query.Get("genre"))
	tags := splitCSV(query.Get("tag"))
	years, yearCode := parseYears(query.Get("year"))
	if yearCode != 0 {
		respondError(w, yearCode)
		return
	}
	favorite, code := nativeOptionalQueryBool(query, "favorite")
	if code != CodeOK {
		respondError(w, code)
		return
	}
	userID, code := s.nativeReadUserID(r, false)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	if favorite != nil && userID == "" {
		respondError(w, CodeInvalidParam)
		return
	}
	var flags map[string]model.UserData
	if userID != "" {
		var err error
		flags, err = s.users.UserFlags(r.Context(), userID)
		if err != nil {
			respondError(w, CodeInternal)
			return
		}
	}
	if query.Get("cursor") == "" && s.checkReadETag(w, r, ix, userID != "", userID) {
		return
	}
	var allowedByItems map[string]struct{}
	var movieCounts map[string]int
	needItemScan := len(genres) > 0 || len(tags) > 0 || len(years) > 0 || matchMode == "fuzzy"
	if needItemScan {
		if len(genres) > 0 || len(tags) > 0 || len(years) > 0 || len(libraries) > 0 {
			allowedByItems = make(map[string]struct{})
		}
		if matchMode == "fuzzy" {
			movieCounts = make(map[string]int)
		}
		ix.ForEachMatch(index.Query{
			LibraryIDs: libraries,
			Genres:     genres,
			Tags:       tags,
			Years:      years,
		}, func(item *model.Item) bool {
			seen := make(map[string]struct{}, len(item.People))
			for _, credit := range item.People {
				if credit.PersonID == "" {
					continue
				}
				if len(personTypes) > 0 && !nativeContainsFold(personTypes, credit.Type) {
					continue
				}
				if _, dup := seen[credit.PersonID]; dup {
					continue
				}
				seen[credit.PersonID] = struct{}{}
				if allowedByItems != nil {
					allowedByItems[credit.PersonID] = struct{}{}
				}
				if movieCounts != nil && item.Type == model.TypeMovie {
					movieCounts[credit.PersonID]++
				}
			}
			return true
		})
	}
	baseMatch := func(person *model.Person) bool {
		if len(personTypes) > 0 && !ix.PersonHasType(person.ID, personTypes...) {
			return false
		}
		if allowedByItems != nil {
			if _, ok := allowedByItems[person.ID]; !ok {
				return false
			}
		}
		if favorite != nil && flags[person.ID].IsFavorite != *favorite {
			return false
		}
		if measurements != nil && !matchesMeasurementCriteria(parsePersonMeasurements(person), measurements) {
			return false
		}
		return true
	}

	if matchMode == "fuzzy" {
		term := strings.TrimSpace(query.Get("q"))
		offset, offCode := nativeOffset(query)
		if offCode != CodeOK {
			respondError(w, offCode)
			return
		}
		if limit <= 0 {
			limit = 50
		} else if limit > 500 {
			limit = 500
		}
		type fuzzyEntry struct {
			person     model.Person
			tier       int
			dist       int
			movieCount int
		}
		matched := make([]fuzzyEntry, 0)
		ix.ForEachPerson(func(person *model.Person) bool {
			if !baseMatch(person) {
				return true
			}
			tier, dist := 0, 0
			if term != "" {
				var ok bool
				tier, dist, ok = bestFuzzyPersonMatch(term, person)
				if !ok {
					return true
				}
			}
			matched = append(matched, fuzzyEntry{
				person:     *person,
				tier:       tier,
				dist:       dist,
				movieCount: movieCounts[person.ID],
			})
			return true
		})
		sort.SliceStable(matched, func(i, j int) bool {
			if matched[i].tier != matched[j].tier {
				return matched[i].tier < matched[j].tier
			}
			if matched[i].dist != matched[j].dist {
				return matched[i].dist < matched[j].dist
			}
			if matched[i].movieCount != matched[j].movieCount {
				return matched[i].movieCount > matched[j].movieCount
			}
			li := strings.ToLower(matched[i].person.Name)
			lj := strings.ToLower(matched[j].person.Name)
			if li != lj {
				return li < lj
			}
			return matched[i].person.ID < matched[j].person.ID
		})
		total := len(matched)
		items := make([]personView, 0, min(limit, total))
		for _, idx := range paginateEntries(total, offset, limit) {
			entry := matched[idx]
			mc := entry.movieCount
			view := personView{Person: entry.person, MovieCount: &mc}
			if term != "" {
				t := entry.tier
				view.MatchTier = &t
			}
			if userID != "" {
				view.UserData = nativeUserDataOrDefault(flags, userID, entry.person.ID)
			}
			items = append(items, view)
		}
		respondOK(w, listData{Items: items, Total: total})
		return
	}

	page, err := ix.People(index.PeopleQuery{
		Query:      query.Get("q"),
		LibraryIDs: libraries,
		Limit:      limit,
		Cursor:     query.Get("cursor"),
		Match:      baseMatch,
	})
	if errors.Is(err, index.ErrInvalidCursor) {
		respondError(w, CodeInvalidCursor)
		return
	}
	if err != nil {
		respondError(w, CodeInternal)
		return
	}
	items := make([]personView, 0, len(page.Items))
	for _, person := range page.Items {
		view := personView{Person: person}
		if userID != "" {
			view.UserData = nativeUserDataOrDefault(flags, userID, person.ID)
		}
		items = append(items, view)
	}
	respondOK(w, listData{Items: items, NextCursor: page.NextCursor, Total: page.Total})
}

// handlePerson 处理 GET /api/v1/people/{id}。
//
// 权限：read。返回人物详情及作品统计（支持可选 library 与 user_id）；
// 人物不存在返回 1200，媒体库不存在返回 1700，用户非法返回 1001。
func (s *Server) handlePerson(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	person, ok := ix.Person(r.PathValue("id"))
	if !ok {
		respondError(w, CodeNotFound)
		return
	}
	libraries, libSet, libCode := s.parseValidatedLibraries(r.URL.Query().Get("library"))
	if libCode != CodeOK {
		respondError(w, libCode)
		return
	}
	view := personView{Person: person}
	userID, code := s.nativeReadUserID(r, false)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	var playbackSummaries map[string]userstore.ItemPlaybackSummary
	var watchTotals map[string]int64
	if userID != "" {
		data, err := s.users.UserData(r.Context(), userID, person.ID)
		if err != nil {
			respondError(w, CodeInternal)
			return
		}
		view.UserData = &data
		playbackSummaries, err = s.users.ItemPlaybackSummaries(r.Context(), userID)
		if err != nil {
			respondError(w, CodeInternal)
			return
		}
		watchTotals, err = s.users.WatchTotals(r.Context(), userID)
		if err != nil {
			respondError(w, CodeInternal)
			return
		}
	}
	stats := computePersonStats(ix.PersonItems(person.ID, 0), libraries, libSet, playbackSummaries, watchTotals)
	view.Stats = &stats
	respondOK(w, view)
}

func (s *Server) parseValidatedLibraries(raw string) ([]string, map[string]struct{}, int) {
	libraries := splitCSV(raw)
	if len(libraries) == 0 {
		return nil, nil, CodeOK
	}
	libSet := make(map[string]struct{}, len(libraries))
	for _, libID := range libraries {
		if _, exists := s.libraryByID(libID); !exists {
			return nil, nil, CodeLibraryNotFound
		}
		libSet[libID] = struct{}{}
	}
	return libraries, libSet, CodeOK
}

func computePersonStats(
	items []model.Item,
	libraries []string,
	libSet map[string]struct{},
	playbackSummaries map[string]userstore.ItemPlaybackSummary,
	watchTotals map[string]int64,
) personStats {
	stats := personStats{LibraryIDs: libraries}
	ratingSum := 0.0
	ratedMovies := 0
	for _, item := range items {
		if libSet != nil {
			if _, ok := libSet[item.LibraryID]; !ok {
				continue
			}
		}
		stats.TotalItemCount++
		if item.Type != model.TypeMovie {
			continue
		}
		stats.MovieCount++
		if item.CommunityRating > 0 {
			ratingSum += item.CommunityRating
			ratedMovies++
		}
		if playbackSummaries != nil {
			pb := playbackSummaries[item.ID]
			if pb.Played {
				stats.PlayedMovieCount++
			}
			if pb.IsFavorite {
				stats.FavoriteMovieCount++
			}
			stats.PlayCount += pb.PlayCount
			if pb.LastPlayedDate != "" && pb.LastPlayedDate > stats.LastPlayedDate {
				stats.LastPlayedDate = pb.LastPlayedDate
			}
		}
		if watchTotals != nil {
			stats.WatchedMilliseconds += watchTotals[item.ID]
		}
	}
	if ratedMovies > 0 {
		stats.AverageRating = roundDecimals(ratingSum/float64(ratedMovies), 2)
	}
	return stats
}

// handlePersonItems 处理 GET /api/v1/people/{id}/items。
//
// 权限：read。返回人物资料及其参演条目，支持可选 library（逗号分隔）与 user_id，limit 默认 200。
// 人物不存在返回 1200，媒体库不存在返回 1700，limit 非法返回 1001。
func (s *Server) handlePersonItems(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	person, ok := ix.Person(r.PathValue("id"))
	if !ok {
		respondError(w, CodeNotFound)
		return
	}
	limit, code := parseRelatedLimit(r.URL.Query().Get("limit"), relatedLimitMaximum)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	_, libSet, libCode := s.parseValidatedLibraries(r.URL.Query().Get("library"))
	if libCode != CodeOK {
		respondError(w, libCode)
		return
	}
	allItems := ix.PersonItems(person.ID, 0)
	if libSet != nil {
		filtered := make([]model.Item, 0, len(allItems))
		for _, item := range allItems {
			if _, ok := libSet[item.LibraryID]; ok {
				filtered = append(filtered, item)
			}
		}
		allItems = filtered
	}
	total := len(allItems)
	items := allItems
	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}
	views := viewItems(items)
	userID, code := s.nativeReadUserID(r, false)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	if userID != "" && len(views) > 0 {
		ids := make([]string, len(views))
		for position := range views {
			ids[position] = views[position].ID
		}
		data, err := s.users.UserDataByItemIDs(r.Context(), userID, ids)
		if err != nil {
			respondError(w, CodeInternal)
			return
		}
		for position, id := range ids {
			views[position].UserData = nativeUserDataOrDefault(data, userID, id)
		}
	}
	respondOK(w, map[string]interface{}{
		"person": person,
		"items":  views,
		"total":  total,
	})
}

// coActor 是人物合作关系的一项：共同作品数、人物资料及可选的用户互动与合作影片。
type coActor struct {
	Person      model.Person `json:"person"`
	Count       int          `json:"count"`
	IsFavorite  *bool        `json:"is_favorite,omitempty"`
	PlayCount   *int         `json:"play_count,omitempty"`
	SharedItems []itemView   `json:"shared_items,omitempty"`
}

// handlePersonRelated 处理 GET /api/v1/people/{id}/related。
//
// 权限：read。返回人物、作品、合作演员（基于全量作品按共同作品数降序）与相似人物。
// 支持可选 library（逗号分隔多库）、user_id（附加收藏/播放统计）与 include_shared_items=true。
// limit 默认 20；人物不存在返回 1200，媒体库不存在返回 1700，参数非法返回 1001。
func (s *Server) handlePersonRelated(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	person, ok := ix.Person(r.PathValue("id"))
	if !ok {
		respondError(w, CodeNotFound)
		return
	}
	query := r.URL.Query()
	limit, code := parseRelatedLimit(query.Get("limit"), 20)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	libraries := splitCSV(query.Get("library"))
	var libSet map[string]struct{}
	if len(libraries) > 0 {
		libSet = make(map[string]struct{}, len(libraries))
		for _, libID := range libraries {
			if _, exists := s.libraryByID(libID); !exists {
				respondError(w, CodeLibraryNotFound)
				return
			}
			libSet[libID] = struct{}{}
		}
	}
	includeShared, code := parseOptionalBoolDefault(query, "include_shared_items", false)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	userID := strings.TrimSpace(query.Get("user_id"))
	if userID == "" {
		userID = strings.TrimSpace(query.Get("UserId"))
	}
	var userData map[string]model.UserData
	if userID != "" {
		if s.users == nil {
			respondError(w, CodeInternal)
			return
		}
		if !s.dashboardUserExists(r, userID) {
			respondError(w, CodeInvalidParam)
			return
		}
		var err error
		userData, err = s.users.AllUserData(r.Context(), userID)
		if err != nil {
			respondError(w, CodeInternal)
			return
		}
	}

	allItems := ix.PersonItems(person.ID, 0)
	if libSet != nil {
		filtered := make([]model.Item, 0, len(allItems))
		for _, item := range allItems {
			if _, ok := libSet[item.LibraryID]; ok {
				filtered = append(filtered, item)
			}
		}
		allItems = filtered
	}
	// 全量统计共同作品，每部作品对同一合作演员只计一次。
	counts := map[string]int{}
	sharedByPartner := map[string][]model.Item{}
	sharedPlays := map[string]int{}
	for _, item := range allItems {
		seen := map[string]struct{}{}
		itemPlays := 0
		if userData != nil {
			itemPlays = max(0, userData[item.ID].PlayCount)
		}
		for _, credit := range item.People {
			if credit.PersonID == "" || credit.PersonID == person.ID {
				continue
			}
			if _, dup := seen[credit.PersonID]; dup {
				continue
			}
			seen[credit.PersonID] = struct{}{}
			counts[credit.PersonID]++
			sharedPlays[credit.PersonID] += itemPlays
			if includeShared {
				sharedByPartner[credit.PersonID] = append(sharedByPartner[credit.PersonID], item)
			}
		}
	}
	coActors := make([]coActor, 0, len(counts))
	for id, count := range counts {
		other, ok := ix.Person(id)
		if !ok {
			continue
		}
		entry := coActor{Person: other, Count: count}
		if userData != nil {
			fav := userData[id].IsFavorite
			plays := sharedPlays[id]
			entry.IsFavorite = &fav
			entry.PlayCount = &plays
		}
		if includeShared {
			list := sharedByPartner[id]
			sort.SliceStable(list, func(i, j int) bool {
				li := relatedItemDate(list[i])
				lj := relatedItemDate(list[j])
				if li != lj {
					return li > lj
				}
				return list[i].ID < list[j].ID
			})
			views := viewItems(list)
			if userData != nil {
				for idx := range views {
					views[idx].UserData = nativeUserDataOrDefault(userData, userID, views[idx].ID)
				}
			}
			entry.SharedItems = views
		}
		coActors = append(coActors, entry)
	}
	sort.Slice(coActors, func(i, j int) bool {
		if coActors[i].Count != coActors[j].Count {
			return coActors[i].Count > coActors[j].Count
		}
		if coActors[i].IsFavorite != nil && coActors[j].IsFavorite != nil && *coActors[i].IsFavorite != *coActors[j].IsFavorite {
			return *coActors[i].IsFavorite
		}
		if coActors[i].PlayCount != nil && coActors[j].PlayCount != nil && *coActors[i].PlayCount != *coActors[j].PlayCount {
			return *coActors[i].PlayCount > *coActors[j].PlayCount
		}
		if coActors[i].Person.Name != coActors[j].Person.Name {
			return coActors[i].Person.Name < coActors[j].Person.Name
		}
		return coActors[i].Person.ID < coActors[j].Person.ID
	})
	if len(coActors) > limit {
		coActors = coActors[:limit]
	}
	returnedItems := allItems
	if len(returnedItems) > relatedLimitMaximum {
		returnedItems = returnedItems[:relatedLimitMaximum]
	}
	itemViews := viewItems(returnedItems)
	if userData != nil {
		for idx := range itemViews {
			itemViews[idx].UserData = nativeUserDataOrDefault(userData, userID, itemViews[idx].ID)
		}
	}
	respondOK(w, map[string]interface{}{
		"person":         person,
		"items":          itemViews,
		"total_items":    len(allItems),
		"co_actors":      coActors,
		"similar_people": ix.SimilarPeople(person.ID, limit),
	})
}

func relatedItemDate(item model.Item) string {
	if strings.TrimSpace(item.PremiereDate) != "" {
		return item.PremiereDate
	}
	return item.DateCreated
}

// parseRelatedLimit 校验人物与关联接口的数量参数，允许省略并使用默认值。
func parseRelatedLimit(raw string, fallback int) (int, int) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return fallback, CodeOK
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 || value > relatedLimitMaximum {
		return 0, CodeInvalidParam
	}
	return value, CodeOK
}

type changesIndexMirror struct {
	ix       *index.Index
	writeSeq uint64
	revision int64
}

type changesZeroCache struct {
	writeSeq     uint64
	nextRevision int64
	rawJSON      []byte
	gzipJSON     []byte
}

func (s *Server) cachedChangesZero(writeSeq uint64, nextRevision int64) *changesZeroCache {
	s.changesCacheMu.RLock()
	cached := s.changesCache
	s.changesCacheMu.RUnlock()
	if cached != nil && cached.writeSeq == writeSeq && cached.nextRevision == nextRevision {
		return cached
	}
	return nil
}

func (s *Server) setCachedChangesZero(entry *changesZeroCache) {
	s.changesCacheMu.Lock()
	s.changesCache = entry
	s.changesCacheMu.Unlock()
}

func encodeChangesZeroCache(writeSeq uint64, page catalog.ChangePage) (*changesZeroCache, error) {
	var rawBuf bytes.Buffer
	if err := json.NewEncoder(&rawBuf).Encode(envelope{
		Code: CodeOK,
		Data: map[string]interface{}{
			"items":         viewItems(page.Items),
			"next_revision": page.NextRevision,
		},
		Message: "ok",
	}); err != nil {
		return nil, err
	}
	raw := rawBuf.Bytes()
	var gzBuf bytes.Buffer
	gzw, err := gzip.NewWriterLevel(&gzBuf, gzip.BestSpeed)
	if err != nil {
		return nil, err
	}
	if _, err := gzw.Write(raw); err != nil {
		_ = gzw.Close()
		return nil, err
	}
	if err := gzw.Close(); err != nil {
		return nil, err
	}
	entry := &changesZeroCache{
		writeSeq:     writeSeq,
		nextRevision: page.NextRevision,
		gzipJSON:     gzBuf.Bytes(),
	}
	// 大体积全量变更只在内存保留约 5:1 压缩后的 gzip 负载，避免常驻几十 MB 原始 JSON。
	if len(raw) <= changesRawCacheMaxBytes {
		entry.rawJSON = raw
	}
	return entry, nil
}

func writeCachedChangesZero(w http.ResponseWriter, r *http.Request, entry *changesZeroCache) bool {
	if acceptsGzip(r.Header.Get("Accept-Encoding")) && len(entry.gzipJSON) > 0 {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Encoding", "gzip")
		addVaryHeader(w.Header(), "Accept-Encoding")
		w.Header().Set("Content-Length", strconv.Itoa(len(entry.gzipJSON)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(entry.gzipJSON)
		}
		return true
	}
	if len(entry.rawJSON) > 0 {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		addVaryHeader(w.Header(), "Accept-Encoding")
		w.Header().Set("Content-Length", strconv.Itoa(len(entry.rawJSON)))
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = w.Write(entry.rawJSON)
		}
		return true
	}
	if len(entry.gzipJSON) > 0 {
		gzr, err := gzip.NewReader(bytes.NewReader(entry.gzipJSON))
		if err != nil {
			return false
		}
		defer gzr.Close()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		addVaryHeader(w.Header(), "Accept-Encoding")
		w.WriteHeader(http.StatusOK)
		if r.Method != http.MethodHead {
			_, _ = io.Copy(w, gzr)
		}
		return true
	}
	return false
}

func (s *Server) lookupChangesZero(ctx context.Context) (*changesZeroCache, error) {
	writeSeq, clean := s.store.WriteSync()
	nextRevision, err := s.store.ChangeStateRevision(ctx)
	if err != nil {
		return nil, err
	}
	if !clean {
		return nil, nil
	}
	cached := s.cachedChangesZero(writeSeq, nextRevision)
	if cached == nil {
		return nil, nil
	}
	seqAfter, cleanAfter := s.store.WriteSync()
	if !cleanAfter || seqAfter != writeSeq {
		return nil, nil
	}
	return cached, nil
}

func (s *Server) loadOrBuildChangesZero(ctx context.Context, ix *index.Index) (*changesZeroCache, catalog.ChangePage, error) {
	if cached, err := s.lookupChangesZero(ctx); err != nil {
		return nil, catalog.ChangePage{}, err
	} else if cached != nil {
		return cached, catalog.ChangePage{}, nil
	}
	s.changesBuildMu.Lock()
	defer s.changesBuildMu.Unlock()
	if cached, err := s.lookupChangesZero(ctx); err != nil {
		return nil, catalog.ChangePage{}, err
	} else if cached != nil {
		return cached, catalog.ChangePage{}, nil
	}
	zero := int64(0)
	page, seqBefore, cacheable, err := s.changesPage(ctx, ix, &zero, 0)
	if err != nil {
		return nil, catalog.ChangePage{}, err
	}
	entry, encErr := encodeChangesZeroCache(seqBefore, page)
	if encErr != nil {
		return nil, page, nil
	}
	if cacheable {
		seqAfter, cleanAfter := s.store.WriteSync()
		if cleanAfter && seqAfter == seqBefore {
			s.setCachedChangesZero(entry)
		}
	}
	return entry, page, nil
}

func (s *Server) changesPage(ctx context.Context, ix *index.Index, afterRevision *int64, since int64) (catalog.ChangePage, uint64, bool, error) {
	seqBefore, cleanBefore := s.store.WriteSync()
	nextRevision, err := s.store.ChangeStateRevision(ctx)
	if err != nil {
		return catalog.ChangePage{}, 0, false, err
	}
	if afterRevision != nil && *afterRevision >= nextRevision {
		seqAfter, cleanAfter := s.store.WriteSync()
		cacheable := cleanBefore && cleanAfter && seqBefore == seqAfter
		return catalog.ChangePage{Items: []model.Item{}, NextRevision: nextRevision}, seqBefore, cacheable, nil
	}
	mirror := s.changesMirror.Load()
	if cleanBefore && mirror != nil && mirror.ix == ix && mirror.writeSeq == seqBefore && mirror.revision == nextRevision {
		seqNow, cleanNow := s.store.WriteSync()
		if cleanNow && seqNow == seqBefore {
			var items []model.Item
			if afterRevision != nil {
				items = ix.ChangesAfterRevision(*afterRevision)
			} else {
				items = ix.ChangesInclusive(since)
			}
			return catalog.ChangePage{Items: items, NextRevision: nextRevision}, seqBefore, true, nil
		}
	}
	page, err := s.store.Changes(ctx, afterRevision, since)
	if err != nil {
		return catalog.ChangePage{}, 0, false, err
	}
	seqAfter, cleanAfter := s.store.WriteSync()
	cacheable := cleanBefore && cleanAfter && seqBefore == seqAfter
	return page, seqBefore, cacheable, nil
}

// handleChanges 处理 GET /api/v1/changes。
//
// 权限：read。after_revision 是精确的无重复游标；旧 since 参数按 Unix
// 秒包含式返回，宁可重复也不漏掉同秒更新。响应始终包含 next_revision。
func (s *Server) handleChanges(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("since") != "" && r.URL.Query().Get("after_revision") == "" {
		markDeprecated(w, "/api/v1/changes?after_revision=0")
	}
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	since := int64(0)
	if raw := r.URL.Query().Get("since"); raw != "" {
		value, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		since = value
	}
	var afterRevision *int64
	if raw := r.URL.Query().Get("after_revision"); raw != "" {
		revision, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || revision < 0 {
			respondError(w, CodeInvalidParam)
			return
		}
		afterRevision = &revision
	}
	if afterRevision != nil && *afterRevision == 0 {
		entry, fallbackPage, err := s.loadOrBuildChangesZero(r.Context(), ix)
		if err != nil {
			respondError(w, CodeInternal)
			return
		}
		if entry != nil && writeCachedChangesZero(w, r, entry) {
			return
		}
		respondOK(w, map[string]interface{}{
			"items":         viewItems(fallbackPage.Items),
			"next_revision": fallbackPage.NextRevision,
		})
		return
	}
	page, _, _, err := s.changesPage(r.Context(), ix, afterRevision, since)
	if err != nil {
		respondError(w, CodeInternal)
		return
	}
	respondOK(w, map[string]interface{}{
		"items":         viewItems(page.Items),
		"next_revision": page.NextRevision,
	})
}

var (
	itemCodePrefixPatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)^FC2[-_ ](?:PPV[-_ ])?([0-9]{3,})(?:$|[\s\[\(【（._-])`),
		regexp.MustCompile(`(?i)^([A-Za-z]{2,12})[-_]([0-9]{2,})(?:$|[\s\[\(【（._-])`),
		regexp.MustCompile(`(?i)^([0-9]{6})[-_]([0-9]{2,})(?:$|[\s\[\(【（._-])`),
	}
	itemCodeWholePatterns = []*regexp.Regexp{
		regexp.MustCompile(`(?i)^FC2[-_ ](?:PPV[-_ ])?([0-9]{3,})(?:$|[\s\[\(【（._-])`),
		regexp.MustCompile(`(?i)^([A-Za-z]{2,12})[-_ ]?([0-9]{2,})(?:$|[\s\[\(【（._-])`),
		regexp.MustCompile(`(?i)^([0-9]{6})[-_]([0-9]{2,})(?:$|[\s\[\(【（._-])`),
	}
)

func normalizeIncompleteIssue(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "overview", "missing_overview":
		return "overview", true
	case "image", "cover", "missing_cover", "missing_image":
		return "image", true
	case "people", "actor", "actors", "missing_actors", "missing_people":
		return "people", true
	case "code", "missing_code":
		return "code", true
	case "production_year", "year", "missing_year":
		return "production_year", true
	case "genre", "missing_genre":
		return "genre", true
	case "runtime", "missing_runtime":
		return "runtime", true
	case "studio", "missing_studio":
		return "studio", true
	default:
		return "", false
	}
}

func itemHasCode(item model.Item) bool {
	for k, v := range item.ProviderIDs {
		if strings.EqualFold(k, "avscrape") && strings.TrimSpace(v) != "" {
			return true
		}
	}
	matchesAny := func(raw string, patterns []*regexp.Regexp) bool {
		text := strings.TrimSpace(raw)
		if text == "" {
			return false
		}
		for _, re := range patterns {
			if re.MatchString(text) {
				return true
			}
		}
		return false
	}
	if matchesAny(item.OriginalTitle, itemCodePrefixPatterns) || matchesAny(item.Name, itemCodePrefixPatterns) {
		return true
	}
	return matchesAny(item.SortName, itemCodeWholePatterns)
}

func itemHasPrimaryCover(item model.Item) bool {
	for _, img := range item.Images {
		if strings.EqualFold(strings.TrimSpace(img.Type), model.ImagePrimary) {
			return true
		}
	}
	return len(item.Images) > 0
}

func itemHasActorCredit(item model.Item) bool {
	for _, credit := range item.People {
		if strings.TrimSpace(credit.Name) == "" {
			continue
		}
		if credit.Type == "" || strings.EqualFold(strings.TrimSpace(credit.Type), model.RoleActor) {
			return true
		}
	}
	return false
}

func itemAuditIssues(item model.Item, includeCode bool) []string {
	issues := append([]string(nil), model.MissingFields(item)...)
	hasIssue := func(target string) bool {
		for _, v := range issues {
			if v == target {
				return true
			}
		}
		return false
	}
	if !itemHasPrimaryCover(item) && !hasIssue("image") {
		issues = append(issues, "image")
	}
	if !itemHasActorCredit(item) && !hasIssue("people") {
		issues = append(issues, "people")
	}
	if includeCode && !itemHasCode(item) {
		issues = append(issues, "code")
	}
	return issues
}

// handleIncomplete 处理 GET /api/v1/incomplete。
//
// 权限：read。返回元数据不完整的条目，默认 limit=50，按缺失字段多者优先。
// 支持可选 library（逗号分隔多库）、type、issue/missing（按缺失维度筛选，支持
// overview/image/cover/people/actors/code/production_year/genre/runtime/studio）、
// offset 与 limit 分页，并附带 total 与 missing_by_field 汇总。
func (s *Server) handleIncomplete(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	query := r.URL.Query()
	limit := 50
	if raw := query.Get("limit"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		if value < 0 {
			respondError(w, CodeOutOfRange)
			return
		}
		if value > 0 {
			limit = min(value, 500)
		}
	}
	offset := 0
	if raw := strings.TrimSpace(query.Get("offset")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		if value < 0 {
			respondError(w, CodeOutOfRange)
			return
		}
		offset = value
	}
	itemType := strings.TrimSpace(query.Get("type"))
	if !validItemType(itemType) {
		respondError(w, CodeInvalidParam)
		return
	}
	libraries := splitCSV(query.Get("library"))
	for _, libID := range libraries {
		if _, ok := s.libraryByID(libID); !ok {
			respondError(w, CodeLibraryNotFound)
			return
		}
	}
	rawIssues := append(splitCSV(query.Get("issue")), splitCSV(query.Get("missing"))...)
	issueFilter := make(map[string]struct{}, len(rawIssues))
	checkCode := false
	for _, raw := range rawIssues {
		canonical, ok := normalizeIncompleteIssue(raw)
		if !ok {
			respondError(w, CodeInvalidParam)
			return
		}
		issueFilter[canonical] = struct{}{}
		if canonical == "code" {
			checkCode = true
		}
	}

	// 无附加筛选时走现有快速路径，同时附带 total 与分页字段。
	if len(libraries) == 0 && itemType == "" && len(issueFilter) == 0 && offset == 0 {
		all := ix.Incomplete(0)
		missingByField := make(map[string]int)
		for _, item := range all {
			for _, field := range model.MissingFields(item) {
				missingByField[field]++
			}
		}
		page := all
		if len(page) > limit {
			page = page[:limit]
		}
		respondOK(w, map[string]interface{}{
			"items":  viewItems(page),
			"total":  len(all),
			"offset": 0,
			"limit":  limit,
			"summary": map[string]interface{}{
				"incomplete_count": len(all),
				"missing_by_field": missingByField,
			},
		})
		return
	}

	type candidate struct {
		item         model.Item
		issues       []string
		matchedCount int
	}
	var matched []candidate
	totalScanned := 0
	missingByField := make(map[string]int)

	ix.ForEachMatch(index.Query{
		LibraryIDs: libraries,
		Type:       itemType,
	}, func(item *model.Item) bool {
		totalScanned++
		issues := itemAuditIssues(*item, checkCode)
		if len(issues) == 0 {
			return true
		}
		hit := 0
		if len(issueFilter) == 0 {
			hit = len(issues)
		} else {
			for _, f := range issues {
				if _, ok := issueFilter[f]; ok {
					hit++
				}
			}
			if hit == 0 {
				return true
			}
		}
		for _, f := range issues {
			missingByField[f]++
		}
		matched = append(matched, candidate{
			item:         *item,
			issues:       issues,
			matchedCount: hit,
		})
		return true
	})

	sort.Slice(matched, func(i, j int) bool {
		if matched[i].matchedCount != matched[j].matchedCount {
			return matched[i].matchedCount > matched[j].matchedCount
		}
		if len(matched[i].issues) != len(matched[j].issues) {
			return len(matched[i].issues) > len(matched[j].issues)
		}
		if matched[i].item.Name != matched[j].item.Name {
			return matched[i].item.Name < matched[j].item.Name
		}
		return matched[i].item.ID < matched[j].item.ID
	})

	total := len(matched)
	views := make([]itemView, 0)
	if offset < total {
		end := min(offset+limit, total)
		views = make([]itemView, 0, end-offset)
		for _, entry := range matched[offset:end] {
			view := viewItem(entry.item)
			view.MissingFields = entry.issues
			view.MetadataStatus = "incomplete"
			views = append(views, view)
		}
	}
	respondOK(w, map[string]interface{}{
		"items":  views,
		"total":  total,
		"offset": offset,
		"limit":  limit,
		"summary": map[string]interface{}{
			"total_scanned":    totalScanned,
			"incomplete_count": total,
			"missing_by_field": missingByField,
		},
	})
}

// validItemType 校验条目类型查询参数；空值表示不限制。
func validItemType(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "movie", "series", "season", "episode":
		return true
	default:
		return false
	}
}

// parseYears 解析逗号分隔年份，并返回对应的契约错误码。
func parseYears(value string) ([]int, int) {
	var years []int
	for _, part := range splitCSV(value) {
		year, err := strconv.Atoi(part)
		if err != nil {
			return nil, CodeInvalidParam
		}
		if year < 0 || year > 9999 {
			return nil, CodeOutOfRange
		}
		years = append(years, year)
	}
	return years, 0
}
