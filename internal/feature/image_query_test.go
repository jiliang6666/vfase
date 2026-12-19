package feature

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"
)

func TestExtractImageQueryDecodesAndMatchesFrameVector(t *testing.T) {
	img := image.NewRGBA(image.Rect(0, 0, 128, 96))
	for y := 0; y < 96; y++ {
		for x := 0; x < 128; x++ {
			c := color.RGBA{R: 20, G: 35, B: 60, A: 255}
			if x >= 12 && x < 54 && y >= 10 && y < 48 {
				c = color.RGBA{R: 235, G: 190, B: 60, A: 255}
			} else if x >= 68 && x < 118 && y >= 42 && y < 88 {
				c = color.RGBA{R: 210, G: 60, B: 110, A: 255}
			} else if x >= 24 && x < 92 && y >= 62 && y < 82 {
				c = color.RGBA{R: 80, G: 215, B: 165, A: 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	var pngBuf, jpgBuf bytes.Buffer
	if err := png.Encode(&pngBuf, img); err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(&jpgBuf, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}

	vecPNG, hashPNG, err := ExtractImageQuery(pngBuf.Bytes(), DefaultOptions())
	if err != nil {
		t.Fatalf("ExtractImageQuery PNG: %v", err)
	}
	vecJPG, hashJPG, err := ExtractImageQuery(jpgBuf.Bytes(), DefaultOptions())
	if err != nil {
		t.Fatalf("ExtractImageQuery JPEG: %v", err)
	}
	if len(vecPNG) == 0 || len(vecPNG) != len(vecJPG) {
		t.Fatalf("unexpected vector lengths: %d vs %d", len(vecPNG), len(vecJPG))
	}
	if dist := hamming64(hashPNG, hashJPG); dist > 4 {
		t.Fatalf("PNG vs JPEG query dHash diverged too far: dist=%d", dist)
	}
}

func TestExtractImageQueryRejectsBadInputs(t *testing.T) {
	if _, _, err := ExtractImageQuery(nil, Options{}); !errors.Is(err, ErrInvalidQueryImage) {
		t.Fatalf("empty err = %v", err)
	}
	if _, _, err := ExtractImageQuery([]byte("not an image"), Options{}); !errors.Is(err, ErrInvalidQueryImage) {
		t.Fatalf("garbage err = %v", err)
	}
}
