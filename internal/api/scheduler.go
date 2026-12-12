package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"vfast/internal/featurestore"
	"vfast/internal/settings"
	"vfast/internal/userstore"
)

type ScheduleStatus struct {
	LastRunAt    int64  `json:"last_run_at,omitempty"`
	NextRunAt    int64  `json:"next_run_at,omitempty"`
	LastRunLocal string `json:"last_run_local,omitempty"`
	NextRunLocal string `json:"next_run_local,omitempty"`
	LastResult   string `json:"last_result,omitempty"`
	LastState    string `json:"last_state,omitempty"`
	Running      bool   `json:"running"`
}

type scheduledTask struct {
	config settings.Schedule
	next   time.Time
	status ScheduleStatus
}

var scheduleNames = [...]string{"scan", "analysis", "backup"}

func (s *Server) configureSchedules(value settings.Schedules, now time.Time) {
	s.scheduleMu.Lock()
	defer s.scheduleMu.Unlock()
	for name, config := range map[string]settings.Schedule{"scan": value.Scan, "analysis": value.Analysis, "backup": value.Backup} {
		task := s.schedules[name]
		if task.config != config {
			task.config = config
			task.next = config.Next(now)
			s.schedules[name] = task
		}
	}
}

func (s *Server) runSchedules() {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.scanCtx.Done():
			return
		case <-ticker.C:
			s.runDueSchedules(s.scanCtx, time.Now())
		}
	}
}

func (s *Server) runDueSchedules(ctx context.Context, now time.Time) {
	for _, name := range scheduleNames {
		if ctx.Err() != nil || s.currentIndex() == nil {
			return
		}
		s.scheduleMu.Lock()
		task := s.schedules[name]
		if task.next.IsZero() || task.next.After(now) || task.status.Running {
			s.scheduleMu.Unlock()
			continue
		}
		task.next = task.config.Next(now)
		s.schedules[name] = task
		s.scheduleMu.Unlock()

		_ = s.executeSchedule(ctx, name, "schedule")
	}
}

type scheduleExecution struct {
	RunID   int64  `json:"run_id,omitempty"`
	TaskID  string `json:"task_id,omitempty"`
	Message string `json:"message"`
	Code    int    `json:"code"`
}

func (s *Server) executeSchedule(ctx context.Context, name, trigger string) scheduleExecution {
	execution := scheduleExecution{Code: CodeOK}
	now := time.Now()
	s.scheduleMu.Lock()
	if s.schedules == nil {
		s.schedules = make(map[string]scheduledTask)
	}
	task := s.schedules[name]
	if task.status.Running {
		s.scheduleMu.Unlock()
		execution.Code = CodeConflict
		execution.Message = "该任务正在运行。"
		return execution
	}
	task.status.Running = true
	task.status.LastRunAt = now.Unix()
	task.status.LastRunLocal = now.Format("01-02 15:04")
	task.status.LastResult = ""
	task.status.LastState = "running"
	s.schedules[name] = task
	s.scheduleMu.Unlock()

	if s.users != nil {
		runID, err := s.users.RecordTaskStart(ctx, name, trigger)
		if err != nil {
			s.log.Warn("record schedule start failed", "task", name, "error", err)
		} else {
			execution.RunID = runID
		}
	}
	if name == "scan" {
		task, code := s.StartScan("")
		if code != CodeOK {
			execution.Code = code
			execution.Message = codeMessages[code]
			s.finishSchedule(ctx, name, execution.RunID, "failed", execution.Message)
			return execution
		}
		execution.TaskID = task.ID
		execution.Message = "扫描已启动"
		s.scheduleJobs.Go(func() {
			s.waitScanHistory(s.scanCtx, name, execution.RunID, task.ID)
		})
		return execution
	}
	if name == "backup" {
		info, code := s.runBackup(ctx, trigger)
		if code != CodeOK {
			execution.Code = code
			execution.Message = codeMessages[code]
			s.finishSchedule(ctx, name, execution.RunID, "failed", execution.Message)
			return execution
		}
		execution.TaskID = info.ID
		execution.Message = fmt.Sprintf("备份完成：%s（%d 个文件）", info.ID, info.FileCount)
		s.finishSchedule(ctx, name, execution.RunID, "succeeded", execution.Message)
		return execution
	}
	queued, err := s.requestAnalysisBackfill(ctx, false)
	if errors.Is(err, featurestore.ErrAnalysisRunning) {
		execution.Message = "正在分析视频，已跳过本次补跑"
		s.finishSchedule(ctx, name, execution.RunID, "skipped", execution.Message)
		return execution
	}
	if err != nil {
		s.log.Warn("scheduled analysis backfill failed", "error", err)
		execution.Code = CodeInternal
		execution.Message = "分析补跑入队失败"
		s.finishSchedule(ctx, name, execution.RunID, "failed", execution.Message)
		return execution
	}
	if queued > 0 {
		execution.Message = fmt.Sprintf("已入队 %d 条，等待后台分析", queued)
		s.finishSchedule(ctx, name, execution.RunID, "queued", execution.Message)
		return execution
	}
	execution.Message = "没有待补跑任务"
	s.finishSchedule(ctx, name, execution.RunID, "succeeded", execution.Message)
	return execution
}

