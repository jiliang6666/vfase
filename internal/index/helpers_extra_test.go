package index

import "testing"

func TestBitsetClearHandlesBoundsAndResetsBits(t *testing.T) {
	set := makeBitset(130)
	set.set(64)
	set.set(129)
	set.clear(-1)
	set.clear(130)
	if !set.contains(64) || !set.contains(129) {
		t.Fatal("out-of-range clear changed bits")
	}
	set.clear(64)
	if set.contains(64) || !set.contains(129) || set.count() != 1 {
		t.Fatalf("bitset after clear = %v", set)
	}
}

func TestClamp01AndPhashBlockAt(t *testing.T) {
	if clamp01(-0.1) != 0 || clamp01(0) != 0 || clamp01(0.25) != 0.25 || clamp01(1) != 1 || clamp01(1.5) != 1 {
		t.Fatal("clamp01 bounds are incorrect")
	}
	block := phashBlock{
		offsets: []int{0, 2, 3},
		hashes:  []uint64{10, 11, 12},
	}
	if got := block.at(-1); got != nil {
		t.Fatalf("negative slot = %v", got)
	}
	if got := block.at(2); got != nil {
		t.Fatalf("out-of-range slot = %v", got)
	}
	if got := block.at(0); len(got) != 2 || got[0] != 10 || got[1] != 11 {
		t.Fatalf("first slot = %v", got)
	}
	if got := block.at(1); len(got) != 1 || got[0] != 12 {
		t.Fatalf("second slot = %v", got)
	}
}

func TestChangeQueriesOnNilIndex(t *testing.T) {
	var ix *Index
	if got := ix.ChangesAfterRevision(10); len(got) != 0 {
		t.Fatalf("nil changes after revision = %v", got)
	}
	if got := ix.ChangesInclusive(10); len(got) != 0 {
		t.Fatalf("nil inclusive changes = %v", got)
	}
	if latest := ix.LatestChangeRevision(); latest != 0 {
		t.Fatalf("nil latest revision = %d", latest)
	}
}
