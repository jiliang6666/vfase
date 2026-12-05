package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/transcode"
)

func TestPlaybackURLAndContentTypeHelpers(t *testing.T) {
	for path, want := range map[string]string{
		"movie.MP4":         "video/mp4",
		"movie.webm":        "video/webm",
		"movie.ts":          "video/mp2t",
		"movie.unknownext9": "application/octet-stream",
		"":                  "application/octet-stream",
	} {
		if got := mediaContentType(path); got != want {
			t.Fatalf("mediaContentType(%q) = %q, want %q", path, got, want)
		}
	}

	if got := appendAPIKeyQuery("/media", ""); got != "/media" {
		t.Fatalf("empty api key = %q", got)
	}
	if got := appendAPIKeyQuery("/media", "a b&c"); got != "/media?api_key=a+b%26c" {
		t.Fatalf("new query = %q", got)
	}
	if got := appendAPIKeyQuery("/media?x=1", "token"); got != "/media?x=1&api_key=token" {
		t.Fatalf("existing query = %q", got)
	}
	if got := nativeSubtitleURL("item/1", "source 1", 2, ".vtt"); got != "/api/v1/items/item%2F1/subtitles/2.vtt?media_source_id=source+1" {
		t.Fatalf("native subtitle URL = %q", got)
	}
	if got := jellyfinSubtitleURL("item/1", "source 1", 2, "Stream.vtt"); got != "/Videos/item%2F1/source%201/Subtitles/2/Stream.vtt" {
		t.Fatalf("Jellyfin subtitle URL = %q", got)
	}
}

func TestParseStreamRequestFromQuery(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/?PlaySessionId=session-1&MediaSourceId=source-1"+
		"&VideoCodec=h264&AudioCodec=aac&MaxWidth=1280&MaxHeight=720"+
		"&MaxStreamingBitrate=8000000&SegmentLength=4&AudioStreamIndex=2"+
		"&SubtitleStreamIndex=3&AllowVideoStreamCopy=false&AllowAudioStreamCopy=0", nil)
	got, err := parseStreamRequestFromQuery(request, "fallback")
	if err != nil {
		t.Fatal(err)
	}
	if got.PlaySessionID != "session-1" || got.MediaSourceID != "source-1" ||
		got.VideoCodec != "h264" || got.AudioCodec != "aac" ||
		got.MaxWidth != 1280 || got.MaxHeight != 720 || got.MaxStreamingBitrate != 8000000 ||
		got.SegmentLength != 4 || got.AudioStreamIndex != 2 || got.SubtitleStreamIndex != 3 ||
		got.AllowVideoStreamCopy || got.AllowAudioStreamCopy {
		t.Fatalf("parsed stream request = %+v", got)
	}

	lowercase := httptest.NewRequest(http.MethodGet, "/?play_session_id=session-2&media_source_id=source-2"+
		"&video_codec=hevc&audio_codec=opus&max_width=bad&max_height=1080"+
		"&audio_stream_index=-1&subtitle_stream_index=-1"+
		"&allow_video_stream_copy=yes&allow_audio_stream_copy=no", nil)
	got, err = parseStreamRequestFromQuery(lowercase, "fallback")
	if err != nil {
		t.Fatal(err)
	}
	if got.PlaySessionID != "session-2" || got.MediaSourceID != "source-2" ||
		got.VideoCodec != "hevc" || got.AudioCodec != "opus" ||
		got.MaxWidth != 0 || got.MaxHeight != 1080 || got.AudioStreamIndex != -1 ||
		got.SubtitleStreamIndex != -1 || !got.AllowVideoStreamCopy || got.AllowAudioStreamCopy {
		t.Fatalf("lowercase stream request = %+v", got)
	}

	defaults := httptest.NewRequest(http.MethodGet, "/?SegmentLength=bad&AudioStreamIndex=bad", nil)
	got, err = parseStreamRequestFromQuery(defaults, "fallback")
	if err == nil || !errors.Is(err, transcode.ErrInvalidAudioStream) {
		t.Fatalf("invalid audio stream error = %v", err)
	}
	if got != (transcode.StreamRequest{}) {
		t.Fatalf("invalid request should be zero, got %+v", got)
	}

	request = httptest.NewRequest(http.MethodGet, "/", nil)
	if queryIntAny(request, 7, "missing", "MaxWidth") != 7 {
		t.Fatal("queryIntAny fallback mismatch")
	}
	if queryBoolAny(request, true, "missing") != true || queryBoolAny(request, true, "missing") == false {
		t.Fatal("queryBoolAny fallback mismatch")
	}
}

