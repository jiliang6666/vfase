// Package api 提供 vfast 的原生 HTTP 接口（/api/v1/*）。
package api

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"vfast/internal/catalog"
	"vfast/internal/config"
	"vfast/internal/feature"
	"vfast/internal/featurestore"
	"vfast/internal/index"
	"vfast/internal/model"
	"vfast/internal/scanner"
	"vfast/internal/settings"
	"vfast/internal/thumbnail"
	"vfast/internal/tokenstore"
	"vfast/internal/transcode"
	"vfast/internal/userstore"
)

// Version 是当前服务版本，构建时可通过 -ldflags 覆盖。
var Version = "0.1.0-dev"

var indexMutationBatchDelay = 2 * time.Millisecond

var requestBodyReadTimeout = 30 * time.Second

type pendingIndexMutation struct {
	mutations []index.Mutation
	done      chan struct{}
}

// Server 持有 API 依赖。元数据索引通过原子指针热替换，查询无锁。
type Server struct {
	cfg                 config.Config
	store               *catalog.Store
	tokens              *tokenstore.Store
	users               *userstore.Store
	scanner             *scanner.Scanner
	indexMu             sync.Mutex
	index               atomic.Pointer[index.Index]
	indexBatchMu        sync.Mutex
	indexPending        []pendingIndexMutation
	indexFlushing       bool
	analysis            *featurestore.Store
	featureExtract      *feature.Extractor
	analysisQueue       chan string
	analysisMu          sync.Mutex
	analysisQueued      map[string]struct{}
	analysisDirty       atomic.Bool
	analysisState       atomic.Value
	analysisWG          sync.WaitGroup
	analysisWorkMu      sync.Mutex
	analysisWorked      bool
	analysisWorkerCount int
	backupMu            sync.Mutex
	settingsWriteMu     sync.Mutex
	historySyncMu       sync.Mutex
	settingsMu          sync.RWMutex
	runtimeSettings     settings.Settings
	librarySettings     atomic.Pointer[librarySettings]
	librarySettingsRev  atomic.Uint64
	workspaceWriteMu    sync.Mutex
	workspaceRoots      atomic.Pointer[workspaceRootSettings]
	fsTasks             *fsTaskRegistry
	fsWG                sync.WaitGroup
	scheduleMu          sync.Mutex
	scheduleWG          sync.WaitGroup
	scheduleJobs        sync.WaitGroup
	schedules           map[string]scheduledTask
	events              *EventHub
	tasks               *taskRegistry
	transcoder          *transcode.Manager
	thumbnails          *thumbnail.Cache
	playbackMetrics     playbackMetrics
	metrics             *apiMetrics
	log                 *slog.Logger
	started             time.Time
	startupProblems     []string
	startupErr          error

	scanCtx        context.Context
	scanCancel     context.CancelFunc
	scanWG         sync.WaitGroup
	analysisCtx    context.Context
	analysisCancel context.CancelFunc

	changesMirror  atomic.Pointer[changesIndexMirror]
	changesBuildMu sync.Mutex
	changesCacheMu sync.RWMutex
	changesCache   *changesZeroCache
}

// New 创建一个 API 服务。
func New(cfg config.Config, store *catalog.Store, log *slog.Logger) *Server {
	return NewContext(context.Background(), cfg, store, log)
}

// NewContext 创建一个 API 服务，并使启动期的存储迁移/加载可被调用方取消。
func NewContext(ctx context.Context, cfg config.Config, store *catalog.Store, log *slog.Logger) *Server {
	if ctx == nil {
		ctx = context.Background()
	}
	if log == nil {
		log = slog.Default()
	}
	scanCtx, cancel := context.WithCancel(context.Background())
	analysisCtx, analysisCancel := context.WithCancel(context.Background())
	var startupProblems []string
	var startupErr error
	runtimeSettings, settingsErr := settings.Load(cfg.DataDir, cfg.Analysis)
	if settingsErr != nil {
		log.Warn("load runtime settings failed", "error", settingsErr)
		startupProblems = append(startupProblems, "settings: "+settingsErr.Error())
		runtimeSettings = settings.Default(cfg.Analysis)
	}
	analysisStore, err := featurestore.Open(filepath.Join(cfg.DataDir, "analysis.db"))
	if err != nil {
		log.Warn("open analysis store failed", "error", err)
		startupProblems = append(startupProblems, "analysis: "+err.Error())
		analysisStore = nil
	} else if err := analysisStore.Migrate(ctx); err != nil {
		log.Warn("migrate analysis store failed", "error", err)
		startupProblems = append(startupProblems, "analysis: "+err.Error())
		analysisStore.Close()
		analysisStore = nil
	}
	tokenStore, err := tokenstore.Open(filepath.Join(cfg.DataDir, "users.db"))
	if err != nil {
		log.Warn("open token store failed", "error", err)
		startupProblems = append(startupProblems, "tokens: "+err.Error())
		startupErr = fmt.Errorf("initialize token store: %w", err)
		tokenStore = nil
	} else if err := tokenStore.Migrate(ctx); err != nil {
		log.Warn("migrate token store failed", "error", err)
		startupProblems = append(startupProblems, "tokens: "+err.Error())
		startupErr = fmt.Errorf("initialize token store: %w", err)
		tokenStore.Close()
		tokenStore = nil
	} else if err := tokenStore.Load(ctx); err != nil {
		log.Warn("load token store failed", "error", err)
		startupProblems = append(startupProblems, "tokens: "+err.Error())
		startupErr = fmt.Errorf("initialize token store: %w", err)
		tokenStore.Close()
		tokenStore = nil
	}
	userStore, err := userstore.Open(filepath.Join(cfg.DataDir, "users.db"))
	if err != nil {
		log.Warn("open user store failed", "error", err)
		startupProblems = append(startupProblems, "users: "+err.Error())
		startupErr = fmt.Errorf("initialize user store: %w", err)
		userStore = nil
	} else if err := userStore.Migrate(ctx); err != nil {
		log.Warn("migrate user store failed", "error", err)
		startupProblems = append(startupProblems, "users: "+err.Error())
		startupErr = fmt.Errorf("initialize user store: %w", err)
		userStore.Close()
		userStore = nil
	}
	sc := scanner.New(store, cfg.Sidecar.Primary, cfg.Scan.Workers, log)
	sc.SetEmit(cfg.Sidecar.Emit)
	sc.SetFFprobe(cfg.Analysis.FFprobe)
	transcodeMgr := transcode.NewManager(cfg.Analysis.FFmpeg, cfg.ResolvedTranscodeDir(), runtimeSettings.Playback)
	transcodeMgr.SetFFprobe(cfg.Analysis.FFprobe)
	server := &Server{
		cfg:                 cfg,
		store:               store,
		tokens:              tokenStore,
		users:               userStore,
		scanner:             sc,
		analysis:            analysisStore,
		analysisQueue:       make(chan string, 4096),
		analysisQueued:      make(map[string]struct{}),
		events:              NewEventHub(),
		tasks:               newTaskRegistry(),
		fsTasks:             newFSTaskRegistry(),
		transcoder:          transcodeMgr,
		thumbnails:          thumbnail.New(filepath.Join(cfg.DataDir, "cache", "images"), 2048),
		metrics:             newAPIMetrics(),
		log:                 log,
		started:             time.Now(),
		startupProblems:     startupProblems,
		startupErr:          startupErr,
		scanCtx:             scanCtx,
		scanCancel:          cancel,
		analysisCtx:         analysisCtx,
		analysisCancel:      analysisCancel,
		analysisWorkerCount: runtimeSettings.Analysis.Workers,
		runtimeSettings:     runtimeSettings,
		schedules:           make(map[string]scheduledTask),
	}
	server.librarySettings.Store(server.loadLibrarySettings())
	server.workspaceRoots.Store(server.loadWorkspaceRootSettings())
	if analysisStore != nil && (cfg.Analysis.Workers > 0 || runtimeSettings.Analysis.AutoNew ||
		runtimeSettings.Analysis.BackfillOnStart || runtimeSettings.Schedules.Analysis.Enabled) {
		server.startAnalysisWorkers()
	}
	server.configureSchedules(runtimeSettings.Schedules, time.Now())
	server.scheduleWG.Go(server.runSchedules)
	server.scheduleWG.Go(func() { transcodeMgr.StartReaper(scanCtx) })
	return server
}

