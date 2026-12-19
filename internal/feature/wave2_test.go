package feature

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func makeTestBox(typ string, payload []byte) []byte {
	out := make([]byte, 8+len(payload))
	binary.BigEndian.PutUint32(out[0:4], uint32(len(out)))
	copy(out[4:8], typ)
	copy(out[8:], payload)
	return out
}

func makeTestFullBox(typ string, version byte, body []byte) []byte {
	payload := make([]byte, 4+len(body))
	payload[0] = version
	copy(payload[4:], body)
	return makeTestBox(typ, payload)
}

func TestProbeUsesPureGoMP4KeyframesAndBatchedFFmpeg(t *testing.T) {
	mdhd := make([]byte, 16)
	binary.BigEndian.PutUint32(mdhd[8:12], 1000)
	stts := make([]byte, 12)
	binary.BigEndian.PutUint32(stts[0:4], 1)
	binary.BigEndian.PutUint32(stts[4:8], 6)
	binary.BigEndian.PutUint32(stts[8:12], 1000)
	stss := make([]byte, 16)
	binary.BigEndian.PutUint32(stss[0:4], 3)
	binary.BigEndian.PutUint32(stss[4:8], 1)
	binary.BigEndian.PutUint32(stss[8:12], 3)
	binary.BigEndian.PutUint32(stss[12:16], 5)
	vide := makeTestFullBox("hdlr", 0, append([]byte{0, 0, 0, 0}, []byte("vide")...))
	mp4Bytes := makeTestBox("moov", makeTestBox("trak", makeTestBox("mdia",
		append(append(vide, makeTestFullBox("mdhd", 0, mdhd)...),
			makeTestBox("minf", makeTestBox("stbl", append(makeTestFullBox("stts", 0, stts), makeTestFullBox("stss", 0, stss)...)))...))))

	mp4Path := filepath.Join(t.TempDir(), "purego.mp4")
	if err := os.WriteFile(mp4Path, mp4Bytes, 0o644); err != nil {
		t.Fatal(err)
	}

	// Fake ffprobe rejects -skip_frame nokey so test proves MP4 keyframe parsing skips ffprobe keyframes.
	probeNoNokey := writeTool(t, `#!/bin/sh
case "$*" in
  *format=duration*) printf '{"format":{"duration":"6.0"}}\n' ;;
  *nokey*) echo "ffprobe keyframe scan should be skipped for MP4" >&2; exit 2 ;;
  *) exit 1 ;;
esac
`)
	// Fake ffmpeg emits exact batched rawvideo (2*3072 bytes) and batched s16le audio in one call.
	batchedFFmpeg := writeTool(t, `#!/bin/sh
case "$*" in
  *filter_complex*rawvideo*) dd if=/dev/zero bs=6144 count=1 2>/dev/null ;;
  *filter_complex*s16le*) dd if=/dev/zero bs=64 count=1 2>/dev/null ;;
  *) exit 1 ;;
esac
`)
	extractor := NewExtractor(Options{
		FFmpeg:  batchedFFmpeg,
		FFprobe: probeNoNokey,
		Frames:  2,
		Width:   32,
		Height:  32,
	})
	feat, err := extractor.Extract(context.Background(), mp4Path)
	if err != nil {
		t.Fatalf("Extract with pure-Go MP4 + batched ffmpeg failed: %v", err)
	}
	if feat.DurationMS != 6000 || len(feat.FramePHash) != 2 || len(feat.Audio) != 14 {
		t.Fatalf("unexpected feature: %+v", feat)
	}
	if _, ok := extractor.readFramesBatched(context.Background(), mp4Path, nil); ok {
		t.Fatal("empty batched times should fail cleanly")
	}
	if frames, err := extractor.readFrames(context.Background(), mp4Path, nil); err != nil || len(frames) != 0 {
		t.Fatalf("empty readFrames = (%v, %v)", frames, err)
	}
}

func TestSupportsBatchedSeekSkipsLegacyContainers(t *testing.T) {
	for _, fast := range []string{"/media/a.mp4", "/media/b.MKV", "/media/c.mov", "/media/d.m4v", "/media/e.webm"} {
		if !supportsBatchedSeek(fast) {
			t.Fatalf("supportsBatchedSeek(%q) = false, want true", fast)
		}
	}
	for _, slow := range []string{"/media/a.wmv", "/media/b.ASF", "/media/c.avi", "/media/d.rmvb", "/media/e.ts"} {
		if supportsBatchedSeek(slow) {
			t.Fatalf("supportsBatchedSeek(%q) = true, want false", slow)
		}
	}

	wmvPath := filepath.Join(t.TempDir(), "legacy.wmv")
	if err := os.WriteFile(wmvPath, []byte("wmv"), 0o644); err != nil {
		t.Fatal(err)
	}
	probe := writeTool(t, `#!/bin/sh
case "$*" in
  *format=duration*) printf '{"format":{"duration":"10.0"}}\n' ;;
  *nokey*) exit 0 ;;
  *) exit 1 ;;
esac
`)
	// Reject -filter_complex so test proves .wmv skips batched multi-input ffmpeg cleanly.
	singleOnlyFFmpeg := writeTool(t, `#!/bin/sh
case "$*" in
  *filter_complex*) echo "legacy container should not use -filter_complex batching" >&2; exit 2 ;;
  *rawvideo*) dd if=/dev/zero bs=3072 count=1 2>/dev/null ;;
  *s16le*) dd if=/dev/zero bs=16 count=1 2>/dev/null ;;
  *) exit 1 ;;
esac
`)
	extractor := NewExtractor(Options{
		FFmpeg:  singleOnlyFFmpeg,
		FFprobe: probe,
		Frames:  3,
		Width:   32,
		Height:  32,
	})
	feat, err := extractor.Extract(context.Background(), wmvPath)
	if err != nil {
		t.Fatalf("Extract legacy .wmv failed: %v", err)
	}
	if feat.DurationMS != 10000 || len(feat.FramePHash) != 3 {
		t.Fatalf("unexpected legacy .wmv feature: %+v", feat)
	}
}
