package sidecar

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

const sampleNFO = `<?xml version="1.0" encoding="utf-8" standalone="yes"?>
<movie>
  <title>流浪地球</title>
  <originaltitle>The Wandering Earth</originaltitle>
  <sorttitle>Wandering Earth</sorttitle>
  <plot>太阳即将毁灭，人类启动流浪地球计划。</plot>
  <outline>备用简介</outline>
  <year>2019</year>
  <premiered>2019-02-05</premiered>
  <rating>7.900000</rating>
  <officialrating>PG-13</officialrating>
  <runtime>125</runtime>
  <tagline>希望是这个时代像钻石一样珍贵的东西</tagline>
  <format>BluRay</format>
  <dateadded>2024-01-02 03:04:05</dateadded>
  <datemodified>2024-02-03 04:05:06</datemodified>
  <lockdata>false</lockdata>
  <mpaa>PG-13</mpaa>
  <set>
    <name>流浪地球系列</name>
  </set>
  <studio>中国电影股份有限公司</studio>
  <genre> 科幻 </genre>
  <genre>冒险</genre>
  <genre>科幻</genre>
  <tag>太空</tag>
  <tag>灾难</tag>
  <uniqueid type="tmdb" default="true">535167</uniqueid>
  <uniqueid type="imdb">tt7605074</uniqueid>
  <actor>
    <name>吴京</name>
    <role>刘培强</role>
    <thumb>https://example.com/wu.jpg</thumb>
    <order>0</order>
  </actor>
  <actor>
    <name>屈楚萧</name>
    <role>刘启</role>
    <thumb>https://example.com/qu.jpg</thumb>
    <order>1</order>
  </actor>
  <director>郭帆</director>
  <writer>龚格尔</writer>
  <customtag>foo</customtag>
</movie>
`

const sampleJSON = `{
  "schema_version": 1,
  "type": "Movie",
  "item": {
    "title": "流浪地球",
    "original_title": "The Wandering Earth",
    "year": 2019,
    "premiered": "2019-02-05",
    "rating": 7.9,
    "runtime_ticks": 75000000000,
    "runtime_minutes": 125,
    "genres": ["科幻", "冒险"],
    "tags": ["太空"],
    "unique_ids": {"tmdb": "535167"},
    "actors": [
      {"name": "吴京", "role": "刘培强", "thumb": "https://example.com/wu.jpg", "order": 0},
      {"name": "屈楚萧", "role": "刘启", "thumb": "https://example.com/qu.jpg", "order": 1}
    ],
    "directors": [{"name": "郭帆"}],
    "writers": [{"name": "龚格尔"}],
    "provider_ids": {"tmdb": "535167", "imdb": "tt7605074"},
    "collection_type": "movies",
    "extra": ["<customtag>foo</customtag>"]
  }
}`

