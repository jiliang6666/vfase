// Command vfast 启动 vfast 媒体元数据服务。
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"vfast/internal/api"
	"vfast/internal/catalog"
	"vfast/internal/config"
)

// main 解析进程信号并调用可测试的 run 入口。
func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// run 是可测试的启动入口。返回 0 表示正常退出，非 0 表示启动或运行失败。
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "analyze" {
		return runAnalyze(ctx, args[1:], stdout, stderr)
	}
	flags := flag.NewFlagSet("vfast", flag.ContinueOnError)
	flags.SetOutput(stderr)
	configPath := flags.String("config", "config.json", "配置文件路径")
	listen := flags.String("listen", "", "覆盖监听地址")
	logLevel := flags.String("log-level", "info", "日志级别：debug/info/warn/error")
	showVer := flags.Bool("version", false, "打印版本并退出")
	if err := flags.Parse(args); err != nil {
		return 2
	}

	if *showVer {
		fmt.Fprintln(stdout, api.Version)
		return 0
	}

	logger := newLogger(*logLevel, stdout)
	cfg, err := config.Load(*configPath)
	if err != nil {
		logger.Error("load config failed", "error", err)
		return 1
	}
	if *listen != "" {
		cfg.Listen = *listen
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
	if err := store.Migrate(context.Background()); err != nil {
		logger.Error("migrate catalog failed", "error", err)
		return 1
	}

	server := api.New(cfg, store, logger)
	defer server.Close()
	if err := server.ReloadIndex(context.Background()); err != nil {
		logger.Error("load index failed", "error", err)
		return 1
	}
	if err := server.ResumeAnalysis(ctx); err != nil {
		logger.Warn("resume analysis jobs failed", "error", err)
	}
	if server.BackfillOnStart() {
		if queued, err := server.StartAnalysisBackfill(ctx); err != nil {
			logger.Warn("startup analysis backfill failed", "error", err)
		} else {
			logger.Info("startup analysis backfill queued", "items", queued)
		}
	}

	if cfg.ScanOnStart {
		if task, code := server.StartScan(""); code == 0 {
			logger.Info("startup scan scheduled", "task", task.ID)
		} else {
			logger.Warn("startup scan rejected", "code", code)
		}
	}

	httpServer := &http.Server{
		Addr:              cfg.Listen,
		Handler:           server.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("vfast listening", "addr", cfg.Listen, "version", api.Version)
		if err := httpServer.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		logger.Error("http server failed", "error", err)
		return 1
	case <-ctx.Done():
		logger.Info("shutting down")
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpServer.Shutdown(shutdownCtx); err != nil {
		logger.Warn("graceful shutdown incomplete", "error", err)
	}
	return 0
}

// newLogger 按 debug/info/warn/error 构建文本日志器，未知级别按 info 处理。
func newLogger(level string, out io.Writer) *slog.Logger {
	var parsed slog.Level
	switch strings.ToLower(level) {
	case "debug":
		parsed = slog.LevelDebug
	case "warn":
		parsed = slog.LevelWarn
	case "error":
		parsed = slog.LevelError
	default:
		parsed = slog.LevelInfo
	}
	return slog.New(slog.NewTextHandler(out, &slog.HandlerOptions{Level: parsed}))
}
