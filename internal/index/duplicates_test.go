package index

import (
	"testing"

	"vfast/internal/feature"
	"vfast/internal/model"
)

func TestFindDuplicatesMetadataAndVisual(t *testing.T) {
	items := []model.Item{
		{
			ID:             "a1",
			LibraryID:      "lib1",
			Type:           model.TypeMovie,
			Name:           "SSIS-123 First Copy",
			Path:           "/media/a/SSIS-123.mp4",
			SizeBytes:      2_000_000_000,
			RuntimeTicks:   7200 * 10_000_000,
			ProductionYear: 2024,
			Overview:       "complete overview",
			Fingerprint:    "fp-a1",
			Sources: []model.MediaSource{{
				ID: "s1", Size: 2_000_000_000, Path: "/media/a/SSIS-123.mp4",
				Streams: []model.MediaStream{{Type: "Video", Width: 1920, Height: 1080}},
			}},
		},
		{
			ID:             "a2",
			LibraryID:      "lib1",
			Type:           model.TypeMovie,
			Name:           "SSIS123 Low Res",
			Path:           "/media/b/ssis123.mkv",
			SizeBytes:      800_000_000,
			RuntimeTicks:   7200 * 10_000_000,
			ProductionYear: 2024,
			Fingerprint:    "fp-a2",
			Sources: []model.MediaSource{{
				ID: "s2", Size: 800_000_000, Path: "/media/b/ssis123.mkv",
				Streams: []model.MediaStream{{Type: "Video", Width: 1280, Height: 720}},
			}},
		},
		{
			ID:           "v1",
			LibraryID:    "lib2",
			Type:         model.TypeMovie,
			Name:         "Untitled Visual One",
			Path:         "/media/c/one.mp4",
			SizeBytes:    1_500_000_000,
			RuntimeTicks: 3600 * 10_000_000,
			Fingerprint:  "fp-v1",
		},
		{
			ID:           "v2",
			LibraryID:    "lib2",
			Type:         model.TypeMovie,
			Name:         "Different Name Same Video",
			Path:         "/media/d/two.mp4",
			SizeBytes:    1_000_000_000,
			RuntimeTicks: 3600 * 10_000_000,
			Fingerprint:  "fp-v2",
		},
		{
			ID:        "unique",
			LibraryID: "lib1",
			Type:      model.TypeMovie,
			Name:      "Completely Unique Film",
			Path:      "/media/e/unique.mp4",
			SizeBytes: 500_000_000,
		},
	}

	features := []feature.Feature{
		{
			ItemID: "a1", Fingerprint: "fp-a1", Version: feature.Version, Status: "ok",
			Visual: []float32{1, 0, 0, 0}, FramePHash: []uint64{0x0f0f0f0f0f0f0f0f, 0x1111111111111111},
		},
		{
			ItemID: "a2", Fingerprint: "fp-a2", Version: feature.Version, Status: "ok",
			Visual: []float32{0.99, 0.01, 0, 0}, FramePHash: []uint64{0x0f0f0f0f0f0f0f0e, 0x1111111111111110},
		},
		{
			ItemID: "v1", Fingerprint: "fp-v1", Version: feature.Version, Status: "ok",
			Visual: []float32{0, 1, 0, 0}, FramePHash: []uint64{0xaaaaaaaaaaaaaaaa, 0x5555555555555555},
		},
		{
			ItemID: "v2", Fingerprint: "fp-v2", Version: feature.Version, Status: "ok",
			Visual: []float32{0, 0.99, 0.01, 0}, FramePHash: []uint64{0xaaaaaaaaaaaaaaab, 0x5555555555555554},
		},
	}

	ix := BuildWithFeatures(items, nil, features)
	report := ix.FindDuplicates(DuplicateOptions{})
	if report.TotalGroups != 2 || report.TotalDuplicateItems != 4 {
		t.Fatalf("unexpected report totals: %+v", report)
	}
	if report.ReclaimableBytes != 1_800_000_000 {
		t.Fatalf("reclaimable = %d, want 1800000000", report.ReclaimableBytes)
	}

	// Sorted by reclaimable bytes desc -> v1/v2 (1.0GB) then a1/a2 (0.8GB).
	if report.Groups[0].RecommendedKeepID != "v1" || report.Groups[0].Reason != "visual_similar" {
		t.Fatalf("group[0] = %+v", report.Groups[0])
	}
	if report.Groups[1].RecommendedKeepID != "a1" || report.Groups[1].Reason != "same_code_and_visual" {
		t.Fatalf("group[1] = %+v", report.Groups[1])
	}
	if !report.Groups[1].Items[0].RecommendedKeep || report.Groups[1].Items[1].RecommendedKeep {
		t.Fatalf("recommended keep flags wrong: %+v", report.Groups[1].Items)
	}

	// Mode = metadata should only return a1/a2.
	metaReport := ix.FindDuplicates(DuplicateOptions{Mode: "metadata"})
	if metaReport.TotalGroups != 1 || metaReport.Groups[0].Reason != "same_code" {
		t.Fatalf("metadata mode = %+v", metaReport)
	}

	// Library filter.
	libReport := ix.FindDuplicates(DuplicateOptions{LibraryIDs: []string{"lib2"}})
	if libReport.TotalGroups != 1 || libReport.Groups[0].RecommendedKeepID != "v1" {
		t.Fatalf("library filter = %+v", libReport)
	}

	// Empty index returns empty slice.
	empty := Build(nil, nil).FindDuplicates(DuplicateOptions{})
	if empty.TotalGroups != 0 || empty.Groups == nil {
		t.Fatalf("empty report = %+v", empty)
	}
}

