package index

import (
	"path/filepath"
	"sort"
	"strings"

	"vfast/internal/feature"
	"vfast/internal/model"
)

// CleanLookupPath 归一化查找使用的文件路径，保留盘符或根斜杠且忽略大小写差异由调用方索引处理。
func CleanLookupPath(raw string) string {
	cleaned := filepath.Clean(strings.TrimSpace(raw))
	if cleaned == "." {
		return ""
	}
	return cleaned
}

func (ix *Index) buildLookupTables() {
	ix.lookupPaths = make(map[string][]int, len(ix.items))
	ix.lookupValues = make(map[string][]int, len(ix.items))
	ix.lookupBaseCode = make(map[string][]int, len(ix.items))
	ix.lookupProvider = make(map[string][]int, len(ix.items))

	for position := range ix.items {
		item := &ix.items[position]
		seenPath := make(map[string]struct{}, 2+len(item.Sources))
		addPath := func(value string) {
			value = CleanLookupPath(value)
			if value == "" {
				return
			}
			if _, exists := seenPath[value]; exists {
				return
			}
			seenPath[value] = struct{}{}
			ix.lookupPaths[value] = append(ix.lookupPaths[value], position)
		}
		addPath(item.Path)
		for _, source := range item.Sources {
			addPath(source.Path)
		}

		seenValue := make(map[string]struct{}, len(item.ProviderIDs))
		for key, value := range item.ProviderIDs {
			key, value = strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(value)
			if key == "" || value == "" {
				continue
			}
			lowerValue := strings.ToLower(value)
			if _, exists := seenValue[lowerValue]; !exists {
				seenValue[lowerValue] = struct{}{}
				ix.lookupValues[lowerValue] = append(ix.lookupValues[lowerValue], position)
			}
			pair := key + "\x00" + lowerValue
			ix.lookupProvider[pair] = append(ix.lookupProvider[pair], position)
		}

		seenCode := make(map[string]struct{}, 2+2*len(item.Sources))
		addCode := func(value string) {
			value = strings.ToLower(strings.TrimSpace(value))
			if value == "" {
				return
			}
			if _, exists := seenCode[value]; exists {
				return
			}
			seenCode[value] = struct{}{}
			ix.lookupBaseCode[value] = append(ix.lookupBaseCode[value], position)
		}
		base := filepath.Base(item.Path)
		addCode(base)
		addCode(strings.TrimSuffix(base, filepath.Ext(base)))
		for _, source := range item.Sources {
			base = filepath.Base(source.Path)
			addCode(base)
			addCode(strings.TrimSuffix(base, filepath.Ext(base)))
		}
	}
}

func (ix *Index) buildAggregateOrders() {
	updated := make([]int, len(ix.items))
	type incompleteEntry struct {
		ordinal int
		missing int
	}
	incomplete := make([]incompleteEntry, 0)
	for position := range ix.items {
		updated[position] = position
		if missing := len(model.MissingFields(ix.items[position])); missing > 0 {
			incomplete = append(incomplete, incompleteEntry{ordinal: position, missing: missing})
		}
	}
	sort.Slice(updated, func(i, j int) bool {
		left, right := &ix.items[updated[i]], &ix.items[updated[j]]
		if left.UpdatedAt != right.UpdatedAt {
			return left.UpdatedAt < right.UpdatedAt
		}
		return left.ID < right.ID
	})
	sort.Slice(incomplete, func(i, j int) bool {
		if incomplete[i].missing != incomplete[j].missing {
			return incomplete[i].missing > incomplete[j].missing
		}
		left, right := &ix.items[incomplete[i].ordinal], &ix.items[incomplete[j].ordinal]
		if left.Name != right.Name {
			return left.Name < right.Name
		}
		return left.ID < right.ID
	})
	ix.updatedOrder = updated
	ix.incompleteOrder = make([]int, len(incomplete))
	for i, entry := range incomplete {
		ix.incompleteOrder[i] = entry.ordinal
	}
}

// LookupPath 返回匹配规范路径的条目切片。
func (ix *Index) LookupPath(raw string) []model.Item {
	if ix == nil {
		return nil
	}
	cleaned := CleanLookupPath(raw)
	if cleaned == "" {
		return nil
	}
	return ix.itemsAt(ix.lookupPaths[cleaned])
}

// LookupProviderIDs 返回同时匹配 query 内全部 provider_id 键值对的条目。
func (ix *Index) LookupProviderIDs(query map[string]string) []model.Item {
	if ix == nil || len(query) == 0 {
		return nil
	}
	lists := make([][]int, 0, len(query))
	for key, value := range query {
		pair := strings.ToLower(strings.TrimSpace(key)) + "\x00" + strings.ToLower(strings.TrimSpace(value))
		positions := ix.lookupProvider[pair]
		if len(positions) == 0 {
			return nil
		}
		lists = append(lists, positions)
	}
	sort.Slice(lists, func(i, j int) bool { return len(lists[i]) < len(lists[j]) })
	matched := append([]int(nil), lists[0]...)
	for _, other := range lists[1:] {
		matched = intersectSortedInts(matched, other)
		if len(matched) == 0 {
			return nil
		}
	}
	return ix.itemsAt(matched)
}

