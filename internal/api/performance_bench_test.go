package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"vfast/internal/catalog"
	"vfast/internal/config"
	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/userstore"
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

func benchmarkRichServer(b *testing.B, itemCount, personCount, userRows int) (*Server, http.Handler) {
	b.Helper()
	items := benchmarkItems(itemCount)
	baseTime := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range items {
		items[i].DateCreated = baseTime.Add(time.Duration(i) * time.Minute).Format(time.RFC3339)
		items[i].UpdatedAt = baseTime.Add(time.Duration(i) * time.Minute).Unix()
		if i%200 == 0 {
			items[i].Name = fmt.Sprintf("星辰大海-%05d SSNI-%03d", i, i%999)
		}
	}
	people := make([]model.Person, 0, personCount)
	for i := 0; i < personCount; i++ {
		name := fmt.Sprintf("演员-%03d", i)
		if i%25 == 0 {
			name = fmt.Sprintf("美丽演员-%03d", i)
		}
		people = append(people, model.Person{
			ID:   fmt.Sprintf("person-%03d", i),
			Name: name,
		})
	}
	store, err := userstore.Open(filepath.Join(b.TempDir(), "users.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	if err := store.Migrate(ctx); err != nil {
		b.Fatal(err)
	}
	for i := 0; i < userRows && i < len(items); i++ {
		ud := model.UserData{
			UserID:                userstore.DefaultUserID,
			ItemID:                items[i].ID,
			Played:                i%2 == 0,
			IsFavorite:            i%5 == 0,
			PlayCount:             1 + i%3,
			LastPlayedDate:        baseTime.Add(time.Duration(i) * time.Hour).Format(time.RFC3339),
			UpdatedAt:             baseTime.Add(time.Duration(i) * time.Hour).Unix(),
			PlaybackPositionTicks: 0,
		}
		if !ud.Played && i%3 == 0 {
			ud.PlaybackPositionTicks = 1_200_000_000
		}
		if err := store.PutUserData(ctx, ud); err != nil {
			b.Fatal(err)
		}
	}
	catStore, err := catalog.Open(filepath.Join(b.TempDir(), "catalog.db"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = catStore.Close() })
	if err := catStore.Migrate(ctx); err != nil {
		b.Fatal(err)
	}
	server := newBareServer(catStore, nil, index.Build(items, people), 1)
	server.users = store
	server.cfg = config.Config{Tokens: config.Tokens{Read: "read-token", Admin: "admin-token"}}
	server.librarySettings.Store(&librarySettings{effective: []config.Library{{
		ID: "lib", Name: "Library", Roots: []string{"/media"},
	}}})
	return server, server.Handler()
}

func BenchmarkWave1HotEndpoints(b *testing.B) {
	_, handler := benchmarkRichServer(b, 10_000, 500, 500)
	cases := []struct {
		name  string
		query string
	}{
		{name: "home", query: "/api/v1/home?api_key=read-token&limit=56"},
		{name: "search_ascii", query: "/api/v1/search?api_key=read-token&q=ssni-200"},
		{name: "search_cjk", query: "/api/v1/search?api_key=read-token&q=%E6%98%9F%E8%BE%B0"},
		{name: "search_cjk_single", query: "/api/v1/search?api_key=read-token&q=%E6%98%9F"},
		{name: "items_query", query: "/api/v1/items?api_key=read-token&q=ssni-200&limit=50"},
		{name: "status", query: "/api/v1/status?api_key=read-token"},
		{name: "libraries", query: "/api/v1/libraries?api_key=read-token"},
		{name: "library_stats", query: "/api/v1/libraries/lib/stats?api_key=read-token"},
	}
	for _, tc := range cases {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				rec := httptest.NewRecorder()
				handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, tc.query, nil))
				if rec.Code != http.StatusOK {
					b.Fatalf("%s = %d %s", tc.query, rec.Code, rec.Body.String())
				}
			}
		})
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
