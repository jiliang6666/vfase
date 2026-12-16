package api

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"golang.org/x/text/unicode/norm"
)

const (
	fsMaxSmallFileBytes = 50 << 20  // 50 MiB
	fsUploadChunkSize   = 256 << 10 // 256 KiB
)

var (
	fsMaxUploadBytes    int64 = 4 << 30 // 4 GiB
	fsUploadIdleTimeout       = 2 * time.Minute
)

type fsEntryView struct {
	Name          string `json:"name"`
	Path          string `json:"path"`
	RelPath       string `json:"rel_path"`
	IsDir         bool   `json:"is_dir"`
	IsSymlink     bool   `json:"is_symlink,omitempty"`
	Size          int64  `json:"size"`
	Mtime         int64  `json:"mtime"`
	HasIncomplete bool   `json:"has_incomplete,omitempty"`
}

func isIncompleteDownloadName(name string) bool {
	lower := strings.ToLower(name)
	ext := strings.ToLower(filepath.Ext(lower))
	return ext == ".xltd" || ext == ".td" || lower == ".xltd" || lower == ".td"
}

func parseBoolQuery(r *http.Request, key string) bool {
	v := strings.ToLower(strings.TrimSpace(r.URL.Query().Get(key)))
	return v == "1" || v == "true" || v == "yes"
}

func fsJoinRoot(rootPath, rel string) string {
	if rel == "" || rel == "." {
		return rootPath
	}
	return filepath.Join(rootPath, filepath.FromSlash(rel))
}

func (s *Server) openFSRoot(w http.ResponseWriter, rawPath string, allowRootItself bool) (*os.Root, string, string, string, bool) {
	rootPath, relPath, cleanPath, code := s.resolveFSPath(rawPath, allowRootItself)
	if code != CodeOK {
		respondCode(w, code, map[string]string{"path": rawPath})
		return nil, "", "", "", false
	}
	root, err := maintenanceOpenRoot(rootPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			respondError(w, CodePlanSourceGone)
		} else {
			respondCode(w, maintenanceCode(err), map[string]string{"path": cleanPath})
		}
		return nil, "", "", "", false
	}
	return root, rootPath, relPath, cleanPath, true
}

