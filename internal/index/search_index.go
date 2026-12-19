package index

import (
	"math/bits"
	"sort"
	"strings"
	"unicode"

	"vfast/internal/model"
)

const (
	ngramBigramFlag  = uint64(1) << 63
	ngramUnigramFlag = uint64(1) << 62
)

// extractNgrams extracts case-folded n-grams into dst with zero false negatives
// for arbitrary substring queries:
//   - Any non-ASCII rune (e.g. CJK) is indexed as a 1-gram so single-character
//     queries hit the inverted bitmap directly.
//   - Any adjacent rune pair containing at least one non-ASCII rune is indexed as a 2-gram.
//   - Any contiguous 3-rune all-ASCII sequence within a non-whitespace token is
//     indexed as a 3-gram.
func extractNgrams(lower string, dst map[uint64]struct{}) {
	if lower == "" {
		return
	}
	var token [64]rune
	emitToken := func(runes []rune) {
		n := len(runes)
		for i := 0; i < n; i++ {
			if runes[i] >= 0x80 {
				dst[ngramUnigramFlag|uint64(runes[i])] = struct{}{}
			}
		}
		for i := 0; i+1 < n; i++ {
			r0, r1 := runes[i], runes[i+1]
			if r0 >= 0x80 || r1 >= 0x80 {
				dst[ngramBigramFlag|(uint64(r0)<<21)|uint64(r1)] = struct{}{}
			}
		}
		for i := 0; i+2 < n; i++ {
			r0, r1, r2 := runes[i], runes[i+1], runes[i+2]
			if r0 < 0x80 && r1 < 0x80 && r2 < 0x80 {
				dst[(uint64(r0)<<42)|(uint64(r1)<<21)|uint64(r2)] = struct{}{}
			}
		}
	}

	buf := token[:0]
	for _, r := range lower {
		if unicode.IsSpace(r) {
			if len(buf) > 0 {
				emitToken(buf)
				buf = buf[:0]
			}
			continue
		}
		buf = append(buf, r)
	}
	if len(buf) > 0 {
		emitToken(buf)
	}
}

func queryNgrams(lower string) []uint64 {
	if lower == "" {
		return nil
	}
	set := make(map[uint64]struct{}, 16)
	var token [64]rune
	emitToken := func(runes []rune) {
		n := len(runes)
		emitted := false
		for i := 0; i+1 < n; i++ {
			r0, r1 := runes[i], runes[i+1]
			if r0 >= 0x80 || r1 >= 0x80 {
				set[ngramBigramFlag|(uint64(r0)<<21)|uint64(r1)] = struct{}{}
				emitted = true
			}
		}
		for i := 0; i+2 < n; i++ {
			r0, r1, r2 := runes[i], runes[i+1], runes[i+2]
			if r0 < 0x80 && r1 < 0x80 && r2 < 0x80 {
				set[(uint64(r0)<<42)|(uint64(r1)<<21)|uint64(r2)] = struct{}{}
				emitted = true
			}
		}
		if !emitted {
			for _, r := range runes {
				if r >= 0x80 {
					set[ngramUnigramFlag|uint64(r)] = struct{}{}
				}
			}
		}
	}
	buf := token[:0]
	for _, r := range lower {
		if unicode.IsSpace(r) {
			if len(buf) > 0 {
				emitToken(buf)
				buf = buf[:0]
			}
			continue
		}
		buf = append(buf, r)
	}
	if len(buf) > 0 {
		emitToken(buf)
	}
	if len(set) == 0 {
		return nil
	}
	out := make([]uint64, 0, len(set))
	for k := range set {
		out = append(out, k)
	}
	return out
}

func ngramSetForText(lower string) map[uint64]struct{} {
	set := make(map[uint64]struct{}, 32)
	extractNgrams(lower, set)
	return set
}

// buildItemSearchText builds the lowercased superset of all searchable item fields
// (used by both /api/v1/items?q= and /api/v1/search?q=).
func buildItemSearchText(item *model.Item) string {
	var b strings.Builder
	writePart := func(s string) {
		if s == "" {
			return
		}
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(s)
	}
	writePart(item.Name)
	writePart(item.OriginalTitle)
	writePart(item.SortName)
	for _, v := range item.ProviderIDs {
		writePart(v)
	}
	writePart(item.Overview)
	writePart(item.Series)
	writePart(item.Path)
	for _, g := range item.Genres {
		writePart(g)
	}
	for _, t := range item.Tags {
		writePart(t)
	}
	for _, s := range item.Studios {
		writePart(s)
	}
	for _, p := range item.People {
		writePart(p.Name)
	}
	return strings.ToLower(b.String())
}

// buildPersonSearchText builds the lowercased superset of all searchable person fields.
func buildPersonSearchText(person *model.Person) string {
	var b strings.Builder
	writePart := func(s string) {
		if s == "" {
			return
		}
		if b.Len() > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(s)
	}
	writePart(person.Name)
	writePart(person.OriginalName)
	writePart(person.Overview)
	for _, t := range person.Tags {
		writePart(t)
	}
	return strings.ToLower(b.String())
}

