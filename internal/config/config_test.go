package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestLoadAppliesDefaults(t *testing.T) {
	cfg, err := Load(writeConfig(t, `{"tokens":{"admin":"secret"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != "127.0.0.1:8090" || cfg.DataDir != "./data" {
		t.Errorf("defaults = %+v", cfg)
	}
	if cfg.Sidecar.Primary != "nfo" || len(cfg.Sidecar.Emit) != 1 || cfg.Sidecar.Emit[0] != "nfo" {
		t.Errorf("sidecar defaults = %+v", cfg.Sidecar)
	}
	if cfg.Scan.Workers != 4 {
		t.Errorf("workers = %d", cfg.Scan.Workers)
	}
	if !cfg.Analysis.AutoNew || cfg.Analysis.BackfillOnStart ||
		cfg.Analysis.Workers != 1 || cfg.Analysis.Frames != 8 ||
		cfg.Analysis.Width != 96 || cfg.Analysis.Height != 96 ||
		cfg.Analysis.FFmpeg != "ffmpeg" || cfg.Analysis.FFprobe != "ffprobe" {
		t.Errorf("analysis defaults = %+v", cfg.Analysis)
	}
	if cfg.Tokens.Read != "secret" {
		t.Errorf("read token should fall back to admin, got %q", cfg.Tokens.Read)
	}
}

func TestLoadRejectsBadInput(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "missing.json")); err == nil {
		t.Fatal("missing file should fail")
	}
	if _, err := Load(writeConfig(t, `{`)); err == nil {
		t.Fatal("invalid json should fail")
	}
}

func TestValidate(t *testing.T) {
	base := Config{
		Tokens:  Tokens{Admin: "a"},
		Sidecar: Sidecar{Primary: "nfo"},
	}
	valid := base
	valid.Libraries = []Library{{ID: "lib-1", Roots: []string{"/volume1/a"}}}

	cases := []struct {
		name   string
		mutate func(*Config)
		want   string
	}{
		{"missing admin", func(c *Config) { c.Tokens.Admin = "" }, "tokens.admin"},
		{"bad primary", func(c *Config) { c.Sidecar.Primary = "xml" }, "sidecar.primary"},
		{"bad emit", func(c *Config) { c.Sidecar.Emit = []string{"yaml"} }, "sidecar.emit"},
		{"empty library id", func(c *Config) { c.Libraries[0].ID = "" }, "library.id"},
		{"bad library id", func(c *Config) { c.Libraries[0].ID = "bad id" }, "library.id"},
		{"duplicate library", func(c *Config) { c.Libraries = append(c.Libraries, c.Libraries[0]) }, "重复"},
		{"relative root", func(c *Config) { c.Libraries[0].Roots = []string{"media"} }, "绝对路径"},
		{"bad analysis workers", func(c *Config) { c.Analysis.Workers = 17 }, "analysis.workers"},
		{"bad analysis frames", func(c *Config) { c.Analysis.Frames = 1 }, "analysis.frames"},
		{"bad analysis size", func(c *Config) { c.Analysis.Width = 8 }, "analysis.width/height"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := valid
			cfg.Libraries = append([]Library(nil), valid.Libraries...)
			tc.mutate(&cfg)
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want contains %q", err, tc.want)
			}
		})
	}
	if err := valid.Validate(); err != nil {
		t.Fatalf("valid config rejected: %v", err)
	}
}

func TestNestedRoots(t *testing.T) {
	cfg := Config{
		Tokens:  Tokens{Admin: "a"},
		Sidecar: Sidecar{Primary: "nfo"},
		Libraries: []Library{
			{ID: "a", Roots: []string{"/volume1/media"}},
			{ID: "b", Roots: []string{"/volume1/media/sub"}},
		},
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("nested roots should fail")
	}
	cfg.Libraries = []Library{
		{ID: "a", Roots: []string{"/volume1/media"}},
		{ID: "b", Roots: []string{"/volume2/media"}},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("sibling roots rejected: %v", err)
	}
	cfg.Libraries[0].Roots = []string{"/volume1/caf\u00e9", "/volume1/cafe\u0301"}
	if err := cfg.Validate(); err == nil {
		t.Fatal("roots with equivalent Unicode spelling should fail")
	}
}

func TestLibraryEnabled(t *testing.T) {
	if !(Library{}).IsEnabled() {
		t.Fatal("default should be enabled")
	}
	disabled := false
	if (Library{Enabled: &disabled}).IsEnabled() {
		t.Fatal("explicit false should be disabled")
	}
	enabled := true
	if !(Library{Enabled: &enabled}).IsEnabled() {
		t.Fatal("explicit true should be enabled")
	}
}

func TestWorkersDefault(t *testing.T) {
	cfg := Config{Tokens: Tokens{Admin: "a"}, Sidecar: Sidecar{Primary: "json"}, Scan: Scan{Workers: -1}}
	cfg.applyDefaults()
	if cfg.Scan.Workers != 4 {
		t.Fatalf("workers = %d", cfg.Scan.Workers)
	}
	if cfg.Sidecar.Emit[0] != "json" {
		t.Fatalf("emit should default to primary, got %v", cfg.Sidecar.Emit)
	}
}

func TestLoadValidationError(t *testing.T) {
	if _, err := Load(writeConfig(t, `{"tokens":{}}`)); err == nil {
		t.Fatal("Load should surface validate errors")
	}
}

func TestIsWithinError(t *testing.T) {
	if isWithin("relative-path", "/absolute-path") {
		t.Fatal("mixing relative and absolute paths should not be considered within")
	}
	if !isWithin("/volume1/media/sub", "/volume1/media") {
		t.Fatal("child should be within parent")
	}
}

func TestResolvedTranscodeDirAndValidation(t *testing.T) {
	cfg := Config{DataDir: "/var/lib/vfast", Tokens: Tokens{Admin: "a"}, Sidecar: Sidecar{Primary: "nfo"}}
	if got := cfg.ResolvedTranscodeDir(); got != filepath.Join("/var/lib/vfast", "transcode") {
		t.Fatalf("default transcode dir = %q", got)
	}
	cfg.TranscodeDir = " /dev/shm/vfast-transcode/ "
	if got := cfg.ResolvedTranscodeDir(); got != filepath.Clean("/dev/shm/vfast-transcode") {
		t.Fatalf("configured transcode dir = %q", got)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid transcode_dir rejected: %v", err)
	}
	cfg.TranscodeDir = "/tmp/bad\x00path"
	if err := cfg.Validate(); err == nil {
		t.Fatal("transcode_dir with NUL byte should fail")
	}
}

func TestValidateWorkspaceRoots(t *testing.T) {
	cfg := Config{
		DataDir:        "/var/lib/vfast",
		Tokens:         Tokens{Admin: "a"},
		Sidecar:        Sidecar{Primary: "nfo"},
		WorkspaceRoots: []WorkspaceRoot{{ID: "dl", Name: "下载目录", Path: "/volume1/downloads"}},
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("valid workspace_roots rejected: %v", err)
	}
	for _, bad := range [][]WorkspaceRoot{
		{{ID: "", Name: "DL", Path: "/volume1/dl"}},
		{{ID: "bad id", Name: "DL", Path: "/volume1/dl"}},
		{{ID: "dl", Name: " ", Path: "/volume1/dl"}},
		{{ID: "dl", Name: "DL", Path: "rel/path"}},
		{{ID: "dl", Name: "DL", Path: "/"}},
		{{ID: "dl", Name: "DL", Path: "/volume1/bad\x00path"}},
		{{ID: "dl", Name: "A", Path: "/volume1/a"}, {ID: "dl", Name: "B", Path: "/volume1/b"}},
		{{ID: "a", Name: "A", Path: "/volume1/same"}, {ID: "b", Name: "B", Path: "/volume1/same"}},
	} {
		cfg.WorkspaceRoots = bad
		if err := cfg.Validate(); err == nil {
			t.Fatalf("expected validation error for %+v", bad)
		}
	}
}

func TestLibraryCoverModeValidation(t *testing.T) {
	if got := (Library{}).EffectiveCoverMode(); got != CoverModeLatest {
		t.Fatalf("default EffectiveCoverMode = %q, want %q", got, CoverModeLatest)
	}
	for _, valid := range []string{CoverModeLatest, CoverModeTopRated, CoverModeDaily} {
		if !ValidCoverMode(valid) {
			t.Fatalf("ValidCoverMode(%q) = false", valid)
		}
		lib := Library{ID: "lib", Name: "Lib", Roots: []string{"/media"}, CoverMode: valid}
		if lib.EffectiveCoverMode() != valid {
			t.Fatalf("EffectiveCoverMode = %q, want %q", lib.EffectiveCoverMode(), valid)
		}
		if err := ValidateLibraries([]Library{lib}); err != nil {
			t.Fatalf("ValidateLibraries(%q) failed: %v", valid, err)
		}
	}
	if ValidCoverMode("random") {
		t.Fatal("ValidCoverMode(random) should be false")
	}
	if err := ValidateLibraries([]Library{{ID: "lib", Name: "Lib", Roots: []string{"/media"}, CoverMode: "random"}}); err == nil {
		t.Fatal("invalid cover_mode should fail ValidateLibraries")
	}
}
