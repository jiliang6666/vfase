package transcode

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vfast/internal/model"
	"vfast/internal/settings"
)

func TestEmbeddedSubtitleCacheSharesJobsAndBoundsConcurrency(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VFAST_TEST_SUBTITLE_DIR", dir)
	ffmpeg := filepath.Join(dir, "fake-ffmpeg")
	script := `#!/bin/sh
for output do :; done
echo run >> "$VFAST_TEST_SUBTITLE_DIR/started"
while [ ! -f "$VFAST_TEST_SUBTITLE_DIR/release" ]; do sleep 0.02; done
if [ -f "$VFAST_TEST_SUBTITLE_DIR/fail" ]; then exit 1; fi
cat <<'VTT' > "$output"
WEBVTT

00:00:00.000 --> 00:00:01.000
Hello
VTT
`
	if err := os.WriteFile(ffmpeg, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	source := model.MediaSource{ID: "media", Path: filepath.Join(dir, "source.mkv")}
	if err := os.WriteFile(source.Path, []byte("first version"), 0o600); err != nil {
		t.Fatal(err)
	}
	cache := newSubtitleCache(filepath.Join(dir, "cache"))
	t.Cleanup(cache.stop)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream := model.MediaStream{Index: 2, Type: "Subtitle", Codec: "subrip"}
	type result struct {
		path string
		err  error
	}
	request := func(ctx context.Context, track model.MediaStream) <-chan result {
		done := make(chan result, 1)
		go func() {
			path, err := cache.extract(ctx, ffmpeg, source, track, "vtt")
			done <- result{path: path, err: err}
		}()
		return done
	}
	started := filepath.Join(dir, "started")
	waitForWorkers := func(count int) {
		t.Helper()
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			data, _ := os.ReadFile(started)
			if strings.Count(string(data), "\n") >= count {
				return
			}
			select {
			case <-ctx.Done():
				t.Fatalf("did not start %d workers: %q", count, data)
			case <-ticker.C:
			}
		}
	}

	callerCtx, cancelCaller := context.WithCancel(ctx)
	defer cancelCaller()
	first := request(callerCtx, stream)
	waitForWorkers(1)
	cancelCaller()
	if got := <-first; !errors.Is(got.err, context.Canceled) {
		t.Fatalf("first caller = %+v", got)
	}
	same := request(ctx, stream)
	secondStream := stream
	secondStream.Index++
	second := request(ctx, secondStream)
	waitForWorkers(2)
	thirdStream := secondStream
	thirdStream.Index++
	if got := <-request(ctx, thirdStream); !errors.Is(got.err, ErrQuotaExceeded) {
		t.Fatalf("third distinct track = %+v", got)
	}
	if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	text, secondText := <-same, <-second
	if text.err != nil || secondText.err != nil || text.path == secondText.path || !validSubtitleFile(text.path, "vtt") {
		t.Fatalf("shared results = %+v %+v", text, secondText)
	}
	if hit := <-request(ctx, stream); hit != text {
		t.Fatalf("disk cache hit = %+v, want %+v", hit, text)
	}
	if data, err := os.ReadFile(started); err != nil || strings.Count(string(data), "\n") != 2 {
		t.Fatalf("wanted exactly two workers, marker = %s (%v)", data, err)
	}

	if err := os.WriteFile(text.path, []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}
	if hit := <-request(ctx, stream); hit != text || !validSubtitleFile(hit.path, "vtt") {
		t.Fatalf("cache repair = %+v, want %+v", hit, text)
	}
	if err := os.WriteFile(source.Path, []byte("new media, different size"), 0o600); err != nil {
		t.Fatal(err)
	}
	fail := filepath.Join(dir, "fail")
	if err := os.WriteFile(fail, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if got := <-request(ctx, stream); got.err == nil || got.path != "" {
		t.Fatalf("failed extraction = %+v", got)
	}
	if err := os.Remove(fail); err != nil {
		t.Fatal(err)
	}
	updated := <-request(ctx, stream)
	if updated.err != nil || updated.path == text.path || !validSubtitleFile(updated.path, "vtt") {
		t.Fatalf("cache after source change = %+v, old = %+v", updated, text)
	}
}

func TestManagerEmbeddedSubtitleShutdownAndValidation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("VFAST_TEST_SUBTITLE_DIR", dir)
	ffmpeg := filepath.Join(dir, "fake-ffmpeg")
	if err := os.WriteFile(ffmpeg, []byte(`#!/bin/sh
echo started > "$VFAST_TEST_SUBTITLE_DIR/started"
exec sleep 30
`), 0o700); err != nil {
		t.Fatal(err)
	}
	cache := newSubtitleCache(filepath.Join(dir, "cache"))
	manager := &Manager{caps: Capabilities{Available: true, FFmpegPath: ffmpeg}, subtitles: cache}
	t.Cleanup(manager.StopAll)
	source := model.MediaSource{ID: "media", Path: filepath.Join(dir, "source.mkv")}
	stream := model.MediaStream{Index: 2, Type: "Subtitle", Codec: "subrip"}
	if _, err := manager.ExtractSubtitle(t.Context(), source, stream); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing source returned %v", err)
	}
	if err := os.Mkdir(source.Path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := manager.ExtractSubtitle(t.Context(), source, stream); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("directory source returned %v", err)
	}
	source.Path = filepath.Join(dir, "film.mkv")
	if err := os.WriteFile(source.Path, []byte("source"), 0o600); err != nil {
		t.Fatal(err)
	}
	invalid := stream
	invalid.Codec = "dvd_subtitle"
	if _, err := manager.ExtractSubtitle(t.Context(), source, invalid); !errors.Is(err, ErrUnsupportedSubtitle) {
		t.Fatalf("unsupported bitmap subtitle returned %v", err)
	}
	if _, err := (&Manager{}).ExtractSubtitle(t.Context(), source, stream); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("manager without ffmpeg returned %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := manager.ExtractSubtitle(ctx, source, stream); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled caller returned %v", err)
	}
	result := make(chan error, 1)
	go func() {
		_, err := manager.ExtractSubtitle(t.Context(), source, stream)
		result <- err
	}()
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("subtitle worker did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	manager.StopAll()
	if err := <-result; err == nil {
		t.Fatal("stopped worker reported a successful extraction")
	}
	if _, err := manager.ExtractSubtitle(t.Context(), source, stream); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("stopped manager returned %v", err)
	}
	entries, err := os.ReadDir(cache.dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("shutdown left cache files: %v, %v", entries, err)
	}
}

