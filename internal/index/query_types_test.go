package index

import (
	"reflect"
	"testing"

	"vfast/internal/model"
)

func TestForEachMatchTypesAndFilters(t *testing.T) {
	ix := Build([]model.Item{
		{ID: "episode", Type: model.TypeEpisode, LibraryID: "lib-a", ProductionYear: 2021, Genres: []string{"Drama"}},
		{ID: "movie-a", Type: model.TypeMovie, LibraryID: "lib-a", ProductionYear: 2020, Genres: []string{"Drama"}},
		{ID: "movie-b", Type: model.TypeMovie, LibraryID: "lib-b", ProductionYear: 2020, Genres: []string{"Comedy"}},
		{ID: "series", Type: model.TypeSeries, LibraryID: "lib-b", ProductionYear: 2021},
	}, nil)

	cases := []struct {
		name  string
		query Query
		want  []string
	}{
		{name: "空查询遍历全部", query: Query{}, want: []string{"episode", "movie-a", "movie-b", "series"}},
		{name: "旧 Type 字段", query: Query{Type: model.TypeMovie}, want: []string{"movie-a", "movie-b"}},
		{name: "Types 取并集", query: Query{Types: []string{model.TypeMovie, model.TypeEpisode}}, want: []string{"episode", "movie-a", "movie-b"}},
		{name: "Type 与 Types 兼容并集", query: Query{Type: model.TypeSeries, Types: []string{model.TypeEpisode}}, want: []string{"episode", "series"}},
		{name: "多维过滤取交集", query: Query{Types: []string{model.TypeMovie}, LibraryIDs: []string{"lib-a"}, Genres: []string{"drama"}}, want: []string{"movie-a"}},
		{name: "未知类型为空", query: Query{Types: []string{"Unknown"}}, want: nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var got []string
			ix.ForEachMatch(tc.query, func(item *model.Item) bool {
				got = append(got, item.ID)
				return true
			})
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("ForEachMatch(%+v) = %v, want %v", tc.query, got, tc.want)
			}
		})
	}

	var first string
	ix.ForEachMatch(Query{Types: []string{model.TypeMovie}}, func(item *model.Item) bool {
		first = item.ID
		return false
	})
	if first != "movie-a" {
		t.Fatalf("early stop first = %q, want movie-a", first)
	}

	var nilIndex *Index
	nilIndex.ForEachMatch(Query{}, func(*model.Item) bool {
		t.Fatal("nil index callback should not run")
		return true
	})
	nilIndex.ForEachMatch(Query{}, nil)
}