func TestParseNFOSample(t *testing.T) {
	m, err := ParseNFO([]byte(sampleNFO))
	if err != nil {
		t.Fatalf("ParseNFO() error = %v", err)
	}
	if m.Source != SourceNFO {
		t.Fatalf("Source = %q, want %q", m.Source, SourceNFO)
	}
	if m.Title != "流浪地球" {
		t.Errorf("Title = %q", m.Title)
	}
	if m.OriginalTitle != "The Wandering Earth" {
		t.Errorf("OriginalTitle = %q", m.OriginalTitle)
	}
	if m.SortTitle != "Wandering Earth" {
		t.Errorf("SortTitle = %q", m.SortTitle)
	}
	if m.Overview != "太阳即将毁灭，人类启动流浪地球计划。" {
		t.Errorf("Overview = %q", m.Overview)
	}
	if m.Year != 2019 {
		t.Errorf("Year = %d", m.Year)
	}
	if m.Premiered != "2019-02-05" {
		t.Errorf("Premiered = %q", m.Premiered)
	}
	if m.Rating != 7.9 {
		t.Errorf("Rating = %v", m.Rating)
	}
	if m.OfficialRating != "PG-13" {
		t.Errorf("OfficialRating = %q", m.OfficialRating)
	}
	if m.RuntimeMinutes != 125 {
		t.Errorf("RuntimeMinutes = %d", m.RuntimeMinutes)
	}
	if m.RuntimeTicks != 125*TicksPerMinute {
		t.Errorf("RuntimeTicks = %d, want %d", m.RuntimeTicks, 125*TicksPerMinute)
	}
	if m.Tagline != "希望是这个时代像钻石一样珍贵的东西" {
		t.Errorf("Tagline = %q", m.Tagline)
	}
	if m.Format != "BluRay" {
		t.Errorf("Format = %q", m.Format)
	}
	if m.DateAdded != "2024-01-02 03:04:05" {
		t.Errorf("DateAdded = %q", m.DateAdded)
	}
	if m.DateModified != "2024-02-03 04:05:06" {
		t.Errorf("DateModified = %q", m.DateModified)
	}
	if m.Studio != "中国电影股份有限公司" {
		t.Errorf("Studio = %q", m.Studio)
	}
	if want := []string{"科幻", "冒险"}; !reflect.DeepEqual(m.Genres, want) {
		t.Errorf("Genres = %#v, want %#v", m.Genres, want)
	}
	if want := []string{"太空", "灾难"}; !reflect.DeepEqual(m.Tags, want) {
		t.Errorf("Tags = %#v, want %#v", m.Tags, want)
	}
	if want := map[string]string{"tmdb": "535167", "imdb": "tt7605074"}; !reflect.DeepEqual(m.UniqueIDs, want) {
		t.Errorf("UniqueIDs = %#v, want %#v", m.UniqueIDs, want)
	}
	wantActors := []PersonRef{
		{Name: "吴京", Role: "刘培强", Thumb: "https://example.com/wu.jpg", Order: 0},
		{Name: "屈楚萧", Role: "刘启", Thumb: "https://example.com/qu.jpg", Order: 1},
	}
	if !reflect.DeepEqual(m.Actor, wantActors) {
		t.Errorf("Actor = %#v, want %#v", m.Actor, wantActors)
	}
	if want := []PersonRef{{Name: "郭帆"}}; !reflect.DeepEqual(m.Director, want) {
		t.Errorf("Director = %#v, want %#v", m.Director, want)
	}
	if want := []PersonRef{{Name: "龚格尔"}}; !reflect.DeepEqual(m.Writer, want) {
		t.Errorf("Writer = %#v, want %#v", m.Writer, want)
	}
	wantExtra := []string{
		"<lockdata>false</lockdata>",
		"<mpaa>PG-13</mpaa>",
		"<set>\n    <name>流浪地球系列</name>\n  </set>",
		"<customtag>foo</customtag>",
	}
	if !reflect.DeepEqual(m.Extra, wantExtra) {
		t.Errorf("Extra = %#v, want %#v", m.Extra, wantExtra)
	}
}

