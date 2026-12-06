package api

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/settings"
	"vfast/internal/transcode"
)

func fakePlaybackFFmpeg(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ffmpeg")
	script := `#!/bin/sh
if [ "$1" = "-hide_banner" ] && [ "$2" = "-encoders" ]; then
  cat <<'ENC'
 V..... libx264
 V..... libx265
 A..... aac
ENC
  exit 0
fi
start=0
prev=""
last=""
format=""
for arg in "$@"; do
  if [ "$prev" = "-start_number" ]; then start="$arg"; fi
  if [ "$prev" = "-f" ]; then format="$arg"; fi
  prev="$arg"
  last="$arg"
done
outdir=$(dirname "$last")
mkdir -p "$outdir" 2>/dev/null || true
case "$format" in
  webvtt)
    printf 'WEBVTT\n\n00:00:00.000 --> 00:00:01.000\nfake subtitle\n' > "$last"
    exit 0
    ;;
  sup)
    printf 'PG fake subtitle\n' > "$last"
    exit 0
    ;;
esac
printf 'started' > "$outdir/prime-started"
printf 'fake-segment-%s' "$start" > "$outdir/$(printf 'seg_%05d.ts' "$start")"
printf '#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:2\n#EXTINF:2.0,\nseg_%05d.ts\n#EXT-X-ENDLIST\n' "$start" > "$last"
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func blockingPlaybackFFmpeg(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ffmpeg")
	script := `#!/bin/sh
if [ "$1" = "-hide_banner" ] && [ "$2" = "-encoders" ]; then
  cat <<'ENC'
 V..... libx264
 V..... libx265
 A..... aac
ENC
  exit 0
fi
start=0
prev=""
last=""
format=""
for arg in "$@"; do
  if [ "$prev" = "-start_number" ]; then start="$arg"; fi
  if [ "$prev" = "-f" ]; then format="$arg"; fi
  prev="$arg"
  last="$arg"
done
outdir=$(dirname "$last")
mkdir -p "$outdir"
if [ "$format" != "hls" ]; then
  exit 0
fi
touch "$outdir/ffmpeg-started"
while [ ! -f "$outdir/release" ]; do sleep 0.02; done
printf 'fake-segment-%s' "$start" > "$outdir/$(printf 'seg_%05d.ts' "$start")"
printf '#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:2\n#EXTINF:2.0,\nseg_%05d.ts\n#EXT-X-ENDLIST\n' "$start" > "$last"
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

func prepareFakePlaybackEnv(t *testing.T) (*testEnv, model.Item, string) {
	t.Helper()
	env := newTestEnv(t)
	env.scan(t)

	env.srv.transcoder = transcode.NewManager(fakePlaybackFFmpeg(t),
		filepath.Join(t.TempDir(), "work"), settings.DefaultPlayback())

	page, err := env.srv.currentIndex().Items(index.Query{Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 {
		t.Fatalf("playback fixture items = %d", len(page.Items))
	}
	item := page.Items[0]
	source := model.MediaSource{
		ID:        item.ID,
		ItemID:    item.ID,
		Name:      filepath.Base(item.Path),
		Container: "mkv",
		Bitrate:   8_000_000,
		Path:      item.Path,
		Size:      item.SizeBytes,
	}
	if len(item.Sources) > 0 {
		source = item.Sources[0]
		if source.ID == "" {
			source.ID = item.ID
		}
	}
	if info, err := os.Stat(item.Path); err == nil {
		source.Size = info.Size()
	}

	subtitlePath := filepath.Join(filepath.Dir(item.Path), "API-001.zh.srt")
	if err := os.WriteFile(subtitlePath,
		[]byte("1\n00:00:00,000 --> 00:00:01,000\nhello subtitle\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	source.Streams = []model.MediaStream{
		{Index: 0, Type: "Video", Codec: "h264", Width: 1920, Height: 1080},
		{Index: 1, Type: "Audio", Codec: "aac", Channels: 2, IsDefault: true},
		{Index: 2, Type: "Subtitle", Codec: "srt", Language: "zh", DisplayTitle: "Chinese",
			ExternalPath: subtitlePath, IsExternal: true, IsDefault: true},
		{Index: 3, Type: "Subtitle", Codec: "subrip", Language: "en", DisplayTitle: "Embedded"},
		{Index: 4, Type: "Subtitle", Codec: "pgs", Language: "ja", DisplayTitle: "PGS"},
	}
	item.Sources = []model.MediaSource{source}
	item.Container = "mkv"
	item.RuntimeTicks = int64(90*60) * 10_000_000
	if err := env.store.UpsertItems(context.Background(), []model.Item{item}); err != nil {
		t.Fatal(err)
	}
	if err := env.srv.ReloadIndex(context.Background()); err != nil {
		t.Fatal(err)
	}
	page, err = env.srv.currentIndex().Items(index.Query{Limit: 10})
	if err != nil || len(page.Items) != 1 || len(page.Items[0].Sources) != 1 {
		t.Fatalf("reloaded playback fixture = %+v, %v", page, err)
	}
	item = page.Items[0]
	return env, item, item.Sources[0].ID
}

func TestNativePlaybackWithFakeTranscoder(t *testing.T) {
	env, item, sourceID := prepareFakePlaybackEnv(t)
	base := env.server.URL

	_, missing := doRequest(t, http.MethodPost, base+"/api/v1/items/missing/playback", "read-token", "{}")
	if missing.Code != CodeMediaNotFound {
		t.Fatalf("missing playback item code = %d", missing.Code)
	}
	_, invalid := doRequest(t, http.MethodPost, base+"/api/v1/items/"+item.ID+"/playback", "read-token", "{")
	if invalid.Code != CodeInvalidBody {
		t.Fatalf("invalid playback body code = %d", invalid.Code)
	}

	directResp, directEnv := doRequest(t, http.MethodPost, base+"/api/v1/items/"+item.ID+"/playback",
		"read-token", `{"direct_play_containers":["mkv"],"video_codecs":["h264"],"audio_codecs":["aac"]}`)
	if directResp.StatusCode != http.StatusOK || directEnv.Code != CodeOK {
		t.Fatalf("direct playback = %d %+v", directResp.StatusCode, directEnv)
	}
	var direct struct {
		Mode      string `json:"mode"`
		URL       string `json:"url"`
		DirectURL string `json:"direct_url"`
		Subtitles []struct {
			Index int    `json:"index"`
			URL   string `json:"url"`
		} `json:"subtitles"`
	}
	if err := json.Unmarshal(directEnv.Data, &direct); err != nil {
		t.Fatal(err)
	}
	if direct.Mode != "direct" || direct.URL != direct.DirectURL || len(direct.Subtitles) != 3 {
		t.Fatalf("direct playback response = %+v", direct)
	}
	_, forcedHLS := doRequest(t, http.MethodPost, base+"/api/v1/items/"+item.ID+"/playback",
		"read-token", `{"enable_direct_play":false,"direct_play_containers":["mkv"],"video_codecs":["h264"],"audio_codecs":["aac"]}`)
	var forced struct {
		Mode    string              `json:"mode"`
		Sources []model.MediaSource `json:"media_sources"`
	}
	if err := json.Unmarshal(forcedHLS.Data, &forced); err != nil {
		t.Fatal(err)
	}
	if forcedHLS.Code != CodeOK || forced.Mode != "remux" || len(forced.Sources) != 1 || forced.Sources[0].ID != sourceID {
		t.Fatalf("forced native HLS response = %+v, code = %d", forced, forcedHLS.Code)
	}
	stream, streamBytes := doRawGet(t, base+direct.DirectURL, "read-token",
		map[string]string{"Range": "bytes=0-1"})
	if stream.StatusCode != http.StatusPartialContent || string(streamBytes) != "vi" {
		t.Fatalf("native direct stream = %d %q", stream.StatusCode, streamBytes)
	}

	_, remuxEnv := doRequest(t, http.MethodPost, base+"/api/v1/items/"+item.ID+"/playback",
		"read-token", `{"direct_play_containers":["mp4"],"video_codecs":["h264"],"audio_codecs":["aac"]}`)
	var remux struct {
		Mode          string `json:"mode"`
		HLSURL        string `json:"hls_url"`
		PlaySessionID string `json:"play_session_id"`
	}
	if err := json.Unmarshal(remuxEnv.Data, &remux); err != nil {
		t.Fatal(err)
	}
	if remux.Mode != "remux" || remux.HLSURL == "" || remux.PlaySessionID == "" {
		t.Fatalf("remux playback response = %+v", remux)
	}

	masterResp, masterBytes := doRawGet(t, base+remux.HLSURL, "read-token", nil)
	if masterResp.StatusCode != http.StatusOK || !strings.Contains(string(masterBytes), "#EXTM3U") {
		t.Fatalf("native master playlist = %d %q", masterResp.StatusCode, masterBytes)
	}
	sess, ok := env.srv.transcoder.GetSession(remux.PlaySessionID)
	if !ok {
		t.Fatalf("native master did not retain playback session %q", remux.PlaySessionID)
	}
	primeDeadline := time.Now().Add(time.Second)
	for {
		if _, err := os.Stat(filepath.Join(sess.Dir, "prime-started")); err == nil {
			break
		}
		if time.Now().After(primeDeadline) {
			t.Fatal("native master did not prime the HLS producer")
		}
		time.Sleep(10 * time.Millisecond)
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
		t.Fatalf("native master playlist missing main path: %q", masterBytes)
	}
	mainResp, mainBytes := doRawGet(t, base+mainPath, "read-token", nil)
	if mainResp.StatusCode != http.StatusOK || !strings.Contains(string(mainBytes), "seg_00000.ts") {
		t.Fatalf("native media playlist = %d %q", mainResp.StatusCode, mainBytes)
	}
	hlsPrefix := strings.TrimSuffix(mainPath, "main.m3u8")
	segmentResp, segmentBytes := doRawGet(t, base+hlsPrefix+"seg_00000.ts", "read-token", nil)
	if segmentResp.StatusCode != http.StatusOK || segmentResp.Header.Get("Content-Type") != "video/mp2t" ||
		len(segmentBytes) == 0 {
		t.Fatalf("native HLS segment = %d %q %q", segmentResp.StatusCode,
			segmentResp.Header.Get("Content-Type"), segmentBytes)
	}
	_, badSegment := doRequest(t, http.MethodGet, base+hlsPrefix+"bad.ts", "read-token", "")
	if badSegment.Code != CodeInvalidParam {
		t.Fatalf("invalid HLS segment code = %d", badSegment.Code)
	}
	_, missingSession := doRequest(t, http.MethodGet,
		base+"/api/v1/items/"+item.ID+"/hls/no-session/main.m3u8", "read-token", "")
	if missingSession.Code != CodeTranscodeNotFound {
		t.Fatalf("missing HLS session code = %d", missingSession.Code)
	}

	_, statusEnv := doRequest(t, http.MethodGet, base+"/api/v1/playback/status", "read-token", "")
	var status struct {
		Capabilities struct {
			Available bool `json:"available"`
		} `json:"capabilities"`
		Active []struct {
			PlaySessionID string `json:"play_session_id"`
		} `json:"active"`
	}
	if err := json.Unmarshal(statusEnv.Data, &status); err != nil {
		t.Fatal(err)
	}
	if !status.Capabilities.Available || len(status.Active) != 1 ||
		status.Active[0].PlaySessionID != remux.PlaySessionID {
		t.Fatalf("native playback status = %+v", status)
	}
	_, stopped := doRequest(t, http.MethodDelete,
		base+"/api/v1/playback/transcodes/"+remux.PlaySessionID, "admin-token", "")
	if stopped.Code != CodeOK {
		t.Fatalf("stop native transcode = %+v", stopped)
	}
	_, stoppedAgain := doRequest(t, http.MethodDelete,
		base+"/api/v1/playback/transcodes/"+remux.PlaySessionID, "admin-token", "")
	if stoppedAgain.Code != CodeTranscodeNotFound {
		t.Fatalf("second native stop = %+v", stoppedAgain)
	}

	for _, target := range []struct {
		path string
		want string
	}{
		{"/api/v1/items/" + item.ID + "/subtitles/2.vtt?media_source_id=" + sourceID, "WEBVTT"},
		{"/api/v1/items/" + item.ID + "/subtitles/3.vtt?media_source_id=" + sourceID, "WEBVTT"},
		{"/api/v1/items/" + item.ID + "/subtitles/4.sup?media_source_id=" + sourceID, "PG"},
		{"/api/v1/items/" + item.ID + "/subtitles/2.m3u8?media_source_id=" + sourceID + "&api_key=read-token", ".vtt"},
	} {
		resp, body := doRawGet(t, base+target.path, "read-token", nil)
		if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), target.want) {
			t.Fatalf("native subtitle %s = %d %q", target.path, resp.StatusCode, body)
		}
	}
	subtitleResp, _ := doRawGet(t, base+"/api/v1/items/"+item.ID+"/subtitles/2.vtt?media_source_id="+sourceID,
		"read-token", nil)
	etag := subtitleResp.Header.Get("ETag")
	if etag == "" {
		t.Fatal("native subtitle missing ETag")
	}
	conditional, _ := doRawGet(t, base+"/api/v1/items/"+item.ID+"/subtitles/2.vtt?media_source_id="+sourceID,
		"read-token", map[string]string{"If-None-Match": etag})
	if conditional.StatusCode != http.StatusNotModified {
		t.Fatalf("native subtitle conditional GET = %d", conditional.StatusCode)
	}
	_, invalidSubtitle := doRequest(t, http.MethodGet,
		base+"/api/v1/items/"+item.ID+"/subtitles/abc?media_source_id="+sourceID, "read-token", "")
	if invalidSubtitle.Code != CodeInvalidParam {
		t.Fatalf("invalid native subtitle index = %+v", invalidSubtitle)
	}
	_, missingSubtitle := doRequest(t, http.MethodGet,
		base+"/api/v1/items/"+item.ID+"/subtitles/99?media_source_id="+sourceID, "read-token", "")
	if missingSubtitle.Code != CodeSubtitleNotFound {
		t.Fatalf("missing native subtitle = %+v", missingSubtitle)
	}
}

func TestConcurrentMasterSkipsBusySegment(t *testing.T) {
	env, item, _ := prepareFakePlaybackEnv(t)
	env.srv.transcoder = transcode.NewManager(blockingPlaybackFFmpeg(t),
		filepath.Join(t.TempDir(), "work"), settings.DefaultPlayback())
	base := env.server.URL

	_, playbackEnv := doRequest(t, http.MethodPost, base+"/api/v1/items/"+item.ID+"/playback",
		"read-token", `{"direct_play_containers":["mp4"],"video_codecs":["h264"],"audio_codecs":["aac"]}`)
	var playback struct {
		HLSURL        string `json:"hls_url"`
		PlaySessionID string `json:"play_session_id"`
	}
	if err := json.Unmarshal(playbackEnv.Data, &playback); err != nil {
		t.Fatal(err)
	}
	if playback.HLSURL == "" || playback.PlaySessionID == "" {
		t.Fatalf("playback response = %+v", playback)
	}
	defer env.srv.transcoder.Stop(playback.PlaySessionID)

	masterResp, masterBytes := doRawGet(t, base+playback.HLSURL, "read-token", nil)
	if masterResp.StatusCode != http.StatusOK {
		t.Fatalf("initial master = %d %s", masterResp.StatusCode, masterBytes)
	}
	sess, ok := env.srv.transcoder.GetSession(playback.PlaySessionID)
	if !ok {
		t.Fatalf("master did not retain session %q", playback.PlaySessionID)
	}
	waitForPlaybackFile(t, filepath.Join(sess.Dir, "ffmpeg-started"), time.Second)

	mainPath := ""
	for _, line := range strings.Split(string(masterBytes), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "/api/v1/items/") && strings.Contains(line, "/main.m3u8") {
			mainPath = line
			break
		}
	}
	if mainPath == "" {
		t.Fatalf("master missing media playlist: %q", masterBytes)
	}
	releasePath := filepath.Join(sess.Dir, "release")
	released := false
	release := func() {
		if released {
			return
		}
		released = true
		_ = os.WriteFile(releasePath, []byte("release"), 0o600)
	}
	defer release()

	segmentDone := make(chan playbackHTTPResult, 1)
	segmentPath := strings.TrimSuffix(mainPath, "main.m3u8") + "seg_00000.ts"
	go func() {
		segmentDone <- playbackHTTPGet(base+segmentPath, "read-token")
	}()
	time.Sleep(150 * time.Millisecond)

	masterDone := make(chan playbackHTTPResult, 1)
	go func() {
		masterDone <- playbackHTTPGet(base+playback.HLSURL, "read-token")
	}()
	select {
	case result := <-masterDone:
		if result.err != nil || result.status != http.StatusOK {
			release()
			t.Fatalf("concurrent master = %d %s (%v)", result.status, result.body, result.err)
		}
	case <-time.After(time.Second):
		release()
		t.Fatal("concurrent master waited for in-flight segment")
	}

	release()
	select {
	case result := <-segmentDone:
		if result.err != nil || result.status != http.StatusOK {
			t.Fatalf("in-flight segment = %d %s (%v)", result.status, result.body, result.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight segment did not finish after release")
	}
}

type playbackHTTPResult struct {
	status int
	body   []byte
	err    error
}

func playbackHTTPGet(target, token string) playbackHTTPResult {
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return playbackHTTPResult{err: err}
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return playbackHTTPResult{err: err}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return playbackHTTPResult{status: resp.StatusCode, body: body, err: err}
}

func waitForPlaybackFile(t *testing.T, path string, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", path)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestJellyfinPlaybackWithFakeTranscoder(t *testing.T) {
	env, item, sourceID := prepareFakePlaybackEnv(t)
	base := env.server.URL
	body := `{"EnableDirectPlay":false,"EnableDirectStream":true,"EnableTranscoding":true,` +
		`"MaxStreamingBitrate":8000000,"DeviceProfile":{` +
		`"DirectPlayProfiles":[{"Type":"Video","Container":"mp4","VideoCodec":"h264","AudioCodec":"aac"}],` +
		`"TranscodingProfiles":[{"Type":"Video","VideoCodec":"h264","AudioCodec":"aac","SegmentLength":4}],` +
		`"CodecProfiles":[{"Type":"Video","Conditions":[` +
		`{"Condition":"LessThanEqual","Property":"Width","Value":"1280"},` +
		`{"Condition":"LessThanEqual","Property":"Height","Value":"bad"}]}]}}`
	resp, raw := jellyfinRequest(t, http.MethodPost,
		base+"/Items/"+item.ID+"/PlaybackInfo", "admin-token", body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("Jellyfin PlaybackInfo = %d %s", resp.StatusCode, raw)
	}
	var playback struct {
		PlaySessionID string `json:"PlaySessionId"`
		MediaSources  []struct {
			ID             string `json:"Id"`
			TranscodingURL string `json:"TranscodingUrl"`
			MediaStreams   []struct {
				Index       int    `json:"Index"`
				Type        string `json:"Type"`
				DeliveryURL string `json:"DeliveryUrl"`
			} `json:"MediaStreams"`
		} `json:"MediaSources"`
	}
	if err := json.Unmarshal(raw, &playback); err != nil {
		t.Fatal(err)
	}
	if len(playback.MediaSources) != 1 || playback.MediaSources[0].TranscodingURL == "" ||
		playback.PlaySessionID == "" {
		t.Fatalf("Jellyfin playback response = %+v", playback)
	}
	transcodingURL := base + playback.MediaSources[0].TranscodingURL
	masterResp, masterBytes := jellyfinRequest(t, http.MethodGet, transcodingURL, "admin-token", "")
	if masterResp.StatusCode != http.StatusOK || !strings.Contains(string(masterBytes), "/Videos/"+item.ID+"/hls/") {
		t.Fatalf("Jellyfin master playlist = %d %q", masterResp.StatusCode, masterBytes)
	}
	var mainPath string
	for _, line := range strings.Split(string(masterBytes), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "/Videos/") && strings.Contains(line, "/main.m3u8") {
			mainPath = line
			break
		}
	}
	if mainPath == "" {
		t.Fatalf("Jellyfin master playlist missing main path: %q", masterBytes)
	}
	mainResp, mainBytes := jellyfinRequest(t, http.MethodGet, base+mainPath, "admin-token", "")
	if mainResp.StatusCode != http.StatusOK || !strings.Contains(string(mainBytes), "seg_00000.ts") {
		t.Fatalf("Jellyfin media playlist = %d %q", mainResp.StatusCode, mainBytes)
	}
	hlsPrefix := strings.TrimSuffix(mainPath, "main.m3u8")
	segmentResp, segmentBytes := jellyfinRequest(t, http.MethodGet, base+hlsPrefix+"seg_00000.ts", "admin-token", "")
	if segmentResp.StatusCode != http.StatusOK || len(segmentBytes) == 0 {
		t.Fatalf("Jellyfin HLS segment = %d %q", segmentResp.StatusCode, segmentBytes)
	}

	subtitleStreams := 0
	for _, stream := range playback.MediaSources[0].MediaStreams {
		if stream.Type != "Subtitle" || stream.DeliveryURL == "" {
			continue
		}
		subtitleStreams++
		resp, rawBody := doRawGet(t, base+stream.DeliveryURL+"?api_key=admin-token", "", nil)
		if resp.StatusCode != http.StatusOK || len(rawBody) == 0 {
			t.Fatalf("Jellyfin subtitle %d = %d %q", stream.Index, resp.StatusCode, rawBody)
		}
	}
	if subtitleStreams != 3 {
		t.Fatalf("Jellyfin subtitle streams = %d, want 3", subtitleStreams)
	}
	resp, raw = jellyfinRequest(t, http.MethodGet,
		base+"/Videos/"+item.ID+"/"+sourceID+"/Subtitles/2/subtitles.m3u8?api_key=admin-token", "", "")
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(raw), "Stream.vtt") {
		t.Fatalf("Jellyfin subtitle playlist = %d %s", resp.StatusCode, raw)
	}
	resp, _ = jellyfinRequest(t, http.MethodGet,
		base+"/Videos/"+item.ID+"/"+sourceID+"/Subtitles/99/Stream.vtt?api_key=admin-token", "", "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("missing Jellyfin subtitle = %d", resp.StatusCode)
	}
	resp, _ = jellyfinRequest(t, http.MethodGet,
		base+"/Videos/"+item.ID+"/bad-source/Subtitles/2/Stream.vtt?api_key=admin-token", "", "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("bad Jellyfin subtitle source = %d", resp.StatusCode)
	}
	resp, _ = jellyfinRequest(t, http.MethodGet,
		base+"/Videos/"+item.ID+"/"+sourceID+"/Subtitles/bad/Stream.vtt?api_key=admin-token", "", "")
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("bad Jellyfin subtitle index = %d", resp.StatusCode)
	}
	resp, _ = jellyfinRequest(t, http.MethodGet,
		base+"/Videos/"+item.ID+"/"+sourceID+"/Subtitles/3/Stream.sup?api_key=admin-token", "", "")
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("wrong Jellyfin subtitle format = %d", resp.StatusCode)
	}

	req, _ := http.NewRequest(http.MethodPost,
		base+"/Sessions/Playing/Ping?PlaySessionId="+playback.PlaySessionID+"&api_key=admin-token", nil)
	ping, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	ping.Body.Close()
	if ping.StatusCode != http.StatusNoContent {
		t.Fatalf("Jellyfin ping = %d", ping.StatusCode)
	}

	streamResp, streamBody := doRawGet(t,
		fmt.Sprintf("%s/Videos/%s/stream?Static=true&MediaSourceId=%s&api_key=admin-token",
			base, item.ID, sourceID), "", map[string]string{"Range": "bytes=0-1"})
	if streamResp.StatusCode != http.StatusPartialContent || string(streamBody) != "vi" {
		t.Fatalf("Jellyfin stream = %d %q", streamResp.StatusCode, streamBody)
	}
}
