package index

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"sort"
	"strings"

	"vfast/internal/model"
)

// ErrInvalidCursor 表示游标无法解码，或游标指向的位置在当前索引中已不存在。
var ErrInvalidCursor = errors.New("invalid cursor")

// sortPeople 是人物分页游标使用的排序标识。
const sortPeople = "people"

// Query 描述一次条目查询。
type Query struct {
	// LibraryIDs 限定媒体库，多个库取并集；为空表示不限。
	LibraryIDs []string `json:"library_ids,omitempty"`
	// Type 限定条目类型（Movie / Series / Episode）；为空表示不限。
	Type string `json:"type,omitempty"`
	// Years 限定年份，多个年份取并集；为空表示不限。
	Years []int `json:"years,omitempty"`
	// Genres 限定类型标签，多个取并集（任一命中）。
	Genres []string `json:"genres,omitempty"`
	// Tags 限定用户标签，多个取并集（任一命中）。
	Tags []string `json:"tags,omitempty"`
	// Studios 限定工作室，多个取并集（任一命中）。
	Studios []string `json:"studios,omitempty"`
	// PersonID 限定参与该人物的任意条目，不限角色。
	PersonID string `json:"person_id,omitempty"`
	// Query 是关键词，按整串命中名称、原名或演员名，不区分大小写。
	Query string `json:"q,omitempty"`
	// Sort 是排序方式：name（默认）、added、year。
	Sort string `json:"sort,omitempty"`
	// Order 是排序方向：asc（默认）或 desc。
	Order string `json:"order,omitempty"`
	// Limit 是每页条数，0 表示默认 50，超过 500 会被截断。
	Limit int `json:"limit,omitempty"`
	// Cursor 是上一页返回的游标，空字符串表示从头开始。
	// 游标是无填充标准 base64 的 JSON，HTTP 层应作为查询参数转义后原样透传。
	Cursor string `json:"cursor,omitempty"`
	// WithTotal 为 true 时才计算命中总数。
	WithTotal bool `json:"with_total,omitempty"`
}

// Page 是一页查询结果。
type Page struct {
	// Items 是本页条目。
	Items []model.Item `json:"items"`
	// NextCursor 是下一页游标，没有下一页时为空字符串。
	NextCursor string `json:"next_cursor,omitempty"`
	// Total 是命中总数，仅在 Query.WithTotal 为 true 时有效。
	Total int `json:"total"`
}

// PeopleQuery 描述一次人物查询。
type PeopleQuery struct {
	// Query 是关键词，命中人物姓名或原名，不区分大小写。
	Query string `json:"q,omitempty"`
	// LibraryIDs 只返回在这些媒体库中有作品的人物。
	LibraryIDs []string `json:"library_ids,omitempty"`
	// Limit 是每页条数，0 表示默认 50，超过 500 会被截断。
	Limit int `json:"limit,omitempty"`
	// Cursor 是上一页返回的游标，空字符串表示从头开始。
	// 格式与 Query.Cursor 相同，但排序方式固定为人物姓名。
	Cursor string `json:"cursor,omitempty"`
}

// PeoplePage 是一页人物查询结果。
type PeoplePage struct {
	// Items 是本页人物。
	Items []model.Person `json:"items"`
	// NextCursor 是下一页游标，没有下一页时为空字符串。
	NextCursor string `json:"next_cursor,omitempty"`
	// Total 是命中总数。
	Total int `json:"total"`
}

// cursorPayload 是游标的载荷：排序方式、排序键、条目 ID 与索引版本。
//
// 版本只用于客户端识别索引是否已重建；服务端续页只看排序键与 ID。
type cursorPayload struct {
	Sort    string `json:"sort"`
	Key     string `json:"key"`
	ID      string `json:"id"`
	Version uint64 `json:"version"`
}

