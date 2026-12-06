package api

import (
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"vfast/internal/index"
	"vfast/internal/model"
)

const relatedLimitMaximum = 200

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
		Cursor:     query.Get("cursor"),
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

type personView struct {
	model.Person
	UserData *model.UserData `json:"user_data,omitempty"`
}

// handlePeople 处理 GET /api/v1/people。
//
// 权限：read。支持 q/library/person_type/favorite 过滤与 limit/cursor 分页。
// 参数非法返回 1001，游标无效返回 1006。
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
	personTypes := splitCSV(query.Get("person_type"))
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
	page, err := ix.People(index.PeopleQuery{
		Query:      query.Get("q"),
		LibraryIDs: splitCSV(query.Get("library")),
		Limit:      limit,
		Cursor:     query.Get("cursor"),
		Match: func(person *model.Person) bool {
			if len(personTypes) > 0 && !ix.PersonHasType(person.ID, personTypes...) {
				return false
			}
			return favorite == nil || flags[person.ID].IsFavorite == *favorite
		},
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
// 权限：read。返回人物详情；不存在返回 1200。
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
	view := personView{Person: person}
	userID, code := s.nativeReadUserID(r, false)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	if userID != "" {
		data, err := s.users.UserData(r.Context(), userID, person.ID)
		if err != nil {
			respondError(w, CodeInternal)
			return
		}
		view.UserData = &data
	}
	respondOK(w, view)
}

// handlePersonItems 处理 GET /api/v1/people/{id}/items。
//
// 权限：read。返回人物资料及其参演条目，limit 默认 200。
// 人物不存在返回 1200，limit 非法返回 1001。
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
	items := ix.PersonItems(person.ID, limit)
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
	})
}

// coActor 是人物合作关系的一项：共同作品数与人物资料。
type coActor struct {
	Person model.Person `json:"person"`
	Count  int          `json:"count"`
}

// handlePersonRelated 处理 GET /api/v1/people/{id}/related。
//
// 权限：read。返回人物、作品、合作演员（按共同作品数降序）与相似人物。
// limit 默认 20；人物不存在返回 1200，limit 非法返回 1001。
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
	limit, code := parseRelatedLimit(r.URL.Query().Get("limit"), 20)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	items := ix.PersonItems(person.ID, 200)
	// 先统计共同作品数，再按次数和姓名稳定排序。
	counts := map[string]int{}
	for _, item := range items {
		for _, credit := range item.People {
			if credit.PersonID != person.ID {
				counts[credit.PersonID]++
			}
		}
	}
	coActors := make([]coActor, 0, len(counts))
	for id, count := range counts {
		if other, ok := ix.Person(id); ok {
			coActors = append(coActors, coActor{Person: other, Count: count})
		}
	}
	sort.Slice(coActors, func(i, j int) bool {
		if coActors[i].Count != coActors[j].Count {
			return coActors[i].Count > coActors[j].Count
		}
		return coActors[i].Person.Name < coActors[j].Person.Name
	})
	if len(coActors) > limit {
		coActors = coActors[:limit]
	}
	respondOK(w, map[string]interface{}{
		"person":         person,
		"items":          viewItems(items),
		"co_actors":      coActors,
		"similar_people": ix.SimilarPeople(person.ID, limit),
	})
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

// handleChanges 处理 GET /api/v1/changes。
//
// 权限：read。after_revision 是精确的无重复游标；旧 since 参数按 Unix
// 秒包含式返回，宁可重复也不漏掉同秒更新。响应始终包含 next_revision。
func (s *Server) handleChanges(w http.ResponseWriter, r *http.Request) {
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
	page, err := s.store.Changes(r.Context(), afterRevision, since)
	if err != nil {
		respondError(w, CodeInternal)
		return
	}
	respondOK(w, map[string]interface{}{
		"items":         viewItems(page.Items),
		"next_revision": page.NextRevision,
	})
}

// handleIncomplete 处理 GET /api/v1/incomplete。
//
// 权限：read。返回至少缺失一个元数据字段的条目，limit 默认 50。
// 排序规则是缺失字段多者优先，其次按名称与 ID。
func (s *Server) handleIncomplete(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		limit = value
	}
	respondOK(w, map[string]interface{}{"items": viewItems(ix.Incomplete(limit))})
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
