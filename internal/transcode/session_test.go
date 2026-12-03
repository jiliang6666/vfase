package transcode

import (
	"os"
	"path/filepath"
	"testing"
)

func TestHighestProducedSegmentLocked(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"seg_00003.ts", "seg_00012.ts", "seg_bad.ts", "other.ts", "seg_00004.ts.tmp"} {
		if err := os.WriteFile(filepath.Join(dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	session := &Session{Dir: dir, runStartSeg: 2}
	if got := session.highestProducedSegmentLocked(); got != 12 {
		t.Fatalf("highest segment = %d, want 12", got)
	}
	session.runStartSeg = 20
	if got := session.highestProducedSegmentLocked(); got != 20 {
		t.Fatalf("start segment floor = %d, want 20", got)
	}
	session.Dir = filepath.Join(dir, "missing")
	if got := session.highestProducedSegmentLocked(); got != 20 {
		t.Fatalf("missing directory = %d, want 20", got)
	}
}
