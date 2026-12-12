package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net/http"
	"strings"

	"vfast/internal/backup"
	"vfast/internal/settings"
)

type backupCreateRequest struct {
	IncludeImages *bool `json:"include_images"`
	RetainCount   *int  `json:"retain_count"`
}

type backupRestoreRequest struct {
	DryRun  bool `json:"dry_run"`
	Confirm bool `json:"confirm"`
}

func (s *Server) backupConfig() backup.Config {
	cfg := s.currentSettings().Backup
	return backup.Config{
		DataDir:       s.cfg.DataDir,
		BackupDir:     backup.ResolveDir(s.cfg.DataDir, cfg.Dir),
		RetainCount:   cfg.RetainCount,
		IncludeImages: cfg.IncludeImages,
	}
}

func (s *Server) runBackup(ctx context.Context, trigger string) (backup.Info, int) {
	return s.runBackupWithConfig(ctx, s.backupConfig(), trigger)
}

func (s *Server) runBackupWithConfig(ctx context.Context, cfg backup.Config, trigger string) (backup.Info, int) {
	s.backupMu.Lock()
	defer s.backupMu.Unlock()
	info, err := backup.Create(ctx, cfg, trigger)
	if err != nil {
		s.log.Warn("create backup failed", "error", err)
		return backup.Info{}, mapBackupError(err)
	}
	return info, CodeOK
}

func mapBackupError(err error) int {
	switch {
	case err == nil:
		return CodeOK
	case errors.Is(err, backup.ErrInvalidID):
		return CodeInvalidParam
	case errors.Is(err, backup.ErrNotFound):
		return CodeNotFound
	case errors.Is(err, backup.ErrTargetNotWritable):
		return CodeBackupTargetInvalid
	case errors.Is(err, backup.ErrVerifyFailed):
		return CodeBackupVerifyFailed
	default:
		return CodeBackupFailed
	}
}

// handleBackupList 处理 GET /api/v1/backups。
//
// 权限：admin Bearer。列出备份目录中的全部备份归档及当前备份配置。
func (s *Server) handleBackupList(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	cfg := s.backupConfig()
	items, err := backup.List(cfg.BackupDir)
	if err != nil {
		respondError(w, mapBackupError(err))
		return
	}
	respondOK(w, map[string]any{
		"dir":            cfg.BackupDir,
		"retain_count":   cfg.RetainCount,
		"include_images": cfg.IncludeImages,
		"items":          items,
	})
}

// handleBackupCreate 处理 POST /api/v1/backups。
//
// 权限：admin Bearer。立即执行一次原子备份、完整性校验并按保留策略清理旧归档。
func (s *Server) handleBackupCreate(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	cfg := s.backupConfig()
	if r.Body != nil {
		raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20+1))
		if err != nil {
			respondError(w, CodeInvalidBody)
			return
		}
		if len(raw) > 1<<20 {
			respondError(w, CodeBodyTooLarge)
			return
		}
		if len(bytes.TrimSpace(raw)) > 0 {
			contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
			if contentType != "application/json" {
				respondError(w, CodeUnsupportedMedia)
				return
			}
			var req backupCreateRequest
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&req); err != nil {
				respondError(w, CodeInvalidBody)
				return
			}
			if req.IncludeImages != nil {
				cfg.IncludeImages = *req.IncludeImages
			}
			if req.RetainCount != nil {
				if *req.RetainCount < 0 || *req.RetainCount > 365 {
					respondError(w, CodeOutOfRange)
					return
				}
				cfg.RetainCount = *req.RetainCount
			}
		}
	}
	info, code := s.runBackupWithConfig(r.Context(), cfg, "manual")
	if code != CodeOK {
		respondError(w, code)
		return
	}
	respondOK(w, info)
}

// handleBackupGet 处理 GET /api/v1/backups/{id}。
//
// 权限：admin Bearer。返回单个备份归档的完整清单。
func (s *Server) handleBackupGet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := strings.TrimSpace(r.PathValue("id"))
	info, err := backup.Get(s.backupConfig().BackupDir, id)
	if err != nil {
		respondError(w, mapBackupError(err))
		return
	}
	respondOK(w, info)
}

// handleBackupVerify 处理 POST /api/v1/backups/{id}/verify。
//
// 权限：admin Bearer。校验归档 SHA-256、所有成员文件及 users.db 的 SQLite 完整性。
func (s *Server) handleBackupVerify(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := strings.TrimSpace(r.PathValue("id"))
	result, err := backup.Verify(r.Context(), s.backupConfig().BackupDir, id)
	if err != nil {
		respondError(w, mapBackupError(err))
		return
	}
	if !result.Valid {
		respondCode(w, CodeBackupVerifyFailed, result)
		return
	}
	respondOK(w, result)
}

// handleBackupRestore 处理 POST /api/v1/backups/{id}/restore。
//
// 权限：admin Bearer。先校验再恢复；dry_run=true 仅预览，实际恢复须传 confirm=true。
func (s *Server) handleBackupRestore(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	contentType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if contentType != "application/json" {
		respondError(w, CodeUnsupportedMedia)
		return
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()
	var req *backupRestoreRequest
	err := dec.Decode(&req)
	if err == nil {
		if trailing := dec.Decode(new(json.RawMessage)); trailing != io.EOF {
			if trailing == nil {
				trailing = errors.New("extra JSON value")
			}
			err = trailing
		}
	}
	if err != nil || req == nil {
		var large *http.MaxBytesError
		if errors.As(err, &large) {
			respondError(w, CodeBodyTooLarge)
		} else {
			respondError(w, CodeInvalidBody)
		}
		return
	}
	if !req.DryRun && !req.Confirm {
		respondCode(w, CodeInvalidParam, map[string]string{
			"error": "执行恢复必须显式传入 confirm=true，或设置 dry_run=true 预览。",
		})
		return
	}
	id := strings.TrimSpace(r.PathValue("id"))
	cfg := s.backupConfig()
	s.backupMu.Lock()
	result, err := backup.Restore(r.Context(), cfg.DataDir, cfg.BackupDir, id, req.DryRun)
	s.backupMu.Unlock()
	if err != nil {
		respondError(w, mapBackupError(err))
		return
	}
	if !req.DryRun {
		if reloaded, loadErr := settings.Load(s.cfg.DataDir, s.cfg.Analysis); loadErr == nil {
			s.settingsMu.Lock()
			s.runtimeSettings = reloaded
			s.settingsMu.Unlock()
		}
	}
	respondOK(w, result)
}

// handleBackupDelete 处理 DELETE /api/v1/backups/{id}。
//
// 权限：admin Bearer。删除指定备份归档。
func (s *Server) handleBackupDelete(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := strings.TrimSpace(r.PathValue("id"))
	s.backupMu.Lock()
	err := backup.Delete(s.backupConfig().BackupDir, id)
	s.backupMu.Unlock()
	if err != nil {
		respondError(w, mapBackupError(err))
		return
	}
	respondOK(w, map[string]any{"id": id, "deleted": true})
}
