package api

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
)

func (s *Server) maintenanceActor(r *http.Request) string {
	token := bearerToken(r)
	if secureEqual(token, s.cfg.Tokens.Admin) {
		return "config:admin"
	}
	sum := sha256.Sum256([]byte(token))
	return fmt.Sprintf("token:%x", sum[:12])
}

func (s *Server) handlePlanCreate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if contentType != "application/json" {
		respondError(w, CodeUnsupportedMedia)
		return
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	decoder.DisallowUnknownFields()
	var input *maintenanceRequest
	err := decoder.Decode(&input)
	if err == nil {
		if trailing := decoder.Decode(new(json.RawMessage)); trailing != io.EOF {
			if trailing == nil {
				trailing = errors.New("extra JSON value")
			}
			err = trailing
		}
	}
	if err != nil || input == nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			respondError(w, CodeBodyTooLarge)
		} else {
			respondError(w, CodeInvalidBody)
		}
		return
	}
	plan, code := s.previewMaintenance(r.Context(), *input)
	if code != CodeOK {
		respondError(w, code)
		return
	}
	plan.actor = s.maintenanceActor(r)
	if err := s.saveMaintenancePlan(r.Context(), plan); err != nil {
		s.log.Error("save file maintenance plan", "error", err)
		respondError(w, CodeInternal)
		return
	}
	respondOK(w, plan)
}

func (s *Server) handlePlanGet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	plan, err := s.loadMaintenancePlan(r.Context(), r.PathValue("id"))
	if err != nil {
		respondMaintenanceLookupError(w, err)
		return
	}
	respondOK(w, plan)
}

func (s *Server) handlePlanApply(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	plan, err := s.loadMaintenancePlan(r.Context(), r.PathValue("id"))
	if err != nil {
		respondMaintenanceLookupError(w, err)
		return
	}
	if plan.AppliedAt != 0 && (plan.Status == "applied" || plan.Status == "failed") {
		respondCode(w, CodePlanCompleted, plan)
		return
	}
	// A client disconnect leaves the confirmed work running. Service shutdown
	// interrupts it at a journal boundary for recovery on the next startup.
	plan, code, err := s.applyMaintenance(s.scanCtx, plan, s.maintenanceActor(r), nil)
	if err != nil {
		s.log.Error("apply file maintenance plan", "error", err)
		respondError(w, CodeInternal)
		return
	}
	if code == CodeOK {
		respondOK(w, plan)
	} else {
		respondCode(w, code, plan)
	}
}

func respondMaintenanceLookupError(w http.ResponseWriter, err error) {
	if errors.Is(err, sql.ErrNoRows) {
		respondError(w, CodePlanNotFound)
	} else {
		respondError(w, CodeInternal)
	}
}

func (s *Server) handleOperations(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > 1000 {
			respondError(w, CodeOutOfRange)
			return
		}
		limit = value
	}
	items, err := s.maintenanceOperations(r.Context(), r.URL.Query().Get("plan_id"), limit)
	if err != nil {
		respondError(w, CodeInternal)
		return
	}
	respondOK(w, map[string]any{"items": items})
}

// RecoverMaintenance resumes confirmed plans before clients can submit new work.
func (s *Server) RecoverMaintenance(ctx context.Context) error {
	rows, err := s.store.DB().QueryContext(ctx, `SELECT id FROM plans WHERE status='applied' AND applied_at IS NULL ORDER BY created_at,id`)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	calibration := make(map[string]bool)
	for _, id := range ids {
		plan, err := s.loadMaintenancePlan(ctx, id)
		if err != nil {
			return err
		}
		_, code, err := s.applyMaintenance(ctx, plan, "", calibration)
		if err != nil {
			return err
		}
		if code == CodePlanBusy || code == CodePlanState {
			return fmt.Errorf("recover maintenance %s: %s", id, codeMessages[code])
		}
	}
	if !s.cfg.ScanOnStart {
		for libraryID := range calibration {
			s.startScan(libraryID)
		}
	}
	return nil
}