func TestExtractProductCode(t *testing.T) {
	cases := map[string]string{
		"SSIS-123 Title":    "SSIS-123",
		"ssis00123.mp4":     "SSIS-123",
		"FC2-PPV-1234567":   "FC2-PPV-1234567",
		"1080p x264":        "",
		"Plain Movie Title": "",
		"ABP_042-C.mkv":     "ABP-042",
	}
	for in, want := range cases {
		if got := extractProductCode(in); got != want {
			t.Errorf("extractProductCode(%q) = %q, want %q", in, got, want)
		}
	}
	if itoa(0) != "0" || itoa(-42) != "-42" || itoa(2025) != "2025" {
		t.Fatalf("itoa failed")
	}
}

func TestFindDuplicatesVisualWithoutHashAndProviderIDs(t *testing.T) {
	items := []model.Item{
		{
			ID: "tv-series", LibraryID: "lib1", Type: model.TypeSeries, Name: "Show", Path: "/media/show",
		},
		{
			ID: "p1", LibraryID: "lib1", Type: model.TypeMovie, Name: "Shared Title", ProductionYear: 2022,
			Path: "/media/p1.mp4", SizeBytes: 1000, RuntimeTicks: 100 * 10_000_000,
			ProviderIDs: map[string]string{"imdb": "tt1234567"}, Fingerprint: "fp1",
		},
		{
			ID: "p2", LibraryID: "lib1", Type: model.TypeMovie, Name: "Shared Title", ProductionYear: 2022,
			Path: "/media/p2.mp4", SizeBytes: 1000, RuntimeTicks: 100 * 10_000_000,
			ProviderIDs: map[string]string{"imdb": "tt1234567"}, Fingerprint: "fp2", Overview: "has overview",
		},
		{
			ID: "vh1", LibraryID: "lib1", Type: model.TypeMovie, Name: "Alpha", Path: "/media/vh1.mp4",
			SizeBytes: 500, RuntimeTicks: 1000 * 10_000_000, Fingerprint: "fp-vh1",
		},
		{
			ID: "vh2", LibraryID: "lib1", Type: model.TypeMovie, Name: "Beta", Path: "/media/vh2.mp4",
			SizeBytes: 400, RuntimeTicks: 1010 * 10_000_000, Fingerprint: "fp-vh2",
		},
	}
	feats := []feature.Feature{
		{ItemID: "vh1", Fingerprint: "fp-vh1", Version: feature.Version, Status: "ok", Visual: []float32{1, 0, 0}},
		{ItemID: "vh2", Fingerprint: "fp-vh2", Version: feature.Version, Status: "ok", Visual: []float32{0.99, 0.01, 0}},
	}
	ix := BuildWithFeatures(items, nil, feats)
	report := ix.FindDuplicates(DuplicateOptions{Mode: "all", MinVisualScore: 0.90, MaxPhashDistance: 8})
	if report.TotalGroups != 2 {
		t.Fatalf("expected 2 groups, got %+v", report)
	}
	// Check visual-only mode matches vh1/vh2.
	vis := ix.FindDuplicates(DuplicateOptions{Mode: "visual"})
	if vis.TotalGroups != 1 || vis.Groups[0].RecommendedKeepID != "vh1" {
		t.Fatalf("visual mode without hashes = %+v", vis)
	}
}

