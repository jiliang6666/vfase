package api

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"vfast/internal/catalog"
	"vfast/internal/scanner"
)

// ScanTask 是一次扫描任务的对外状态。
type ScanTask struct {
	ID         string             `json:"id"`
	LibraryID  string             `json:"library_id,omitempty"`
	Status     string             `json:"status"`
	Code       int                `json:"code,omitempty"`
	Phase      string             `json:"phase,omitempty"`
	Processed  int                `json:"processed"`
	Total      int                `json:"total"`
	Percent    int                `json:"percent"`
	StartedAt  int64              `json:"started_at"`
	FinishedAt int64              `json:"finished_at,omitempty"`
	Stats      *catalog.ScanStats `json:"stats,omitempty"`
	Warnings   []scanner.Warning  `json:"warnings,omitempty"`
	Error      string             `json:"error,omitempty"`
}

type LibraryScanProgress struct {
	TaskID    string `json:"task_id"`
	Status    string `json:"status"`
	Phase     string `json:"phase"`
	Processed int    `json:"processed"`
	Total     int    `json:"total"`
	Percent   int    `json:"percent"`
	Error     string `json:"error,omitempty"`
}

type taskRegistry struct {
	mu    sync.Mutex
	tasks map[string]*ScanTask
	// running 记录正在执行的扫描：library_id -> task_id，空串代表全库扫描。
	running         map[string]string
	libraryProgress map[string]LibraryScanProgress
}

// newTaskRegistry 创建空的扫描任务注册表。
func newTaskRegistry() *taskRegistry {
	return &taskRegistry{tasks: make(map[string]*ScanTask), running: make(map[string]string),
		libraryProgress: make(map[string]LibraryScanProgress)}
}

// randomID 生成 32 位十六进制任务 ID；随机源失败时退回时间派生值。
func randomID() string {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return hex.EncodeToString([]byte(time.Now().String()))[:32]
	}
	return hex.EncodeToString(buf)
}

// startScan 启动一次扫描，返回任务快照。
func (s *Server) startScan(libraryID string) (*ScanTask, int) {
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	return s.startScanLocked(libraryID)
}

// startScanLocked requires the task registry lock.
func (s *Server) startScanLocked(libraryID string) (*ScanTask, int) {
	if s.scanCtx.Err() != nil {
		return nil, CodeConflict
	}
	if s.librarySettings.Load().loadErr != nil {
		return nil, CodeConflict
	}

	if libraryID != "" {
		if _, ok := s.libraryByID(libraryID); !ok {
			return nil, CodeLibraryNotFound
		}
		if _, busy := s.tasks.running[libraryID]; busy {
			return nil, CodeScanRunning
		}
		if _, busy := s.tasks.running[""]; busy {
			return nil, CodeScanRunning
		}
	} else {
		if len(s.tasks.running) > 0 {
			return nil, CodeScanRunning
		}
	}

	task := &ScanTask{
		ID:        randomID(),
		LibraryID: libraryID,
		Status:    "running",
		Phase:     "discover",
		StartedAt: time.Now().Unix(),
	}
	s.tasks.tasks[task.ID] = task
	s.tasks.running[libraryID] = task.ID
	libraries := s.scanLibraries(libraryID)
	for _, library := range libraries {
		s.tasks.libraryProgress[library.ID] = LibraryScanProgress{
			TaskID: task.ID, Status: "pending", Phase: "discover",
		}
	}
	s.events.Publish("scan.progress", cloneTask(task))

	s.scanWG.Go(func() { s.runScan(s.scanCtx, libraryID, task.ID, libraries) })
	return cloneTask(task), CodeOK
}

