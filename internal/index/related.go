package index

import (
	"sort"
	"strings"

	"vfast/internal/model"
)

// 相似度加成：共同演员权重更高，系列与工作室只作为补充信号。
const (
	seriesSimilarityBonus = 0.5
	studioSimilarityBonus = 0.25
)

// RelatedResult 是条目详情页需要的关联信息。
type RelatedResult struct {
	// Item 是查询的条目本身；条目不存在时为零值。
	Item model.Item `json:"item"`
	// People 是条目上的人物关联。
	People []model.ItemPerson `json:"people"`
	// SimilarItems 是按相似度降序排列的条目。
	SimilarItems []model.Item `json:"similar_items"`
	// SimilarPeople 是与条目人物有共同作品的人物。
	SimilarPeople []model.Person `json:"similar_people"`
}

// Related 返回条目详情页的关联信息。
//
// 相似条目以共同演员为主：先取条目演员中参与条目最少的一位作为稀有锚点，
// 候选集合为该演员的作品；共同演员按 1/参与条目数 加权，再叠加同系列、
// 同工作室加成。结果排除条目自身。
func (ix *Index) Related(itemID string, limit int) RelatedResult {
	result := RelatedResult{}
	item, ok := ix.Item(itemID)
	if !ok {
		return result
	}
	result.Item = item
	result.People = item.People

	if _, hasFeature := ix.usableFeature(item); hasFeature {
		results := ix.Similar(itemID, limit)
		result.SimilarItems = make([]model.Item, 0, len(results))
		for _, candidate := range results {
			result.SimilarItems = append(result.SimilarItems, candidate.Item)
		}
	} else if actors := ix.actorsOf(item); len(actors) > 0 {
		// 锚点必须是"在别的条目里也出现过"的演员；只有本片一部作品的
		// 演员无法提供候选集合，不能作为锚点。
		anchor := ""
		anchorCount := 0
		for _, actor := range actors {
			count := len(ix.actorItems[actor])
			if count <= 1 {
				continue
			}
			if anchor == "" || count < anchorCount {
				anchor = actor
				anchorCount = count
			}
		}
		if anchor != "" {
			targetActors := make(map[string]struct{}, len(actors))
			for _, actor := range actors {
				targetActors[actor] = struct{}{}
			}
			targetStudios := studioSet(item)
			targetSeries := strings.TrimSpace(item.Series)

			type candidate struct {
				id     string
				score  float64
				shared int
			}
			candidates := make([]candidate, 0, len(ix.actorItems[anchor]))
			for _, candidateID := range ix.actorItems[anchor] {
				if candidateID == itemID {
					continue
				}
				other, ok := ix.Item(candidateID)
				if !ok {
					continue
				}
				shared := 0
				score := 0.0
				for _, actor := range ix.actorsOf(other) {
					if _, ok := targetActors[actor]; !ok {
						continue
					}
					shared++
					frequency := len(ix.actorItems[actor])
					if frequency <= 0 {
						frequency = 1
					}
					score += 1.0 / float64(frequency)
				}
				if shared == 0 {
					continue
				}
				if targetSeries != "" && strings.EqualFold(targetSeries, strings.TrimSpace(other.Series)) {
					score += seriesSimilarityBonus
				}
				if sharesAny(targetStudios, studioSet(other)) {
					score += studioSimilarityBonus
				}
				candidates = append(candidates, candidate{id: candidateID, score: score, shared: shared})
			}
			sort.Slice(candidates, func(i, j int) bool {
				if candidates[i].score != candidates[j].score {
					return candidates[i].score > candidates[j].score
				}
				if candidates[i].shared != candidates[j].shared {
					return candidates[i].shared > candidates[j].shared
				}
				return candidates[i].id < candidates[j].id
			})
			if limit > 0 && len(candidates) > limit {
				candidates = candidates[:limit]
			}
			result.SimilarItems = make([]model.Item, 0, len(candidates))
			for _, candidate := range candidates {
				if other, ok := ix.Item(candidate.id); ok {
					result.SimilarItems = append(result.SimilarItems, other)
				}
			}
		}
	}

	seed := make([]string, 0, len(item.People))
	exclude := make(map[string]struct{}, len(item.People))
	for _, ref := range item.People {
		if ref.PersonID == "" {
			continue
		}
		if _, ok := exclude[ref.PersonID]; ok {
			continue
		}
		exclude[ref.PersonID] = struct{}{}
		seed = append(seed, ref.PersonID)
	}
	result.SimilarPeople = ix.similarPeople(seed, exclude, limit)
	return result
}