// StartupError reports a required dependency failure that must prevent the
// HTTP listener from starting. Optional analysis storage is reported through
// /health instead.
func (s *Server) StartupError() error {
	return s.startupErr
}

// Close 停止后台扫描、转码与分析。
func (s *Server) Close() {
	_ = s.CloseContext(context.Background())
}

// CloseContext 在给定期限内停止后台任务并关闭存储。超时会立即返回，
// 调用方可据此让进程以非零状态退出，避免停机无限等待。
func (s *Server) CloseContext(ctx context.Context) error {
	if s.tasks != nil {
		s.tasks.mu.Lock()
		if s.scanCancel != nil {
			s.scanCancel()
		}
		s.tasks.mu.Unlock()
	} else if s.scanCancel != nil {
		s.scanCancel()
	}
	if s.analysisCancel != nil {
		s.analysisWorkMu.Lock()
		s.analysisCancel()
		s.analysisWorkMu.Unlock()
	}
	if err := waitGroupContext(ctx, &s.scheduleWG); err != nil {
		return fmt.Errorf("wait schedules: %w", err)
	}
	if err := waitGroupContext(ctx, &s.scheduleJobs); err != nil {
		return fmt.Errorf("wait scheduled jobs: %w", err)
	}
	if s.fsTasks != nil {
		s.fsTasks.cancelAll()
	}
	if err := waitGroupContext(ctx, &s.fsWG); err != nil {
		return fmt.Errorf("wait fs tasks: %w", err)
	}
	if err := waitGroupContext(ctx, &s.scanWG); err != nil {
		return fmt.Errorf("wait scans: %w", err)
	}
	if s.transcoder != nil {
		if err := runCleanupContext(ctx, s.transcoder.StopAll); err != nil {
			return fmt.Errorf("stop transcoder: %w", err)
		}
	}
	if err := waitGroupContext(ctx, &s.analysisWG); err != nil {
		return fmt.Errorf("wait analysis: %w", err)
	}
	var errs []error
	if s.analysis != nil {
		errs = append(errs, s.analysis.Close())
	}
	if s.tokens != nil {
		errs = append(errs, s.tokens.Close())
	}
	if s.users != nil {
		errs = append(errs, s.users.Close())
	}
	return errors.Join(errs...)
}

