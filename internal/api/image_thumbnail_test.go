package api

import (
	"bytes"
	"context"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"vfast/internal/model"
	"vfast/internal/thumbnail"
)

func TestThumbnailNativeAndJellyfinResize(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	item := thumbItem(t, env)
	base := env.server.URL + "/api/v1/items/" + item.ID + "/images/Primary?api_key=read-token"

	resp, raw := thumbRequest(t, base+"&maxWidth=2&maxHeight=2", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("native thumbnail status = %d %s", resp.StatusCode, raw)
	}
	if got := resp.Header.Get("Content-Type"); got != "image/jpeg" {
		t.Fatalf("native thumbnail content type = %q", got)
	}
	decoded, err := jpeg.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("decode native thumbnail: %v", err)
	}
	if got := decoded.Bounds().Size(); got.X != 2 || got.Y != 2 {
		t.Fatalf("native thumbnail size = %v; want 2x2", got)
	}
	resp, raw = thumbRequest(t, base+"&maxWidth=2&maxHeight=0", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("width-only thumbnail status = %d %s", resp.StatusCode, raw)
	}
	decoded, err = jpeg.Decode(bytes.NewReader(raw))
	if err != nil || decoded.Bounds().Dx() != 2 || decoded.Bounds().Dy() != 3 {
		t.Fatalf("width-only thumbnail = %v, %v; want 2x3", decoded, err)
	}
	cached, err := filepath.Glob(filepath.Join(env.srv.cfg.DataDir, "cache", "images", "*", "*.jpg"))
	if err != nil || len(cached) == 0 {
		t.Fatalf("thumbnail cache files = %v, %v", cached, err)
	}
	info, err := os.Stat(cached[0])
	if err != nil {
		t.Fatal(err)
	}
	if info.ModTime().IsZero() {
		t.Fatal("thumbnail cache file has no mtime")
	}

	jellyfinURL := env.server.URL + "/Items/" + item.ID +
		"/Images/Primary?api_key=read-token&maxWidth=2&maxHeight=2"
	resp, raw = thumbRequest(t, jellyfinURL, "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("jellyfin thumbnail status = %d %s", resp.StatusCode, raw)
	}
	decoded, err = jpeg.Decode(bytes.NewReader(raw))
	if err != nil || decoded.Bounds().Dx() != 2 || decoded.Bounds().Dy() != 2 {
		t.Fatalf("jellyfin thumbnail = %v, %v", decoded, err)
	}
}

func TestThumbnailZeroLimitsAndETag(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	item := thumbItem(t, env)
	base := env.server.URL + "/api/v1/items/" + item.ID + "/images/Primary?api_key=read-token"

	originalResp, originalRaw := thumbRequest(t, base, "")
	if originalResp.StatusCode != http.StatusOK {
		t.Fatalf("original image status = %d", originalResp.StatusCode)
	}
	zeroResp, zeroRaw := thumbRequest(t, base+"&maxWidth=0&maxHeight=0", "")
	if zeroResp.StatusCode != http.StatusOK {
		t.Fatalf("zero limits status = %d", zeroResp.StatusCode)
	}
	if zeroResp.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("zero limits content type = %q", zeroResp.Header.Get("Content-Type"))
	}
	if !bytes.Equal(originalRaw, zeroRaw) {
		t.Fatal("zero limits must preserve the original image bytes")
	}
	originalETag := originalResp.Header.Get("ETag")
	if originalETag == "" || zeroResp.Header.Get("ETag") != originalETag {
		t.Fatalf("zero limits ETag = %q; original = %q", zeroResp.Header.Get("ETag"), originalETag)
	}
	emptyResp, emptyRaw := thumbRequest(t, base+"&maxWidth=&maxHeight=", "")
	if emptyResp.StatusCode != http.StatusOK || !bytes.Equal(originalRaw, emptyRaw) {
		t.Fatalf("empty limits = %d, equal=%t", emptyResp.StatusCode, bytes.Equal(originalRaw, emptyRaw))
	}
	img, err := png.Decode(bytes.NewReader(zeroRaw))
	if err != nil {
		t.Fatal(err)
	}
	if got := img.Bounds().Size(); got.X != 4 || got.Y != 5 {
		t.Fatalf("zero limits size = %v; want 4x5", got)
	}

	scaledResp, binary := thumbRequest(t, base+"&maxWidth=2", "")
	if scaledResp.StatusCode != http.StatusOK {
		t.Fatalf("scaled image status = %d %s", scaledResp.StatusCode, binary)
	}
	scaledETag := scaledResp.Header.Get("ETag")
	if scaledETag == "" || scaledETag == originalETag {
		t.Fatalf("scaled ETag = %q; original = %q", scaledETag, originalETag)
	}
	if got := scaledResp.Header.Get("Cache-Control"); got != "public, max-age=86400" {
		t.Fatalf("scaled Cache-Control = %q", got)
	}
	if _, err := jpeg.Decode(bytes.NewReader(binary)); err != nil {
		t.Fatalf("decode scaled image: %v", err)
	}

	notModified, _ := thumbRequest(t, base+"&maxWidth=2", scaledETag)
	if notModified.StatusCode != http.StatusNotModified {
		t.Fatalf("conditional status = %d; want 304", notModified.StatusCode)
	}
	if got := notModified.Header.Get("Cache-Control"); got != "public, max-age=86400" {
		t.Fatalf("304 Cache-Control = %q", got)
	}

	otherResp, _ := thumbRequest(t, base+"&maxWidth=3", "")
	if otherResp.Header.Get("ETag") == scaledETag {
		t.Fatal("different target sizes must have different ETags")
	}
}

