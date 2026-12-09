package index

import (
	"testing"

	"vfast/internal/model"
)

func TestSeriesItemsGroupsEpisodesAndTitles(t *testing.T) {
	season := 1
	episodeTwo := 2
	episodeOne := 1
	seasonTwo := 2
	items := []model.Item{
		{ID: "show", Type: model.TypeSeries, Fingerprint: "f0", Series: "Trilogy"},
		{ID: "ep2", Type: model.TypeEpisode, Fingerprint: "f1", Series: "Trilogy",
			SeasonNumber: &season, EpisodeNumber: &episodeTwo},
		{ID: "ep1", Type: model.TypeEpisode, Fingerprint: "f2", Series: "Trilogy",
			SeasonNumber: &season, EpisodeNumber: &episodeOne},
		{ID: "ep3", Type: model.TypeEpisode, Fingerprint: "f6", Series: "Trilogy",
			SeasonNumber: &seasonTwo, EpisodeNumber: &episodeOne},
		{ID: "ep-special", Type: model.TypeEpisode, Fingerprint: "f7", Series: "Trilogy"},
		{ID: "movie2001", Type: model.TypeMovie, Fingerprint: "f3", Series: "Trilogy", ProductionYear: 2001},
		{ID: "movie1999", Type: model.TypeMovie, Fingerprint: "f4", Series: "Trilogy", ProductionYear: 1999},
		{ID: "other", Type: model.TypeMovie, Fingerprint: "f5", Series: "Other"},
	}
	ix := Build(items, nil)
	result := ix.SeriesItems("ep1", nil)
	if result.Series != "Trilogy" {
		t.Fatalf("series = %q", result.Series)
	}
	if len(result.Episodes) != 3 {
		t.Fatalf("episodes = %+v", result.Episodes)
	}
	// 没有季号与集号的条目按 0 处理，排在正式分集之前。
	if result.Episodes[0].ID != "ep-special" || result.Episodes[1].ID != "ep2" ||
		result.Episodes[2].ID != "ep3" {
		t.Fatalf("episode order = %+v", result.Episodes)
	}
	if len(result.Titles) != 2 || result.Titles[0].ID != "movie1999" || result.Titles[1].ID != "movie2001" {
		t.Fatalf("titles = %+v", result.Titles)
	}
	excluded := ix.SeriesItems("ep1", map[string]struct{}{"ep2": {}, "ep3": {}, "ep-special": {}, "movie1999": {}})
	if len(excluded.Episodes) != 0 {
		t.Fatalf("excluded episodes = %+v", excluded.Episodes)
	}
	if len(excluded.Titles) != 1 || excluded.Titles[0].ID != "movie2001" {
		t.Fatalf("excluded titles = %+v", excluded.Titles)
	}
}

func TestSeriesItemsWithoutSeries(t *testing.T) {
	items := []model.Item{
		{ID: "solo", Type: model.TypeMovie, Fingerprint: "f1"},
	}
	ix := Build(items, nil)
	result := ix.SeriesItems("solo", nil)
	if result.Series != "" || len(result.Episodes) != 0 || len(result.Titles) != 0 {
		t.Fatalf("result = %+v", result)
	}
	if missing := ix.SeriesItems("missing", nil); missing.Series != "" {
		t.Fatalf("missing = %+v", missing)
	}
}