func TestJSONUnknownFieldsPreserved(t *testing.T) {
	raw := `{
		"schema_version": 1,
		"type": "Movie",
		"item": {
			"title": "Old title",
			"custom_object": {"enabled": true},
			"custom_list": [1, 2, 3]
		}
	}`
	meta, err := ParseJSON([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	meta.Title = "New title"
	data, err := WriteJSON(meta)
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Item map[string]json.RawMessage `json:"item"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatal(err)
	}
	if _, ok := envelope.Item["custom_object"]; !ok {
		t.Fatalf("custom_object missing: %s", data)
	}
	if _, ok := envelope.Item["custom_list"]; !ok {
		t.Fatalf("custom_list missing: %s", data)
	}
	var title string
	if err := json.Unmarshal(envelope.Item["title"], &title); err != nil || title != "New title" {
		t.Fatalf("title = %q, err=%v", title, err)
	}
}

func TestParseNFOMinimalAndTypeMismatch(t *testing.T) {
	m, err := ParseNFO([]byte(`<movie><title>只有标题</title></movie>`))
	if err != nil {
		t.Fatalf("ParseNFO() error = %v", err)
	}
	if m.Title != "只有标题" || m.Year != 0 || m.RuntimeTicks != 0 {
		t.Errorf("unexpected metadata: %#v", m)
	}

	m, err = ParseNFO([]byte(`<movie><title>容错</title><year>未知</year><runtime>n/a</runtime><rating>高</rating></movie>`))
	if err != nil {
		t.Fatalf("ParseNFO() type mismatch error = %v", err)
	}
	if m.Title != "容错" {
		t.Errorf("Title = %q", m.Title)
	}
	if m.Year != 0 || m.RuntimeTicks != 0 || m.RuntimeMinutes != 0 || m.Rating != 0 {
		t.Errorf("type mismatch fields should be skipped: %#v", m)
	}
}

func TestParseNFOInvalidXML(t *testing.T) {
	if _, err := ParseNFO([]byte(`<movie><title>坏文件</movie>`)); err == nil {
		t.Fatal("ParseNFO() expected error for invalid XML")
	}
	if _, err := ParseNFO([]byte(`not xml`)); err == nil {
		t.Fatal("ParseNFO() expected error for input without root element")
	}
}

func TestNFORoundTripAndIdempotent(t *testing.T) {
	m1, err := ParseNFO([]byte(sampleNFO))
	if err != nil {
		t.Fatalf("ParseNFO() error = %v", err)
	}
	first, err := WriteNFO(m1)
	if err != nil {
		t.Fatalf("WriteNFO() error = %v", err)
	}
	if !bytes.HasPrefix(first, []byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>`+"\n<movie>\n")) {
		t.Fatalf("unexpected NFO header:\n%s", first)
	}

	m2, err := ParseNFO(first)
	if err != nil {
		t.Fatalf("ParseNFO(written) error = %v", err)
	}
	if !reflect.DeepEqual(m1, m2) {
		t.Fatalf("round trip mismatch:\nm1 = %#v\nm2 = %#v", m1, m2)
	}
	second, err := WriteNFO(m2)
	if err != nil {
		t.Fatalf("WriteNFO(second) error = %v", err)
	}
	if !bytes.Equal(first, second) {
		t.Fatalf("WriteNFO is not idempotent:\nfirst:\n%s\nsecond:\n%s", first, second)
	}
}

func TestNFOExtraRoundTrip(t *testing.T) {
	m, err := ParseNFO([]byte(sampleNFO))
	if err != nil {
		t.Fatalf("ParseNFO() error = %v", err)
	}
	data, err := WriteNFO(m)
	if err != nil {
		t.Fatalf("WriteNFO() error = %v", err)
	}
	if !bytes.Contains(data, []byte("<customtag>foo</customtag>")) {
		t.Fatalf("written NFO lost unknown element:\n%s", data)
	}
	if !bytes.Contains(data, []byte("<set>\n    <name>流浪地球系列</name>\n  </set>")) {
		t.Fatalf("written NFO lost multi-line unknown element:\n%s", data)
	}
	roundTripped, err := ParseNFO(data)
	if err != nil {
		t.Fatalf("ParseNFO(written) error = %v", err)
	}
	if !reflect.DeepEqual(roundTripped.Extra, m.Extra) {
		t.Fatalf("Extra = %#v, want %#v", roundTripped.Extra, m.Extra)
	}
}

func TestJSONRoundTrip(t *testing.T) {
	m1, err := ParseJSON([]byte(sampleJSON))
	if err != nil {
		t.Fatalf("ParseJSON() error = %v", err)
	}
	if m1.Source != SourceJSON {
		t.Fatalf("Source = %q, want %q", m1.Source, SourceJSON)
	}
	if m1.ProviderIDs["imdb"] != "tt7605074" || m1.CollectionType != "movies" {
		t.Fatalf("JSON 专有字段未解析: %#v", m1)
	}
	data, err := WriteJSON(m1)
	if err != nil {
		t.Fatalf("WriteJSON() error = %v", err)
	}
	m2, err := ParseJSON(data)
	if err != nil {
		t.Fatalf("ParseJSON(written) error = %v", err)
	}
	if !reflect.DeepEqual(m1, m2) {
		t.Fatalf("JSON round trip mismatch:\nm1 = %#v\nm2 = %#v", m1, m2)
	}
}

