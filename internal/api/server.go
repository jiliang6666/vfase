// Package api 提供 vfast 的原生 HTTP 接口（/api/v1/*）。
package api

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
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
	"vfast/internal/tokenstore"
	"vfast/internal/userstore"
)

// Version 是当前服务版本，构建时可通过 -ldflags 覆盖。
var Version = "0.1.0-dev"

// Server 持有 API 依赖。元数据索引通过原子指针热替换，查询无锁。
type Server struct {
	cfg                 config.Config
	store               *catalog.Store
	tokens              *tokenstore.Store
	users               *userstore.Store
	scanner             *scanner.Scanner
	index               atomic.Pointer[index.Index]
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
	settingsWriteMu     sync.Mutex
	settingsMu          sync.RWMutex
	runtimeSettings     settings.Settings
	librarySettings     atomic.Pointer[librarySettings]
	scheduleMu          sync.Mutex
	scheduleWG          sync.WaitGroup
	schedules           map[string]scheduledTask
	events              *EventHub
	tasks               *taskRegistry
	log                 *slog.Logger
	started             time.Time

	scanCtx        context.Context
	scanCancel     context.CancelFunc
	scanWG         sync.WaitGroup
	analysisCtx    context.Context
	analysisCancel context.CancelFunc
}

// New 创建一个 API 服务。
func New(cfg config.Config, store *catalog.Store, log *slog.Logger) *Server {
	if log == nil {
		log = slog.Default()
	}
	scanCtx, cancel := context.WithCancel(context.Background())
	analysisCtx, analysisCancel := context.WithCancel(context.Background())
	runtimeSettings, settingsErr := settings.Load(cfg.DataDir, cfg.Analysis)
	if settingsErr != nil {
		log.Warn("load runtime settings failed", "error", settingsErr)
		runtimeSettings = settings.Default(cfg.Analysis)
	}
	analysisStore, err := featurestore.Open(filepath.Join(cfg.DataDir, "analysis.db"))
	if err != nil {
		log.Warn("open analysis store failed", "error", err)
		analysisStore = nil
	} else if err := analysisStore.Migrate(context.Background()); err != nil {
		log.Warn("migrate analysis store failed", "error", err)
		analysisStore.Close()
		analysisStore = nil
	}
	tokenStore, err := tokenstore.Open(filepath.Join(cfg.DataDir, "users.db"))
	if err != nil {
		log.Warn("open token store failed", "error", err)
		tokenStore = nil
	} else if err := tokenStore.Migrate(context.Background()); err != nil {
		log.Warn("migrate token store failed", "error", err)
		tokenStore.Close()
		tokenStore = nil
	} else if err := tokenStore.Load(context.Background()); err != nil {
		log.Warn("load token store failed", "error", err)
		tokenStore.Close()
		tokenStore = nil
	}
	userStore, err := userstore.Open(filepath.Join(cfg.DataDir, "users.db"))
	if err != nil {
		log.Warn("open user store failed", "error", err)
		userStore = nil
	} else if err := userStore.Migrate(context.Background()); err != nil {
		log.Warn("migrate user store failed", "error", err)
		userStore.Close()
		userStore = nil
	}
	server := &Server{
		cfg:                 cfg,
		store:               store,
		tokens:              tokenStore,
		users:               userStore,
		scanner:             scanner.New(store, cfg.Sidecar.Primary, cfg.Scan.Workers, log),
		analysis:            analysisStore,
		analysisQueue:       make(chan string, 4096),
		analysisQueued:      make(map[string]struct{}),
		events:              NewEventHub(),
		tasks:               newTaskRegistry(),
		log:                 log,
		started:             time.Now(),
		scanCtx:             scanCtx,
		scanCancel:          cancel,
		analysisCtx:         analysisCtx,
		analysisCancel:      analysisCancel,
		analysisWorkerCount: runtimeSettings.Analysis.Workers,
		runtimeSettings:     runtimeSettings,
		schedules:           make(map[string]scheduledTask),
	}
	server.librarySettings.Store(server.loadLibrarySettings())
	if analysisStore != nil && (cfg.Analysis.Workers > 0 || runtimeSettings.Analysis.AutoNew ||
		runtimeSettings.Analysis.BackfillOnStart || runtimeSettings.Schedules.Analysis.Enabled) {
		server.startAnalysisWorkers()
	}
	server.configureSchedules(runtimeSettings.Schedules, time.Now())
	server.scheduleWG.Go(server.runSchedules)
	return server
}

