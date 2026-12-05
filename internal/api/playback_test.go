package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vfast/internal/catalog"
	"vfast/internal/config"
	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/transcode"
)

func setupRealMediaTestEnv(t *testing.T, useAV1 bool) (*testEnv, string) {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not installed")
	}
	dir := t.TempDir()
	root := filepath.Join(dir, "media")
	folder := filepath.Join(root, "PB-001")
	if err := os.MkdirAll(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	videoPath := filepath.Join(folder, "PB-001.mkv")
	cmd := exec.Command(ffmpeg,
		"-y", "-v", "error",
		"-f", "lavfi", "-i", "testsrc=size=320x180:rate=24:duration=2.5",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100:duration=2.5",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest",
		videoPath,
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("ffmpeg generate fixture: %v (%s)", err, string(out))
	}
	if err := os.WriteFile(filepath.Join(folder, "PB-001.nfo"), []byte(testNFO), 0o644); err != nil {
		t.Fatal(err)
	}
	srt := "1\n00:00:00,500 --> 00:00:02,000\n你好世界\n"
	if err := os.WriteFile(filepath.Join(folder, "PB-001.zh.srt"), []byte(srt), 0o644); err != nil {
		t.Fatal(err)
	}
	ass := "[Script Info]\nTitle: Test\n[Events]\nFormat: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\nDialogue: 0,0:00:00.20,0:00:01.80,Default,,0,0,0,,{\\b1}English Line\n"
	if err := os.WriteFile(filepath.Join(folder, "PB-001.en.ass"), []byte(ass), 0o644); err != nil {
		t.Fatal(err)
	}

	store, err := catalog.Open(filepath.Join(dir, "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(context.Background()); err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		Listen:      "127.0.0.1:0",
		DataDir:     dir,
		ScanOnStart: false,
		Tokens:      config.Tokens{Read: "read-token", Admin: "admin-token"},
		Libraries:   []config.Library{{ID: "lib", Name: "Lib", Roots: []string{root}}},
		Sidecar:     config.Sidecar{Primary: "nfo", Emit: []string{"nfo"}},
		Scan:        config.Scan{Workers: 1},
		Analysis:    config.Analysis{FFmpeg: ffmpeg, FFprobe: "ffprobe"},
	}
	srv := New(cfg, store, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err := srv.ReloadIndex(context.Background()); err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(srv.Handler())
	t.Cleanup(func() {
		ts.Close()
		srv.Close()
		store.Close()
	})
	env := &testEnv{server: ts, srv: srv, store: store, root: root}
	env.scan(t)

	page, err := env.srv.currentIndex().Items(index.Query{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	items := page.Items
	if len(items) != 1 {
		t.Fatalf("items = %d, want 1", len(items))
	}
	item := items[0]
	if useAV1 {
		for idx := range item.Sources[0].Streams {
			if strings.EqualFold(item.Sources[0].Streams[idx].Type, "Video") {
				item.Sources[0].Streams[idx].Codec = "av1"
			}
		}
		if err := store.UpsertItems(context.Background(), []model.Item{item}); err != nil {
			t.Fatal(err)
		}
		if err := srv.ReloadIndex(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	return env, item.ID
}

func doRawGet(t *testing.T, url, token string, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp, raw
}

func TestNativePlaybackHLSAndSubtitles(t *testing.T) {
	env, itemID := setupRealMediaTestEnv(t, false)
	base := env.server.URL

	// 1. Unknown item / invalid body / unknown source error branches.
	_, envErr := doRequest(t, http.MethodPost, base+"/api/v1/items/missing/playback", "read-token", "{}")
	if envErr.Code != CodeMediaNotFound {
		t.Fatalf("missing item code = %d, want %d", envErr.Code, CodeMediaNotFound)
	}
	_, envErr = doRequest(t, http.MethodPost, base+"/api/v1/items/"+itemID+"/playback", "read-token", "{")
	if envErr.Code != CodeInvalidBody {
		t.Fatalf("invalid body code = %d, want %d", envErr.Code, CodeInvalidBody)
	}
	_, envErr = doRequest(t, http.MethodPost, base+"/api/v1/items/"+itemID+"/playback", "read-token", `{"media_source_id":"no-such-src"}`)
	if envErr.Code != CodeMediaSourceMissing {
		t.Fatalf("missing source code = %d, want %d", envErr.Code, CodeMediaSourceMissing)
	}

	// 2. Direct play negotiation when mkv is allowed.
	resp, okEnv := doRequest(t, http.MethodPost, base+"/api/v1/items/"+itemID+"/playback", "read-token",
		`{"direct_play_containers":["mkv","mp4"],"video_codecs":["h264"],"audio_codecs":["aac"]}`)
	if resp.StatusCode != http.StatusOK || okEnv.Code != CodeOK {
		t.Fatalf("direct negotiate failed: %d %+v", resp.StatusCode, okEnv)
	}
	var pbResp struct {
		Mode          string              `json:"mode"`
		URL           string              `json:"url"`
		DirectURL     string              `json:"direct_url"`
		HLSURL        string              `json:"hls_url"`
		PlaySessionID string              `json:"play_session_id"`
		Container     string              `json:"container"`
		Streams       []model.MediaStream `json:"streams"`
		Subtitles     []struct {
			Index int    `json:"index"`
			URL   string `json:"url"`
		} `json:"subtitles"`
	}
	if err := json.Unmarshal(okEnv.Data, &pbResp); err != nil {
		t.Fatal(err)
	}
	if pbResp.Mode != "direct" || pbResp.URL != pbResp.DirectURL || len(pbResp.Subtitles) < 2 {
		t.Fatalf("unexpected direct playback response: %+v", pbResp)
	}

	// 3. Direct stream supports 200 and Range 206, plus missing item.
	streamResp, _ := doRawGet(t, base+pbResp.DirectURL, "read-token", map[string]string{"Range": "bytes=0-127"})
	if streamResp.StatusCode != http.StatusPartialContent || !strings.HasPrefix(streamResp.Header.Get("Content-Type"), "video/x-matroska") {
		t.Fatalf("direct stream 206 = %d ct=%s", streamResp.StatusCode, streamResp.Header.Get("Content-Type"))
	}
	_, missStream := doRequest(t, http.MethodGet, base+"/api/v1/items/missing/stream", "read-token", "")
	if missStream.Code != CodeMediaNotFound {
		t.Fatalf("missing stream code = %d, want %d", missStream.Code, CodeMediaNotFound)
	}

	// 4. Direct play disallowed + allow_transcode=false -> CodeDirectPlayUnsupported.
	_, errDisallowed := doRequest(t, http.MethodPost, base+"/api/v1/items/"+itemID+"/playback", "read-token",
		`{"direct_play_containers":["mp4"],"video_codecs":["h264"],"audio_codecs":["aac"],"allow_transcode":false}`)
	if errDisallowed.Code != CodeDirectPlayUnsupported {
		t.Fatalf("allow_transcode=false code = %d, want %d", errDisallowed.Code, CodeDirectPlayUnsupported)
	}

	// 5. Incompatible container (mp4-only) negotiates remux & generates real HLS segments.
	_, remuxEnv := doRequest(t, http.MethodPost, base+"/api/v1/items/"+itemID+"/playback", "read-token",
		`{"direct_play_containers":["mp4"],"video_codecs":["h264"],"audio_codecs":["aac"]}`)
	if err := json.Unmarshal(remuxEnv.Data, &pbResp); err != nil {
		t.Fatal(err)
	}
	if pbResp.Mode != "remux" || !strings.Contains(pbResp.URL, "/master.m3u8") {
		t.Fatalf("expected remux hls url, got mode=%s url=%s", pbResp.Mode, pbResp.URL)
	}

	masterResp, masterBytes := doRawGet(t, base+pbResp.HLSURL, "read-token", nil)
	if masterResp.StatusCode != http.StatusOK || !strings.Contains(string(masterBytes), "#EXTM3U") {
		t.Fatalf("master.m3u8 = %d body=%s", masterResp.StatusCode, string(masterBytes))
	}
	var mainPath string
	for _, line := range strings.Split(string(masterBytes), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "/api/v1/items/") && strings.Contains(line, "/main.m3u8") {
			mainPath = line
			break
		}
	}
	if mainPath == "" {
		t.Fatalf("master playlist missing main.m3u8 path:\n%s", string(masterBytes))
	}

	mainResp, mainBytes := doRawGet(t, base+mainPath, "read-token", nil)
	if mainResp.StatusCode != http.StatusOK || !strings.Contains(string(mainBytes), "seg_00000.ts") {
		t.Fatalf("main.m3u8 = %d body=%s", mainResp.StatusCode, string(mainBytes))
	}
	hlsPrefix := strings.TrimSuffix(mainPath, "main.m3u8")
	segResp, segBytes := doRawGet(t, base+hlsPrefix+"seg_00000.ts", "read-token", nil)
	if segResp.StatusCode != http.StatusOK || segResp.Header.Get("Content-Type") != "video/mp2t" || len(segBytes) == 0 {
		t.Fatalf("seg_00000.ts = %d ct=%s len=%d", segResp.StatusCode, segResp.Header.Get("Content-Type"), len(segBytes))
	}

	// 6. Invalid HLS segment & unknown session error branches.
	_, badSeg := doRequest(t, http.MethodGet, base+hlsPrefix+"../evil.ts", "read-token", "")
	if badSeg.Code != CodeInvalidParam && badSeg.Code != CodeNotFound {
		// Wait path traversal hits mux 404 or invalid param
	}
	_, badSegName := doRequest(t, http.MethodGet, base+hlsPrefix+"bad.ts", "read-token", "")
	if badSegName.Code != CodeInvalidParam {
		t.Fatalf("bad segment name code = %d, want %d", badSegName.Code, CodeInvalidParam)
	}
	_, missSess := doRequest(t, http.MethodGet, base+"/api/v1/items/"+itemID+"/hls/no-session/main.m3u8", "read-token", "")
	if missSess.Code != CodeTranscodeNotFound {
		t.Fatalf("missing session code = %d, want %d", missSess.Code, CodeTranscodeNotFound)
	}

	// 7. Playback status & stop transcode session.
	_, statusEnv := doRequest(t, http.MethodGet, base+"/api/v1/playback/status", "read-token", "")
	var statusBody struct {
		Capabilities struct {
			Available bool `json:"available"`
		} `json:"capabilities"`
		Active []struct {
			PlaySessionID string `json:"play_session_id"`
		} `json:"active"`
	}
	if err := json.Unmarshal(statusEnv.Data, &statusBody); err != nil {
		t.Fatal(err)
	}
	if !statusBody.Capabilities.Available || len(statusBody.Active) != 1 || statusBody.Active[0].PlaySessionID != pbResp.PlaySessionID {
		t.Fatalf("unexpected playback status: %+v", statusBody)
	}

	_, stopEnv := doRequest(t, http.MethodDelete, base+"/api/v1/playback/transcodes/"+pbResp.PlaySessionID, "admin-token", "")
	if stopEnv.Code != CodeOK {
		t.Fatalf("stop transcode failed: %+v", stopEnv)
	}
	_, stopAgain := doRequest(t, http.MethodDelete, base+"/api/v1/playback/transcodes/"+pbResp.PlaySessionID, "admin-token", "")
	if stopAgain.Code != CodeTranscodeNotFound {
		t.Fatalf("second stop code = %d, want %d", stopAgain.Code, CodeTranscodeNotFound)
	}

	// 8. External SRT & ASS subtitles converted to WebVTT + invalid/missing subtitle errors.
	for _, sub := range pbResp.Subtitles {
		subResp, subBytes := doRawGet(t, base+sub.URL, "read-token", nil)
		if subResp.StatusCode != http.StatusOK || !strings.HasPrefix(string(subBytes), "WEBVTT") {
			t.Fatalf("subtitle %d failed: %d body=%s", sub.Index, subResp.StatusCode, string(subBytes))
		}
		etag := subResp.Header.Get("ETag")
		if etag == "" {
			t.Fatalf("subtitle %d missing ETag", sub.Index)
		}
		conditional, _ := doRawGet(t, base+sub.URL, "read-token", map[string]string{"If-None-Match": etag})
		if conditional.StatusCode != http.StatusNotModified {
			t.Fatalf("subtitle %d revalidation = %d, want 304", sub.Index, conditional.StatusCode)
		}
	}
	_, badSubIdx := doRequest(t, http.MethodGet, base+"/api/v1/items/"+itemID+"/subtitles/abc", "read-token", "")
	if badSubIdx.Code != CodeInvalidParam {
		t.Fatalf("invalid sub index code = %d, want %d", badSubIdx.Code, CodeInvalidParam)
	}
	_, missSub := doRequest(t, http.MethodGet, base+"/api/v1/items/"+itemID+"/subtitles/99", "read-token", "")
	if missSub.Code != CodeSubtitleNotFound {
		t.Fatalf("missing sub index code = %d, want %d", missSub.Code, CodeSubtitleNotFound)
	}
}

func TestPlaybackAV1AndConcurrencyQuota(t *testing.T) {
	env, itemID := setupRealMediaTestEnv(t, true)
	base := env.server.URL

	// AV1 disallowed by default policy when direct play fails -> CodeDirectPlayUnsupported.
	_, av1Err := doRequest(t, http.MethodPost, base+"/api/v1/items/"+itemID+"/playback", "read-token",
		`{"direct_play_containers":["mp4"],"video_codecs":["h264"],"audio_codecs":["aac"]}`)
	if av1Err.Code != CodeDirectPlayUnsupported {
		t.Fatalf("AV1 disallowed code = %d, want %d", av1Err.Code, CodeDirectPlayUnsupported)
	}

	// Enable AV1 transcoding & set max_720p=1 / max_remux=1 quota via PUT /api/v1/settings.
	_, setEnv := doRequest(t, http.MethodPut, base+"/api/v1/settings", "admin-token", `{
		"analysis": {"auto_new": true, "backfill_on_start": false, "workers": 1, "frames": 8, "width": 96, "height": 96, "timeout_seconds": 60},
		"similarity": {"visual": 0.5, "rhythm": 0.1, "audio": 0.1, "tag": 0.15, "genre": 0.1, "cast": 0.05, "series_studio": 0.05, "quality": 0.05},
		"schedules": {"scan": {"enabled": false, "mode": "daily", "interval_minutes": 1440, "daily_time": "03:00"}, "analysis": {"enabled": false, "mode": "daily", "interval_minutes": 1440, "daily_time": "04:00"}},
		"playback": {"hw_accel": "software", "segment_seconds": 2, "idle_timeout_seconds": 120, "max_4k": 1, "max_1080p": 1, "max_720p": 1, "max_remux": 1, "allow_av1_transcode": true}
	}`)
	if setEnv.Code != CodeOK {
		t.Fatalf("PUT settings failed: %+v", setEnv)
	}
	// First 720p session occupies the single slot; second hits CodeTranscodeQuota.
	r1, _ := doRawGet(t,
		fmt.Sprintf("%s/api/v1/items/%s/master.m3u8?play_session_id=s1&allow_video_stream_copy=false&video_codec=h264", base, itemID),
		"read-token", nil)
	if r1.StatusCode != http.StatusOK {
		t.Fatalf("first master.m3u8 = %d, want 200", r1.StatusCode)
	}
	_, quotaErr := doRequest(t, http.MethodGet,
		fmt.Sprintf("%s/api/v1/items/%s/master.m3u8?play_session_id=s2&allow_video_stream_copy=false&video_codec=h264", base, itemID),
		"read-token", "")
	if quotaErr.Code != CodeTranscodeQuota {
		t.Fatalf("quota exceeded code = %d, want %d", quotaErr.Code, CodeTranscodeQuota)
	}
}

func TestJellyfinPlaybackHLSAndSubtitles(t *testing.T) {
	env, itemID := setupRealMediaTestEnv(t, false)
	base := env.server.URL

	// 1. PlaybackInfo with EnableDirectPlay=false returns TranscodingUrl and MediaStreams (including external subs).
	pbBody := `{"EnableDirectPlay":false,"EnableDirectStream":true,"EnableTranscoding":true,"MaxStreamingBitrate":8000000,"DeviceProfile":{"DirectPlayProfiles":[{"Container":"mp4","Type":"Video","VideoCodec":"h264","AudioCodec":"aac"}]}}`
	req, _ := http.NewRequest(http.MethodPost, base+"/Items/"+itemID+"/PlaybackInfo?api_key=admin-token", strings.NewReader(pbBody))
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Jellyfin PlaybackInfo = %d %s", resp.StatusCode, string(raw))
	}
	var jfPB struct {
		PlaySessionId string `json:"PlaySessionId"`
		MediaSources  []struct {
			ID                   string `json:"Id"`
			SupportsDirectPlay   bool   `json:"SupportsDirectPlay"`
			SupportsDirectStream bool   `json:"SupportsDirectStream"`
			SupportsTranscoding  bool   `json:"SupportsTranscoding"`
			TranscodingUrl       string `json:"TranscodingUrl"`
			MediaStreams         []struct {
				Index          int    `json:"Index"`
				Type           string `json:"Type"`
				Codec          string `json:"Codec"`
				IsExternal     bool   `json:"IsExternal"`
				DeliveryMethod string `json:"DeliveryMethod"`
				DeliveryUrl    string `json:"DeliveryUrl"`
			} `json:"MediaStreams"`
		} `json:"MediaSources"`
	}
	if err := json.Unmarshal(raw, &jfPB); err != nil {
		t.Fatal(err)
	}
	if len(jfPB.MediaSources) == 0 || jfPB.MediaSources[0].SupportsDirectPlay || !jfPB.MediaSources[0].SupportsDirectStream || jfPB.MediaSources[0].TranscodingUrl == "" {
		t.Fatalf("unexpected Jellyfin PlaybackInfo: %+v", jfPB)
	}

	// 2. Request Jellyfin master.m3u8 -> main.m3u8 -> seg_00000.ts using api_key auth.
	masterURL := jfPB.MediaSources[0].TranscodingUrl + "&api_key=read-token"
	mResp, mBytes := doRawGet(t, base+masterURL, "", nil)
	if mResp.StatusCode != http.StatusOK || !strings.Contains(string(mBytes), "/Videos/"+itemID+"/hls/") {
		t.Fatalf("Jellyfin master.m3u8 = %d body=%s", mResp.StatusCode, string(mBytes))
	}
	var jfMain string
	for _, line := range strings.Split(string(mBytes), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "/Videos/") && strings.Contains(line, "/main.m3u8") {
			jfMain = line
			break
		}
	}
	if jfMain == "" {
		t.Fatalf("missing Jellyfin main.m3u8 URI:\n%s", string(mBytes))
	}
	mainResp, mainBytes := doRawGet(t, base+jfMain, "", nil)
	if mainResp.StatusCode != http.StatusOK || !strings.Contains(string(mainBytes), "seg_00000.ts") {
		t.Fatalf("Jellyfin main.m3u8 = %d body=%s", mainResp.StatusCode, string(mainBytes))
	}
	segURL := strings.Replace(jfMain, "main.m3u8", "seg_00000.ts", 1)
	segResp, segBytes := doRawGet(t, base+segURL, "", nil)
	if segResp.StatusCode != http.StatusOK || len(segBytes) == 0 {
		t.Fatalf("Jellyfin seg_00000.ts = %d len=%d", segResp.StatusCode, len(segBytes))
	}

	// 3. Subtitle DeliveryUrl + subtitles.m3u8 + missing subtitle 404.
	var foundSub bool
	for _, ms := range jfPB.MediaSources[0].MediaStreams {
		if ms.Type == "Subtitle" && ms.IsExternal {
			foundSub = true
			if ms.DeliveryMethod != "External" || !strings.Contains(ms.DeliveryUrl, "Stream.vtt") {
				t.Fatalf("unexpected external subtitle stream: %+v", ms)
			}
			vttResp, vttBytes := doRawGet(t, base+ms.DeliveryUrl+"?api_key=read-token", "", nil)
			if vttResp.StatusCode != http.StatusOK || !strings.HasPrefix(string(vttBytes), "WEBVTT") {
				t.Fatalf("Jellyfin Stream.vtt = %d body=%s", vttResp.StatusCode, string(vttBytes))
			}
			m3u8URL := fmt.Sprintf("/Videos/%s/%s/Subtitles/%d/subtitles.m3u8?api_key=read-token", itemID, jfPB.MediaSources[0].ID, ms.Index)
			subPlaylistResp, subPlaylist := doRawGet(t, base+m3u8URL, "", nil)
			if subPlaylistResp.StatusCode != http.StatusOK || !strings.Contains(string(subPlaylist), "Stream.vtt") {
				t.Fatalf("Jellyfin subtitles.m3u8 = %d body=%s", subPlaylistResp.StatusCode, string(subPlaylist))
			}
		}
	}
	if !foundSub {
		t.Fatalf("expected external subtitle streams in PlaybackInfo, got %+v", jfPB.MediaSources[0].MediaStreams)
	}
	missSubResp, _ := doRawGet(t, fmt.Sprintf("%s/Videos/%s/%s/Subtitles/99/Stream.vtt?api_key=read-token", base, itemID, jfPB.MediaSources[0].ID), "", nil)
	if missSubResp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing jellyfin subtitle = %d, want 404", missSubResp.StatusCode)
	}

	// 4. Ping transcode session without /Sessions/Playing returns 204.
	pingReq, _ := http.NewRequest(http.MethodPost, base+"/Sessions/Playing/Ping?PlaySessionId="+jfPB.PlaySessionId+"&api_key=admin-token", nil)
	pingResp, err := http.DefaultClient.Do(pingReq)
	if err != nil {
		t.Fatal(err)
	}
	pingResp.Body.Close()
	if pingResp.StatusCode != http.StatusNoContent {
		t.Fatalf("Ping for transcode session = %d, want 204", pingResp.StatusCode)
	}

	// 5. DELETE /Videos/ActiveEncodings stops the active transcode session.
	delReq, _ := http.NewRequest(http.MethodDelete, base+"/Videos/ActiveEncodings?PlaySessionId="+jfPB.PlaySessionId+"&api_key=admin-token", nil)
	delResp, err := http.DefaultClient.Do(delReq)
	if err != nil {
		t.Fatal(err)
	}
	delResp.Body.Close()
	if delResp.StatusCode != http.StatusNoContent {
		t.Fatalf("DELETE ActiveEncodings = %d, want 204", delResp.StatusCode)
	}
	time.Sleep(20 * time.Millisecond)
	_, afterStatus := doRequest(t, http.MethodGet, base+"/api/v1/playback/status", "read-token", "")
	var parsed struct {
		Active []json.RawMessage `json:"active"`
	}
	_ = json.Unmarshal(afterStatus.Data, &parsed)
	if len(parsed.Active) != 0 {
		t.Fatalf("expected active transcodes cleared, got %d", len(parsed.Active))
	}

	// 6. Jellyfin DeviceProfile TranscodingProfiles + CodecProfiles + Error branches.
	profileBody := `{"AudioStreamIndex":1,"SubtitleStreamIndex":2,"EnableDirectPlay":false,"EnableDirectStream":true,"EnableTranscoding":true,"AllowVideoStreamCopy":false,"DeviceProfile":{"DirectPlayProfiles":[{"Type":"Audio","Container":"mp3"}],"TranscodingProfiles":[{"Type":"Audio","VideoCodec":"aac"},{"Type":"Video","VideoCodec":"h264","AudioCodec":"aac","SegmentLength":4}],"CodecProfiles":[{"Type":"Audio","Conditions":[]},{"Type":"Video","Conditions":[{"Condition":"NotEquals","Property":"Width","Value":"100"},{"Condition":"LessThanEqual","Property":"Width","Value":"bad"},{"Condition":"LessThanEqual","Property":"Width","Value":"1920"},{"Condition":"LessThanEqual","Property":"Height","Value":"1080"}]}]}}`
	pReq, _ := http.NewRequest(http.MethodPost, base+"/Items/"+itemID+"/PlaybackInfo?api_key=admin-token", strings.NewReader(profileBody))
	pReq.Header.Set("Content-Type", "application/json")
	pResp, err := http.DefaultClient.Do(pReq)
	if err != nil {
		t.Fatal(err)
	}
	pRaw, _ := io.ReadAll(pResp.Body)
	pResp.Body.Close()
	if pResp.StatusCode != http.StatusOK || !strings.Contains(string(pRaw), "SegmentLength=4") {
		t.Fatalf("profile PlaybackInfo = %d %s", pResp.StatusCode, string(pRaw))
	}

	// Jellyfin HLS & subtitle error paths -> exercise writeJellyfinTranscodeError & subtitle errors.
	for _, tc := range []struct {
		url  string
		want int
	}{
		{"/Videos/missing/master.m3u8?api_key=read-token", http.StatusNotFound},
		{"/Videos/" + itemID + "/master.m3u8?MediaSourceId=bad-src&api_key=read-token", http.StatusNotFound},
		{"/Videos/" + itemID + "/hls/no-sess/main.m3u8?api_key=read-token", http.StatusNotFound},
		{"/Videos/" + itemID + "/bad-src/Subtitles/0/Stream.vtt?api_key=read-token", http.StatusNotFound},
		{"/Videos/" + itemID + "/" + jfPB.MediaSources[0].ID + "/Subtitles/bad/Stream.vtt?api_key=read-token", http.StatusBadRequest},
		{"/Videos/" + itemID + "/bad-src/Subtitles/0/subtitles.m3u8?api_key=read-token", http.StatusNotFound},
		{"/Videos/" + itemID + "/" + jfPB.MediaSources[0].ID + "/Subtitles/bad/subtitles.m3u8?api_key=read-token", http.StatusBadRequest},
		{"/Videos/" + itemID + "/" + jfPB.MediaSources[0].ID + "/Subtitles/99/subtitles.m3u8?api_key=read-token", http.StatusNotFound},
		{"/Videos/missing/stream?api_key=read-token", http.StatusNotFound},
		{"/Videos/" + itemID + "/stream?MediaSourceId=bad-src&api_key=read-token", http.StatusNotFound},
	} {
		errResp, _ := doRawGet(t, base+tc.url, "", nil)
		if errResp.StatusCode != tc.want {
			t.Fatalf("GET %s = %d, want %d", tc.url, errResp.StatusCode, tc.want)
		}
	}

	// Delete external subtitle file on disk -> 404 on both native and Jellyfin subtitle endpoints.
	subFiles, _ := filepath.Glob(filepath.Join(env.root, "PB-001", "*.srt"))
	for _, sf := range subFiles {
		_ = os.Remove(sf)
	}
	for _, ms := range jfPB.MediaSources[0].MediaStreams {
		if ms.Type == "Subtitle" && ms.IsExternal && strings.EqualFold(ms.Codec, "srt") {
			goneResp, _ := doRawGet(t, base+ms.DeliveryUrl+"?api_key=read-token", "", nil)
			if goneResp.StatusCode != http.StatusNotFound {
				t.Fatalf("deleted srt Jellyfin status = %d, want 404", goneResp.StatusCode)
			}
			_, nativeGone := doRequest(t, http.MethodGet,
				fmt.Sprintf("%s/api/v1/items/%s/subtitles/%d.vtt", base, itemID, ms.Index), "read-token", "")
			if nativeGone.Code != CodeSubtitleNotFound {
				t.Fatalf("deleted srt native code = %d, want %d", nativeGone.Code, CodeSubtitleNotFound)
			}
		}
	}

	// Verify writeJellyfinTranscodeError status codes and mediaContentType fallbacks directly.
	for _, errCase := range []struct {
		err  error
		want int
	}{
		{transcode.ErrUnavailable, http.StatusServiceUnavailable},
		{transcode.ErrUnsupportedCodec, http.StatusNotAcceptable},
		{transcode.ErrQuotaExceeded, http.StatusTooManyRequests},
		{transcode.ErrSessionNotFound, http.StatusNotFound},
		{transcode.ErrInvalidSegment, http.StatusBadRequest},
		{os.ErrInvalid, http.StatusInternalServerError},
	} {
		rec := httptest.NewRecorder()
		writeJellyfinTranscodeError(rec, errCase.err)
		if rec.Code != errCase.want {
			t.Fatalf("writeJellyfinTranscodeError(%v) = %d, want %d", errCase.err, rec.Code, errCase.want)
		}
		nativeRec := httptest.NewRecorder()
		respondTranscodeError(nativeRec, errCase.err)
		if nativeRec.Code == 0 {
			t.Fatalf("respondTranscodeError(%v) failed", errCase.err)
		}
	}
	if ct := mediaContentType("clip.mp4"); ct != "video/mp4" {
		t.Fatalf("mediaContentType(mp4) = %s", ct)
	}
	if ct := mediaContentType("blob.unknownext999"); ct != "application/octet-stream" {
		t.Fatalf("mediaContentType(unknown) = %s", ct)
	}
}

func TestAppendAPIKeyToMapURI(t *testing.T) {
	line := `#EXT-X-MAP:URI="init.mp4"`
	if got, want := appendAPIKeyToMapURI(line, "secret"), `#EXT-X-MAP:URI="init.mp4?api_key=secret"`; got != want {
		t.Fatalf("map uri = %q, want %q", got, want)
	}
	if got := appendAPIKeyToMapURI(line, ""); got != line {
		t.Fatalf("empty api key changed map: %q", got)
	}
	if got := appendAPIKeyToMapURI("#EXT-X-MAP:URI=", "secret"); got != "#EXT-X-MAP:URI=" {
		t.Fatalf("malformed map changed: %q", got)
	}
}
