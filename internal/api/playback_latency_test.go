package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"vfast/internal/catalog"
	"vfast/internal/config"
	"vfast/internal/model"
)

type playbackPhaseSample struct {
	playbackInfo time.Duration
	master       time.Duration
	media        time.Duration
	init         time.Duration
	firstSegment time.Duration
	total        time.Duration
}

type playbackBenchmarkStart struct {
	target string
	token  string
	body   string
}

func BenchmarkColdPlaybackFirstSegment(b *testing.B) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		b.Skip("ffmpeg not installed")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		b.Skip("ffprobe not installed")
	}
	for _, codec := range []string{"h264", "hevc"} {
		b.Run(codec, func(b *testing.B) {
			benchmarkColdPlaybackCodec(b, ffmpeg, ffprobe, codec)
		})
	}
}

func benchmarkColdPlaybackCodec(b *testing.B, ffmpeg, ffprobe, codec string) {
	if codec == "hevc" && !ffmpegHasEncoder(b, ffmpeg, "libx265") {
		b.Skip("libx265 not available")
	}
	root, itemID := playbackBenchmarkFixture(b, ffmpeg, codec)
	dir := b.TempDir()
	store, err := catalog.Open(filepath.Join(dir, "catalog.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { store.Close() })
	if err := store.Migrate(context.Background()); err != nil {
		b.Fatal(err)
	}
	item := playbackBenchmarkItem(root, itemID, codec)
	if err := store.UpsertItems(context.Background(), []model.Item{item}); err != nil {
		b.Fatal(err)
	}
	cfg := config.Config{
		Listen:      "127.0.0.1:0",
		DataDir:     dir,
		ScanOnStart: false,
		Tokens:      config.Tokens{Read: "read-token", Admin: "admin-token"},
		Analysis:    config.Analysis{FFmpeg: ffmpeg, FFprobe: ffprobe},
	}
	srv := New(cfg, store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := srv.ReloadIndex(context.Background()); err != nil {
		b.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	b.Cleanup(func() {
		ts.Close()
		srv.Close()
	})

	for _, protocol := range []string{"native", "jellyfin"} {
		b.Run(protocol, func(b *testing.B) {
			b.ResetTimer()
			samples := make([]playbackPhaseSample, 0, b.N)
			for i := 0; i < b.N; i++ {
				sample := measureColdPlayback(b, ts.URL, itemID, protocol, codec, srv.transcoder.Stop)
				samples = append(samples, sample)
			}
			b.StopTimer()
			reportPlaybackSamples(b, samples)
		})
	}
}

func measureColdPlayback(b *testing.B, base, itemID, protocol, codec string, stop func(string)) playbackPhaseSample {
	b.Helper()
	started := time.Now()
	playbackInfoStarted := time.Now()
	start := playbackBenchmarkStartRequest(base, itemID, protocol, codec)
	resp, raw := playbackBenchmarkRequest(b, http.MethodPost, start.target, start.token, start.body)
	if resp.StatusCode != http.StatusOK {
		b.Fatalf("PlaybackInfo = %d %s", resp.StatusCode, raw)
	}
	var playback struct {
		HLSURL        string `json:"hls_url"`
		PlaySessionID string `json:"play_session_id"`
	}
	token := "read-token"
	if protocol == "native" {
		var envelope envelopeBody
		if err := json.Unmarshal(raw, &envelope); err != nil {
			b.Fatal(err)
		}
		if err := json.Unmarshal(envelope.Data, &playback); err != nil {
			b.Fatal(err)
		}
	} else {
		var response struct {
			MediaSources []struct {
				TranscodingURL string `json:"TranscodingUrl"`
			} `json:"MediaSources"`
		}
		if err := json.Unmarshal(raw, &response); err != nil {
			b.Fatal(err)
		}
		if len(response.MediaSources) > 0 {
			playback.HLSURL = response.MediaSources[0].TranscodingURL
		}
		token = ""
		if playback.HLSURL != "" {
			playback.HLSURL += "&api_key=read-token"
		}
	}
	playbackInfo := time.Since(playbackInfoStarted)
	if playback.HLSURL == "" || (protocol == "native" && playback.PlaySessionID == "") {
		b.Fatalf("missing playback HLS URL/session: %s", raw)
	}

	masterStarted := time.Now()
	resp, masterBody := playbackBenchmarkRequest(b, http.MethodGet, base+playback.HLSURL, token, "")
	if resp.StatusCode != http.StatusOK {
		b.Fatalf("master = %d %s", resp.StatusCode, masterBody)
	}
	master := time.Since(masterStarted)
	mainPath := playbackPlaylistURI(masterBody, "/main.m3u8")
	if mainPath == "" {
		b.Fatalf("master missing media playlist: %s", masterBody)
	}
	defer stop(playbackMainSessionID(b, mainPath))

	mediaStarted := time.Now()
	resp, mediaBody := playbackBenchmarkRequest(b, http.MethodGet, base+mainPath, token, "")
	if resp.StatusCode != http.StatusOK {
		b.Fatalf("media playlist = %d %s", resp.StatusCode, mediaBody)
	}
	if codec == "hevc" && !strings.Contains(string(mediaBody), "seg_00000.m4s") {
		b.Fatalf("HEVC remux did not select fMP4: %s", mediaBody)
	}
	media := time.Since(mediaStarted)

	initDuration := time.Duration(0)
	if initReference := playbackPlaylistMapURI(mediaBody); initReference != "" {
		initStarted := time.Now()
		initPath := playbackPlaylistReference(b, mainPath, initReference)
		resp, initBody := playbackBenchmarkRequest(b, http.MethodGet, base+initPath, token, "")
		if resp.StatusCode != http.StatusOK {
			b.Fatalf("init = %d %s", resp.StatusCode, initBody)
		}
		initDuration = time.Since(initStarted)
	}

	segmentName := playbackPlaylistURI(mediaBody, ".ts")
	if segmentName == "" {
		segmentName = playbackPlaylistURI(mediaBody, ".m4s")
	}
	if segmentName == "" {
		b.Fatalf("media playlist missing first segment: %s", mediaBody)
	}
	segmentURL := playbackPlaylistReference(b, mainPath, segmentName)
	segmentStarted := time.Now()
	resp, segmentBody := playbackBenchmarkRequest(b, http.MethodGet, base+segmentURL, token, "")
	if resp.StatusCode != http.StatusOK {
		b.Fatalf("first segment = %d %s", resp.StatusCode, segmentBody)
	}
	firstSegment := time.Since(segmentStarted)
	return playbackPhaseSample{
		playbackInfo: playbackInfo,
		master:       master,
		media:        media,
		init:         initDuration,
		firstSegment: firstSegment,
		total:        time.Since(started),
	}
}

func playbackBenchmarkStartRequest(base, itemID, protocol, codec string) playbackBenchmarkStart {
	if protocol == "jellyfin" {
		return playbackBenchmarkStart{
			target: base + "/Items/" + itemID + "/PlaybackInfo?api_key=admin-token",
			body: `{"EnableDirectPlay":false,"EnableDirectStream":true,"EnableTranscoding":true,` +
				`"MaxStreamingBitrate":8000000,"DeviceProfile":{}}`,
		}
	}
	return playbackBenchmarkStart{
		target: base + "/api/v1/items/" + itemID + "/playback",
		token:  "read-token",
		body:   fmt.Sprintf(`{"direct_play_containers":["mp4"],"video_codecs":[%q],"audio_codecs":["aac"]}`, codec),
	}
}

func playbackMainSessionID(b *testing.B, mainPath string) string {
	b.Helper()
	clean := strings.SplitN(mainPath, "?", 2)[0]
	lastSlash := strings.LastIndexByte(clean, '/')
	if lastSlash <= 0 {
		b.Fatalf("invalid media playlist path: %q", mainPath)
	}
	previousSlash := strings.LastIndexByte(clean[:lastSlash], '/')
	if previousSlash < 0 {
		b.Fatalf("invalid media playlist path: %q", mainPath)
	}
	hlsID := clean[previousSlash+1 : lastSlash]
	generationDot := strings.LastIndexByte(hlsID, '.')
	if generationDot <= 0 {
		b.Fatalf("invalid HLS session ID: %q", hlsID)
	}
	return hlsID[:generationDot]
}

func playbackBenchmarkFixture(b *testing.B, ffmpeg, codec string) (string, string) {
	b.Helper()
	root := filepath.Join(b.TempDir(), "media")
	folder := filepath.Join(root, "PB-BENCH")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		b.Fatal(err)
	}
	path := filepath.Join(folder, "PB-BENCH.mkv")
	videoCodec := "libx264"
	codecArgs := []string{"-preset", "veryfast", "-g", "96", "-keyint_min", "96", "-sc_threshold", "0"}
	if codec == "hevc" {
		videoCodec = "libx265"
		codecArgs = []string{"-preset", "veryfast", "-g", "96", "-keyint_min", "96",
			"-x265-params", "scenecut=0:keyint=96:min-keyint=96"}
	}
	args := []string{"-v", "error", "-y",
		"-f", "lavfi", "-i", "testsrc=size=1280x720:rate=24:duration=12",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000:duration=12",
		"-c:v", videoCodec}
	args = append(args, codecArgs...)
	args = append(args, "-pix_fmt", "yuv420p", "-c:a", "aac", "-b:a", "128k", "-shortest", path)
	if out, err := exec.Command(ffmpeg, args...).CombinedOutput(); err != nil {
		b.Fatalf("create %s fixture: %v %s", codec, err, out)
	}
	return root, "PB-BENCH"
}

func playbackBenchmarkItem(root, itemID, codec string) model.Item {
	path := filepath.Join(root, itemID, itemID+".mkv")
	return model.Item{
		ID:           itemID,
		Type:         model.TypeMovie,
		Name:         itemID,
		Path:         path,
		Container:    "mkv",
		RuntimeTicks: 120_000_000,
		Sources: []model.MediaSource{{
			ID:           itemID,
			ItemID:       itemID,
			Path:         path,
			Container:    "mkv",
			RuntimeTicks: 120_000_000,
			Bitrate:      4_000_000,
			Streams: []model.MediaStream{
				{Index: 0, Type: "Video", Codec: codec, Width: 1280, Height: 720},
				{Index: 1, Type: "Audio", Codec: "aac", Channels: 2, IsDefault: true},
			},
		}},
	}
}

func playbackBenchmarkRequest(b *testing.B, method, target, token, body string) (*http.Response, []byte) {
	b.Helper()
	req, err := http.NewRequest(method, target, strings.NewReader(body))
	if err != nil {
		b.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		b.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		b.Fatal(err)
	}
	return resp, raw
}

func playbackPlaylistURI(body []byte, suffix string) string {
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") && strings.Contains(line, suffix) {
			return line
		}
	}
	return ""
}

func playbackPlaylistMapURI(body []byte) string {
	const marker = `URI="`
	for _, line := range strings.Split(string(body), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "#EXT-X-MAP:") {
			continue
		}
		start := strings.Index(line, marker)
		if start < 0 {
			continue
		}
		start += len(marker)
		end := strings.Index(line[start:], `"`)
		if end >= 0 {
			return line[start : start+end]
		}
	}
	return ""
}

