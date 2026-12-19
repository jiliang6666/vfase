package index

import (
	"maps"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"vfast/internal/feature"
	"vfast/internal/model"
)

type incrementalState struct {
	plan            mutationPlan
	people          map[string]model.Person
	peopleDirty     bool
	similarityDirty bool
	featureIDFDirty bool
	genreKeys       map[string]struct{}
	tagKeys         map[string]struct{}
	studioKeys      map[string]struct{}
}

type mutationPlan struct {
	items           bool
	itemIndex       bool
	removed         bool
	people          bool
	libraryBits     bool
	typeBits        bool
	yearBits        bool
	genreBits       bool
	seriesBits      bool
	tagBits         bool
	studioBits      bool
	personBits      bool
	actorBits       bool
	personItems     bool
	actorItems      bool
	personLibs      bool
	genreLabels     bool
	tagLabels       bool
	studioLabels    bool
	featureIDF      bool
	features        bool
	haystack        bool
	searchNgrams    bool
	lookupPaths     bool
	lookupValues    bool
	lookupCodes     bool
	lookupProviders bool
	orders          map[string]struct{}
	updatedOrder    bool
	incompleteOrder bool
	contentStats    bool
	itemTagsNorm    bool
	itemGenresNorm  bool
	itemActorsNorm  bool
	itemStudiosNorm bool
	itemSeriesNorm  bool
	itemCreatedUnix bool
	statsTypes      bool

	personItemsKeys    map[string]struct{}
	actorItemsKeys     map[string]struct{}
	lookupPathKeys     map[string]struct{}
	lookupValueKeys    map[string]struct{}
	lookupCodeKeys     map[string]struct{}
	lookupProviderKeys map[string]struct{}
}

func (ix *Index) withMutations(mutations []Mutation) *Index {
	if ix == nil {
		return buildIndexFromMutations(nil, mutations)
	}
	if view, ok := ix.withFeatureAndPeopleMutations(mutations); ok {
		return view
	}
	if ix.mutationsNeedRebuild(mutations) {
		return ix.rebuildWithMutations(mutations)
	}
	plan := ix.planMutations(mutations)
	view := ix.cloneForIncremental(plan)
	state := &incrementalState{
		plan:       plan,
		genreKeys:  make(map[string]struct{}),
		tagKeys:    make(map[string]struct{}),
		studioKeys: make(map[string]struct{}),
	}
	if plan.people {
		state.people = make(map[string]model.Person, len(view.people))
		for _, person := range view.people {
			state.people[person.ID] = person
		}
	}
	for _, mutation := range mutations {
		if mutation.FeaturesSet {
			view.features = make(map[string]feature.Feature, len(mutation.Features))
			for _, value := range mutation.Features {
				if value.ItemID != "" {
					view.features[value.ItemID] = value
				}
			}
			state.similarityDirty = true
		}
		if mutation.Person != nil {
			state.people[mutation.Person.ID] = *mutation.Person
			state.peopleDirty = true
		}
		if mutation.DeleteID != "" {
			view.applyItemDelete(mutation.DeleteID, state)
		}
		if mutation.Upsert != nil {
			view.applyItemUpdate(*mutation.Upsert, state)
		}
	}
	view.finishIncremental(state)
	if view.shouldCompact() {
		return view.compact()
	}
	return view
}

func (ix *Index) withFeatureAndPeopleMutations(mutations []Mutation) (*Index, bool) {
	var features []feature.Feature
	featuresSet := false
	people := make([]model.Person, 0)
	for _, mutation := range mutations {
		if mutation.Upsert != nil || mutation.DeleteID != "" {
			return nil, false
		}
		if mutation.FeaturesSet {
			features, featuresSet = mutation.Features, true
		}
		if mutation.Person != nil {
			people = append(people, *mutation.Person)
		}
	}
	view := ix
	if featuresSet {
		view = view.WithUpdatedFeatures(features)
	}
	for _, person := range people {
		view = view.WithUpsertedPerson(person)
	}
	return view, true
}

func (ix *Index) mutationsNeedRebuild(mutations []Mutation) bool {
	live := make(map[string]bool)
	for _, mutation := range mutations {
		if mutation.DeleteID != "" {
			itemLive, seen := live[mutation.DeleteID]
			if !seen {
				position, ok := ix.itemIndex[mutation.DeleteID]
				itemLive = ok && !ix.removed.contains(position)
			}
			if itemLive {
				live[mutation.DeleteID] = false
			}
		}
		if mutation.Upsert != nil {
			itemLive, seen := live[mutation.Upsert.ID]
			if !seen {
				position, ok := ix.itemIndex[mutation.Upsert.ID]
				itemLive = ok && !ix.removed.contains(position)
			}
			if !itemLive {
				return true
			}
			live[mutation.Upsert.ID] = true
		}
	}
	return false
}

func (ix *Index) rebuildWithMutations(mutations []Mutation) *Index {
	return buildIndexFromMutations(ix, mutations)
}

func buildIndexFromMutations(base *Index, mutations []Mutation) *Index {
	items := make(map[string]model.Item)
	people := make(map[string]model.Person)
	features := make(map[string]feature.Feature)
	weights := DefaultSimilarityWeights().Normalized()
	if base != nil {
		for position := range base.items {
			if !base.removed.contains(position) {
				item := base.items[position]
				items[item.ID] = item
			}
		}
		for _, person := range base.people {
			people[person.ID] = person
		}
		for id, value := range base.features {
			features[id] = value
		}
		weights = base.weights
	}
	for _, mutation := range mutations {
		if !mutation.FeaturesSet {
			continue
		}
		features = make(map[string]feature.Feature, len(mutation.Features))
		for _, value := range mutation.Features {
			if value.ItemID != "" {
				features[value.ItemID] = value
			}
		}
	}
	for _, mutation := range mutations {
		if mutation.DeleteID != "" {
			delete(items, mutation.DeleteID)
			delete(features, mutation.DeleteID)
		}
		if mutation.Person != nil {
			people[mutation.Person.ID] = *mutation.Person
		}
		if mutation.Upsert == nil {
			continue
		}
		item := *mutation.Upsert
		items[item.ID] = item
		for _, ref := range item.People {
			if ref.PersonID == "" {
				continue
			}
			person, exists := people[ref.PersonID]
			if exists {
				person.Name = ref.Name
				people[ref.PersonID] = person
				continue
			}
			people[ref.PersonID] = model.Person{ID: ref.PersonID, Name: ref.Name, UpdatedAt: item.UpdatedAt}
		}
	}
	itemList := make([]model.Item, 0, len(items))
	for _, item := range items {
		itemList = append(itemList, item)
	}
	personList := make([]model.Person, 0, len(people))
	for _, person := range people {
		personList = append(personList, person)
	}
	featureList := make([]feature.Feature, 0, len(features))
	for _, value := range features {
		featureList = append(featureList, value)
	}
	return BuildWithFeatures(itemList, personList, featureList).WithSimilarityWeights(weights)
}