func (s *Server) finishSchedule(ctx context.Context, name string, runID int64, status, message string) {
	s.scheduleMu.Lock()
	if task, ok := s.schedules[name]; ok {
		task.status.Running = false
		task.status.LastState = status
		task.status.LastResult = message
		s.schedules[name] = task
	}
	s.scheduleMu.Unlock()
	if s.users != nil && runID != 0 {
		if err := s.users.FinishTaskRun(context.WithoutCancel(ctx), runID, status, message); err != nil {
			s.log.Warn("record schedule finish failed", "run", runID, "error", err)
		}
	}
}

func (s *Server) waitScanHistory(ctx context.Context, name string, runID int64, taskID string) {
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			s.finishSchedule(ctx, name, runID, "interrupted", "服务停止")
			return
		case <-ticker.C:
			s.tasks.mu.Lock()
			task, ok := s.tasks.tasks[taskID]
			var status, message string
			if ok {
				status = task.Status
				if task.Error != "" {
					message = task.Error
				} else if task.Stats != nil {
					message = fmt.Sprintf("新增 %d，更新 %d，移除 %d", task.Stats.Added, task.Stats.Updated, task.Stats.Removed)
				}
			}
			s.tasks.mu.Unlock()
			if !ok {
				s.finishSchedule(ctx, name, runID, "unknown", "任务状态不可用")
				return
			}
			if status == "running" {
				continue
			}
			s.finishSchedule(ctx, name, runID, status, message)
			return
		}
	}
}

func (s *Server) scheduleStatuses() map[string]ScheduleStatus {
	s.scheduleMu.Lock()
	defer s.scheduleMu.Unlock()
	out := make(map[string]ScheduleStatus, len(s.schedules))
	for name, task := range s.schedules {
		status := task.status
		if !task.next.IsZero() {
			status.NextRunAt = task.next.Unix()
			status.NextRunLocal = task.next.Format("01-02 15:04")
		}
		if status.LastRunAt != 0 {
			status.LastRunLocal = time.Unix(status.LastRunAt, 0).Format("01-02 15:04")
		}
		out[name] = status
	}
	return out
}

func (s *Server) handleSchedules(w http.ResponseWriter, r *http.Request) {
	value := s.currentSettings().Schedules
	statuses := s.scheduleStatuses()
	items := make([]map[string]any, 0, len(scheduleNames))
	for _, name := range scheduleNames {
		item := map[string]any{"name": name, "status": statuses[name]}
		switch name {
		case "scan":
			item["config"] = value.Scan
		case "analysis":
			item["config"] = value.Analysis
		case "backup":
			item["config"] = value.Backup
		}
		if s.users != nil {
			history, err := s.users.TaskRuns(r.Context(), name, 20)
			if err != nil {
				respondError(w, CodeInternal)
				return
			}
			if history == nil {
				history = []userstore.TaskRun{}
			}
			item["history"] = history
		}
		items = append(items, item)
	}
	respondOK(w, map[string]any{"items": items, "server_time": time.Now().Unix()})
}

func (s *Server) handleScheduleRun(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(r.PathValue("name"))
	if name != "scan" && name != "analysis" && name != "backup" {
		respondError(w, CodeNotFound)
		return
	}
	result := s.executeSchedule(s.scanCtx, name, "manual")
	if result.Code != CodeOK {
		respondError(w, result.Code)
		return
	}
	respondOK(w, result)
}
