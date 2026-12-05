package sidecar

import (
	"reflect"
	"strings"
	"testing"

	"vfast/internal/model"
)

func TestTVMetadataRoundTripsNFOAndJSON(t *testing.T) {
	zero := 0
	for _, tc := range []struct {
		name         string
		nfo          string
		itemType     string
		season       *int
		episode      *int
		premiereDate string
		extra        []string
	}{
		{"series extensions", `<tvshow><title>Show</title><season>4</season><aired>2024-01-01</aired></tvshow>`,
			model.TypeSeries, nil, nil, "", []string{"<season>4</season>", "<aired>2024-01-01</aired>"}},
		{"season zero", `<season><title>Show</title><seasonnumber>0</seasonnumber></season>`,
			model.TypeSeason, &zero, nil, "", nil},
		{"episode zero", `<EPISODEDETAILS><title>Show</title><season>0</season><episode> 0 </episode><aired>2024-06-05</aired></EPISODEDETAILS>`,
			model.TypeEpisode, &zero, &zero, "2024-06-05", nil},
		{"malformed season number", `<season><title>Show</title><seasonnumber>one</seasonnumber></season>`,
			model.TypeSeason, nil, nil, "", nil},
		{"malformed episode numbers", `<episodedetails><title>Show</title><season>-1</season><episode>2x</episode><aired>2024-06-05</aired></episodedetails>`,
			model.TypeEpisode, nil, nil, "2024-06-05", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assertMetadata := func(meta *Metadata, err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
				if meta.ItemType != tc.itemType || meta.Title != "Show" || meta.Premiered != tc.premiereDate ||
					!reflect.DeepEqual(meta.SeasonNumber, tc.season) || !reflect.DeepEqual(meta.EpisodeNumber, tc.episode) ||
					!reflect.DeepEqual(meta.Extra, tc.extra) {
					t.Fatalf("unexpected TV metadata: %+v", meta)
				}
			}
			meta, err := ParseNFO([]byte(tc.nfo))
			assertMetadata(meta, err)
			nfo, err := WriteNFO(meta)
			if err != nil {
				t.Fatal(err)
			}
			assertMetadata(ParseNFO(nfo))
			wire, err := WriteJSON(meta)
			if err != nil {
				t.Fatal(err)
			}
			assertMetadata(ParseJSON(wire))

			copy := meta.Clone()
			if copy.SeasonNumber != nil {
				*copy.SeasonNumber = 6
			}
			if copy.EpisodeNumber != nil {
				*copy.EpisodeNumber = 8
			}
			assertMetadata(meta, nil)
		})
	}
}

func TestTVMetadataRejectsMalformedDocuments(t *testing.T) {
	for _, tc := range []struct {
		name  string
		input string
		parse func([]byte) (*Metadata, error)
		want  string
	}{
		{"broken XML declaration", `<?xml version="1.0"<season>`, ParseNFO, "解析 NFO"},
		{"broken season number element", `<season><seasonnumber>0</season>`, ParseNFO, "seasonnumber"},
		{"truncated episode", `<episodedetails><episode>1`, ParseNFO, "解析 NFO"},
		{"multiple TV roots", `<season></season><episodedetails></episodedetails>`, ParseNFO, "多个根元素"},
		{"string episode number", `{"schema_version":1,"type":"episode","item":{"episode_number":"one"}}`, ParseJSON, "episode_number"},
		{"fractional season number", `{"schema_version":1,"type":"season","item":{"season_number":1.5}}`, ParseJSON, "season_number"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			meta, err := tc.parse([]byte(tc.input))
			if meta != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("parse malformed TV metadata = %+v, %v", meta, err)
			}
		})
	}
}

func TestTVJSONNormalizesNegativeNumbers(t *testing.T) {
	meta, err := ParseJSON([]byte(`{"schema_version":1,"type":"EpisodeDetails","item":{"title":"Special","season_number":-1,"episode_number":-2}}`))
	if err != nil || meta.ItemType != model.TypeEpisode || meta.SeasonNumber != nil || meta.EpisodeNumber != nil {
		t.Fatalf("negative numbers = %+v, %v", meta, err)
	}
	wire, err := WriteJSON(meta)
	if err != nil || strings.Contains(string(wire), "_number") || !strings.Contains(string(wire), `"type": "episode"`) {
		t.Fatalf("normalized episode JSON = %s, %v", wire, err)
	}
}