func (s *Server) handleFSList(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	rawPath := r.URL.Query().Get("path")
	if strings.TrimSpace(rawPath) == "" {
		respondError(w, CodeMissingParam)
		return
	}
	root, rootPath, relPath, cleanPath, ok := s.openFSRoot(w, rawPath, true)
	if !ok {
		return
	}
	defer root.Close()
	recursive := parseBoolQuery(r, "recursive")
	dirsOnly := parseBoolQuery(r, "dirs_only")
	includeHidden := parseBoolQuery(r, "include_hidden")
	ignorePath := strings.TrimSpace(r.URL.Query().Get("ignore_path"))
	if ignorePath != "" {
		ignorePath = norm.NFC.String(filepath.Clean(ignorePath))
	}

	info, err := root.Lstat(relPath)
	if err != nil {
		respondCode(w, maintenanceCode(err), map[string]string{"path": cleanPath})
		return
	}
	if !info.IsDir() {
		respondCode(w, CodeInvalidParam, map[string]string{"error": "指定路径不是目录"})
		return
	}

	entries := make([]fsEntryView, 0)
	incompleteSet := make(map[string]struct{})

	isIgnored := func(full string) bool {
		if ignorePath == "" {
			return false
		}
		return full == ignorePath || strings.HasPrefix(full, ignorePath+string(filepath.Separator))
	}

	if !recursive {
		dirFile, err := root.Open(relPath)
		if err != nil {
			respondCode(w, maintenanceCode(err), map[string]string{"path": cleanPath})
			return
		}
		defer dirFile.Close()
		dirEntries, err := dirFile.ReadDir(-1)
		if err != nil {
			respondCode(w, maintenanceCode(err), map[string]string{"path": cleanPath})
			return
		}
		for _, de := range dirEntries {
			name := de.Name()
			if isIncompleteDownloadName(name) {
				incompleteSet[cleanPath] = struct{}{}
			}
			if !includeHidden && strings.HasPrefix(name, ".") {
				continue
			}
			childRel := name
			if relPath != "." {
				childRel = filepath.Join(relPath, name)
			}
			full := fsJoinRoot(rootPath, childRel)
			if s.fsPathProtected(rootPath, full) || isIgnored(full) {
				continue
			}
			linfo, lerr := root.Lstat(childRel)
			if lerr != nil {
				continue
			}
			isSym := linfo.Mode()&os.ModeSymlink != 0
			isDir := linfo.IsDir()
			if dirsOnly && !isDir {
				continue
			}
			entries = append(entries, fsEntryView{
				Name:      name,
				Path:      full,
				RelPath:   filepath.ToSlash(name),
				IsDir:     isDir,
				IsSymlink: isSym,
				Size:      linfo.Size(),
				Mtime:     linfo.ModTime().Unix(),
			})
		}
	} else {
		baseSlash := filepath.ToSlash(relPath)
		_ = fs.WalkDir(root.FS(), baseSlash, func(walkPath string, d fs.DirEntry, walkErr error) error {
			if walkErr != nil {
				return nil
			}
			if walkPath == baseSlash {
				return nil
			}
			if err := r.Context().Err(); err != nil {
				return err
			}
			full := fsJoinRoot(rootPath, walkPath)
			if s.fsPathProtected(rootPath, full) || isIgnored(full) {
				if d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			name := d.Name()
			if isIncompleteDownloadName(name) {
				incompleteSet[filepath.Dir(full)] = struct{}{}
			}
			linfo, lerr := root.Lstat(filepath.FromSlash(walkPath))
			if lerr != nil {
				return nil
			}
			isSym := linfo.Mode()&os.ModeSymlink != 0
			if isSym {
				return nil
			}
			if !includeHidden && strings.HasPrefix(name, ".") {
				if linfo.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			isDir := linfo.IsDir()
			if dirsOnly && !isDir {
				return nil
			}
			relFromTarget, rerr := filepath.Rel(cleanPath, full)
			if rerr != nil {
				relFromTarget = name
			}
			entries = append(entries, fsEntryView{
				Name:    name,
				Path:    full,
				RelPath: filepath.ToSlash(relFromTarget),
				IsDir:   isDir,
				Size:    linfo.Size(),
				Mtime:   linfo.ModTime().Unix(),
			})
			return nil
		})
	}

	sort.Slice(entries, func(i, j int) bool {
		if entries[i].IsDir != entries[j].IsDir {
			return entries[i].IsDir
		}
		return entries[i].RelPath < entries[j].RelPath
	})

	incompleteDirs := make([]string, 0, len(incompleteSet))
	for dir := range incompleteSet {
		incompleteDirs = append(incompleteDirs, dir)
	}
	sort.Strings(incompleteDirs)
	for i := range entries {
		if entries[i].IsDir {
			if _, ok := incompleteSet[entries[i].Path]; ok {
				entries[i].HasIncomplete = true
			}
		}
	}

	parent := ""
	if cleanPath != rootPath {
		parent = filepath.Dir(cleanPath)
	}
	respondOK(w, map[string]any{
		"path":            cleanPath,
		"root":            rootPath,
		"parent":          parent,
		"entries":         entries,
		"incomplete_dirs": incompleteDirs,
	})
}

func (s *Server) handleFSStat(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	rawPath := r.URL.Query().Get("path")
	if strings.TrimSpace(rawPath) == "" {
		respondError(w, CodeMissingParam)
		return
	}
	rootPath, relPath, cleanPath, code := s.resolveFSPath(rawPath, true)
	if code != CodeOK {
		respondCode(w, code, map[string]string{"path": rawPath})
		return
	}
	root, err := maintenanceOpenRoot(rootPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			respondOK(w, map[string]any{"exists": false, "path": cleanPath})
			return
		}
		respondCode(w, maintenanceCode(err), map[string]string{"path": cleanPath})
		return
	}
	defer root.Close()
	info, err := root.Lstat(relPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			respondOK(w, map[string]any{"exists": false, "path": cleanPath})
			return
		}
		respondCode(w, maintenanceCode(err), map[string]string{"path": cleanPath})
		return
	}
	stamp := maintenanceStamp(info)
	respondOK(w, map[string]any{
		"exists":     true,
		"path":       cleanPath,
		"is_dir":     info.IsDir(),
		"is_regular": info.Mode().IsRegular(),
		"is_symlink": info.Mode()&os.ModeSymlink != 0,
		"size":       info.Size(),
		"mtime":      info.ModTime().Unix(),
		"device":     stamp.Device,
		"inode":      stamp.Inode,
	})
}