// runScan 在后台执行一次扫描并持续更新任务快照与 SSE 事件。
//
// 全库扫描并发处理启用的库；单库扫描只处理目标库。扫描完成后按
// Analysis.AutoNew 配置把新增或变化的条目加入分析队列。
func (s *Server) runScan(ctx context.Context, libraryID, taskID string, libraries []scanner.Library) {
	started := time.Now()
	lastPublish := started
	percentTotal := 0
	libraryCount := max(1, len(libraries))
	scanPhase := func() string {
		phase := "index"
		for _, library := range libraries {
			switch s.tasks.libraryProgress[library.ID].Phase {
			case "discover":
				return "discover"
			case "ingest":
				phase = "ingest"
			}
		}
		return phase
	}
	report := func(libID string, progress scanner.Progress) {
		s.tasks.mu.Lock()
		defer s.tasks.mu.Unlock()
		task := s.tasks.tasks[taskID]
		value := s.tasks.libraryProgress[libID]
		phase := progress.Phase
		if phase == "done" {
			phase = "index"
		}
		phaseChanged := value.Phase != phase
		task.Processed += progress.Processed - value.Processed
		task.Total += progress.Total - value.Total
		percentTotal += progress.Percent - value.Percent
		task.Percent = percentTotal / libraryCount
		value.Status, value.Phase = "running", phase
		value.Processed, value.Total, value.Percent = progress.Processed, progress.Total, progress.Percent
		s.tasks.libraryProgress[libID] = value
		if phaseChanged {
			task.Phase = scanPhase()
		}
		if time.Since(lastPublish) >= 200*time.Millisecond || phaseChanged || progress.Percent == 99 {
			s.events.Publish("scan.progress", cloneTask(task))
			lastPublish = time.Now()
		}
	}

	type libraryResult struct {
		result scanner.Result
		err    error
	}
	results := make([]libraryResult, len(libraries))
	finished := make([]bool, len(libraries))
	var finishedMu sync.Mutex
	var workers sync.WaitGroup
	var nextLibrary atomic.Int64
	const maxConcurrentLibraryScans = 4
	for range min(maxConcurrentLibraryScans, len(libraries)) {
		workers.Go(func() {
			for ctx.Err() == nil {
				position := int(nextLibrary.Add(1)) - 1
				if position >= len(libraries) {
					return
				}
				library := libraries[position]
				result, err := s.scanner.ScanLibrary(ctx, library, func(progress scanner.Progress) {
					report(library.ID, progress)
				})
				finishedMu.Lock()
				results[position] = libraryResult{result: result, err: err}
				finished[position] = true
				finishedMu.Unlock()
				if err != nil {
					s.tasks.mu.Lock()
					value := s.tasks.libraryProgress[library.ID]
					value.Status, value.Phase, value.Error = "failed", "done", err.Error()
					s.tasks.libraryProgress[library.ID] = value
					s.tasks.tasks[taskID].Phase = scanPhase()
					s.tasks.mu.Unlock()
				}
			}
		})
	}
	workers.Wait()

	var (
		aggregate  catalog.ScanStats
		warnings   []scanner.Warning
		changedIDs []string
		removedIDs []string
		scanErr    error
		succeeded  int
	)
	for position, entry := range results {
		if !finished[position] {
			continue
		}
		if entry.err != nil {
			scanErr = errors.Join(scanErr, entry.err)
		} else {
			succeeded++
		}
		result := entry.result
		aggregate.Added += result.Stats.Added
		aggregate.Updated += result.Stats.Updated
		aggregate.Removed += result.Stats.Removed
		aggregate.Skipped += result.Stats.Skipped
		aggregate.Errors += result.Stats.Errors
		warnings = append(warnings, result.Warnings...)
		changedIDs = append(changedIDs, result.ChangedIDs...)
		removedIDs = append(removedIDs, result.RemovedIDs...)
	}
	if s.analysis != nil && len(removedIDs) > 0 {
		if err := s.analysis.Delete(ctx, removedIDs); err != nil {
			s.log.Warn("delete removed item features failed", "error", err)
		}
	}
	s.evictItemCaches(removedIDs)
	var indexErr error
	if ctx.Err() == nil && len(libraries) > 0 {
		indexErr = s.ReloadIndex(ctx)
	}
	cancelErr := ctx.Err()
	publishErr := errors.Join(indexErr, cancelErr)
	scanErr = errors.Join(scanErr, publishErr)

	aggregate.Elapsed = time.Since(started).Milliseconds()
	s.tasks.mu.Lock()
	task := s.tasks.tasks[taskID]
	delete(s.tasks.running, libraryID)
	percentTotal = 0
	for _, library := range libraries {
		progress := s.tasks.libraryProgress[library.ID]
		switch {
		case progress.Status == "failed":
		case progress.Status == "pending":
			progress.Status = "skipped"
			progress.Error = "扫描任务中断，本库未执行。"
		case publishErr != nil:
			progress.Status = "failed"
			progress.Error = publishErr.Error()
		default:
			progress.Status = "succeeded"
			progress.Percent = 100
		}
		progress.Phase = "done"
		s.tasks.libraryProgress[library.ID] = progress
		percentTotal += progress.Percent
	}
	task.Percent = percentTotal / libraryCount
	if scanErr != nil {
		task.Status = "failed"
		task.Code = CodeScanFailed
		task.Error = scanErr.Error()
	} else {
		task.Status = "succeeded"
		task.Percent = 100
	}
	task.Phase = "done"
	task.FinishedAt = time.Now().Unix()
	task.Stats = &aggregate
	task.Warnings = warnings
	snapshot := cloneTask(task)
	s.tasks.mu.Unlock()

	if scanErr != nil {
		s.events.Publish("scan.failed", snapshot)
	} else {
		s.events.Publish("scan.finished", snapshot)
	}
	if ctx.Err() == nil && indexErr == nil && s.currentSettings().Analysis.AutoNew && len(changedIDs) > 0 {
		s.enqueueAnalysis(changedIDs)
	}
}

