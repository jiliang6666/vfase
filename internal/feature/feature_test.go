package feature

import (
	"context"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vfast/internal/model"
)

func TestMediaFingerprintOnlyTracksMedia(t *testing.T) {
	item := model.Item{ID: "a", Path: "/media/a.mkv", SizeBytes: 1024, Fingerprint: "scan-1"}
	media := MediaFingerprintOf(item)
	if media == "" {
		t.Fatal("media fingerprint is empty")
	}
	if media != MediaFingerprintOf(item) {
		t.Fatal("media fingerprint is not stable")
	}
	changed := item
	changed.Fingerprint = "scan-2"
	changed.SizeBytes = 2048
	if MediaFingerprintOf(changed) == media {
		t.Fatal("media size change should change media fingerprint")
	}
	renamed := item
	renamed.Path = "/media/b.mkv"
	if MediaFingerprintOf(renamed) == media {
		t.Fatal("media path change should change media fingerprint")
	}
	empty := model.Item{}
	if MediaFingerprintOf(empty) != "" {
		t.Fatal("item without media should not have media fingerprint")
	}
}

func TestFeatureMatchesUsesMediaIdentity(t *testing.T) {
	item := model.Item{ID: "a", Path: "/media/a.mkv", SizeBytes: 1024, Fingerprint: "scan-1"}
	value := Feature{
		ItemID:           item.ID,
		Fingerprint:      "scan-1",
		MediaFingerprint: MediaFingerprintOf(item),
		Version:          Version,
		Status:           "ok",
		Visual:           []float32{1},
	}
	if !value.Matches(item) {
		t.Fatal("feature should match item")
	}
	rescanned := item
	rescanned.Fingerprint = "scan-2"
	if !value.Matches(rescanned) {
		t.Fatal("scan fingerprint change should not invalidate feature")
	}
	replaced := rescanned
	replaced.SizeBytes = 2048
	if value.Matches(replaced) {
		t.Fatal("changed media should invalidate feature")
	}
	legacy := value
	legacy.MediaFingerprint = ""
	if !legacy.Matches(item) {
		t.Fatal("legacy feature should match equal scan fingerprint")
	}
	if legacy.Matches(rescanned) {
		t.Fatal("legacy feature should not match changed scan fingerprint")
	}
	invalid := value
	invalid.Status = "failed"
	if invalid.Matches(item) {
		t.Fatal("failed feature should not match")
	}
}

func TestFeatureLegacyAdoptable(t *testing.T) {
	item := model.Item{ID: "a", Path: "/media/a.mkv", SizeBytes: 1024, Fingerprint: "scan-1"}
	legacy := Feature{Version: Version, Status: "ok", Visual: []float32{1}, AnalyzedAt: 1000}
	if !legacy.LegacyAdoptable(item, 999*int64(time.Second)) {
		t.Fatal("unchanged media should be adoptable")
	}
	if legacy.LegacyAdoptable(item, 1001*int64(time.Second)) {
		t.Fatal("changed media should not be adoptable")
	}
	if legacy.LegacyAdoptable(item, 0) {
		t.Fatal("unknown media time should not be adoptable")
	}
	withMedia := legacy
	withMedia.MediaFingerprint = "media"
	if withMedia.LegacyAdoptable(item, 999*int64(time.Second)) {
		t.Fatal("feature with media fingerprint should not be adopted again")
	}
	if legacy.LegacyAdoptable(model.Item{}, 999*int64(time.Second)) {
		t.Fatal("item without media should not be adoptable")
	}
}

func TestSampleTimes(t *testing.T) {
	times := sampleTimes(100_000, 8)
	if len(times) != 8 {
		t.Fatalf("times = %d", len(times))
	}
	if times[0] != 5_000 || times[7] != 95_000 {
		t.Fatalf("range = %d..%d", times[0], times[7])
	}
	for i := 1; i < len(times); i++ {
		if times[i] <= times[i-1] {
			t.Fatalf("not ascending: %v", times)
		}
	}
	if got := sampleTimes(0, 8); got != nil {
		t.Fatalf("zero duration = %v", got)
	}
}

