package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"vfast/internal/model"
	"vfast/internal/transcode"
	"vfast/internal/userstore"
)

func TestNativeImageConfigMIME(t *testing.T) {
	cases := map[string]string{
		"jpeg": "image/jpeg",
		"JPEG": "image/jpeg",
		"png":  "image/png",
		"gif":  "image/gif",
		"webp": "",
		"jpg":  "",
		"":     "",
	}
	for input, want := range cases {
		if got := nativeImageConfigMIME(input); got != want {
			t.Fatalf("nativeImageConfigMIME(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestSubtitleErrorCodeMapping(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want int
	}{
		{"ok", nil, CodeOK},
		{"missing", os.ErrNotExist, CodeSubtitleNotFound},
		{"unsupported", transcode.ErrUnsupportedSubtitle, CodeSubtitleNotFound},
		{"wrapped unsupported", errors.Join(errors.New("convert"), transcode.ErrUnsupportedSubtitle), CodeSubtitleNotFound},
		{"unavailable", transcode.ErrUnavailable, CodeTranscoderUnavailable},
		{"quota", transcode.ErrQuotaExceeded, CodeTranscodeQuota},
		{"other", errors.New("boom"), CodeSubtitleFailed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := subtitleErrorCode(tc.err); got != tc.want {
				t.Fatalf("subtitleErrorCode(%v) = %d, want %d", tc.err, got, tc.want)
			}
		})
	}
}

func TestNativeJSONReadErrorCode(t *testing.T) {
	if got := nativeJSONReadErrorCode(&http.MaxBytesError{Limit: 4}); got != CodeBodyTooLarge {
		t.Fatalf("max bytes code = %d", got)
	}
	if got := nativeJSONReadErrorCode(errors.New("syntax")); got != CodeInvalidBody {
		t.Fatalf("syntax code = %d", got)
	}
}

func TestDecodePlaybackReport(t *testing.T) {
	s := &Server{}
	req := httptest.NewRequest(http.MethodPost, "/", nil)
	rec := httptest.NewRecorder()
	body, ok := s.decodePlaybackReport(rec, req)
	if !ok || body.ItemID != "" || rec.Code != http.StatusOK {
		t.Fatalf("empty playback report = %+v, ok=%v, status=%d", body, ok, rec.Code)
	}

	req = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(
		`{"ItemId":"item-1","PlaySessionId":"session-1","PositionTicks":123,"IsPaused":true}`))
	rec = httptest.NewRecorder()
	body, ok = s.decodePlaybackReport(rec, req)
	if !ok || body.ItemID != "item-1" || body.PlaySessionID != "session-1" ||
		body.PositionTicks == nil || *body.PositionTicks != 123 || body.IsPaused == nil || !*body.IsPaused {
		t.Fatalf("valid playback report = %+v, ok=%v", body, ok)
	}

	req = httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{"))
	rec = httptest.NewRecorder()
	if _, ok = s.decodePlaybackReport(rec, req); ok || rec.Code != http.StatusBadRequest {
		t.Fatalf("invalid playback report ok=%v, status=%d", ok, rec.Code)
	}
}

func TestJellyfinUserDataMap(t *testing.T) {
	s := &Server{}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if values, err := s.jellyfinUserDataMap(req, ""); err != nil || values != nil {
		t.Fatalf("empty user map = %+v, %v", values, err)
	}
	if values, err := s.jellyfinUserDataMap(req, "user"); err != nil || values != nil {
		t.Fatalf("missing store user map = %+v, %v", values, err)
	}

	env := newTestEnv(t)
	if err := env.srv.users.PutUserData(context.Background(), model.UserData{
		UserID: userstore.DefaultUserID, ItemID: "item-1", PlaybackPositionTicks: 55,
	}); err != nil {
		t.Fatal(err)
	}
	values, err := env.srv.jellyfinUserDataMap(req, userstore.DefaultUserID)
	if err != nil {
		t.Fatal(err)
	}
	if values["item-1"].PlaybackPositionTicks != 55 {
		t.Fatalf("user data map = %+v", values)
	}
	if err := env.srv.users.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := env.srv.jellyfinUserDataMap(req, userstore.DefaultUserID); err == nil {
		t.Fatal("user data map on closed store should fail")
	}
}

func TestCompareRating(t *testing.T) {
	value := func(f float64) *float64 { return &f }
	cases := []struct {
		name        string
		left, right *float64
		want        int
	}{
		{"both nil", nil, nil, 0},
		{"left nil", nil, value(0), -1},
		{"right nil", value(0), nil, 1},
		{"less", value(1), value(2), -1},
		{"greater", value(2), value(1), 1},
		{"equal", value(1), value(1), 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := compareRating(tc.left, tc.right); got != tc.want {
				t.Fatalf("compareRating = %d, want %d", got, tc.want)
			}
		})
	}
}
