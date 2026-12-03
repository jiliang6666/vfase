package transcode

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	cacheSessionDirectory = regexp.MustCompile(`^[A-Za-z0-9_-]{1,48}-[a-f0-9]{8}$`)
	cacheSubtitleFile     = regexp.MustCompile(`^(?:[a-f0-9]{64}\.(?:vtt|sup)|\.subtitle-.*)$`)
)

func (m *Manager) DiskCacheUsage(ctx context.Context, clean bool) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	info, err := os.Lstat(m.workDir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !info.IsDir() {
		return 0, fs.ErrInvalid
	}
	root, err := os.OpenRoot(m.workDir)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return 0, err
	}
	active := make(map[string]bool, len(m.sessions))
	for _, session := range m.sessions {
		active[filepath.Base(session.Dir)] = true
	}
	activeSubJobs := make(map[string]bool)
	var activeSubTemps []string
	if m.subtitles != nil {
		m.subtitles.mu.Lock()
		for jobPath := range m.subtitles.jobs {
			name := filepath.Base(jobPath)
			activeSubJobs[name] = true
			stem := strings.TrimSuffix(name, filepath.Ext(name))
			activeSubTemps = append(activeSubTemps, subtitleTempPrefix(stem))
		}
		m.subtitles.mu.Unlock()
	}
	var total int64
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		name := entry.Name()
		if name == "subtitles" && entry.IsDir() {
			subTotal, subErr := diskSubtitleUsage(ctx, root, clean, activeSubJobs, activeSubTemps)
			if subErr != nil {
				return 0, subErr
			}
			total += subTotal
			continue
		}
		if !entry.IsDir() || !cacheSessionDirectory.MatchString(name) {
			continue
		}
		if clean && !active[name] {
			if err := root.RemoveAll(name); err != nil {
				return 0, err
			}
			continue
		}
		err := fs.WalkDir(root.FS(), name, func(_ string, child fs.DirEntry, walkErr error) error {
			if errors.Is(walkErr, fs.ErrNotExist) {
				return nil
			}
			if walkErr != nil {
				return walkErr
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if !child.Type().IsRegular() {
				return nil
			}
			info, err := child.Info()
			if err == nil {
				total += info.Size()
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			return nil
		})
		if err != nil {
			return 0, err
		}
	}
	return total, nil
}

func diskSubtitleUsage(ctx context.Context, root *os.Root, clean bool, activeSubJobs map[string]bool, activeSubTemps []string) (int64, error) {
	subEntries, err := fs.ReadDir(root.FS(), "subtitles")
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var total int64
	for _, entry := range subEntries {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		name := entry.Name()
		if !entry.Type().IsRegular() || !cacheSubtitleFile.MatchString(name) {
			continue
		}
		rel := "subtitles/" + name
		if clean && !activeSubJobs[name] && !isActiveSubtitleTemp(name, activeSubTemps) {
			if err := root.Remove(rel); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return 0, err
			}
			continue
		}
		info, err := entry.Info()
		if err == nil {
			total += info.Size()
		} else if !errors.Is(err, fs.ErrNotExist) {
			return 0, err
		}
	}
	return total, nil
}

func isActiveSubtitleTemp(name string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}