func (ix *Index) cloneForIncremental(plan mutationPlan) *Index {
	view := *ix
	view.version = versionCounter.Add(1)
	view.recommendCache = newRecommendCache()
	if plan.items {
		view.items = append([]model.Item(nil), ix.items...)
	}
	if plan.itemIndex {
		view.itemIndex = cloneMap(ix.itemIndex)
	}
	if plan.libraryBits {
		view.libraryBits = cloneMap(ix.libraryBits)
	}
	if plan.typeBits {
		view.typeBits = cloneMap(ix.typeBits)
	}
	if plan.yearBits {
		view.yearBits = cloneMap(ix.yearBits)
	}
	if plan.genreBits {
		view.genreBits = cloneMap(ix.genreBits)
	}
	if plan.tagBits {
		view.tagBits = cloneMap(ix.tagBits)
	}
	if plan.studioBits {
		view.studioBits = cloneMap(ix.studioBits)
	}
	if plan.personBits {
		view.personBits = cloneMap(ix.personBits)
	}
	if plan.actorBits {
		view.actorBits = cloneMap(ix.actorBits)
	}
	if plan.seriesBits {
		view.seriesBits = cloneMap(ix.seriesBits)
	}
	if plan.removed {
		view.removed = ix.removed.clone()
	}
	if plan.personItems {
		view.personItems = cloneSliceMapKeys(ix.personItems, plan.personItemsKeys)
	}
	if plan.actorItems {
		view.actorItems = cloneSliceMapKeys(ix.actorItems, plan.actorItemsKeys)
	}
	if plan.personLibs {
		view.personLibs = cloneMap(ix.personLibs)
	}
	if plan.genreLabels {
		view.genreLabels = cloneMap(ix.genreLabels)
	}
	if plan.tagLabels {
		view.tagLabels = cloneMap(ix.tagLabels)
	}
	if plan.studioLabels {
		view.studioLabels = cloneMap(ix.studioLabels)
	}
	if plan.featureIDF {
		view.tagIDF = cloneMap(ix.tagIDF)
		view.genreIDF = cloneMap(ix.genreIDF)
	}
	if plan.features {
		view.features = cloneMap(ix.features)
	}
	if plan.haystack {
		view.haystack = append([]string(nil), ix.haystack...)
	}
	if plan.searchNgrams {
		view.searchNgrams = cloneMap(ix.searchNgrams)
	}
	if len(plan.orders) > 0 {
		view.orders = cloneOrderMapKeys(ix.orders, plan.orders)
		view.ranks = cloneMap(ix.ranks)
	}
	if plan.lookupPaths {
		view.lookupPaths = cloneSliceMapKeys(ix.lookupPaths, plan.lookupPathKeys)
	}
	if plan.lookupValues {
		view.lookupValues = cloneSliceMapKeys(ix.lookupValues, plan.lookupValueKeys)
	}
	if plan.lookupCodes {
		view.lookupBaseCode = cloneSliceMapKeys(ix.lookupBaseCode, plan.lookupCodeKeys)
	}
	if plan.lookupProviders {
		view.lookupProvider = cloneSliceMapKeys(ix.lookupProvider, plan.lookupProviderKeys)
	}
	if plan.updatedOrder {
		view.updatedOrder = append([]int(nil), ix.updatedOrder...)
	}
	if plan.incompleteOrder {
		view.incompleteOrder = append([]int(nil), ix.incompleteOrder...)
	}
	if plan.contentStats {
		view.contentTitleKeys = append([]string(nil), ix.contentTitleKeys...)
	}
	if plan.itemTagsNorm {
		view.itemTagsNorm = append([][]string(nil), ix.itemTagsNorm...)
	}
	if plan.itemGenresNorm {
		view.itemGenresNorm = append([][]string(nil), ix.itemGenresNorm...)
	}
	if plan.itemActorsNorm {
		view.itemActorsNorm = append([][]string(nil), ix.itemActorsNorm...)
	}
	if plan.itemStudiosNorm {
		view.itemStudiosNorm = append([][]string(nil), ix.itemStudiosNorm...)
	}
	if plan.itemSeriesNorm {
		view.itemSeriesNorm = append([]string(nil), ix.itemSeriesNorm...)
	}
	if plan.itemCreatedUnix {
		view.itemCreatedUnix = append([]int64(nil), ix.itemCreatedUnix...)
	}
	if plan.statsTypes {
		view.stats.Types = cloneMap(ix.stats.Types)
	}
	return &view
}

func cloneMap[K comparable, V any](values map[K]V) map[K]V {
	if values == nil {
		return nil
	}
	out := make(map[K]V, len(values))
	for key, value := range values {
		out[key] = value
	}
	return out
}

func cloneSliceMapKeys[K comparable, V any](values map[K][]V, keys map[K]struct{}) map[K][]V {
	out := cloneMap(values)
	for key := range keys {
		if value, ok := out[key]; ok {
			out[key] = append([]V(nil), value...)
		}
	}
	return out
}

func cloneOrderMapKeys(values map[string][]sortEntry, keys map[string]struct{}) map[string][]sortEntry {
	out := cloneMap(values)
	for key := range keys {
		if value, ok := out[key]; ok {
			out[key] = append([]sortEntry(nil), value...)
		}
	}
	return out
}

func (ix *Index) planMutations(mutations []Mutation) mutationPlan {
	plan := mutationPlan{orders: make(map[string]struct{})}
	shadow := make(map[string]model.Item)
	deleted := make(map[string]struct{})
	for _, mutation := range mutations {
		if mutation.DeleteID != "" {
			item, ok := ix.planCurrentItem(mutation.DeleteID, shadow, deleted)
			if ok {
				planItemDelete(&plan, item)
				delete(shadow, mutation.DeleteID)
				deleted[mutation.DeleteID] = struct{}{}
			}
		}
		if mutation.Person != nil {
			plan.people = true
		}
		if mutation.Upsert == nil {
			continue
		}
		item := *mutation.Upsert
		old, ok := ix.planCurrentItem(item.ID, shadow, deleted)
		if !ok {
			continue
		}
		planItemUpdate(&plan, ix, old, item)
		shadow[item.ID] = item
		delete(deleted, item.ID)
	}
	return plan
}