func waitGroupContext(ctx context.Context, group *sync.WaitGroup) error {
	done := make(chan struct{})
	go func() {
		group.Wait()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func runCleanupContext(ctx context.Context, cleanup func()) error {
	done := make(chan struct{})
	go func() {
		cleanup()
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ReloadIndex 从 catalog.db 重建内存索引。
func (s *Server) ReloadIndex(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.indexMu.Lock()
	defer s.indexMu.Unlock()
	beforeSeq, beforeClean := s.store.WriteSync()
	snapshot, nextRevision, err := s.store.LoadSnapshotWithRevision(ctx)
	if err != nil {
		return fmt.Errorf("load snapshot: %w", err)
	}
	var features []feature.Feature
	if s.analysis != nil {
		loaded, err := s.analysis.LoadAll(ctx)
		if err != nil {
			s.log.Warn("load video features failed", "error", err)
		} else {
			features = loaded
			s.adoptLegacyFeatures(ctx, snapshot.Items, features)
		}
	}
	built, err := index.BuildWithFeaturesContext(ctx, snapshot.Items, snapshot.People, features)
	if err != nil {
		return fmt.Errorf("build index: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	s.index.Store(built)
	afterSeq, afterClean := s.store.WriteSync()
	if beforeClean && afterClean && beforeSeq == afterSeq {
		s.changesMirror.Store(&changesIndexMirror{
			ix:       built,
			writeSeq: beforeSeq,
			revision: nextRevision,
		})
	} else {
		s.changesMirror.Store(nil)
	}
	s.log.Info("index reloaded",
		"items", len(snapshot.Items),
		"people", len(snapshot.People),
		"features", len(features))
	return nil
}

// applyIndexPatch 在不整库重读 SQLite 的情况下串行增量替换内存索引快照。
func (s *Server) applyIndexPatch(patch func(*index.Index) *index.Index) {
	s.indexMu.Lock()
	defer s.indexMu.Unlock()
	current := s.index.Load()
	if next := patch(current); next != nil {
		s.index.Store(next)
	}
}

// applyItemMutation 合并并发写回，同一批变更只重建一次内存索引。
//
// 调用方在返回前等待自己的变更进入新快照，因此写后读仍然一致；并发写
// 在短暂防抖窗口内合并，避免每条记录都触发一次全量索引构建。
func (s *Server) applyItemMutation(mutation index.Mutation) {
	s.applyItemMutations([]index.Mutation{mutation})
}

func (s *Server) applyItemMutations(mutations []index.Mutation) {
	if len(mutations) == 0 {
		return
	}
	done := make(chan struct{})
	pending := pendingIndexMutation{
		mutations: append([]index.Mutation(nil), mutations...),
		done:      done,
	}
	s.indexBatchMu.Lock()
	s.indexPending = append(s.indexPending, pending)
	if !s.indexFlushing {
		s.indexFlushing = true
		go s.flushIndexMutations()
	}
	s.indexBatchMu.Unlock()
	<-done
}

func (s *Server) flushIndexMutations() {
	time.Sleep(indexMutationBatchDelay)
	for {
		s.indexBatchMu.Lock()
		pending := s.indexPending
		s.indexPending = nil
		if len(pending) == 0 {
			s.indexFlushing = false
			s.indexBatchMu.Unlock()
			return
		}
		s.indexBatchMu.Unlock()

		mutations := make([]index.Mutation, 0, len(pending))
		for _, batch := range pending {
			mutations = append(mutations, batch.mutations...)
		}
		s.indexMu.Lock()
		current := s.index.Load()
		mutations = currentMutations(current, mutations)
		if next := current.WithMutations(mutations); next != nil {
			s.index.Store(next)
		}
		s.indexMu.Unlock()
		for _, batch := range pending {
			close(batch.done)
		}

		s.indexBatchMu.Lock()
		if len(s.indexPending) == 0 {
			s.indexFlushing = false
			s.indexBatchMu.Unlock()
			return
		}
		s.indexBatchMu.Unlock()
	}
}

// currentMutations 丢弃已经被更高 revision 覆盖的内存写入。
//
// 写事务按 SQLite 串行提交，但 API 协程可能在提交后以不同顺序排队发布。
// 先发布新 revision、后发布旧 revision 时，必须保留数据库中的较新内容。
func currentMutations(ix *index.Index, mutations []index.Mutation) []index.Mutation {
	if ix == nil || len(mutations) == 0 {
		return mutations
	}
	seen := make(map[string]int64)
	filtered := make([]index.Mutation, 0, len(mutations))
	for _, mutation := range mutations {
		if mutation.Upsert != nil && mutation.Upsert.ChangeRevision > 0 {
			id := mutation.Upsert.ID
			revision := mutation.Upsert.ChangeRevision
			if previous, ok := seen[id]; ok && previous >= revision {
				continue
			}
			if existing, ok := ix.Item(id); ok && existing.ChangeRevision >= revision {
				continue
			}
			seen[id] = revision
		}
		filtered = append(filtered, mutation)
	}
	return filtered
}

// reloadFeatures 只重新读取分析库特征并替换内存索引特征集合，避免重复读取 catalog.db。
func (s *Server) reloadFeatures(ctx context.Context) error {
	if s.analysis == nil {
		return nil
	}
	loaded, err := s.analysis.LoadAll(ctx)
	if err != nil {
		return err
	}
	if s.index.Load() == nil {
		return nil
	}
	s.applyItemMutation(index.Mutation{Features: loaded, FeaturesSet: true})
	return nil
}

// currentIndex 返回当前只读索引快照；未完成首次构建时返回 nil。
func (s *Server) currentIndex() *index.Index { return s.index.Load() }

// Handler 构建 API 路由并挂载认证、请求 ID、日志与 panic 恢复中间件。
//
// /health 和管理页面无需认证；/api/v1 接口要求 Bearer token 或 ?api_key= 查询参数；
// 管理员接口只接受 admin token。完整接口契约见 docs/API_REFERENCE.md。
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	// 健康检查不要求认证，供负载均衡与启动探针使用。
	s.route(mux, "GET /health", s.handleHealth)
	mux.HandleFunc("GET /admin", s.handleAdminPage)
	mux.HandleFunc("GET /admin/{$}", s.handleAdminPage)
	mux.HandleFunc("GET /admin/{page}", s.handleAdminPage)
	// 服务运行状态与 SSE 事件流。
	s.route(mux, "GET /api/v1/status", s.require(accessRead, s.handleStatus))
	s.route(mux, "GET /api/v1/metrics", s.require(accessRead, s.handleMetrics))
	s.route(mux, "GET /api/v1/overview", s.require(accessRead, s.handleOverview))
	s.route(mux, "GET /api/v1/home", s.require(accessRead, s.handleHome))
	s.route(mux, "GET /api/v1/discovery", s.require(accessRead, s.handleDiscovery))
	s.route(mux, "GET /api/v1/search", s.require(accessRead, s.handleSearch))
	s.route(mux, "POST /api/v1/search/by-image", s.require(accessRead, s.handleSearchByImage))
	s.route(mux, "GET /api/v1/users", s.require(accessRead, s.handleUsers))
	s.route(mux, "GET /api/v1/movies", s.require(accessRead, s.handleMovies))
	// 字面路径与 PUT /api/v1/movies/{id} 共用前缀；避免注册无方法兜底与后者冲突。
	mux.HandleFunc("GET /api/v1/movies/stale", s.require(accessRead, s.handleStaleMovies))
	mux.HandleFunc("PUT /api/v1/movies/{id}", s.requireBearer(accessWrite, s.handleMovieUpdate))
	s.route(mux, "GET /api/v1/stats/watch", s.require(accessRead, s.handleWatchStats))
	s.route(mux, "GET /api/v1/schedules", s.require(accessRead, s.handleSchedules))
	mux.HandleFunc("POST /api/v1/schedules/{name}/run", s.requireBearer(accessAdmin, s.handleScheduleRun))
	s.route(mux, "GET /api/v1/settings", s.requireBearer(accessWrite, s.handleSettingsGet))
	mux.HandleFunc("PUT /api/v1/settings", s.requireBearer(accessWrite, s.handleSettingsPut))
	s.route(mux, "GET /api/v1/events", s.require(accessRead, s.handleEvents))
	s.route(mux, "GET /api/v1/tokens", s.requireBearer(accessAdmin, s.handleTokenList))
	mux.HandleFunc("POST /api/v1/tokens", s.requireBearer(accessAdmin, s.handleTokenCreate))
	s.route(mux, "GET /api/v1/tokens/{id}/secret", s.requireBearer(accessAdmin, s.handleTokenSecret))
	s.route(mux, "DELETE /api/v1/tokens/{id}", s.requireBearer(accessAdmin, s.handleTokenRevoke))
	s.route(mux, "POST /api/v1/jellyfin/history-sync", s.requireBearer(accessAdmin, s.handleJellyfinHistorySync))
	s.route(mux, "POST /api/v1/plans", s.requireBearer(accessAdmin, s.handlePlanCreate))
	s.route(mux, "GET /api/v1/plans/{id}", s.requireBearer(accessAdmin, s.handlePlanGet))
	s.route(mux, "POST /api/v1/plans/{id}/apply", s.requireBearer(accessAdmin, s.handlePlanApply))
	s.route(mux, "GET /api/v1/operations", s.requireBearer(accessAdmin, s.handleOperations))
	// 重复影片检测、磁盘与媒体库体检、自动备份与恢复。
	s.route(mux, "GET /api/v1/duplicates", s.require(accessRead, s.handleDuplicates))
	s.route(mux, "POST /api/v1/duplicates/cleanup-plan", s.requireBearer(accessAdmin, s.handleDuplicateCleanupPlan))
	s.route(mux, "GET /api/v1/diagnostics/storage", s.require(accessRead, s.handleDiagnosticsStorage))
	s.route(mux, "GET /api/v1/diagnostics/health", s.require(accessRead, s.handleDiagnosticsHealth))
	s.route(mux, "GET /api/v1/backups", s.requireBearer(accessAdmin, s.handleBackupList))
	mux.HandleFunc("POST /api/v1/backups", s.requireBearer(accessAdmin, s.handleBackupCreate))
	s.route(mux, "GET /api/v1/backups/{id}", s.requireBearer(accessAdmin, s.handleBackupGet))
	mux.HandleFunc("DELETE /api/v1/backups/{id}", s.requireBearer(accessAdmin, s.handleBackupDelete))
	s.route(mux, "POST /api/v1/backups/{id}/verify", s.requireBearer(accessAdmin, s.handleBackupVerify))
	s.route(mux, "POST /api/v1/backups/{id}/restore", s.requireBearer(accessAdmin, s.handleBackupRestore))

	// 媒体库列表、封面与单库统计。
	s.route(mux, "GET /api/v1/libraries", s.require(accessRead, s.handleLibraries))
	s.route(mux, "GET /api/v1/libraries/{id}/stats", s.require(accessRead, s.handleLibraryStats))
	s.route(mux, "GET /api/v1/libraries/{id}/images/{type}", s.require(accessRead, s.handleLibraryImage))
	mux.HandleFunc("POST /api/v1/libraries/{id}/images/{type}", s.requireBearer(accessWrite, s.handleLibraryImageUpload))
	mux.HandleFunc("DELETE /api/v1/libraries/{id}/images/{type}", s.requireBearer(accessWrite, s.handleLibraryImageDelete))
	s.route(mux, "GET /api/v1/library-settings", s.requireBearer(accessWrite, s.handleLibrarySettingsGet))
	s.route(mux, "PUT /api/v1/library-settings/{id}", s.requireBearer(accessWrite, s.handleLibrarySettingsPut))
	mux.HandleFunc("DELETE /api/v1/library-settings/{id}", s.requireBearer(accessWrite, s.handleLibrarySettingsDelete))

	// 远程受管目录（NAS 工作目录白名单与异步文件操作，供 av_scrape 无挂载模式使用）。
	s.route(mux, "GET /api/v1/fs/roots", s.requireBearer(accessWrite, s.handleFSRootsGet))
	s.route(mux, "PUT /api/v1/fs/workspace-roots/{id}", s.requireBearer(accessWrite, s.handleFSWorkspaceRootPut))
	mux.HandleFunc("DELETE /api/v1/fs/workspace-roots/{id}", s.requireBearer(accessWrite, s.handleFSWorkspaceRootDelete))
	s.route(mux, "GET /api/v1/fs/list", s.requireBearer(accessWrite, s.handleFSList))
	s.route(mux, "GET /api/v1/fs/stat", s.requireBearer(accessWrite, s.handleFSStat))
	s.route(mux, "POST /api/v1/fs/mkdir", s.requireBearer(accessWrite, s.handleFSMkdir))
	s.route(mux, "GET /api/v1/fs/file", s.requireBearer(accessWrite, s.handleFSFileGet))
	mux.HandleFunc("PUT /api/v1/fs/file", s.requireBearer(accessWrite, s.handleFSFilePut))
	mux.HandleFunc("PUT /api/v1/fs/upload", s.requireBearer(accessWrite, s.handleFSUpload))
	mux.HandleFunc("DELETE /api/v1/fs/file", s.requireBearer(accessWrite, s.handleFSFileDelete))
	s.route(mux, "POST /api/v1/fs/move", s.requireBearer(accessWrite, s.handleFSMove))
	s.route(mux, "GET /api/v1/fs/tasks/{id}", s.requireBearer(accessWrite, s.handleFSTaskGet))
	mux.HandleFunc("DELETE /api/v1/fs/tasks/{id}", s.requireBearer(accessWrite, s.handleFSTaskCancel))
	s.route(mux, "POST /api/v1/fs/cover-prepare", s.requireBearer(accessWrite, s.handleFSCoverPrepare))
	s.route(mux, "POST /api/v1/fs/extrafanart-reuse", s.requireBearer(accessWrite, s.handleFSExtrafanartReuse))
	s.route(mux, "POST /api/v1/fs/cleanup", s.requireBearer(accessWrite, s.handleFSCleanup))

	// 扫描需要写权限；状态查询只读。
	// /api/v1/scan/paths 与 /api/v1/scan/{taskId} 共用前缀，使用 mux.HandleFunc 避免兜底冲突。
	s.route(mux, "POST /api/v1/scan", s.require(accessWrite, s.handleScanStart))
	mux.HandleFunc("POST /api/v1/scan/paths", s.require(accessWrite, s.handleScanPaths))
	s.route(mux, "GET /api/v1/scan/{taskId}", s.require(accessRead, s.handleScanStatus))

	// 条目查询、详情、关联、相似检索与图片。
	s.route(mux, "GET /api/v1/items", s.require(accessRead, s.handleItems))
	s.route(mux, "GET /api/v1/items/{id}", s.require(accessRead, s.handleItem))
	mux.HandleFunc("DELETE /api/v1/items/{id}", s.requireBearer(accessWrite, s.handleNativeDeleteItem))
	s.route(mux, "GET /api/v1/items/{id}/related", s.require(accessRead, s.handleItemRelated))
	s.route(mux, "GET /api/v1/items/{id}/similar", s.require(accessRead, s.handleItemSimilar))
	s.route(mux, "GET /api/v1/items/{id}/recommendations", s.require(accessRead, s.handleItemRecommendations))
	s.route(mux, "GET /api/v1/items/{id}/series-recommendations", s.require(accessRead, s.handleItemSeriesRecommendations))
	s.route(mux, "GET /api/v1/items/{id}/images/{type}", s.require(accessRead, s.handleItemImage))
	mux.HandleFunc("POST /api/v1/items/{id}/images/{type}", s.requireBearer(accessWrite, s.handleNativeItemImageUpload))
	mux.HandleFunc("DELETE /api/v1/items/{id}/images/{type}", s.requireBearer(accessWrite, s.handleNativeItemImageDelete))
	s.route(mux, "PUT /api/v1/items/{id}/metadata", s.requireBearer(accessWrite, s.handleNativeItemMetadata))
	s.route(mux, "GET /api/v1/items/{id}/user-data", s.require(accessRead, s.handleNativeItemUserData))
	mux.HandleFunc("PUT /api/v1/items/{id}/user-data", s.requireBearer(accessWrite, s.handleNativeItemUserDataUpdate))
	// 这几个字面路径与 /api/v1/items/{id} 共用前缀；不能再注册无方法兜底，
	// 否则会和 items/{id} 的兜底模式冲突。错误方法由后者的兜底返回 1008。
	mux.HandleFunc("GET /api/v1/items/resume", s.require(accessRead, s.handleNativeResume))
	mux.HandleFunc("POST /api/v1/items/lookup", s.require(accessRead, s.handleNativeItemLookup))
	mux.HandleFunc("POST /api/v1/items/batch-delete", s.requireBearer(accessWrite, s.handleNativeBatchDeleteItems))
	s.route(mux, "POST /api/v1/items/tags/normalize", s.requireBearer(accessWrite, s.handleBatchTagNormalize))
	s.route(mux, "POST /api/v1/audit/metadata", s.require(accessRead, s.handleMetadataAudit))
	s.route(mux, "GET /api/v1/smart-playlists", s.require(accessRead, s.handleSmartPlaylistsList))
	mux.HandleFunc("POST /api/v1/smart-playlists", s.requireBearer(accessWrite, s.handleSmartPlaylistCreate))
	s.route(mux, "GET /api/v1/smart-playlists/{id}", s.require(accessRead, s.handleSmartPlaylistGet))
	mux.HandleFunc("PUT /api/v1/smart-playlists/{id}", s.requireBearer(accessWrite, s.handleSmartPlaylistUpdate))
	mux.HandleFunc("DELETE /api/v1/smart-playlists/{id}", s.requireBearer(accessWrite, s.handleSmartPlaylistDelete))
	s.route(mux, "GET /api/v1/smart-playlists/{id}/items", s.require(accessRead, s.handleSmartPlaylistItems))
	s.route(mux, "GET /api/v1/recommendations", s.require(accessRead, s.handleNativeRecommendations))
	s.route(mux, "GET /api/v1/recommendations/attributions", s.require(accessRead, s.handleNativeRecommendationAttributions))
	s.route(mux, "GET /api/v1/recommendations/feedback", s.require(accessRead, s.handleNativeRecommendationFeedback))
	mux.HandleFunc("POST /api/v1/recommendations/feedback/rebuild", s.requireBearer(accessWrite, s.handleNativeRecommendationFeedbackRebuild))
	s.route(mux, "GET /api/v1/recommendations/dislikes", s.require(accessRead, s.handleNativeRecommendationDislikesList))
	mux.HandleFunc("POST /api/v1/recommendations/dislikes", s.requireBearer(accessWrite, s.handleNativeRecommendationDislikeUpsert))
	s.route(mux, "DELETE /api/v1/recommendations/dislikes/{id}", s.requireBearer(accessWrite, s.handleNativeRecommendationDislikeDelete))
	// 原生播放协商、直放流、HLS Remux/转码、字幕与转码管理。
	s.route(mux, "POST /api/v1/items/{id}/playback", s.require(accessRead, s.handleNativePlayback))
	s.route(mux, "POST /api/v1/items/{id}/prewarm", s.require(accessRead, s.handleItemPrewarm))
	s.route(mux, "GET /api/v1/items/{id}/keyframes", s.require(accessRead, s.handleItemKeyframes))
	s.route(mux, "GET /api/v1/items/{id}/stream", s.require(accessRead, s.handleNativeStream))
	s.route(mux, "GET /api/v1/items/{id}/master.m3u8", s.require(accessRead, s.handleNativeMasterPlaylist))
	s.route(mux, "GET /api/v1/items/{id}/hls/{sessionId}/{file}", s.require(accessRead, s.handleNativeHLSFile))
	s.route(mux, "GET /api/v1/items/{id}/subtitles", s.require(accessRead, s.handleNativeSubtitles))
	mux.HandleFunc("POST /api/v1/items/{id}/subtitles", s.requireBearer(accessWrite, s.handleNativeSubtitleUpload))
	s.route(mux, "GET /api/v1/items/{id}/subtitles/{index}", s.require(accessRead, s.handleNativeSubtitle))
	s.route(mux, "GET /api/v1/playback/status", s.require(accessRead, s.handlePlaybackStatus))
	s.route(mux, "GET /api/v1/playback/cache", s.require(accessRead, s.handlePlaybackCache))
	s.route(mux, "GET /api/v1/playback/statistics", s.require(accessRead, s.handleWatchStatistics))
	s.route(mux, "GET /api/v1/playback/intervals", s.require(accessRead, s.handleWatchIntervals))
	mux.HandleFunc("DELETE /api/v1/playback/cache", s.requireBearer(accessWrite, s.handlePlaybackCache))
	s.route(mux, "POST /api/v1/playback/report", s.requireBearer(accessWrite, s.handleNativePlaybackReport))
	mux.HandleFunc("DELETE /api/v1/playback/transcodes/{sessionId}", s.requireBearer(accessWrite, s.handlePlaybackStopTranscode))
	// 零模型特征分析状态；未启用分析库时返回 enabled=false。
	s.route(mux, "GET /api/v1/analysis/status", s.require(accessRead, s.handleAnalysisStatus))
	s.route(mux, "POST /api/v1/analysis/backfill", s.requireBearer(accessWrite, s.handleAnalysisBackfill))

	// 人物查询、作品、合作关系与图片。
	s.route(mux, "GET /api/v1/people", s.require(accessRead, s.handlePeople))
	// 字面路径与 /api/v1/people/{id} 共用前缀；错误方法由后者的无方法兜底返回 1008。
	mux.HandleFunc("GET /api/v1/people/rankings", s.require(accessRead, s.handlePeopleRankings))
	mux.HandleFunc("GET /api/v1/people/stale", s.require(accessRead, s.handleStalePeople))
	s.route(mux, "GET /api/v1/people/{id}", s.require(accessRead, s.handlePerson))
	s.route(mux, "GET /api/v1/people/{id}/items", s.require(accessRead, s.handlePersonItems))
	s.route(mux, "GET /api/v1/people/{id}/related", s.require(accessRead, s.handlePersonRelated))
	s.route(mux, "GET /api/v1/people/{id}/images/{type}", s.require(accessRead, s.handlePersonImage))
	s.route(mux, "GET /api/v1/people/{id}/user-data", s.require(accessRead, s.handleNativeItemUserData))
	mux.HandleFunc("PUT /api/v1/people/{id}/user-data", s.requireBearer(accessWrite, s.handleNativeItemUserDataUpdate))
	mux.HandleFunc("PUT /api/v1/people/{id}/metadata", s.requireBearer(accessWrite, s.handleNativePersonMetadata))

	// 聚合维度：类型标签、用户标签、工作室与年份。
	s.route(mux, "GET /api/v1/genres", s.require(accessRead, s.handleValue("genres")))
	s.route(mux, "GET /api/v1/tags", s.require(accessRead, s.handleValue("tags")))
	s.route(mux, "GET /api/v1/studios", s.require(accessRead, s.handleValue("studios")))
	s.route(mux, "GET /api/v1/years", s.require(accessRead, s.handleValue("years")))

	// 增量变更、待补刮清单与 OpenAPI 占位。
	s.route(mux, "GET /api/v1/changes", s.require(accessRead, s.handleChanges))
	s.route(mux, "GET /api/v1/incomplete", s.require(accessRead, s.handleIncomplete))
	s.route(mux, "GET /api/v1/openapi.json", s.require(accessRead, s.handleOpenAPI))
	s.route(mux, "GET /api/v1/api-docs", s.require(accessRead, s.handleAPIDocs))
	s.registerJellyfinRoutes(mux)
	// 未知路径统一返回 1200，避免落入默认 404 文本响应。
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		respondError(w, CodeNotFound)
	})

	return s.withMiddleware(withRequestBodyDeadline(withGzipCompression(mux)))
}

// route 注册一个带方法的处理器，并为同一路径注册"方法不允许"兜底。
//
// 没有这个兜底时，catch-all "/" 会把 POST /api/v1/items 当成未知路径
// 返回 404；而契约要求返回 1008 / 405。
func (s *Server) route(mux *http.ServeMux, pattern string, handler http.HandlerFunc) {
	mux.HandleFunc(pattern, handler)
	space := strings.IndexByte(pattern, ' ')
	if space < 0 {
		return
	}
	// 同一路径注册无方法兜底；ServeMux 会把不匹配方法的请求交给它。
	mux.HandleFunc(pattern[space+1:], func(w http.ResponseWriter, r *http.Request) {
		respondError(w, CodeMethodNotAllowed)
	})
}

// withMiddleware 为所有请求补充请求 ID、访问日志与 panic 兜底。
//
// 请求 ID 优先复用调用方传入的 X-Request-ID，便于网关与客户端串联日志。
func (s *Server) withMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		requestID := r.Header.Get("X-Request-ID")
		if requestID == "" {
			requestID = randomID()[:16]
		}
		w.Header().Set("X-Request-ID", requestID)
		if s.metrics != nil {
			s.metrics.inFlight.Add(1)
			defer s.metrics.inFlight.Add(-1)
		}
		recorder := &metricsResponseWriter{ResponseWriter: w, status: http.StatusOK}

		defer func() {
			if recovered := recover(); recovered != nil {
				s.log.Error("panic recovered", "error", recovered, "path", r.URL.Path, "request_id", requestID)
				respondError(recorder, CodeInternal)
			}
			elapsed := time.Since(start)
			if s.metrics != nil {
				pattern := r.Pattern
				if pattern == "" || pattern == "/" {
					pattern = r.Method + " <other>"
				}
				s.metrics.record(pattern, recorder.status, elapsed)
			}
			if s.log != nil {
				s.log.Info("request",
					"method", r.Method, "path", r.URL.Path,
					"status", recorder.status,
					"status_elapsed_ms", elapsed.Milliseconds(),
					"request_id", requestID)
			}
		}()
		next.ServeHTTP(recorder, r)
	})
}

