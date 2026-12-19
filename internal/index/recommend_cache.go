package index

import (
	"container/list"
	"crypto/sha256"
	"encoding/binary"
	"math"
	"slices"
	"strings"
	"sync"
	"time"

	"vfast/internal/model"
)

const recommendCacheCapacity = 32

type cachedRecommendEntry struct {
	key          [32]byte
	profile      *tasteProfile
	seedOrdinals []int
	ranked       []similarityCandidate
}

// recommendCache stores immutable ranked recommendation candidate lists per
// Index snapshot so cursor pagination (pages 2..N) runs in O(limit) without
// re-scoring the entire library.
type recommendCache struct {
	mu      sync.Mutex
	order   *list.List
	entries map[[32]byte]*list.Element
}

func newRecommendCache() *recommendCache {
	return &recommendCache{
		order:   list.New(),
		entries: make(map[[32]byte]*list.Element),
	}
}

func (c *recommendCache) get(key [32]byte) (*tasteProfile, []int, []similarityCandidate, bool) {
	if c == nil {
		return nil, nil, nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	elem, ok := c.entries[key]
	if !ok {
		return nil, nil, nil, false
	}
	c.order.MoveToFront(elem)
	entry := elem.Value.(*cachedRecommendEntry)
	return entry.profile, entry.seedOrdinals, entry.ranked, true
}

func (c *recommendCache) put(key [32]byte, profile *tasteProfile, seedOrdinals []int, ranked []similarityCandidate) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if elem, ok := c.entries[key]; ok {
		c.order.MoveToFront(elem)
		entry := elem.Value.(*cachedRecommendEntry)
		entry.profile = profile
		entry.seedOrdinals = seedOrdinals
		entry.ranked = ranked
		return
	}
	elem := c.order.PushFront(&cachedRecommendEntry{
		key:          key,
		profile:      profile,
		seedOrdinals: seedOrdinals,
		ranked:       ranked,
	})
	c.entries[key] = elem
	for c.order.Len() > recommendCacheCapacity {
		oldest := c.order.Back()
		oldEntry := oldest.Value.(*cachedRecommendEntry)
		delete(c.entries, oldEntry.key)
		c.order.Remove(oldest)
	}
}

func recommendCacheKey(seeds []RecommendSeed, options RecommendOptions, now time.Time) [32]byte {
	h := sha256.New()
	writeString := func(s string) {
		var lenBuf [4]byte
		binary.LittleEndian.PutUint32(lenBuf[:], uint32(len(s)))
		_, _ = h.Write(lenBuf[:])
		_, _ = h.Write([]byte(s))
	}
	writeFloat := func(v float64) {
		var buf [8]byte
		binary.LittleEndian.PutUint64(buf[:], math.Float64bits(v))
		_, _ = h.Write(buf[:])
	}
	writeInt := func(v int64) {
		var buf [8]byte
		binary.LittleEndian.PutUint64(buf[:], uint64(v))
		_, _ = h.Write(buf[:])
	}

	writeString(options.ProfileKey)
	writeString(options.LibraryID)
	writeInt(int64(len(options.LibraryIDs)))
	for _, lib := range options.LibraryIDs {
		writeString(lib)
	}
	if options.Diverse {
		writeInt(1)
	} else {
		writeInt(0)
	}
	writeFloat(options.QualityWeight)
	writeFloat(options.FreshnessWeight)
	writeInt(int64(options.FreshnessHalfLifeDays))
	if options.Now.IsZero() {
		// Minute bucket for implicit "now" so pagination pages 2..N share cache hits.
		writeInt(now.Unix() / 60)
	} else {
		writeInt(options.Now.UnixNano())
	}

	writeInt(int64(len(seeds)))
	for _, seed := range seeds {
		writeString(seed.ItemID)
		writeFloat(seed.Weight)
	}

	hashSortedStringSet := func(m map[string]struct{}) {
		writeInt(int64(len(m)))
		if len(m) == 0 {
			return
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			writeString(k)
		}
	}
	hashSortedFloatMap := func(m map[string]float64) {
		writeInt(int64(len(m)))
		if len(m) == 0 {
			return
		}
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			writeString(k)
			writeFloat(m[k])
		}
	}

	hashSortedStringSet(options.Exclude)
	hashSortedFloatMap(options.Feedback.Ratings)
	hashSortedFloatMap(options.Feedback.Acceptance)
	hashSortedStringSet(options.Feedback.HiddenItems)
	hashSortedStringSet(options.Feedback.HiddenPeople)
	hashSortedStringSet(options.Feedback.HiddenTags)
	hashSortedStringSet(options.Feedback.HiddenGenres)
	hashSortedFloatMap(options.Feedback.PersonDownweight)
	hashSortedFloatMap(options.Feedback.TagDownweight)
	hashSortedFloatMap(options.Feedback.GenreDownweight)

	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum
}

