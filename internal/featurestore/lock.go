package featurestore

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

var ErrAnalysisRunning = errors.New("video analysis is already running")

// TryAnalysisLock coordinates backfills and workers using the same analysis database.
// Workers share the lock. Backfill callers use an exclusive lock and skip when it is busy.
// Closing the returned file releases the lock, including on process exit.
func (s *Store) TryAnalysisLock(exclusive bool) (*os.File, error) {
	file, err := os.OpenFile(s.lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open analysis lock: %w", err)
	}
	mode := syscall.LOCK_SH
	if exclusive {
		mode = syscall.LOCK_EX
	}
	for {
		err = syscall.Flock(int(file.Fd()), mode|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err == nil {
		return file, nil
	}
	file.Close()
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, ErrAnalysisRunning
	}
	return nil, fmt.Errorf("lock analysis: %w", err)
}
