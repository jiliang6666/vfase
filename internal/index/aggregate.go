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
		for key, ids := range ix.byGenre {
			counts[key] = len(ids)
		}
	case "tags", "tag":
		labels = ix.tagLabels
		for key, ids := range ix.byTag {
			counts[key] = len(ids)
		}
	case "studios", "studio":
		labels = ix.studioLabels
		for key, ids := range ix.byStudio {
			counts[key] = len(ids)
		}
	case "years", "year":
		for year, ids := range ix.byYear {
			counts[strconv.Itoa(year)] = len(ids)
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
	changed := make([]model.Item, 0)
	for position := range ix.items {
		if ix.items[position].UpdatedAt > since {
			changed = append(changed, ix.items[position])
		}
	}
	sort.Slice(changed, func(i, j int) bool {
		if changed[i].UpdatedAt != changed[j].UpdatedAt {
			return changed[i].UpdatedAt < changed[j].UpdatedAt
		}
		return changed[i].ID < changed[j].ID
	})
	return changed
}

// Incomplete 返回至少缺失一个元数据字段的条目。
//
// 缺失字段越多越靠前；缺失数量相同时按名称、ID 升序。
func (ix *Index) Incomplete(limit int) []model.Item {
	type incompleteItem struct {
		item    model.Item
		missing int
	}
	entries := make([]incompleteItem, 0)
	for position := range ix.items {
		missing := len(model.MissingFields(ix.items[position]))
		if missing == 0 {
			continue
		}
		entries = append(entries, incompleteItem{item: ix.items[position], missing: missing})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].missing != entries[j].missing {
			return entries[i].missing > entries[j].missing
		}
		if entries[i].item.Name != entries[j].item.Name {
			return entries[i].item.Name < entries[j].item.Name
		}
		return entries[i].item.ID < entries[j].item.ID
	})
	if limit > 0 && len(entries) > limit {
		entries = entries[:limit]
	}
	items := make([]model.Item, 0, len(entries))
	for _, entry := range entries {
		items = append(items, entry.item)
	}
	return items
}
