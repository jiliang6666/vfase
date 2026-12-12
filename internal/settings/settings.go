package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"time"

	"vfast/internal/config"
	"vfast/internal/index"
)

type Settings struct {
	Analysis   Analysis                `json:"analysis"`
	Similarity index.SimilarityWeights `json:"similarity"`
	Schedules  Schedules               `json:"schedules"`
	Playback   Playback                `json:"playback"`
	Backup     Backup                  `json:"backup"`
}

type Backup struct {
	Dir           string `json:"dir"`
	RetainCount   int    `json:"retain_count"`
	IncludeImages bool   `json:"include_images"`
}

func DefaultBackup() Backup {
	return Backup{
		Dir:           "",
		RetainCount:   7,
		IncludeImages: true,
	}
}

type Playback struct {
	HWAccel            string `json:"hw_accel"`
	HardwareDevice     string `json:"hardware_device"`
	SegmentSeconds     int    `json:"segment_seconds"`
	IdleTimeoutSeconds int    `json:"idle_timeout_seconds"`
	Max4K              int    `json:"max_4k"`
	Max1080p           int    `json:"max_1080p"`
	Max720p            int    `json:"max_720p"`
	MaxRemux           int    `json:"max_remux"`
	AllowAV1Transcode  bool   `json:"allow_av1_transcode"`
}

func DefaultPlayback() Playback {
	return Playback{
		HWAccel:            "auto",
		HardwareDevice:     "/dev/dri/renderD128",
		SegmentSeconds:     2,
		IdleTimeoutSeconds: 60,
		Max4K:              1,
		Max1080p:           2,
		Max720p:            3,
		MaxRemux:           4,
		AllowAV1Transcode:  false,
	}
}

type Analysis struct {
	AutoNew         bool `json:"auto_new"`
	BackfillOnStart bool `json:"backfill_on_start"`
	Workers         int  `json:"workers"`
	Frames          int  `json:"frames"`
	Width           int  `json:"width"`
	Height          int  `json:"height"`
	TimeoutSeconds  int  `json:"timeout_seconds"`
}

type Schedule struct {
	Enabled         bool   `json:"enabled"`
	Mode            string `json:"mode"`
	IntervalMinutes int    `json:"interval_minutes"`
	DailyTime       string `json:"daily_time"`
}

type Schedules struct {
	Scan     Schedule `json:"scan"`
	Analysis Schedule `json:"analysis"`
	Backup   Schedule `json:"backup"`
}

func Default(cfg config.Analysis) Settings {
	defaults := config.Default().Analysis
	return Settings{
		Analysis: Analysis{
			AutoNew:         cfg.AutoNew,
			BackfillOnStart: cfg.BackfillOnStart,
			Workers:         firstNonzero(cfg.Workers, defaults.Workers),
			Frames:          firstNonzero(cfg.Frames, defaults.Frames),
			Width:           firstNonzero(cfg.Width, defaults.Width),
			Height:          firstNonzero(cfg.Height, defaults.Height),
			TimeoutSeconds:  firstNonzero(cfg.TimeoutSeconds, defaults.TimeoutSeconds),
		},
		Similarity: index.DefaultSimilarityWeights(),
		Schedules: Schedules{
			Scan:     Schedule{Mode: "daily", IntervalMinutes: 1440, DailyTime: "03:00"},
			Analysis: Schedule{Mode: "daily", IntervalMinutes: 1440, DailyTime: "04:00"},
			Backup:   Schedule{Mode: "daily", IntervalMinutes: 1440, DailyTime: "02:30"},
		},
		Playback: DefaultPlayback(),
		Backup:   DefaultBackup(),
	}
}

// ApplyBackupDefaults fills missing backup fields when an older client omits backup or schedules.backup.
func (s *Settings) ApplyBackupDefaults() {
	if s.Backup == (Backup{}) {
		s.Backup = DefaultBackup()
	}
	if s.Schedules.Backup == (Schedule{}) {
		s.Schedules.Backup = Schedule{Mode: "daily", IntervalMinutes: 1440, DailyTime: "02:30"}
	}
}

// ApplyPlaybackDefaults fills missing playback fields when an older client omits playback.
func (s *Settings) ApplyPlaybackDefaults() {
	def := DefaultPlayback()
	if s.Playback == (Playback{}) {
		s.Playback = def
		return
	}
	if s.Playback.HWAccel == "" {
		s.Playback.HWAccel = def.HWAccel
	}
	if s.Playback.HardwareDevice == "" {
		s.Playback.HardwareDevice = def.HardwareDevice
	}
}

func firstNonzero(value, fallback int) int {
	if value == 0 {
		return fallback
	}
	return value
}

