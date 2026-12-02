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
		},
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
	for _, weight := range []float64{weights.Visual, weights.Rhythm, weights.Audio, weights.Tag, weights.Genre, weights.Cast, weights.SeriesStudio, weights.Quality} {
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