func (ix *Index) planCurrentItem(id string, shadow map[string]model.Item, deleted map[string]struct{}) (model.Item, bool) {
	if item, ok := shadow[id]; ok {
		return item, true
	}
	if _, ok := deleted[id]; ok {
		return model.Item{}, false
	}
	position, ok := ix.itemIndex[id]
	if !ok || ix.removed.contains(position) {
		return model.Item{}, false
	}
	return ix.items[position], true
}

func planItemDelete(plan *mutationPlan, item model.Item) {
	plan.itemIndex = true
	plan.removed = true
	plan.features = true
	plan.haystack = true
	plan.searchNgrams = true
	plan.libraryBits = true
	plan.typeBits = true
	plan.yearBits = true
	plan.genreBits = true
	plan.seriesBits = true
	plan.tagBits = true
	plan.studioBits = true
	plan.personBits = true
	plan.actorBits = true
	plan.personItems = true
	plan.actorItems = true
	plan.personLibs = true
	plan.genreLabels = true
	plan.tagLabels = true
	plan.studioLabels = true
	plan.featureIDF = true
	plan.updatedOrder = true
	plan.incompleteOrder = true
	plan.contentStats = true
	plan.itemTagsNorm = true
	plan.itemGenresNorm = true
	plan.itemActorsNorm = true
	plan.itemStudiosNorm = true
	plan.itemSeriesNorm = true
	plan.itemCreatedUnix = true
	plan.statsTypes = true
	for _, kind := range itemSortKinds {
		plan.orders[kind] = struct{}{}
	}
	people := itemPersonKeys(item.People, false)
	actors := itemPersonKeys(item.People, true)
	plan.personItemsKeys = unionKeyMaps(plan.personItemsKeys, people)
	plan.actorItemsKeys = unionKeyMaps(plan.actorItemsKeys, actors)
	lookup := lookupKeysForItem(item)
	plan.lookupPathKeys = unionKeyMaps(plan.lookupPathKeys, lookup.paths)
	plan.lookupValueKeys = unionKeyMaps(plan.lookupValueKeys, lookup.values)
	plan.lookupCodeKeys = unionKeyMaps(plan.lookupCodeKeys, lookup.codes)
	plan.lookupProviderKeys = unionKeyMaps(plan.lookupProviderKeys, lookup.providers)
	plan.lookupPaths = plan.lookupPaths || len(lookup.paths) > 0
	plan.lookupValues = plan.lookupValues || len(lookup.values) > 0
	plan.lookupCodes = plan.lookupCodes || len(lookup.codes) > 0
	plan.lookupProviders = plan.lookupProviders || len(lookup.providers) > 0
}

func planItemUpdate(plan *mutationPlan, ix *Index, old, item model.Item) {
	plan.items = true
	if old.LibraryID != item.LibraryID {
		plan.libraryBits = true
		plan.personLibs = true
	}
	if normalizeValue(old.Type) != normalizeValue(item.Type) {
		plan.typeBits = true
	}
	if old.Type != item.Type {
		plan.statsTypes = true
	}
	if old.ProductionYear != item.ProductionYear {
		plan.yearBits = true
	}

	if !slices.Equal(old.Genres, item.Genres) {
		oldGenres := normalizedSetKeys(old.Genres)
		newGenres := normalizedSetKeys(item.Genres)
		if !equalKeySets(oldGenres, newGenres) {
			plan.genreBits = true
			plan.itemGenresNorm = true
			plan.featureIDF = true
			plan.genreLabels = true
		}
		if !equalLabels(itemLabels(old.Genres), itemLabels(item.Genres)) {
			plan.genreLabels = true
		}
	}
	if !slices.Equal(old.Tags, item.Tags) {
		oldTags := normalizedSetKeys(old.Tags)
		newTags := normalizedSetKeys(item.Tags)
		if !equalKeySets(oldTags, newTags) {
			plan.tagBits = true
			plan.itemTagsNorm = true
			plan.featureIDF = true
			plan.tagLabels = true
		}
		if !equalLabels(itemLabels(old.Tags), itemLabels(item.Tags)) {
			plan.tagLabels = true
		}
	}
	if !slices.Equal(old.Studios, item.Studios) {
		oldStudios := normalizedSetKeys(old.Studios)
		newStudios := normalizedSetKeys(item.Studios)
		if !equalKeySets(oldStudios, newStudios) {
			plan.studioBits = true
			plan.itemStudiosNorm = true
			plan.studioLabels = true
		}
		if !equalLabels(itemLabels(old.Studios), itemLabels(item.Studios)) {
			plan.studioLabels = true
		}
	}
	if normalizeValue(old.Series) != normalizeValue(item.Series) {
		plan.seriesBits = true
		plan.itemSeriesNorm = true
	}

	if !slices.Equal(old.People, item.People) {
		oldPeople := itemPersonKeys(old.People, false)
		newPeople := itemPersonKeys(item.People, false)
		oldActors := itemPersonKeys(old.People, true)
		newActors := itemPersonKeys(item.People, true)
		if !equalKeySets(oldPeople, newPeople) {
			plan.personBits = true
			plan.personItems = true
			plan.personLibs = true
			plan.personItemsKeys = unionKeyMaps(plan.personItemsKeys, oldPeople)
			plan.personItemsKeys = unionKeyMaps(plan.personItemsKeys, newPeople)
		}
		if !equalKeySets(oldActors, newActors) {
			plan.actorBits = true
			plan.itemActorsNorm = true
			plan.actorItems = true
			plan.personLibs = true
			plan.actorItemsKeys = unionKeyMaps(plan.actorItemsKeys, oldActors)
			plan.actorItemsKeys = unionKeyMaps(plan.actorItemsKeys, newActors)
		}
	}
	if itemPeopleChanged(ix, item) {
		plan.people = true
	}

	oldHaystack := buildHaystack(&old)
	newHaystack := buildHaystack(&item)
	if oldHaystack != newHaystack {
		plan.haystack = true
	}
	if buildItemSearchText(&old) != buildItemSearchText(&item) {
		plan.searchNgrams = true
	}

	if !lookupInputsEqual(old, item) {
		oldLookup := lookupKeysForItem(old)
		newLookup := lookupKeysForItem(item)
		plan.lookupPaths, plan.lookupPathKeys = planLookupChanges(plan.lookupPaths, plan.lookupPathKeys, oldLookup.paths, newLookup.paths)
		plan.lookupValues, plan.lookupValueKeys = planLookupChanges(plan.lookupValues, plan.lookupValueKeys, oldLookup.values, newLookup.values)
		plan.lookupCodes, plan.lookupCodeKeys = planLookupChanges(plan.lookupCodes, plan.lookupCodeKeys, oldLookup.codes, newLookup.codes)
		plan.lookupProviders, plan.lookupProviderKeys = planLookupChanges(
			plan.lookupProviders, plan.lookupProviderKeys, oldLookup.providers, newLookup.providers,
		)
	}

	for _, kind := range itemSortKinds {
		if ix.sortKey(kind, &old) != ix.sortKey(kind, &item) {
			plan.orders[kind] = struct{}{}
			if kind == SortAdded {
				plan.itemCreatedUnix = true
			}
		}
	}
	if old.UpdatedAt != item.UpdatedAt {
		plan.updatedOrder = true
	}
	if incompleteOrderChanged(old, item) {
		plan.incompleteOrder = true
	}
	if contentStatsChanged(old, item) {
		plan.contentStats = true
	}
}

