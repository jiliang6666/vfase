package api

import (
	"context"
	"fmt"
	"time"

	"vfast/internal/settings"
)

type ScheduleStatus struct {
	LastRunAt    int64  `json:"last_run_at,omitempty"`
	NextRunAt    int64  `json:"next_run_at,omitempty"`
	LastRunLocal string `json:"last_run_local,omitempty"`
	NextRunLocal string `json:"next_run_local,omitempty"`
	LastResult   string `json:"last_result,omitempty"`
	Running      bool   `json:"running"`
}

type scheduledTask struct {
	config settings.Schedule
	next   time.Time
	status ScheduleStatus
}

var scheduleNames = [...]string{"scan", "analysis"}

func (s *Server) configureSchedules(value settings.Schedules, now time.Time) {
	s.scheduleMu.Lock()
	defer s.scheduleMu.Unlock()
	for name, config := range map[string]settings.Schedule{"scan": value.Scan, "analysis": value.Analysis} {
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
		task.status.Running = true
		task.status.LastRunAt = now.Unix()
		s.schedules[name] = task
		s.scheduleMu.Unlock()

		result := s.executeSchedule(ctx, name)

		s.scheduleMu.Lock()
		task = s.schedules[name]
		task.status.Running = false
		task.status.LastResult = result
		s.schedules[name] = task
		s.scheduleMu.Unlock()
	}
}

func (s *Server) executeSchedule(ctx context.Context, name string) string {
	if name == "scan" {
		_, code := s.StartScan("")
		if code != CodeOK {
			return codeMessages[code]
		}
		return "扫描已启动"
	}
	queued, err := s.requestAnalysisBackfill(ctx, false)
	if err != nil {
		s.log.Warn("scheduled analysis backfill failed", "error", err)
		return "分析补跑入队失败"
	}
	return fmt.Sprintf("已入队 %d 条", queued)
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