// LookupCode 返回匹配外部编码或文件名的条目。
func (ix *Index) LookupCode(code string) []model.Item {
	if ix == nil {
		return nil
	}
	code = strings.ToLower(strings.TrimSpace(code))
	if code == "" {
		return nil
	}
	if positions := ix.lookupValues[code]; len(positions) > 0 {
		return ix.itemsAt(positions)
	}
	return ix.itemsAt(ix.lookupBaseCode[code])
}

func (ix *Index) itemsAt(positions []int) []model.Item {
	if len(positions) == 0 {
		return nil
	}
	out := make([]model.Item, len(positions))
	for i, pos := range positions {
		out[i] = ix.items[pos]
	}
	return out
}

func intersectSortedInts(a, b []int) []int {
	out := a[:0]
	i, j := 0, 0
	for i < len(a) && j < len(b) {
		switch {
		case a[i] == b[j]:
			out = append(out, a[i])
			i++
			j++
		case a[i] < b[j]:
			i++
		default:
			j++
		}
	}
	return out
}

// Mutation 描述一次索引变更：Upsert 非空时写入条目，DeleteID 非空时删除条目，
// Person 非空时写入人物资料，FeaturesSet 为 true 时替换全部特征。
//
// 同一批次内按切片顺序应用；同一项的 Upsert 优先于 DeleteID。
type Mutation struct {
	Upsert      *model.Item
	DeleteID    string
	Person      *model.Person
	Features    []feature.Feature
	FeaturesSet bool
}

// WithMutations 在一份现有快照上应用一批变更并生成新快照。
//
// 条目更新只替换受影响的 Item、倒排位图、排序条目、聚合序列与查找表；
// 删除使用 tombstone，避免重排全部 ordinal。插入或 tombstone 过多时回退
// 一次完整构建。并发写回可以在服务层合并成一批，摊薄不可变容器复制成本。
func (ix *Index) WithMutations(mutations []Mutation) *Index {
	if len(mutations) == 0 {
		return ix
	}
	return ix.withMutations(mutations)
}

// WithUpsertedItem 基于现有内存索引增量替换或插入一条目，避免访问数据库全量重建。
func (ix *Index) WithUpsertedItem(item model.Item) *Index {
	return ix.WithMutations([]Mutation{{Upsert: &item}})
}

// WithDeletedItem 用 tombstone 从内存索引快照中隐藏指定条目及关联特征。
func (ix *Index) WithDeletedItem(itemID string) *Index {
	if ix == nil {
		return nil
	}
	if _, ok := ix.itemIndex[itemID]; !ok {
		return ix
	}
	return ix.WithMutations([]Mutation{{DeleteID: itemID}})
}

// WithUpsertedPerson 增量更新单个人物资料。
func (ix *Index) WithUpsertedPerson(person model.Person) *Index {
	if ix == nil {
		return BuildWithFeatures(nil, []model.Person{person}, nil)
	}
	view := *ix
	view.version = versionCounter.Add(1)
	view.recommendCache = newRecommendCache()
	view.people = append([]model.Person(nil), ix.people...)
	view.personIndex = cloneMap(ix.personIndex)
	if position, ok := view.personIndex[person.ID]; ok {
		old := view.people[position]
		view.people[position] = person
		view.peopleHaystack = append([]string(nil), ix.peopleHaystack...)
		view.peopleHaystack[position] = strings.ToLower(person.Name + " " + person.OriginalName)
		oldText := buildPersonSearchText(&old)
		newText := buildPersonSearchText(&person)
		if oldText != newText {
			view.peopleSearchNgrams = cloneMap(ix.peopleSearchNgrams)
			updatePostingMembership(view.peopleSearchNgrams, ngramSetForText(oldText), ngramSetForText(newText), position)
		}
	} else {
		view.people = append(view.people, person)
		sort.Slice(view.people, func(i, j int) bool { return view.people[i].ID < view.people[j].ID })
		view.personIndex = make(map[string]int, len(view.people))
		view.peopleHaystack = make([]string, len(view.people))
		view.peopleSearchNgrams = make(map[uint64]*postingBits)
		ngramScratch := make(map[uint64]struct{}, 64)
		for position := range view.people {
			p := &view.people[position]
			view.personIndex[p.ID] = position
			view.peopleHaystack[position] = strings.ToLower(p.Name + " " + p.OriginalName)
			clear(ngramScratch)
			extractNgrams(buildPersonSearchText(p), ngramScratch)
			for gram := range ngramScratch {
				addPosting(view.peopleSearchNgrams, gram, position)
			}
		}
		compactPostings(view.peopleSearchNgrams, bitsetWords(len(view.people)))
	}
	view.buildPeopleOrder()
	view.stats.People = len(view.people)
	return &view
}

// WithUpdatedFeatures 增量更新特征集合（无需重查 catalog.db）。
func (ix *Index) WithUpdatedFeatures(features []feature.Feature) *Index {
	if ix == nil {
		return nil
	}
	view := *ix
	view.version = versionCounter.Add(1)
	view.recommendCache = newRecommendCache()
	view.features = make(map[string]feature.Feature, len(features))
	for _, value := range features {
		if value.ItemID != "" {
			view.features[value.ItemID] = value
		}
	}
	view.buildSimilarityVectors()
	view.recomputeAnalyzed()
	return &view
}
