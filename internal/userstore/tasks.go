package userstore

import (
	"context"
	"fmt"
	"time"
)

// RecordTaskStart creates a running history entry and returns its ID.
func (s *Store) RecordTaskStart(ctx context.Context, task, trigger string) (int64, error) {
	result, err := s.db.ExecContext(ctx, `
INSERT INTO admin_task_runs(task, trigger, status, started_at) VALUES(?,?,'running',?)`,
		task, trigger, time.Now().Unix())
	if err != nil {
		return 0, fmt.Errorf("record task start: %w", err)
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, fmt.Errorf("read task run id: %w", err)
	}
	return id, nil
}

// FinishTaskRun records the terminal state of a history entry.
func (s *Store) FinishTaskRun(ctx context.Context, id int64, status, message string) error {
	if id == 0 {
		return nil
	}
	if _, err := s.db.ExecContext(ctx, `
UPDATE admin_task_runs SET status=?, finished_at=?, message=? WHERE id=?`,
		status, time.Now().Unix(), message, id); err != nil {
		return fmt.Errorf("finish task run: %w", err)
	}
	return nil
}

// TaskRuns returns recent history for a task, newest first.
func (s *Store) TaskRuns(ctx context.Context, task string, limit int) ([]TaskRun, error) {
	if limit <= 0 || limit > 200 {
		limit = 20
	}
	query := `SELECT id, task, trigger, status, started_at, finished_at, message
FROM admin_task_runs`
	args := []any{}
	if task != "" {
		query += ` WHERE task = ?`
		args = append(args, task)
	}
	query += ` ORDER BY started_at DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.reader().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("list task runs: %w", err)
	}
	defer rows.Close()
	var out []TaskRun
	for rows.Next() {
		var run TaskRun
		if err := rows.Scan(&run.ID, &run.Task, &run.Trigger, &run.Status,
			&run.StartedAt, &run.FinishedAt, &run.Message); err != nil {
			return nil, fmt.Errorf("scan task run: %w", err)
		}
		out = append(out, run)
	}
	return out, rows.Err()
}