func TestParseKeyframeTimes(t *testing.T) {
	got := parseKeyframeTimes([]byte("0.000000\n1.500000,\nbad\n2.250000\n"))
	if len(got) != 3 || got[0] != 0 || got[1] != 1500 || got[2] != 2250 {
		t.Fatalf("keyframes = %v", got)
	}
}

func TestNearDuplicateRejectsEmptyAndFarHashes(t *testing.T) {
	base := Feature{FramePHash: []uint64{0xffffffffffffffff, 0xaaaaaaaaaaaaaaaa}}
	same := Feature{FramePHash: []uint64{0xffffffffffffffff, 0xaaaaaaaaaaaaaaaa}}
	if ok, distance := base.NearDuplicate(same); !ok || distance != 0 {
		t.Fatalf("duplicate = %v/%d", ok, distance)
	}
	empty := Feature{}
	if ok, _ := base.NearDuplicate(empty); ok {
		t.Fatal("empty hash should not match")
	}
	far := Feature{FramePHash: []uint64{0x0f0f0f0f0f0f0f0f, 0xf0f0f0f0f0f0f0f0}}
	if ok, _ := base.NearDuplicate(far); ok {
		t.Fatal("far hashes should not match")
	}
	zero := Feature{FramePHash: []uint64{0, 0}}
	if ok, _ := base.NearDuplicate(zero); ok {
		t.Fatal("zero hashes should be ignored")
	}
}

func TestFeatureValid(t *testing.T) {
	valid := Feature{Status: "ok", Version: Version, Visual: []float32{1}}
	if !valid.Valid() {
		t.Fatal("valid feature rejected")
	}
	cases := []Feature{
		{Status: "failed", Version: Version, Visual: []float32{1}},
		{Status: "ok", Version: Version + 1, Visual: []float32{1}},
		{Status: "ok", Version: Version},
	}
	for _, value := range cases {
		if value.Valid() {
			t.Fatalf("invalid feature accepted: %+v", value)
		}
	}
}

func TestOptionsWithDefaults(t *testing.T) {
	defaults := DefaultOptions()
	empty := Options{}.WithDefaults()
	if empty.Frames != defaults.Frames || empty.Width != defaults.Width ||
		empty.Height != defaults.Height || empty.AudioSeconds != defaults.AudioSeconds ||
		empty.CommandTimeout != defaults.CommandTimeout {
		t.Fatalf("defaults = %+v", empty)
	}
	clamped := Options{
		Frames:         100,
		Width:          1000,
		Height:         1,
		AudioSeconds:   -1,
		CommandTimeout: -1,
	}.WithDefaults()
	if clamped.Frames != 64 || clamped.Width != 512 || clamped.Height != defaults.Height {
		t.Fatalf("clamped = %+v", clamped)
	}
	if clamped.AudioSeconds != defaults.AudioSeconds || clamped.CommandTimeout != defaults.CommandTimeout {
		t.Fatalf("negative defaults = %+v", clamped)
	}
}

func TestAudioVector(t *testing.T) {
	silence := audioVector(nil)
	if len(silence) != 14 {
		t.Fatalf("silence dims = %d", len(silence))
	}
	var total float32
	for _, value := range silence {
		total += value
	}
	if total != 0 {
		t.Fatalf("silence vector = %v", silence)
	}

	samples := make([]float32, 8000)
	for i := range samples {
		samples[i] = float32(math.Sin(2 * math.Pi * 440 * float64(i) / 8000))
	}
	active := audioVector(samples)
	if len(active) != 14 {
		t.Fatalf("active dims = %d", len(active))
	}
	var activeTotal float32
	for _, value := range active {
		activeTotal += value
	}
	if activeTotal <= 0 {
		t.Fatalf("active vector = %v", active)
	}
}