// withRequestBodyDeadline 为普通写请求设置请求体读取期限。GET 流式响应
// 不设置该期限，避免影响 SSE、HLS 与长下载。
func withRequestBodyDeadline(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !requestHasBody(r.Method) {
			next.ServeHTTP(w, r)
			return
		}
		controller := http.NewResponseController(w)
		if err := controller.SetReadDeadline(time.Now().Add(requestBodyReadTimeout)); err == nil {
			defer func() {
				_ = controller.SetReadDeadline(time.Time{})
			}()
		}
		next.ServeHTTP(w, r)
	})
}

func requestHasBody(method string) bool {
	switch method {
	case http.MethodPost, http.MethodPut, http.MethodPatch:
		return true
	default:
		return false
	}
}

// libraryByID 按 ID 查找配置中的媒体库。
func (s *Server) libraryByID(id string) (config.Library, bool) {
	for _, library := range s.currentLibraries() {
		if library.ID == id {
			return library, true
		}
	}
	return config.Library{}, false
}

// scanLibraries 把配置中的启用媒体库转换成扫描器输入；libraryID 非空时只保留单库。
func (s *Server) scanLibraries(libraryID string) []scanner.Library {
	var out []scanner.Library
	for _, library := range s.currentLibraries() {
		if !library.IsEnabled() {
			continue
		}
		if libraryID != "" && library.ID != libraryID {
			continue
		}
		out = append(out, scanner.Library{ID: library.ID, Name: library.Name, Roots: library.Roots})
	}
	return out
}

