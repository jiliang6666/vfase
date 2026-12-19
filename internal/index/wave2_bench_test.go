package index

import (
	"fmt"
	"testing"

	"vfast/internal/feature"
	"vfast/internal/model"
)

func BenchmarkWave2SimilarAndRecommend(b *testing.B) {
	const count = 8000
	items := make([]model.Item, 0, count)
	features := make([]feature.Feature, 0, count)
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("item-%05d", i)
		items = append(items, model.Item{
			ID:        id,
			LibraryID: "lib",
			Type:      model.TypeMovie,
			Name:      fmt.Sprintf("Movie %05d", i),
			Genres:    []string{fmt.Sprintf("Genre-%d", i%12), fmt.Sprintf("Genre-%d", (i+3)%12)},
			Tags:      []string{fmt.Sprintf("Tag-%d", i%30), fmt.Sprintf("Tag-%d", (i+7)%30)},
			Studios:   []string{fmt.Sprintf("Studio-%d", i%20)},
			People: []model.ItemPerson{
				{PersonID: fmt.Sprintf("actor-%03d", i%200), Name: "A", Type: model.RoleActor},
				{PersonID: fmt.Sprintf("actor-%03d", (i*7+1)%200), Name: "B", Type: model.RoleActor},
			},
			CommunityRating: float64(5 + i%5),
			UpdatedAt:       1_700_000_000 + int64(i*60),
			Fingerprint:     "fp-" + id,
		})
		vis := make([]float32, 64)
		for k := range vis {
			vis[k] = float32(((i*13 + k*7) % 100) + 1)
		}
		rhythm := make([]float32, 10)
		for k := range rhythm {
			rhythm[k] = float32(((i*5 + k*3) % 50) + 1)
		}
		audio := make([]float32, 14)
		for k := range audio {
			audio[k] = float32(((i*11 + k) % 40) + 1)
		}
		features = append(features, feature.Feature{
			ItemID:      id,
			Fingerprint: "fp-" + id,
			Version:     feature.Version,
			Status:      "ok",
			Visual:      vis,
			Rhythm:      rhythm,
			Audio:       audio,
			FramePHash:  []uint64{uint64(i + 1), uint64(i*31 + 7)},
		})
	}
	ix := BuildWithFeatures(items, nil, features)
	feedback := SimilarFeedback{
		HiddenTags:      map[string]struct{}{"tag-29": {}},
		TagDownweight:   map[string]float64{"tag-5": 0.4},
		GenreDownweight: map[string]float64{"genre-11": 0.5},
	}

	b.Run("similar_8k", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			res := ix.SimilarInLibraryFiltered("item-00000", 20, "", feedback, nil)
			if len(res) != 20 {
				b.Fatalf("len=%d", len(res))
			}
		}
	})

	seeds := []RecommendSeed{{ItemID: "item-00000"}, {ItemID: "item-00010"}, {ItemID: "item-00025"}}
	opts := RecommendOptions{
		Limit:           20,
		ProfileKey:      "bench-profile",
		Feedback:        feedback,
		QualityWeight:   0.2,
		FreshnessWeight: 0.2,
		MaxPerActor:     2,
	}
	b.Run("recommend_cold_8k", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			coldOpts := opts
			coldOpts.ProfileKey = fmt.Sprintf("cold-%d", i)
			page, err := ix.Recommend(seeds, coldOpts)
			if err != nil || len(page.Items) != 20 {
				b.Fatalf("cold page=%d err=%v", len(page.Items), err)
			}
		}
	})

	b.Run("recommend_page1_8k", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			page, err := ix.Recommend(seeds, opts)
			if err != nil || len(page.Items) != 20 {
				b.Fatalf("page=%d err=%v", len(page.Items), err)
			}
		}
	})

	firstPage, err := ix.Recommend(seeds, opts)
	if err != nil || firstPage.NextCursor == "" {
		b.Fatalf("setup cursor failed: %v", err)
	}
	page2Opts := opts
	page2Opts.Cursor = firstPage.NextCursor
	b.Run("recommend_page2_8k", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			page, err := ix.Recommend(seeds, page2Opts)
			if err != nil || len(page.Items) != 20 {
				b.Fatalf("page2=%d err=%v", len(page.Items), err)
			}
		}
	})
}