// PersonItems 返回人物参与的全部条目，跨库聚合，按年份与名称升序。
func (ix *Index) PersonItems(personID string, limit int) []model.Item {
	ids := ix.personItems[personID]
	items := make([]model.Item, 0, len(ids))
	for _, id := range ids {
		if item, ok := ix.Item(id); ok {
			items = append(items, item)
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].ProductionYear != items[j].ProductionYear {
			return items[i].ProductionYear < items[j].ProductionYear
		}
		if items[i].Name != items[j].Name {
			return items[i].Name < items[j].Name
		}
		return items[i].ID < items[j].ID
	})
	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}
	return items
}

// SimilarPeople 返回与该人物共同作品最多的人物。
//
// 共同作品数降序；数量相同时，作品总数更少的人物优先。
func (ix *Index) SimilarPeople(personID string, limit int) []model.Person {
	if _, ok := ix.Person(personID); !ok {
		return nil
	}
	exclude := map[string]struct{}{personID: {}}
	return ix.similarPeople([]string{personID}, exclude, limit)
}

// similarPeople 统计与种子人物有共同作品的人。
func (ix *Index) similarPeople(seed []string, exclude map[string]struct{}, limit int) []model.Person {
	items := make(map[string]struct{})
	for _, personID := range seed {
		for _, itemID := range ix.personItems[personID] {
			items[itemID] = struct{}{}
		}
	}

	shared := make(map[string]int)
	for itemID := range items {
		item, ok := ix.Item(itemID)
		if !ok {
			continue
		}
		seen := make(map[string]struct{}, len(item.People))
		for _, ref := range item.People {
			if ref.PersonID == "" {
				continue
			}
			if _, ok := exclude[ref.PersonID]; ok {
				continue
			}
			if _, ok := seen[ref.PersonID]; ok {
				continue
			}
			seen[ref.PersonID] = struct{}{}
			shared[ref.PersonID]++
		}
	}

	type candidate struct {
		person model.Person
		shared int
		works  int
	}
	candidates := make([]candidate, 0, len(shared))
	for personID, count := range shared {
		person, ok := ix.Person(personID)
		if !ok {
			continue
		}
		candidates = append(candidates, candidate{
			person: person,
			shared: count,
			works:  len(ix.personItems[personID]),
		})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].shared != candidates[j].shared {
			return candidates[i].shared > candidates[j].shared
		}
		if candidates[i].works != candidates[j].works {
			return candidates[i].works < candidates[j].works
		}
		if candidates[i].person.Name != candidates[j].person.Name {
			return candidates[i].person.Name < candidates[j].person.Name
		}
		return candidates[i].person.ID < candidates[j].person.ID
	})
	if limit > 0 && len(candidates) > limit {
		candidates = candidates[:limit]
	}
	people := make([]model.Person, 0, len(candidates))
	for _, candidate := range candidates {
		people = append(people, candidate.person)
	}
	return people
}

// actorsOf 返回条目上的演员 ID，按首次出现顺序去重。
func (ix *Index) actorsOf(item model.Item) []string {
	actors := make([]string, 0, len(item.People))
	seen := make(map[string]struct{}, len(item.People))
	for _, ref := range item.People {
		if ref.PersonID == "" || !isActor(ref) {
			continue
		}
		if _, ok := seen[ref.PersonID]; ok {
			continue
		}
		seen[ref.PersonID] = struct{}{}
		actors = append(actors, ref.PersonID)
	}
	return actors
}

// studioSet 返回条目工作室的归一化集合。
func studioSet(item model.Item) map[string]struct{} {
	set := make(map[string]struct{}, len(item.Studios))
	for _, studio := range item.Studios {
		key := normalizeValue(studio)
		if key != "" {
			set[key] = struct{}{}
		}
	}
	return set
}

// sharesAny 判断两个集合是否有交集。
func sharesAny(left, right map[string]struct{}) bool {
	for key := range left {
		if _, ok := right[key]; ok {
			return true
		}
	}
	return false
}