// handleHealth 处理 GET /health。
//
// 无需认证，返回索引中的条目数、人物数、已分析条目数与最近扫描时间。
func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	items, people, analyzed := 0, 0, 0
	if ix != nil {
		stats := ix.Stats()
		items, people, analyzed = stats.Items, stats.People, stats.Analyzed
	}
	lastScan, _ := s.store.LastScanAt(r.Context())
	components := map[string]string{
		"catalog":  "ok",
		"users":    "ok",
		"tokens":   "ok",
		"analysis": "ok",
	}
	degraded := false
	if s.users == nil {
		components["users"] = "unavailable"
		degraded = true
	}
	if s.tokens == nil {
		components["tokens"] = "unavailable"
		degraded = true
	}
	if s.analysis == nil {
		components["analysis"] = "unavailable"
		degraded = true
	}
	payload := map[string]interface{}{
		"status":       "ok",
		"items":        items,
		"people":       people,
		"analyzed":     analyzed,
		"last_scan_at": lastScan,
		"components":   components,
	}
	if degraded {
		payload["status"] = "degraded"
		if len(s.startupProblems) > 0 {
			payload["problems"] = append([]string(nil), s.startupProblems...)
		}
		writeJSON(w, http.StatusServiceUnavailable, envelope{Code: CodeInternal, Data: payload, Message: "degraded"})
		return
	}
	respondOK(w, payload)
}

