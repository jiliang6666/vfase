// Package index 提供 vfast 的内存查询索引。
//
// 索引在一次扫描结束后整体构建，构建完成后只读；所有查询都在内存中完成，
// 不访问 catalog.db。倒排索引承担过滤与聚合，预排序序列承担排序，
// 分页游标记录条目 ID 与排序键，翻页开销与页深度无关。
package index

import (
	"context"
	"crypto/sha256"
	"fmt"
	"math"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"vfast/internal/feature"
	"vfast/internal/model"
)

// 排序方式，取值见 Query.Sort。
const (
	// SortName 按 sort_name 排序，缺失时回退 name，再回退条目 ID。
	SortName = "name"
	// SortAdded 按 date_created 排序，缺失时回退 updated_at。
	SortAdded = "added"
	// SortYear 按 production_year 排序。
	SortYear     = "year"
	SortRating   = "rating"
	SortRuntime  = "runtime"
	SortIndex    = "index"
	SortPremiere = "premiere"
	SortRandom   = "random"
)

var itemSortKinds = [...]string{SortName, SortAdded, SortYear, SortRating, SortRuntime, SortIndex, SortPremiere, SortRandom}

// 分页默认值与上限。
const (
	// DefaultLimit 是未指定 limit 时每页条数。
	DefaultLimit = 50
	// MaxLimit 是单页条数上限，超出的请求会被截断。
	MaxLimit = 500
)

// versionCounter 是全局自增的索引版本号，用于识别游标与索引是否同步。
var versionCounter atomic.Uint64

// buildCounter 记录完整索引构建次数，用于回归验证增量补丁没有退化为全量重建。
var buildCounter atomic.Uint64

// Stats 描述索引规模。
type Stats struct {
	// Items 是条目总数。
	Items int `json:"items"`
	// People 是人物总数。
	People int `json:"people"`
	// Libraries 是出现过的媒体库数量。
	Libraries int `json:"libraries"`
	// Types 是条目类型分布。
	Types map[string]int `json:"types"`
	// Analyzed 是具备有效零模型特征的条目数。
	Analyzed int `json:"analyzed"`
}

// sortEntry 是预排序序列的一项：排序键与条目 ID。
//
// 时间与年份使用定宽数字串，字典序即数值序；ID 作为次级键，保证全序，
// 并且与条目一一对应，游标才能按 (键, ID) 二分定位。
type sortEntry struct {
	key     string
	id      string
	ordinal int
}

// Index 是不可变的内存索引快照。
//
// Build 之后的索引不再修改，查询侧无需加锁；增量变更通过写时复制生成
// 新快照再原子替换指针。删除条目使用 tombstone，超过阈值后自动压缩。
type Index struct {
	version uint64

	items       []model.Item
	itemIndex   map[string]int
	people      []model.Person
	personIndex map[string]int

	bitWords        int
	libraryBits     map[string]bitset
	typeBits        map[string]bitset
	yearBits        map[int]bitset
	genreBits       map[string]bitset
	tagBits         map[string]*postingBits
	studioBits      map[string]*postingBits
	personBits      map[string]*postingBits
	actorBits       map[string]*postingBits
	seriesBits      map[string]bitset
	featureBits     bitset
	removed         bitset
	tagNorm2        []float64
	genreNorm2      []float64
	itemTagsNorm    [][]string
	itemGenresNorm  [][]string
	itemActorsNorm  [][]string
	itemStudiosNorm [][]string
	itemSeriesNorm  []string
	itemCreatedUnix []int64
	featureSlots    []int32
	visualVectors   featureBlock
	rhythmVectors   featureBlock
	audioVectors    featureBlock
	frameHashes     phashBlock

	// personItems 是人物参与的全部条目；actorItems 只收录演员。
	personItems map[string][]string
	actorItems  map[string][]string
	personLibs  map[string]map[string]struct{}

	genreLabels  map[string]string
	tagLabels    map[string]string
	studioLabels map[string]string
	tagIDF       map[string]float64
	genreIDF     map[string]float64

	features map[string]feature.Feature
	weights  SimilarityWeights

	haystack           []string
	peopleHaystack     []string
	searchNgrams       map[uint64]*postingBits
	peopleSearchNgrams map[uint64]*postingBits

	orders          map[string][]sortEntry
	ranks           map[string][]int
	peopleOrder     []sortEntry
	peopleRanks     map[string]int
	lookupPaths     map[string][]int
	lookupValues    map[string][]int
	lookupBaseCode  map[string][]int
	lookupProvider  map[string][]int
	updatedOrder    []int
	incompleteOrder []int

	contentTitleKeys []string
	contentSummary   ContentStats
	contentByLibrary map[string]ContentStats
	recommendCache   *recommendCache

	stats Stats
}

