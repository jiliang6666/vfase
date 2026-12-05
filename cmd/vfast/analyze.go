package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"vfast/internal/catalog"
	"vfast/internal/config"
	"vfast/internal/feature"
	"vfast/internal/featurestore"
	"vfast/internal/model"
	"vfast/internal/settings"
)

// runAnalyze 实现 vfast analyze 子命令。
//
// 它读取 catalog.db 与 analysis.db，筛选缺失/过期/强制重算的条目，
// 用配置的并发度调用特征提取器，最后输出 target/ok/failed 统计。
// 退出码：0 全部成功或部分成功，1 初始化/扫描/全部条目失败，2 参数错误。
func runAnalyze(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("vfast analyze", flag.ContinueOnError)
	flags.SetOutput(stderr)
	configPath := flags.String("config", "config.json", "配置文件路径")
	libraryID := flags.String("library", "", "只分析指定媒体库")
	limit := flags.Int("limit", 0, "最多分析条目数，0 表示不限")
	force := flags.Bool("force", false, "忽略已有特征，强制重算")
	workers := flags.Int("workers", 0, "分析并发数，0 表示使用配置")
	frames := flags.Int("frames", 0, "采样帧数，0 表示使用配置")
	ffmpeg := flags.String("ffmpeg", "", "覆盖 ffmpeg 路径")
	ffprobe := flags.String("ffprobe", "", "覆盖 ffprobe 路径")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "vfast analyze: unexpected argument %q\n", flags.Arg(0))
		flags.Usage()
		return 2
	}
	switch {
	case *limit < 0:
		fmt.Fprintln(stderr, "vfast analyze: -limit must be non-negative")
		return 2
	case *workers < 0:
		fmt.Fprintln(stderr, "vfast analyze: -workers must be non-negative")
		return 2
	case *frames < 0:
		fmt.Fprintln(stderr, "vfast analyze: -frames must be non-negative")
		return 2
	}

	logger := newLogger("info", stdout)
	cfg, err := config.Load(*configPath)
	if err != nil {
		logger.Error("load config failed", "error", err)
		return 1
	}
	if runtime, err := settings.Load(cfg.DataDir, cfg.Analysis); err == nil {
		cfg.Analysis.Workers = runtime.Analysis.Workers
		cfg.Analysis.Frames = runtime.Analysis.Frames
		cfg.Analysis.Width = runtime.Analysis.Width
		cfg.Analysis.Height = runtime.Analysis.Height
		cfg.Analysis.TimeoutSeconds = runtime.Analysis.TimeoutSeconds
	} else {
		logger.Warn("load runtime settings failed", "error", err)
	}
	if *workers > 0 {
		cfg.Analysis.Workers = *workers
	}
	if *frames > 0 {
		cfg.Analysis.Frames = *frames
	}
	if *ffmpeg != "" {
		cfg.Analysis.FFmpeg = *ffmpeg
	}
	if *ffprobe != "" {
		cfg.Analysis.FFprobe = *ffprobe
	}
	if err := cfg.Validate(); err != nil {
		logger.Error("invalid analysis config", "error", err)
		return 1
	}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		logger.Error("create data dir failed", "error", err)
		return 1
	}

	store, err := catalog.Open(filepath.Join(cfg.DataDir, "catalog.db"))
	if err != nil {
		logger.Error("open catalog failed", "error", err)
		return 1
	}
	defer store.Close()
	if err := store.Migrate(ctx); err != nil {
		logger.Error("migrate catalog failed", "error", err)
		return 1
	}
	features, err := featurestore.Open(filepath.Join(cfg.DataDir, "analysis.db"))
	if err != nil {
		logger.Error("open analysis db failed", "error", err)
		return 1
	}
	defer features.Close()
	lock, err := features.TryAnalysisLock(true)
	if errors.Is(err, featurestore.ErrAnalysisRunning) {
		fmt.Fprintln(stdout, "analysis: skipped because video analysis is already running")
		return 0
	}
	if err != nil {
		logger.Error("lock analysis failed", "error", err)
		return 1
	}
	defer lock.Close()
	if err := features.Migrate(ctx); err != nil {
		logger.Error("migrate analysis db failed", "error", err)
		return 1
	}

	snapshot, err := store.LoadSnapshot(ctx)
	if err != nil {
		logger.Error("load catalog failed", "error", err)
		return 1
	}
	existing, err := features.LoadAll(ctx)
	if err != nil {
		logger.Error("load features failed", "error", err)
		return 1
	}
	byItem := make(map[string]feature.Feature, len(existing))
	for _, value := range existing {
		byItem[value.ItemID] = value
	}

	var targets []model.Item
	for _, item := range snapshot.Items {
		if item.IsTVContainer() || (*libraryID != "" && item.LibraryID != *libraryID) {
			continue
		}
		if !*force {
			value, ok := byItem[item.ID]
			if ok && value.Matches(item) {
				continue
			}
			if ok {
				media, err := features.AdoptLegacy(ctx, item, value)
				if err != nil {
					logger.Error("adopt legacy feature failed", "item_id", item.ID, "error", err)
					return 1
				}
				if media != "" {
					continue
				}
			}
		}
		targets = append(targets, item)
	}
	sort.Slice(targets, func(i, j int) bool {
		if targets[i].UpdatedAt != targets[j].UpdatedAt {
			return targets[i].UpdatedAt > targets[j].UpdatedAt
		}
		return targets[i].ID < targets[j].ID
	})
	if *limit > 0 && len(targets) > *limit {
		targets = targets[:*limit]
	}
	if len(targets) == 0 {
		fmt.Fprintln(stdout, "analysis: no pending items")
		return 0
	}

	extractor := feature.NewExtractor(feature.Options{
		FFmpeg:         cfg.Analysis.FFmpeg,
		FFprobe:        cfg.Analysis.FFprobe,
		Frames:         cfg.Analysis.Frames,
		Width:          cfg.Analysis.Width,
		Height:         cfg.Analysis.Height,
		CommandTimeout: time.Duration(cfg.Analysis.TimeoutSeconds) * time.Second,
	})

	jobs := make(chan model.Item)
	var (
		done      atomic.Int64
		okCount   atomic.Int64
		failCount atomic.Int64
		wg        sync.WaitGroup
	)
	worker := func() {
		defer wg.Done()
		for item := range jobs {
			if ctx.Err() != nil {
				return
			}
			started := time.Now().Unix()
			media := feature.MediaFingerprintOf(item)
			value, err := extractor.Extract(ctx, item.Path)
			if err != nil {
				if ctx.Err() == nil {
					if saveErr := features.SaveFailed(ctx, item.ID, item.Fingerprint, started, err); saveErr != nil {
						logger.Error("save analysis failure state failed", "item_id", item.ID, "error", saveErr)
					}
					logger.Warn("analyze failed", "item_id", item.ID, "path", item.Path, "error", err)
					failCount.Add(1)
				}
			} else {
				value.ItemID = item.ID
				value.Fingerprint = item.Fingerprint
				value.MediaFingerprint = media
				if err := features.Save(ctx, value); err != nil {
					logger.Warn("save feature failed", "item_id", item.ID, "error", err)
					failCount.Add(1)
				} else {
					okCount.Add(1)
				}
			}
			processed := done.Add(1)
			if processed%100 == 0 {
				logger.Info("analysis progress", "processed", processed, "total", len(targets))
			}
		}
	}

	workerCount := cfg.Analysis.Workers
	if workerCount < 1 {
		workerCount = 1
	}
	if workerCount > len(targets) {
		workerCount = len(targets)
	}
	wg.Add(workerCount)
	for i := 0; i < workerCount; i++ {
		go worker()
	}
	for _, item := range targets {
		select {
		case jobs <- item:
		case <-ctx.Done():
			close(jobs)
			wg.Wait()
			fmt.Fprintln(stdout, "analysis: cancelled")
			return 1
		}
	}
	close(jobs)
	wg.Wait()
	if ctx.Err() != nil {
		fmt.Fprintln(stdout, "analysis: cancelled")
		return 1
	}

	fmt.Fprintf(stdout, "analysis: target=%d ok=%d failed=%d\n",
		len(targets), okCount.Load(), failCount.Load())
	if failCount.Load() > 0 && okCount.Load() == 0 {
		return 1
	}
	return 0
}
