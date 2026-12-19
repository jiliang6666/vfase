package thumbnail

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
)

var (
	cacheImageFile       = regexp.MustCompile(`^(?:[a-f0-9]{40}-[a-f0-9]{40}\.jpg|[a-f0-9]{40}\.jpg|\.thumb-[0-9]+\.tmp)$`)
	legacyCacheImageFile = regexp.MustCompile(`^(?:[a-f0-9]{40}\.jpg|\.thumb-[0-9]+\.tmp)$`)
	shardDirName         = regexp.MustCompile(`^[a-f0-9]{2}$`)
)

func (c *Cache) removeLegacyFiles() {
	entries, err := os.ReadDir(c.root)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !legacyCacheImageFile.MatchString(entry.Name()) {
			continue
		}
		_ = os.Remove(filepath.Join(c.root, entry.Name()))
	}
}

func (c *Cache) DiskCacheUsage(ctx context.Context, clean bool) (int64, error) {
	c.diskMu.Lock()
	defer c.diskMu.Unlock()
	if clean {
		c.mu.Lock()
		c.clearGen++
		clear(c.entries)
		clear(c.itemKeys)
		c.order.Init()
		c.memOrder.Init()
		c.memBytes = 0
		c.mu.Unlock()
	}
	info, err := os.Lstat(c.root)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if !info.IsDir() {
		return 0, fs.ErrInvalid
	}
	root, err := os.OpenRoot(c.root)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	return scanThumbnailRoot(ctx, root, ".", clean, true)
}

func scanThumbnailRoot(ctx context.Context, root *os.Root, relDir string, clean, allowShards bool) (int64, error) {
	entries, err := fs.ReadDir(root.FS(), relDir)
	if err != nil {
		return 0, err
	}
	var total int64
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		name := entry.Name()
		relPath := name
		if relDir != "." {
			relPath = relDir + "/" + name
		}
		if allowShards && entry.IsDir() && shardDirName.MatchString(name) {
			subTotal, err := scanThumbnailRoot(ctx, root, relPath, clean, false)
			if err != nil {
				return 0, err
			}
			total += subTotal
			continue
		}
		if !entry.Type().IsRegular() || !cacheImageFile.MatchString(name) {
			continue
		}
		if clean {
			err = root.Remove(relPath)
		} else {
			info, statErr := entry.Info()
			err = statErr
			if err == nil {
				total += info.Size()
			}
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return 0, err
		}
	}
	return total, nil
}
