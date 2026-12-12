package api

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"time"

	"vfast/internal/config"
	"vfast/internal/index"
	"vfast/internal/model"
)

func (s *Server) executeMaintenanceStep(ctx context.Context, plan *maintenancePlan, st *maintenanceStep) error {
	lib, ok := s.maintenanceLibrary(plan.Library)
	if !ok {
		return maintenanceFailure(CodePlanPath)
	}
	target, ok := s.maintenanceLibrary(st.meta.TargetLibrary)
	if !ok {
		return maintenanceFailure(CodePlanPath)
	}
	if st.From != "" {
		if maintenanceRootPath(lib, st.From) != st.meta.SourceRoot {
			return maintenanceFailure(CodePlanPath)
		}
		if s.maintenanceProtected(lib, st.meta.SourceRoot, st.From) {
			return maintenanceFailure(CodePlanProtected)
		}
		for path := range st.meta.Files {
			if s.maintenanceProtected(lib, st.meta.SourceRoot, filepath.Join(st.From, path)) {
				return maintenanceFailure(CodePlanProtected)
			}
		}
	}
	var dst *os.Root
	var to string
	if st.To != "" {
		if maintenanceRootPath(target, st.To) != st.meta.TargetRoot {
			return maintenanceFailure(CodePlanPath)
		}
		if s.maintenanceProtected(target, st.meta.TargetRoot, st.To) {
			return maintenanceFailure(CodePlanProtected)
		}
		for path := range st.meta.Files {
			if s.maintenanceProtected(target, st.meta.TargetRoot, filepath.Join(st.To, path)) {
				return maintenanceFailure(CodePlanProtected)
			}
		}
		var err error
		dst, err = maintenanceOpenRoot(st.meta.TargetRoot)
		if err != nil {
			return err
		}
		defer dst.Close()
		to, _ = maintenanceRelative(dst.Name(), st.To)
	}
	if st.Kind == "mkdir" {
		return s.maintenancePublish(ctx, nil, "", dst, to, st)
	}

	src, err := maintenanceOpenRoot(st.meta.SourceRoot)
	if err != nil {
		return err
	}
	defer src.Close()
	from, _ := maintenanceRelative(src.Name(), st.From)
	if st.Kind == "cleanup" && !maintenanceCleanupAllowed(lib, st.meta.Category) {
		return maintenanceFailure(CodePlanDeleteDenied)
	}

	parent, err := maintenanceDirectory(src, filepath.Dir(from))
	if err != nil {
		return err
	}
	parent.Close()
	actual, _, err := s.maintenanceSnapshot(ctx, src, from, lib, true)
	if errors.Is(err, fs.ErrNotExist) {
		// An interruption after a rename is distinguishable from a missing
		// source by the recorded inode and complete source manifest.
		if st.Kind == "cleanup" || st.Kind == "delete_duplicate" || st.meta.CrossVolume {
			tombstone := maintenanceTemp(from, st.ID, "source")
			files, _, stagedErr := s.maintenanceSnapshot(ctx, src, tombstone, lib, false)
			if stagedErr == nil && maps.Equal(files, st.meta.Files) {
				if st.Kind == "cleanup" || st.Kind == "delete_duplicate" {
					return nil
				}
				return s.checkMaintenancePublication(ctx, dst, to, st)
			}
		} else {
			files, _, movedErr := s.maintenanceSnapshot(ctx, dst, to, target, true)
			if movedErr == nil && maps.Equal(files, st.meta.Files) {
				return nil
			}
		}
	}
	if err != nil {
		return err
	}
	if len(actual) == 0 || !maps.Equal(st.meta.Files, actual) {
		return maintenanceFailure(CodePlanChanged)
	}
	if err := s.maintenanceCheckPlayback(ctx, *st); err != nil {
		return err
	}
	if st.Kind == "cleanup" {
		if len(actual) != 1 || !fs.FileMode(actual["."].Mode).IsRegular() {
			return maintenanceFailure(CodePlanDeleteDenied)
		}
		return maintenanceMoveEntry(src, from, src, maintenanceTemp(from, st.ID, "source"))
	}
	if st.Kind == "delete_duplicate" {
		return maintenanceMoveEntry(src, from, src, maintenanceTemp(from, st.ID, "source"))
	}
	destination, err := maintenanceDirectory(dst, filepath.Dir(to))
	if err != nil {
		return err
	}
	defer destination.Close()
	device, free, err := maintenanceVolume(destination)
	if err != nil {
		return err
	}
	if (device != actual["."].Device) != st.meta.CrossVolume {
		return maintenanceFailure(CodePlanChanged)
	}
	if !st.meta.CrossVolume {
		return maintenanceMoveEntry(src, from, dst, to)
	}
	if !maintenanceAllowsCrossVolume(lib, target) {
		return maintenanceFailure(CodePlanCrossVolume)
	}
	if st.meta.Published == nil && st.meta.Bytes > free {
		return maintenanceFailure(CodePlanNoSpace)
	}
	if err := s.maintenancePublish(ctx, src, from, dst, to, st); err != nil {
		return err
	}
	files, _, err := s.maintenanceSnapshot(ctx, src, from, lib, true)
	if err != nil {
		return err
	}
	if !maps.Equal(files, st.meta.Files) {
		return maintenanceFailure(CodePlanChanged)
	}
	return maintenanceMoveEntry(src, from, src, maintenanceTemp(from, st.ID, "source"))
}

