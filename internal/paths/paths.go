// Package paths resolves the data directory, the host and login, and the files of an account.
package paths

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/cli/go-gh/v2/pkg/auth"
)

// EnvDir overrides the data directory.
const EnvDir = "GH_STARS_DIR"

// EnvLogin overrides the login read from <dir>/<host>/current.
const EnvLogin = "GH_STARS_LOGIN"

// EnvFixtures makes the API client replay recorded responses from a directory.
const EnvFixtures = "GH_STARS_API_FIXTURES"

// DataDir returns the root data directory (decision 12.1).
func DataDir() (string, error) {
	if d := os.Getenv(EnvDir); d != "" {
		return filepath.Abs(d)
	}
	if d := os.Getenv("XDG_DATA_HOME"); d != "" && filepath.IsAbs(d) {
		return filepath.Join(d, "gh-stars"), nil
	}
	if runtime.GOOS == "windows" {
		if d := os.Getenv("LocalAppData"); d != "" {
			return filepath.Join(d, "gh-stars"), nil
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolving home directory: %w", err)
	}
	return filepath.Join(home, ".local", "share", "gh-stars"), nil
}

// Host returns the GitHub host the commands work against.
func Host() string {
	if os.Getenv(EnvFixtures) != "" && os.Getenv("GH_HOST") == "" {
		return "github.com"
	}
	h, _ := auth.DefaultHost()
	return auth.NormalizeHostname(h)
}

// Account names the files of one host and login.
type Account struct {
	Dir   string // data root
	Host  string
	Login string
}

func (a Account) base() string {
	return filepath.Join(a.Dir, safe(a.Host), safe(strings.ToLower(a.Login)))
}

// AccountDir is <dir>/<host>/<login>.
func (a Account) AccountDir() string { return a.base() }

// DBPath is the SQLite file of the account.
func (a Account) DBPath() string { return filepath.Join(a.base(), "stars.db") }

// SyncLock is the lock file held by a sync.
func (a Account) SyncLock() string { return filepath.Join(a.base(), "sync.lock") }

// ClassifyLock is the lock file held by a classify run.
func (a Account) ClassifyLock() string { return filepath.Join(a.base(), "classify.lock") }

// CurrentFile is <dir>/<host>/current.
func CurrentFile(dir, host string) string { return filepath.Join(dir, safe(host), "current") }

// ServiceState is <dir>/service.json.
func ServiceState(dir string) string { return filepath.Join(dir, "service.json") }

// LogDir is <dir>/logs.
func LogDir(dir string) string { return filepath.Join(dir, "logs") }

// Resolve returns the account read commands use: GH_STARS_LOGIN, or the login of
// the last sync on the host. ok is false when neither is known.
func Resolve() (acct Account, ok bool, err error) {
	dir, err := DataDir()
	if err != nil {
		return Account{}, false, err
	}
	host := Host()
	acct = Account{Dir: dir, Host: host}
	if l := os.Getenv(EnvLogin); l != "" {
		acct.Login = l
		return acct, true, nil
	}
	b, err := os.ReadFile(CurrentFile(dir, host))
	if errors.Is(err, fs.ErrNotExist) {
		return acct, false, nil
	}
	if err != nil {
		return acct, false, err
	}
	acct.Login = strings.TrimSpace(string(b))
	return acct, acct.Login != "", nil
}

// WriteCurrent records login as the current login of the host.
func WriteCurrent(dir, host, login string) error {
	p := CurrentFile(dir, host)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, []byte(login+"\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

// safe keeps a host or login usable as one path element.
func safe(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '.', r == '_':
			return r
		}
		return '_'
	}, s)
}