func planLookupChanges(planned bool, keys, oldKeys, newKeys map[string]struct{}) (bool, map[string]struct{}) {
	changes := make(map[string]struct{})
	collectKeyChanges(changes, oldKeys, newKeys)
	if len(changes) == 0 {
		return planned, keys
	}
	keys = unionKeyMaps(keys, changes)
	return true, keys
}

func unionKeyMaps[K comparable](left, right map[K]struct{}) map[K]struct{} {
	if len(right) == 0 {
		return left
	}
	if left == nil {
		left = make(map[K]struct{}, len(right))
	}
	for key := range right {
		left[key] = struct{}{}
	}
	return left
}

func equalKeySets[K comparable](left, right map[K]struct{}) bool {
	if len(left) != len(right) {
		return false
	}
	for key := range left {
		if _, ok := right[key]; !ok {
			return false
		}
	}
	return true
}

func itemLabels(values []string) map[string]string {
	labels := make(map[string]string, len(values))
	for _, value := range values {
		key := normalizeValue(value)
		if key == "" {
			continue
		}
		if _, ok := labels[key]; !ok {
			labels[key] = strings.TrimSpace(value)
		}
	}
	return labels
}

func equalLabels(left, right map[string]string) bool {
	if len(left) != len(right) {
		return false
	}
	for key, value := range left {
		if right[key] != value {
			return false
		}
	}
	return true
}

func itemPeopleChanged(ix *Index, item model.Item) bool {
	for _, ref := range item.People {
		if ref.PersonID == "" {
			continue
		}
		position, ok := ix.personIndex[ref.PersonID]
		if !ok || ix.people[position].Name != ref.Name {
			return true
		}
	}
	return false
}

func lookupInputsEqual(left, right model.Item) bool {
	if left.Path != right.Path || !maps.Equal(left.ProviderIDs, right.ProviderIDs) ||
		len(left.Sources) != len(right.Sources) {
		return false
	}
	for position := range left.Sources {
		if left.Sources[position].Path != right.Sources[position].Path {
			return false
		}
	}
	return true
}

func contentStatsChanged(old, item model.Item) bool {
	return old.LibraryID != item.LibraryID ||
		old.Type != item.Type ||
		old.Name != item.Name ||
		old.Path != item.Path ||
		old.Folder != item.Folder ||
		old.Series != item.Series ||
		old.SeriesID != item.SeriesID
}

func incompleteOrderChanged(left, right model.Item) bool {
	leftMissing, rightMissing := missingFieldCount(left), missingFieldCount(right)
	if leftMissing != rightMissing {
		return true
	}
	return rightMissing > 0 && left.Name != right.Name
}

func missingFieldCount(item model.Item) int {
	count := 0
	if item.Overview == "" {
		count++
	}
	if item.ProductionYear <= 0 {
		count++
	}
	if len(item.Images) == 0 {
		count++
	}
	if len(item.Genres) == 0 {
		count++
	}
	if len(item.People) == 0 {
		count++
	}
	if item.RuntimeTicks <= 0 {
		count++
	}
	if len(item.Studios) == 0 {
		count++
	}
	return count
}