func TestParseJSONRejectsUnsupportedSchemaVersion(t *testing.T) {
	_, err := ParseJSON([]byte(`{"schema_version": 2, "type": "Movie", "item": {}}`))
	if err == nil {
		t.Fatal("ParseJSON() expected error")
	}
	if !errors.Is(err, ErrUnsupportedSchemaVersion) {
		t.Fatalf("error = %v, want ErrUnsupportedSchemaVersion", err)
	}
}

func TestJSONEmptyCollectionsRoundTrip(t *testing.T) {
	m1, err := ParseJSON([]byte(`{
		"schema_version": 1,
		"type": "Movie",
		"item": {
			"title": "空集合",
			"genres": [],
			"tags": [],
			"unique_ids": {},
			"provider_ids": {},
			"actors": [],
			"extra": []
		}
	}`))
	if err != nil {
		t.Fatalf("ParseJSON() error = %v", err)
	}
	data, err := WriteJSON(m1)
	if err != nil {
		t.Fatalf("WriteJSON() error = %v", err)
	}
	m2, err := ParseJSON(data)
	if err != nil {
		t.Fatalf("ParseJSON(written) error = %v", err)
	}
	if !reflect.DeepEqual(m1, m2) {
		t.Fatalf("empty collections mismatch:\nm1 = %#v\nm2 = %#v", m1, m2)
	}
}

func TestJSONSingularPeopleAliases(t *testing.T) {
	m, err := ParseJSON([]byte(`{
		"schema_version": 1,
		"type": "Movie",
		"item": {
			"title": "单数字段",
			"actor": [{"name": "演员甲", "role": "角色甲"}],
			"director": [{"name": "导演甲"}],
			"writer": [{"name": "编剧甲"}]
		}
	}`))
	if err != nil {
		t.Fatalf("ParseJSON() error = %v", err)
	}
	if len(m.Actor) != 1 || m.Actor[0].Name != "演员甲" {
		t.Errorf("Actor = %#v", m.Actor)
	}
	if len(m.Director) != 1 || m.Director[0].Name != "导演甲" {
		t.Errorf("Director = %#v", m.Director)
	}
	if len(m.Writer) != 1 || m.Writer[0].Name != "编剧甲" {
		t.Errorf("Writer = %#v", m.Writer)
	}
}

func TestJSONNestedAndEnvelopeExtensionsRoundTrip(t *testing.T) {
	raw := `{
		"schema_version": 1,
		"type": "Movie",
		"client_extension": {"owner": "example"},
		"item": {
			"title": "扩展字段",
			"custom_flag": {"enabled": true},
			"actors": [{"name": "演员甲", "custom_person": {"rank": 3}}]
		}
	}`
	meta, err := ParseJSON([]byte(raw))
	if err != nil {
		t.Fatalf("ParseJSON() error = %v", err)
	}
	data, err := WriteJSON(meta)
	if err != nil {
		t.Fatalf("WriteJSON() error = %v", err)
	}
	for _, wanted := range []string{"client_extension", "custom_flag", "custom_person"} {
		if !strings.Contains(string(data), wanted) {
			t.Fatalf("extension %q lost after round trip:\n%s", wanted, data)
		}
	}
	roundTrip, err := ParseJSON(data)
	if err != nil {
		t.Fatalf("ParseJSON(written) error = %v", err)
	}
	if len(roundTrip.ExtraEnvelopeJSON) == 0 ||
		len(roundTrip.ExtraJSON) == 0 ||
		len(roundTrip.Actor) != 1 ||
		len(roundTrip.Actor[0].ExtraJSON) == 0 {
		t.Fatalf("extensions mismatch:\nmeta = %#v\nroundTrip = %#v", meta, roundTrip)
	}
}