// Items 执行条目查询。
//
// 过滤维度内部取并集、维度之间取交集；结果按预排序序列输出。
// 游标按 (排序键, 条目 ID) 二分定位，不依赖数组下标，因此翻页开销
// 与已翻过的页数无关。
func (ix *Index) Items(q Query) (Page, error) {
	kind := resolveSort(q.Sort)
	descending := resolveOrder(q.Order) == "desc"
	limit := resolveLimit(q.Limit)
	entries := ix.orders[kind]
	ranks := ix.ranks[kind]

	// 确定本次可返回的名次区间。
	minRank, maxRank := 0, len(entries)-1
	if q.Cursor != "" {
		cursor, err := decodeCursor(q.Cursor)
		if err != nil {
			return Page{}, err
		}
		if cursor.Sort != kind {
			return Page{}, ErrInvalidCursor
		}
		position, exact, err := locateEntry(entries, cursor.Key, cursor.ID)
		if err != nil {
			return Page{}, err
		}
		if descending {
			maxRank = position - 1
		} else {
			minRank = position
			if exact {
				minRank = position + 1
			}
		}
	}

	set := ix.matchItems(q)
	page := Page{}
	if q.WithTotal {
		if set == nil {
			page.Total = len(ix.items)
		} else {
			page.Total = len(set)
		}
	}
	if minRank > maxRank {
		return page, nil
	}

	ordered := ix.orderedMatches(entries, ranks, set, minRank, maxRank, descending, limit)
	if len(ordered) > limit {
		last := ordered[limit-1]
		next, err := encodeCursor(cursorPayload{
			Sort:    kind,
			Key:     ix.entryKey(kind, last),
			ID:      last,
			Version: ix.version,
		})
		if err != nil {
			return Page{}, err
		}
		page.NextCursor = next
		ordered = ordered[:limit]
	}
	page.Items = make([]model.Item, 0, len(ordered))
	for _, id := range ordered {
		if position, ok := ix.itemIndex[id]; ok {
			page.Items = append(page.Items, ix.items[position])
		}
	}
	return page, nil
}

// AllItems returns a copy of all indexed items in stable ID order.
func (ix *Index) AllItems() []model.Item {
	if ix == nil {
		return nil
	}
	return append([]model.Item(nil), ix.items...)
}

// AllPeople returns a copy of all indexed people in stable ID order.
func (ix *Index) AllPeople() []model.Person {
	if ix == nil {
		return nil
	}
	return append([]model.Person(nil), ix.people...)
}

// orderedMatches 返回名次区间内命中的条目 ID，按名次排序。
//
// 命中集合较小时按集合遍历再按名次排序；命中集合较大时直接扫描
// 预排序序列，避免为整库查询付出额外排序成本。
func (ix *Index) orderedMatches(entries []sortEntry, ranks map[string]int, set map[string]struct{}, minRank, maxRank int, descending bool, limit int) []string {
	// 多取一条用于判断是否还有下一页，避免把整个剩余序列都扫一遍。
	want := limit + 1
	var ordered []string
	if set == nil || len(set)*2 > len(ix.items) {
		ordered = make([]string, 0, want)
		if descending {
			for position := maxRank; position >= minRank && len(ordered) < want; position-- {
				id := entries[position].id
				if set != nil {
					if _, ok := set[id]; !ok {
						continue
					}
				}
				ordered = append(ordered, id)
			}
			return ordered
		}
		for position := minRank; position <= maxRank && len(ordered) < want; position++ {
			id := entries[position].id
			if set != nil {
				if _, ok := set[id]; !ok {
					continue
				}
			}
			ordered = append(ordered, id)
		}
		return ordered
	} else {
		ordered = make([]string, 0, min(len(set), want))
		for id := range set {
			rank, ok := ranks[id]
			if !ok || rank < minRank || rank > maxRank {
				continue
			}
			ordered = append(ordered, id)
		}
		sort.Slice(ordered, func(i, j int) bool {
			return ranks[ordered[i]] < ranks[ordered[j]]
		})
	}
	if descending {
		for left, right := 0, len(ordered)-1; left < right; left, right = left+1, right-1 {
			ordered[left], ordered[right] = ordered[right], ordered[left]
		}
	}
	if len(ordered) > want {
		ordered = ordered[:want]
	}
	return ordered
}

