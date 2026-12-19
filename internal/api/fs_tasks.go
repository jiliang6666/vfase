package api

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	fsMoveChunkSize   = 4 << 20 // 4 MiB
	fsTaskHistoryCap  = 256
	fsProgressEmitGap = 250 * time.Millisecond
)

var (
	fsForceCrossVolumeForTest bool
	fsMoveEntryFunc           = maintenanceMoveEntry
)

// FSTask 描述一次异步文件操作（如移动/跨卷拷贝）的进度与终态。
type FSTask struct {
	ID          string `json:"id"`
	Kind        string `json:"kind"`
	State       string `json:"state"` // queued | running | succeeded | failed | cancelled
	Source      string `json:"source"`
	Destination string `json:"destination"`
	CrossVolume bool   `json:"cross_volume"`
	BytesCopied int64  `json:"bytes_copied"`
	BytesTotal  int64  `json:"bytes_total"`
	Percent     int    `json:"percent"`
	ErrorCode   int    `json:"error_code,omitempty"`
	Error       string `json:"error,omitempty"`
	CreatedAt   int64  `json:"created_at"`
	UpdatedAt   int64  `json:"updated_at"`
	FinishedAt  int64  `json:"finished_at,omitempty"`
}

type fsTaskEntry struct {
	task   FSTask
	cancel context.CancelFunc
}

type fsTaskRegistry struct {
	mu    sync.Mutex
	tasks map[string]*fsTaskEntry
	order []string
}

func newFSTaskRegistry() *fsTaskRegistry {
	return &fsTaskRegistry{tasks: make(map[string]*fsTaskEntry)}
}

func (r *fsTaskRegistry) create(task FSTask, cancel context.CancelFunc) FSTask {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tasks[task.ID] = &fsTaskEntry{task: task, cancel: cancel}
	r.order = append(r.order, task.ID)
	r.pruneLocked()
	return task
}

func (r *fsTaskRegistry) pruneLocked() {
	if len(r.order) <= fsTaskHistoryCap {
		return
	}
	kept := r.order[:0]
	excess := len(r.order) - fsTaskHistoryCap
	for _, id := range r.order {
		entry := r.tasks[id]
		if excess > 0 && entry != nil && isFSTaskTerminal(entry.task.State) {
			delete(r.tasks, id)
			excess--
			continue
		}
		kept = append(kept, id)
	}
	r.order = kept
}

func isFSTaskTerminal(state string) bool {
	return state == "succeeded" || state == "failed" || state == "cancelled"
}

func (r *fsTaskRegistry) get(id string) (FSTask, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, ok := r.tasks[id]
	if !ok {
		return FSTask{}, false
	}
	return entry.task, true
}

func (r *fsTaskRegistry) update(id string, fn func(*FSTask)) (FSTask, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	entry, ok := r.tasks[id]
	if !ok {
		return FSTask{}, false
	}
	fn(&entry.task)
	entry.task.UpdatedAt = time.Now().Unix()
	return entry.task, true
}

func (r *fsTaskRegistry) cancel(id string) (FSTask, bool) {
	r.mu.Lock()
	entry, ok := r.tasks[id]
	if !ok {
		r.mu.Unlock()
		return FSTask{}, false
	}
	cancelFn := entry.cancel
	snap := entry.task
	r.mu.Unlock()
	if cancelFn != nil && !isFSTaskTerminal(snap.State) {
		cancelFn()
	}
	snap, _ = r.get(id)
	return snap, true
}

