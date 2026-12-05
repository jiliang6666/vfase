package api

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"vfast/internal/config"
)

type maintenanceFailure int

func (e maintenanceFailure) Error() string { return codeMessages[int(e)] }

func maintenanceCode(err error) int {
	var failure maintenanceFailure
	switch {
	case err == nil:
		return CodeOK
	case errors.As(err, &failure):
		return int(failure)
	case errors.Is(err, fs.ErrExist):
		return CodePlanCollision
	case errors.Is(err, fs.ErrNotExist):
		return CodePlanSourceGone
	case errors.Is(err, syscall.ENOSPC):
		return CodePlanNoSpace
	case errors.Is(err, syscall.EBUSY) || errors.Is(err, syscall.ETXTBSY):
		return CodePlanBusy
	case errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENOTDIR):
		return CodePlanPath
	default:
		return CodePlanStepFailed
	}
}

func maintenanceRelative(root, path string) (string, bool) {
	rel, err := filepath.Rel(root, path)
	return rel, err == nil && rel != "." && filepath.IsLocal(rel)
}

func maintenanceRootPath(lib config.Library, path string) string {
	for _, root := range lib.Roots {
		if _, ok := maintenanceRelative(root, path); ok {
			return filepath.Clean(root)
		}
	}
	return ""
}

func maintenanceOpenRoot(path string) (*os.Root, error) {
	if path == "" {
		return nil, maintenanceFailure(CodePlanPath)
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err != nil || !info.IsDir() || !os.SameFile(info, opened) {
		root.Close()
		return nil, maintenanceFailure(CodePlanPath)
	}
	return root, nil
}

func (s *Server) maintenanceProtected(lib config.Library, root, path string) bool {
	rel, ok := maintenanceRelative(root, path)
	if !ok {
		return true
	}
	for _, managed := range []string{s.cfg.DataDir, s.cfg.ResolvedTranscodeDir()} {
		absolute, err := filepath.Abs(managed)
		if err == nil {
			_, managedAboveLibrary := maintenanceRelative(absolute, root)
			if _, within := maintenanceRelative(absolute, path); absolute == path || within && !managedAboveLibrary {
				return true
			}
		}
	}
	for _, component := range strings.Split(rel, string(filepath.Separator)) {
		lower := strings.ToLower(component)
		if strings.HasPrefix(lower, ".") || lower == "libraries.json" || lower == "settings.json" || lower == "users.db" || strings.HasPrefix(lower, "users.db-") ||
			lower == "catalog.db" || strings.HasPrefix(lower, "catalog.db-") ||
			lower == "analysis.db" || strings.HasPrefix(lower, "analysis.db-") {
			return true
		}
	}
	for _, pattern := range lib.ProtectedPatterns {
		for candidate := rel; candidate != "."; candidate = filepath.Dir(candidate) {
			if match, err := filepath.Match(strings.ToLower(pattern), strings.ToLower(candidate)); match || err != nil {
				return true
			}
			if match, _ := filepath.Match(strings.ToLower(pattern), strings.ToLower(filepath.Base(candidate))); match {
				return true
			}
			if match, _ := filepath.Match(strings.ToLower(pattern), strings.ToLower(filepath.Join(root, candidate))); match {
				return true
			}
		}
	}
	return false
}

func (s *Server) maintenanceSnapshot(ctx context.Context, root *os.Root, rel string, lib config.Library, checkPolicy bool) (map[string]maintenanceFile, int64, error) {
	files := make(map[string]maintenanceFile)
	var total int64
	err := fs.WalkDir(root.FS(), filepath.ToSlash(rel), func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		member, err := filepath.Rel(rel, filepath.FromSlash(path))
		if err != nil {
			return err
		}
		if checkPolicy && s.maintenanceProtected(lib, root.Name(), filepath.Join(root.Name(), path)) {
			return maintenanceFailure(CodePlanProtected)
		}
		info, err := root.Lstat(path)
		if err != nil {
			return err
		}
		if !info.IsDir() && !info.Mode().IsRegular() {
			return maintenanceFailure(CodePlanPath)
		}
		file := maintenanceStamp(info)
		if parent, ok := files[filepath.Dir(member)]; member != "." && ok && file.Device != parent.Device {
			return maintenanceFailure(CodePlanCrossVolume)
		}
		files[member] = file
		if info.Mode().IsRegular() {
			total += info.Size()
		}
		return nil
	})
	return files, total, err
}

func maintenanceAt(root *os.Root, rel string) (maintenanceFile, error) {
	info, err := root.Lstat(rel)
	if err != nil {
		return maintenanceFile{}, err
	}
	return maintenanceStamp(info), nil
}

func maintenanceMoveEntry(fromRoot *os.Root, from string, toRoot *os.Root, to string) error {
	source, err := maintenanceDirectory(fromRoot, filepath.Dir(from))
	if err != nil {
		return err
	}
	defer source.Close()
	destination, err := maintenanceDirectory(toRoot, filepath.Dir(to))
	if err != nil {
		return err
	}
	defer destination.Close()
	if err := maintenanceRename(int(source.Fd()), filepath.Base(from), int(destination.Fd()), filepath.Base(to)); err != nil {
		return err
	}
	return errors.Join(destination.Sync(), source.Sync())
}

func maintenanceSameIdentity(a, b maintenanceFile) bool {
	return a.Device == b.Device && a.Inode == b.Inode && a.Mode == b.Mode
}

func maintenanceTemp(rel, id, suffix string) string {
	return filepath.Join(filepath.Dir(rel), ".vfast-tmp-"+id+"-"+suffix)
}

func (s *Server) maintenanceCopy(ctx context.Context, from *os.Root, src string, to *os.Root, dst string, step *maintenanceStep) error {
	files := step.meta.Files
	entries := slices.Sorted(maps.Keys(files))
	// Directory names precede their children in sort order.
	for _, path := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		file := files[path]
		source, target := filepath.Join(src, path), filepath.Join(dst, path)
		mode := fs.FileMode(file.Mode)
		if mode.IsDir() {
			if err := to.Mkdir(target, mode.Perm()|0o700); err != nil {
				return err
			}
			continue
		}
		if err := maintenanceCopyFile(from, source, to, target, file); err != nil {
			return err
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(entries)))
	for _, path := range entries {
		file := files[path]
		if !fs.FileMode(file.Mode).IsDir() {
			continue
		}
		target := filepath.Join(dst, path)
		dir, err := maintenanceDirectory(to, target)
		if err != nil {
			return err
		}
		err = dir.Chmod(fs.FileMode(file.Mode).Perm())
		if err == nil {
			err = dir.Sync()
		}
		dir.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func maintenanceCopyFile(from *os.Root, src string, to *os.Root, dst string, expected maintenanceFile) error {
	input, err := maintenanceOpenFile(from, src)
	if err != nil {
		return err
	}
	defer input.Close()
	before, err := input.Stat()
	if err != nil {
		return err
	}
	if maintenanceStamp(before) != expected {
		return maintenanceFailure(CodePlanChanged)
	}
	output, err := to.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer output.Close()
	if _, err := io.Copy(output, input); err != nil {
		return err
	}
	after, err := input.Stat()
	if err != nil {
		return err
	}
	if maintenanceStamp(after) != expected {
		return maintenanceFailure(CodePlanChanged)
	}
	if err := output.Chmod(fs.FileMode(expected.Mode).Perm()); err != nil {
		return err
	}
	updated := time.Unix(0, expected.Modified)
	if err := to.Chtimes(dst, updated, updated); err != nil {
		return err
	}
	return output.Sync()
}