func (ix *Index) applyItemUpdate(item model.Item, state *incrementalState) {
	position, ok := ix.itemIndex[item.ID]
	if !ok || ix.removed.contains(position) {
		return
	}
	old := ix.items[position]
	oldLibrary := singleKey(old.LibraryID)
	newLibrary := singleKey(item.LibraryID)
	oldTypes := normalizedSingleKey(old.Type)
	newTypes := normalizedSingleKey(item.Type)
	oldYears := yearKeySet(old.ProductionYear)
	newYears := yearKeySet(item.ProductionYear)
	oldGenres := normalizedSetKeys(old.Genres)
	newGenres := normalizedSetKeys(item.Genres)
	oldTags := normalizedSetKeys(old.Tags)
	newTags := normalizedSetKeys(item.Tags)
	oldStudios := normalizedSetKeys(old.Studios)
	newStudios := normalizedSetKeys(item.Studios)
	oldSeries := normalizedSingleKey(old.Series)
	newSeries := normalizedSingleKey(item.Series)
	oldPeople := itemPersonKeys(old.People, false)
	newPeople := itemPersonKeys(item.People, false)
	oldActors := itemPersonKeys(old.People, true)
	newActors := itemPersonKeys(item.People, true)

	ix.items[position] = item
	if state.plan.haystack {
		newHaystack := buildHaystack(&item)
		if buildHaystack(&old) != newHaystack {
			ix.haystack[position] = newHaystack
		}
	}
	if state.plan.searchNgrams {
		oldText := buildItemSearchText(&old)
		newText := buildItemSearchText(&item)
		if oldText != newText {
			updatePostingMembership(ix.searchNgrams, ngramSetForText(oldText), ngramSetForText(newText), position)
		}
	}
	if state.plan.contentStats && position < len(ix.contentTitleKeys) {
		if key, ok := contentTitleKey(&item); ok {
			ix.contentTitleKeys[position] = key
		} else {
			ix.contentTitleKeys[position] = ""
		}
	}
	if state.plan.itemTagsNorm && position < len(ix.itemTagsNorm) {
		if len(item.Tags) > 0 {
			ix.itemTagsNorm[position] = normalizedKeys(item.Tags)
		} else {
			ix.itemTagsNorm[position] = nil
		}
	}
	if state.plan.itemGenresNorm && position < len(ix.itemGenresNorm) {
		if len(item.Genres) > 0 {
			ix.itemGenresNorm[position] = normalizedKeys(item.Genres)
		} else {
			ix.itemGenresNorm[position] = nil
		}
	}
	if state.plan.itemActorsNorm && position < len(ix.itemActorsNorm) {
		if len(item.People) > 0 {
			ix.itemActorsNorm[position] = ix.actorsOf(item)
		} else {
			ix.itemActorsNorm[position] = nil
		}
	}
	if state.plan.itemStudiosNorm && position < len(ix.itemStudiosNorm) {
		if len(item.Studios) > 0 {
			ix.itemStudiosNorm[position] = normalizedKeys(item.Studios)
		} else {
			ix.itemStudiosNorm[position] = nil
		}
	}
	if state.plan.itemSeriesNorm && position < len(ix.itemSeriesNorm) {
		ix.itemSeriesNorm[position] = normalizeValue(item.Series)
	}
	if state.plan.itemCreatedUnix && position < len(ix.itemCreatedUnix) {
		ix.itemCreatedUnix[position] = itemCreatedUnixSeconds(&item)
	}
	if state.plan.libraryBits {
		updateBitsetMembership(ix.libraryBits, oldLibrary, newLibrary, position, ix.bitWords)
	}
	if state.plan.typeBits {
		updateBitsetMembership(ix.typeBits, oldTypes, newTypes, position, ix.bitWords)
	}
	if state.plan.yearBits {
		updateBitsetMembership(ix.yearBits, oldYears, newYears, position, ix.bitWords)
	}
	if state.plan.genreBits {
		updateBitsetMembership(ix.genreBits, oldGenres, newGenres, position, ix.bitWords)
		collectKeyChanges(state.genreKeys, oldGenres, newGenres)
	}
	if state.plan.genreLabels {
		collectLabelChanges(state.genreKeys, old.Genres, item.Genres)
	}
	if state.plan.seriesBits {
		updateBitsetMembership(ix.seriesBits, oldSeries, newSeries, position, ix.bitWords)
	}
	if state.plan.tagBits {
		updatePostingMembership(ix.tagBits, oldTags, newTags, position)
		collectKeyChanges(state.tagKeys, oldTags, newTags)
	}
	if state.plan.tagLabels {
		collectLabelChanges(state.tagKeys, old.Tags, item.Tags)
	}
	if state.plan.studioBits {
		updatePostingMembership(ix.studioBits, oldStudios, newStudios, position)
		collectKeyChanges(state.studioKeys, oldStudios, newStudios)
	}
	if state.plan.studioLabels {
		collectLabelChanges(state.studioKeys, old.Studios, item.Studios)
	}
	if state.plan.personBits {
		updatePostingMembership(ix.personBits, oldPeople, newPeople, position)
	}
	if state.plan.actorBits {
		updatePostingMembership(ix.actorBits, oldActors, newActors, position)
	}
	if state.plan.featureIDF {
		state.featureIDFDirty = true
	}

	if state.plan.personItems {
		updateStringMembership(ix.personItems, oldPeople, newPeople, item.ID)
	}
	if state.plan.actorItems {
		updateStringMembership(ix.actorItems, oldActors, newActors, item.ID)
	}
	if state.plan.personLibs && (old.LibraryID != item.LibraryID || !slices.Equal(old.People, item.People)) {
		for personID := range unionKeys(oldPeople, newPeople) {
			refreshPersonLibs(ix, personID)
		}
	}
	if state.plan.people {
		updateItemPeople(state, item)
	}

	if (state.plan.lookupPaths || state.plan.lookupValues ||
		state.plan.lookupCodes || state.plan.lookupProviders) && !lookupInputsEqual(old, item) {
		oldLookup := lookupKeysForItem(old)
		newLookup := lookupKeysForItem(item)
		if state.plan.lookupPaths {
			updateLookupPositions(ix.lookupPaths, oldLookup.paths, newLookup.paths, position)
		}
		if state.plan.lookupValues {
			updateLookupPositions(ix.lookupValues, oldLookup.values, newLookup.values, position)
		}
		if state.plan.lookupCodes {
			updateLookupPositions(ix.lookupBaseCode, oldLookup.codes, newLookup.codes, position)
		}
		if state.plan.lookupProviders {
			updateLookupPositions(ix.lookupProvider, oldLookup.providers, newLookup.providers, position)
		}
	}

	for kind := range state.plan.orders {
		if ix.sortKey(kind, &old) != ix.sortKey(kind, &item) {
			replaceItemOrderEntry(ix, kind, position, item)
		}
	}
	if state.plan.updatedOrder && old.UpdatedAt != item.UpdatedAt {
		removeOrdinal(&ix.updatedOrder, position)
		insertUpdatedOrder(ix, position)
	}
	if state.plan.incompleteOrder && incompleteOrderChanged(old, item) {
		removeOrdinal(&ix.incompleteOrder, position)
		if len(model.MissingFields(item)) > 0 {
			insertIncompleteOrder(ix, position)
		}
	}

	if state.plan.statsTypes && old.Type != item.Type {
		if old.Type != "" {
			ix.stats.Types[old.Type]--
			if ix.stats.Types[old.Type] == 0 {
				delete(ix.stats.Types, old.Type)
			}
		}
		if item.Type != "" {
			ix.stats.Types[item.Type]++
		}
	}
	if old.Fingerprint != item.Fingerprint || old.Path != item.Path ||
		old.SizeBytes != item.SizeBytes || old.MediaMtimeNS != item.MediaMtimeNS || old.Type != item.Type {
		state.similarityDirty = true
	}
}