func (r *fsTaskRegistry) cancelAll() {
	r.mu.Lock()
	cancels := make([]context.CancelFunc, 0, len(r.tasks))
	for _, entry := range r.tasks {
		if entry.cancel != nil && !isFSTaskTerminal(entry.task.State) {
			cancels = append(cancels, entry.cancel)
		}
	}
	r.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

type fsMoveRequest struct {
	Source      string `json:"source"`
	Destination string `json:"destination"`
	Overwrite   bool   `json:"overwrite"`
}

func (s *Server) handleFSMove(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req fsMoveRequest
	if err := decodeStrictJSON(w, r, &req, 64<<10); err != nil {
		respondDecodeError(w, err)
		return
	}
	if strings.TrimSpace(req.Source) == "" || strings.TrimSpace(req.Destination) == "" {
		respondError(w, CodeMissingParam)
		return
	}
	srcRootPath, srcRel, srcClean, code := s.resolveFSPath(req.Source, false)
	if code != CodeOK {
		respondCode(w, code, map[string]string{"path": req.Source})
		return
	}
	dstRootPath, dstRel, dstClean, code := s.resolveFSPath(req.Destination, false)
	if code != CodeOK {
		respondCode(w, code, map[string]string{"path": req.Destination})
		return
	}

	// 快速前置校验：源必须存在；非覆盖模式下如果目标已存在且不是同一文件则立即返回冲突。
	srcRoot, err := maintenanceOpenRoot(srcRootPath)
	if err != nil {
		respondCode(w, maintenanceCode(err), map[string]string{"path": srcClean})
		return
	}
	srcInfo, err := srcRoot.Lstat(srcRel)
	srcRoot.Close()
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			respondError(w, CodePlanSourceGone)
		} else {
			respondCode(w, maintenanceCode(err), map[string]string{"path": srcClean})
		}
		return
	}
	if !srcInfo.Mode().IsRegular() && !srcInfo.IsDir() {
		respondCode(w, CodePlanPath, map[string]string{"error": "仅支持移动普通文件或目录"})
		return
	}
	var bytesTotal int64
	if srcInfo.Mode().IsRegular() {
		bytesTotal = srcInfo.Size()
	}

	now := time.Now().Unix()
	taskCtx, cancel := context.WithCancel(s.scanCtx)
	task := FSTask{
		ID:          "fs-" + randomID(),
		Kind:        "move",
		State:       "queued",
		Source:      srcClean,
		Destination: dstClean,
		BytesTotal:  bytesTotal,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	s.fsTasks.create(task, cancel)

	s.fsWG.Go(func() {
		defer cancel()
		s.runFSMoveTask(taskCtx, task.ID, srcRootPath, srcRel, dstRootPath, dstRel, req.Overwrite)
	})

	respondOK(w, map[string]any{"task": task})
}

func (s *Server) handleFSTaskGet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		respondError(w, CodeMissingParam)
		return
	}
	task, ok := s.fsTasks.get(id)
	if !ok {
		respondError(w, CodeNotFound)
		return
	}
	respondOK(w, map[string]any{"task": task})
}

func (s *Server) handleFSTaskCancel(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	id := strings.TrimSpace(r.PathValue("id"))
	if id == "" {
		respondError(w, CodeMissingParam)
		return
	}
	task, ok := s.fsTasks.cancel(id)
	if !ok {
		respondError(w, CodeNotFound)
		return
	}
	respondOK(w, map[string]any{"task": task})
}

func (s *Server) runFSMoveTask(ctx context.Context, taskID, srcRootPath, srcRel, dstRootPath, dstRel string, overwrite bool) {
	finish := func(state string, errCode int, errMsg string) {
		snap, ok := s.fsTasks.update(taskID, func(t *FSTask) {
			t.State = state
			if state == "succeeded" {
				t.BytesCopied = t.BytesTotal
				t.Percent = 100
			}
			t.ErrorCode = errCode
			t.Error = errMsg
			t.FinishedAt = time.Now().Unix()
		})
		if ok {
			s.events.Publish("fs.task.finished", snap)
		}
	}

	snap, _ := s.fsTasks.update(taskID, func(t *FSTask) { t.State = "running" })
	s.events.Publish("fs.task.progress", snap)

	err := s.execFSMoveTask(ctx, taskID, srcRootPath, srcRel, dstRootPath, dstRel, overwrite)
	if err == nil {
		finish("succeeded", 0, "")
		return
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		finish("cancelled", 0, "任务已取消")
		return
	}
	code := maintenanceCode(err)
	msg := err.Error()
	if msg == "" {
		msg = codeMessages[code]
	}
	finish("failed", code, msg)
}