// compiledFeedback precompiles SimilarFeedback rules into bitsets and lookup
// flags once per request so candidate scoring avoids per-item map allocations
// and repeated string normalization.
type compiledFeedback struct {
	raw                     SimilarFeedback
	hidden                  bitset
	hasHiddenPeopleText     bool
	penalized               bitset
	hasPenaltyText          bool
	hasComplexPersonPenalty bool
	hasAnyPenalty           bool
}

func (ix *Index) compileFeedback(f SimilarFeedback) compiledFeedback {
	cf := compiledFeedback{
		raw:           f,
		hasAnyPenalty: len(f.PersonDownweight) > 0 || len(f.TagDownweight) > 0 || len(f.GenreDownweight) > 0,
	}
	words := ix.bitWords
	ensureHidden := func() bitset {
		if cf.hidden == nil {
			cf.hidden = make(bitset, words)
		}
		return cf.hidden
	}
	for id := range f.HiddenItems {
		if ord, ok := ix.itemIndex[id]; ok {
			ensureHidden().set(ord)
		}
	}
	for tag := range f.HiddenTags {
		if posting := ix.tagBits[normalizeValue(tag)]; posting != nil {
			posting.unionInto(ensureHidden())
		}
	}
	for genre := range f.HiddenGenres {
		if set := ix.genreBits[normalizeValue(genre)]; set != nil {
			ensureHidden().union(set)
		}
	}
	var normPersonIDs map[string][]string
	if len(f.HiddenPeople) > 0 || len(f.PersonDownweight) > 0 {
		normPersonIDs = ix.normalizedPersonLookup()
	}
	if len(f.HiddenPeople) > 0 {
		for rawKey := range f.HiddenPeople {
			key := normalizeValue(rawKey)
			if key == "" {
				continue
			}
			matched := false
			if posting := ix.actorBits[key]; posting != nil {
				posting.unionInto(ensureHidden())
				matched = true
			}
			if ids := normPersonIDs[key]; len(ids) > 0 {
				for _, pid := range ids {
					if posting := ix.actorBits[pid]; posting != nil {
						posting.unionInto(ensureHidden())
						matched = true
					}
				}
			}
			if !matched {
				cf.hasHiddenPeopleText = true
			}
		}
	}

	if cf.hasAnyPenalty {
		ensurePenalized := func() bitset {
			if cf.penalized == nil {
				cf.penalized = make(bitset, words)
			}
			return cf.penalized
		}
		for tag, w := range f.TagDownweight {
			if w > 0 && w < 1 {
				if posting := ix.tagBits[normalizeValue(tag)]; posting != nil {
					posting.unionInto(ensurePenalized())
				}
			}
		}
		for genre, w := range f.GenreDownweight {
			if w > 0 && w < 1 {
				if set := ix.genreBits[normalizeValue(genre)]; set != nil {
					ensurePenalized().union(set)
				}
			}
		}
		if len(f.PersonDownweight) > 0 {
			for rawKey, w := range f.PersonDownweight {
				if !(w > 0 && w < 1) {
					continue
				}
				key := normalizeValue(rawKey)
				matchedDirect := false
				if posting := ix.actorBits[key]; posting != nil {
					posting.unionInto(ensurePenalized())
					matchedDirect = true
				}
				if ids := normPersonIDs[key]; len(ids) > 0 {
					for _, pid := range ids {
						if posting := ix.actorBits[pid]; posting != nil {
							posting.unionInto(ensurePenalized())
							if pid != key {
								cf.hasComplexPersonPenalty = true
							} else {
								matchedDirect = true
							}
						}
					}
				}
				if !matchedDirect {
					cf.hasPenaltyText = true
					cf.hasComplexPersonPenalty = true
				}
			}
		}
	}
	return cf
}

func (ix *Index) normalizedPersonLookup() map[string][]string {
	out := make(map[string][]string, len(ix.people)+len(ix.actorBits))
	for i := range ix.people {
		p := &ix.people[i]
		if key := normalizeValue(p.Name); key != "" {
			out[key] = append(out[key], p.ID)
		}
		if key := normalizeValue(p.OriginalName); key != "" {
			out[key] = append(out[key], p.ID)
		}
		if key := normalizeValue(p.ID); key != "" && key != p.ID {
			out[key] = append(out[key], p.ID)
		}
	}
	for pid := range ix.actorBits {
		if key := normalizeValue(pid); key != "" && key != pid {
			out[key] = append(out[key], pid)
		}
	}
	return out
}

