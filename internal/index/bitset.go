package index

import (
	"math/bits"
	"slices"
)

// bitset 是以条目 ordinal 为下标的紧凑位集合。
//
// 索引构建完成后只读；查询时只复制和组合位图，不再创建条目 ID 集合。
type bitset []uint64

// bitsetWords 返回容纳 count 个位所需的 uint64 数量。
func bitsetWords(count int) int {
	if count <= 0 {
		return 0
	}
	return (count + 63) / 64
}

// makeBitset 创建一个可容纳 count 个位的空位图。
func makeBitset(count int) bitset {
	return make(bitset, bitsetWords(count))
}

// set 打开 index 对应的位。
func (b bitset) set(index int) {
	if index < 0 {
		return
	}
	word := index >> 6
	if word >= len(b) {
		return
	}
	b[word] |= uint64(1) << uint(index&63)
}

// clear 关闭 index 对应的位。
func (b bitset) clear(index int) {
	if index < 0 {
		return
	}
	word := index >> 6
	if word >= len(b) {
		return
	}
	b[word] &^= uint64(1) << uint(index&63)
}

// contains 判断 index 对应的位是否打开。
func (b bitset) contains(index int) bool {
	if index < 0 {
		return false
	}
	word := index >> 6
	return word < len(b) && b[word]&(uint64(1)<<uint(index&63)) != 0
}

// clone 返回位图的独立副本。
func (b bitset) clone() bitset {
	if b == nil {
		return nil
	}
	out := make(bitset, len(b))
	copy(out, b)
	return out
}

// union 把 other 的位并入当前位图。
func (b bitset) union(other bitset) {
	for i := 0; i < len(b) && i < len(other); i++ {
		b[i] |= other[i]
	}
}

// intersect 保留当前位图与 other 同时打开的位。
func (b bitset) intersect(other bitset) {
	for i := range b {
		if i < len(other) {
			b[i] &= other[i]
		} else {
			b[i] = 0
		}
	}
}

// count 返回打开的位数。
func (b bitset) count() int {
	total := 0
	for _, word := range b {
		total += bits.OnesCount64(word)
	}
	return total
}

func (b bitset) first() int {
	for wordIndex, word := range b {
		if word != 0 {
			return wordIndex*64 + bits.TrailingZeros64(word)
		}
	}
	return -1
}

// forEach 按 ordinal 升序访问打开的位。
func (b bitset) forEach(fn func(int)) {
	for wordIndex, word := range b {
		for word != 0 {
			bit := bits.TrailingZeros64(word)
			fn(wordIndex*64 + bit)
			word &= word - 1
		}
	}
}

// postingBits stores only occupied words for rare values such as people and
// tags. Common values become dense once the word indexes would cost more.
type postingBits struct {
	words   bitset
	indexes []int
	count   int
}

func addPosting[Key comparable](postings map[Key]*postingBits, key Key, ordinal int) {
	posting := postings[key]
	if posting == nil {
		posting = &postingBits{}
		postings[key] = posting
	}
	word, mask := ordinal>>6, uint64(1)<<uint(ordinal&63)
	last := len(posting.indexes) - 1
	if last < 0 || posting.indexes[last] != word {
		posting.indexes = append(posting.indexes, word)
		posting.words = append(posting.words, 0)
		last++
	}
	if posting.words[last]&mask == 0 {
		posting.words[last] |= mask
		posting.count++
	}
}

func compactPostings[Key comparable](postings map[Key]*postingBits, words int) {
	for _, posting := range postings {
		if len(posting.indexes)*2 < words {
			continue
		}
		dense := make(bitset, words)
		posting.unionInto(dense)
		posting.words = dense
		posting.indexes = nil
	}
}

func (posting *postingBits) clone() *postingBits {
	if posting == nil {
		return nil
	}
	out := &postingBits{count: posting.count}
	if posting.indexes != nil {
		out.indexes = append([]int(nil), posting.indexes...)
	}
	if posting.words != nil {
		out.words = append(bitset(nil), posting.words...)
	}
	return out
}

func (posting *postingBits) first() int {
	if posting == nil {
		return -1
	}
	if posting.indexes == nil {
		return posting.words.first()
	}
	for position, word := range posting.words {
		if word != 0 {
			return posting.indexes[position]*64 + bits.TrailingZeros64(word)
		}
	}
	return -1
}

func (posting *postingBits) set(ordinal int) {
	if posting == nil || ordinal < 0 {
		return
	}
	word, mask := ordinal>>6, uint64(1)<<uint(ordinal&63)
	if posting.indexes == nil {
		for len(posting.words) <= word {
			posting.words = append(posting.words, 0)
		}
		if posting.words[word]&mask == 0 {
			posting.words[word] |= mask
			posting.count++
		}
		return
	}
	index, found := slices.BinarySearch(posting.indexes, word)
	if !found {
		posting.indexes = append(posting.indexes, 0)
		copy(posting.indexes[index+1:], posting.indexes[index:])
		posting.indexes[index] = word
		posting.words = append(posting.words, 0)
		copy(posting.words[index+1:], posting.words[index:])
		posting.words[index] = 0
	}
	if posting.words[index]&mask == 0 {
		posting.words[index] |= mask
		posting.count++
	}
}

func (posting *postingBits) clear(ordinal int) {
	if posting == nil || ordinal < 0 {
		return
	}
	word, mask := ordinal>>6, uint64(1)<<uint(ordinal&63)
	if posting.indexes == nil {
		if word < len(posting.words) && posting.words[word]&mask != 0 {
			posting.words[word] &^= mask
			posting.count--
		}
		return
	}
	index, found := slices.BinarySearch(posting.indexes, word)
	if !found || posting.words[index]&mask == 0 {
		return
	}
	posting.words[index] &^= mask
	posting.count--
	if posting.words[index] != 0 {
		return
	}
	posting.indexes = append(posting.indexes[:index], posting.indexes[index+1:]...)
	posting.words = append(posting.words[:index], posting.words[index+1:]...)
}

func (posting *postingBits) unionInto(result bitset) {
	if posting == nil {
		return
	}
	if posting.indexes == nil {
		result.union(posting.words)
		return
	}
	for index, word := range posting.indexes {
		result[word] |= posting.words[index]
	}
}

func (posting *postingBits) contains(ordinal int) bool {
	if posting == nil {
		return false
	}
	if posting.indexes == nil {
		return posting.words.contains(ordinal)
	}
	index, found := slices.BinarySearch(posting.indexes, ordinal>>6)
	return found && posting.words[index]&(uint64(1)<<uint(ordinal&63)) != 0
}
