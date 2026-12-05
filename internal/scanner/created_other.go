//go:build !darwin && !linux

package scanner

import "io/fs"

func fileCreatedAt(_ string, _ fs.FileInfo) int64 {
	return 0
}
