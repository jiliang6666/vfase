package feature

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"
)

const maxQueryImagePixels = 100_000_000

var (
	// ErrInvalidQueryImage indicates malformed, empty, or unsupported image bytes.
	ErrInvalidQueryImage = errors.New("invalid query image")
	// ErrQueryImageTooLarge indicates image dimensions exceed safe decoding limits.
	ErrQueryImageTooLarge = errors.New("query image dimensions exceed limit")
)

// ExtractImageQuery computes the same 96x96 visual descriptor and 64-bit dHash
// used during video analysis so a still screenshot can query analyzed media
// directly without ML models.
func ExtractImageQuery(data []byte, opts Options) ([]float32, uint64, error) {
	if len(data) == 0 {
		return nil, 0, ErrInvalidQueryImage
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil || cfg.Width <= 0 || cfg.Height <= 0 {
		return nil, 0, ErrInvalidQueryImage
	}
	if int64(cfg.Width)*int64(cfg.Height) > maxQueryImagePixels {
		return nil, 0, ErrQueryImageTooLarge
	}
	decoded, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		return nil, 0, fmt.Errorf("%w: %v", ErrInvalidQueryImage, err)
	}
	bounds := decoded.Bounds()
	if bounds.Dx() <= 0 || bounds.Dy() <= 0 {
		return nil, 0, ErrInvalidQueryImage
	}

	resolved := opts.WithDefaults()
	dst := image.NewRGBA(image.Rect(0, 0, resolved.Width, resolved.Height))
	draw.BiLinear.Scale(dst, dst.Bounds(), decoded, bounds, draw.Over, nil)

	pixels := make([]byte, resolved.Width*resolved.Height*3)
	for y := 0; y < resolved.Height; y++ {
		srcRow := y * dst.Stride
		dstRow := y * resolved.Width * 3
		for x := 0; x < resolved.Width; x++ {
			s := srcRow + x*4
			d := dstRow + x*3
			pixels[d] = dst.Pix[s]
			pixels[d+1] = dst.Pix[s+1]
			pixels[d+2] = dst.Pix[s+2]
		}
	}

	frame := rgbFrame{Width: resolved.Width, Height: resolved.Height, Pixels: pixels}
	vector := frameVector(frame)
	if len(vector) == 0 {
		return nil, 0, ErrInvalidQueryImage
	}
	return vector, perceptualHash(frame), nil
}
