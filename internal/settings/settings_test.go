package settings

import (
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
	_ "time/tzdata"

	"vfast/internal/config"
	"vfast/internal/index"
)

func TestSettingsPersistence(t *testing.T) {
	dir := t.TempDir()
	startup := config.Analysis{AutoNew: true, Workers: 2, Frames: 5}
	value, err := Load(dir, startup)
	if err != nil || !value.Analysis.AutoNew || value.Analysis.Workers != 2 ||
		value.Analysis.Frames != 5 || value.Analysis.Width != 96 || value.Schedules.Scan.Enabled {
		t.Fatalf("defaults = %+v, %v", value, err)
	}
	value.Analysis.AutoNew = false
	value.Schedules.Scan.Enabled = true
	if err := Save(dir, value); err != nil {
		t.Fatal(err)
	}
	saved, err := Load(dir, config.Default().Analysis)
	if err != nil || saved != value {
		t.Fatalf("persisted settings = %+v, %v", saved, err)
	}
	info, err := os.Stat(Path(dir))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("settings mode = %v, %v", info, err)
	}
	if err := Save(filepath.Join(dir, "missing"), value); err == nil {
		t.Fatal("saving to a missing directory succeeded")
	}
	if err := os.WriteFile(Path(dir), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir, startup); err == nil {
		t.Fatal("malformed settings loaded")
	}
	if err := os.WriteFile(Path(dir), []byte(`{"analysis":{"frames":-1}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(dir, startup); err == nil {
		t.Fatal("invalid settings loaded")
	}
}

func TestSettingsValidation(t *testing.T) {
	for _, mutate := range []func(*Settings){
		func(value *Settings) { value.Analysis.Workers = 17 },
		func(value *Settings) { value.Analysis.Frames = 1 },
		func(value *Settings) { value.Similarity = index.SimilarityWeights{} },
		func(value *Settings) { value.Similarity.Visual = math.NaN() },
		func(value *Settings) { value.Schedules.Scan.Mode = "cron" },
		func(value *Settings) { value.Schedules.Scan.DailyTime = "25:00" },
		func(value *Settings) { value.Schedules.Analysis = Schedule{Mode: "interval", IntervalMinutes: 4} },
		func(value *Settings) { value.Playback.HWAccel = "nvenc" },
		func(value *Settings) { value.Playback.SegmentSeconds = 0 },
		func(value *Settings) { value.Playback.IdleTimeoutSeconds = 5 },
		func(value *Settings) { value.Playback.Max4K = 0 },
		func(value *Settings) { value.Playback.MaxRemux = 99 },
		func(value *Settings) { value.Schedules.Backup = Schedule{Mode: "invalid"} },
		func(value *Settings) { value.Backup.RetainCount = -1 },
		func(value *Settings) { value.Backup.RetainCount = 400 },
	} {
		value := Default(config.Default().Analysis)
		mutate(&value)
		if err := value.Validate(); err == nil {
			t.Fatalf("accepted invalid settings: %+v", value)
		}
	}
	partial := Default(config.Default().Analysis)
	partial.Playback = Playback{}
	partial.Backup = Backup{}
	partial.Schedules.Backup = Schedule{}
	partial.ApplyPlaybackDefaults()
	partial.ApplyBackupDefaults()
	if err := partial.Validate(); err != nil || partial.Playback != DefaultPlayback() || partial.Backup != DefaultBackup() || partial.Schedules.Backup.Mode != "daily" {
		t.Fatalf("ApplyDefaults failed: %+v %v", partial, err)
	}
	partial.Playback = Playback{SegmentSeconds: 3, IdleTimeoutSeconds: 30, Max4K: 1, Max1080p: 2, Max720p: 3, MaxRemux: 4}
	partial.ApplyPlaybackDefaults()
	if partial.Playback.HWAccel != "auto" || partial.Playback.HardwareDevice != "/dev/dri/renderD128" {
		t.Fatalf("partial playback defaults = %+v", partial.Playback)
	}
}

func TestScheduleNext(t *testing.T) {
	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 3, 7, 20, 0, 0, 0, location)
	interval := Schedule{Enabled: true, Mode: "interval", IntervalMinutes: 7}
	daily := Schedule{Enabled: true, Mode: "daily", DailyTime: "03:30"}
	if got := interval.Next(now); !got.Equal(now.Add(7 * time.Minute)) {
		t.Fatalf("interval next = %v", got)
	}
	if got := daily.Next(now); got.Day() != 8 || got.Hour() != 3 || got.Minute() != 30 {
		t.Fatalf("daily next across DST = %v", got)
	}
	if got := daily.Next(now.Add(-19 * time.Hour)); got.Day() != 7 || got.Hour() != 3 {
		t.Fatalf("same-day next = %v", got)
	}
	daily.Enabled = false
	if !daily.Next(now).IsZero() {
		t.Fatal("disabled schedule set a time")
	}
}