// Close 停止后台扫描与分析。
func (s *Server) Close() {
	s.tasks.mu.Lock()
	s.scanCancel()
	s.tasks.mu.Unlock()
	s.scheduleWG.Wait()
	s.scanWG.Wait()
	s.analysisWorkMu.Lock()
	s.analysisCancel()
	s.analysisWorkMu.Unlock()
	s.analysisWG.Wait()
	if s.analysis != nil {
		_ = s.analysis.Close()
	}
	if s.tokens != nil {
		_ = s.tokens.Close()
	}
	if s.users != nil {
		_ = s.users.Close()
	}
}

// ReloadIndex 从 catalog.db 重建内存索引。
func (s *Server) ReloadIndex(ctx context.Context) error {
	snapshot, err := s.store.LoadSnapshot(ctx)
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
		}
	}
	s.index.Store(index.BuildWithFeatures(snapshot.Items, snapshot.People, features))
	s.log.Info("index reloaded",
		"items", len(snapshot.Items),
		"people", len(snapshot.People),
		"features", len(features))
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
	// 服务运行状态与 SSE 事件流。
	s.route(mux, "GET /api/v1/status", s.require(accessRead, s.handleStatus))
	s.route(mux, "GET /api/v1/settings", s.requireBearer(accessWrite, s.handleSettingsGet))
	mux.HandleFunc("PUT /api/v1/settings", s.requireBearer(accessWrite, s.handleSettingsPut))
	s.route(mux, "GET /api/v1/events", s.require(accessRead, s.handleEvents))
	s.route(mux, "GET /api/v1/tokens", s.requireBearer(accessAdmin, s.handleTokenList))
	mux.HandleFunc("POST /api/v1/tokens", s.requireBearer(accessAdmin, s.handleTokenCreate))
	s.route(mux, "DELETE /api/v1/tokens/{id}", s.requireBearer(accessAdmin, s.handleTokenRevoke))

	// 媒体库列表与单库统计。
	s.route(mux, "GET /api/v1/libraries", s.require(accessRead, s.handleLibraries))
	s.route(mux, "GET /api/v1/libraries/{id}/stats", s.require(accessRead, s.handleLibraryStats))
	s.route(mux, "GET /api/v1/library-settings", s.requireBearer(accessWrite, s.handleLibrarySettingsGet))
	s.route(mux, "PUT /api/v1/library-settings/{id}", s.requireBearer(accessWrite, s.handleLibrarySettingsPut))
	mux.HandleFunc("DELETE /api/v1/library-settings/{id}", s.requireBearer(accessWrite, s.handleLibrarySettingsDelete))

	// 扫描需要写权限；状态查询只读。
	s.route(mux, "POST /api/v1/scan", s.require(accessWrite, s.handleScanStart))
	s.route(mux, "GET /api/v1/scan/{taskId}", s.require(accessRead, s.handleScanStatus))

	// 条目查询、详情、关联、相似检索与图片。
	s.route(mux, "GET /api/v1/items", s.require(accessRead, s.handleItems))
	s.route(mux, "GET /api/v1/items/{id}", s.require(accessRead, s.handleItem))
	s.route(mux, "GET /api/v1/items/{id}/related", s.require(accessRead, s.handleItemRelated))
	s.route(mux, "GET /api/v1/items/{id}/similar", s.require(accessRead, s.handleItemSimilar))
	s.route(mux, "GET /api/v1/items/{id}/images/{type}", s.require(accessRead, s.handleItemImage))
	// 零模型特征分析状态；未启用分析库时返回 enabled=false。
	s.route(mux, "GET /api/v1/analysis/status", s.require(accessRead, s.handleAnalysisStatus))
	s.route(mux, "POST /api/v1/analysis/backfill", s.requireBearer(accessWrite, s.handleAnalysisBackfill))

	// 人物查询、作品、合作关系与图片。
	s.route(mux, "GET /api/v1/people", s.require(accessRead, s.handlePeople))
	s.route(mux, "GET /api/v1/people/{id}", s.require(accessRead, s.handlePerson))
	s.route(mux, "GET /api/v1/people/{id}/items", s.require(accessRead, s.handlePersonItems))
	s.route(mux, "GET /api/v1/people/{id}/related", s.require(accessRead, s.handlePersonRelated))
	s.route(mux, "GET /api/v1/people/{id}/images/{type}", s.require(accessRead, s.handlePersonImage))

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

	return s.withMiddleware(mux)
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

		defer func() {
			if recovered := recover(); recovered != nil {
				s.log.Error("panic recovered", "error", recovered, "path", r.URL.Path, "request_id", requestID)
				respondError(w, CodeInternal)
			}
			s.log.Info("request",
				"method", r.Method, "path", r.URL.Path,
				"status_elapsed_ms", time.Since(start).Milliseconds(),
				"request_id", requestID)
		}()
		next.ServeHTTP(w, r)
	})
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
	respondOK(w, map[string]interface{}{
		"status":       "ok",
		"items":        items,
		"people":       people,
		"analyzed":     analyzed,
		"last_scan_at": lastScan,
	})
}

