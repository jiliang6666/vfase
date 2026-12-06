package api

import (
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"
	"time"

	"vfast/internal/config"
	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/thumbnail"
)

func TestImageHTTPPerformanceProbe(t *testing.T) {
	if os.Getenv("VFAST_PERF_PROBE") == "" {
		t.Skip("set VFAST_PERF_PROBE=1 to run the image latency probe")
	}
	root := t.TempDir()
	source := filepath.Join(root, "poster.jpg")
	writePerfJPEG(t, source, 4000, 6000)
	largeSource := filepath.Join(root, "poster-8k.jpg")
	writePerfJPEG(t, largeSource, 6000, 9000)
	items := perfImageItems(320, source)
	largeItems := perfImageItemsWithSize(56, largeSource, 6000, 9000)
	items = append(items, largeItems...)
	server := newBareServer(nil, nil, index.Build(items, nil), 1)
	server.cfg = config.Config{Tokens: config.Tokens{Read: "read-token", Admin: "admin-token"}}
	server.librarySettings.Store(&librarySettings{effective: []config.Library{{
		ID: "lib", Name: "Library", Roots: []string{root},
	}}})
	server.thumbnails = thumbnail.New(filepath.Join(root, "thumbs"), 128)
	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(httpServer.Close)

	sequential := measureImageSamples(t, httpServer.URL, items[:30], 1, imageProbeCold)
	warm := measureImageSamples(t, httpServer.URL, items[:30], 1, imageProbeWarm)
	conditional := measureImageSamples(t, httpServer.URL, items[:30], 1, imageProbeConditional)
	original := measureImageSamples(t, httpServer.URL, items[:30], 1, imageProbeOriginal)
	large := measureImageSamples(t, httpServer.URL, largeItems[:20], 1, imageProbeCold)
	largeGrid := measureImageSamples(t, httpServer.URL, largeItems[20:], 12, imageProbeCold)
	grid12 := measureImageSamples(t, httpServer.URL, items[30:66], 12, imageProbeCold)
	grid24 := measureImageSamples(t, httpServer.URL, items[66:138], 24, imageProbeCold)
	grid48 := measureImageSamples(t, httpServer.URL, items[138:282], 48, imageProbeCold)
	logImageSamples(t, "single_cold_24mp", sequential)
	logImageSamples(t, "single_warm_24mp", warm)
	logImageSamples(t, "single_conditional_304_24mp", conditional)
	logImageSamples(t, "single_original_24mp", original)
	logImageSamples(t, "single_cold_54mp", large)
	logImageSamples(t, "grid12_cold_54mp", largeGrid)
	logImageSamples(t, "grid12_cold_24mp", grid12)
	logImageSamples(t, "grid24_cold_24mp", grid24)
	logImageSamples(t, "grid48_cold_24mp", grid48)
}

func perfImageItems(count int, source string) []model.Item {
	return perfImageItemsWithSize(count, source, 4000, 6000)
}

func perfImageItemsWithSize(count int, source string, width, height int) []model.Item {
	items := make([]model.Item, 0, count)
	for index := 0; index < count; index++ {
		id := fmt.Sprintf("perf-image-%dx%d-%03d", width, height, index)
		items = append(items, model.Item{
			ID: id, Name: id, Type: model.TypeMovie, LibraryID: "lib",
			Path: source, Folder: filepath.Dir(source),
			Images: []model.Image{{
				ItemID: id, Type: model.ImagePrimary, Path: source,
				SizeBytes: 1, MtimeNS: 1, Width: width, Height: height,
				ETag: id + "-poster",
			}},
		})
	}
	return items
}

type imageProbeMode int

const (
	imageProbeCold imageProbeMode = iota
	imageProbeWarm
	imageProbeConditional
	imageProbeOriginal
)

func measureImageSamples(t *testing.T, base string, items []model.Item, concurrency int, mode imageProbeMode) []time.Duration {
	t.Helper()
	started := time.Now()
	latencies := make([]time.Duration, len(items))
	client := &http.Client{Transport: &http.Transport{
		MaxIdleConns:        concurrency,
		MaxIdleConnsPerHost: concurrency,
		MaxConnsPerHost:     concurrency,
	}}
	queue := make(chan int)
	var workers sync.WaitGroup
	for worker := 0; worker < concurrency; worker++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for index := range queue {
				item := items[index]
				target := base + "/api/v1/items/" + item.ID + "/images/Primary?api_key=read-token"
				if mode != imageProbeOriginal {
					target += "&maxWidth=480&maxHeight=720"
				}
				request, err := http.NewRequest(http.MethodGet, target, nil)
				if err != nil {
					t.Errorf("build %s: %v", target, err)
					continue
				}
				if mode == imageProbeConditional {
					etag := thumbnail.DimensionETag(item.Images[0].ETag, 480, 720)
					request.Header.Set("If-None-Match", `"`+etag+`"`)
				}
				requestStarted := time.Now()
				response, err := client.Do(request)
				if err != nil {
					t.Errorf("GET %s: %v", target, err)
					continue
				}
				raw, err := io.ReadAll(response.Body)
				response.Body.Close()
				latencies[index] = time.Since(requestStarted)
				if err != nil {
					t.Errorf("read %s: %v", target, err)
					continue
				}
				wantStatus := http.StatusOK
				if mode == imageProbeConditional {
					wantStatus = http.StatusNotModified
				}
				if response.StatusCode != wantStatus || (mode != imageProbeConditional && len(raw) == 0) {
					t.Errorf("GET %s = %d, %d bytes", target, response.StatusCode, len(raw))
				}
			}
		}()
	}
	for index := range items {
		queue <- index
	}
	close(queue)
	workers.Wait()
	t.Logf("wave elapsed=%s requests=%d concurrency=%d mode=%d", time.Since(started), len(items), concurrency, mode)
	return latencies
}

func logImageSamples(t *testing.T, name string, latencies []time.Duration) {
	t.Helper()
	sorted := append([]time.Duration(nil), latencies...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	if len(sorted) == 0 {
		t.Logf("%s samples=0", name)
		return
	}
	p95 := sorted[min(len(sorted)-1, int(float64(len(sorted))*0.95))]
	maximum := sorted[len(sorted)-1]
	t.Logf("%s samples=%d p50=%s p95=%s max=%s", name, len(sorted),
		sorted[len(sorted)/2], p95, maximum)
	if maximum >= time.Second {
		t.Errorf("%s: at least one image response exceeded the sub-second target (max %s)", name, maximum)
	}
}

func writePerfJPEG(t *testing.T, path string, width, height int) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			block := uint8((x/64 + y/64) % 32)
			img.SetRGBA(x, y, color.RGBA{
				R: uint8(x*255/(width-1)) ^ block,
				G: uint8(y*255/(height-1)) ^ (block << 1),
				B: uint8((x+y)*127/(width+height-2)) ^ (block << 2),
				A: 255,
			})
		}
	}
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := jpeg.Encode(file, img, &jpeg.Options{Quality: 90}); err != nil {
		file.Close()
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
}
