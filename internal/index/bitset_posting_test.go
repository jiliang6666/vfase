package index

import "testing"

func TestPostingBitsSparseAndDenseOperations(t *testing.T) {
	var missing *postingBits
	if missing.first() != -1 || missing.clone() != nil || missing.contains(1) {
		t.Fatal("nil posting should behave as empty")
	}
	missing.set(1)
	missing.clear(1)

	sparse := &postingBits{indexes: []int{}}
	sparse.set(-1)
	sparse.set(130)
	sparse.set(1)
	sparse.set(130)
	if sparse.count != 2 || !sparse.contains(1) || !sparse.contains(130) || sparse.contains(2) {
		t.Fatalf("sparse posting after set = %+v", sparse)
	}
	if sparse.first() != 1 {
		t.Fatalf("sparse first = %d", sparse.first())
	}
	sparse.clear(-1)
	sparse.clear(2)
	sparse.clear(1)
	sparse.clear(1)
	if sparse.count != 1 || sparse.contains(1) || !sparse.contains(130) {
		t.Fatalf("sparse posting after clear = %+v", sparse)
	}
	clone := sparse.clone()
	clone.set(2)
	if sparse.contains(2) || !clone.contains(2) {
		t.Fatal("sparse clone shares storage")
	}
	sparse.clear(130)
	if sparse.count != 0 || len(sparse.indexes) != 0 || sparse.first() != -1 {
		t.Fatalf("emptied sparse posting = %+v", sparse)
	}

	dense := &postingBits{words: make(bitset, 3)}
	dense.set(64)
	dense.set(64)
	dense.clear(64)
	dense.clear(64)
	dense.clear(500)
	dense.set(5)
	if dense.count != 1 || !dense.contains(5) || dense.contains(64) {
		t.Fatalf("dense posting = %+v", dense)
	}
	if dense.first() != 5 {
		t.Fatalf("dense first = %d", dense.first())
	}
	denseClone := dense.clone()
	denseClone.set(6)
	if dense.contains(6) || !denseClone.contains(6) {
		t.Fatal("dense clone shares storage")
	}
	result := make(bitset, 3)
	dense.unionInto(result)
	if !result.contains(5) || result.count() != 1 {
		t.Fatalf("dense unionInto = %v", result)
	}
	sparsePartial := &postingBits{words: bitset{1}, indexes: []int{0}}
	partial := make(bitset, 3)
	sparsePartial.unionInto(partial)
	if !partial.contains(0) || partial.count() != 1 {
		t.Fatalf("sparse unionInto = %v", partial)
	}
}
