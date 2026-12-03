package index

import (
	"sort"
	"strconv"
	"strings"

	"vfast/internal/model"
)

// ValueCount 是一个聚合取值及其条目数。
type ValueCount struct {
	Value string `json:"value"`
	Count int    `json:"count"`
}

// Values 返回指定维度的聚合结果。
//
// kind 支持 genres、tags、studios、years；结果按计数降序，
// 计数相同时按名称升序。years 的 Value 是年份的字符串形式。
func (ix *Index) Values(kind string) []ValueCount {
	var labels map[string]string
	counts := make(map[string]int)

	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "genres", "genre":
		labels = ix.genreLabels
		for key, set := range ix.genreBits {
			counts[key] = set.count()
		}
	case "tags", "tag":
		labels = ix.tagLabels
		for key, set := range ix.tagBits {
			counts[key] = set.count
		}
	case "studios", "studio":
		labels = ix.studioLabels
		for key, set := range ix.studioBits {
			counts[key] = set.count
		}
	case "years", "year":
		for year, set := range ix.yearBits {
			counts[strconv.Itoa(year)] = set.count()
		}
	default:
		return nil
	}

	values := make([]ValueCount, 0, len(counts))
	for key, count := range counts {
		value := key
		if labels != nil {
			if label, ok := labels[key]; ok {
				value = label
			}
		}
		values = append(values, ValueCount{Value: value, Count: count})
	}
	sort.Slice(values, func(i, j int) bool {
		if values[i].Count != values[j].Count {
			return values[i].Count > values[j].Count
		}
		return values[i].Value < values[j].Value
	})
	return values
}

// Changes 返回 updated_at 大于 since 的条目，按更新时间升序。
func (ix *Index) Changes(since int64) []model.Item {
	if ix == nil || len(ix.updatedOrder) == 0 {
		return []model.Item{}
	}
	start := sort.Search(len(ix.updatedOrder), func(i int) bool {
		return ix.items[ix.updatedOrder[i]].UpdatedAt > since
	})
	changed := make([]model.Item, 0, len(ix.updatedOrder)-start)
	for _, ordinal := range ix.updatedOrder[start:] {
		changed = append(changed, ix.items[ordinal])
	}
	return changed
}

// Incomplete 返回至少缺失一个元数据字段的条目。
//
// 缺失字段越多越靠前；缺失数量相同时按名称、ID 升序。
func (ix *Index) Incomplete(limit int) []model.Item {
	if ix == nil || len(ix.incompleteOrder) == 0 {
		return []model.Item{}
	}
	n := len(ix.incompleteOrder)
	if limit > 0 && limit < n {
		n = limit
	}
	items := make([]model.Item, 0, n)
	for _, ordinal := range ix.incompleteOrder[:n] {
		items = append(items, ix.items[ordinal])
	}
	return items
}
