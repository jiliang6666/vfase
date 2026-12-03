package scanner

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"vfast/internal/catalog"
)

func TestParseFractionAndStreamHelpers(t *testing.T) {
	if got := parseFraction("30000/1001"); got != 29.97 {
		t.Fatalf("30000/1001 = %v", got)
	}
	if got := parseFraction("24"); got != 24 {
		t.Fatalf("24 = %v", got)
	}
	for _, invalid := range []string{"", "0/0", "24/0", "bad/1", "1/bad", "-1", "2000", "NaN"} {
		if got := parseFraction(invalid); got != 0 {
			t.Fatalf("parseFraction(%q) = %v, want 0", invalid, got)
		}
	}
	if canonicalStreamType("VIDEO") != "Video" || canonicalStreamType("audio") != "Audio" ||
		canonicalStreamType("subtitle") != "Subtitle" || canonicalStreamType("data") != "" {
		t.Fatal("canonicalStreamType mismatch")
	}
	if _, err := ProbeMedia(context.Background(), "", "/tmp/a.mp4"); err == nil {
		t.Fatal("empty ffprobe should fail")
	}
}

func TestProbeMediaAndScannerIntegration(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "ffprobe")
	body := `#!/bin/sh
cat <<'JSON'
{
  "format": {"duration": "125.5", "bit_rate": "4800000"},
  "streams": [
    {"index": 0, "codec_type": "video", "codec_name": "hevc", "width": 1920, "height": 1080, "bit_rate": "4500000", "avg_frame_rate": "24000/1001", "r_frame_rate": "24/1", "disposition": {"default": 1}},
    {"index": 1, "codec_type": "audio", "codec_name": "aac", "channels": 2, "bit_rate": "192000", "tags": {"language": "jpn"}},
    {"index": 2, "codec_type": "subtitle", "codec_name": "subrip", "tags": {"language": "eng", "title": "English"}},
    {"index": 3, "codec_type": "data"}
  ]
}
JSON
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	mediaRoot := filepath.Join(dir, "media")
	movieDir := filepath.Join(mediaRoot, "ABC-123")
	if err := os.MkdirAll(movieDir, 0o755); err != nil {
		t.Fatal(err)
	}
	videoPath := filepath.Join(movieDir, "ABC-123.mkv")
	if err := os.WriteFile(videoPath, []byte("video"), 0o644); err != nil {
		t.Fatal(err)
	}
	subPath := filepath.Join(movieDir, "ABC-123.chi.srt")
	if err := os.WriteFile(subPath, []byte("1\n00:00:01,000 --> 00:00:02,000\nHello\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := catalog.Open(filepath.Join(dir, "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}

	sc := New(store, "nfo", 2, nil)
	sc.SetFFprobe(script)
	res, err := sc.ScanLibrary(context.Background(), Library{ID: "lib", Name: "Lib", Roots: []string{mediaRoot}}, nil)
	if err != nil {
		t.Fatalf("scan failed: %v", err)
	}
	if res.Stats.Added != 1 {
		t.Fatalf("stats = %+v", res.Stats)
	}
	snap, err := store.LoadSnapshot(context.Background())
	if err != nil || len(snap.Items) != 1 {
		t.Fatalf("snapshot = %+v err=%v", snap, err)
	}
	item := snap.Items[0]
	if item.RuntimeTicks != 1255000000 || len(item.Sources) != 1 || item.Sources[0].Bitrate != 4800000 {
		t.Fatalf("probed item = %+v", item)
	}
	if len(item.Sources[0].Streams) != 4 {
		t.Fatalf("streams = %+v", item.Sources[0].Streams)
	}
	ext := item.Sources[0].Streams[3]
	if !ext.IsExternal || ext.Codec != "srt" || ext.Language != "chi" || ext.Index != 3 {
		t.Fatalf("external subtitle = %+v", ext)
	}

	// Rescan without changes skips; adding a second subtitle changes fingerprint and updates.
	res2, err := sc.ScanLibrary(context.Background(), Library{ID: "lib", Name: "Lib", Roots: []string{mediaRoot}}, nil)
	if err != nil || res2.Stats.Skipped != 1 {
		t.Fatalf("second scan = %+v err=%v", res2, err)
	}
	if err := os.WriteFile(filepath.Join(movieDir, "ABC-123.vtt"), []byte("WEBVTT\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res3, err := sc.ScanLibrary(context.Background(), Library{ID: "lib", Name: "Lib", Roots: []string{mediaRoot}}, nil)
	if err != nil || res3.Stats.Updated != 1 {
		t.Fatalf("third scan after adding subtitle = %+v err=%v", res3, err)
	}
	if got := DiscoverExternalSubtitles("", nil, 0); got != nil {
		t.Fatalf("empty subtitles = %+v", got)
	}
	if _, err := parseFFprobeJSON([]byte("{")); err == nil {
		t.Fatal("invalid json should fail")
	}
}
