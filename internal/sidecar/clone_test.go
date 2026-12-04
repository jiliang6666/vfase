package sidecar

import (
	"encoding/json"
	"testing"
)

func TestMetadataCloneIsDeepAndPreservesNil(t *testing.T) {
	var nilMetadata *Metadata
	if nilMetadata.Clone() != nil {
		t.Fatal("nil metadata clone should stay nil")
	}

	original := &Metadata{
		Title:             "Title",
		Genres:            []string{"Drama"},
		Tags:              []string{"tag"},
		UniqueIDs:         map[string]string{"tmdb": "1"},
		ProviderIDs:       map[string]string{"imdb": "tt1"},
		Extra:             []string{"trailer"},
		Actor:             []PersonRef{{Name: "Actor", ExtraJSON: map[string]json.RawMessage{"a": json.RawMessage(`{"x":1}`)}}},
		Director:          []PersonRef{{Name: "Director", ExtraJSON: map[string]json.RawMessage{"d": json.RawMessage(`{"y":2}`)}}},
		Writer:            []PersonRef{{Name: "Writer", ExtraJSON: map[string]json.RawMessage{"w": json.RawMessage(`{"z":3}`)}}},
		ExtraJSON:         map[string]json.RawMessage{"item": json.RawMessage(`{"a":1}`)},
		ExtraEnvelopeJSON: map[string]json.RawMessage{"envelope": json.RawMessage(`{"b":2}`)},
	}
	cloned := original.Clone()
	if cloned == original {
		t.Fatal("clone returned the original pointer")
	}

	cloned.Title = "Changed"
	cloned.Genres[0] = "Comedy"
	cloned.Tags[0] = "changed"
	cloned.UniqueIDs["tmdb"] = "9"
	cloned.ProviderIDs["imdb"] = "tt9"
	cloned.Extra[0] = "changed"
	cloned.Actor[0].Name = "Changed Actor"
	cloned.Actor[0].ExtraJSON["a"][0] = '['
	cloned.Director[0].ExtraJSON["d"][0] = '['
	cloned.Writer[0].ExtraJSON["w"][0] = '['
	cloned.ExtraJSON["item"][0] = '['
	cloned.ExtraEnvelopeJSON["envelope"][0] = '['

	if original.Title != "Title" || original.Genres[0] != "Drama" || original.Tags[0] != "tag" ||
		original.UniqueIDs["tmdb"] != "1" || original.ProviderIDs["imdb"] != "tt1" ||
		original.Extra[0] != "trailer" || original.Actor[0].Name != "Actor" {
		t.Fatalf("clone mutated metadata: %+v", original)
	}
	for name, value := range map[string]json.RawMessage{
		"actor":    original.Actor[0].ExtraJSON["a"],
		"director": original.Director[0].ExtraJSON["d"],
		"writer":   original.Writer[0].ExtraJSON["w"],
		"item":     original.ExtraJSON["item"],
		"envelope": original.ExtraEnvelopeJSON["envelope"],
	} {
		if len(value) == 0 || value[0] != '{' {
			t.Fatalf("%s extra JSON was shared with clone: %q", name, value)
		}
	}

	var empty Metadata
	if clone := empty.Clone(); clone == nil || clone.Genres != nil || clone.UniqueIDs != nil {
		t.Fatalf("empty clone = %+v", clone)
	}
}
