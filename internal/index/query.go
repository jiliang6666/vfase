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
	// Types 限定多个条目类型，多个取值取并集；为空表示不限。
	// 与 Type 同时设置时两者取并集，保持旧字段兼容。
	Types []string `json:"types,omitempty"`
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
	Cursor   string                   `json:"cursor,omitempty"`
	Offset   int                      `json:"offset,omitempty"`
	IDs      []string                 `json:"ids,omitempty"`
	Match    func(*model.Item) bool   `json:"-"`
	OrderKey func(*model.Item) string `json:"-"`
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
	Cursor string                   `json:"cursor,omitempty"`
	Match  func(*model.Person) bool `json:"-"`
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
	if q.OrderKey != nil {
		customSort := strings.ToLower(strings.TrimSpace(q.Sort))
		if customSort == "" {
			customSort = "played"
		}
		kind = customSort
		entries = make([]sortEntry, 0, len(ix.items))
		for position := range ix.items {
			if !ix.removed.contains(position) {
				entries = append(entries, sortEntry{key: q.OrderKey(&ix.items[position]), id: ix.items[position].ID, ordinal: position})
			}
		}
		sort.Slice(entries, func(first, second int) bool {
			if entries[first].key != entries[second].key {
				return entries[first].key < entries[second].key
			}
			return entries[first].id < entries[second].id
		})
		ranks = make([]int, len(ix.items))
		for position, entry := range entries {
			ranks[entry.ordinal] = position
		}
	}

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
			page.Total = ix.stats.Items
		} else {
			page.Total = set.count()
		}
	}
	if minRank > maxRank {
		return page, nil
	}

	ordered := ix.orderedMatches(entries, ranks, set, minRank, maxRank, descending, limit, max(0, q.Offset))
	if len(ordered) > limit {
		lastOrdinal := ordered[limit-1]
		lastRank := ranks[lastOrdinal]
		next, err := encodeCursor(cursorPayload{
			Sort:    kind,
			Key:     entries[lastRank].key,
			ID:      entries[lastRank].id,
			Version: ix.version,
		})
		if err != nil {
			return Page{}, err
		}
		page.NextCursor = next
		ordered = ordered[:limit]
	}
	page.Items = make([]model.Item, 0, len(ordered))
	for _, ordinal := range ordered {
		page.Items = append(page.Items, ix.items[ordinal])
	}
	return page, nil
}

// AllItems returns a copy of all indexed items in stable ID order.
func (ix *Index) AllItems() []model.Item {
	if ix == nil {
		return nil
	}
	out := make([]model.Item, 0, ix.stats.Items)
	for position := range ix.items {
		if ix.removed.contains(position) {
			continue
		}
		out = append(out, ix.items[position])
	}
	return out
}

// AllPeople returns a copy of all indexed people in stable ID order.
func (ix *Index) AllPeople() []model.Person {
	if ix == nil {
		return nil
	}
	return append([]model.Person(nil), ix.people...)
}

// ForEachItem 只读遍历内存索引中的条目，避免不必要的整库切片拷贝；回调返回 false 时提前终止。
func (ix *Index) ForEachItem(fn func(*model.Item) bool) {
	if ix == nil || fn == nil {
		return
	}
	for position := range ix.items {
		if ix.removed.contains(position) {
			continue
		}
		if !fn(&ix.items[position]) {
			return
		}
	}
}

// ForEachMatch 只读遍历满足查询条件的条目，按条目 ID 升序访问。
//
// 过滤条件直接编译成位图，命中的条目从位图展开；只有完全不加过滤时
// 才退化为遍历全部条目，不会先复制整库切片。回调返回 false 时提前终止。
func (ix *Index) ForEachMatch(q Query, fn func(*model.Item) bool) {
	if ix == nil || fn == nil {
		return
	}
	set := ix.matchItems(q)
	if set == nil {
		ix.ForEachItem(fn)
		return
	}
	stopped := false
	set.forEach(func(ordinal int) {
		if stopped || ordinal < 0 || ordinal >= len(ix.items) {
			return
		}
		if ix.removed.contains(ordinal) {
			return
		}
		if !fn(&ix.items[ordinal]) {
			stopped = true
		}
	})
}

