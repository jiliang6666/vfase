package sidecar

import (
	"math"
	"strings"
	"testing"
)

func TestWriteNilErrors(t *testing.T) {
	if _, err := WriteNFO(nil); err == nil {
		t.Fatal("WriteNFO(nil) should fail")
	}
	if _, err := WriteJSON(nil); err == nil {
		t.Fatal("WriteJSON(nil) should fail")
	}
	var meta *Metadata
	if err := meta.Normalize(); err == nil {
		t.Fatal("nil Normalize should fail")
	}
	if err := (&Metadata{Rating: math.NaN()}).Normalize(); err != nil {
		t.Fatalf("NaN normalize: %v", err)
	}
	if _, err := WriteJSON(&Metadata{Rating: math.NaN()}); err == nil {
		t.Fatal("NaN rating should fail JSON marshal")
	}
}

func TestParseErrors(t *testing.T) {
	if _, err := ParseJSON([]byte("{")); err == nil {
		t.Fatal("invalid json should fail")
	}
	if _, err := ParseNFO([]byte("")); err == nil {
		t.Fatal("empty nfo should fail")
	}
	if _, err := ParseNFO([]byte("<movie><title>x")); err == nil {
		t.Fatal("truncated nfo should fail")
	}
}

func TestParsePersonToleranceAndCredits(t *testing.T) {
	data := []byte(`<movie>
  <title>Credits</title>
  <actor>
    <name> Actor One </name>
    <role> Role </role>
    <order>bad-order</order>
    <type>Actor</type>
    <thumb> https://example.com/a.jpg </thumb>
  </actor>
  <director><name>Director One</name><thumb>https://example.com/d.jpg</thumb></director>
  <director>Plain Director</director>
  <writer><name>Writer One</name><role>Screenplay</role></writer>
  <premiered>not-a-year</premiered>
</movie>`)
	meta, err := ParseNFO(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := meta.Normalize(); err != nil {
		t.Fatal(err)
	}
	if len(meta.Actor) != 1 || meta.Actor[0].Name != "Actor One" || meta.Actor[0].Order != 0 || meta.Actor[0].Thumb == "" {
		t.Fatalf("actor = %+v", meta.Actor)
	}
	if len(meta.Director) != 2 || meta.Director[0].Name != "Director One" || meta.Director[1].Name != "Plain Director" {
		t.Fatalf("directors = %+v", meta.Director)
	}
	if len(meta.Writer) != 1 || meta.Writer[0].Role != "Screenplay" {
		t.Fatalf("writers = %+v", meta.Writer)
	}
	if meta.Year != 0 {
		t.Fatalf("invalid premiered should not yield a year: %d", meta.Year)
	}

	out, err := WriteNFO(meta)
	if err != nil {
		t.Fatal(err)
	}
	again, err := ParseNFO(out)
	if err != nil {
		t.Fatal(err)
	}
	if len(again.Director) != 2 || len(again.Writer) != 1 || len(again.Actor) != 1 {
		t.Fatalf("credit roundtrip = %+v", again)
	}
}

func TestJSONSupersetAndNormalization(t *testing.T) {
	raw := `{"schema_version":1,"type":"Movie","item":{"title":"T","provider_ids":{"tmdb":"1"},"collection_type":"Movies","genres":["","Drama","Drama"],"actor":[{"name":"A"}]}}`
	meta, err := ParseJSON([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	if meta.ProviderIDs["tmdb"] != "1" || meta.CollectionType != "Movies" {
		t.Fatalf("json-only fields = %+v", meta)
	}
	if len(meta.Genres) != 1 || meta.Genres[0] != "Drama" {
		t.Fatalf("genres = %v", meta.Genres)
	}
	if len(meta.Actor) != 1 || meta.Actor[0].Name != "A" {
		t.Fatalf("singular actor alias = %+v", meta.Actor)
	}
	nfo, err := WriteNFO(meta)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(nfo), "collection_type") {
		t.Fatal("NFO should not contain JSON-only fields")
	}
	if meta.ProviderIDs["tmdb"] != "1" {
		t.Fatal("writing NFO must not mutate provider ids")
	}
}

func TestExtraNestedAndEmptyPeople(t *testing.T) {
	data := []byte(`<movie>
  <title>X</title>
  <custom><nested><deep>1</deep></nested></custom>
  <empty/>
  <actor><name></name></actor>
</movie>`)
	meta, err := ParseNFO(data)
	if err != nil {
		t.Fatal(err)
	}
	if len(meta.Extra) != 2 {
		t.Fatalf("extra = %#v", meta.Extra)
	}
	if len(meta.Actor) != 0 {
		t.Fatalf("empty actor should be dropped after normalize: %#v", meta.Actor)
	}
	out, err := WriteNFO(meta)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "<custom>") || !strings.Contains(string(out), "<empty/>") {
		t.Fatalf("extra lost: %s", out)
	}
}

func TestNormalizeNegativeAndRounding(t *testing.T) {
	meta := &Metadata{RuntimeTicks: -1, RuntimeMinutes: -2, Genres: []string{" ", "A", "a"}}
	if err := meta.Normalize(); err != nil {
		t.Fatal(err)
	}
	if meta.RuntimeTicks != 0 || meta.RuntimeMinutes != 0 {
		t.Fatalf("negative runtime = %d/%d", meta.RuntimeTicks, meta.RuntimeMinutes)
	}
	meta = &Metadata{RuntimeTicks: TicksPerMinute + TicksPerMinute/2}
	if err := meta.Normalize(); err != nil {
		t.Fatal(err)
	}
	if meta.RuntimeMinutes != 2 {
		t.Fatalf("rounding minutes = %d", meta.RuntimeMinutes)
	}
}

func TestMalformedFieldBranches(t *testing.T) {
	fields := []string{
		"title", "originaltitle", "sorttitle", "plot", "outline", "year",
		"premiered", "rating", "officialrating", "runtime", "tagline", "format",
		"dateadded", "datemodified", "studio", "genre", "tag", "uniqueid",
	}
	for _, field := range fields {
		if _, err := ParseNFO([]byte("<movie><" + field + ">")); err == nil {
			t.Fatalf("truncated <%s> should fail", field)
		}
	}
	people := []string{
		"<movie><actor><name>",
		"<movie><actor><role>",
		"<movie><actor><thumb>",
		"<movie><actor><order>",
		"<movie><actor><unknown>",
		"<movie><director><name>",
		"<movie><writer><name>",
		"<movie><unknown><nested>",
	}
	for _, input := range people {
		if _, err := ParseNFO([]byte(input)); err == nil {
			t.Fatalf("truncated input should fail: %s", input)
		}
	}
}

func TestJSONEmptyAndWrongTypes(t *testing.T) {
	meta, err := ParseJSON([]byte(`{"schema_version":1,"type":"Movie"}`))
	if err != nil {
		t.Fatal(err)
	}
	if meta.Title != "" || meta.Actor != nil {
		t.Fatalf("empty item = %+v", meta)
	}
	if _, err := ParseJSON([]byte(`{"schema_version":1,"item":{"actor":"not-an-array"}}`)); err == nil {
		t.Fatal("wrong actor type should fail")
	}
	if _, err := WriteJSON(&Metadata{}); err != nil {
		t.Fatal(err)
	}
}
