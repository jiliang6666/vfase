package transcode

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vfast/internal/model"
	"vfast/internal/settings"
)

func TestSessionAudioSelectionReplacesOnlyMatchingGeneration(t *testing.T) {
	policy := settings.DefaultPlayback()
	policy.MaxRemux = 1
	manager := &Manager{
		workDir:  t.TempDir(),
		sessions: make(map[string]*Session),
		caps:     Capabilities{Available: true},
		policy:   policy,
	}
	t.Cleanup(manager.StopAll)
	source := model.MediaSource{ID: "media", Path: "movie.mkv", Streams: []model.MediaStream{
		{Index: 0, Type: "Video", Codec: "h264"},
		{Index: 1, Type: "Audio", Codec: "aac"},
		{Index: 2, Type: "Subtitle", Codec: "ass"},
		{Index: 3, Type: "Audio", Codec: "ac3", IsDefault: true},
	}}
	req := StreamRequest{PlaySessionID: "player.one", AudioStreamIndex: -1, AllowVideoStreamCopy: true, AllowAudioStreamCopy: true}
	first, err := manager.EnsureSession("item", source, 0, req)
	if err != nil || first.AudioStreamIdx != 3 {
		t.Fatalf("default session = %v, %v", first, err)
	}
	req.AudioStreamIndex = 3
	if same, err := manager.EnsureSession("item", source, 0, req); err != nil || same != first {
		t.Fatalf("explicit default did not reuse the session: %v, %v", same, err)
	}
	for _, index := range []int{-2, 0, 2, 9} {
		req.AudioStreamIndex = index
		if _, err := manager.EnsureSession("item", source, 0, req); !errors.Is(err, ErrInvalidAudioStream) {
			t.Fatalf("invalid index %d returned %v", index, err)
		}
		decision := Negotiate(source, NegotiateRequest{EnableDirectPlay: true, AudioStreamIndex: index}, manager.caps, policy)
		if decision.SupportsDirectPlay || decision.SupportsTranscoding || decision.Reason != "invalid_audio_stream" {
			t.Fatalf("invalid index %d negotiated %+v", index, decision)
		}
	}
	if session, found := manager.GetHLSSession(first.HLSID()); !found || session != first {
		t.Fatal("invalid request replaced the good generation")
	}
	stalePath := filepath.Join(first.Dir, "seg_00000.ts")
	if err := os.WriteFile(stalePath, []byte("default audio"), 0o600); err != nil {
		t.Fatal(err)
	}
	req.AudioStreamIndex = 1
	workDir := manager.workDir
	manager.workDir = stalePath
	if _, err := manager.EnsureSession("item", source, 0, req); err == nil {
		t.Fatal("session directory creation unexpectedly succeeded")
	}
	manager.workDir = workDir
	if session, found := manager.GetHLSSession(first.HLSID()); !found || session != first {
		t.Fatal("failed replacement discarded the existing generation")
	}
	req.AudioStreamIndex = 1
	second, err := manager.EnsureSession("item", source, 0, req)
	if err != nil || second.AudioStreamIdx != 1 || second.HLSID() == first.HLSID() || second.Dir == first.Dir {
		t.Fatalf("alternate generation = %v, %v", second, err)
	}
	if got := MasterPlaylist("main.m3u8", nil, first); !strings.Contains(got, "ac-3") {
		t.Fatalf("master did not advertise the selected codec: %s", got)
	}
	if _, err := first.SegmentFile(t.Context(), "seg_00000.ts"); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("retired session segment returned %v", err)
	}
	if _, err := first.MediaPlaylist(t.Context()); !errors.Is(err, ErrSessionNotFound) {
		t.Fatalf("retired session playlist returned %v", err)
	}
	for _, id := range []string{first.HLSID(), "player.one", "player.one.wrong"} {
		if _, found := manager.GetHLSSession(id); found {
			t.Fatalf("old or invalid generation %q resolved", id)
		}
	}
	req.AudioStreamIndex = -1
	third, err := manager.EnsureSession("item", source, 0, req)
	if err != nil || third.AudioStreamIdx != 3 || third.HLSID() == first.HLSID() || third.Dir == first.Dir {
		t.Fatalf("switch back reused old generation: %v, %v", third, err)
	}
	if _, err := os.Stat(stalePath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("old audio segment still exists: %v", err)
	}
}
