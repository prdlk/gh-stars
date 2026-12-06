// Package service installs and runs the background sync service (PLAN.md section 9):
// a resident kardianos/service user service on Linux (systemd) and macOS (launchd),
// and a per-user Task Scheduler task on Windows.
package service

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/prdlk/gh-stars/internal/apperr"
	"github.com/prdlk/gh-stars/internal/clock"
	"github.com/prdlk/gh-stars/internal/paths"
)

// Name is the service, unit and task name.
const Name = "gh-stars-sync"

const (
	displayName = "gh-stars sync"
	description = "Syncs GitHub stars into the local gh-stars database"
)

// Service states reported in Info.State.
const (
	StateRunning      = "running"
	StateStopped      = "stopped"
	StateFailed       = "failed"
	StateNotInstalled = "not_installed"
	StateUnsupported  = "unsupported"
)

// LastRun is the result of the last scheduled sync.
type LastRun struct {
	StartedAt  string  `json:"started_at"`
	FinishedAt *string `json:"finished_at"`
	Status     string  `json:"status"` // ok|partial|failed
	ErrorCode  *string `json:"error_code"`
	ExitCode   int     `json:"exit_code"`
}

// Info describes the installed service.
type Info struct {
	State     string   `json:"state"`              // running|stopped|failed|not_installed|unsupported
	Manager   string   `json:"manager,omitempty"`  // systemd-user|launchd|schtasks
	Interval  string   `json:"interval,omitempty"` // time.Duration.String()
	UnitPath  string   `json:"unit_path,omitempty"`
	LogPath   string   `json:"log_path,omitempty"`
	Linger    *bool    `json:"linger,omitempty"` // Linux only
	NextRunAt *string  `json:"next_run_at"`
	LastRun   *LastRun `json:"last_run"`
}

// InstallOptions configures Install.
type InstallOptions struct {
	Dir      string        // data root
	Host     string        // GitHub host for the credential check
	Interval time.Duration // validated by the caller: >= 30m
	Classify string        // none|regex|auto|claude|codex|opencode
	Warn     func(string)  // stderr warnings; may be nil
}

// spec is everything a backend needs to install the service.
type spec struct {
	dir      string
	exe      string
	args     []string          // unit arguments (Linux and macOS)
	env      map[string]string // unit environment (Linux and macOS)
	interval time.Duration
	classify string
}

// backend is one platform's service manager.
type backend interface {
	manager() string
	unitPath() string
	installed() bool
	status() string
	install(sp *spec) error
	uninstall() error
	start() error
	stop() error
	// describe adds platform details to an installed service's Info.
	describe(info *Info, st *stateFile)
	// afterInstall reports platform warnings.
	afterInstall(sp *spec, warn func(string))
}

// Describe reports the service. It never fails and uses no network.
func Describe(dir string) *Info {
	b, err := newBackend()
	if err != nil {
		return &Info{State: StateUnsupported}
	}
	return describe(b, dir)
}

func describe(b backend, dir string) *Info {
	info := &Info{Manager: b.manager(), LogPath: logPath(dir)}
	info.State = b.status()
	if info.State == StateNotInstalled {
		return info
	}
	info.UnitPath = b.unitPath()
	st, err := loadState(dir)
	if err != nil {
		st = &stateFile{}
	}
	info.Interval = st.Interval
	info.NextRunAt = st.NextRunAt
	info.LastRun = st.LastRun
	b.describe(info, st)
	return info
}

// Install checks credentials, replaces an existing service, installs and starts it.
func Install(o InstallOptions) (*Info, error) {
	b, err := newBackend()
	if err != nil {
		return Describe(o.Dir), err
	}
	if o.Interval <= 0 {
		return nil, apperr.New(apperr.Usage, "--time %s: the interval must be positive.", o.Interval)
	}
	if o.Classify == "" {
		o.Classify = "regex"
	}
	warn := o.Warn
	if warn == nil {
		warn = func(string) {}
	}
	exe, err := executable()
	if err != nil {
		return nil, apperr.Wrap(apperr.Service, fmt.Errorf("resolving the gh-stars executable: %w", err))
	}
	ghPath, err := ghExecutable()
	if err != nil {
		return nil, err
	}
	if err := checkCredentials(ghPath, o.Host); err != nil {
		return nil, err
	}
	engines, err := engineDirs(o.Classify, warn)
	if err != nil {
		return nil, err
	}
	sp := &spec{
		dir:      o.Dir,
		exe:      exe,
		args:     unitArgs(o.Interval, o.Classify),
		env:      buildEnv(os.Getenv, ghPath, engines),
		interval: o.Interval,
		classify: o.Classify,
	}
	if err := os.MkdirAll(paths.LogDir(o.Dir), 0o700); err != nil {
		return nil, apperr.Wrap(apperr.Service, err)
	}
	if b.installed() {
		_ = b.stop()
		if err := b.uninstall(); err != nil {
			return nil, serviceErr("removing the installed service", err)
		}
	}
	if err := writeInstallState(o.Dir, o.Interval, o.Classify, clock.Real{}.Now()); err != nil {
		return nil, apperr.Wrap(apperr.Service, fmt.Errorf("writing %s: %w", paths.ServiceState(o.Dir), err))
	}
	if err := b.install(sp); err != nil {
		return nil, serviceErr("installing the service", err)
	}
	if err := b.start(); err != nil {
		return nil, serviceErr("starting the service", err)
	}
	b.afterInstall(sp, warn)
	return describe(b, o.Dir), nil
}

// Start starts the installed service.
func Start(dir string) (*Info, error) {
	return control(dir, "starting", func(b backend) error { return b.start() })
}

// Stop stops the installed service.
func Stop(dir string) (*Info, error) {
	return control(dir, "stopping", func(b backend) error { return b.stop() })
}

func control(dir, verb string, f func(backend) error) (*Info, error) {
	b, err := newBackend()
	if err != nil {
		return Describe(dir), err
	}
	if !b.installed() {
		return describe(b, dir), notInstalled()
	}
	if err := f(b); err != nil {
		return nil, serviceErr(verb+" the service", err)
	}
	return describe(b, dir), nil
}

// Uninstall stops and removes the service and deletes service.json. Logs and databases stay.
func Uninstall(dir string) (*Info, error) {
	b, err := newBackend()
	if err != nil {
		return Describe(dir), err
	}
	if b.installed() {
		_ = b.stop()
		if err := b.uninstall(); err != nil {
			return nil, serviceErr("removing the service", err)
		}
	}
	if err := os.Remove(paths.ServiceState(dir)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, apperr.Wrap(apperr.Service, err)
	}
	return describe(b, dir), nil
}

func unitArgs(interval time.Duration, classify string) []string {
	return []string{"sync", "--service=run", "--time=" + interval.String(), "--classify=" + classify}
}

func logPath(dir string) string { return filepath.Join(paths.LogDir(dir), "service.log") }

func serviceErr(action string, err error) *apperr.Error {
	return apperr.Wrap(apperr.Service, fmt.Errorf("%s: %w", action, err))
}

func notInstalled() *apperr.Error {
	return apperr.New(apperr.Service, "The service is not installed.").WithHint("Run: gh stars sync --service")
}

func unsupported(format string, args ...any) *apperr.Error {
	return apperr.New(apperr.Unsupported, format, args...)
}
