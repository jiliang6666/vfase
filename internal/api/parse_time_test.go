package api

import (
	"testing"
	"time"

	"vfast/internal/model"
)

func TestParseRFC3339Fast(t *testing.T) {
	valid := []string{
		"2026-01-15T08:09:10Z",
		"2026-02-28T23:59:59.123456789Z",
		"2024-02-29T12:30:45+08:00",
		"2026-07-01T00:00:00.5-05:30",
	}
	for _, s := range valid {
		want, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			t.Fatalf("std time.Parse(%q) unexpected err: %v", s, err)
		}
		got, ok := parseRFC3339Fast(s)
		if !ok || got != want.Unix() {
			t.Fatalf("parseRFC3339Fast(%q) = (%d, %v), want (%d, true)", s, got, ok, want.Unix())
		}
	}

	invalid := []string{
		"",
		"2026-01-15",
		"2026/01/15T08:09:10Z",
		"2026-01-15 08:09:10Z",
		"2026-01-15T08:09:10",
		"2026-13-01T00:00:00Z",
		"2025-02-29T00:00:00Z",
		"2026-01-15T24:00:00Z",
		"2026-01-15T08:09:10.Z",
		"2026-01-15T08:09:10Zextra",
		"2026-01-15T08:09:10+0800",
		"2026-01-15T08:09:10+25:00",
		"2026-01-15T08:09:10X",
		"abcd-01-15T08:09:10Z",
	}
	for _, s := range invalid {
		if got, ok := parseRFC3339Fast(s); ok {
			t.Fatalf("parseRFC3339Fast(%q) = (%d, true), want false", s, got)
		}
	}

	// Verify itemAddedTimestamp fallback layouts and UpdatedAt fallback.
	if ts := itemAddedTimestamp(&model.Item{DateCreated: "2026-01-15 08:09:10"}); ts == 0 {
		t.Fatal("expected fallback datetime layout to parse")
	}
	if ts := itemAddedTimestamp(&model.Item{UpdatedAt: 1700000000}); ts != 1700000000 {
		t.Fatalf("expected UpdatedAt fallback 1700000000, got %d", ts)
	}
}
