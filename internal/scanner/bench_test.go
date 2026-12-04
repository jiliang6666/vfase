package scanner

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"vfast/internal/catalog"
)

func BenchmarkScanUnchangedEmittedSidecars(b *testing.B) {
	for _, target := range []struct {
		name    string
		items   int
		payload int
	}{
		{name: "10k_items_4KiB", items: 10_000, payload: 4 << 10},
		{name: "2k_items_256KiB", items: 2_000, payload: 256 << 10},
	} {
		b.Run(target.name, func(b *testing.B) {
			benchmarkUnchangedScan(b, target.items, target.payload)
		})
	}
}

func benchmarkUnchangedScan(b *testing.B, itemCount, payload int) {
	b.Helper()
	dir := b.TempDir()
	root := filepath.Join(dir, "media")
	store, err := catalog.Open(filepath.Join(dir, "catalog.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = store.Close() })
	if err := store.Migrate(context.Background()); err != nil {
		b.Fatal(err)
	}

	nfoTemplate := strings.Replace(sampleNFO, "<plot>剧情简介</plot>",
		"<plot>"+strings.Repeat("x", payload)+"</plot>", 1)
	for index := 0; index < itemCount; index++ {
		folder := filepath.Join(root, fmt.Sprintf("ITEM-%05d", index))
		if err := os.MkdirAll(folder, 0o755); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, fmt.Sprintf("ITEM-%05d.mkv", index)), []byte("video"), 0o644); err != nil {
			b.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, fmt.Sprintf("ITEM-%05d.nfo", index)), []byte(nfoTemplate), 0o644); err != nil {
			b.Fatal(err)
		}
	}

	scanner := New(store, "nfo", 4, quietLogger())
	scanner.SetEmit([]string{"nfo", "json"})
	started := time.Now()
	if _, err := scanner.ScanLibrary(context.Background(), Library{ID: "lib", Roots: []string{root}}, nil); err != nil {
		b.Fatal(err)
	}
	firstScan := time.Since(started)

	var sidecarBytes int64
	if err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.EqualFold(filepath.Ext(path), ".json") {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		sidecarBytes += info.Size()
		return nil
	}); err != nil {
		b.Fatal(err)
	}
	b.Logf("setup: items=%d nfo_payload=%d first_scan=%s derived_json_bytes=%d", itemCount, payload, firstScan, sidecarBytes)

	runScan := func(b *testing.B) {
		b.Helper()
		for index := 0; index < b.N; index++ {
			result, err := scanner.ScanLibrary(context.Background(), Library{ID: "lib", Roots: []string{root}}, nil)
			if err != nil {
				b.Fatal(err)
			}
			if len(result.ChangedIDs) != 0 {
				b.Fatalf("unchanged scan reported %d changed items", len(result.ChangedIDs))
			}
		}
	}

	b.Run("hash_derived", func(b *testing.B) {
		scanner.SetEmit([]string{"nfo", "json"})
		if result, err := scanner.ScanLibrary(context.Background(), Library{ID: "lib", Roots: []string{root}}, nil); err != nil {
			b.Fatal(err)
		} else if len(result.ChangedIDs) != 0 {
			b.Fatalf("warm scan reported %d changed items", len(result.ChangedIDs))
		}
		b.SetBytes(sidecarBytes)
		b.ReportMetric(float64(sidecarBytes)/(1<<20), "sidecar_MiB")
		b.ReportMetric(float64(itemCount), "items")
		b.ReportAllocs()
		b.ResetTimer()
		runScan(b)
	})

	b.Run("no_derived_hash", func(b *testing.B) {
		scanner.SetEmit([]string{"nfo"})
		if result, err := scanner.ScanLibrary(context.Background(), Library{ID: "lib", Roots: []string{root}}, nil); err != nil {
			b.Fatal(err)
		} else if len(result.ChangedIDs) != 0 {
			b.Fatalf("warm scan reported %d changed items", len(result.ChangedIDs))
		}
		b.ReportMetric(float64(sidecarBytes)/(1<<20), "sidecar_MiB")
		b.ReportMetric(float64(itemCount), "items")
		b.ReportAllocs()
		b.ResetTimer()
		runScan(b)
	})
}
