package transcode

import (
	"context"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vfast/internal/model"
	"vfast/internal/settings"
)

func writeFakeFFmpeg(t *testing.T, dir string, encoders string, segmentScript string) string {
	t.Helper()
	path := filepath.Join(dir, "ffmpeg")
	script := `#!/bin/sh
if [ "$1" = "-hide_banner" ] && [ "$2" = "-encoders" ]; then
  cat <<'ENC'
` + encoders + `
ENC
  exit 0
fi
` + segmentScript + `
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestProbeCapabilitiesAndBackendSelection(t *testing.T) {
	dir := t.TempDir()
	device := filepath.Join(dir, "renderD128")
	if err := os.WriteFile(device, []byte{}, 0o644); err != nil {
		t.Fatal(err)
	}
	ffmpeg := writeFakeFFmpeg(t, dir, " V..... h264_qsv\n V..... hevc_qsv\n V..... h264_vaapi\n V..... libx264\n", "")
	caps := ProbeCapabilities(ffmpeg, device)
	if !caps.Available || !caps.DeviceReady || caps.PreferredBackend != "qsv" || !caps.HasEncoder("h264_qsv") {
		t.Fatalf("caps = %+v", caps)
	}
	if selectPreferredBackend(caps, "vaapi") != "vaapi" ||
		selectPreferredBackend(caps, "software") != "software" ||
		selectPreferredBackend(caps, "qsv") != "qsv" {
		t.Fatal("backend preference mismatch")
	}

	// Device missing disables QSV/VAAPI and selects software.
	capsNoDev := ProbeCapabilities(ffmpeg, filepath.Join(dir, "missing"))
	if capsNoDev.DeviceReady || capsNoDev.PreferredBackend != "software" {
		t.Fatalf("caps without device = %+v", capsNoDev)
	}
	if selectPreferredBackend(capsNoDev, "qsv") != "none" || selectPreferredBackend(capsNoDev, "vaapi") != "none" {
		t.Fatal("hw backend should be none without device")
	}

	// Missing ffmpeg binary.
	missing := ProbeCapabilities(filepath.Join(dir, "nope"), device)
	if missing.Available || missing.PreferredBackend != "none" || selectPreferredBackend(missing, "auto") != "none" {
		t.Fatalf("missing ffmpeg caps = %+v", missing)
	}
}

func TestNegotiateModes(t *testing.T) {
	caps := Capabilities{Available: true, PreferredBackend: "software", Encoders: []string{"libx264", "libx265"}}
	policy := settings.DefaultPlayback()
	mp4 := model.MediaSource{
		ID: "s1", Container: "mp4", Bitrate: 2_000_000, Path: "/media/a.mp4",
		Streams: []model.MediaStream{
			{Index: 0, Type: "Video", Codec: "h264", Width: 1920, Height: 1080},
			{Index: 1, Type: "Audio", Codec: "aac", Channels: 2},
		},
	}
	baseReq := NegotiateRequest{
		EnableDirectPlay:     true,
		EnableDirectStream:   true,
		EnableTranscoding:    true,
		AllowVideoStreamCopy: true,
		AllowAudioStreamCopy: true,
		DirectPlayContainers: []string{"mp4", "m4v", "mov"},
		VideoCodecs:          []string{"h264", "hevc"},
		AudioCodecs:          []string{"aac", "ac3"},
		AudioStreamIndex:     -1,
	}
	plan := Negotiate(mp4, baseReq, caps, policy)
	if !plan.SupportsDirectPlay || plan.Mode != ModeDirect {
		t.Fatalf("mp4 should direct play: %+v", plan)
	}

	mkv := mp4
	mkv.Container = "mkv"
	plan = Negotiate(mkv, baseReq, caps, policy)
	if plan.SupportsDirectPlay || !plan.SupportsTranscoding || plan.Mode != ModeRemux || plan.VideoCodec != "copy" {
		t.Fatalf("mkv compatible codecs should remux: %+v", plan)
	}

	downscale := baseReq
	downscale.MaxWidth = 1280
	downscale.MaxHeight = 720
	plan = Negotiate(mkv, downscale, caps, policy)
	if plan.Mode != ModeTranscode || plan.VideoCodec != "h264" {
		t.Fatalf("downscale should transcode: %+v", plan)
	}

	av1 := mp4
	av1.Streams = []model.MediaStream{{Index: 0, Type: "Video", Codec: "av1", Width: 1920, Height: 1080}}
	plan = Negotiate(av1, baseReq, caps, policy)
	if plan.SupportsTranscoding || plan.Reason != "av1_not_allowed" {
		t.Fatalf("av1 should be rejected when disallowed: %+v", plan)
	}
	policy.AllowAV1Transcode = true
	plan = Negotiate(av1, baseReq, caps, policy)
	if !plan.SupportsTranscoding || plan.Mode != ModeTranscode {
		t.Fatalf("av1 should transcode when allowed: %+v", plan)
	}
}

func TestManagerLifecycleAndFallback(t *testing.T) {
	dir := t.TempDir()
	device := filepath.Join(dir, "renderD128")
	_ = os.WriteFile(device, []byte{}, 0o644)

	// Fake ffmpeg fails on -hwaccel qsv and succeeds on software libx264, writing target segment.
	segScript := `
for arg in "$@"; do
  if [ "$arg" = "qsv" ]; then
    exit 1
  fi
  last="$arg"
done
outdir=$(dirname "$last")
start=0
prev=""
for arg in "$@"; do
  if [ "$prev" = "-start_number" ]; then start="$arg"; fi
  prev="$arg"
done
printf 'ts-segment-%s' "$start" > "$outdir/$(printf 'seg_%05d.ts' "$start")"
printf '#EXTM3U\n#EXT-X-VERSION:3\n#EXTINF:2.0,\nseg_%05d.ts\n' "$start" > "$last"
`
	ffmpeg := writeFakeFFmpeg(t, dir, " V..... h264_qsv\n V..... libx264\n", segScript)
	policy := settings.DefaultPlayback()
	policy.HardwareDevice = device
	policy.Max720p = 1
	policy.MaxRemux = 1
	mgr := NewManager(ffmpeg, filepath.Join(dir, "work"), policy)
	defer mgr.StopAll()

	mkv := model.MediaSource{
		ID: "src-1", Container: "mkv", Bitrate: 2_000_000, Path: "/media/a.mkv",
		Streams: []model.MediaStream{
			{Index: 0, Type: "Video", Codec: "vp9", Width: 1280, Height: 720},
			{Index: 1, Type: "Audio", Codec: "opus", Channels: 2},
		},
	}
	sess, err := mgr.EnsureSession("item-1", mkv, 50_000_000, StreamRequest{
		PlaySessionID: "sess-1", MediaSourceID: "src-1", VideoCodec: "h264", AudioCodec: "aac",
		MaxWidth: 1280, MaxHeight: 720, AudioStreamIndex: -1,
	})
	if err != nil {
		t.Fatalf("EnsureSession = %v", err)
	}
	// Quota exceeded for second 720p session.
	if _, err := mgr.EnsureSession("item-2", mkv, 50_000_000, StreamRequest{
		PlaySessionID: "sess-2", MediaSourceID: "src-1", VideoCodec: "h264", AudioCodec: "aac",
		MaxWidth: 1280, MaxHeight: 720, AudioStreamIndex: -1,
	}); !errors.Is(err, ErrQuotaExceeded) {
		t.Fatalf("expected ErrQuotaExceeded, got %v", err)
	}

	master := MasterPlaylist("hls/sess-1/main.m3u8", []SubtitlePlaylistEntry{{
		Name: "CHI", Language: "chi", Default: true, PlaylistURI: "subs/0.m3u8",
	}}, sess)
	if !strings.Contains(master, "#EXT-X-MEDIA:TYPE=SUBTITLES") || !strings.Contains(master, "hls/sess-1/main.m3u8") {
		t.Fatalf("master playlist = %s", master)
	}
	subPl := SubtitlePlaylist("Stream.vtt", 5)
	if !strings.Contains(subPl, "Stream.vtt") {
		t.Fatalf("sub playlist = %s", subPl)
	}

	vod, err := sess.MediaPlaylist(context.Background())
	if err != nil || !strings.Contains(vod, "seg_00000.ts") || !strings.Contains(vod, "seg_00002.ts") || !strings.Contains(vod, "#EXT-X-ENDLIST") {
		t.Fatalf("vod playlist = %q err=%v", vod, err)
	}
	segPath, err := sess.SegmentFile(context.Background(), "seg_00001.ts")
	if err != nil {
		t.Fatalf("SegmentFile after qsv->software fallback failed: %v", err)
	}
	data, _ := os.ReadFile(segPath)
	if string(data) != "ts-segment-1" || sess.Backend != "software" {
		t.Fatalf("fallback segment=%q backend=%s", data, sess.Backend)
	}
	if _, err := sess.SegmentFile(context.Background(), "../bad.ts"); !errors.Is(err, ErrInvalidSegment) {
		t.Fatalf("invalid segment err = %v", err)
	}

	if !mgr.Touch("sess-1") || mgr.Touch("missing") {
		t.Fatal("Touch behavior mismatch")
	}
	if status := mgr.Status(); len(status.Active) != 1 || status.Active[0].PlaySessionID != "sess-1" {
		t.Fatalf("status = %+v", status)
	}

	// Live playlist path when duration == 0.
	sessZero, err := mgr.EnsureSession("item-zero", model.MediaSource{
		ID: "src-z", Container: "mkv", Path: "/media/z.mkv",
		Streams: []model.MediaStream{{Index: 0, Type: "Video", Codec: "h264", Width: 1920, Height: 1080}},
	}, 0, StreamRequest{
		PlaySessionID: "sess-z", MediaSourceID: "src-z", VideoCodec: "h264", AudioCodec: "aac",
		AllowVideoStreamCopy: true, AllowAudioStreamCopy: true, AudioStreamIndex: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	live, err := sessZero.MediaPlaylist(context.Background())
	if err != nil || !strings.Contains(live, "#EXTINF") {
		t.Fatalf("live playlist = %q err=%v", live, err)
	}

	// ReapExpired removes idle sessions.
	mgr.ReapExpired(time.Now().Add(5 * time.Minute))
	if len(mgr.Status().Active) != 0 {
		t.Fatalf("expired sessions remained: %+v", mgr.Status().Active)
	}
	if _, ok := mgr.GetSession("sess-1"); ok {
		t.Fatal("reaped session still returned")
	}

	// Verify buildFFmpegArgs for vaapi & qsv.
	vaapiSess := &Session{Mode: ModeTranscode, Backend: "vaapi", VideoCodec: "hevc", AudioCodec: "aac", MaxWidth: 1920, MaxHeight: 1080, MaxBitrate: 3_000_000, SegmentSeconds: 2, AudioStreamIdx: 1, Dir: dir, Source: mkv}
	vaapiArgs := strings.Join(vaapiSess.buildFFmpegArgs(2), " ")
	if !strings.Contains(vaapiArgs, "-vaapi_device") || !strings.Contains(vaapiArgs, "hevc_vaapi") ||
		!strings.Contains(vaapiArgs, "-hls_segment_type fmp4") || strings.Contains(vaapiArgs, "-output_ts_offset") {
		t.Fatalf("vaapi args = %s", vaapiArgs)
	}

	// Test UpdatePolicy, GetSession, session reuse/replace, Stop, and StartReaper.
	policy2 := settings.DefaultPlayback()
	policy2.HardwareDevice = filepath.Join(dir, "missing-dev")
	policy2.HWAccel = "software"
	mgr.UpdatePolicy(policy2)

	reused, err := mgr.EnsureSession("item-r", mkv, 50_000_000, StreamRequest{
		PlaySessionID: "sess-r", MediaSourceID: "src-1", VideoCodec: "h264", AudioCodec: "aac",
		MaxWidth: 3840, MaxHeight: 2160, AudioStreamIndex: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	reusedAgain, err := mgr.EnsureSession("item-r", mkv, 50_000_000, StreamRequest{
		PlaySessionID: "sess-r", MediaSourceID: "src-1", VideoCodec: "h264", AudioCodec: "aac",
		MaxWidth: 3840, MaxHeight: 2160, AudioStreamIndex: -1,
	})
	if err != nil || reusedAgain != reused {
		t.Fatalf("expected reused session, got %v %v", reusedAgain, err)
	}
	if got, ok := mgr.GetSession("sess-r"); !ok || got != reused {
		t.Fatalf("GetSession failed: %v", ok)
	}
	// Cached segment hit and seek restart.
	if _, err := reused.SegmentFile(context.Background(), "seg_00002.ts"); err != nil {
		t.Fatal(err)
	}
	if _, err := reused.SegmentFile(context.Background(), "seg_00002.ts"); err != nil {
		t.Fatal(err)
	}
	if _, err := reused.SegmentFile(context.Background(), "seg_00000.ts"); err != nil {
		t.Fatal(err)
	}
	// Different params replace existing session.
	replaced, err := mgr.EnsureSession("item-r", mkv, 50_000_000, StreamRequest{
		PlaySessionID: "sess-r", MediaSourceID: "src-1", VideoCodec: "hevc", AudioCodec: "ac3",
		MaxWidth: 1920, MaxHeight: 1080, AudioStreamIndex: -1,
	})
	if err != nil || replaced == reused {
		t.Fatalf("expected replaced session, got %v %v", replaced, err)
	}
	mgr.Stop("sess-r")
	if _, ok := mgr.GetSession("sess-r"); ok {
		t.Fatal("stopped session should be gone")
	}

	// AV1 disallowed & unavailable ffmpeg errors.
	av1 := mkv
	av1.Streams = []model.MediaStream{{Index: 0, Type: "Video", Codec: "av1", Width: 1920, Height: 1080}}
	if _, err := mgr.EnsureSession("item-av1", av1, 10_000_000, StreamRequest{PlaySessionID: "s-av1", AudioStreamIndex: -1}); !errors.Is(err, ErrUnsupportedCodec) {
		t.Fatalf("expected ErrUnsupportedCodec, got %v", err)
	}
	noFFmpeg := NewManager(filepath.Join(dir, "missing-bin"), "", settings.DefaultPlayback())
	if _, err := noFFmpeg.EnsureSession("item-x", mkv, 10_000_000, StreamRequest{PlaySessionID: "sx"}); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable, got %v", err)
	}
	reapCtx, cancel := context.WithCancel(context.Background())
	go mgr.StartReaper(reapCtx)
	cancel()

	// Helpers coverage: effectiveOutputSize, hlsCodecsTag, classifyTier.
	if w, h := effectiveOutputSize(3840, 2160, 1920, 1080); w != 1920 || h != 1080 {
		t.Fatalf("effectiveOutputSize = %dx%d", w, h)
	}
	if w, h := effectiveOutputSize(0, 0, 1280, 720); w != 1280 || h != 720 {
		t.Fatalf("effectiveOutputSize zero = %dx%d", w, h)
	}
	for _, pair := range [][2]string{{"hevc", "eac3"}, {"h264", "ac3"}, {"h264", "mp3"}} {
		if hlsCodecsTag(pair[0], pair[1]) == "" {
			t.Fatalf("empty hlsCodecsTag for %v", pair)
		}
	}
	if classifyTier(ModeTranscode, model.MediaStream{Width: 3840, Height: 2160}, 0, 0) != "4k" ||
		classifyTier(ModeTranscode, model.MediaStream{Width: 1920, Height: 1080}, 0, 0) != "1080p" {
		t.Fatal("classifyTier mismatch")
	}
}

func TestSoftwareBackendClampsTranscodeOutputTo720p(t *testing.T) {
	dir := t.TempDir()
	// 没有硬件设备 → 只能软转。
	ffmpeg := writeFakeFFmpeg(t, dir, " V..... libx264\n V..... libx265\n", "")
	policy := settings.DefaultPlayback()
	policy.HardwareDevice = filepath.Join(dir, "missing-dev")
	mgr := NewManager(ffmpeg, filepath.Join(dir, "work"), policy)
	defer mgr.StopAll()

	source := model.MediaSource{
		ID: "src-4k", Container: "mp4", Bitrate: 8_000_000, Path: "/media/4k.mp4",
		Streams: []model.MediaStream{
			{Index: 0, Type: "Video", Codec: "vp9", Width: 3840, Height: 2160},
			{Index: 1, Type: "Audio", Codec: "aac", Channels: 2},
		},
	}
	sess, err := mgr.EnsureSession("item-4k", source, 60_000_000, StreamRequest{
		PlaySessionID: "sess-4k", MediaSourceID: "src-4k",
		VideoCodec: "h264", AudioCodec: "aac", AudioStreamIndex: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	// 软转只有 720p 能跟上实时播放（实测 1080p 只有 0.7 倍速）。
	if sess.MaxWidth != softwareMaxWidth || sess.MaxHeight != softwareMaxHeight {
		t.Fatalf("software output = %dx%d", sess.MaxWidth, sess.MaxHeight)
	}
	if sess.Tier != "720p" {
		t.Fatalf("tier = %s", sess.Tier)
	}
	if sess.VideoCodec != "h264" {
		t.Fatalf("video codec = %s", sess.VideoCodec)
	}
	// 缩放后的宽高必须对齐到偶数，否则 yuv420p 会让整场转码失败。
	args := strings.Join(videoEncodeArgs("software", "h264", sess.MaxWidth, sess.MaxHeight, 0, 2), " ")
	if !strings.Contains(args, "force_divisible_by=2") {
		t.Fatalf("scale filter missing even alignment: %s", args)
	}

	// 有硬件设备时不压分辨率：QSV 能实时处理更高输出。
	device := filepath.Join(dir, "renderD128")
	if err := os.WriteFile(device, []byte{}, 0o644); err != nil {
		t.Fatal(err)
	}
	hwFFmpeg := writeFakeFFmpeg(t, dir, " V..... h264_qsv\n V..... libx264\n", "")
	hwPolicy := settings.DefaultPlayback()
	hwPolicy.HardwareDevice = device
	hwMgr := NewManager(hwFFmpeg, filepath.Join(dir, "work-hw"), hwPolicy)
	defer hwMgr.StopAll()
	hwSess, err := hwMgr.EnsureSession("item-hw", source, 60_000_000, StreamRequest{
		PlaySessionID: "sess-hw", MediaSourceID: "src-4k",
		VideoCodec: "h264", AudioCodec: "aac", AudioStreamIndex: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	if hwSess.MaxWidth != 0 || hwSess.MaxHeight != 0 {
		t.Fatalf("hardware output should keep source size: %dx%d", hwSess.MaxWidth, hwSess.MaxHeight)
	}
	if hwSess.Backend != "qsv" {
		t.Fatalf("backend = %s", hwSess.Backend)
	}
}

func TestHEVCRemuxUsesFMP4PlaylistAndInit(t *testing.T) {
	dir := t.TempDir()
	ffprobe := filepath.Join(dir, "ffprobe")
	script := `#!/bin/sh
printf '%s' '{"streams":[{"profile":"Main","level":123}],"frames":[{"pts_time":"0.000000"},{"pts_time":"4.170833"},{"pts_time":"8.341667"},{"pts_time":"12.512500"}]}'
`
	if err := os.WriteFile(ffprobe, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	sessionDir := filepath.Join(dir, "session")
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sess := &Session{
		Mode: ModeRemux, VideoCodec: "hevc", AudioCodec: "copy",
		SegmentSeconds: 2, AudioStreamIdx: 1, Dir: sessionDir,
		DurationSeconds: 12.5125, ffprobePath: ffprobe,
		Source: model.MediaSource{
			Path: "/media/a.mov",
			Streams: []model.MediaStream{
				{Index: 0, Type: "Video", Codec: "hevc", Width: 1920, Height: 1080},
				{Index: 1, Type: "Audio", Codec: "aac"},
			},
		},
	}
	sess.PrepareMediaInfo()
	if got := sess.currentSegmentDuration(); math.Abs(got-4.170833) > 0.0001 {
		t.Fatalf("segment duration = %v", got)
	}
	master := MasterPlaylist("main.m3u8", nil, sess)
	if !strings.Contains(master, "hvc1.1.6.L123.B0") {
		t.Fatalf("master codecs = %s", master)
	}
	playlist, err := sess.MediaPlaylist(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"#EXT-X-VERSION:7", `#EXT-X-MAP:URI="init.mp4"`,
		"#EXTINF:4.170833,\nseg_00000.m4s", "seg_00002.m4s",
	} {
		if !strings.Contains(playlist, want) {
			t.Fatalf("playlist missing %q:\n%s", want, playlist)
		}
	}
	args := strings.Join(sess.buildFFmpegArgs(3), " ")
	for _, want := range []string{
		"-tag:v hvc1", "-hls_segment_type fmp4",
		"-copyts", "-avoid_negative_ts disabled",
		"seg_%05d.m4s", "-start_number 3",
	} {
		if !strings.Contains(args, want) {
			t.Fatalf("ffmpeg args missing %q: %s", want, args)
		}
	}
	if strings.Contains(args, "-output_ts_offset") {
		t.Fatalf("fMP4 must keep absolute timestamps: %s", args)
	}
	if got := sess.seekOffset(3); math.Abs(got-12.5135) > 0.001 {
		t.Fatalf("seek offset = %v", got)
	}

	initPath := filepath.Join(sessionDir, "init.mp4")
	if err := os.WriteFile(initPath, []byte("fake-init-data"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := sess.InitFile(context.Background()); err != nil || got != initPath {
		t.Fatalf("InitFile = %q, %v", got, err)
	}
	segPath := filepath.Join(sessionDir, "seg_00003.m4s")
	if err := os.WriteFile(segPath, []byte("fake-fragment"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := sess.SegmentFile(context.Background(), "seg_00003.m4s"); err != nil || got != segPath {
		t.Fatalf("m4s SegmentFile = %q, %v", got, err)
	}
	if _, err := sess.SegmentFile(context.Background(), "seg_00003.ts"); !errors.Is(err, ErrInvalidSegment) {
		t.Fatalf("ts segment on fMP4 session err = %v", err)
	}

	fallback := &Session{Mode: ModeRemux, VideoCodec: "hevc", SegmentSeconds: 2,
		ffprobePath: filepath.Join(dir, "missing-ffprobe")}
	if got := fallback.currentSegmentDuration(); got != 2 {
		t.Fatalf("missing ffprobe duration = %v", got)
	}
	if got := fallback.seekOffset(3); got != 6 {
		t.Fatalf("missing ffprobe seek offset = %v", got)
	}
}

func TestSeekOffsetZeroSkipsMediaProbe(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "probed")
	ffprobe := filepath.Join(dir, "ffprobe")
	script := "#!/bin/sh\ntouch '" + marker + "'\n"
	if err := os.WriteFile(ffprobe, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	sess := &Session{
		Mode: ModeRemux, SegmentSeconds: 2, ffprobePath: ffprobe,
		Source: model.MediaSource{Path: "/media/a.mkv"},
	}
	if got := sess.seekOffset(0); got != 0 {
		t.Fatalf("initial seek offset = %v, want 0", got)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("initial seek offset probed media: %v", err)
	}
	if got := sess.seekOffset(1); got != 2.001 {
		t.Fatalf("non-zero seek offset = %v, want 2.001", got)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("non-zero seek offset did not probe media: %v", err)
	}
}

func TestSessionPrimeSkipsCompletedInitialSegment(t *testing.T) {
	dir := t.TempDir()
	ffmpeg := writeFakeFFmpeg(t, dir, "", `
last=""
for arg in "$@"; do last="$arg"; done
outdir=$(dirname "$last")
touch "$outdir/prime-started"
`)
	for _, tc := range []struct {
		name   string
		codec  string
		suffix string
	}{
		{name: "ts", codec: "h264", suffix: ".ts"},
		{name: "fmp4", codec: "hevc", suffix: ".m4s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sessionDir := t.TempDir()
			sess := &Session{
				Mode: ModeRemux, VideoCodec: tc.codec, SegmentSeconds: 2,
				Dir: sessionDir, ffmpegPath: ffmpeg, closing: make(chan struct{}),
			}
			t.Cleanup(sess.close)
			initial := filepath.Join(sessionDir, "seg_00000"+tc.suffix)
			if err := os.WriteFile(initial, []byte("segment"), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := sess.Prime(); err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(filepath.Join(sessionDir, "prime-started")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("Prime restarted a completed producer: %v", err)
			}
			if err := os.Remove(initial); err != nil {
				t.Fatal(err)
			}
			if err := sess.Prime(); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(time.Second)
			for {
				if _, err := os.Stat(filepath.Join(sessionDir, "prime-started")); err == nil {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("Prime did not start the HLS producer")
				}
				time.Sleep(10 * time.Millisecond)
			}
		})
	}
}

func TestSessionPrimeSkipsBusyRunLock(t *testing.T) {
	dir := t.TempDir()
	ffmpeg := writeFakeFFmpeg(t, dir, "", `
last=""
for arg in "$@"; do last="$arg"; done
outdir=$(dirname "$last")
touch "$outdir/prime-started"
`)
	sessionDir := t.TempDir()
	sess := &Session{
		Mode: ModeRemux, VideoCodec: "h264", SegmentSeconds: 2,
		Dir: sessionDir, ffmpegPath: ffmpeg, closing: make(chan struct{}),
	}
	t.Cleanup(sess.close)
	sess.runMu.Lock()
	done := make(chan error, 1)
	go func() { done <- sess.Prime() }()
	var primeErr error
	select {
	case primeErr = <-done:
	case <-time.After(time.Second):
		sess.runMu.Unlock()
		primeErr = <-done
		t.Fatalf("Prime waited for busy run lock: %v", primeErr)
	}
	sess.runMu.Unlock()
	if primeErr != nil {
		t.Fatalf("Prime on busy session = %v", primeErr)
	}
	if _, err := os.Stat(filepath.Join(sessionDir, "prime-started")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Prime started producer while run lock was busy: %v", err)
	}
}

func TestRealFFmpegRemuxIfAvailable(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	dir := t.TempDir()
	sample := filepath.Join(dir, "sample.mkv")
	cmd := exec.Command(ffmpeg, "-v", "error", "-y",
		"-f", "lavfi", "-i", "testsrc=size=320x240:rate=24",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100",
		"-t", "4", "-c:v", "libx264", "-pix_fmt", "yuv420p", "-g", "24", "-c:a", "aac", sample)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create sample mkv failed: %v %s", err, out)
	}
	mgr := NewManager(ffmpeg, filepath.Join(dir, "work"), settings.DefaultPlayback())
	defer mgr.StopAll()
	sess, err := mgr.EnsureSession("real-item", model.MediaSource{
		ID: "real-src", Container: "mkv", Path: sample,
		Streams: []model.MediaStream{
			{Index: 0, Type: "Video", Codec: "h264", Width: 320, Height: 240},
			{Index: 1, Type: "Audio", Codec: "aac", Channels: 1},
		},
	}, 40_000_000, StreamRequest{
		PlaySessionID: "real-sess", MediaSourceID: "real-src", VideoCodec: "h264", AudioCodec: "aac",
		AllowVideoStreamCopy: true, AllowAudioStreamCopy: true, AudioStreamIndex: -1,
	})
	if err != nil {
		t.Fatal(err)
	}
	seg, err := sess.SegmentFile(context.Background(), "seg_00001.ts")
	if err != nil {
		t.Fatalf("real ffmpeg remux segment failed: %v", err)
	}
	info, err := os.Stat(seg)
	if err != nil || info.Size() == 0 {
		t.Fatalf("segment invalid: %v %+v", err, info)
	}
}