func (s *Server) maintenancePublish(ctx context.Context, src *os.Root, from string, dst *os.Root, to string, st *maintenanceStep) error {
	_, err := maintenanceAt(dst, to)
	if err == nil {
		if st.meta.Published == nil {
			return maintenanceFailure(CodePlanCollision)
		}
		return s.checkMaintenancePublication(ctx, dst, to, st)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	stage := maintenanceTemp(to, st.ID, "target")
	work := filepath.Join(stage, "entry")
	if st.meta.Staging == nil {
		parent, err := maintenanceDirectory(dst, filepath.Dir(stage))
		if err != nil {
			return err
		}
		defer parent.Close()
		if err := dst.Mkdir(stage, 0o700); err != nil {
			return err
		}
		if err := parent.Sync(); err != nil {
			return err
		}
		file, err := maintenanceAt(dst, stage)
		if err != nil {
			return err
		}
		st.meta.Staging = &file
		if err := s.saveMaintenanceStepMeta(ctx, st); err != nil {
			return err
		}
	}
	stageFile, err := maintenanceAt(dst, stage)
	if err != nil {
		return err
	}
	if !maintenanceSameIdentity(stageFile, *st.meta.Staging) {
		return maintenanceFailure(CodePlanChanged)
	}
	if st.meta.Published == nil {
		if err := dst.RemoveAll(work); err != nil {
			return err
		}
		if src == nil {
			if err := dst.Mkdir(work, 0o755); err != nil {
				return err
			}
		} else if err := s.maintenanceCopy(ctx, src, from, dst, work, st); err != nil {
			return err
		}
		stageDir, err := maintenanceDirectory(dst, stage)
		if err != nil {
			return err
		}
		err = stageDir.Sync()
		stageDir.Close()
		if err != nil {
			return err
		}
		finished, err := maintenanceAt(dst, work)
		if err != nil {
			return err
		}
		st.meta.Published = &finished
		if fs.FileMode(finished.Mode).IsDir() {
			st.meta.PublishedTree, _, err = s.maintenanceSnapshot(ctx, dst, work, config.Library{}, false)
			if err != nil {
				return err
			}
		}
		if err := s.saveMaintenanceStepMeta(ctx, st); err != nil {
			return err
		}
	}
	if err := s.checkMaintenancePublication(ctx, dst, work, st); err != nil {
		return err
	}
	return maintenanceMoveEntry(dst, work, dst, to)
}

func (s *Server) checkMaintenancePublication(ctx context.Context, root *os.Root, rel string, st *maintenanceStep) error {
	file, err := maintenanceAt(root, rel)
	if err != nil {
		return err
	}
	if st.meta.Published == nil || file != *st.meta.Published {
		return maintenanceFailure(CodePlanChanged)
	}
	if st.meta.PublishedTree != nil {
		files, _, err := s.maintenanceSnapshot(ctx, root, rel, config.Library{}, false)
		if err != nil {
			return err
		}
		if !maps.Equal(files, st.meta.PublishedTree) {
			return maintenanceFailure(CodePlanChanged)
		}
	}
	return nil
}

func (s *Server) maintenanceCheckPlayback(ctx context.Context, st maintenanceStep) error {
	ix := s.currentIndex()
	affected := func(id string) bool {
		if id == st.ItemID {
			return true
		}
		if ix == nil {
			return false
		}
		item, ok := ix.Item(id)
		_, inside := maintenanceRelative(st.From, item.Path)
		return ok && (inside || item.Path == st.From)
	}
	if s.users != nil {
		sessions, err := s.users.Sessions(ctx, "", "")
		if err != nil {
			return err
		}
		for _, session := range sessions {
			if affected(session.ItemID) {
				return maintenanceFailure(CodePlanBusy)
			}
		}
	}
	if s.transcoder != nil {
		for _, session := range s.transcoder.Status().Active {
			if affected(session.ItemID) {
				return maintenanceFailure(CodePlanBusy)
			}
		}
	}
	return nil
}

func (s *Server) maintenanceFinalizeStep(st *maintenanceStep) {
	if st.To != "" && st.meta.Staging != nil {
		dst, err := maintenanceOpenRoot(st.meta.TargetRoot)
		if err == nil {
			defer dst.Close()
			if rel, ok := maintenanceRelative(dst.Name(), st.To); ok {
				stage := maintenanceTemp(rel, st.ID, "target")
				file, err := maintenanceAt(dst, stage)
				if err == nil && maintenanceSameIdentity(file, *st.meta.Staging) {
					if err := dst.RemoveAll(stage); err != nil {
						s.log.Warn("clean maintenance staging", "step", st.ID, "error", err)
					}
				}
			}
		}
	}
	if st.State != "done" || st.Kind != "cleanup" && st.Kind != "delete_duplicate" && !st.meta.CrossVolume {
		return
	}
	src, err := maintenanceOpenRoot(st.meta.SourceRoot)
	if err != nil {
		return
	}
	defer src.Close()
	rel, ok := maintenanceRelative(src.Name(), st.From)
	if !ok {
		return
	}
	tombstone := maintenanceTemp(rel, st.ID, "source")
	paths := slices.Sorted(maps.Keys(st.meta.Files))
	slices.Reverse(paths)
	for _, path := range paths {
		name := filepath.Join(tombstone, path)
		file, err := maintenanceAt(src, name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		expected := st.meta.Files[path]
		if err != nil || !maintenanceSameIdentity(file, expected) ||
			fs.FileMode(expected.Mode).IsRegular() && file != expected {
			return
		}
		if err := src.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			s.log.Warn("clean maintenance source", "step", st.ID, "error", err)
			return
		}
	}
}

func (s *Server) persistMaintenancePaths(ctx context.Context, plan *maintenancePlan, st maintenanceStep) error {
	if st.From == "" {
		return nil
	}
	var persistErr error
	s.applyIndexPatch(func(ix *index.Index) *index.Index {
		if ix == nil {
			return nil
		}
		replace := func(path string) string {
			if path == st.From {
				return st.To
			}
			if rel, ok := maintenanceRelative(st.From, path); ok {
				if st.To == "" {
					return ""
				}
				return filepath.Join(st.To, rel)
			}
			return path
		}
		var changes []index.Mutation
		ix.ForEachMatch(index.Query{LibraryIDs: []string{plan.Library, st.meta.TargetLibrary}}, func(old *model.Item) bool {
			item := *old
			path := replace(item.Path)
			if (st.Kind == "cleanup" || st.Kind == "delete_duplicate") && path == "" {
				changes = append(changes, index.Mutation{DeleteID: item.ID})
				return true
			}
			changed := path != item.Path
			if changed {
				item.Path, item.Folder = path, filepath.Dir(path)
				item.LibraryID, item.RootPath = st.meta.TargetLibrary, st.meta.TargetRoot
			}
			if nfo := replace(item.NFOPath); nfo != item.NFOPath {
				item.NFOPath = nfo
				changed = true
			}
			item.Images = slices.Clone(old.Images)
			for i := range item.Images {
				if path := replace(item.Images[i].Path); path != item.Images[i].Path {
					item.Images[i].Path = path
					changed = true
				}
			}
			item.Sources = slices.Clone(old.Sources)
			for i := range item.Sources {
				source := &item.Sources[i]
				if path := replace(source.Path); path != source.Path {
					source.Path = path
					changed = true
				}
				source.Streams = slices.Clone(source.Streams)
				kept := source.Streams[:0]
				for _, stream := range source.Streams {
					path := replace(stream.ExternalPath)
					if path != stream.ExternalPath {
						changed = true
					}
					if path == "" && stream.ExternalPath != "" {
						continue
					}
					stream.ExternalPath = path
					kept = append(kept, stream)
				}
				source.Streams = kept
			}
			if changed {
				changes = append(changes, index.Mutation{Upsert: &item})
			}
			return true
		})
		if len(changes) == 0 {
			return nil
		}
		if st.Kind != "cleanup" && st.Kind != "delete_duplicate" {
			for i := range changes {
				item := changes[i].Upsert
				item.UpdatedAt = max(item.UpdatedAt+1, time.Now().Unix())
				var stored model.Item
				stored, persistErr = s.scanner.PersistItemWithRevision(ctx, *item)
				if persistErr != nil {
					return nil
				}
				changes[i].Upsert = &stored
			}
		}
		return ix.WithMutations(changes)
	})
	return persistErr
}

func maintenancePlanResult(p *maintenancePlan) (succeeded, failed, skipped, code int) {
	for _, step := range p.Steps {
		switch step.State {
		case "done":
			succeeded++
		case "failed":
			failed++
			if code == 0 {
				code = step.Code
			}
		case "skipped":
			skipped++
		}
	}
	if succeeded > 0 && failed+skipped > 0 {
		code = CodePlanPartial
	}
	return
}

func (s *Server) reserveMaintenance(plan *maintenancePlan) ([]string, int) {
	ids := []string{plan.Library}
	for _, step := range plan.Steps {
		id := step.meta.TargetLibrary
		if id != "" && step.meta.Conflict == 0 && !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	if s.scanCtx.Err() != nil || s.librarySettings.Load().loadErr != nil {
		return nil, CodePlanState
	}
	if s.tasks.running[""] != "" {
		return nil, CodePlanBusy
	}
	for _, id := range ids {
		if s.tasks.running[id] != "" {
			return nil, CodePlanBusy
		}
	}
	for _, id := range ids {
		s.tasks.running[id] = plan.ID
	}
	s.scanWG.Add(1)
	return ids, CodeOK
}

func (s *Server) releaseMaintenance(ids []string, calibration map[string]bool) {
	defer s.scanWG.Done()
	s.tasks.mu.Lock()
	defer s.tasks.mu.Unlock()
	for _, id := range ids {
		delete(s.tasks.running, id)
	}
	for _, id := range ids {
		if calibration[id] {
			s.startScanLocked(id)
		}
	}
}

func (s *Server) applyMaintenance(ctx context.Context, plan *maintenancePlan, actor string, recoveredLibraries map[string]bool) (*maintenancePlan, int, error) {
	ids, code := s.reserveMaintenance(plan)
	if code != CodeOK {
		return plan, code, nil
	}
	calibration := make(map[string]bool)
	completed := false
	defer func() {
		if !completed {
			s.releaseMaintenance(ids, nil)
		} else if recoveredLibraries != nil {
			maps.Copy(recoveredLibraries, calibration)
			s.releaseMaintenance(ids, nil)
		} else {
			s.releaseMaintenance(ids, calibration)
		}
	}()
	var err error
	plan, err = s.loadMaintenancePlan(ctx, plan.ID)
	if err != nil {
		return nil, CodeInternal, err
	}
	if plan.AppliedAt != 0 && (plan.Status == "applied" || plan.Status == "failed") {
		return plan, CodePlanCompleted, nil
	}
	if plan.Status == "ready" && actor != "" {
		if len(plan.Steps) == 0 {
			return plan, CodePlanState, nil
		}
		plan.actor, plan.Status = actor, "applied"
		if _, err := s.store.DB().ExecContext(ctx, `UPDATE plans SET status='applied',summary=json_set(COALESCE(summary,'{}'),'$.Actor',?) WHERE id=?`, actor, plan.ID); err != nil {
			return nil, CodeInternal, err
		}
	} else if plan.Status != "applied" || plan.actor == "" {
		return plan, CodePlanState, nil
	}
	blocked := make(map[int]bool)
	for _, step := range plan.Steps {
		if step.Kind != "cleanup" && step.Kind != "delete_duplicate" && (step.meta.Conflict != 0 || step.State == "failed") {
			blocked[step.meta.Group] = true
		}
	}
	for i := range plan.Steps {
		st := &plan.Steps[i]
		if err := ctx.Err(); err != nil {
			return nil, CodeInternal, err
		}
		if st.State == "pending" {
			switch {
			case blocked[st.meta.Group] || st.meta.Conflict != 0:
				st.State, st.Code = "skipped", CodePlanSkipped
				st.Error = codeMessages[st.meta.Conflict]
				if st.Error == "" {
					st.Error = codeMessages[CodePlanSkipped]
				}
			default:
				err := s.executeMaintenanceStep(ctx, plan, st)
				if ctx.Err() != nil {
					return nil, CodeInternal, ctx.Err()
				}
				if err != nil {
					st.State, st.Code = "failed", maintenanceCode(err)
					st.Error = codeMessages[st.Code]
					if detail := err.Error(); detail != "" && detail != st.Error {
						st.Error = st.Error + ": " + detail
					}
					if st.Kind != "cleanup" && st.Kind != "delete_duplicate" {
						blocked[st.meta.Group] = true
					}
					s.log.Warn("file maintenance step failed", "plan", plan.ID, "step", st.ID, "error", err)
				} else {
					st.State = "done"
				}
			}
			if st.State == "done" {
				if err := s.persistMaintenancePaths(ctx, plan, *st); err != nil {
					// The filesystem is reconciled on retry by the durable manifest.
					return nil, CodeInternal, err
				}
			}
			st.meta.Code = st.Code
			if err := s.recordMaintenanceStep(ctx, plan, st); err != nil {
				return nil, CodeInternal, err
			}
		}
		if st.State == "done" && st.From != "" {
			calibration[plan.Library], calibration[st.meta.TargetLibrary] = true, true
		}
		s.maintenanceFinalizeStep(st)
		s.events.Publish("plan.progress", map[string]any{"plan_id": plan.ID, "done": i + 1, "total": len(plan.Steps)})
	}
	succeeded, failed, skipped, result := maintenancePlanResult(plan)
	if succeeded == 0 && failed > 0 {
		plan.Status = "failed"
	}
	plan.AppliedAt = time.Now().Unix()
	if _, err := s.store.DB().ExecContext(ctx, `UPDATE plans SET status=?,applied_at=? WHERE id=?`, plan.Status, plan.AppliedAt, plan.ID); err != nil {
		return nil, CodeInternal, err
	}
	completed = true
	s.events.Publish("plan.finished", map[string]any{"plan_id": plan.ID, "code": result, "succeeded": succeeded, "failed": failed, "skipped": skipped})
	return plan, result, nil
}