func TestFindDuplicatesSeparatesSeriesEpisodesFromDuplicates(t *testing.T) {
	items := []model.Item{
		{ID: "md1", LibraryID: "dom", Type: model.TypeMovie, Name: "MD-0190-1 EP1", Path: "/m/MD-0190-1.mp4", SizeBytes: 2000},
		{ID: "md2", LibraryID: "dom", Type: model.TypeMovie, Name: "MD-0190-2 EP2", Path: "/m/MD-0190-2.mp4", SizeBytes: 2000},
		{ID: "md1-dup", LibraryID: "dom", Type: model.TypeMovie, Name: "MD-0190-1 LowRes", Path: "/m/MD-0190-1-lq.mp4", SizeBytes: 1000},
		{ID: "ch1", LibraryID: "dom", Type: model.TypeMovie, Name: "少妇白洁 第一章", OriginalTitle: "MDSR-0005", Path: "/m/ch1.mp4", SizeBytes: 1500},
		{ID: "ch2", LibraryID: "dom", Type: model.TypeMovie, Name: "少妇白洁 第三章", OriginalTitle: "MDSR-0005", Path: "/m/ch3.mp4", SizeBytes: 1500},
		{ID: "up", LibraryID: "dom", Type: model.TypeMovie, Name: "小凤新婚（上）", OriginalTitle: "MDSR-0006", Path: "/m/up.mp4", SizeBytes: 1500},
		{ID: "down", LibraryID: "dom", Type: model.TypeMovie, Name: "小凤新婚（下）", OriginalTitle: "MDSR-0006", Path: "/m/down.mp4", SizeBytes: 1500},
	}
	ix := Build(items, nil)
	report := ix.FindDuplicates(DuplicateOptions{Mode: "metadata"})

	// Only md1 + md1-dup is a true duplicate; md2, ch1/ch2, up/down must NOT be flagged as duplicates.
	if report.TotalGroups != 1 {
		t.Fatalf("expected 1 true duplicate group, got %d: %+v", report.TotalGroups, report.Groups)
	}
	if report.Groups[0].RecommendedKeepID != "md1" || len(report.Groups[0].Items) != 2 {
		t.Fatalf("unexpected duplicate group: %+v", report.Groups[0])
	}
	// All three series (MD-190, MDSR-005, MDSR-006) should appear in series_candidates.
	if len(report.SeriesCandidates) != 3 {
		t.Fatalf("expected 3 series candidates, got %d: %+v", len(report.SeriesCandidates), report.SeriesCandidates)
	}

	// Items with series or 系列: tag are excluded from series_candidates.
	withSeries := []model.Item{
		{ID: "s1", LibraryID: "dom", Type: model.TypeMovie, Name: "MD-0190-1 EP1", Series: "S", Path: "/m/1.mp4"},
		{ID: "s2", LibraryID: "dom", Type: model.TypeMovie, Name: "MD-0190-2 EP2", Tags: []string{"系列:S"}, Path: "/m/2.mp4"},
	}
	if r := Build(withSeries, nil).FindDuplicates(DuplicateOptions{Mode: "metadata"}); len(r.SeriesCandidates) != 0 {
		t.Fatalf("expected assigned series excluded, got %+v", r.SeriesCandidates)
	}
	for in, want := range map[string]string{"一": "1", "二": "2", "三": "3", "四": "4", "五": "5", "六": "6", "七": "7", "八": "8", "九": "9", "十": "10", "00": "0", "07": "7"} {
		if got := normalizeCNNumber(in); got != want {
			t.Errorf("normalizeCNNumber(%q) = %q, want %q", in, got, want)
		}
	}
}