// matchItems 把过滤条件编译成条目 ID 集合；nil 表示不加过滤。
func (ix *Index) matchItems(q Query) map[string]struct{} {
	var result map[string]struct{}
	apply := func(ids []string) {
		if result == nil {
			result = make(map[string]struct{}, len(ids))
			for _, id := range ids {
				result[id] = struct{}{}
			}
			return
		}
		next := make(map[string]struct{}, len(result))
		for _, id := range ids {
			if _, ok := result[id]; ok {
				next[id] = struct{}{}
			}
		}
		result = next
	}

	if len(q.LibraryIDs) > 0 {
		ids := make([]string, 0)
		for _, library := range q.LibraryIDs {
			ids = append(ids, ix.byLibrary[library]...)
		}
		apply(ids)
	}
	if q.Type != "" {
		apply(ix.byType[normalizeValue(q.Type)])
	}
	if len(q.Years) > 0 {
		ids := make([]string, 0)
		for _, year := range q.Years {
			ids = append(ids, ix.byYear[year]...)
		}
		apply(ids)
	}
	if len(q.Genres) > 0 {
		ids := make([]string, 0)
		for _, genre := range q.Genres {
			ids = append(ids, ix.byGenre[normalizeValue(genre)]...)
		}
		apply(ids)
	}
	if len(q.Tags) > 0 {
		ids := make([]string, 0)
		for _, tag := range q.Tags {
			ids = append(ids, ix.byTag[normalizeValue(tag)]...)
		}
		apply(ids)
	}
	if len(q.Studios) > 0 {
		ids := make([]string, 0)
		for _, studio := range q.Studios {
			ids = append(ids, ix.byStudio[normalizeValue(studio)]...)
		}
		apply(ids)
	}
	if q.PersonID != "" {
		apply(ix.personItems[q.PersonID])
	}
	if terms := searchTerms(q.Query); len(terms) > 0 {
		ids := make([]string, 0)
		for position := range ix.items {
			if containsAll(ix.haystack[ix.items[position].ID], terms) {
				ids = append(ids, ix.items[position].ID)
			}
		}
		apply(ids)
	}
	return result
}

// People 执行人物查询，按姓名升序分页。
func (ix *Index) People(q PeopleQuery) (PeoplePage, error) {
	limit := resolveLimit(q.Limit)
	entries := ix.peopleOrder

	start := 0
	if q.Cursor != "" {
		cursor, err := decodeCursor(q.Cursor)
		if err != nil {
			return PeoplePage{}, err
		}
		if cursor.Sort != sortPeople {
			return PeoplePage{}, ErrInvalidCursor
		}
		position, exact, err := locateEntry(entries, cursor.Key, cursor.ID)
		if err != nil {
			return PeoplePage{}, err
		}
		start = position
		if exact {
			start = position + 1
		}
	}

	set := ix.matchPeople(q)
	page := PeoplePage{}
	if set == nil {
		page.Total = len(ix.people)
	} else {
		page.Total = len(set)
	}

	var ordered []string
	if set == nil || len(set)*2 > len(ix.people) {
		ordered = make([]string, 0, limit+1)
		for position := start; position >= 0 && position < len(entries) && len(ordered) < limit+1; position++ {
			id := entries[position].id
			if set != nil {
				if _, ok := set[id]; !ok {
					continue
				}
			}
			ordered = append(ordered, id)
		}
	} else {
		ordered = make([]string, 0, min(len(set), limit+1))
		for id := range set {
			rank, ok := ix.peopleRanks[id]
			if !ok || rank < start {
				continue
			}
			ordered = append(ordered, id)
		}
		sort.Slice(ordered, func(i, j int) bool {
			return ix.peopleRanks[ordered[i]] < ix.peopleRanks[ordered[j]]
		})
		if len(ordered) > limit+1 {
			ordered = ordered[:limit+1]
		}
	}

	if len(ordered) > limit {
		last := ordered[limit-1]
		next, err := encodeCursor(cursorPayload{
			Sort:    sortPeople,
			Key:     ix.personKey(last),
			ID:      last,
			Version: ix.version,
		})
		if err != nil {
			return PeoplePage{}, err
		}
		page.NextCursor = next
		ordered = ordered[:limit]
	}
	page.Items = make([]model.Person, 0, len(ordered))
	for _, id := range ordered {
		if position, ok := ix.personIndex[id]; ok {
			page.Items = append(page.Items, ix.people[position])
		}
	}
	return page, nil
}

