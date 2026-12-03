package api

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func addEmbeddedTracks(t *testing.T, env *testEnv, itemID string) {
	t.Helper()
	item, ok := env.srv.currentIndex().Item(itemID)
	if !ok || len(item.Sources) != 1 {
		t.Fatalf("missing fixture source: %+v", item)
	}
	source := item.Sources[0].Path
	base := strings.TrimSuffix(source, ".mkv")
	fixtureDir := t.TempDir()
	sup := filepath.Join(fixtureDir, "bitmap.sup")
	pgs, err := hex.DecodeString("504700015f900000000016000b00a0005a10000080000000504700015f9000000000800000")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sup, pgs, 0o600); err != nil {
		t.Fatal(err)
	}
	updated := filepath.Join(fixtureDir, "with-tracks.mkv")
	cmd := exec.Command("ffmpeg", "-nostdin", "-v", "error", "-i", source,
		"-i", base+".zh.srt", "-i", base+".en.ass", "-i", sup,
		"-f", "lavfi", "-i", "sine=frequency=880:duration=2.5",
		"-map", "0:v", "-map", "0:a", "-map", "1:s", "-map", "4:a", "-map", "2:s", "-map", "3:s",
		"-c", "copy", "-c:a:1", "ac3", "-disposition:a:0", "0", "-disposition:a:1", "default", updated)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("create embedded fixture: %v: %s", err, output)
	}
	if err := os.Rename(updated, source); err != nil {
		t.Fatal(err)
	}
	env.scan(t)
}

func playlistURI(t *testing.T, body []byte) string {
	t.Helper()
	for _, line := range strings.Split(string(body), "\n") {
		if line != "" && !strings.HasPrefix(line, "#") {
			return line
		}
	}
	t.Fatalf("playlist missing URI: %q", body)
	return ""
}

func assertSegmentAudio(t *testing.T, segment []byte, wanted string) {
	t.Helper()
	cmd := exec.Command("ffprobe", "-v", "error", "-select_streams", "a", "-show_entries", "stream=codec_name", "-of", "json", "-i", "pipe:0")
	cmd.Stdin = bytes.NewReader(segment)
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("probe HLS segment: %v", err)
	}
	var result struct {
		Streams []struct {
			Codec string `json:"codec_name"`
		}
	}
	if err := json.Unmarshal(output, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Streams) != 1 || result.Streams[0].Codec != wanted {
		t.Fatalf("HLS audio = %s, want exactly one %s track", output, wanted)
	}
}

func followTrackHLS(t *testing.T, base, master, codec, subtitleURI string) (string, string) {
	t.Helper()
	resp, masterBody := doRawGet(t, base+appendAPIKeyQuery(master, "read-token"), "", nil)
	if resp.StatusCode != http.StatusOK || !bytes.Contains(masterBody, []byte(subtitleURI)) ||
		bytes.Contains(masterBody, []byte("/5/subtitles.m3u8")) || bytes.Contains(masterBody, []byte("/subtitles/5.m3u8")) {
		t.Fatalf("master = %d %s", resp.StatusCode, masterBody)
	}
	main := playlistURI(t, masterBody)
	resp, mainBody := doRawGet(t, base+main, "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("media playlist = %d %s", resp.StatusCode, mainBody)
	}
	playlistURL, err := url.Parse(base + main)
	if err != nil {
		t.Fatal(err)
	}
	segmentURL, err := playlistURL.Parse(playlistURI(t, mainBody))
	if err != nil {
		t.Fatal(err)
	}
	resp, segment := doRawGet(t, segmentURL.String(), "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("segment = %d %s", resp.StatusCode, segment)
	}
	assertSegmentAudio(t, segment, codec)
	return base + main, segmentURL.String()
}

