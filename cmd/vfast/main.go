// Command vfast 启动 vfast 媒体元数据服务。
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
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
	"vfast/internal/featurestore"
)

var shutdownTimeout = 10 * time.Second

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
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(stderr, "vfast: unknown command or unexpected argument %q\n", flags.Arg(0))
		flags.Usage()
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
	if err := store.Migrate(ctx); err != nil {
		if errors.Is(err, context.Canceled) {
			logger.Info("startup canceled")
			return 0
		}
		logger.Error("migrate catalog failed", "error", err)
		return 1
	}

	server := api.NewContext(ctx, cfg, store, logger)
	serverClosed := false
	defer func() {
		if serverClosed {
			return
		}
		closeCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer cancel()
		if err := server.CloseContext(closeCtx); err != nil {
			logger.Warn("server cleanup incomplete", "error", err)
		}
	}()
	if err := server.StartupError(); err != nil {
		if errors.Is(err, context.Canceled) {
			logger.Info("startup canceled")
			return 0
		}
		logger.Error("initialize required stores failed", "error", err)
		return 1
	}
	if err := ctx.Err(); err != nil {
		if errors.Is(err, context.Canceled) {
			logger.Info("startup canceled")
			return 0
		}
		logger.Error("startup canceled", "error", err)
		return 1
	}
	if err := server.ReloadIndex(ctx); err != nil {
		if errors.Is(err, context.Canceled) {
			logger.Info("startup canceled")
			return 0
		}
		logger.Error("load index failed", "error", err)
		return 1
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		logger.Info("startup canceled")
		return 0
	}
	if err := server.RecoverMaintenance(ctx); err != nil {
		if errors.Is(err, context.Canceled) {
			logger.Info("startup canceled")
			return 0
		}
		logger.Error("recover file maintenance failed", "error", err)
		return 1
	}
	if server.BackfillOnStart() {
		queued, err := server.StartAnalysisBackfill(ctx)
		switch {
		case errors.Is(err, featurestore.ErrAnalysisRunning):
			logger.Info("startup analysis backfill skipped because video analysis is already running")
		case err != nil:
			logger.Warn("startup analysis backfill failed", "error", err)
		default:
			logger.Info("startup analysis backfill queued", "items", queued)
		}
	}
	if err := server.ResumeAnalysis(ctx); err != nil {
		logger.Warn("resume analysis jobs failed", "error", err)
	}

	if cfg.ScanOnStart {
		if task, code := server.StartScan(""); code == 0 {
			logger.Info("startup scan scheduled", "task", task.ID)
		} else {
			logger.Warn("startup scan rejected", "code", code)
		}
	}

	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)
	httpServer := &http.Server{
		Addr:              cfg.Listen,
		Handler:           server.Handler(),
		Protocols:         protocols,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	listener, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		logger.Error("http server failed", "error", err)
		return 1
	}
	defer listener.Close()
	errCh := make(chan error, 1)
	logger.Info("vfast listening", "addr", listener.Addr().String(), "version", api.Version)
	go func() {
		if err := httpServer.Serve(listener); err != nil && err != http.ErrServerClosed {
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

	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	shutdownErr := httpServer.Shutdown(shutdownCtx)
	if shutdownErr != nil {
		logger.Warn("graceful shutdown incomplete", "error", shutdownErr)
		_ = httpServer.Close()
	}
	cleanupErr := server.CloseContext(shutdownCtx)
	serverClosed = true
	if cleanupErr != nil {
		logger.Warn("server cleanup incomplete", "error", cleanupErr)
	}
	if shutdownErr != nil || cleanupErr != nil {
		return 1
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
