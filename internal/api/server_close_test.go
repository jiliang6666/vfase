package api

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestServerCloseContextHonorsDeadline(t *testing.T) {
	env := newTestEnv(t)
	env.srv.scanWG.Add(1)
	defer env.srv.scanWG.Done()

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	started := time.Now()
	err := env.srv.CloseContext(ctx)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("CloseContext error = %v, want deadline exceeded", err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("CloseContext blocked for %v", elapsed)
	}
}