func TestFindSubtitleStream(t *testing.T) {
	source := model.MediaSource{Streams: []model.MediaStream{
		{Index: 0, Type: "Video"},
		{Index: 1, Type: "subtitle", DisplayTitle: "Chinese"},
	}}
	if stream, ok := findSubtitleStream(source, 1); !ok || stream.DisplayTitle != "Chinese" {
		t.Fatalf("subtitle lookup = %+v, %v", stream, ok)
	}
	if _, ok := findSubtitleStream(source, 2); ok {
		t.Fatal("missing subtitle unexpectedly found")
	}
}

func TestResolveItemMediaSourceBranches(t *testing.T) {
	emptyServer := newBareServer(nil, nil, nil, 4)
	if _, _, code := emptyServer.resolveItemMediaSource("item", ""); code != CodeInternal {
		t.Fatalf("nil index code = %d", code)
	}

	server := newBareServer(nil, nil, index.Build([]model.Item{
		{
			ID: "fallback", Path: "/media/fallback.mkv", Container: "mkv",
		},
		{
			ID: "multi", Path: "/media/multi.mkv",
			Sources: []model.MediaSource{
				{ID: "source-a", ItemID: "multi", Path: "/media/a.mkv"},
				{ID: "source-b", ItemID: "multi", Path: "/media/b.mkv"},
			},
		},
		{ID: "empty"},
	}, nil), 4)

	item, source, code := server.resolveItemMediaSource("fallback", "")
	if code != CodeOK || item.ID != "fallback" || source.ID != "fallback" || source.Path != "/media/fallback.mkv" {
		t.Fatalf("fallback resolution = %+v %+v %d", item, source, code)
	}
	_, source, code = server.resolveItemMediaSource("multi", "")
	if code != CodeOK || source.ID != "source-a" {
		t.Fatalf("default source = %+v %d", source, code)
	}
	_, source, code = server.resolveItemMediaSource("multi", "source-b")
	if code != CodeOK || source.ID != "source-b" {
		t.Fatalf("selected source = %+v %d", source, code)
	}
	_, source, code = server.resolveItemMediaSource("multi", "multi")
	if code != CodeOK || source.ID != "source-a" {
		t.Fatalf("item id source alias = %+v %d", source, code)
	}
	if _, _, code = server.resolveItemMediaSource("multi", "missing"); code != CodeMediaSourceMissing {
		t.Fatalf("missing source code = %d", code)
	}
	if _, _, code = server.resolveItemMediaSource("empty", ""); code != CodeNoPlayableSource {
		t.Fatalf("empty source code = %d", code)
	}
	if _, _, code = server.resolveItemMediaSource("missing", ""); code != CodeMediaNotFound {
		t.Fatalf("missing item code = %d", code)
	}
}

func TestServeMediaFileBranches(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "video.mp4")
	if err := os.WriteFile(path, []byte("video-bytes"), 0o600); err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	if !serveMediaFile(recorder, httptest.NewRequest(http.MethodGet, "/video.mp4", nil), path) {
		t.Fatal("serveMediaFile returned false")
	}
	if recorder.Code != http.StatusOK || recorder.Body.String() != "video-bytes" {
		t.Fatalf("serveMediaFile response = %d %q", recorder.Code, recorder.Body.String())
	}
	if serveMediaFile(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), filepath.Join(dir, "missing.mp4")) {
		t.Fatal("missing file served")
	}
	if serveMediaFile(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), dir) {
		t.Fatal("directory served as media")
	}
}

func TestTranscodeErrorResponseBranches(t *testing.T) {
	cases := []struct {
		err      error
		status   int
		wantCode int
	}{
		{transcode.ErrUnavailable, http.StatusServiceUnavailable, CodeTranscoderUnavailable},
		{transcode.ErrUnsupportedCodec, http.StatusNotAcceptable, CodeDirectPlayUnsupported},
		{transcode.ErrQuotaExceeded, http.StatusTooManyRequests, CodeTranscodeQuota},
		{transcode.ErrSessionNotFound, http.StatusNotFound, CodeTranscodeNotFound},
		{transcode.ErrInvalidSegment, http.StatusBadRequest, CodeInvalidParam},
		{transcode.ErrInvalidAudioStream, http.StatusBadRequest, CodeInvalidParam},
		{errors.New("unexpected"), http.StatusInternalServerError, CodeTranscodeFailed},
	}
	for _, tc := range cases {
		jellyfinRecorder := httptest.NewRecorder()
		writeJellyfinTranscodeError(jellyfinRecorder, tc.err)
		if jellyfinRecorder.Code != tc.status {
			t.Fatalf("writeJellyfinTranscodeError(%v) = %d, want %d", tc.err, jellyfinRecorder.Code, tc.status)
		}
		nativeRecorder := httptest.NewRecorder()
		respondTranscodeError(nativeRecorder, tc.err)
		var body envelopeBody
		if err := json.Unmarshal(nativeRecorder.Body.Bytes(), &body); err != nil {
			t.Fatalf("respondTranscodeError(%v) body: %v", tc.err, err)
		}
		if nativeRecorder.Code != tc.status || body.Code != tc.wantCode {
			t.Fatalf("respondTranscodeError(%v) = %d/%d, want %d/%d",
				tc.err, nativeRecorder.Code, body.Code, tc.status, tc.wantCode)
		}
	}
}