// handleStatus 处理 GET /api/v1/status。
//
// 权限：read。返回版本、运行时长、索引规模、类型分布、分析数量与索引版本。
func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	stats := index.Stats{}
	content := index.ContentStats{}
	if ix != nil {
		stats = ix.Stats()
		content = ix.ContentSummary()
	}
	lastScan, _ := s.store.LastScanAt(r.Context())
	indexVersion := uint64(0)
	if ix != nil {
		indexVersion = ix.Version()
	}
	respondOK(w, map[string]interface{}{
		"version":        Version,
		"uptime_seconds": int(time.Since(s.started).Seconds()),
		"items":          stats.Items,
		"playable_items": content.PlayableItems,
		"titles":         content.Titles,
		"people":         stats.People,
		"libraries":      len(s.currentLibraries()),
		"types":          stats.Types,
		"analyzed":       stats.Analyzed,
		"index_version":  indexVersion,
		"last_scan_at":   lastScan,
	})
}

// handleLibraries 处理 GET /api/v1/libraries。
//
// 权限：read。按配置顺序返回媒体库、各自条目数以及解析后的 poster/thumb 封面；索引未建立时计数为 0。
func (s *Server) handleLibraries(w http.ResponseWriter, r *http.Request) {
	coverModeOverride := strings.TrimSpace(r.URL.Query().Get("cover_mode"))
	if coverModeOverride != "" && !config.ValidCoverMode(coverModeOverride) {
		respondError(w, CodeInvalidParam)
		return
	}
	ix := s.currentIndex()
	var items []map[string]interface{}
	typeCounts := make(map[string]map[string]int)
	itemsByLibrary := make(map[string][]*model.Item)
	if ix != nil {
		ix.ForEachMatch(index.Query{}, func(item *model.Item) bool {
			if typeCounts[item.LibraryID] == nil {
				typeCounts[item.LibraryID] = make(map[string]int)
			}
			typeCounts[item.LibraryID][item.Type]++
			itemsByLibrary[item.LibraryID] = append(itemsByLibrary[item.LibraryID], item)
			return true
		})
	}
	now := time.Now()
	for _, library := range s.currentLibraries() {
		types := typeCounts[library.ID]
		count := 0
		for _, n := range types {
			count += n
		}
		if types == nil {
			types = map[string]int{}
		}
		mode := library.EffectiveCoverMode()
		if coverModeOverride != "" {
			mode = coverModeOverride
		}
		poster, thumb := s.resolveLibraryCovers(library, itemsByLibrary[library.ID], mode, now)
		entry := map[string]interface{}{
			"id":         library.ID,
			"name":       library.Name,
			"enabled":    library.IsEnabled(),
			"roots":      library.Roots,
			"items":      count,
			"types":      types,
			"cover_mode": mode,
		}
		if poster != nil {
			entry["poster"] = poster.Meta
		}
		if thumb != nil {
			entry["thumb"] = thumb.Meta
		}
		items = append(items, entry)
	}
	respondOK(w, map[string]interface{}{"items": items})
}