// ForEachPerson 只读遍历内存索引中的人物，避免整切片拷贝。
func (ix *Index) ForEachPerson(fn func(*model.Person) bool) {
	if ix == nil || fn == nil {
		return
	}
	for position := range ix.people {
		if !fn(&ix.people[position]) {
			return
		}
	}
}

// orderedMatches 返回名次区间内命中的条目 ordinal，按名次排序。
//
// 命中集合较小时遍历打开的位，再按紧凑名次表排序；命中集合较大时
// 直接扫描预排序序列并用 ordinal 做位测试，避免为整库查询排序。
func (ix *Index) orderedMatches(entries []sortEntry, ranks []int, set bitset, minRank, maxRank int, descending bool, limit, offset int) []int {
	// 多取一条用于判断是否还有下一页，避免把整个剩余序列都扫一遍。
	want := limit + 1
	var ordered []int
	if offset > maxRank-minRank {
		return nil
	}
	if set == nil {
		if descending {
			maxRank -= offset
		} else {
			minRank += offset
		}
		offset = 0
	}
	if set == nil || set.count()*2 > len(ix.items) {
		ordered = make([]int, 0, want)
		if descending {
			for position := maxRank; position >= minRank && len(ordered) < want; position-- {
				ordinal := entries[position].ordinal
				if set != nil && !set.contains(ordinal) {
					continue
				}
				if offset > 0 {
					offset--
					continue
				}
				ordered = append(ordered, ordinal)
			}
			return ordered
		}
		for position := minRank; position <= maxRank && len(ordered) < want; position++ {
			ordinal := entries[position].ordinal
			if set != nil && !set.contains(ordinal) {
				continue
			}
			if offset > 0 {
				offset--
				continue
			}
			ordered = append(ordered, ordinal)
		}
		return ordered
	} else {
		if offset >= set.count() {
			return nil
		}
		ordered = make([]int, 0, min(set.count(), want))
		set.forEach(func(ordinal int) {
			rank := ranks[ordinal]
			if rank < minRank || rank > maxRank {
				return
			}
			ordered = append(ordered, ordinal)
		})
		sort.Slice(ordered, func(i, j int) bool {
			left, right := ranks[ordered[i]], ranks[ordered[j]]
			if descending {
				return left > right
			}
			return left < right
		})
		ordered = ordered[min(offset, len(ordered)):]
	}
	if len(ordered) > want {
		ordered = ordered[:want]
	}
	return ordered
}