func (posting *postingBits) intersectInto(target bitset) {
	if posting == nil || len(target) == 0 {
		clear(target)
		return
	}
	if posting.indexes == nil {
		target.intersect(posting.words)
		return
	}
	prev := 0
	for i, wordIdx := range posting.indexes {
		if wordIdx >= len(target) {
			break
		}
		for z := prev; z < wordIdx; z++ {
			target[z] = 0
		}
		target[wordIdx] &= posting.words[i]
		prev = wordIdx + 1
	}
	for z := prev; z < len(target); z++ {
		target[z] = 0
	}
}

func (posting *postingBits) isEmptyIntersect(set bitset) bool {
	if posting == nil || posting.count == 0 {
		return true
	}
	if set == nil {
		return false
	}
	if posting.indexes == nil {
		for i := 0; i < len(posting.words) && i < len(set); i++ {
			if posting.words[i]&set[i] != 0 {
				return false
			}
		}
		return true
	}
	for i, w := range posting.indexes {
		if w < len(set) && posting.words[i]&set[w] != 0 {
			return false
		}
	}
	return true
}

func (posting *postingBits) intersectCount(set bitset) int {
	if posting == nil || posting.count == 0 {
		return 0
	}
	if set == nil {
		return posting.count
	}
	total := 0
	if posting.indexes == nil {
		for i := 0; i < len(posting.words) && i < len(set); i++ {
			total += bits.OnesCount64(posting.words[i] & set[i])
		}
		return total
	}
	for i, w := range posting.indexes {
		if w < len(set) {
			total += bits.OnesCount64(posting.words[i] & set[w])
		}
	}
	return total
}

func (posting *postingBits) forEachInBitset(set bitset, fn func(int) bool) {
	if posting == nil || posting.count == 0 {
		return
	}
	if posting.indexes == nil {
		for wordIdx, word := range posting.words {
			if set != nil {
				if wordIdx >= len(set) {
					break
				}
				word &= set[wordIdx]
			}
			for word != 0 {
				bit := bits.TrailingZeros64(word)
				if !fn(wordIdx*64 + bit) {
					return
				}
				word &= word - 1
			}
		}
		return
	}
	for i, wordIdx := range posting.indexes {
		word := posting.words[i]
		if set != nil {
			if wordIdx >= len(set) {
				break
			}
			word &= set[wordIdx]
		}
		for word != 0 {
			bit := bits.TrailingZeros64(word)
			if !fn(wordIdx*64 + bit) {
				return
			}
			word &= word - 1
		}
	}
}

func bitsetIsEmpty(b bitset) bool {
	for _, w := range b {
		if w != 0 {
			return false
		}
	}
	return true
}

// matchNgrams intersects posting lists for all n-grams extracted from lower.
// Returns (candidates, true) when n-grams were used (candidates may be empty);
// returns (nil, false) when the query is too short to produce any n-gram.
func matchNgrams(index map[uint64]*postingBits, total int, lower string) (bitset, bool) {
	if len(index) == 0 {
		return nil, false
	}
	grams := queryNgrams(lower)
	if len(grams) == 0 {
		return nil, false
	}
	postings := make([]*postingBits, 0, len(grams))
	for _, g := range grams {
		p := index[g]
		if p == nil || p.count == 0 {
			return makeBitset(total), true
		}
		postings = append(postings, p)
	}
	sort.Slice(postings, func(i, j int) bool {
		return postings[i].count < postings[j].count
	})
	candidates := makeBitset(total)
	postings[0].unionInto(candidates)
	for i := 1; i < len(postings); i++ {
		postings[i].intersectInto(candidates)
		if bitsetIsEmpty(candidates) {
			return candidates, true
		}
	}
	return candidates, true
}

// CountMatch returns the number of live items matching q without copying items.
func (ix *Index) CountMatch(q Query) int {
	if ix == nil {
		return 0
	}
	set := ix.matchItems(q)
	if set == nil {
		return ix.stats.Items
	}
	return set.count()
}

// ForEachOrderedEntry iterates live items matching q in pre-sorted order, passing
// each item pointer and its index sort key. Returning false stops iteration early.
func (ix *Index) ForEachOrderedEntry(sortKind string, descending bool, q Query, fn func(*model.Item, string) bool) {
	if ix == nil || fn == nil {
		return
	}
	entries := ix.orders[resolveSort(sortKind)]
	if len(entries) == 0 {
		return
	}
	set := ix.matchItems(q)
	if descending {
		for pos := len(entries) - 1; pos >= 0; pos-- {
			entry := entries[pos]
			if ix.removed.contains(entry.ordinal) {
				continue
			}
			if set != nil && !set.contains(entry.ordinal) {
				continue
			}
			if !fn(&ix.items[entry.ordinal], entry.key) {
				return
			}
		}
		return
	}
	for pos := 0; pos < len(entries); pos++ {
		entry := entries[pos]
		if ix.removed.contains(entry.ordinal) {
			continue
		}
		if set != nil && !set.contains(entry.ordinal) {
			continue
		}
		if !fn(&ix.items[entry.ordinal], entry.key) {
			return
		}
	}
}

