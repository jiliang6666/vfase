package index

import (
	"testing"

	"vfast/internal/feature"
	"vfast/internal/model"
)

func TestSearchByImageRanksExactAndVisualMatchFirst(t *testing.T) {
	items := []model.Item{
		{ID: "exact", LibraryID: "lib1", Name: "Exact Match", Type: model.TypeMovie, Path: "/lib1/exact.mp4", Fingerprint: "fp1"},
		{ID: "other", LibraryID: "lib1", Name: "Other Movie", Type: model.TypeMovie, Path: "/lib1/other.mp4", Fingerprint: "fp2"},
		{ID: "lib2-item", LibraryID: "lib2", Name: "Second Lib", Type: model.TypeMovie, Path: "/lib2/item.mp4", Fingerprint: "fp3"},
		{ID: "series-1", LibraryID: "lib1", Name: "Series Container", Type: model.TypeSeries, Path: "/lib1/s", Fingerprint: "fp4"},
	}
	features := []feature.Feature{
		{
			ItemID: "exact", Fingerprint: "fp1", Version: feature.Version, Status: "ok",
			Visual:     []float32{0.9, 0.1, 0, 0},
			FramePHash: []uint64{0x0f0f0f0f0f0f0f0f, 0xaaaaaaaaaaaaaaaa},
		},
		{
			ItemID: "other", Fingerprint: "fp2", Version: feature.Version, Status: "ok",
			Visual:     []float32{0, 0.1, 0.9, 0.2},
			FramePHash: []uint64{0x5555555555555555, 0x1111111111111111},
		},
		{
			ItemID: "lib2-item", Fingerprint: "fp3", Version: feature.Version, Status: "ok",
			Visual:     []float32{0.9, 0.1, 0, 0},
			FramePHash: []uint64{0xaaaaaaaaaaaaaaaa},
		},
	}

	ix := BuildWithFeatures(items, nil, features)
	hits, scanned := ix.SearchByImage([]float32{0.9, 0.1, 0, 0}, 0xaaaaaaaaaaaaaaaa, []string{"lib1"}, 5)
	if scanned != 2 {
		t.Fatalf("scanned = %d, want 2 in lib1", scanned)
	}
	if len(hits) != 2 || hits[0].Item.ID != "exact" {
		t.Fatalf("unexpected hits: %+v", hits)
	}
	if hits[0].MatchedFrameIndex != 1 || hits[0].PHashDistance != 0 || hits[0].FrameCount != 2 {
		t.Fatalf("expected frame 1 distance 0, got %+v", hits[0])
	}

	// Nil, empty query, mismatched length, unknown library & min-heap eviction edges.
	var nilIx *Index
	if got, n := nilIx.SearchByImage([]float32{1}, 1, nil, 5); got != nil || n != 0 {
		t.Fatalf("nil index = %+v, %d", got, n)
	}
	if got, n := ix.SearchByImage(nil, 1, nil, 5); got != nil || n != 0 {
		t.Fatalf("nil vector = %+v, %d", got, n)
	}
	if got, n := ix.SearchByImage([]float32{0, 0}, 1, nil, 5); got != nil || n != 0 {
		t.Fatalf("zero vector = %+v, %d", got, n)
	}
	if got, n := ix.SearchByImage([]float32{1, 0, 0, 0}, 1, []string{"missing-lib"}, 5); got != nil || n != 0 {
		t.Fatalf("unknown library = %+v, %d", got, n)
	}
	// Limit=1 across all libraries tests min-heap replacement and shorter vector fallback.
	top1, n := ix.SearchByImage([]float32{0.9, 0.1}, 0, nil, 1)
	if n != 3 || len(top1) != 1 || top1[0].VisualScore <= 0 {
		t.Fatalf("top1 mismatched dim = %+v n=%d", top1, n)
	}
}
