//go:build darwin || linux

package api

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"
)

func maintenanceStamp(info fs.FileInfo) maintenanceFile {
	stat := info.Sys().(*syscall.Stat_t)
	return maintenanceFile{uint64(stat.Dev), uint64(stat.Ino), info.Size(), info.ModTime().UnixNano(), uint32(info.Mode())}
}

func maintenanceVolume(parent *os.File) (uint64, int64, error) {
	info, err := parent.Stat()
	if err != nil {
		return 0, 0, err
	}
	var stat unix.Statfs_t
	if err := unix.Fstatfs(int(parent.Fd()), &stat); err != nil {
		return 0, 0, err
	}
	return maintenanceStamp(info).Device, int64(stat.Bavail) * int64(stat.Bsize), nil
}

// Pin each directory component and refuse symlinks, including an in-root
// replacement that could otherwise bypass the path's protection rules.
func maintenanceDirectory(root *os.Root, rel string) (*os.File, error) {
	dir, err := root.Open(".")
	if err != nil || rel == "." {
		return dir, err
	}
	for _, component := range strings.Split(rel, string(filepath.Separator)) {
		fd, err := unix.Openat(int(dir.Fd()), component, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		dir.Close()
		if err != nil {
			return nil, err
		}
		dir = os.NewFile(uintptr(fd), component)
	}
	return dir, nil
}

func maintenanceOpenFile(root *os.Root, rel string) (*os.File, error) {
	dir, err := maintenanceDirectory(root, filepath.Dir(rel))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	fd, err := unix.Openat(int(dir.Fd()), filepath.Base(rel), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), rel), nil
}
