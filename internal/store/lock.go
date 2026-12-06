package store

import (
	"os"
	"path/filepath"

	"github.com/gofrs/flock"

	"github.com/prdlk/gh-stars/internal/apperr"
)

// TryLock takes the file lock at path without waiting. A held lock is Busy.
// The OS releases the lock when the process dies.
func TryLock(path, what string) (unlock func(), err error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	fl := flock.New(path, flock.SetPermissions(0o600))
	ok, err := fl.TryLock()
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, apperr.New(apperr.Busy, "Another %s is running.", what).WithHint("Wait for it to finish; `gh stars status` shows the last run.")
	}
	return func() { _ = fl.Unlock() }, nil
}