func TestPlaybackEmbeddedTracksAndAudioSwitch(t *testing.T) {
	env, itemID := setupRealMediaTestEnv(t, false)
	addEmbeddedTracks(t, env, itemID)
	base := env.server.URL
	native := "/api/v1/items/" + itemID
	res, envelope := doRequest(t, http.MethodPost, base+native+"/playback", "read-token", "{}")
	var playback struct {
		Mode       string `json:"mode"`
		URL        string `json:"url"`
		HLSURL     string `json:"hls_url"`
		AudioIndex int    `json:"audio_stream_index"`
		Subtitles  []struct {
			Index  int    `json:"index"`
			Format string `json:"format"`
			URL    string `json:"url"`
		} `json:"subtitles"`
	}
	if err := json.Unmarshal(envelope.Data, &playback); err != nil || res.StatusCode != http.StatusOK ||
		playback.Mode != "direct" || playback.AudioIndex != 3 {
		t.Fatalf("native default negotiation = %d %s (%v)", res.StatusCode, envelope.Data, err)
	}
	for _, index := range []int{0, 2, -2, 42} {
		res, env := doRequest(t, http.MethodPost, base+native+"/playback", "read-token", fmt.Sprintf("{\"audio_stream_index\":%d}", index))
		if res.StatusCode != http.StatusBadRequest || env.Code != CodeInvalidParam {
			t.Fatalf("native accepted audio index %d: %d code=%d", index, res.StatusCode, env.Code)
		}
	}
	embeddedCount := 0
	for _, track := range playback.Subtitles {
		if track.Index > 5 {
			continue
		}
		embeddedCount++
		resp, got := doRawGet(t, base+track.URL, "read-token", nil)
		assertEmbeddedSubtitle(t, track.Index, track.Format, resp, got)
		if track.Index == 2 {
			etag := resp.Header.Get("ETag")
			conditional, _ := doRawGet(t, base+track.URL, "read-token", map[string]string{"If-None-Match": etag})
			if etag == "" || conditional.StatusCode != http.StatusNotModified {
				t.Fatalf("embedded subtitle revalidation = %d %q", conditional.StatusCode, etag)
			}
		}
	}
	if embeddedCount != 3 {
		t.Fatalf("native advertised %d embedded tracks, want 3", embeddedCount)
	}
	nativeSubs := base + native + "/subtitles/"
	resp, subPlaylist := doRawGet(t, nativeSubs+"2.m3u8?api_key=read-token", "", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("native subtitle playlist = %d %s", resp.StatusCode, subPlaylist)
	}
	resp, vtt := doRawGet(t, base+playlistURI(t, subPlaylist), "", nil)
	assertEmbeddedSubtitle(t, 2, "vtt", resp, vtt)
	for _, suffix := range []string{".vtt", ".m3u8"} {
		if resp, _ := doRawGet(t, nativeSubs+"5"+suffix, "read-token", nil); resp.StatusCode != http.StatusNotFound {
			t.Fatalf("native PGS requested as %s returned %d", suffix, resp.StatusCode)
		}
	}

	master := native + "/master.m3u8?play_session_id=native-audio"
	oldMain, oldSegment := followTrackHLS(t, base, master, "ac3", "/subtitles/2.m3u8")
	newMain, _ := followTrackHLS(t, base, master+"&audio_stream_index=1", "aac", "/subtitles/2.m3u8")
	if oldMain == newMain {
		t.Fatal("native track switch reused the old generation")
	}
	for _, stale := range []string{oldMain, oldSegment} {
		if resp, _ := doRawGet(t, stale, "", nil); resp.StatusCode != http.StatusNotFound {
			t.Fatalf("old native generation served %s: %d", stale, resp.StatusCode)
		}
	}
	res, envelope = doRequest(t, http.MethodPost, base+native+"/playback", "read-token", `{"audio_stream_index":1}`)
	if err := json.Unmarshal(envelope.Data, &playback); err != nil || res.StatusCode != http.StatusOK ||
		playback.Mode != "remux" || playback.URL != playback.HLSURL || playback.AudioIndex != 1 {
		t.Fatalf("native requested negotiation = %d %s (%v)", res.StatusCode, envelope.Data, err)
	}
	followTrackHLS(t, base, playback.URL, "aac", "/subtitles/2.m3u8")
	if resp, _ := doRawGet(t, base+master+"&audio_stream_index=bad", "read-token", nil); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("native accepted malformed master audio index: %d", resp.StatusCode)
	}

	jfReq := base + "/Items/" + itemID + "/PlaybackInfo?api_key=admin-token"
	for _, candidate := range []struct {
		body   string
		status int
	}{
		{`{"AudioStreamIndex":2}`, http.StatusBadRequest},
		{`{"AudioStreamIndex":1}`, http.StatusOK},
	} {
		resp, err := http.Post(jfReq, "application/json", strings.NewReader(candidate.body))
		if err != nil {
			t.Fatal(err)
		}
		data, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil || resp.StatusCode != candidate.status {
			t.Fatalf("Jellyfin negotiation %s = %d %s (%v)", candidate.body, resp.StatusCode, data, err)
		}
		if resp.StatusCode != http.StatusOK {
			continue
		}
		var result struct{ MediaSources []jellyfinMediaSource }
		if err := json.Unmarshal(data, &result); err != nil || len(result.MediaSources) != 1 {
			t.Fatalf("Jellyfin response = %s (%v)", data, err)
		}
		jf := result.MediaSources[0]
		if jf.SupportsDirectPlay || jf.SupportsDirectStream || jf.DefaultAudioStreamIndex != 1 || jf.TranscodingURL == "" {
			t.Fatalf("Jellyfin selected audio = %+v", jf)
		}
		jfMain, jfSegment := followTrackHLS(t, base, jf.TranscodingURL, "aac", "/2/subtitles.m3u8")
		next := strings.Replace(jf.TranscodingURL, "AudioStreamIndex=1", "AudioStreamIndex=-1", 1)
		nextMain, _ := followTrackHLS(t, base, next, "ac3", "/2/subtitles.m3u8")
		if nextMain == jfMain {
			t.Fatal("Jellyfin track switch reused the old generation")
		}
		if resp, _ := doRawGet(t, jfSegment, "", nil); resp.StatusCode != http.StatusNotFound {
			t.Fatalf("old Jellyfin segment status = %d", resp.StatusCode)
		}
		jellyfinEmbeddedCount := 0
		for _, track := range jf.MediaStreams {
			if track.Type != "Subtitle" || track.Index > 5 {
				continue
			}
			jellyfinEmbeddedCount++
			if !track.SupportsExternalStream || track.DeliveryMethod != "External" || track.DeliveryURL == "" {
				t.Fatalf("missing Jellyfin subtitle delivery: %+v", track)
			}
			resp, got := doRawGet(t, base+track.DeliveryURL, "read-token", nil)
			assertEmbeddedSubtitle(t, track.Index, strings.TrimPrefix(filepath.Ext(track.DeliveryURL), "."), resp, got)
		}
		if jellyfinEmbeddedCount != 3 {
			t.Fatalf("Jellyfin advertised %d embedded tracks, want 3", jellyfinEmbeddedCount)
		}
		pgsVTT := jellyfinSubtitleURL(itemID, jf.ID, 5, "Stream.vtt")
		if resp, _ := doRawGet(t, base+pgsVTT, "read-token", nil); resp.StatusCode != http.StatusNotFound {
			t.Fatalf("bitmap VTT status = %d", resp.StatusCode)
		}
	}
	metrics := env.srv.playbackMetrics.snapshot()
	if metrics.Direct.Count != 1 || metrics.Remux.Count != 2 || metrics.Transcode.Count != 0 {
		t.Fatalf("successful negotiation metrics = %+v", metrics)
	}
}

func assertEmbeddedSubtitle(t *testing.T, index int, format string, resp *http.Response, got []byte) {
	t.Helper()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("subtitle %d = %d %s", index, resp.StatusCode, got)
	}
	want, mimeType := "vtt", "text/vtt"
	switch index {
	case 2:
		if !bytes.Contains(got, []byte("你好世界")) {
			t.Fatalf("embedded SRT = %q", got)
		}
	case 4:
		if !bytes.Contains(got, []byte("English Line")) || bytes.Contains(got, []byte(`{\b1}`)) {
			t.Fatalf("embedded ASS = %q", got)
		}
	case 5:
		want, mimeType = "sup", "application/octet-stream"
		if !bytes.HasPrefix(got, []byte("PG")) {
			t.Fatalf("embedded PGS = %x", got)
		}
	default:
		t.Fatalf("unexpected subtitle index %d", index)
	}
	if format != want || !strings.HasPrefix(resp.Header.Get("Content-Type"), mimeType) ||
		(want == "vtt" && !bytes.HasPrefix(got, []byte("WEBVTT"))) {
		t.Fatalf("subtitle %d wrong format %s, %s", index, format, resp.Header.Get("Content-Type"))
	}
}
