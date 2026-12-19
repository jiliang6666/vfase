package index

import (
	"container/heap"
	"math"
	"math/bits"
	"sort"
	"strings"

	"vfast/internal/model"
)

// ImageSearchHit describes one visual/perceptual-hash match returned by SearchByImage.
type ImageSearchHit struct {
	Item              model.Item
	Score             float64
	VisualScore       float64
	PHashDistance     int
	MatchedFrameIndex int
	FrameCount        int
}

type imageHitHeap []ImageSearchHit

func (h imageHitHeap) Len() int { return len(h) }
func (h imageHitHeap) Less(i, j int) bool {
	if h[i].Score != h[j].Score {
		return h[i].Score < h[j].Score
	}
	if h[i].PHashDistance != h[j].PHashDistance {
		return h[i].PHashDistance > h[j].PHashDistance
	}
	return h[i].Item.ID > h[j].Item.ID
}
func (h imageHitHeap) Swap(i, j int)       { h[i], h[j] = h[j], h[i] }
func (h *imageHitHeap) Push(x interface{}) { *h = append(*h, x.(ImageSearchHit)) }
func (h *imageHitHeap) Pop() interface{} {
	old := *h
	n := len(old)
	item := old[n-1]
	*h = old[:n-1]
	return item
}

// SearchByImage scores analyzed items in memory against a query visual feature
// vector and 64-bit dHash, returning top-K matches and the number of candidates scanned.
func (ix *Index) SearchByImage(queryVisual []float32, queryPHash uint64, libraryIDs []string, limit int) ([]ImageSearchHit, int) {
	if ix == nil || len(queryVisual) == 0 || len(ix.featureBits) == 0 {
		return nil, 0
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 200 {
		limit = 200
	}

	normQuery := normalizeUnitFloat32(queryVisual)
	if len(normQuery) == 0 {
		return nil, 0
	}

	candidates := ix.featureBits.clone()
	if len(libraryIDs) > 0 {
		var libMask bitset
		for _, id := range libraryIDs {
			trimmed := strings.TrimSpace(id)
			if trimmed == "" {
				continue
			}
			if bitsForLib, ok := ix.libraryBits[trimmed]; ok {
				if len(libMask) == 0 {
					libMask = bitsForLib.clone()
				} else {
					libMask.union(bitsForLib)
				}
			}
		}
		if len(libMask) == 0 {
			return nil, 0
		}
		candidates.intersect(libMask)
	}

	scanned := 0
	minHeap := make(imageHitHeap, 0, min(limit, candidates.count()))
	candidates.forEach(func(ordinal int) {
		if ix.removed.contains(ordinal) {
			return
		}
		slot := int(ix.featureSlots[ordinal])
		if slot < 0 {
			return
		}
		item := ix.items[ordinal]
		if item.IsTVContainer() {
			return
		}
		scanned++

		visScore := queryVisualCosine(ix.visualVectors, slot, normQuery)
		frames := ix.frameHashes.at(slot)
		bestDist := 64
		bestFrame := 0
		validFrames := 0
		for idx, h := range frames {
			if h == 0 {
				continue
			}
			validFrames++
			dist := bits.OnesCount64(h ^ queryPHash)
			if dist < bestDist {
				bestDist = dist
				bestFrame = idx
			}
		}

		score := visScore
		if validFrames > 0 && queryPHash != 0 {
			phashSim := 1.0 - float64(bestDist)/64.0
			score = clamp01(0.55*visScore + 0.45*phashSim)
		}
		if bestDist <= 4 {
			score = max(score, 0.96)
		}

		hit := ImageSearchHit{
			Item:              item,
			Score:             round4(score),
			VisualScore:       round4(visScore),
			PHashDistance:     bestDist,
			MatchedFrameIndex: bestFrame,
			FrameCount:        len(frames),
		}
		if minHeap.Len() < limit {
			heap.Push(&minHeap, hit)
			return
		}
		worst := minHeap[0]
		if hit.Score > worst.Score || (hit.Score == worst.Score && (hit.PHashDistance < worst.PHashDistance || (hit.PHashDistance == worst.PHashDistance && hit.Item.ID < worst.Item.ID))) {
			minHeap[0] = hit
			heap.Fix(&minHeap, 0)
		}
	})

	results := []ImageSearchHit(minHeap)
	sort.Slice(results, func(i, j int) bool {
		if results[i].Score != results[j].Score {
			return results[i].Score > results[j].Score
		}
		if results[i].PHashDistance != results[j].PHashDistance {
			return results[i].PHashDistance < results[j].PHashDistance
		}
		return results[i].Item.ID < results[j].Item.ID
	})
	return results, scanned
}

func queryVisualCosine(block featureBlock, slot int, normQuery []float32) float64 {
	if slot < 0 || slot >= len(block.lengths) || block.stride == 0 {
		return 0
	}
	vecLen := int(block.lengths[slot])
	if vecLen <= 0 || block.norms[slot] <= 0 {
		return 0
	}
	if vecLen == len(normQuery) && len(block.unitValues) > 0 {
		base := slot * block.stride
		return cosineUnit(dotUnit32(block.unitValues[base:base+vecLen], normQuery))
	}
	size := min(vecLen, len(normQuery))
	base := slot * block.stride
	vec := block.values[base : base+size]
	dot, leftNorm := 0.0, 0.0
	for i := 0; i < size; i++ {
		a := float64(vec[i])
		b := float64(normQuery[i])
		dot += a * b
		leftNorm += a * a
	}
	if leftNorm <= 0 {
		return 0
	}
	return cosineUnit(dot / math.Sqrt(leftNorm))
}

func normalizeUnitFloat32(values []float32) []float32 {
	sum := 0.0
	for _, v := range values {
		sum += float64(v) * float64(v)
	}
	if sum <= 0 {
		return nil
	}
	inv := float32(1.0 / math.Sqrt(sum))
	out := make([]float32, len(values))
	for i, v := range values {
		out[i] = v * inv
	}
	return out
}
