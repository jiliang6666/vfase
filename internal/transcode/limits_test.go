package transcode

import "testing"

func TestWithinDimensions(t *testing.T) {
	cases := []struct {
		name                string
		width, height       int
		maxWidth, maxHeight int
		want                bool
	}{
		{"unlimited", 3840, 2160, 0, 0, true},
		{"unknown source", 0, 0, 1920, 1080, true},
		{"width over", 3840, 2160, 1920, 0, false},
		{"height over", 3840, 2160, 0, 1080, false},
		{"within", 1280, 720, 1920, 1080, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := withinDimensions(tc.width, tc.height, tc.maxWidth, tc.maxHeight); got != tc.want {
				t.Fatalf("withinDimensions = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestWithinBitrate(t *testing.T) {
	cases := []struct {
		name       string
		bitrate    int64
		maxBitrate int64
		want       bool
	}{
		{"unlimited", 8_000_000, 0, true},
		{"unknown source", 0, 4_000_000, true},
		{"within", 4_000_000, 4_000_000, true},
		{"over", 5_000_000, 4_000_000, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := withinBitrate(tc.bitrate, tc.maxBitrate); got != tc.want {
				t.Fatalf("withinBitrate = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestEffectiveOutputSize(t *testing.T) {
	cases := []struct {
		name                  string
		width, height         int
		maxWidth, maxHeight   int
		wantWidth, wantHeight int
	}{
		{"unknown with limits", 0, 0, 1280, 720, 1280, 720},
		{"unknown default", 0, 0, 0, 0, 1920, 1080},
		{"scale width", 3840, 2160, 1920, 0, 1920, 1080},
		{"scale height", 3840, 2160, 0, 1080, 1920, 1080},
		{"scale both", 1000, 500, 2000, 250, 500, 250},
		{"unchanged", 1280, 720, 1920, 1080, 1280, 720},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			width, height := effectiveOutputSize(tc.width, tc.height, tc.maxWidth, tc.maxHeight)
			if width != tc.wantWidth || height != tc.wantHeight {
				t.Fatalf("effectiveOutputSize = %dx%d, want %dx%d", width, height, tc.wantWidth, tc.wantHeight)
			}
		})
	}
}
