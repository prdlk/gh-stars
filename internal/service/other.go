//go:build !linux && !darwin && !windows

package service

import (
	"context"
	"runtime"
	"time"
)

func newBackend() (backend, error) {
	return nil, unsupported("The background service is not available on %s.", runtime.GOOS)
}

// RunScheduler is not available on this platform.
func RunScheduler(ctx context.Context, dir string, interval time.Duration, classify string) error {
	return unsupported("The background service is not available on %s.", runtime.GOOS)
}
