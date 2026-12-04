package transcode

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vfast/internal/settings"
)

func TestConvertToWebVTT(t *testing.T) {
	srt := "\xEF\xBB\xBF1\r\n0:00:01,500 --> 0:00:03,250\r\nHello, world!\r\n\r\n2\r\n00:00:04,000 --> 00:00:05,100 align:middle\r\nLine 1\r\nLine 2\r\n"
	got, err := ConvertToWebVTT(".srt", []byte(srt))
	if err != nil {
		t.Fatal(err)
	}
	text := string(got)
	if !strings.HasPrefix(text, "WEBVTT\n\n") ||
		!strings.Contains(text, "00:00:01.500 --> 00:00:03.250\nHello, world!") ||
		!strings.Contains(text, "00:00:04.000 --> 00:00:05.100 align:middle") ||
		strings.Contains(text, "\n1\n") {
		t.Fatalf("unexpected srt->vtt output:\n%s", text)
	}

	ass := `[Script Info]
Title: Test

[Events]
Format: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text
Dialogue: 0,0:00:01.25,0:00:04.50,Default,,0,0,0,,{\pos(100,200)}First\NSecond\hLine
Dialogue: 0,0:00:05.1,0:00:06.1234,Default,,0,0,0,,{\i1}Styled{\i0}
`
	got, err = ConvertToWebVTT(".ass", []byte(ass))
	if err != nil {
		t.Fatal(err)
	}
	text = string(got)
	if !strings.Contains(text, "00:00:01.250 --> 00:00:04.500\nFirst\nSecond Line") ||
		!strings.Contains(text, "00:00:05.100 --> 00:00:06.123\nStyled") {
		t.Fatalf("unexpected ass->vtt output:\n%s", text)
	}

	vtt, err := ConvertToWebVTT("vtt", []byte("00:00:01.000 --> 00:00:02.000\nHi"))
	if err != nil || !strings.HasPrefix(string(vtt), "WEBVTT\n\n00:00:01.000") {
		t.Fatalf("vtt normalize = %q err=%v", vtt, err)
	}
	vttExisting, err := ConvertToWebVTT("vtt", []byte("WEBVTT\n\n00:00:01.000 --> 00:00:02.000\nHi"))
	if err != nil || strings.Count(string(vttExisting), "WEBVTT") != 1 {
		t.Fatalf("existing vtt = %q err=%v", vttExisting, err)
	}
	vttEmpty, err := ConvertToWebVTT("vtt", nil)
	if err != nil || string(vttEmpty) != "WEBVTT\n\n" {
		t.Fatalf("empty vtt = %q err=%v", vttEmpty, err)
	}

	if _, err := ConvertToWebVTT(".sub", []byte("invalid")); err == nil {
		t.Fatal("unsupported subtitle extension should fail")
	}
	if _, err := ConvertToWebVTT(".ass", []byte("[Script Info]\nTitle: NoEvents\n")); err == nil {
		t.Fatal("ass without [Events] should fail")
	}

	tmp := filepath.Join(t.TempDir(), "test.srt")
	if err := os.WriteFile(tmp, []byte("1\n00:00:01,000 --> 00:00:02,000\nFileCue\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fromFile, err := ConvertFileToWebVTT(tmp)
	if err != nil || !strings.Contains(string(fromFile), "FileCue") {
		t.Fatalf("ConvertFileToWebVTT = %q err=%v", fromFile, err)
	}
	if _, err := ConvertFileToWebVTT(tmp + ".missing"); err == nil {
		t.Fatal("missing subtitle file should fail")
	}
}

func TestSubtitleReadersRejectOversizedSources(t *testing.T) {
	path := filepath.Join(t.TempDir(), "small.srt")
	if err := os.WriteFile(path, []byte("1234"), 0o600); err != nil {
		t.Fatal(err)
	}
	if data, _, err := readSubtitleFileLimited(path, 4); err != nil || string(data) != "1234" {
		t.Fatalf("exact limit = %q, %v", data, err)
	}
	if _, _, err := readSubtitleFileLimited(path, 3); !errors.Is(err, errSubtitleTooLarge) {
		t.Fatalf("over limit = %v", err)
	}

	oversized := filepath.Join(t.TempDir(), "oversized.srt")
	if err := os.WriteFile(oversized, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(oversized, maxSubtitleBytes+1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := readExternalSubtitle(oversized); !errors.Is(err, errSubtitleTooLarge) {
		t.Fatalf("transcoder read = %v", err)
	}
	if _, err := ConvertFileToWebVTT(oversized); !errors.Is(err, errSubtitleTooLarge) {
		t.Fatalf("fallback read = %v", err)
	}
	mgr := NewManager("", filepath.Join(t.TempDir(), "work"), settings.Playback{})
	t.Cleanup(mgr.StopAll)
	if _, err := mgr.PrepareExternalSubtitle(t.Context(), oversized); !errors.Is(err, errSubtitleTooLarge) {
		t.Fatalf("prepared external read = %v", err)
	}
}

func TestPrepareExternalSubtitleCachesAndInvalidates(t *testing.T) {
	var nilMgr *Manager
	if _, err := nilMgr.PrepareExternalSubtitle(t.Context(), ""); !errors.Is(err, ErrUnsupportedSubtitle) {
		t.Fatalf("empty external path = %v", err)
	}
	if _, err := nilMgr.PrepareExternalSubtitle(t.Context(), "a.srt"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("nil manager = %v", err)
	}

	workDir := filepath.Join(t.TempDir(), "work")
	mgr := NewManager("", workDir, settings.Playback{})
	t.Cleanup(mgr.StopAll)

	if _, err := mgr.PrepareExternalSubtitle(t.Context(), filepath.Join(t.TempDir(), "missing.srt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing source = %v", err)
	}
	if _, err := mgr.PrepareExternalSubtitle(t.Context(), t.TempDir()); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("dir source = %v", err)
	}

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := mgr.PrepareExternalSubtitle(canceled, "a.srt"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled = %v", err)
	}

	badExt := filepath.Join(t.TempDir(), "bad.txt")
	if err := os.WriteFile(badExt, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := mgr.PrepareExternalSubtitle(t.Context(), badExt); !errors.Is(err, ErrUnsupportedSubtitle) {
		t.Fatalf("unsupported ext = %v", err)
	}

	srcDir := t.TempDir()
	srtPath := filepath.Join(srcDir, "movie.srt")
	if err := os.WriteFile(srtPath, []byte("1\n00:00:01,000 --> 00:00:02,000\nFirstCue\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cachedPath, err := mgr.PrepareExternalSubtitle(t.Context(), srtPath)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(cachedPath)
	if err != nil || !strings.Contains(string(data), "FirstCue") {
		t.Fatalf("cached vtt = %q, %v", data, err)
	}
	// Cache hit should return the exact same file path without rewriting.
	hitPath, err := mgr.PrepareExternalSubtitle(t.Context(), srtPath)
	if err != nil || hitPath != cachedPath {
		t.Fatalf("cache hit path = %q, want %q, err=%v", hitPath, cachedPath, err)
	}
	// Updating source size/content produces a new cached VTT.
	later := time.Now().Add(time.Minute)
	if err := os.WriteFile(srtPath, []byte("1\n00:00:01,000 --> 00:00:02,000\nUpdatedCueLine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(srtPath, later, later)
	updatedPath, err := mgr.PrepareExternalSubtitle(t.Context(), srtPath)
	if err != nil || updatedPath == cachedPath {
		t.Fatalf("updated path = %q vs %q, err=%v", updatedPath, cachedPath, err)
	}
	// Content changes with identical size and mtime must still invalidate.
	stableInfo, err := os.Stat(srtPath)
	if err != nil {
		t.Fatal(err)
	}
	sameSize := []byte("1\n00:00:01,000 --> 00:00:02,000\nChangedCueLine\n")
	if err := os.WriteFile(srtPath, sameSize, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(srtPath, stableInfo.ModTime(), stableInfo.ModTime()); err != nil {
		t.Fatal(err)
	}
	sameStatPath, err := mgr.PrepareExternalSubtitle(t.Context(), srtPath)
	if err != nil || sameStatPath == updatedPath {
		t.Fatalf("same-stat content change path = %q vs %q, err=%v", sameStatPath, updatedPath, err)
	}
	if err := convertExternalSubtitleFile(canceled, srtPath, nil, cachedPath); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled external convert = %v", err)
	}
	// DiskCacheUsage counts and cleans cached subtitle VTTs.
	beforeClean, err := mgr.DiskCacheUsage(t.Context(), false)
	if err != nil || beforeClean == 0 {
		t.Fatalf("subtitle disk usage = %d, %v", beforeClean, err)
	}
	afterClean, err := mgr.DiskCacheUsage(t.Context(), true)
	if err != nil || afterClean != 0 {
		t.Fatalf("subtitle disk usage after clean = %d, %v", afterClean, err)
	}
}