func (s Settings) Validate() error {
	values := []struct {
		name                    string
		value, minimum, maximum int
	}{
		{"analysis.workers", s.Analysis.Workers, 1, 16},
		{"analysis.frames", s.Analysis.Frames, 2, 64},
		{"analysis.width", s.Analysis.Width, 32, 512},
		{"analysis.height", s.Analysis.Height, 32, 512},
		{"analysis.timeout_seconds", s.Analysis.TimeoutSeconds, 1, 3600},
	}
	for _, field := range values {
		if field.value < field.minimum || field.value > field.maximum {
			return fmt.Errorf("%s 必须在 %d 到 %d 之间", field.name, field.minimum, field.maximum)
		}
	}
	weights := s.Similarity
	for _, weight := range []float64{weights.Visual, weights.Rhythm, weights.Audio, weights.Tag, weights.Genre,
		weights.Cast, weights.SeriesStudio, weights.Quality, weights.Rating, weights.Feedback} {
		if math.IsNaN(weight) || weight < 0 || weight > 1 {
			return errors.New("相似度权重必须在 0 到 1 之间")
		}
	}
	if weights == (index.SimilarityWeights{}) {
		return errors.New("至少设置一项相似度权重")
	}
	if err := s.Schedules.Scan.validate(); err != nil {
		return fmt.Errorf("扫描媒体库：%w", err)
	}
	if err := s.Schedules.Analysis.validate(); err != nil {
		return fmt.Errorf("补跑视频分析：%w", err)
	}
	if s.Schedules.Backup != (Schedule{}) {
		if err := s.Schedules.Backup.validate(); err != nil {
			return fmt.Errorf("自动备份：%w", err)
		}
	}
	if s.Backup.RetainCount < 0 || s.Backup.RetainCount > 365 {
		return errors.New("backup.retain_count 必须在 0 到 365 之间")
	}
	return s.Playback.validate()
}

func (p Playback) validate() error {
	switch p.HWAccel {
	case "auto", "qsv", "vaapi", "software":
	default:
		return errors.New("playback.hw_accel 必须是 auto、qsv、vaapi 或 software")
	}
	for _, field := range []struct {
		name                    string
		value, minimum, maximum int
	}{
		{"playback.segment_seconds", p.SegmentSeconds, 1, 10},
		{"playback.idle_timeout_seconds", p.IdleTimeoutSeconds, 15, 600},
		{"playback.max_4k", p.Max4K, 1, 4},
		{"playback.max_1080p", p.Max1080p, 1, 8},
		{"playback.max_720p", p.Max720p, 1, 16},
		{"playback.max_remux", p.MaxRemux, 1, 16},
	} {
		if field.value < field.minimum || field.value > field.maximum {
			return fmt.Errorf("%s 必须在 %d 到 %d 之间", field.name, field.minimum, field.maximum)
		}
	}
	return nil
}

func (s Schedule) validate() error {
	switch s.Mode {
	case "interval":
		if s.IntervalMinutes < 5 || s.IntervalMinutes > 10080 {
			return errors.New("间隔必须在 5 到 10080 分钟之间")
		}
	case "daily":
		if _, err := time.Parse("15:04", s.DailyTime); err != nil || len(s.DailyTime) != len("15:04") {
			return errors.New("每天时间必须使用 HH:MM 格式")
		}
	default:
		return errors.New("运行方式必须为 interval 或 daily")
	}
	return nil
}

func (s Schedule) Next(now time.Time) time.Time {
	if !s.Enabled {
		return time.Time{}
	}
	if s.Mode == "interval" {
		return now.Add(time.Duration(s.IntervalMinutes) * time.Minute)
	}
	clock, err := time.Parse("15:04", s.DailyTime)
	if err != nil {
		return time.Time{}
	}
	next := time.Date(now.Year(), now.Month(), now.Day(), clock.Hour(), clock.Minute(), 0, 0, now.Location())
	if !next.After(now) {
		next = time.Date(now.Year(), now.Month(), now.Day()+1, clock.Hour(), clock.Minute(), 0, 0, now.Location())
	}
	return next
}

func Path(dataDir string) string { return filepath.Join(dataDir, "settings.json") }

func Load(dataDir string, cfg config.Analysis) (Settings, error) {
	value := Default(cfg)
	data, err := os.ReadFile(Path(dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return value, nil
	}
	if err != nil {
		return Settings{}, err
	}
	if err := json.Unmarshal(data, &value); err != nil {
		return Settings{}, err
	}
	return value, value.Validate()
}

func Save(dataDir string, value Settings) error {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	temp, err := os.CreateTemp(dataDir, ".settings-*.tmp")
	if err != nil {
		return err
	}
	tempPath := temp.Name()
	defer os.Remove(tempPath)
	_, writeErr := temp.Write(append(data, '\n'))
	closeErr := temp.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return err
	}
	return os.Rename(tempPath, Path(dataDir))
}