// handleStatus 处理 GET /api/v1/status。
//
// 权限：read。返回版本、运行时长、索引规模、类型分布、分析数量与索引版本。
func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	stats := index.Stats{}
	if ix != nil {
		stats = ix.Stats()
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
// 权限：read。按配置顺序返回媒体库及各自条目数；索引未建立时计数为 0。
func (s *Server) handleLibraries(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	var items []map[string]interface{}
	for _, library := range s.currentLibraries() {
		count := 0
		if ix != nil {
			page, err := ix.Items(index.Query{LibraryIDs: []string{library.ID}, Limit: 1, WithTotal: true})
			if err == nil {
				count = page.Total
			}
		}
		items = append(items, map[string]interface{}{
			"id":      library.ID,
			"name":    library.Name,
			"enabled": library.IsEnabled(),
			"roots":   library.Roots,
			"items":   count,
		})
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
	total, _ := ix.Items(index.Query{LibraryIDs: []string{id}, Limit: 1, WithTotal: true})
	movies, _ := ix.Items(index.Query{LibraryIDs: []string{id}, Type: model.TypeMovie, Limit: 1, WithTotal: true})
	series, _ := ix.Items(index.Query{LibraryIDs: []string{id}, Type: model.TypeSeries, Limit: 1, WithTotal: true})
	episodes, _ := ix.Items(index.Query{LibraryIDs: []string{id}, Type: model.TypeEpisode, Limit: 1, WithTotal: true})
	respondOK(w, map[string]interface{}{
		"library_id": id,
		"items":      total.Total,
		"movies":     movies.Total,
		"series":     series.Total,
		"episodes":   episodes.Total,
	})
}

// handleItemImage 处理 GET /api/v1/items/{id}/images/{type}。
//
// 权限：read。type 不区分大小写，匹配 model.Image.Type；可选 index 指定同类型
// 图片序号。响应为图片二进制，支持 ETag/If-None-Match、Range 与一天缓存。
// 条目或图片不存在返回 1200，index 非法返回 1001，负数返回 1002。
func (s *Server) handleItemImage(w http.ResponseWriter, r *http.Request) {
	ix := s.currentIndex()
	if ix == nil {
		respondError(w, CodeInternal)
		return
	}
	item, ok := ix.Item(r.PathValue("id"))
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
	for _, image := range item.Images {
		if strings.ToLower(image.Type) != kind {
			continue
		}
		if indexWanted >= 0 && image.Index != indexWanted {
			continue
		}
		s.serveImage(w, r, image.Path, image.ETag, image.MtimeNS)
		return
	}
	respondError(w, CodeNotFound)
}

// handlePersonImage 处理 GET /api/v1/people/{id}/images/{type}。
//
// 权限：read。当前人物模型只有一张主图，type 仅用于路由兼容，不参与筛选。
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
	info, err := os.Stat(person.ImagePath)
	if err != nil {
		respondError(w, CodeNotFound)
		return
	}
	etag := shortETag(person.ImagePath, info.Size(), info.ModTime().UnixNano())
	s.serveImage(w, r, person.ImagePath, etag, info.ModTime().UnixNano())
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
	quotedETag := `"` + etag + `"`
	w.Header().Set("ETag", quotedETag)
	if r.Header.Get("If-None-Match") == quotedETag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if contentType := mime.TypeByExtension(filepath.Ext(path)); contentType != "" {
		w.Header().Set("Content-Type", contentType)
	}
	w.Header().Set("Cache-Control", "public, max-age=86400")
	http.ServeContent(w, r, filepath.Base(path), time.Unix(0, mtimeNS), file)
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
		respondOK(w, map[string]interface{}{"items": ix.Values(kind)})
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