func TestPCM16ToFloat(t *testing.T) {
	if got := pcm16ToFloat([]byte{0x01}); got != nil {
		t.Fatalf("odd input = %v", got)
	}
	got := pcm16ToFloat([]byte{
		0x00, 0x80,
		0xff, 0xff,
		0x00, 0x00,
		0x01, 0x00,
		0xff, 0x7f,
	})
	want := []float32{-1, -1.0 / 32768, 0, 1.0 / 32768, 32767.0 / 32768}
	if len(got) != len(want) {
		t.Fatalf("samples = %v", got)
	}
	for index := range got {
		if got[index] != want[index] {
			t.Fatalf("sample %d = %v, want %v", index, got[index], want[index])
		}
	}
}

func TestFrameVectorAndPHash(t *testing.T) {
	red := testFrame(32, 32, 255, 0, 0)
	blue := testFrame(32, 32, 0, 0, 255)
	redVector := frameVector(red)
	blueVector := frameVector(blue)
	if len(redVector) == 0 || len(blueVector) == 0 {
		t.Fatal("empty visual vectors")
	}
	if cosine32(redVector, blueVector) > 0.99 {
		t.Fatal("different colors should not be identical")
	}
	if perceptualHash(red) != 0 {
		t.Fatal("solid frame should produce an empty pHash")
	}
	checker := testCheckerFrame(32, 32)
	if perceptualHash(checker) == 0 {
		t.Fatal("checker frame should produce a non-empty pHash")
	}
	visual, hashes, diffs := aggregateFrames([]rgbFrame{red, checker})
	if len(visual) == 0 || len(hashes) != 2 || len(diffs) != 2 {
		t.Fatalf("aggregate = %d/%d/%d", len(visual), len(hashes), len(diffs))
	}
}

func cosine32(left, right []float32) float64 {
	dot, leftNorm, rightNorm := 0.0, 0.0, 0.0
	for i := 0; i < len(left) && i < len(right); i++ {
		dot += float64(left[i] * right[i])
		leftNorm += float64(left[i] * left[i])
		rightNorm += float64(right[i] * right[i])
	}
	if leftNorm == 0 || rightNorm == 0 {
		return 0
	}
	return dot / math.Sqrt(leftNorm*rightNorm)
}