// Build 构建一个新的只读索引。
//
// 同 ID 的条目以最后一次出现的为准；每次 Build 都会让版本号自增，
// 客户端可以据此识别过期游标。
func Build(items []model.Item, people []model.Person) *Index {
	return BuildWithFeatures(items, people, nil)
}

// BuildWithFeatures 构建带视频特征的内存索引。
func BuildWithFeatures(items []model.Item, people []model.Person, features []feature.Feature) *Index {
	ix, _ := BuildWithFeaturesContext(context.Background(), items, people, features)
	return ix
}

// BuildWithFeaturesContext 与 BuildWithFeatures 相同，但允许在长构建中取消。
// 取消时返回 nil 索引，调用方不得发布半成品。
func BuildWithFeaturesContext(ctx context.Context, items []model.Item, people []model.Person, features []feature.Feature) (*Index, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	buildCounter.Add(1)
	ix := &Index{
		version:            versionCounter.Add(1),
		itemIndex:          make(map[string]int, len(items)),
		personIndex:        make(map[string]int, len(people)),
		libraryBits:        make(map[string]bitset),
		typeBits:           make(map[string]bitset),
		yearBits:           make(map[int]bitset),
		genreBits:          make(map[string]bitset),
		tagBits:            make(map[string]*postingBits),
		studioBits:         make(map[string]*postingBits),
		personBits:         make(map[string]*postingBits),
		actorBits:          make(map[string]*postingBits),
		seriesBits:         make(map[string]bitset),
		personItems:        make(map[string][]string),
		actorItems:         make(map[string][]string),
		personLibs:         make(map[string]map[string]struct{}),
		genreLabels:        make(map[string]string),
		tagLabels:          make(map[string]string),
		studioLabels:       make(map[string]string),
		tagIDF:             make(map[string]float64),
		genreIDF:           make(map[string]float64),
		features:           make(map[string]feature.Feature),
		weights:            DefaultSimilarityWeights().Normalized(),
		searchNgrams:       make(map[uint64]*postingBits),
		peopleSearchNgrams: make(map[uint64]*postingBits),
		orders:             make(map[string][]sortEntry, 3),
		ranks:              make(map[string][]int, 3),
		recommendCache:     newRecommendCache(),
	}

	for _, value := range features {
		if value.ItemID != "" {
			ix.features[value.ItemID] = value
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// 目录条目按 ID 去重，后写入的覆盖先写入的。
	itemMap := make(map[string]model.Item, len(items))
	for _, item := range items {
		itemMap[item.ID] = item
	}
	ix.items = make([]model.Item, 0, len(itemMap))
	for _, item := range itemMap {
		ix.items = append(ix.items, item)
	}
	sort.Slice(ix.items, func(i, j int) bool { return ix.items[i].ID < ix.items[j].ID })
	ix.bitWords = bitsetWords(len(ix.items))
	ix.removed = makeBitset(len(ix.items))
	ix.haystack = make([]string, len(ix.items))
	ix.itemTagsNorm = make([][]string, len(ix.items))
	ix.itemGenresNorm = make([][]string, len(ix.items))
	ix.itemActorsNorm = make([][]string, len(ix.items))
	ix.itemStudiosNorm = make([][]string, len(ix.items))
	ix.itemSeriesNorm = make([]string, len(ix.items))
	ix.itemCreatedUnix = make([]int64, len(ix.items))
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	personMap := make(map[string]model.Person, len(people))
	for _, person := range people {
		personMap[person.ID] = person
	}
	ix.people = make([]model.Person, 0, len(personMap))
	for _, person := range personMap {
		ix.people = append(ix.people, person)
	}
	sort.Slice(ix.people, func(i, j int) bool { return ix.people[i].ID < ix.people[j].ID })
	ix.peopleHaystack = make([]string, len(ix.people))
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	libraries := make(map[string]struct{})
	types := make(map[string]int)
	ngramScratch := make(map[uint64]struct{}, 128)

	for position := range ix.items {
		if position%256 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		item := &ix.items[position]
		id := item.ID
		ix.itemIndex[id] = position

		if item.LibraryID != "" {
			ensureStringBitset(ix.libraryBits, item.LibraryID, ix.bitWords).set(position)
			libraries[item.LibraryID] = struct{}{}
		}
		if item.Type != "" {
			key := normalizeValue(item.Type)
			ensureStringBitset(ix.typeBits, key, ix.bitWords).set(position)
			types[item.Type]++
		}
		if item.ProductionYear > 0 {
			set := ix.yearBits[item.ProductionYear]
			if set == nil {
				set = makeBitset(len(ix.items))
				ix.yearBits[item.ProductionYear] = set
			}
			set.set(position)
		}
		seenGenres := make(map[string]struct{}, len(item.Genres))
		for _, genre := range item.Genres {
			key := normalizeValue(genre)
			if key == "" {
				continue
			}
			if _, ok := seenGenres[key]; ok {
				continue
			}
			seenGenres[key] = struct{}{}
			ensureStringBitset(ix.genreBits, key, ix.bitWords).set(position)
			if _, ok := ix.genreLabels[key]; !ok {
				ix.genreLabels[key] = strings.TrimSpace(genre)
			}
		}
		seenTags := make(map[string]struct{}, len(item.Tags))
		for _, tag := range item.Tags {
			key := normalizeValue(tag)
			if key == "" {
				continue
			}
			if _, ok := seenTags[key]; ok {
				continue
			}
			seenTags[key] = struct{}{}
			addPosting(ix.tagBits, key, position)
			if _, ok := ix.tagLabels[key]; !ok {
				ix.tagLabels[key] = strings.TrimSpace(tag)
			}
		}
		seenStudios := make(map[string]struct{}, len(item.Studios))
		for _, studio := range item.Studios {
			key := normalizeValue(studio)
			if key == "" {
				continue
			}
			if _, ok := seenStudios[key]; ok {
				continue
			}
			seenStudios[key] = struct{}{}
			addPosting(ix.studioBits, key, position)
			if _, ok := ix.studioLabels[key]; !ok {
				ix.studioLabels[key] = strings.TrimSpace(studio)
			}
		}
		if series := normalizeValue(item.Series); series != "" {
			ensureStringBitset(ix.seriesBits, series, ix.bitWords).set(position)
		}
		seenPeople := make(map[string]struct{}, len(item.People))
		seenActors := make(map[string]struct{}, len(item.People))
		for _, ref := range item.People {
			if ref.PersonID == "" {
				continue
			}
			if _, ok := seenPeople[ref.PersonID]; !ok {
				seenPeople[ref.PersonID] = struct{}{}
				ix.personItems[ref.PersonID] = append(ix.personItems[ref.PersonID], id)
				addPosting(ix.personBits, ref.PersonID, position)
			}
			if isActor(ref) {
				if _, ok := seenActors[ref.PersonID]; !ok {
					seenActors[ref.PersonID] = struct{}{}
					ix.actorItems[ref.PersonID] = append(ix.actorItems[ref.PersonID], id)
					addPosting(ix.actorBits, ref.PersonID, position)
				}
			}
			if item.LibraryID != "" {
				libs := ix.personLibs[ref.PersonID]
				if libs == nil {
					libs = make(map[string]struct{})
					ix.personLibs[ref.PersonID] = libs
				}
				libs[item.LibraryID] = struct{}{}
			}
		}
		ix.haystack[position] = buildHaystack(item)
		ix.itemTagsNorm[position], ix.itemGenresNorm[position], ix.itemActorsNorm[position], ix.itemStudiosNorm[position], ix.itemSeriesNorm[position], ix.itemCreatedUnix[position] = precomputeItemNormalizedSlices(item, ix)
		clear(ngramScratch)
		extractNgrams(buildItemSearchText(item), ngramScratch)
		for gram := range ngramScratch {
			addPosting(ix.searchNgrams, gram, position)
		}
	}

	for position := range ix.people {
		person := &ix.people[position]
		ix.personIndex[person.ID] = position
		ix.peopleHaystack[position] = strings.ToLower(person.Name + " " + person.OriginalName)
		clear(ngramScratch)
		extractNgrams(buildPersonSearchText(person), ngramScratch)
		for gram := range ngramScratch {
			addPosting(ix.peopleSearchNgrams, gram, position)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	ix.buildOrders()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ix.buildPeopleOrder()
	ix.buildLookupTables()
	ix.buildAggregateOrders()
	ix.buildContentSummaries()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	compactPostings(ix.tagBits, ix.bitWords)
	compactPostings(ix.studioBits, ix.bitWords)
	compactPostings(ix.personBits, ix.bitWords)
	compactPostings(ix.actorBits, ix.bitWords)
	compactPostings(ix.searchNgrams, ix.bitWords)
	compactPostings(ix.peopleSearchNgrams, bitsetWords(len(ix.people)))
	ix.buildFeatureIDF()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ix.buildSimilarityVectors()
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	ix.stats = Stats{
		Items:     len(ix.items),
		People:    len(ix.people),
		Libraries: len(libraries),
		Types:     types,
	}
	for position, item := range ix.items {
		if position%256 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		if value, ok := ix.features[item.ID]; ok && value.Matches(item) {
			ix.stats.Analyzed++
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return ix, nil
}

// buildFeatureIDF 为标签与题材计算平滑 IDF，稀有标签获得更高权重。
func (ix *Index) buildFeatureIDF() {
	itemCount := float64(ix.stats.Items)
	if itemCount == 0 {
		itemCount = float64(len(ix.items) - ix.removed.count())
	}
	clear(ix.tagIDF)
	clear(ix.genreIDF)
	for key, set := range ix.tagBits {
		ix.tagIDF[key] = math.Log((itemCount+1)/(float64(set.count)+1)) + 1
	}
	for key, set := range ix.genreBits {
		ix.genreIDF[key] = math.Log((itemCount+1)/(float64(set.count())+1)) + 1
	}
	ix.tagNorm2 = make([]float64, len(ix.items))
	ix.genreNorm2 = make([]float64, len(ix.items))
	for position := range ix.items {
		if ix.removed.contains(position) {
			continue
		}
		ix.tagNorm2[position] = weightedNorm2(ix.items[position].Tags, ix.tagIDF)
		ix.genreNorm2[position] = weightedNorm2(ix.items[position].Genres, ix.genreIDF)
	}
}

// buildOrders 生成各排序方式的预排序序列与名次表。
func (ix *Index) buildOrders() {
	for _, kind := range itemSortKinds {
		entries := make([]sortEntry, len(ix.items))
		for position := range ix.items {
			entries[position] = sortEntry{
				key:     ix.sortKey(kind, &ix.items[position]),
				id:      ix.items[position].ID,
				ordinal: position,
			}
		}
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].key != entries[j].key {
				return entries[i].key < entries[j].key
			}
			return entries[i].id < entries[j].id
		})
		ranks := make([]int, len(entries))
		for position := range entries {
			ranks[entries[position].ordinal] = position
		}
		ix.orders[kind] = entries
		ix.ranks[kind] = ranks
	}
}

// buildPeopleOrder 生成按姓名排序的人物序列。
func (ix *Index) buildPeopleOrder() {
	entries := make([]sortEntry, len(ix.people))
	for position := range ix.people {
		entries[position] = sortEntry{
			key: personSortKey(ix.people[position]),
			id:  ix.people[position].ID,
		}
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].key != entries[j].key {
			return entries[i].key < entries[j].key
		}
		return entries[i].id < entries[j].id
	})
	ix.peopleOrder = entries
	ix.peopleRanks = make(map[string]int, len(entries))
	for position := range entries {
		ix.peopleRanks[entries[position].id] = position
	}
}

// Len 返回存活条目总数。
func (ix *Index) Len() int { return ix.stats.Items }

// Version 返回索引版本号，每次 Build 自增。
func (ix *Index) Version() uint64 { return ix.version }

// Stats 返回索引规模统计。
func (ix *Index) Stats() Stats {
	types := make(map[string]int, len(ix.stats.Types))
	for key, count := range ix.stats.Types {
		types[key] = count
	}
	return Stats{
		Items:     ix.stats.Items,
		People:    ix.stats.People,
		Libraries: ix.stats.Libraries,
		Types:     types,
		Analyzed:  ix.stats.Analyzed,
	}
}

// Item 按 ID 返回条目。
func (ix *Index) Item(id string) (model.Item, bool) {
	position, ok := ix.itemIndex[id]
	if !ok {
		return model.Item{}, false
	}
	return ix.items[position], true
}

// ItemPtr 按 ID 返回只读条目指针，避免热路径上的整结构体拷贝。调用方不得修改返回对象。
func (ix *Index) ItemPtr(id string) (*model.Item, bool) {
	if ix == nil {
		return nil, false
	}
	position, ok := ix.itemIndex[id]
	if !ok {
		return nil, false
	}
	return &ix.items[position], true
}

// Feature 按条目 ID 返回特征。
func (ix *Index) Feature(id string) (feature.Feature, bool) {
	value, ok := ix.features[id]
	return value, ok
}

// Person 按 ID 返回人物。
func (ix *Index) Person(id string) (model.Person, bool) {
	position, ok := ix.personIndex[id]
	if !ok {
		return model.Person{}, false
	}
	return ix.people[position], true
}

// PersonHasType reports whether a person is credited with any of the given
// item-person roles. Actor lookup uses the compact actor posting set.
func (ix *Index) PersonHasType(id string, types ...string) bool {
	for _, kind := range types {
		if strings.EqualFold(strings.TrimSpace(kind), model.RoleActor) {
			if len(ix.actorItems[id]) > 0 {
				return true
			}
			continue
		}
		for _, item := range ix.PersonItems(id, 0) {
			for _, credit := range item.People {
				if credit.PersonID == id && strings.EqualFold(credit.Type, kind) {
					return true
				}
			}
		}
	}
	return false
}

// sortKey 返回条目在指定排序方式下的排序键。
func (ix *Index) sortKey(kind string, item *model.Item) string {
	switch kind {
	case SortAdded:
		return addedKey(item)
	case SortYear:
		return yearKey(item)
	case SortRating:
		rating := item.CommunityRating
		if math.IsNaN(rating) || rating <= 0 {
			rating = 0
		}
		return fmt.Sprintf("%016x", math.Float64bits(rating))
	case SortRuntime:
		return fmt.Sprintf("%020d", max(0, item.RuntimeTicks))
	case SortIndex:
		season, episode := -1, -1
		if item.SeasonNumber != nil {
			season = *item.SeasonNumber
		}
		if item.EpisodeNumber != nil {
			episode = *item.EpisodeNumber
		}
		return fmt.Sprintf("%020d:%020d", max(-1, season)+1, max(-1, episode)+1)
	case SortPremiere:
		if seconds, ok := parseTime(item.PremiereDate); ok {
			return fmt.Sprintf("%020d", seconds)
		}
		return strings.Repeat("0", 20)
	case SortRandom:
		return fmt.Sprintf("%x", sha256.Sum256([]byte(item.ID)))
	default:
		return nameKey(item)
	}
}

// entryKey 返回指定条目的排序键，用于生成游标。
func (ix *Index) entryKey(kind, id string) string {
	position, ok := ix.itemIndex[id]
	if !ok {
		return ""
	}
	return ix.sortKey(kind, &ix.items[position])
}

// nameKey 是名称排序键：sort_name 缺失时回退 name，再回退条目 ID。
func nameKey(item *model.Item) string {
	value := strings.TrimSpace(item.SortName)
	if value == "" {
		value = strings.TrimSpace(item.Name)
	}
	if value == "" {
		value = item.ID
	}
	return strings.ToLower(value)
}

// addedKey 是加入时间排序键：date_created 缺失或无法解析时回退 updated_at。
func addedKey(item *model.Item) string {
	if seconds, ok := parseTime(item.DateCreated); ok {
		return fmt.Sprintf("%020d", seconds)
	}
	if item.UpdatedAt > 0 {
		return fmt.Sprintf("%020d", item.UpdatedAt)
	}
	return strings.Repeat("0", 20)
}

// yearKey 是年份排序键，年份缺失时排在最前。
func yearKey(item *model.Item) string {
	if item.ProductionYear <= 0 {
		return "00000000"
	}
	return fmt.Sprintf("%08d", item.ProductionYear)
}

// personSortKey 是人物排序键，姓名缺失时回退人物 ID。
func personSortKey(person model.Person) string {
	value := strings.TrimSpace(person.Name)
	if value == "" {
		value = person.ID
	}
	return strings.ToLower(value)
}

// timeLayouts 是可接受的日期格式，兼容 NFO 与 sidecar 的常见写法。
var timeLayouts = []string{
	time.RFC3339Nano,
	time.RFC3339,
	"2006-01-02T15:04:05",
	"2006-01-02 15:04:05",
	"2006-01-02",
}

// parseTime 解析时间字符串，失败时返回 false。
func parseTime(value string) (int64, bool) {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0, false
	}
	for _, layout := range timeLayouts {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.Unix(), true
		}
	}
	return 0, false
}

// normalizeValue 归一化维度取值（类型、标签、工作室）。
func normalizeValue(value string) string {
	return strings.ToLower(strings.TrimSpace(value))
}

// ensureStringBitset 返回键对应的位图，不存在时按条目总数创建。
func ensureStringBitset(values map[string]bitset, key string, words int) bitset {
	set := values[key]
	if set == nil {
		set = make(bitset, words)
		values[key] = set
	}
	return set
}

// isActor 判断条目上的人物关联是否为演员。
func isActor(ref model.ItemPerson) bool {
	if ref.Type != "" {
		return strings.EqualFold(ref.Type, model.RoleActor)
	}
	return strings.EqualFold(ref.Role, model.RoleActor)
}

// buildHaystack 构造条目检索用的关键词串：名称、原名与演员名。
func buildHaystack(item *model.Item) string {
	var builder strings.Builder
	builder.WriteString(item.Name)
	builder.WriteByte(' ')
	builder.WriteString(item.OriginalTitle)
	for _, ref := range item.People {
		if isActor(ref) {
			builder.WriteByte(' ')
			builder.WriteString(ref.Name)
		}
	}
	return strings.ToLower(builder.String())
}