func (ix *Index) applyItemDelete(itemID string, state *incrementalState) {
	position, ok := ix.itemIndex[itemID]
	if !ok || ix.removed.contains(position) {
		return
	}
	item := ix.items[position]
	featureValue, hadFeature := ix.features[itemID]
	wasAnalyzed := hadFeature && featureValue.Matches(item)
	genres := normalizedSetKeys(item.Genres)
	tags := normalizedSetKeys(item.Tags)
	studios := normalizedSetKeys(item.Studios)
	people := itemPersonKeys(item.People, false)
	actors := itemPersonKeys(item.People, true)

	ix.removed.set(position)
	delete(ix.itemIndex, itemID)
	if state.plan.haystack {
		ix.haystack[position] = ""
	}
	if state.plan.searchNgrams {
		updatePostingMembership(ix.searchNgrams, ngramSetForText(buildItemSearchText(&item)), nil, position)
	}
	if state.plan.contentStats && position < len(ix.contentTitleKeys) {
		ix.contentTitleKeys[position] = ""
	}
	if state.plan.itemTagsNorm && position < len(ix.itemTagsNorm) {
		ix.itemTagsNorm[position] = nil
	}
	if state.plan.itemGenresNorm && position < len(ix.itemGenresNorm) {
		ix.itemGenresNorm[position] = nil
	}
	if state.plan.itemActorsNorm && position < len(ix.itemActorsNorm) {
		ix.itemActorsNorm[position] = nil
	}
	if state.plan.itemStudiosNorm && position < len(ix.itemStudiosNorm) {
		ix.itemStudiosNorm[position] = nil
	}
	if state.plan.itemSeriesNorm && position < len(ix.itemSeriesNorm) {
		ix.itemSeriesNorm[position] = ""
	}
	if state.plan.itemCreatedUnix && position < len(ix.itemCreatedUnix) {
		ix.itemCreatedUnix[position] = 0
	}
	if state.plan.features {
		delete(ix.features, itemID)
	}
	if state.plan.libraryBits {
		updateBitsetMembership(ix.libraryBits, singleKey(item.LibraryID), nil, position, ix.bitWords)
	}
	if state.plan.typeBits {
		updateBitsetMembership(ix.typeBits, normalizedSingleKey(item.Type), nil, position, ix.bitWords)
	}
	if state.plan.yearBits {
		updateBitsetMembership(ix.yearBits, yearKeySet(item.ProductionYear), nil, position, ix.bitWords)
	}
	if state.plan.genreBits {
		updateBitsetMembership(ix.genreBits, genres, nil, position, ix.bitWords)
		collectKeyChanges(state.genreKeys, genres, nil)
	}
	if state.plan.seriesBits {
		updateBitsetMembership(ix.seriesBits, normalizedSingleKey(item.Series), nil, position, ix.bitWords)
	}
	if state.plan.tagBits {
		updatePostingMembership(ix.tagBits, tags, nil, position)
		collectKeyChanges(state.tagKeys, tags, nil)
	}
	if state.plan.studioBits {
		updatePostingMembership(ix.studioBits, studios, nil, position)
		collectKeyChanges(state.studioKeys, studios, nil)
	}
	if state.plan.personBits {
		updatePostingMembership(ix.personBits, people, nil, position)
	}
	if state.plan.actorBits {
		updatePostingMembership(ix.actorBits, actors, nil, position)
	}
	if state.plan.featureIDF {
		state.featureIDFDirty = true
	}
	if wasAnalyzed {
		state.similarityDirty = true
	}

	if state.plan.personItems {
		updateStringMembership(ix.personItems, people, nil, itemID)
	}
	if state.plan.actorItems {
		updateStringMembership(ix.actorItems, actors, nil, itemID)
	}
	if state.plan.personLibs {
		for personID := range people {
			refreshPersonLibs(ix, personID)
		}
	}
	if state.plan.lookupPaths || state.plan.lookupValues ||
		state.plan.lookupCodes || state.plan.lookupProviders {
		oldLookup := lookupKeysForItem(item)
		if state.plan.lookupPaths {
			updateLookupPositions(ix.lookupPaths, oldLookup.paths, nil, position)
		}
		if state.plan.lookupValues {
			updateLookupPositions(ix.lookupValues, oldLookup.values, nil, position)
		}
		if state.plan.lookupCodes {
			updateLookupPositions(ix.lookupBaseCode, oldLookup.codes, nil, position)
		}
		if state.plan.lookupProviders {
			updateLookupPositions(ix.lookupProvider, oldLookup.providers, nil, position)
		}
	}
	for kind := range state.plan.orders {
		removeItemOrderEntry(ix, kind, position)
	}
	if state.plan.updatedOrder {
		removeOrdinal(&ix.updatedOrder, position)
	}
	if state.plan.incompleteOrder {
		removeOrdinal(&ix.incompleteOrder, position)
	}

	ix.stats.Items--
	if wasAnalyzed && ix.stats.Analyzed > 0 {
		ix.stats.Analyzed--
	}
	if state.plan.statsTypes && item.Type != "" {
		ix.stats.Types[item.Type]--
		if ix.stats.Types[item.Type] == 0 {
			delete(ix.stats.Types, item.Type)
		}
	}
}

func (ix *Index) finishIncremental(state *incrementalState) {
	if state.featureIDFDirty {
		ix.buildFeatureIDF()
	}
	for key := range state.genreKeys {
		ix.refreshGenreLabel(key)
	}
	for key := range state.tagKeys {
		ix.refreshTagLabel(key)
	}
	for key := range state.studioKeys {
		ix.refreshStudioLabel(key)
	}
	if len(state.plan.orders) > 0 {
		ix.rebuildRanks(state.plan.orders)
	}
	if state.peopleDirty {
		ix.rebuildPeople(state.people)
	}
	if state.plan.contentStats {
		ix.recomputeContentSummariesFromKeys()
	}
	if state.similarityDirty {
		ix.buildSimilarityVectors()
		ix.recomputeAnalyzed()
	}
	ix.stats.Libraries = len(ix.libraryBits)
}

func (ix *Index) rebuildRanks(kinds map[string]struct{}) {
	for kind := range kinds {
		entries := ix.orders[kind]
		ranks := make([]int, len(ix.items))
		for position, entry := range entries {
			ranks[entry.ordinal] = position
		}
		ix.ranks[kind] = ranks
	}
}

func (ix *Index) rebuildPeople(people map[string]model.Person) {
	ix.people = make([]model.Person, 0, len(people))
	for _, person := range people {
		ix.people = append(ix.people, person)
	}
	sort.Slice(ix.people, func(i, j int) bool { return ix.people[i].ID < ix.people[j].ID })
	ix.personIndex = make(map[string]int, len(ix.people))
	ix.peopleHaystack = make([]string, len(ix.people))
	ix.peopleSearchNgrams = make(map[uint64]*postingBits)
	ngramScratch := make(map[uint64]struct{}, 64)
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
	compactPostings(ix.peopleSearchNgrams, bitsetWords(len(ix.people)))
	ix.buildPeopleOrder()
	ix.stats.People = len(ix.people)
}