func TestSubtitleHelpersWithoutTranscoder(t *testing.T) {
	dir := t.TempDir()
	externalPath := filepath.Join(dir, "external.srt")
	if err := os.WriteFile(externalPath, []byte("1\n00:00:00,000 --> 00:00:01,000\nhello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	server := newBareServer(nil, nil, nil, 4)
	stream := model.MediaStream{Index: 1, Type: "Subtitle", IsExternal: true, ExternalPath: externalPath}
	source := model.MediaSource{ID: "source", Path: filepath.Join(dir, "video.mkv"), Streams: []model.MediaStream{stream}}
	recorder := httptest.NewRecorder()
	if err := server.serveSubtitle(recorder, httptest.NewRequest(http.MethodGet, "/subtitle", nil), source, stream, "vtt"); err != nil {
		t.Fatal(err)
	}
	if recorder.Code != http.StatusOK || !strings.HasPrefix(recorder.Body.String(), "WEBVTT") {
		t.Fatalf("external subtitle = %d %q", recorder.Code, recorder.Body.String())
	}
	if err := server.serveSubtitle(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), source, stream, "sup"); !errors.Is(err, transcode.ErrUnsupportedSubtitle) {
		t.Fatalf("wrong external subtitle format = %v", err)
	}
	embedded := model.MediaStream{Index: 2, Type: "Subtitle", Codec: "subrip"}
	if err := server.serveSubtitle(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil), source, embedded, "vtt"); !errors.Is(err, transcode.ErrUnavailable) {
		t.Fatalf("embedded subtitle without transcoder = %v", err)
	}

	playlist := httptest.NewRecorder()
	serveSubtitlePlaylist(playlist, httptest.NewRequest(http.MethodGet, "/?api_key=read-token", nil),
		model.Item{RuntimeTicks: 20_000_000}, "/subtitles/1.vtt")
	if playlist.Code != http.StatusOK || !strings.Contains(playlist.Body.String(), "api_key=read-token") {
		t.Fatalf("subtitle playlist = %d %q", playlist.Code, playlist.Body.String())
	}

	preparedPath := filepath.Join(dir, "prepared.vtt")
	if err := os.WriteFile(preparedPath, []byte("WEBVTT\n\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	prepared := httptest.NewRecorder()
	if err := servePreparedSubtitleFile(prepared, httptest.NewRequest(http.MethodGet, "/", nil),
		preparedPath, "vtt", "text/vtt; charset=utf-8", "private, max-age=1"); err != nil {
		t.Fatal(err)
	}
	if prepared.Code != http.StatusOK || prepared.Header().Get("ETag") == "" ||
		prepared.Header().Get("Content-Type") != "text/vtt; charset=utf-8" {
		t.Fatalf("prepared subtitle = %d %v", prepared.Code, prepared.Header())
	}
}

func TestPlaybackStatusWithoutTranscoder(t *testing.T) {
	server := newBareServer(nil, nil, nil, 4)
	recorder := httptest.NewRecorder()
	server.handlePlaybackStatus(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/playback/status", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("playback status = %d", recorder.Code)
	}
	var body struct {
		Capabilities struct {
			Available bool `json:"available"`
		} `json:"capabilities"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Capabilities.Available {
		t.Fatal("nil transcoder should report unavailable")
	}
}

func TestJellyfinMediaStreamsEmptyAndSubtitleDelivery(t *testing.T) {
	streams, audio, subtitle := jellyfinMediaStreams("item", model.MediaSource{})
	if streams != nil || audio != -1 || subtitle != -1 {
		t.Fatalf("empty streams = %+v %d %d", streams, audio, subtitle)
	}
	source := model.MediaSource{ID: "source", Streams: []model.MediaStream{
		{Index: 0, Type: "Video", Codec: "h264"},
		{Index: 1, Type: "Audio", Codec: "aac", IsDefault: true},
		{Index: 2, Type: "Subtitle", Codec: "srt", IsExternal: true, ExternalPath: "/tmp/sub.srt", IsDefault: true},
		{Index: 3, Type: "Subtitle", Codec: "pgs"},
		{Index: 4, Type: "Subtitle", Codec: "bogus"},
	}}
	streams, audio, subtitle = jellyfinMediaStreams("item", source)
	if audio != 1 || subtitle != 2 || len(streams) != 5 {
		t.Fatalf("stream conversion = %+v %d %d", streams, audio, subtitle)
	}
	if streams[2].DeliveryURL == "" || streams[3].DeliveryURL == "" || streams[4].DeliveryURL != "" {
		t.Fatalf("subtitle delivery URLs = %+v", streams)
	}
}
