package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestRunHelpExitsZero(t *testing.T) {
	for _, args := range [][]string{{"-h"}, {"-help"}, {"analyze", "-h"}, {"analyze", "-help"}} {
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), args, &stdout, &stderr); code != 0 {
			t.Fatalf("%v exit = %d, stderr = %s", args, code, stderr.String())
		}
		if !strings.Contains(stderr.String(), "Usage") {
			t.Fatalf("%v missing usage: %q", args, stderr.String())
		}
	}
}

func TestRunRejectsUnknownAndExtraArguments(t *testing.T) {
	tests := []struct {
		args []string
		want string
	}{
		{args: []string{"serve"}, want: "unknown command or unexpected argument"},
		{args: []string{"-config", "missing.json", "extra"}, want: "unknown command or unexpected argument"},
		{args: []string{"analyze", "extra"}, want: "unexpected argument"},
		{args: []string{"analyze", "-config", "missing.json", "extra"}, want: "unexpected argument"},
	}
	for _, test := range tests {
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), test.args, &stdout, &stderr); code != 2 {
			t.Fatalf("%v exit = %d, stderr = %s", test.args, code, stderr.String())
		}
		if !strings.Contains(stderr.String(), test.want) {
			t.Fatalf("%v stderr = %q, want %q", test.args, stderr.String(), test.want)
		}
	}
}

func TestRunAnalyzeRejectsNegativeNumericFlags(t *testing.T) {
	for _, flag := range []string{"-limit", "-workers", "-frames"} {
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), []string{"analyze", flag, "-1"}, &stdout, &stderr); code != 2 {
			t.Fatalf("%s exit = %d, stdout = %s, stderr = %s", flag, code, stdout.String(), stderr.String())
		}
		if !strings.Contains(stderr.String(), flag+" must be non-negative") {
			t.Fatalf("%s stderr = %q", flag, stderr.String())
		}
	}
}
