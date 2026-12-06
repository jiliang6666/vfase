package thumbnail

import (
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"

	"github.com/bradfitz/resizejpeg"
)

func BenchmarkCacheGet(b *testing.B) {
	for _, size := range []struct {
		name      string
		width     int
		height    int
		maxWidth  int
		maxHeight int
	}{
		{name: "poster_13mp", width: 3000, height: 4500, maxWidth: 480, maxHeight: 720},
		{name: "poster_24mp", width: 4000, height: 6000, maxWidth: 480, maxHeight: 720},
		{name: "backdrop_33mp", width: 7680, height: 4320, maxWidth: 960, maxHeight: 540},
	} {
		b.Run(size.name, func(b *testing.B) {
			root := b.TempDir()
			source := filepath.Join(root, "source.jpg")
			writeBenchJPEG(b, source, size.width, size.height)

			b.Run("cold", func(b *testing.B) {
				cache := New(filepath.Join(root, "cold-cache"), 16)
				b.ReportAllocs()
				b.ResetTimer()
				for index := 0; index < b.N; index++ {
					request := benchThumbnailRequest(
						fmt.Sprintf("cold-%d", index), source, size.maxWidth, size.maxHeight)
					if _, err := cache.Get(request); err != nil {
						b.Fatal(err)
					}
				}
			})

			b.Run("warm", func(b *testing.B) {
				cache := New(filepath.Join(root, "warm-cache"), 16)
				request := benchThumbnailRequest("warm", source, size.maxWidth, size.maxHeight)
				if _, err := cache.Get(request); err != nil {
					b.Fatal(err)
				}
				b.ReportAllocs()
				b.ResetTimer()
				for index := 0; index < b.N; index++ {
					if _, err := cache.Get(request); err != nil {
						b.Fatal(err)
					}
				}
			})
		})
	}
}

func BenchmarkResizeJPEG(b *testing.B) {
	root := b.TempDir()
	sourcePath := filepath.Join(root, "source.jpg")
	writeBenchJPEG(b, sourcePath, 4000, 6000)
	for _, options := range []struct {
		name     string
		filter   resizejpeg.Filter
		headroom int
		workers  int
	}{
		{name: "lanczos_h4_w1", filter: resizejpeg.Lanczos3, headroom: 4, workers: 1},
		{name: "lanczos_h2_w1", filter: resizejpeg.Lanczos3, headroom: 2, workers: 1},
		{name: "catmull_h4_w1", filter: resizejpeg.CatmullRom, headroom: 4, workers: 1},
		{name: "catmull_h2_w1", filter: resizejpeg.CatmullRom, headroom: 2, workers: 1},
		{name: "catmull_h2_w2", filter: resizejpeg.CatmullRom, headroom: 2, workers: 2},
		{name: "catmull_h2_w4", filter: resizejpeg.CatmullRom, headroom: 2, workers: 4},
		{name: "bilinear_h2_w1", filter: resizejpeg.Bilinear, headroom: 2, workers: 1},
	} {
		b.Run(options.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for index := 0; index < b.N; index++ {
				file, err := os.Open(sourcePath)
				if err != nil {
					b.Fatal(err)
				}
				scaled, err := resizejpeg.DecodeThumbnail(file, 480, 720, &resizejpeg.ResizeOptions{
					Filter: options.filter, ThumbnailHeadroom: options.headroom,
					Workers: options.workers, AllowFullDecode: true,
				})
				file.Close()
				if err != nil {
					b.Fatal(err)
				}
				var buffer writeCounter
				if err := jpeg.Encode(&buffer, scaled, &jpeg.Options{Quality: jpegQuality}); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

type writeCounter struct {
	bytes int
}

func (w *writeCounter) Write(data []byte) (int, error) {
	w.bytes += len(data)
	return len(data), nil
}

func benchThumbnailRequest(id, path string, maxWidth, maxHeight int) Request {
	return Request{
		ItemID: id, Type: "primary", SourcePath: path, SourceETag: "bench-etag-" + id,
		SourceMTimeNS: 1, SourceSizeBytes: 1, MaxWidth: maxWidth, MaxHeight: maxHeight,
	}
}

func writeBenchJPEG(b *testing.B, path string, width, height int) {
	b.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			block := uint8((x/64 + y/64) % 32)
			img.SetRGBA(x, y, color.RGBA{
				R: uint8(x*255/max(width-1, 1)) ^ block,
				G: uint8(y*255/max(height-1, 1)) ^ (block << 1),
				B: uint8((x+y)*127/max(width+height-2, 1)) ^ (block << 2),
				A: 255,
			})
		}
	}
	file, err := os.Create(path)
	if err != nil {
		b.Fatal(err)
	}
	if err := jpeg.Encode(file, img, &jpeg.Options{Quality: 90}); err != nil {
		file.Close()
		b.Fatal(err)
	}
	if err := file.Close(); err != nil {
		b.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		b.Fatal(err)
	}
	b.Logf("source=%dx%d file=%d bytes", width, height, info.Size())
}