func (ix *Index) recomputeAnalyzed() {
	analyzed := 0
	for position := range ix.items {
		if ix.removed.contains(position) {
			continue
		}
		item := &ix.items[position]
		if value, ok := ix.features[item.ID]; ok && value.Matches(*item) {
			analyzed++
		}
	}
	ix.stats.Analyzed = analyzed
}

func (ix *Index) shouldCompact() bool {
	removed := ix.removed.count()
	return removed > 64 && removed*4 > len(ix.items)
}

func (ix *Index) compact() *Index {
	items := ix.AllItems()
	features := make([]feature.Feature, 0, len(ix.features))
	for _, value := range ix.features {
		features = append(features, value)
	}
	return BuildWithFeatures(items, ix.people, features).WithSimilarityWeights(ix.weights)
}

func updateItemPeople(state *incrementalState, item model.Item) {
	for _, ref := range item.People {
		if ref.PersonID == "" {
			continue
		}
		person, exists := state.people[ref.PersonID]
		if exists {
			if person.Name != ref.Name {
				person.Name = ref.Name
				state.people[ref.PersonID] = person
				state.peopleDirty = true
			}
			continue
		}
		state.people[ref.PersonID] = model.Person{ID: ref.PersonID, Name: ref.Name, UpdatedAt: item.UpdatedAt}
		state.peopleDirty = true
	}
}

func updateBitsetMembership[K comparable](values map[K]bitset, oldKeys, newKeys map[K]struct{}, ordinal, words int) {
	for key := range oldKeys {
		if _, ok := newKeys[key]; ok {
			continue
		}
		set := values[key]
		if set == nil {
			continue
		}
		next := set.clone()
		next.clear(ordinal)
		if next.count() == 0 {
			delete(values, key)
		} else {
			values[key] = next
		}
	}
	for key := range newKeys {
		if _, ok := oldKeys[key]; ok {
			continue
		}
		set := values[key]
		if set == nil {
			set = makeBitset(words)
		} else {
			set = set.clone()
		}
		set.set(ordinal)
		values[key] = set
	}
}

func updatePostingMembership[K comparable](values map[K]*postingBits, oldKeys, newKeys map[K]struct{}, ordinal int) {
	for key := range oldKeys {
		if _, ok := newKeys[key]; ok {
			continue
		}
		posting := values[key]
		if posting == nil {
			continue
		}
		next := posting.clone()
		next.clear(ordinal)
		if next.count == 0 {
			delete(values, key)
		} else {
			values[key] = next
		}
	}
	for key := range newKeys {
		if _, ok := oldKeys[key]; ok {
			continue
		}
		posting := values[key]
		if posting == nil {
			posting = &postingBits{}
		} else {
			posting = posting.clone()
		}
		posting.set(ordinal)
		values[key] = posting
	}
}

func updateStringMembership(values map[string][]string, oldKeys, newKeys map[string]struct{}, itemID string) {
	for key := range oldKeys {
		if _, ok := newKeys[key]; ok {
			continue
		}
		next := removeStringSorted(values[key], itemID)
		if len(next) == 0 {
			delete(values, key)
		} else {
			values[key] = next
		}
	}
	for key := range newKeys {
		if _, ok := oldKeys[key]; ok {
			continue
		}
		values[key] = addStringSorted(values[key], itemID)
	}
}

func addStringSorted(values []string, value string) []string {
	index := sort.SearchStrings(values, value)
	if index < len(values) && values[index] == value {
		return values
	}
	values = append(values, "")
	copy(values[index+1:], values[index:])
	values[index] = value
	return values
}

func removeStringSorted(values []string, value string) []string {
	index := sort.SearchStrings(values, value)
	if index >= len(values) || values[index] != value {
		return values
	}
	return append(values[:index], values[index+1:]...)
}

func refreshPersonLibs(ix *Index, personID string) {
	itemIDs := ix.personItems[personID]
	if len(itemIDs) == 0 {
		delete(ix.personLibs, personID)
		return
	}
	libs := make(map[string]struct{})
	for _, itemID := range itemIDs {
		position, ok := ix.itemIndex[itemID]
		if !ok {
			continue
		}
		if library := ix.items[position].LibraryID; library != "" {
			libs[library] = struct{}{}
		}
	}
	if len(libs) == 0 {
		delete(ix.personLibs, personID)
		return
	}
	ix.personLibs[personID] = libs
}

func replaceItemOrderEntry(ix *Index, kind string, position int, item model.Item) {
	entries := ix.orders[kind]
	entries = removeOrderEntryAt(entries, position)
	key := ix.sortKey(kind, &item)
	insertAt := sort.Search(len(entries), func(i int) bool {
		entry := entries[i]
		if entry.key != key {
			return entry.key > key
		}
		return entry.id >= item.ID
	})
	entries = append(entries, sortEntry{})
	copy(entries[insertAt+1:], entries[insertAt:])
	entries[insertAt] = sortEntry{key: key, id: item.ID, ordinal: position}
	ix.orders[kind] = entries
}

func removeItemOrderEntry(ix *Index, kind string, position int) {
	ix.orders[kind] = removeOrderEntryAt(ix.orders[kind], position)
}

func removeOrderEntryAt(entries []sortEntry, position int) []sortEntry {
	for index := range entries {
		if entries[index].ordinal == position {
			return append(entries[:index], entries[index+1:]...)
		}
	}
	return entries
}

func insertUpdatedOrder(ix *Index, position int) {
	item := &ix.items[position]
	index := sort.Search(len(ix.updatedOrder), func(i int) bool {
		other := &ix.items[ix.updatedOrder[i]]
		if other.UpdatedAt != item.UpdatedAt {
			return other.UpdatedAt > item.UpdatedAt
		}
		return other.ID >= item.ID
	})
	ix.updatedOrder = append(ix.updatedOrder, 0)
	copy(ix.updatedOrder[index+1:], ix.updatedOrder[index:])
	ix.updatedOrder[index] = position
}

func insertIncompleteOrder(ix *Index, position int) {
	item := &ix.items[position]
	index := sort.Search(len(ix.incompleteOrder), func(i int) bool {
		return !incompleteLess(ix, &ix.items[ix.incompleteOrder[i]], item)
	})
	ix.incompleteOrder = append(ix.incompleteOrder, 0)
	copy(ix.incompleteOrder[index+1:], ix.incompleteOrder[index:])
	ix.incompleteOrder[index] = position
}

