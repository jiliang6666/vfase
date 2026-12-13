package index

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"vfast/internal/model"
)

func TestSortKeysAndTimeParsing(t *testing.T) {
	if got := nameKey(&model.Item{ID: "id-1"}); got != "id-1" {
		t.Fatalf("nameKey fallback = %q", got)
	}
	if got := nameKey(&model.Item{ID: "id-1", Name: "Zed", SortName: "Alpha"}); got != "alpha" {
		t.Fatalf("nameKey = %q", got)
	}
	if got := yearKey(&model.Item{}); got != "00000000" {
		t.Fatalf("empty year = %q", got)
	}
	if got := yearKey(&model.Item{ProductionYear: 2024}); got != "00002024" {
		t.Fatalf("year key = %q", got)
	}

	dates := []string{
		"2024-01-02T03:04:05Z",
		"2024-01-02T03:04:05.123Z",
		"2024-01-02T03:04:05",
		"2024-01-02 03:04:05",
		"2024-01-02",
	}
	for _, value := range dates {
		if _, ok := parseTime(value); !ok {
			t.Fatalf("parseTime(%q) failed", value)
		}
	}
	for _, value := range []string{"", "not-a-time", "2024"} {
		if _, ok := parseTime(value); ok {
			t.Fatalf("parseTime(%q) should fail", value)
		}
	}
	if got := addedKey(&model.Item{UpdatedAt: 42}); got != "00000000000000000042" {
		t.Fatalf("added fallback = %q", got)
	}
	if got := addedKey(&model.Item{}); got != "00000000000000000000" {
		t.Fatalf("added zero = %q", got)
	}
	if got := personSortKey(model.Person{ID: "p1"}); got != "p1" {
		t.Fatalf("personSortKey fallback = %q", got)
	}
}

func TestSortKeyLookupAndCursors(t *testing.T) {
	ix := Build([]model.Item{
		{ID: "a", Name: "A", SortName: "A", Type: model.TypeMovie, UpdatedAt: 1},
		{ID: "b", Name: "B", SortName: "B", Type: model.TypeMovie, UpdatedAt: 2},
	}, []model.Person{{ID: "p1", Name: "Alice"}})

	if got := ix.entryKey("unknown", "a"); got != "a" {
		t.Fatalf("unknown sort key = %q", got)
	}
	if got := ix.entryKey(SortName, "missing"); got != "" {
		t.Fatalf("missing entry key = %q", got)
	}
	if got := ix.sortKey("unknown", &ix.items[0]); got != "a" {
		t.Fatalf("default sort key = %q", got)
	}

	badSort, _ := encodeCursor(cursorPayload{Sort: SortYear, Key: "a", ID: "a"})
	if _, err := ix.Items(Query{Cursor: badSort, Sort: SortName}); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("sort mismatch = %v", err)
	}
	missingKey, _ := encodeCursor(cursorPayload{Sort: SortName, Key: "zzz", ID: "a"})
	if _, err := ix.Items(Query{Cursor: missingKey, Sort: SortName}); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("missing sort key = %v", err)
	}
}

func TestBase64Variants(t *testing.T) {
	payload := []byte(`{"sort":"name"}`)
	values := []string{
		base64.RawStdEncoding.EncodeToString(payload),
		base64.StdEncoding.EncodeToString(payload),
		base64.RawURLEncoding.EncodeToString(payload),
		base64.URLEncoding.EncodeToString(payload),
	}
	for _, value := range values {
		decoded, err := decodeBase64(value)
		if err != nil || string(decoded) != string(payload) {
			t.Fatalf("decodeBase64(%q) = %q %v", value, decoded, err)
		}
	}
	if _, err := decodeBase64("!!!"); err == nil {
		t.Fatal("invalid base64 should fail")
	}

	// Simulate an unescaped '+' in a standard base64 cursor turning into ' ' in URL query parsing.
	plusPayload := []byte(`{"sort":"people","key":">>>","id":"?>?"}`)
	stdWithPlus := base64.RawStdEncoding.EncodeToString(plusPayload)
	if !strings.Contains(stdWithPlus, "+") {
		t.Fatalf("expected '+' in test standard base64 %q", stdWithPlus)
	}
	spaceCorrupted := strings.ReplaceAll(stdWithPlus, "+", " ")
	decoded, err := decodeBase64(spaceCorrupted)
	if err != nil || string(decoded) != string(plusPayload) {
		t.Fatalf("decodeBase64(%q) = %q %v", spaceCorrupted, decoded, err)
	}

	cursor, err := encodeCursor(cursorPayload{Sort: sortPeople, Key: ">>>", ID: "?>?"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.ContainsAny(cursor, "+/=") {
		t.Fatalf("encodeCursor emitted non-URL-safe base64: %q", cursor)
	}
	parsed, err := decodeCursor(cursor)
	if err != nil || parsed.Key != ">>>" || parsed.ID != "?>?" {
		t.Fatalf("decodeCursor(%q) = %+v %v", cursor, parsed, err)
	}
}
