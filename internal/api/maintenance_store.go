package api

import (
	"context"
	"database/sql"
	"encoding/json"
	"time"
)

type maintenancePlan struct {
	ID        string                `json:"id"`
	Library   string                `json:"library"`
	Status    string                `json:"status"`
	Summary   maintenanceSummary    `json:"summary"`
	Steps     []maintenanceStep     `json:"steps"`
	Conflicts []maintenanceConflict `json:"conflicts"`
	CreatedAt int64                 `json:"created_at"`
	AppliedAt int64                 `json:"applied_at,omitempty"`
	actor     string
}

type maintenanceSummary struct {
	Steps     int   `json:"steps"`
	Conflicts int   `json:"conflicts"`
	Bytes     int64 `json:"bytes_affected"`
}

type maintenanceConflict struct {
	StepID     string `json:"step_id"`
	Code       int    `json:"code"`
	Reason     string `json:"reason"`
	Resolution string `json:"resolution"`
}

type maintenanceStep struct {
	ID     string `json:"id"`
	Seq    int    `json:"seq"`
	Kind   string `json:"kind"`
	ItemID string `json:"item_id,omitempty"`
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`
	State  string `json:"state"`
	Error  string `json:"error,omitempty"`
	Code   int    `json:"code,omitempty"`
	Note   string `json:"note,omitempty"`
	Bytes  int64  `json:"bytes_affected"`
	meta   maintenanceStepMeta
}

type maintenanceStepMeta struct {
	SourceRoot    string
	TargetRoot    string
	TargetLibrary string
	Files         map[string]maintenanceFile
	Published     *maintenanceFile
	PublishedTree map[string]maintenanceFile
	Staging       *maintenanceFile
	Category      string
	Group         int
	CrossVolume   bool
	Conflict      int
	Code          int
	Note          string
	Bytes         int64
}

type maintenanceFile struct {
	Device   uint64
	Inode    uint64
	Size     int64
	Modified int64
	Mode     uint32
}

type maintenanceOperation struct {
	ID     int64  `json:"id"`
	PlanID string `json:"plan_id"`
	Kind   string `json:"kind"`
	ItemID string `json:"item_id,omitempty"`
	From   string `json:"from_path,omitempty"`
	To     string `json:"to_path,omitempty"`
	Actor  string `json:"actor"`
	Result string `json:"result"`
	Error  string `json:"error,omitempty"`
	At     int64  `json:"at"`
}

func (s *Server) saveMaintenancePlan(ctx context.Context, plan *maintenancePlan) error {
	tx, err := s.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	summary, err := json.Marshal(struct {
		maintenanceSummary
		Actor string
	}{plan.Summary, plan.actor})
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO plans(id,library_id,status,summary,created_at) VALUES(?,?,?,?,?)`,
		plan.ID, plan.Library, plan.Status, string(summary), plan.CreatedAt); err != nil {
		return err
	}
	for _, step := range plan.Steps {
		meta, err := json.Marshal(step.meta)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO plan_steps(id,plan_id,seq,kind,item_id,from_path,to_path,state,maintenance) VALUES(?,?,?,?,?,?,?,?,?)`,
			step.ID, plan.ID, step.Seq, step.Kind, step.ItemID, step.From, step.To, step.State, string(meta)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Server) loadMaintenancePlan(ctx context.Context, id string) (*maintenancePlan, error) {
	// One read transaction keeps the plan status and step outcomes consistent.
	tx, err := s.store.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	plan := &maintenancePlan{ID: id, Steps: []maintenanceStep{}, Conflicts: []maintenanceConflict{}}
	var summary string
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(library_id,''),status,COALESCE(summary,'{}'),created_at,COALESCE(applied_at,0) FROM plans WHERE id=?`, id).
		Scan(&plan.Library, &plan.Status, &summary, &plan.CreatedAt, &plan.AppliedAt); err != nil {
		return nil, err
	}
	var stored struct {
		maintenanceSummary
		Actor string
	}
	if err := json.Unmarshal([]byte(summary), &stored); err != nil {
		return nil, err
	}
	plan.Summary, plan.actor = stored.maintenanceSummary, stored.Actor
	rows, err := tx.QueryContext(ctx, `SELECT id,seq,kind,COALESCE(item_id,''),COALESCE(from_path,''),COALESCE(to_path,''),state,COALESCE(error,''),COALESCE(maintenance,'{}')
		FROM plan_steps WHERE plan_id=? ORDER BY seq,id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var st maintenanceStep
		var meta string
		if err := rows.Scan(&st.ID, &st.Seq, &st.Kind, &st.ItemID, &st.From, &st.To, &st.State, &st.Error, &meta); err != nil {
			return nil, err
		}
		if err := json.Unmarshal([]byte(meta), &st.meta); err != nil {
			return nil, err
		}
		st.Note, st.Bytes, st.Code = st.meta.Note, st.meta.Bytes, st.meta.Code
		if st.meta.Conflict != 0 {
			plan.Conflicts = append(plan.Conflicts, maintenanceConflict{st.ID, st.meta.Conflict, codeMessages[st.meta.Conflict], "skip"})
		}
		plan.Steps = append(plan.Steps, st)
	}
	return plan, rows.Err()
}

func (s *Server) recordMaintenanceStep(ctx context.Context, plan *maintenancePlan, step *maintenanceStep) error {
	tx, err := s.store.DB().BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	meta, err := json.Marshal(step.meta)
	if err != nil {
		return err
	}
	at := time.Now().Unix()
	if _, err := tx.ExecContext(ctx, `UPDATE plan_steps SET state=?, error=?, maintenance=?, applied_at=? WHERE id=?`,
		step.State, step.Error, string(meta), at, step.ID); err != nil {
		return err
	}
	result := step.State
	if result == "done" {
		result = "ok"
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO operations(plan_id,kind,item_id,from_path,to_path,actor,result,error,at) VALUES(?,?,?,?,?,?,?,?,?)`,
		plan.ID, step.Kind, step.ItemID, step.From, step.To, plan.actor, result, step.Error, at); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Server) saveMaintenanceStepMeta(ctx context.Context, step *maintenanceStep) error {
	meta, err := json.Marshal(step.meta)
	if err != nil {
		return err
	}
	_, err = s.store.DB().ExecContext(ctx, `UPDATE plan_steps SET maintenance=? WHERE id=?`, string(meta), step.ID)
	return err
}

func (s *Server) maintenanceOperations(ctx context.Context, planID string, limit int) ([]maintenanceOperation, error) {
	rows, err := s.store.DB().QueryContext(ctx, `SELECT id,COALESCE(plan_id,''),kind,COALESCE(item_id,''),COALESCE(from_path,''),COALESCE(to_path,''),COALESCE(actor,''),COALESCE(result,''),COALESCE(error,''),at
		FROM operations WHERE (?='' OR plan_id=?) ORDER BY id DESC LIMIT ?`, planID, planID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []maintenanceOperation{}
	for rows.Next() {
		var op maintenanceOperation
		if err := rows.Scan(&op.ID, &op.PlanID, &op.Kind, &op.ItemID, &op.From, &op.To, &op.Actor, &op.Result, &op.Error, &op.At); err != nil {
			return nil, err
		}
		out = append(out, op)
	}
	return out, rows.Err()
}
