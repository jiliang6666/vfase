package model

import (
	"reflect"
	"testing"
)

func TestMissingFieldsComplete(t *testing.T) {
	item := Item{
		Overview:       "plot",
		ProductionYear: 2024,
		RuntimeTicks:   1,
		Images:         []Image{{Type: ImagePrimary}},
		Genres:         []string{"Drama"},
		Studios:        []string{"Studio"},
		People:         []ItemPerson{{PersonID: "p", Name: "A", Type: RoleActor}},
	}
	if got := MissingFields(item); len(got) != 0 {
		t.Fatalf("complete item missing fields = %v", got)
	}
}

func TestMissingFieldsIncomplete(t *testing.T) {
	got := MissingFields(Item{})
	want := []string{"overview", "production_year", "image", "genre", "people", "runtime", "studio"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("missing fields = %v, want %v", got, want)
	}
}

func TestSortStrings(t *testing.T) {
	if got := SortStrings(nil); got != nil {
		t.Fatalf("nil input = %v", got)
	}
	got := SortStrings([]string{"b", "", "a", "b", "C", "a"})
	want := []string{"C", "a", "b"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sorted = %v, want %v", got, want)
	}
}

func TestConstants(t *testing.T) {
	if TypeMovie != "Movie" || TypeSeries != "Series" || TypeEpisode != "Episode" {
		t.Fatalf("item type constants changed: %q %q %q", TypeMovie, TypeSeries, TypeEpisode)
	}
	if RoleActor != "Actor" || RoleDirector != "Director" || RoleWriter != "Writer" {
		t.Fatalf("role constants changed")
	}
}