func TestThumbnailConditionalSkipsGeneration(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	item := thumbItem(t, env)
	primary := thumbPrimaryImage(t, item)
	etag := thumbnail.DimensionETag(primary.ETag, 2, 2)
	base := env.server.URL + "/api/v1/items/" + item.ID + "/images/Primary?api_key=read-token"

	resp, _ := thumbRequest(t, base+"&maxWidth=2&maxHeight=2", `"`+etag+`"`)
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("conditional status = %d; want 304", resp.StatusCode)
	}
	cached, err := filepath.Glob(filepath.Join(env.srv.cfg.DataDir, "cache", "images", "*", "*.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cached) != 0 {
		t.Fatalf("conditional request generated cache files: %v", cached)
	}

	resp, _ = thumbRequest(t, base+"&maxWidth=2&maxHeight=2", `"other", W/"`+etag+`"`)
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("weak multi-value status = %d; want 304", resp.StatusCode)
	}
	resp, _ = thumbRequest(t, base+"&maxWidth=2&maxHeight=2", "*")
	if resp.StatusCode != http.StatusNotModified {
		t.Fatalf("wildcard status = %d; want 304", resp.StatusCode)
	}
}

func TestThumbnailQueryValidation(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	item := thumbItem(t, env)
	base := env.server.URL + "/api/v1/items/" + item.ID + "/images/Primary?api_key=read-token"
	jellyfinBase := env.server.URL + "/Items/" + item.ID + "/Images/Primary?api_key=read-token"

	tests := []struct {
		name string
		url  string
		code int
	}{
		{"native width syntax", base + "&maxWidth=bad", CodeInvalidParam},
		{"native height syntax", base + "&maxHeight=1.5", CodeInvalidParam},
		{"native negative width", base + "&maxWidth=-1", CodeOutOfRange},
		{"native large height", base + "&maxHeight=8193", CodeOutOfRange},
		{"native large width", base + "&maxWidth=8193", CodeOutOfRange},
		{"native integer overflow", base + "&maxWidth=999999999999999999999", CodeOutOfRange},
		{"jellyfin syntax", jellyfinBase + "&maxHeight=x", CodeInvalidParam},
		{"jellyfin range", jellyfinBase + "&maxWidth=-1", CodeOutOfRange},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			resp, body := doRequest(t, http.MethodGet, test.url, "", "")
			if resp.StatusCode != http.StatusBadRequest || body.Code != test.code {
				t.Fatalf("status/code = %d/%d; want 400/%d", resp.StatusCode, body.Code, test.code)
			}
		})
	}
}

func TestThumbnailParseDimension(t *testing.T) {
	tests := []struct {
		raw  string
		want int
		code int
	}{
		{"", 0, 0},
		{"0", 0, 0},
		{"1", 1, 0},
		{"8192", 8192, 0},
		{"bad", 0, CodeInvalidParam},
		{"1.5", 0, CodeInvalidParam},
		{"-1", 0, CodeOutOfRange},
		{"8193", 0, CodeOutOfRange},
		{"999999999999999999999", 0, CodeOutOfRange},
	}
	for _, test := range tests {
		got, code := parseImageDimension(test.raw)
		if got != test.want || code != test.code {
			t.Fatalf("parseImageDimension(%q) = %d/%d; want %d/%d",
				test.raw, got, code, test.want, test.code)
		}
	}
}

func TestThumbnailCorruptImageFallsBack(t *testing.T) {
	env := newTestEnv(t)
	env.scan(t)
	item := thumbItem(t, env)
	corruptPath := filepath.Join(env.root, "corrupt.png")
	corrupt := []byte("not a decodable image")
	if err := os.WriteFile(corruptPath, corrupt, 0o644); err != nil {
		t.Fatal(err)
	}
	primary := thumbPrimaryImage(t, item)
	if _, err := env.store.DB().Exec(
		`UPDATE images SET path=?, etag=?, mtime_ns=?, size_bytes=? WHERE item_id=? AND image_type=? AND idx=?`,
		corruptPath, "corrupt-etag", 1, len(corrupt), item.ID, primary.Type, primary.Index,
	); err != nil {
		t.Fatal(err)
	}
	if err := env.srv.ReloadIndex(context.Background()); err != nil {
		t.Fatal(err)
	}

	base := env.server.URL + "/api/v1/items/" + item.ID + "/images/Primary?api_key=read-token"
	resp, raw := thumbRequest(t, base+"&maxWidth=2&maxHeight=2", "")
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("corrupt image status = %d %s", resp.StatusCode, raw)
	}
	if resp.Header.Get("Content-Type") != "image/png" {
		t.Fatalf("corrupt fallback content type = %q", resp.Header.Get("Content-Type"))
	}
	if !bytes.Equal(raw, corrupt) {
		t.Fatal("corrupt image should fall back to original bytes")
	}
	if resp.Header.Get("ETag") == "" {
		t.Fatal("corrupt fallback is missing an ETag")
	}
}

func thumbItem(t *testing.T, env *testEnv) model.Item {
	t.Helper()
	snapshot, err := env.store.LoadSnapshot(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Items) == 0 || len(snapshot.Items[0].Images) == 0 {
		t.Fatal("test item has no images")
	}
	return snapshot.Items[0]
}

func thumbPrimaryImage(t *testing.T, item model.Item) model.Image {
	t.Helper()
	for _, image := range item.Images {
		if strings.EqualFold(image.Type, model.ImagePrimary) {
			return image
		}
	}
	t.Fatal("test item has no primary image")
	return model.Image{}
}

func thumbRequest(t *testing.T, url, ifNoneMatch string) (*http.Response, []byte) {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	if ifNoneMatch != "" {
		req.Header.Set("If-None-Match", ifNoneMatch)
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