// matchPeople 把人物过滤条件编译成人物 ID 集合。
func (ix *Index) matchPeople(q PeopleQuery) map[string]struct{} {
	var result map[string]struct{}
	apply := func(ids []string) {
		if result == nil {
			result = make(map[string]struct{}, len(ids))
			for _, id := range ids {
				result[id] = struct{}{}
			}
			return
		}
		next := make(map[string]struct{}, len(result))
		for _, id := range ids {
			if _, ok := result[id]; ok {
				next[id] = struct{}{}
			}
		}
		result = next
	}

	if len(q.LibraryIDs) > 0 {
		libraries := make(map[string]struct{}, len(q.LibraryIDs))
		for _, library := range q.LibraryIDs {
			libraries[library] = struct{}{}
		}
		ids := make([]string, 0)
		for position := range ix.people {
			person := &ix.people[position]
			for library := range ix.personLibs[person.ID] {
				if _, ok := libraries[library]; ok {
					ids = append(ids, person.ID)
					break
				}
			}
		}
		apply(ids)
	}
	if terms := searchTerms(q.Query); len(terms) > 0 {
		ids := make([]string, 0)
		for position := range ix.people {
			person := &ix.people[position]
			if containsAll(ix.peopleHaystack[person.ID], terms) {
				ids = append(ids, person.ID)
			}
		}
		apply(ids)
	}
	return result
}

// personKey 返回人物排序键，用于生成游标。
func (ix *Index) personKey(id string) string {
	position, ok := ix.personIndex[id]
	if !ok {
		return ""
	}
	return personSortKey(ix.people[position])
}

// locateEntry 在预排序序列中定位游标对应的名次。
//
// exact 为 true 表示 (key, id) 仍存在，续页需要跳过该条目；
// 条目已删除时按 key 查找后续位置，key 本身不存在则返回 ErrInvalidCursor。
func locateEntry(entries []sortEntry, key, id string) (int, bool, error) {
	low, high := 0, len(entries)
	for low < high {
		mid := low + (high-low)/2
		if entries[mid].key < key {
			low = mid + 1
		} else {
			high = mid
		}
	}
	if low >= len(entries) || entries[low].key != key {
		return 0, false, ErrInvalidCursor
	}

	high = len(entries)
	for low < high {
		mid := low + (high-low)/2
		entry := entries[mid]
		if entry.key < key || (entry.key == key && entry.id < id) {
			low = mid + 1
		} else {
			high = mid
		}
	}
	position := low
	exact := position < len(entries) && entries[position].key == key && entries[position].id == id
	return position, exact, nil
}

// encodeCursor 把游标载荷序列化为不透明字符串。
func encodeCursor(payload cursorPayload) (string, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return base64.RawStdEncoding.EncodeToString(data), nil
}

// decodeCursor 解析游标；兼容有无填充、标准与 URL 安全 base64。
func decodeCursor(value string) (cursorPayload, error) {
	var payload cursorPayload
	data, err := decodeBase64(value)
	if err != nil {
		return payload, ErrInvalidCursor
	}
	if err := json.Unmarshal(data, &payload); err != nil {
		return payload, ErrInvalidCursor
	}
	if payload.Sort == "" || payload.ID == "" {
		return payload, ErrInvalidCursor
	}
	return payload, nil
}

// decodeBase64 依次尝试常见的 base64 变体。
func decodeBase64(value string) ([]byte, error) {
	if data, err := base64.RawStdEncoding.DecodeString(value); err == nil {
		return data, nil
	}
	if data, err := base64.StdEncoding.DecodeString(value); err == nil {
		return data, nil
	}
	if data, err := base64.RawURLEncoding.DecodeString(value); err == nil {
		return data, nil
	}
	return base64.URLEncoding.DecodeString(value)
}

// searchTerms 归一化关键词，按整串做子串匹配。
func searchTerms(value string) []string {
	term := strings.ToLower(strings.TrimSpace(value))
	if term == "" {
		return nil
	}
	return []string{term}
}

// containsAll 判断关键词串是否包含全部词项。
func containsAll(haystack string, terms []string) bool {
	for _, term := range terms {
		if !strings.Contains(haystack, term) {
			return false
		}
	}
	return true
}

// resolveSort 归一化排序方式，未知取值回退到 name。
func resolveSort(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case SortAdded, "date_created", "datecreated", "created":
		return SortAdded
	case SortYear, "production_year", "productionyear":
		return SortYear
	default:
		return SortName
	}
}

// resolveOrder 归一化排序方向，默认 asc。
func resolveOrder(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "desc", "descending":
		return "desc"
	default:
		return "asc"
	}
}

// resolveLimit 归一化分页大小。
func resolveLimit(value int) int {
	if value <= 0 {
		return DefaultLimit
	}
	if value > MaxLimit {
		return MaxLimit
	}
	return value
}