func TestNormalizeDerivesYearAndTicks(t *testing.T) {
	m := &Metadata{
		Premiered:      " 2020-05-01 ",
		RuntimeMinutes: 90,
		Genres:         []string{" 剧情 ", "剧情", "", "悬疑"},
	}
	if err := m.Normalize(); err != nil {
		t.Fatalf("Normalize() error = %v", err)
	}
	if m.Year != 2020 {
		t.Errorf("Year = %d, want 2020", m.Year)
	}
	if m.RuntimeTicks != 90*TicksPerMinute {
		t.Errorf("RuntimeTicks = %d, want %d", m.RuntimeTicks, 90*TicksPerMinute)
	}
	if want := []string{"剧情", "悬疑"}; !reflect.DeepEqual(m.Genres, want) {
		t.Errorf("Genres = %#v, want %#v", m.Genres, want)
	}
}

func TestParseNFOWithBOM(t *testing.T) {
	data := append([]byte{0xEF, 0xBB, 0xBF}, []byte(`<movie><title>带 BOM</title></movie>`)...)
	m, err := ParseNFO(data)
	if err != nil {
		t.Fatalf("ParseNFO() error = %v", err)
	}
	if m.Title != "带 BOM" {
		t.Errorf("Title = %q", m.Title)
	}
}

func TestJSONOnlyFieldsDroppedFromNFOButKeptInMemory(t *testing.T) {
	m, err := ParseJSON([]byte(sampleJSON))
	if err != nil {
		t.Fatalf("ParseJSON() error = %v", err)
	}
	nfo, err := WriteNFO(m)
	if err != nil {
		t.Fatalf("WriteNFO() error = %v", err)
	}
	if bytes.Contains(nfo, []byte("provider_ids")) || bytes.Contains(nfo, []byte("collection_type")) {
		t.Fatalf("NFO 不应包含 JSON 专有字段:\n%s", nfo)
	}
	if m.ProviderIDs["tmdb"] != "535167" || m.CollectionType != "movies" {
		t.Fatalf("WriteNFO 修改了调用方元数据: %#v", m)
	}
	fromNFO, err := ParseNFO(nfo)
	if err != nil {
		t.Fatalf("ParseNFO(written) error = %v", err)
	}
	if len(fromNFO.ProviderIDs) != 0 || fromNFO.CollectionType != "" {
		t.Fatalf("NFO 往返不应带回 JSON 专有字段: %#v", fromNFO)
	}
	jsonData, err := WriteJSON(m)
	if err != nil {
		t.Fatalf("WriteJSON() error = %v", err)
	}
	if !bytes.Contains(jsonData, []byte(`"provider_ids"`)) || !bytes.Contains(jsonData, []byte(`"collection_type"`)) {
		t.Fatalf("JSON 侧未保留专有字段:\n%s", jsonData)
	}
}

func TestDetectFormat(t *testing.T) {
	cases := map[string]string{
		"movie.nfo":       SourceNFO,
		"movie.NFO":       SourceNFO,
		"movie.json":      SourceJSON,
		"/tmp/movie.Json": SourceJSON,
		"movie.txt":       "",
		"movie":           "",
	}
	for path, want := range cases {
		if got := DetectFormat(path); got != want {
			t.Errorf("DetectFormat(%q) = %q, want %q", path, got, want)
		}
	}
}

func TestWriteJSONDeterministic(t *testing.T) {
	m, err := ParseJSON([]byte(sampleJSON))
	if err != nil {
		t.Fatalf("ParseJSON() error = %v", err)
	}
	first, err := WriteJSON(m)
	if err != nil {
		t.Fatalf("WriteJSON() error = %v", err)
	}
	second, err := WriteJSON(m)
	if err != nil {
		t.Fatalf("WriteJSON() error = %v", err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("WriteJSON() 输出不确定")
	}
	if !strings.Contains(string(first), `"schema_version": 1`) || !strings.Contains(string(first), `"type": "Movie"`) {
		t.Fatalf("unexpected JSON envelope:\n%s", first)
	}
}