// handleScanStart 处理 POST /api/v1/scan。
//
// 权限：admin。请求体可选 {"library":"id"} 或 {"library_id":"id"}；
// 省略表示扫描全部启用库。返回 202 语义的 ScanTask（HTTP 200）。
// Content-Type 非 JSON 返回 1004，请求体过大返回 1005，JSON 非法返回 1003，
// 库不存在返回 1700，已有扫描运行返回 1301。
func (s *Server) handleScanStart(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Library   string `json:"library"`
		LibraryID string `json:"library_id"`
	}
	if r.ContentLength > 0 {
		if contentType := r.Header.Get("Content-Type"); !strings.HasPrefix(strings.ToLower(contentType), "application/json") {
			respondError(w, CodeUnsupportedMedia)
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			var tooLarge *http.MaxBytesError
			if errors.As(err, &tooLarge) {
				respondError(w, CodeBodyTooLarge)
				return
			}
			respondError(w, CodeInvalidBody)
			return
		}
	}
	libraryID := body.Library
	if libraryID == "" {
		libraryID = body.LibraryID
	}
	task, code := s.startScan(libraryID)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	respondOK(w, task)
}

// handleScanStatus 处理 GET /api/v1/scan/{taskId}。
//
// 权限：read。返回任务快照；任务不存在返回 1300。
func (s *Server) handleScanStatus(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("taskId")
	s.tasks.mu.Lock()
	task, ok := s.tasks.tasks[id]
	snapshot := cloneTask(task)
	s.tasks.mu.Unlock()
	if !ok {
		respondError(w, CodeScanNotFound)
		return
	}
	respondOK(w, snapshot)
}

// cloneTask 复制任务及其统计、警告切片，避免读写共享指针。
func cloneTask(task *ScanTask) *ScanTask {
	if task == nil {
		return nil
	}
	copy := *task
	if task.Stats != nil {
		stats := *task.Stats
		copy.Stats = &stats
	}
	copy.Warnings = append([]scanner.Warning(nil), task.Warnings...)
	return &copy
}

// StartScan 供 main / 测试触发扫描。
func (s *Server) StartScan(libraryID string) (*ScanTask, int) {
	return s.startScan(libraryID)
}