func (s *Server) execFSMoveTask(ctx context.Context, taskID, srcRootPath, srcRel, dstRootPath, dstRel string, overwrite bool) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	srcRoot, err := maintenanceOpenRoot(srcRootPath)
	if err != nil {
		return err
	}
	defer srcRoot.Close()

	dstRoot, err := maintenanceOpenRoot(dstRootPath)
	if err != nil {
		return err
	}
	defer dstRoot.Close()

	srcInfo, err := srcRoot.Lstat(srcRel)
	if err != nil {
		return err
	}
	srcStamp := maintenanceStamp(srcInfo)

	dstParent := filepath.Dir(dstRel)
	if dstParent != "." && dstParent != "" {
		if err := dstRoot.MkdirAll(dstParent, 0o755); err != nil {
			return err
		}
	}

	if dstInfo, err := dstRoot.Lstat(dstRel); err == nil {
		dstStamp := maintenanceStamp(dstInfo)
		if maintenanceSameIdentity(srcStamp, dstStamp) {
			return nil
		}
		if !overwrite {
			return maintenanceFailure(CodePlanCollision)
		}
		if err := dstRoot.RemoveAll(dstRel); err != nil {
			return err
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	dstDirFile, err := maintenanceDirectory(dstRoot, dstParent)
	if err != nil {
		return err
	}
	dstDev, freeBytes, err := maintenanceVolume(dstDirFile)
	dstDirFile.Close()
	if err != nil {
		return err
	}

	crossVolume := dstDev != srcStamp.Device || fsForceCrossVolumeForTest
	if !crossVolume {
		err := fsMoveEntryFunc(srcRoot, srcRel, dstRoot, dstRel)
		if err == nil || !errors.Is(err, syscall.EXDEV) {
			return err
		}
	}
	s.fsTasks.update(taskID, func(t *FSTask) { t.CrossVolume = true })
	if srcInfo.IsDir() {
		return s.crossVolumeMoveDir(ctx, taskID, srcRoot, srcRel, dstRoot, dstRel, freeBytes)
	}
	return s.crossVolumeMoveFile(ctx, taskID, srcRoot, srcRel, dstRoot, dstRel, srcStamp, freeBytes)
}

func (s *Server) copyStreamWithProgress(
	ctx context.Context,
	taskID string,
	in io.Reader,
	out io.Writer,
	buf []byte,
	totalBytes int64,
	copied *int64,
	lastEmit *time.Time,
	lastPct *int,
) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		n, readErr := in.Read(buf)
		if n > 0 {
			if err := ctx.Err(); err != nil {
				return err
			}
			if _, werr := out.Write(buf[:n]); werr != nil {
				return werr
			}
			*copied += int64(n)
			if totalBytes > 0 {
				pct := int(*copied * 100 / totalBytes)
				if pct > 99 {
					pct = 99
				}
				now := time.Now()
				if pct != *lastPct && (now.Sub(*lastEmit) >= fsProgressEmitGap || pct-*lastPct >= 5) {
					if snap, ok := s.fsTasks.update(taskID, func(t *FSTask) {
						t.BytesCopied = *copied
						t.Percent = pct
					}); ok {
						s.events.Publish("fs.task.progress", snap)
					}
					*lastEmit = now
					*lastPct = pct
				}
			}
		}
		if readErr == io.EOF {
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}

func (s *Server) crossVolumeMoveFile(
	ctx context.Context,
	taskID string,
	srcRoot *os.Root,
	srcRel string,
	dstRoot *os.Root,
	dstRel string,
	expected maintenanceFile,
	freeBytes int64,
) error {
	if expected.Size > freeBytes {
		return maintenanceFailure(CodePlanNoSpace)
	}
	s.fsTasks.update(taskID, func(t *FSTask) { t.BytesTotal = expected.Size })

	input, err := maintenanceOpenFile(srcRoot, srcRel)
	if err != nil {
		return err
	}
	defer input.Close()

	dstParent := filepath.Dir(dstRel)
	tmpName := ".vfast-fs-tmp-" + taskID + ".partial"
	tmpRel := tmpName
	if dstParent != "." && dstParent != "" {
		tmpRel = filepath.Join(dstParent, tmpName)
	}

	output, err := dstRoot.OpenFile(tmpRel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	cleanupTmp := true
	defer func() {
		_ = output.Close()
		if cleanupTmp {
			_ = dstRoot.Remove(tmpRel)
		}
	}()

	buf := make([]byte, fsMoveChunkSize)
	var copied int64
	lastEmit := time.Now()
	lastPct := -1
	if err := s.copyStreamWithProgress(ctx, taskID, input, output, buf, expected.Size, &copied, &lastEmit, &lastPct); err != nil {
		return err
	}
	if err := errors.Join(output.Sync(), output.Chmod(fs.FileMode(expected.Mode).Perm()), output.Close()); err != nil {
		return err
	}
	after, err := srcRoot.Lstat(srcRel)
	if err != nil {
		return err
	}
	if copied != expected.Size || maintenanceStamp(after) != expected {
		return maintenanceFailure(CodePlanChanged)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := maintenanceMoveEntry(dstRoot, tmpRel, dstRoot, dstRel); err != nil {
		return err
	}
	cleanupTmp = false
	return srcRoot.Remove(srcRel)
}

func (s *Server) crossVolumeMoveDir(
	ctx context.Context,
	taskID string,
	srcRoot *os.Root,
	srcRel string,
	dstRoot *os.Root,
	dstRel string,
	freeBytes int64,
) error {
	var totalBytes int64
	type copyItem struct {
		rel   string
		isDir bool
		mode  fs.FileMode
	}
	var items []copyItem
	srcSlash := filepath.ToSlash(srcRel)
	err := fs.WalkDir(srcRoot.FS(), srcSlash, func(walkPath string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || ctx.Err() != nil {
			return errors.Join(walkErr, ctx.Err())
		}
		rel, err := filepath.Rel(srcSlash, walkPath)
		if err != nil {
			return err
		}
		info, err := srcRoot.Lstat(filepath.FromSlash(walkPath))
		if err != nil {
			return err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return maintenanceFailure(CodePlanPath)
		}
		items = append(items, copyItem{rel: rel, isDir: info.IsDir(), mode: info.Mode()})
		if info.Mode().IsRegular() {
			totalBytes += info.Size()
		}
		return nil
	})
	if err != nil {
		return err
	}
	if totalBytes > freeBytes {
		return maintenanceFailure(CodePlanNoSpace)
	}
	s.fsTasks.update(taskID, func(t *FSTask) { t.BytesTotal = totalBytes })

	dstParent := filepath.Dir(dstRel)
	tmpName := ".vfast-fs-tmp-" + taskID
	tmpRel := tmpName
	if dstParent != "." && dstParent != "" {
		tmpRel = filepath.Join(dstParent, tmpName)
	}
	cleanupTmp := true
	defer func() {
		if cleanupTmp {
			_ = dstRoot.RemoveAll(tmpRel)
		}
	}()

	buf := make([]byte, fsMoveChunkSize)
	var copied int64
	lastEmit := time.Now()
	lastPct := -1

	for _, item := range items {
		if err := ctx.Err(); err != nil {
			return err
		}
		target := tmpRel
		if item.rel != "." {
			target = filepath.Join(tmpRel, item.rel)
		}
		if item.isDir {
			if err := dstRoot.MkdirAll(target, item.mode.Perm()|0o700); err != nil {
				return err
			}
			continue
		}
		source := srcRel
		if item.rel != "." {
			source = filepath.Join(srcRel, item.rel)
		}
		in, err := maintenanceOpenFile(srcRoot, source)
		if err != nil {
			return err
		}
		out, err := dstRoot.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_WRONLY, item.mode.Perm()|0o600)
		if err != nil {
			in.Close()
			return err
		}
		copyErr := s.copyStreamWithProgress(ctx, taskID, in, out, buf, totalBytes, &copied, &lastEmit, &lastPct)
		in.Close()
		if err := errors.Join(copyErr, out.Sync(), out.Close()); err != nil {
			return err
		}
	}

	if err := maintenanceMoveEntry(dstRoot, tmpRel, dstRoot, dstRel); err != nil {
		return err
	}
	cleanupTmp = false
	return srcRoot.RemoveAll(srcRel)
}
