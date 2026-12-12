package api

import (
	"errors"

	"golang.org/x/sys/unix"
)

func maintenanceRename(fromFD int, from string, toFD int, to string) error {
	err := unix.Renameat2(fromFD, from, toFD, to, unix.RENAME_NOREPLACE)
	if errors.Is(err, unix.ENOSYS) {
		var st unix.Stat_t
		if statErr := unix.Fstatat(toFD, to, &st, unix.AT_SYMLINK_NOFOLLOW); statErr == nil {
			return unix.EEXIST
		}
		return unix.Renameat(fromFD, from, toFD, to)
	}
	return err
}