// handleLibraryStats 处理 GET /api/v1/libraries/{id}/stats。
//
// 权限：read。返回指定库的总条目数与 Movie/Series/Episode 分类计数。
// 库不存在返回 1700，索引未建立返回 1900。
func (s *Server) handleLibraryStats(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, ok := s.libraryByID(id); !ok {
		respondError(w, CodeLibraryNotFound)
		return
	}
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	if s.checkReadETag(w, r, ix, false, id) {
		return
	}
	total := ix.CountMatch(index.Query{LibraryIDs: []string{id}})
	content := ix.ContentSummaryForLibrary(id)
	movies := ix.CountMatch(index.Query{LibraryIDs: []string{id}, Type: model.TypeMovie})
	series := ix.CountMatch(index.Query{LibraryIDs: []string{id}, Type: model.TypeSeries})
	episodes := ix.CountMatch(index.Query{LibraryIDs: []string{id}, Type: model.TypeEpisode})
	respondOK(w, map[string]interface{}{
		"library_id":     id,
		"items":          total,
		"playable_items": content.PlayableItems,
		"titles":         content.Titles,
		"movies":         movies,
		"series":         series,
		"episodes":       episodes,
	})
}

// handleItemImage 处理 GET /api/v1/items/{id}/images/{type}。
//
// 权限：read。type 不区分大小写，匹配 model.Image.Type；可选 index 指定同类型
// 图片序号。maxWidth/maxHeight 为空或 0 时返回原图，正整数范围为 1..8192。
// 响应为图片二进制，支持 ETag/If-None-Match、Range 与一天缓存。
// 条目或图片不存在返回 1200，参数非法返回 1001，越界返回 1002。
func (s *Server) handleItemImage(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	itemID := r.PathValue("id")
	item, ok := ix.Item(itemID)
	if !ok {
		respondError(w, CodeNotFound)
		return
	}
	kind := strings.ToLower(r.PathValue("type"))
	indexWanted := -1
	if raw := r.URL.Query().Get("index"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil {
			respondError(w, CodeInvalidParam)
			return
		}
		if value < 0 {
			respondError(w, CodeOutOfRange)
			return
		}
		indexWanted = value
	}
	maxWidth, code := parseImageDimension(r.URL.Query().Get("maxWidth"))
	if code != 0 {
		respondError(w, code)
		return
	}
	maxHeight, code := parseImageDimension(r.URL.Query().Get("maxHeight"))
	if code != 0 {
		respondError(w, code)
		return
	}
	for _, image := range item.Images {
		if strings.ToLower(image.Type) != kind {
			continue
		}
		if indexWanted >= 0 && image.Index != indexWanted {
			continue
		}
		s.serveItemImage(w, r, itemID, image, maxWidth, maxHeight)
		return
	}
	respondError(w, CodeNotFound)
}

func parseImageDimension(raw string) (int, int) {
	if raw == "" {
		return 0, 0
	}
	value, err := strconv.Atoi(raw)
	if err != nil {
		if errors.Is(err, strconv.ErrRange) {
			return 0, CodeOutOfRange
		}
		return 0, CodeInvalidParam
	}
	if value == 0 {
		return 0, 0
	}
	if value < 1 || value > thumbnail.MaxDimension {
		return 0, CodeOutOfRange
	}
	return value, 0
}

func personThumbnailCacheKey(personID string) string {
	return "person:" + personID
}

func (s *Server) publishUserDataChanged(userID, itemID string, data model.UserData) {
	if s == nil || s.events == nil || itemID == "" {
		return
	}
	var userRevision uint64
	if s.users != nil {
		userRevision = s.users.DataRevision()
	}
	s.events.Publish("user_data.changed", map[string]any{
		"user_id":                 userID,
		"item_id":                 itemID,
		"is_favorite":             data.IsFavorite,
		"played":                  data.Played,
		"playback_position_ticks": data.PlaybackPositionTicks,
		"play_count":              data.PlayCount,
		"rating":                  data.Rating,
		"user_revision":           userRevision,
	})
}

func (s *Server) serveItemImage(w http.ResponseWriter, r *http.Request, itemID string, image model.Image, maxWidth, maxHeight int) {
	s.serveResizedImage(
		w, r,
		itemID, strings.ToLower(image.Type), image.Index,
		image.Path, image.ETag, image.MtimeNS, image.SizeBytes, image.Width, image.Height,
		maxWidth, maxHeight,
	)
}