// matchItems 把过滤条件编译成条目 ordinal 位图；nil 表示不加过滤。
//
// 同一维度的多个取值先取并集，不同维度之间取交集；关键词扫描也只写入
// 位图，不创建中间 ID map。
func (ix *Index) matchItems(q Query) bitset {
	words := ix.bitWords
	var result bitset
	var scratch bitset

	applySet := func(set bitset) {
		if result == nil {
			result = make(bitset, words)
			if set != nil {
				copy(result, set)
			}
			return
		}
		if set == nil {
			clear(result)
			return
		}
		result.intersect(set)
	}
	applyUnion := func(fill func(bitset)) {
		if scratch == nil {
			scratch = make(bitset, words)
		} else {
			clear(scratch)
		}
		fill(scratch)
		applySet(scratch)
	}

	if len(q.LibraryIDs) > 0 {
		applyUnion(func(set bitset) {
			for _, library := range q.LibraryIDs {
				set.union(ix.libraryBits[library])
			}
		})
	}
	if q.Type != "" || len(q.Types) > 0 {
		applyUnion(func(set bitset) {
			if q.Type != "" {
				set.union(ix.typeBits[normalizeValue(q.Type)])
			}
			for _, itemType := range q.Types {
				set.union(ix.typeBits[normalizeValue(itemType)])
			}
		})
	}
	if len(q.Years) > 0 {
		applyUnion(func(set bitset) {
			for _, year := range q.Years {
				set.union(ix.yearBits[year])
			}
		})
	}
	if len(q.Genres) > 0 {
		applyUnion(func(set bitset) {
			for _, genre := range q.Genres {
				set.union(ix.genreBits[normalizeValue(genre)])
			}
		})
	}
	if len(q.Tags) > 0 {
		applyUnion(func(set bitset) {
			for _, tag := range q.Tags {
				ix.tagBits[normalizeValue(tag)].unionInto(set)
			}
		})
	}
	if len(q.Studios) > 0 {
		applyUnion(func(set bitset) {
			for _, studio := range q.Studios {
				ix.studioBits[normalizeValue(studio)].unionInto(set)
			}
		})
	}
	if q.PersonID != "" {
		applyUnion(func(set bitset) {
			ix.personBits[q.PersonID].unionInto(set)
		})
	}
	if len(q.IDs) > 0 {
		applyUnion(func(set bitset) {
			for _, id := range q.IDs {
				if position, ok := ix.itemIndex[id]; ok {
					set.set(position)
				}
			}
		})
	}
	if terms := searchTerms(q.Query); len(terms) > 0 {
		if gramSet, used := matchNgrams(ix.searchNgrams, len(ix.items), strings.ToLower(strings.TrimSpace(q.Query))); used {
			applySet(gramSet)
			result.forEach(func(position int) {
				if ix.removed.contains(position) || !containsAll(ix.haystack[position], terms) {
					result.clear(position)
				}
			})
		} else if result != nil {
			result.forEach(func(position int) {
				if ix.removed.contains(position) || !containsAll(ix.haystack[position], terms) {
					result.clear(position)
				}
			})
		} else {
			applyUnion(func(set bitset) {
				for position := range ix.items {
					if ix.removed.contains(position) {
						continue
					}
					if containsAll(ix.haystack[position], terms) {
						set.set(position)
					}
				}
			})
		}
	}
	if q.Match != nil {
		if result == nil {
			result = make(bitset, words)
			for position := range ix.items {
				if !ix.removed.contains(position) && q.Match(&ix.items[position]) {
					result.set(position)
				}
			}
		} else {
			result.forEach(func(position int) {
				if !q.Match(&ix.items[position]) {
					result.clear(position)
				}
			})
		}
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
		if gramSet, used := matchNgrams(ix.peopleSearchNgrams, len(ix.people), strings.ToLower(strings.TrimSpace(q.Query))); used {
			gramSet.forEach(func(position int) {
				if position >= 0 && position < len(ix.people) && containsAll(ix.peopleHaystack[position], terms) {
					ids = append(ids, ix.people[position].ID)
				}
			})
		} else {
			for position := range ix.people {
				if containsAll(ix.peopleHaystack[position], terms) {
					ids = append(ids, ix.people[position].ID)
				}
			}
		}
		apply(ids)
	}
	if q.Match != nil {
		if result == nil {
			result = make(map[string]struct{})
			for position := range ix.people {
				if q.Match(&ix.people[position]) {
					result[ix.people[position].ID] = struct{}{}
				}
			}
		} else {
			for id := range result {
				if position, ok := ix.personIndex[id]; !ok || !q.Match(&ix.people[position]) {
					delete(result, id)
				}
			}
		}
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

// encodeCursor 把游标载荷序列化为不透明 URL 安全字符串。
func encodeCursor(payload cursorPayload) (string, error) {
	data, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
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

// decodeBase64 依次尝试常见的 base64 变体；同时兼容查询参数未转义 '+' 被解码为空格的旧游标。
func decodeBase64(value string) ([]byte, error) {
	if data, err := base64.RawURLEncoding.DecodeString(value); err == nil {
		return data, nil
	}
	if data, err := base64.URLEncoding.DecodeString(value); err == nil {
		return data, nil
	}
	if data, err := base64.RawStdEncoding.DecodeString(value); err == nil {
		return data, nil
	}
	if data, err := base64.StdEncoding.DecodeString(value); err == nil {
		return data, nil
	}
	if strings.Contains(value, " ") {
		fixed := strings.ReplaceAll(value, " ", "+")
		if data, err := base64.RawStdEncoding.DecodeString(fixed); err == nil {
			return data, nil
		}
		return base64.StdEncoding.DecodeString(fixed)
	}
	return nil, ErrInvalidCursor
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
	case SortRating, SortRuntime, SortIndex, SortPremiere, SortRandom:
		return strings.ToLower(strings.TrimSpace(value))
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