func playbackPlaylistReference(b *testing.B, playlist, reference string) string {
	b.Helper()
	baseURL, err := url.Parse(playlist)
	if err != nil {
		b.Fatal(err)
	}
	refURL, err := url.Parse(reference)
	if err != nil {
		b.Fatal(err)
	}
	return baseURL.ResolveReference(refURL).String()
}

func reportPlaybackSamples(b *testing.B, samples []playbackPhaseSample) {
	b.Helper()
	if len(samples) == 0 {
		return
	}
	median := func(values []time.Duration) time.Duration {
		sort.Slice(values, func(i, j int) bool { return values[i] < values[j] })
		return values[len(values)/2]
	}
	var playbackInfo, master, media, init, firstSegment, total []time.Duration
	for _, sample := range samples {
		playbackInfo = append(playbackInfo, sample.playbackInfo)
		master = append(master, sample.master)
		media = append(media, sample.media)
		init = append(init, sample.init)
		firstSegment = append(firstSegment, sample.firstSegment)
		total = append(total, sample.total)
	}
	b.ReportMetric(float64(median(playbackInfo).Microseconds())/1000, "ms/playbackinfo")
	b.ReportMetric(float64(median(master).Microseconds())/1000, "ms/master")
	b.ReportMetric(float64(median(media).Microseconds())/1000, "ms/media-playlist")
	b.ReportMetric(float64(median(init).Microseconds())/1000, "ms/init")
	b.ReportMetric(float64(median(firstSegment).Microseconds())/1000, "ms/first-segment")
	b.ReportMetric(float64(median(total).Microseconds())/1000, "ms/total")
}

func ffmpegHasEncoder(b *testing.B, ffmpeg, name string) bool {
	b.Helper()
	output, err := exec.Command(ffmpeg, "-hide_banner", "-encoders").Output()
	return err == nil && strings.Contains(string(output), name)
}
