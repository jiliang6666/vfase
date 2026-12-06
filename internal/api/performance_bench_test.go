package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"vfast/internal/config"
	"vfast/internal/index"
	"vfast/internal/model"
)

func BenchmarkJellyfinItemsProjection(b *testing.B) {
	items := benchmarkItems(10_000)
	server := newBareServer(nil, nil, index.Build(items, nil), 1)
	server.cfg = config.Config{Tokens: config.Tokens{Read: "read-token", Admin: "admin-token"}}
	server.librarySettings.Store(&librarySettings{effective: []config.Library{{
		ID: "lib", Name: "Library", Roots: []string{"/media"},
	}}})
	handler := server.Handler()

	for _, request := range []struct {
		name  string
		query string
	}{
		{name: "page_50", query: "/Items?api_key=read-token&Recursive=true&Limit=50"},
		{name: "single_id_no_images", query: "/Items?api_key=read-token&Ids=item-00000&EnableImages=false"},
	} {
		b.Run(request.name, func(b *testing.B) {
			target := request.query
			b.ReportAllocs()
			b.ResetTimer()
			for index := 0; index < b.N; index++ {
				recorder := httptest.NewRecorder()
				handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))
				if recorder.Code != http.StatusOK {
					b.Fatalf("%s = %d %s", target, recorder.Code, recorder.Body.String())
				}
				if recorder.Body.Len() == 0 {
					b.Fatalf("%s returned an empty body", target)
				}
			}
		})
	}
}

func BenchmarkNativeItemsProjection(b *testing.B) {
	items := benchmarkItems(10_000)
	server := newBareServer(nil, nil, index.Build(items, nil), 1)
	server.cfg = config.Config{Tokens: config.Tokens{Read: "read-token", Admin: "admin-token"}}
	server.librarySettings.Store(&librarySettings{effective: []config.Library{{
		ID: "lib", Name: "Library", Roots: []string{"/media"},
	}}})
	handler := server.Handler()
	target := "/api/v1/items?api_key=read-token&limit=50"
	b.ReportAllocs()
	b.ResetTimer()
	for index := 0; index < b.N; index++ {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, target, nil))
		if recorder.Code != http.StatusOK {
			b.Fatalf("%s = %d %s", target, recorder.Code, recorder.Body.String())
		}
	}
}

func benchmarkItems(count int) []model.Item {
	items := make([]model.Item, 0, count)
	for index := 0; index < count; index++ {
		id := fmt.Sprintf("item-%05d", index)
		sources := []model.MediaSource{{
			ID: "source-" + id, ItemID: id, Name: id + ".mkv", Container: "mkv",
			Path: "/media/" + id + "/" + id + ".mkv",
			Streams: []model.MediaStream{
				{Index: 0, Type: "Video", Codec: "h264", Width: 1920, Height: 1080},
				{Index: 1, Type: "Audio", Codec: "aac", Language: "jpn", Channels: 2},
				{Index: 2, Type: "Subtitle", Codec: "subrip", Language: "chi"},
			},
		}}
		if index%3 == 0 {
			sources = append(sources, model.MediaSource{
				ID: "source-alt-" + id, ItemID: id, Name: id + "-4k.mkv", Container: "mkv",
				Path: "/media/" + id + "/" + id + "-4k.mkv",
				Streams: []model.MediaStream{
					{Index: 0, Type: "Video", Codec: "hevc", Width: 3840, Height: 2160},
					{Index: 1, Type: "Audio", Codec: "eac3", Language: "jpn", Channels: 6},
				},
			})
		}
		items = append(items, model.Item{
			ID: id, Name: "Movie " + id, Type: model.TypeMovie, LibraryID: "lib",
			Path: sources[0].Path, Container: "mkv", RuntimeTicks: 7_200_000_000,
			ProductionYear: 2020, Overview: "Benchmark movie overview.",
			Genres: []string{"Drama", "Mystery"}, Tags: []string{"benchmark"},
			Studios: []string{"Studio A"}, People: benchmarkPeople(index),
			Images: []model.Image{
				{ItemID: id, Type: model.ImagePrimary, Path: "/images/" + id + "/poster.jpg", ETag: id + "-poster"},
				{ItemID: id, Type: model.ImageBackdrop, Index: 0, Path: "/images/" + id + "/backdrop.jpg", ETag: id + "-backdrop"},
			},
			Sources: sources,
		})
	}
	return items
}

func benchmarkPeople(index int) []model.ItemPerson {
	people := make([]model.ItemPerson, 0, 8)
	for position := 0; position < 8; position++ {
		people = append(people, model.ItemPerson{
			PersonID: fmt.Sprintf("person-%03d", (index+position)%500),
			Name:     fmt.Sprintf("Person %03d", (index+position)%500),
			Type:     model.RoleActor,
			Role:     "Role",
		})
	}
	return people
}
