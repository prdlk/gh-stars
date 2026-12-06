// Package clock abstracts time so that waits and timestamps can be faked in tests.
package clock

import (
	"context"
	"time"
)

// Clock gives the current time and sleeps.
type Clock interface {
	Now() time.Time
	Sleep(ctx context.Context, d time.Duration) error
}

// Real is the system clock.
type Real struct{}

// Now returns the current time.
func (Real) Now() time.Time { return time.Now() }

// Sleep waits for d or until ctx is done.
func (Real) Sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// Stamp formats t as RFC 3339 UTC with second precision, the storage format of all times.
func Stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }
