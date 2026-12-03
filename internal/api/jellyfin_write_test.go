package api

import (
	"testing"

	"vfast/internal/model"
)

func TestCloneItemForWriteIsolatesMutableFields(t *testing.T) {
	original := model.Item{
		ID:          "a",
		ProviderIDs: map[string]string{"tmdb": "1"},
		Tags:        []string{"tag"},
		Genres:      []string{"Drama"},
		Studios:     []string{"Studio"},
		People:      []model.ItemPerson{{PersonID: "p1", Name: "One"}},
		Images:      []model.Image{{Path: "/poster.jpg"}},
		Sources: []model.MediaSource{{
			Path:    "/media/a.mkv",
			Streams: []model.MediaStream{{Type: "Video", Codec: "h264"}},
		}},
	}
	cloned := cloneItemForWrite(original)
	cloned.ProviderIDs["tmdb"] = "9"
	cloned.Tags[0] = "changed"
	cloned.Genres[0] = "Comedy"
	cloned.Studios[0] = "Other"
	cloned.People[0].Name = "Renamed"
	cloned.Images[0].Path = "/new.jpg"
	cloned.Sources[0].Streams[0].Codec = "av1"

	if original.ProviderIDs["tmdb"] != "1" || original.Tags[0] != "tag" ||
		original.Genres[0] != "Drama" || original.Studios[0] != "Studio" ||
		original.People[0].Name != "One" || original.Images[0].Path != "/poster.jpg" ||
		original.Sources[0].Streams[0].Codec != "h264" {
		t.Fatalf("cloned item mutated original: %+v", original)
	}
	if empty := cloneItemForWrite(model.Item{}); empty.ProviderIDs != nil {
		t.Fatalf("nil provider map became %+v", empty.ProviderIDs)
	}
}