func (s *Server) handleFSMkdir(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req struct {
		Path string `json:"path"`
	}
	if err := decodeStrictJSON(w, r, &req, 64<<10); err != nil {
		respondDecodeError(w, err)
		return
	}
	if strings.TrimSpace(req.Path) == "" {
		respondError(w, CodeMissingParam)
		return
	}
	root, _, relPath, cleanPath, ok := s.openFSRoot(w, req.Path, true)
	if !ok {
		return
	}
	defer root.Close()
	if relPath != "." {
		if err := root.MkdirAll(relPath, 0o755); err != nil {
			respondCode(w, maintenanceCode(err), map[string]string{"path": cleanPath})
			return
		}
	}
	respondOK(w, map[string]any{"path": cleanPath, "created": true})
}

func (s *Server) handleFSFileGet(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	rawPath := r.URL.Query().Get("path")
	if strings.TrimSpace(rawPath) == "" {
		respondError(w, CodeMissingParam)
		return
	}
	root, _, relPath, cleanPath, ok := s.openFSRoot(w, rawPath, false)
	if !ok {
		return
	}
	defer root.Close()
	file, err := maintenanceOpenFile(root, relPath)
	if err != nil {
		respondCode(w, maintenanceCode(err), map[string]string{"path": cleanPath})
		return
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		respondCode(w, maintenanceCode(err), map[string]string{"path": cleanPath})
		return
	}
	if !info.Mode().IsRegular() {
		respondCode(w, CodeInvalidParam, map[string]string{"error": "仅支持读取普通文件"})
		return
	}
	if info.Size() > fsMaxSmallFileBytes {
		respondError(w, CodeBodyTooLarge)
		return
	}
	ctype := mime.TypeByExtension(strings.ToLower(filepath.Ext(cleanPath)))
	if ctype == "" {
		ctype = "application/octet-stream"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	w.Header().Set("X-Vfast-Mtime", strconv.FormatInt(info.ModTime().Unix(), 10))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, io.LimitReader(file, fsMaxSmallFileBytes))
}

func writeAtomicInRoot(root *os.Root, relPath string, data []byte) (fs.FileInfo, error) {
	parent := filepath.Dir(relPath)
	if parent != "." && parent != "" {
		if err := root.MkdirAll(parent, 0o755); err != nil {
			return nil, err
		}
	}
	tmpName := ".vfast-write-" + randomID() + ".tmp"
	tmpRel := tmpName
	if parent != "." && parent != "" {
		tmpRel = filepath.Join(parent, tmpName)
	}
	f, err := root.OpenFile(tmpRel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = root.Remove(tmpRel)
		}
	}()
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	if err := root.Rename(tmpRel, relPath); err != nil {
		return nil, err
	}
	cleanup = false
	return root.Lstat(relPath)
}

func (s *Server) handleFSFilePut(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	rawPath := r.URL.Query().Get("path")
	if strings.TrimSpace(rawPath) == "" {
		respondError(w, CodeMissingParam)
		return
	}
	root, _, relPath, cleanPath, ok := s.openFSRoot(w, rawPath, false)
	if !ok {
		return
	}
	defer root.Close()
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, fsMaxSmallFileBytes))
	if err != nil {
		respondDecodeError(w, err)
		return
	}
	if existing, err := root.Lstat(relPath); err == nil && !existing.Mode().IsRegular() {
		respondCode(w, CodePlanCollision, map[string]string{"error": "目标不是可覆盖的普通文件"})
		return
	}
	info, err := writeAtomicInRoot(root, relPath, data)
	if err != nil {
		respondCode(w, maintenanceCode(err), map[string]string{"path": cleanPath})
		return
	}
	respondOK(w, map[string]any{
		"path":  cleanPath,
		"size":  info.Size(),
		"mtime": info.ModTime().Unix(),
	})
}

