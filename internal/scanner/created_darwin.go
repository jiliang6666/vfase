//go:build darwin

package scanner

import (
	"io/fs"
	"syscall"
	"time"
)

func fileCreatedAt(_ string, info fs.FileInfo) int64 {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0
	}
	created := stat.Birthtimespec
	if created.Sec <= 0 {
		return 0
	}
	return time.Unix(created.Sec, created.Nsec).UnixNano()
}