func (cf *compiledFeedback) isHidden(ordinal int, item model.Item) bool {
	if ordinal < 0 {
		return cf.raw.IsHiddenItem(item)
	}
	if cf.hidden != nil && cf.hidden.contains(ordinal) {
		return true
	}
	if !cf.hasHiddenPeopleText {
		return false
	}
	for _, ref := range item.People {
		if !isActor(ref) {
			continue
		}
		if key := strings.ToLower(strings.TrimSpace(ref.PersonID)); key != "" {
			if _, ok := cf.raw.HiddenPeople[key]; ok {
				return true
			}
		}
		if key := strings.ToLower(strings.TrimSpace(ref.Name)); key != "" {
			if _, ok := cf.raw.HiddenPeople[key]; ok {
				return true
			}
		}
	}
	return false
}

func (cf *compiledFeedback) penaltyMultiplier(ordinal int, item *model.Item, ix *Index) float64 {
	if !cf.hasAnyPenalty {
		return 1
	}
	if ix == nil || ordinal < 0 || ordinal >= len(ix.itemTagsNorm) {
		return cf.raw.PenaltyMultiplier(*item)
	}
	if !cf.hasPenaltyText && (cf.penalized == nil || !cf.penalized.contains(ordinal)) {
		return 1
	}
	if cf.hasComplexPersonPenalty {
		return cf.raw.PenaltyMultiplier(*item)
	}
	// Fast zero-alloc path when ordinal has precomputed normalized slices and exact lowercase PersonIDs.
	multiplier := 1.0
	if len(cf.raw.TagDownweight) > 0 {
		for _, key := range ix.itemTagsNorm[ordinal] {
			if w, ok := cf.raw.TagDownweight[key]; ok && w > 0 && w < 1 {
				multiplier *= w
			}
		}
	}
	if len(cf.raw.GenreDownweight) > 0 {
		for _, key := range ix.itemGenresNorm[ordinal] {
			if w, ok := cf.raw.GenreDownweight[key]; ok && w > 0 && w < 1 {
				multiplier *= w
			}
		}
	}
	if len(cf.raw.PersonDownweight) > 0 {
		for _, pid := range ix.itemActorsNorm[ordinal] {
			if w, ok := cf.raw.PersonDownweight[pid]; ok && w > 0 && w < 1 {
				multiplier *= w
			}
		}
	}
	if multiplier < minDislikePenaltyMultiplier {
		return minDislikePenaltyMultiplier
	}
	return multiplier
}

func itemCreatedUnixSeconds(item *model.Item) int64 {
	if value := strings.TrimSpace(item.DateCreated); value != "" {
		if seconds, ok := parseTime(value); ok {
			return seconds
		}
	}
	if item.UpdatedAt > 0 {
		return item.UpdatedAt
	}
	return 0
}

// dotUnit32 computes the dot product of two L2-normalized float32 slices using
// a 4-way unrolled float64 accumulator, clamped to [-1, 1].
func dotUnit32(a, b []float32) float64 {
	n := len(a)
	if len(b) < n {
		n = len(b)
	}
	var s0, s1, s2, s3 float64
	i := 0
	for ; i+3 < n; i += 4 {
		s0 += float64(a[i]) * float64(b[i])
		s1 += float64(a[i+1]) * float64(b[i+1])
		s2 += float64(a[i+2]) * float64(b[i+2])
		s3 += float64(a[i+3]) * float64(b[i+3])
	}
	sum := (s0 + s1) + (s2 + s3)
	for ; i < n; i++ {
		sum += float64(a[i]) * float64(b[i])
	}
	if sum > 1 {
		return 1
	}
	if sum < -1 {
		return -1
	}
	return sum
}

func precomputeItemNormalizedSlices(item *model.Item, ix *Index) (tags, genres, actors, studios []string, series string, created int64) {
	if len(item.Tags) > 0 {
		tags = normalizedKeys(item.Tags)
	}
	if len(item.Genres) > 0 {
		genres = normalizedKeys(item.Genres)
	}
	if len(item.People) > 0 {
		actors = ix.actorsOf(*item)
	}
	if len(item.Studios) > 0 {
		studios = normalizedKeys(item.Studios)
	}
	if item.Series != "" {
		series = normalizeValue(item.Series)
	}
	created = itemCreatedUnixSeconds(item)
	return tags, genres, actors, studios, series, created
}