func TestExtractorWithFFmpeg(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe not installed")
	}
	path := filepath.Join(t.TempDir(), "sample.mp4")
	command := exec.Command("ffmpeg", "-y", "-v", "error",
		"-f", "lavfi", "-i", "testsrc=size=160x120:rate=10:duration=6",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=6",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", path)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("generate video: %v %s", err, output)
	}
	extractor := NewExtractor(Options{
		Frames:         4,
		Width:          64,
		Height:         64,
		CommandTimeout: 30 * time.Second,
	})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	value, err := extractor.Extract(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if value.DurationMS < 5000 || value.DurationMS > 7000 {
		t.Fatalf("duration = %d", value.DurationMS)
	}
	if len(value.FrameTimestampMS) != 4 || len(value.FramePHash) != 4 {
		t.Fatalf("frames = %d/%d", len(value.FrameTimestampMS), len(value.FramePHash))
	}
	if len(value.Visual) == 0 || len(value.Rhythm) == 0 || len(value.Audio) != 14 {
		t.Fatalf("vectors = %d/%d/%d", len(value.Visual), len(value.Rhythm), len(value.Audio))
	}

	second, err := extractor.Extract(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if ok, _ := value.NearDuplicate(second); !ok {
		t.Fatal("same file should be a near duplicate")
	}
}

func TestExtractErrorBranches(t *testing.T) {
	extractor := NewExtractor(Options{Frames: 2, Width: 32, Height: 32})
	if _, err := extractor.Extract(context.Background(), ""); err == nil {
		t.Fatal("empty path should fail")
	}

	failingProbe := writeTool(t, "#!/bin/sh\nexit 1\n")
	extractor = NewExtractor(Options{FFprobe: failingProbe, Frames: 2, Width: 32, Height: 32})
	if _, err := extractor.Extract(context.Background(), "video.mp4"); err == nil {
		t.Fatal("failing probe should fail")
	}

	badJSONProbe := writeTool(t, "#!/bin/sh\nprintf 'not-json\\n'\n")
	extractor = NewExtractor(Options{FFprobe: badJSONProbe, Frames: 2, Width: 32, Height: 32})
	if _, err := extractor.Extract(context.Background(), "video.mp4"); err == nil {
		t.Fatal("invalid probe json should fail")
	}

	zeroDurationProbe := writeTool(t, "#!/bin/sh\nprintf '{\"format\":{\"duration\":\"0\"}}\\n'\n")
	extractor = NewExtractor(Options{FFprobe: zeroDurationProbe, Frames: 2, Width: 32, Height: 32})
	if _, err := extractor.Extract(context.Background(), "video.mp4"); err == nil {
		t.Fatal("zero duration should fail")
	}

	slowProbe := writeTool(t, "#!/bin/sh\nsleep 0.5\n")
	extractor = NewExtractor(Options{
		FFprobe:        slowProbe,
		Frames:         2,
		Width:          32,
		Height:         32,
		CommandTimeout: 50 * time.Millisecond,
	})
	if _, err := extractor.Extract(context.Background(), "video.mp4"); err == nil ||
		!strings.Contains(err.Error(), "超时") {
		t.Fatalf("timeout error = %v", err)
	}
}

func TestExtractShortFrameAndAudioFailure(t *testing.T) {
	goodProbe := writeTool(t, `#!/bin/sh
case "$*" in
  *format=duration*) printf '{"format":{"duration":"10.0"}}\n' ;;
  *frame=pts_time*) printf '0.0\n2.0\n' ;;
  *) exit 1 ;;
esac
`)
	shortFrame := writeTool(t, `#!/bin/sh
case "$*" in
  *rawvideo*) printf 'x' ;;
  *s16le*) printf '' ;;
  *) exit 1 ;;
esac
`)
	extractor := NewExtractor(Options{
		FFmpeg: shortFrame, FFprobe: goodProbe, Frames: 2, Width: 32, Height: 32,
	})
	if _, err := extractor.Extract(context.Background(), "video.mp4"); err == nil ||
		!strings.Contains(err.Error(), "帧字节不足") {
		t.Fatalf("short frame error = %v", err)
	}

	frameOnly := writeTool(t, `#!/bin/sh
case "$*" in
  *rawvideo*) dd if=/dev/zero bs=3072 count=1 2>/dev/null ;;
  *s16le*) exit 1 ;;
  *) exit 1 ;;
esac
`)
	extractor = NewExtractor(Options{
		FFmpeg: frameOnly, FFprobe: goodProbe, Frames: 2, Width: 32, Height: 32,
	})
	value, err := extractor.Extract(context.Background(), "video.mp4")
	if err != nil {
		t.Fatal(err)
	}
	if len(value.Audio) != 14 || len(value.FramePHash) != 2 {
		t.Fatalf("audio failure feature = %+v", value)
	}
}

func writeTool(t *testing.T, script string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tool")
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func testFrame(width, height int, r, g, b byte) rgbFrame {
	pixels := make([]byte, width*height*3)
	for i := 0; i < len(pixels); i += 3 {
		pixels[i] = r
		pixels[i+1] = g
		pixels[i+2] = b
	}
	return rgbFrame{Width: width, Height: height, Pixels: pixels}
}

func testCheckerFrame(width, height int) rgbFrame {
	pixels := make([]byte, width*height*3)
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			offset := (y*width + x) * 3
			value := byte(0)
			if (x/2+y/2)%2 == 0 {
				value = 255
			}
			pixels[offset] = value
			pixels[offset+1] = value
			pixels[offset+2] = value
		}
	}
	return rgbFrame{Width: width, Height: height, Pixels: pixels}
}
