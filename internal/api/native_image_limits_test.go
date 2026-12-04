package api

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"vfast/internal/model"
)

func TestNativeImageUploadValidatesConfigBeforeDecode(t *testing.T) {
	env := newNativeTestEnv(t)
	item := env.addItem(t, model.Item{ID: "image-config"})
	url := env.server.URL + "/api/v1/items/" + item.ID + "/images/Primary"

	normal := testPNG(t, 4, 3)
	nativeExpectCode(t, http.MethodPost, url, "image/jpeg", normal, CodeUnsupportedMedia)

	huge := pngWithDeclaredSize(t, 20_000, 20_000)
	nativeExpectCode(t, http.MethodPost, url, "image/png", huge, CodeInvalidParam)
	if _, err := os.Stat(filepath.Join(item.Folder, "poster.png")); !os.IsNotExist(err) {
		t.Fatalf("oversized image was written: %v", err)
	}

	nativeExpectCode(t, http.MethodPost, url, "image/png", normal, CodeOK)
}

func testPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, img); err != nil {
		t.Fatal(err)
	}
	return encoded.Bytes()
}

func pngWithDeclaredSize(t *testing.T, width, height int) []byte {
	t.Helper()
	data := testPNG(t, 1, 1)
	ihdr := bytes.Index(data, []byte("IHDR"))
	if ihdr < 0 || ihdr+21 > len(data) {
		t.Fatal("encoded PNG has no IHDR chunk")
	}
	binary.BigEndian.PutUint32(data[ihdr+4:ihdr+8], uint32(width))
	binary.BigEndian.PutUint32(data[ihdr+8:ihdr+12], uint32(height))
	binary.BigEndian.PutUint32(data[ihdr+17:ihdr+21], crc32.ChecksumIEEE(data[ihdr:ihdr+17]))
	return data
}