func TestManagerExtractsPGSWithoutConvertingBitmap(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	dir := t.TempDir()
	source := model.MediaSource{ID: "pgs", Path: filepath.Join(dir, "source.sup")}
	packets, err := hex.DecodeString("5047000000000000000016000b00a0005a1000008000000050470000000000000000800000")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(source.Path, packets, 0o600); err != nil {
		t.Fatal(err)
	}
	manager := NewManager(ffmpeg, filepath.Join(dir, "work"), settings.DefaultPlayback())
	t.Cleanup(manager.StopAll)
	stream := model.MediaStream{Type: "Subtitle", Codec: "hdmv_pgs_subtitle", Index: 0}
	path, err := manager.ExtractSubtitle(t.Context(), source, stream)
	if err != nil || filepath.Ext(path) != ".sup" {
		t.Fatalf("PGS delivery path = %q (%v)", path, err)
	}
	extracted, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(extracted, packets) {
		t.Fatalf("PGS packets changed: got %x, expected %x (%v)", extracted, packets, err)
	}
	external := stream
	external.IsExternal, external.ExternalPath, external.Codec = true, "source.ass", "ass"
	if SubtitleFormat(external) != "vtt" {
		t.Fatal("external ASS should continue to be delivered as WebVTT")
	}
	if _, err := manager.ExtractSubtitle(t.Context(), source, external); !errors.Is(err, ErrUnsupportedSubtitle) {
		t.Fatalf("external subtitle routed to embedded extractor: %v", err)
	}
	external.ExternalPath = ""
	if SubtitleFormat(external) != "" || SubtitleFormat(model.MediaStream{Type: "Audio", Codec: "text"}) != "" {
		t.Fatal("unavailable or non-subtitle stream advertised for delivery")
	}
}

func TestEmbeddedSubtitleDoesNotPublishAfterSourceChange(t *testing.T) {
	dir := t.TempDir()
	source := model.MediaSource{ID: "media", Path: filepath.Join(dir, "source.mkv")}
	t.Setenv("VFAST_TEST_SUBTITLE_SOURCE", source.Path)
	if err := os.WriteFile(source.Path, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	ffmpeg := filepath.Join(dir, "fake-ffmpeg")
	if err := os.WriteFile(ffmpeg, []byte(`#!/bin/sh
for output do :; done
echo modified >> "$VFAST_TEST_SUBTITLE_SOURCE"
echo WEBVTT > "$output"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	cache := newSubtitleCache(filepath.Join(dir, "cache"))
	t.Cleanup(cache.stop)
	stream := model.MediaStream{Type: "Subtitle", Codec: "ass", Index: 2}
	if path, err := cache.extract(t.Context(), ffmpeg, source, stream, "vtt"); path != "" || err == nil ||
		!strings.Contains(err.Error(), "media changed") {
		t.Fatalf("source changed during extraction: %q (%v)", path, err)
	}
	entries, err := os.ReadDir(cache.dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("changed source left cache files: %v (%v)", entries, err)
	}
}
