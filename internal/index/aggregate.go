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
	return ix.ValuesFiltered(kind, Query{})
}

// ValuesFiltered returns aggregate values for the items matching q. The
// dimensions are counted once per item, matching the unfiltered behavior.
func (ix *Index) ValuesFiltered(kind string, q Query) []ValueCount {
	var labels map[string]string
	counts := make(map[string]int)
	seen := make(map[string]struct{})
	add := func(value string) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		key := normalizeValue(value)
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		counts[key]++
	}
	reset := func() {
		clear(seen)
	}

	normalizedKind := strings.ToLower(strings.TrimSpace(kind))
	switch normalizedKind {
	case "genres", "genre":
		labels = ix.genreLabels
	case "tags", "tag":
		labels = ix.tagLabels
	case "studios", "studio":
		labels = ix.studioLabels
	case "years", "year":
	default:
		return nil
	}
	ix.ForEachMatch(q, func(item *model.Item) bool {
		reset()
		switch normalizedKind {
		case "genres", "genre":
			for _, value := range item.Genres {
				add(value)
			}
		case "tags", "tag":
			for _, value := range item.Tags {
				add(value)
			}
		case "studios", "studio":
			for _, value := range item.Studios {
				add(value)
			}
		case "years", "year":
			if item.ProductionYear > 0 {
				add(strconv.Itoa(item.ProductionYear))
			}
		}
		return true
	})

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
		if ix.removed.contains(ordinal) {
			continue
		}
		changed = append(changed, ix.items[ordinal])
	}
	return changed
}

// ChangesInclusive returns items updated at or after the supplied Unix second.
// Legacy clients that only understand seconds get duplicates rather than
// silently missing another write in the same second.
func (ix *Index) ChangesInclusive(since int64) []model.Item {
	if ix == nil {
		return []model.Item{}
	}
	changed := make([]model.Item, 0)
	for position, item := range ix.items {
		if ix.removed.contains(position) {
			continue
		}
		if item.UpdatedAt >= since {
			changed = append(changed, item)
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

// ChangesAfterRevision returns items whose monotonic change revision is
// strictly greater than revision. The revision is unique per item write, so
// repeated updates in the same second cannot be skipped.
func (ix *Index) ChangesAfterRevision(revision int64) []model.Item {
	if ix == nil {
		return []model.Item{}
	}
	changed := make([]model.Item, 0)
	for position, item := range ix.items {
		if ix.removed.contains(position) {
			continue
		}
		if itemChangeRevision(item) > revision {
			changed = append(changed, item)
		}
	}
	sort.Slice(changed, func(i, j int) bool {
		left, right := itemChangeRevision(changed[i]), itemChangeRevision(changed[j])
		if left != right {
			return left < right
		}
		return changed[i].ID < changed[j].ID
	})
	return changed
}

// LatestChangeRevision returns the greatest revision visible in this snapshot.
func (ix *Index) LatestChangeRevision() int64 {
	if ix == nil {
		return 0
	}
	latest := int64(0)
	for position, item := range ix.items {
		if ix.removed.contains(position) {
			continue
		}
		if revision := itemChangeRevision(item); revision > latest {
			latest = revision
		}
	}
	return latest
}

func itemChangeRevision(item model.Item) int64 {
	return item.ChangeRevision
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