// ForEachSearchCandidate iterates live items matching q and the n-gram candidate
// set for termLower (which is a guaranteed superset of exact substring matches).
func (ix *Index) ForEachSearchCandidate(q Query, termLower string, fn func(*model.Item) bool) {
	if ix == nil || fn == nil {
		return
	}
	set := ix.matchItems(q)
	if gramSet, ok := matchNgrams(ix.searchNgrams, len(ix.items), termLower); ok {
		if set == nil {
			set = gramSet
		} else {
			set.intersect(gramSet)
		}
	}
	if set == nil {
		ix.ForEachItem(fn)
		return
	}
	stopped := false
	set.forEach(func(ordinal int) {
		if stopped || ordinal < 0 || ordinal >= len(ix.items) || ix.removed.contains(ordinal) {
			return
		}
		if !fn(&ix.items[ordinal]) {
			stopped = true
		}
	})
}

// ForEachPersonSearchCandidate iterates people matching the n-gram candidate set
// for termLower (a guaranteed superset of exact substring matches).
func (ix *Index) ForEachPersonSearchCandidate(termLower string, fn func(*model.Person) bool) {
	if ix == nil || fn == nil {
		return
	}
	if gramSet, ok := matchNgrams(ix.peopleSearchNgrams, len(ix.people), termLower); ok {
		stopped := false
		gramSet.forEach(func(ordinal int) {
			if stopped || ordinal < 0 || ordinal >= len(ix.people) {
				return
			}
			if !fn(&ix.people[ordinal]) {
				stopped = true
			}
		})
		return
	}
	ix.ForEachPerson(fn)
}

// PersonScopeCounter evaluates per-person scope membership and movie counts
// using precomputed bitsets instead of scanning the entire item library.
type PersonScopeCounter struct {
	ix          *Index
	scopeBits   bitset // nil means all live items
	movieBits   bitset // movies within scope (non-nil if scopeBits != nil or movies subset)
	personTypes []string
	onlyActor   bool
	scoped      bool
}

// NewPersonScopeCounter precomputes scope bitsets for fast per-person stats.
func (ix *Index) NewPersonScopeCounter(libraryIDs []string, itemType string, personTypes []string) *PersonScopeCounter {
	if ix == nil {
		return &PersonScopeCounter{}
	}
	var scopeBits bitset
	if len(libraryIDs) > 0 || itemType != "" {
		scopeBits = ix.matchItems(Query{LibraryIDs: libraryIDs, Type: itemType})
	}
	var movieBits bitset
	if itemType == "" {
		movieBits = ix.matchItems(Query{LibraryIDs: libraryIDs, Type: model.TypeMovie})
	} else if strings.EqualFold(itemType, model.TypeMovie) {
		movieBits = scopeBits
	} else {
		movieBits = makeBitset(len(ix.items))
	}
	onlyActor := len(personTypes) == 1 && strings.EqualFold(strings.TrimSpace(personTypes[0]), model.RoleActor)
	return &PersonScopeCounter{
		ix:          ix,
		scopeBits:   scopeBits,
		movieBits:   movieBits,
		personTypes: personTypes,
		onlyActor:   onlyActor,
		scoped:      len(libraryIDs) > 0 || itemType != "" || len(personTypes) > 0,
	}
}

// Stats returns whether personID appears in the configured scope and how many
// in-scope movies they are credited on.
func (c *PersonScopeCounter) Stats(personID string) (inScope bool, movieCount int) {
	if c == nil || c.ix == nil || personID == "" {
		return false, 0
	}
	if len(c.personTypes) == 0 {
		posting := c.ix.personBits[personID]
		if posting == nil || posting.count == 0 {
			return !c.scoped, 0
		}
		if c.scoped {
			inScope = !posting.isEmptyIntersect(c.scopeBits)
		} else {
			inScope = true
		}
		movieCount = posting.intersectCount(c.movieBits)
		return inScope, movieCount
	}
	// When personTypes is specified, inspect only the person's credited items in scope.
	posting := c.ix.personBits[personID]
	if posting == nil || posting.count == 0 {
		return false, 0
	}
	// Fast path when filtering exclusively for Actor role: actorBits matches isActor(),
	// except when credit.Type is empty and Role == "Actor", which native_search checks via credit.Type.
	// So iterate only the person's items in scope (typically a few dozen at most).
	posting.forEachInBitset(c.scopeBits, func(ordinal int) bool {
		if c.ix.removed.contains(ordinal) {
			return true
		}
		item := &c.ix.items[ordinal]
		matched := false
		for _, credit := range item.People {
			if credit.PersonID != personID {
				continue
			}
			for _, pt := range c.personTypes {
				if strings.EqualFold(strings.TrimSpace(pt), strings.TrimSpace(credit.Type)) {
					matched = true
					break
				}
			}
			if matched {
				break
			}
		}
		if matched {
			inScope = true
			if item.Type == model.TypeMovie {
				movieCount++
			}
		}
		return true
	})
	return inScope, movieCount
}
