package api

import (
	"net/http"
	"time"
)

const jellyfinRefreshTaskID = "6f3d780f15134be2a63be6f39d9f4160"

func (s *Server) jellyfinRefreshTask() jellyfinTask {
	task := jellyfinTask{
		ID: jellyfinRefreshTaskID, Key: "RefreshLibrary", Name: "扫描媒体库",
		State: "Idle",
	}
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	var running *ScanTask
	for _, taskID := range s.tasks.running {
		if value := s.tasks.tasks[taskID]; value != nil {
			running = value
			break
		}
	}
	if running != nil {
		task.State = "Running"
		progress := 0.0
		if running.Total > 0 {
			progress = min(100.0, float64(running.Processed)/float64(running.Total)*100)
		}
		task.CurrentProgressPercentage = &progress
		task.LastExecutionResult = &jellyfinTaskResult{
			StartTimeUtc: time.Unix(running.StartedAt, 0).UTC().Format(time.RFC3339),
			Status:       "Running",
		}
		return task
	}
	var latest *ScanTask
	for _, value := range s.tasks.tasks {
		if latest == nil || value.StartedAt > latest.StartedAt ||
			(value.StartedAt == latest.StartedAt && value.ID > latest.ID) {
			latest = value
		}
	}
	if latest != nil {
		task.LastExecutionResult = jellyfinResultFromScan(latest)
	}
	return task
}

func jellyfinResultFromScan(task *ScanTask) *jellyfinTaskResult {
	if task == nil {
		return nil
	}
	result := &jellyfinTaskResult{
		StartTimeUtc: time.Unix(task.StartedAt, 0).UTC().Format(time.RFC3339),
		Status:       "Running",
	}
	switch task.Status {
	case "succeeded":
		result.Status = "Completed"
	case "failed":
		result.Status = "Failed"
		result.ErrorMessage = task.Error
	}
	if task.FinishedAt > 0 {
		result.EndTimeUtc = time.Unix(task.FinishedAt, 0).UTC().Format(time.RFC3339)
	}
	return result
}

func (s *Server) handleJellyfinScheduledTasks(w http.ResponseWriter, r *http.Request) {
	jellyfinWriteJSON(w, http.StatusOK, []jellyfinTask{s.jellyfinRefreshTask()})
}

func (s *Server) handleJellyfinScheduledTask(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("id") != jellyfinRefreshTaskID {
		jellyfinError(w, http.StatusNotFound, "scheduled task not found")
		return
	}
	jellyfinWriteJSON(w, http.StatusOK, s.jellyfinRefreshTask())
}

func (s *Server) handleJellyfinRunScheduledTask(w http.ResponseWriter, r *http.Request) {
	if r.PathValue("id") != jellyfinRefreshTaskID {
		jellyfinError(w, http.StatusNotFound, "scheduled task not found")
		return
	}
	_, code := s.startScan("")
	switch code {
	case CodeOK, CodeScanRunning:
		w.WriteHeader(http.StatusNoContent)
	case CodeConflict, CodeLibraryNotFound:
		jellyfinError(w, http.StatusConflict, codeMessages[code])
	default:
		jellyfinError(w, http.StatusInternalServerError, codeMessages[code])
	}
}
