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
// 全库扫描会顺序遍历启用库；单库扫描只处理目标库。扫描完成后按
// Analysis.AutoNew 配置把新增或变化的条目加入分析队列。
func (s *Server) runScan(ctx context.Context, libraryID, taskID string, libraries []scanner.Library) {
	lastPublish := time.Now()
	report := func(libID string, progress scanner.Progress) {
		s.tasks.mu.Lock()
		task, ok := s.tasks.tasks[taskID]
		value := s.tasks.libraryProgress[libID]
		if ok && value.TaskID == taskID {
			task.Phase = progress.Phase
			task.Processed = progress.Processed
			task.Total = progress.Total
			if task.LibraryID == "" {
				task.LibraryID = libID
			}
			value.Status = "running"
			value.Phase = progress.Phase
			if value.Phase == "done" {
				value.Phase = "index"
			}
			value.Processed = max(value.Processed, progress.Processed)
			value.Total = progress.Total
			s.tasks.libraryProgress[libID] = value
			if time.Since(lastPublish) >= 200*time.Millisecond || progress.Processed == progress.Total {
				s.events.Publish("scan.progress", cloneTask(task))
				lastPublish = time.Now()
			}
		}
		s.tasks.mu.Unlock()
	}

	var (
		aggregate  catalog.ScanStats
		warnings   []scanner.Warning
		changedIDs []string
		removedIDs []string
		scanErr    error
	)
	for _, lib := range libraries {
		if err := ctx.Err(); err != nil {
			scanErr = err
			break
		}
		result, err := s.scanner.ScanLibrary(ctx, lib, func(progress scanner.Progress) {
			report(lib.ID, progress)
		})
		if err != nil {
			scanErr = err
			break
		}
		aggregate.Added += result.Stats.Added
		aggregate.Updated += result.Stats.Updated
		aggregate.Removed += result.Stats.Removed
		aggregate.Skipped += result.Stats.Skipped
		aggregate.Errors += result.Stats.Errors
		aggregate.Elapsed += result.Stats.Elapsed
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
	indexFailed := false
	if scanErr == nil {
		scanErr = s.ReloadIndex(ctx)
		indexFailed = scanErr != nil
	}

	s.tasks.mu.Lock()
	task := s.tasks.tasks[taskID]
	delete(s.tasks.running, libraryID)
	for _, library := range libraries {
		progress := s.tasks.libraryProgress[library.ID]
		switch {
		case scanErr == nil || (!indexFailed && progress.Phase == "index"):
			progress.Status = "succeeded"
		case progress.Status == "pending":
			progress.Status = "skipped"
			progress.Error = "扫描任务中断，本库未执行。"
		default:
			progress.Status = "failed"
			progress.Error = scanErr.Error()
		}
		progress.Phase = "done"
		s.tasks.libraryProgress[library.ID] = progress
	}
	if scanErr != nil {
		task.Status = "failed"
		task.Code = CodeScanFailed
		task.Error = scanErr.Error()
	} else {
		task.Status = "succeeded"
	}
	task.Phase = "done"
	task.FinishedAt = time.Now().Unix()
	task.Stats = &aggregate
	task.Warnings = warnings
	snapshot := cloneTask(task)
	s.tasks.mu.Unlock()

	if scanErr != nil {
		s.events.Publish("scan.failed", snapshot)
		return
	}
	s.events.Publish("scan.finished", snapshot)
	if s.currentSettings().Analysis.AutoNew && len(changedIDs) > 0 {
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