func (s *Server) serveResizedImage(
	w http.ResponseWriter,
	r *http.Request,
	cacheItemID, imageType string,
	index int,
	sourcePath, sourceETag string,
	mtimeNS, sizeBytes int64,
	sourceWidth, sourceHeight int,
	maxWidth, maxHeight int,
) {
	if maxWidth == 0 && maxHeight == 0 {
		s.serveImage(w, r, sourcePath, sourceETag, mtimeNS)
		return
	}

	etag := thumbnail.DimensionETag(sourceETag, maxWidth, maxHeight)
	// 尺寸化 ETag 在生成缩略图之前即可确定。条件请求只需要确认源文件仍
	// 存在，不能为了返回 304 再解码整张原图。
	if imageETagMatches(r, etag) {
		if info, err := os.Stat(sourcePath); err == nil && !info.IsDir() {
			writeImageCacheHeaders(w, etag)
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}
	if s.thumbnails == nil {
		s.serveImage(w, r, sourcePath, etag, mtimeNS)
		return
	}
	result, err := s.thumbnails.Get(thumbnail.Request{
		ItemID:          cacheItemID,
		Type:            imageType,
		Index:           index,
		SourcePath:      sourcePath,
		SourceETag:      sourceETag,
		SourceMTimeNS:   mtimeNS,
		SourceSizeBytes: sizeBytes,
		SourceWidth:     sourceWidth,
		SourceHeight:    sourceHeight,
		MaxWidth:        maxWidth,
		MaxHeight:       maxHeight,
	})
	if err != nil {
		if s.log != nil {
			s.log.Warn("thumbnail generation failed; serving original", "item_id", cacheItemID,
				"type", imageType, "index", index, "error", err)
		}
		s.serveImage(w, r, sourcePath, etag, mtimeNS)
		return
	}
	if result.Path != sourcePath {
		if len(result.Data) > 0 {
			serveImageBytes(w, r, filepath.Base(result.Path), result.Data, etag, result.MTimeNS)
			return
		}
		if file, err := os.Open(result.Path); err == nil {
			defer file.Close()
			serveOpenedImage(w, r, file, etag, result.MTimeNS)
			return
		}
	}
	s.serveImage(w, r, sourcePath, sourceETag, mtimeNS)
}

// handlePersonImage 处理 GET /api/v1/people/{id}/images/{type}。
//
// 权限：read。支持 maxWidth/maxHeight 服务端降采样与 ETag/304 协商；
// 当前人物模型只有一张主图，type 仅用于路由兼容，不参与筛选。
// 人物不存在、未配置图片或磁盘文件丢失都返回 1200。
func (s *Server) handlePersonImage(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	person, ok := ix.Person(r.PathValue("id"))
	if !ok || person.ImagePath == "" {
		respondError(w, CodeNotFound)
		return
	}
	maxWidth, code := parseImageDimension(r.URL.Query().Get("maxWidth"))
	if code != 0 {
		respondError(w, code)
		return
	}
	maxHeight, code := parseImageDimension(r.URL.Query().Get("maxHeight"))
	if code != 0 {
		respondError(w, code)
		return
	}
	info, err := os.Stat(person.ImagePath)
	if err != nil {
		respondError(w, CodeNotFound)
		return
	}
	mtimeNS := info.ModTime().UnixNano()
	etag := shortETag(person.ImagePath, info.Size(), mtimeNS)
	s.serveResizedImage(
		w, r,
		personThumbnailCacheKey(person.ID), "primary", 0,
		person.ImagePath, etag, mtimeNS, info.Size(), 0, 0,
		maxWidth, maxHeight,
	)
}

// serveImage 输出图片文件并实现条件请求与 Range 语义。
//
// ETag 由路径、大小和修改时间派生；If-None-Match 命中时直接返回 304，
// 其余缓存与 Range 处理交给 http.ServeContent。
func (s *Server) serveImage(w http.ResponseWriter, r *http.Request, path, etag string, mtimeNS int64) {
	file, err := os.Open(path)
	if err != nil {
		respondError(w, CodeNotFound)
		return
	}
	defer file.Close()
	serveOpenedImage(w, r, file, etag, mtimeNS)
}

func serveImageBytes(w http.ResponseWriter, r *http.Request, name string, data []byte, etag string, mtimeNS int64) {
	writeImageCacheHeaders(w, etag)
	if imageETagMatches(r, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if contentType := mime.TypeByExtension(filepath.Ext(name)); contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	http.ServeContent(w, r, name, time.Unix(0, mtimeNS), bytes.NewReader(data))
}

func serveOpenedImage(w http.ResponseWriter, r *http.Request, file *os.File, etag string, mtimeNS int64) {
	path := file.Name()
	writeImageCacheHeaders(w, etag)
	if imageETagMatches(r, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if contentType := mime.TypeByExtension(filepath.Ext(path)); contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	http.ServeContent(w, r, filepath.Base(path), time.Unix(0, mtimeNS), file)
}

func writeImageCacheHeaders(w http.ResponseWriter, etag string) {
	w.Header().Set("ETag", `"`+etag+`"`)
	w.Header().Set("Cache-Control", "public, max-age=86400")
}

// imageETagMatches 按 If-None-Match 的弱比较语义匹配逗号分隔的多值 ETag。
func imageETagMatches(r *http.Request, etag string) bool {
	header := strings.TrimSpace(r.Header.Get("If-None-Match"))
	if header == "" || etag == "" {
		return false
	}
	quoted := `"` + etag + `"`
	for _, value := range strings.Split(header, ",") {
		value = strings.TrimSpace(value)
		if value == "*" {
			return true
		}
		value = strings.TrimSpace(strings.TrimPrefix(value, "W/"))
		if value == quoted || value == etag {
			return true
		}
	}
	return false
}

// handleValue 返回指定聚合维度的 HTTP handler。
//
// kind 取 genres/tags/studios/years，结果按计数降序、同计数按名称升序。
func (s *Server) handleValue(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ix := s.currentIndex()
		if ix == nil {
			respondError(w, CodeInternal)
			return
		}
		query := index.Query{
			LibraryIDs: splitCSV(r.URL.Query().Get("library")),
			Type:       r.URL.Query().Get("type"),
		}
		if !validItemType(query.Type) {
			respondError(w, CodeInvalidParam)
			return
		}
		if s.checkReadETag(w, r, ix, false, kind) {
			return
		}
		respondOK(w, map[string]interface{}{"items": ix.ValuesFiltered(kind, query)})
	}
}

// splitCSV 解析逗号分隔参数，忽略空白项；空字符串返回 nil。
func splitCSV(value string) []string {
	if strings.TrimSpace(value) == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(value, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}

// parseInts 解析逗号分隔整数，非法项会被忽略。
func parseInts(value string) []int {
	var out []int
	for _, part := range splitCSV(value) {
		if number, err := strconv.Atoi(part); err == nil {
			out = append(out, number)
		}
	}
	return out
}

// shortETag 生成 32 位十六进制 ETag，输入包含路径、大小与纳秒修改时间。
func shortETag(path string, size, mtime int64) string {
	sum := sha1.Sum([]byte(fmt.Sprintf("%s|%d|%d", path, size, mtime)))
	return hex.EncodeToString(sum[:])[:32]
}