func writeStreamAtomicInRoot(root *os.Root, relPath string, src io.Reader, onChunk func()) (fs.FileInfo, error) {
	parent := filepath.Dir(relPath)
	if parent != "." && parent != "" {
		if err := root.MkdirAll(parent, 0o755); err != nil {
			return nil, err
		}
	}
	tmpName := ".vfast-upload-" + randomID() + ".tmp"
	tmpRel := tmpName
	if parent != "." && parent != "" {
		tmpRel = filepath.Join(parent, tmpName)
	}
	f, err := root.OpenFile(tmpRel, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, err
	}
	cleanup := true
	defer func() {
		if cleanup {
			_ = root.Remove(tmpRel)
		}
	}()

	buf := make([]byte, fsUploadChunkSize)
	for {
		if onChunk != nil {
			onChunk()
		}
		n, rerr := src.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				_ = f.Close()
				return nil, werr
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			_ = f.Close()
			return nil, rerr
		}
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	if err := root.Rename(tmpRel, relPath); err != nil {
		return nil, err
	}
	cleanup = false
	return root.Lstat(relPath)
}

func (s *Server) handleFSUpload(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	rawPath := r.URL.Query().Get("path")
	if strings.TrimSpace(rawPath) == "" {
		respondError(w, CodeMissingParam)
		return
	}
	root, _, relPath, cleanPath, ok := s.openFSRoot(w, rawPath, false)
	if !ok {
		return
	}
	defer root.Close()

	overwrite := true
	if rawOverwrite := strings.TrimSpace(strings.ToLower(r.URL.Query().Get("overwrite"))); rawOverwrite == "0" || rawOverwrite == "false" {
		overwrite = false
	}

	if existing, err := root.Lstat(relPath); err == nil {
		if !existing.Mode().IsRegular() {
			respondCode(w, CodePlanCollision, map[string]string{"error": "目标不是可覆盖的普通文件"})
			return
		}
		if !overwrite {
			respondCode(w, CodePlanCollision, map[string]string{"error": "目标文件已存在", "path": cleanPath})
			return
		}
	}

	controller := http.NewResponseController(w)
	body := http.MaxBytesReader(w, r.Body, atomic.LoadInt64(&fsMaxUploadBytes))
	info, err := writeStreamAtomicInRoot(root, relPath, body, func() {
		_ = controller.SetReadDeadline(time.Now().Add(fsUploadIdleTimeout))
	})
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			respondError(w, CodeBodyTooLarge)
			return
		}
		if r.Context().Err() != nil {
			return
		}
		respondCode(w, maintenanceCode(err), map[string]string{"path": cleanPath})
		return
	}
	respondOK(w, map[string]any{
		"path":  cleanPath,
		"size":  info.Size(),
		"mtime": info.ModTime().Unix(),
	})
}

func (s *Server) handleFSFileDelete(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	rawPath := r.URL.Query().Get("path")
	if strings.TrimSpace(rawPath) == "" {
		respondError(w, CodeMissingParam)
		return
	}
	root, _, relPath, cleanPath, ok := s.openFSRoot(w, rawPath, false)
	if !ok {
		return
	}
	defer root.Close()
	recursive := parseBoolQuery(r, "recursive")
	info, err := root.Lstat(relPath)
	if err != nil {
		respondCode(w, maintenanceCode(err), map[string]string{"path": cleanPath})
		return
	}
	if info.IsDir() {
		if recursive {
			err = root.RemoveAll(relPath)
		} else {
			err = root.Remove(relPath)
		}
	} else {
		err = root.Remove(relPath)
	}
	if err != nil {
		respondCode(w, maintenanceCode(err), map[string]string{"path": cleanPath})
		return
	}
	respondOK(w, map[string]any{"path": cleanPath, "deleted": true})
}

func decodeStrictJSON(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) error {
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	var extra json.RawMessage
	if err := decoder.Decode(&extra); err != io.EOF {
		if err == nil {
			return errors.New("extra JSON value")
		}
		return err
	}
	return nil
}

func respondDecodeError(w http.ResponseWriter, err error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		respondError(w, CodeBodyTooLarge)
		return
	}
	respondError(w, CodeInvalidBody)
}