func incompleteLess(ix *Index, left *model.Item, right *model.Item) bool {
	leftMissing, rightMissing := len(model.MissingFields(*left)), len(model.MissingFields(*right))
	if leftMissing != rightMissing {
		return leftMissing > rightMissing
	}
	if left.Name != right.Name {
		return left.Name < right.Name
	}
	return left.ID < right.ID
}

func removeOrdinal(values *[]int, ordinal int) {
	for index, value := range *values {
		if value == ordinal {
			*values = append((*values)[:index], (*values)[index+1:]...)
			return
		}
	}
}

type itemLookupKeySets struct {
	paths     map[string]struct{}
	values    map[string]struct{}
	codes     map[string]struct{}
	providers map[string]struct{}
}

func lookupKeysForItem(item model.Item) itemLookupKeySets {
	keys := itemLookupKeySets{
		paths: make(map[string]struct{}), values: make(map[string]struct{}),
		codes: make(map[string]struct{}), providers: make(map[string]struct{}),
	}
	addPath := func(value string) {
		value = CleanLookupPath(value)
		if value != "" {
			keys.paths[value] = struct{}{}
		}
	}
	addPath(item.Path)
	for _, source := range item.Sources {
		addPath(source.Path)
	}
	for key, value := range item.ProviderIDs {
		key, value = strings.ToLower(strings.TrimSpace(key)), strings.TrimSpace(value)
		if key == "" || value == "" {
			continue
		}
		lowerValue := strings.ToLower(value)
		keys.values[lowerValue] = struct{}{}
		keys.providers[key+"\x00"+lowerValue] = struct{}{}
	}
	addCode := func(value string) {
		value = strings.ToLower(strings.TrimSpace(value))
		if value != "" {
			keys.codes[value] = struct{}{}
		}
	}
	base := filepath.Base(item.Path)
	addCode(base)
	addCode(strings.TrimSuffix(base, filepath.Ext(base)))
	for _, source := range item.Sources {
		base = filepath.Base(source.Path)
		addCode(base)
		addCode(strings.TrimSuffix(base, filepath.Ext(base)))
	}
	return keys
}

func updateLookupPositions[K comparable](values map[K][]int, oldKeys, newKeys map[K]struct{}, position int) {
	for key := range oldKeys {
		if _, ok := newKeys[key]; ok {
			continue
		}
		next := removeIntSorted(values[key], position)
		if len(next) == 0 {
			delete(values, key)
		} else {
			values[key] = next
		}
	}
	for key := range newKeys {
		if _, ok := oldKeys[key]; ok {
			continue
		}
		values[key] = addIntSorted(values[key], position)
	}
}

func addIntSorted(values []int, value int) []int {
	index := sort.SearchInts(values, value)
	if index < len(values) && values[index] == value {
		return values
	}
	values = append(values, 0)
	copy(values[index+1:], values[index:])
	values[index] = value
	return values
}

func removeIntSorted(values []int, value int) []int {
	index := sort.SearchInts(values, value)
	if index >= len(values) || values[index] != value {
		return values
	}
	return append(values[:index], values[index+1:]...)
}

func (ix *Index) refreshGenreLabel(key string) {
	position := ix.genreBits[key].first()
	if position >= 0 {
		for _, genre := range ix.items[position].Genres {
			if normalizeValue(genre) == key {
				ix.genreLabels[key] = strings.TrimSpace(genre)
				return
			}
		}
	}
	delete(ix.genreLabels, key)
}

func (ix *Index) refreshTagLabel(key string) {
	position := ix.tagBits[key].first()
	if position >= 0 {
		for _, tag := range ix.items[position].Tags {
			if normalizeValue(tag) == key {
				ix.tagLabels[key] = strings.TrimSpace(tag)
				return
			}
		}
	}
	delete(ix.tagLabels, key)
}

func (ix *Index) refreshStudioLabel(key string) {
	position := ix.studioBits[key].first()
	if position >= 0 {
		for _, studio := range ix.items[position].Studios {
			if normalizeValue(studio) == key {
				ix.studioLabels[key] = strings.TrimSpace(studio)
				return
			}
		}
	}
	delete(ix.studioLabels, key)
}

func singleKey(value string) map[string]struct{} {
	if value == "" {
		return nil
	}
	return map[string]struct{}{value: {}}
}

func normalizedSingleKey(value string) map[string]struct{} {
	value = normalizeValue(value)
	if value == "" {
		return nil
	}
	return map[string]struct{}{value: {}}
}

func yearKeySet(year int) map[int]struct{} {
	if year <= 0 {
		return nil
	}
	return map[int]struct{}{year: {}}
}

func normalizedSetKeys(values []string) map[string]struct{} {
	out := make(map[string]struct{}, len(values))
	for _, value := range values {
		key := normalizeValue(value)
		if key != "" {
			out[key] = struct{}{}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func itemPersonKeys(people []model.ItemPerson, actorsOnly bool) map[string]struct{} {
	out := make(map[string]struct{}, len(people))
	for _, ref := range people {
		if ref.PersonID == "" || (actorsOnly && !isActor(ref)) {
			continue
		}
		out[ref.PersonID] = struct{}{}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func collectKeyChanges[K comparable](changed map[K]struct{}, oldKeys, newKeys map[K]struct{}) {
	for key := range oldKeys {
		if _, ok := newKeys[key]; !ok {
			changed[key] = struct{}{}
		}
	}
	for key := range newKeys {
		if _, ok := oldKeys[key]; !ok {
			changed[key] = struct{}{}
		}
	}
}

func collectLabelChanges(changed map[string]struct{}, oldValues, newValues []string) {
	oldLabels := itemLabels(oldValues)
	newLabels := itemLabels(newValues)
	for key, oldLabel := range oldLabels {
		if newLabel, ok := newLabels[key]; !ok || newLabel != oldLabel {
			changed[key] = struct{}{}
		}
	}
	for key := range newLabels {
		if _, ok := oldLabels[key]; !ok {
			changed[key] = struct{}{}
		}
	}
}

func unionKeys[K comparable](left, right map[K]struct{}) map[K]struct{} {
	out := make(map[K]struct{}, len(left)+len(right))
	for key := range left {
		out[key] = struct{}{}
	}
	for key := range right {
		out[key] = struct{}{}
	}
	return out
}
