package index

import (
	"testing"

	"vfast/internal/model"
)

func TestRecommendAndSimilarRespectExplicitDislikes(t *testing.T) {
	items := []model.Item{
		{
			ID: "seed", LibraryID: "lib", Type: model.TypeMovie, Name: "Seed",
			Tags:   []string{"drama", "classic"},
			Genres: []string{"Action"},
			People: []model.ItemPerson{{PersonID: "p1", Name: "Alice", Role: "Actor"}},
		},
		{
			ID: "cand-hidden", LibraryID: "lib", Type: model.TypeMovie, Name: "Hidden",
			Tags:   []string{"drama", "classic"},
			Genres: []string{"Action"},
			People: []model.ItemPerson{{PersonID: "p1", Name: "Alice", Role: "Actor"}},
		},
		{
			ID: "cand-down-tag", LibraryID: "lib", Type: model.TypeMovie, Name: "DownTag",
			Tags:   []string{"drama", "classic", "disliked-tag"},
			Genres: []string{"Action"},
			People: []model.ItemPerson{{PersonID: "p1", Name: "Alice", Role: "Actor"}},
		},
		{
			ID: "cand-down-actor", LibraryID: "lib", Type: model.TypeMovie, Name: "DownActor",
			Tags:   []string{"drama", "classic"},
			Genres: []string{"Action"},
			People: []model.ItemPerson{{PersonID: "p2", Name: "Bob", Role: "Actor"}},
		},
		{
			ID: "cand-clean", LibraryID: "lib", Type: model.TypeMovie, Name: "Clean",
			Tags:   []string{"drama"},
			Genres: []string{"Action"},
			People: []model.ItemPerson{{PersonID: "p3", Name: "Carol", Role: "Actor"}},
		},
		{
			ID: "cand-hidden-genre", LibraryID: "lib", Type: model.TypeMovie, Name: "HiddenGenre",
			Tags:   []string{"drama"},
			Genres: []string{"Horror"},
		},
	}

	ix := Build(items, nil).WithSimilarityWeights(SimilarityWeights{
		Tag: 0.4, Genre: 0.3, Cast: 0.3,
	})

	feedback := SimilarFeedback{
		HiddenItems:      map[string]struct{}{"cand-hidden": {}},
		HiddenGenres:     map[string]struct{}{"horror": {}},
		TagDownweight:    map[string]float64{"disliked-tag": 0.2},
		PersonDownweight: map[string]float64{"bob": 0.25},
	}

	page, err := ix.Recommend([]RecommendSeed{{ItemID: "seed", Weight: 1}}, RecommendOptions{
		Limit:    10,
		Feedback: feedback,
	})
	if err != nil {
		t.Fatalf("Recommend failed: %v", err)
	}
	if len(page.Items) != 3 {
		t.Fatalf("expected 3 visible items (2 hidden), got %d", len(page.Items))
	}
	for _, entry := range page.Items {
		if entry.Item.ID == "cand-hidden" || entry.Item.ID == "cand-hidden-genre" {
			t.Fatalf("hidden item leaked into recommendations: %s", entry.Item.ID)
		}
	}
	if page.Items[0].Item.ID != "cand-clean" {
		t.Fatalf("expected non-downweighted cand-clean first, got %s (score=%.4f)", page.Items[0].Item.ID, page.Items[0].Score)
	}

	// SimilarInLibraryFiltered also hides and downweights.
	sim := ix.SimilarInLibraryFiltered("seed", 10, "", feedback, nil)
	if len(sim) != 3 {
		t.Fatalf("expected 3 similar items, got %d", len(sim))
	}
	if sim[0].Item.ID != "cand-clean" {
		t.Fatalf("expected cand-clean first in similar, got %s", sim[0].Item.ID)
	}

	// Penalty floor check when multiple downweights stack.
	heavy := SimilarFeedback{
		TagDownweight:    map[string]float64{"drama": 0.1, "classic": 0.1},
		GenreDownweight:  map[string]float64{"action": 0.1},
		PersonDownweight: map[string]float64{"p1": 0.1},
	}
	if mult := heavy.PenaltyMultiplier(items[0]); mult != minDislikePenaltyMultiplier {
		t.Fatalf("expected floor %.2f, got %.4f", minDislikePenaltyMultiplier, mult)
	}
	// HiddenPeople and HiddenTags checks.
	if !(SimilarFeedback{HiddenPeople: map[string]struct{}{"alice": {}}}).IsHiddenItem(items[0]) {
		t.Fatal("expected HiddenPeople to match actor name")
	}
	if !(SimilarFeedback{HiddenTags: map[string]struct{}{"classic": {}}}).IsHiddenItem(items[0]) {
		t.Fatal("expected HiddenTags to match tag")
	}
}
