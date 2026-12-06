//go:build linux || darwin

package service

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	ksvc "github.com/kardianos/service"

	"github.com/prdlk/gh-stars/internal/apperr"
	"github.com/prdlk/gh-stars/internal/clock"
	"github.com/prdlk/gh-stars/internal/paths"
)

type kbackend struct {
	path string // unit file or plist
}

func newBackend() (backend, error) {
	sys := ksvc.ChosenSystem()
	if sys == nil {
		return nil, unsupported("No service manager was detected on this system.")
	}
	if runtime.GOOS == "linux" && sys.String() != "linux-systemd" {
		return nil, unsupported("The background service needs a systemd user manager; this system uses %s.", sys.String())
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, apperr.Wrap(apperr.Service, err)
	}
	if runtime.GOOS == "darwin" {
		return &kbackend{path: filepath.Join(home, "Library", "LaunchAgents", Name+".plist")}, nil
	}
	return &kbackend{path: filepath.Join(home, ".config", "systemd", "user", Name+".service")}, nil
}

func (k *kbackend) manager() string {
	if runtime.GOOS == "darwin" {
		return "launchd"
	}
	return "systemd-user"
}

func (k *kbackend) unitPath() string { return k.path }

func (k *kbackend) installed() bool {
	_, err := os.Stat(k.path)
	return err == nil
}

// noop is the kardianos Interface for control calls, which never run the program.
type noop struct{}

func (noop) Start(ksvc.Service) error { return nil }
func (noop) Stop(ksvc.Service) error  { return nil }

func baseConfig() *ksvc.Config {
	return &ksvc.Config{
		Name:        Name,
		DisplayName: displayName,
		Description: description,
		Option: ksvc.KeyValue{
			"UserService": true,
			"RunAtLoad":   true,
			"KeepAlive":   true,
			"Restart":     "on-failure",
		},
	}
}

func (k *kbackend) svc(cfg *ksvc.Config) (ksvc.Service, error) {
	if cfg == nil {
		cfg = baseConfig()
	}
	return ksvc.New(noop{}, cfg)
}

func (k *kbackend) status() string {
	if !k.installed() {
		return StateNotInstalled
	}
	s, err := k.svc(nil)
	if err != nil {
		return StateFailed
	}
	st, err := s.Status()
	switch {
	case errors.Is(err, ksvc.ErrNotInstalled):
		return StateNotInstalled
	case err != nil:
		return StateFailed
	case st == ksvc.StatusRunning:
		return StateRunning
	case st == ksvc.StatusStopped:
		return StateStopped
	}
	return StateFailed
}

func (k *kbackend) install(sp *spec) error {
	cfg := baseConfig()
	cfg.Executable = sp.exe
	cfg.Arguments = sp.args
	cfg.EnvVars = sp.env
	logDir := paths.LogDir(sp.dir)
	cfg.Option["LogDirectory"] = logDir
	var text, key string
	if runtime.GOOS == "darwin" {
		text, key = renderPlist(sp.exe, sp.args, sp.env, logDir), "LaunchdConfig"
	} else {
		text, key = renderSystemdUnit(sp.exe, sp.args, sp.env), "SystemdScript"
	}
	if strings.Contains(text, "{{") {
		return fmt.Errorf("a path or variable contains %q, which the service template cannot hold", "{{")
	}
	cfg.Option[key] = text
	s, err := k.svc(cfg)
	if err != nil {
		return err
	}
	return s.Install()
}

func (k *kbackend) uninstall() error {
	s, err := k.svc(nil)
	if err != nil {
		return err
	}
	uerr := s.Uninstall()
	if !k.installed() {
		return nil
	}
	// kardianos stops at the first failing systemctl call; remove the file anyway.
	if err := os.Remove(k.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		if uerr != nil {
			return uerr
		}
		return err
	}
	if runtime.GOOS == "linux" {
		_ = exec.Command("systemctl", "--user", "daemon-reload").Run()
	}
	return nil
}

func (k *kbackend) start() error {
	s, err := k.svc(nil)
	if err != nil {
		return err
	}
	return s.Start()
}

func (k *kbackend) stop() error {
	s, err := k.svc(nil)
	if err != nil {
		return err
	}
	return s.Stop()
}

func (k *kbackend) describe(info *Info, _ *stateFile) {
	if runtime.GOOS == "linux" {
		info.Linger = linger()
	}
}

func (k *kbackend) afterInstall(_ *spec, warn func(string)) {
	if runtime.GOOS != "linux" {
		return
	}
	if l := linger(); l != nil && !*l {
		u := currentUser()
		warn(fmt.Sprintf("Lingering is off for %s: the service runs only while you are logged in and catches up at the next login. To run it after logout: loginctl enable-linger %s", u, u))
	}
}

func currentUser() string {
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return os.Getenv("USER")
}

// linger reads the systemd-logind Linger flag of the current user; it never changes it.
func linger() *bool {
	out, err := exec.Command("loginctl", "show-user", currentUser(), "-p", "Linger").Output()
	if err != nil {
		return nil
	}
	v, ok := strings.CutPrefix(strings.TrimSpace(string(out)), "Linger=")
	if !ok {
		return nil
	}
	return new(v == "yes")
}

// program runs the scheduler under kardianos's Run.
type program struct {
	parent context.Context
	sched  *scheduler
	cancel context.CancelFunc
	done   chan struct{}
	err    error
}

func (p *program) Start(ksvc.Service) error {
	ctx, cancel := context.WithCancel(p.parent)
	p.cancel = cancel
	go func() {
		defer close(p.done)
		p.err = p.sched.loop(ctx)
	}()
	return nil
}

func (p *program) Stop(ksvc.Service) error {
	if p.cancel != nil {
		p.cancel()
	}
	<-p.done
	return nil
}

// wait returns on SIGTERM or SIGINT, when ctx ends, or when the loop exits on its own.
func (p *program) wait() {
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, os.Interrupt)
	defer signal.Stop(sig)
	select {
	case <-sig:
	case <-p.parent.Done():
	case <-p.done:
	}
}

// RunScheduler is the resident process body (`gh stars sync --service=run`).
func RunScheduler(ctx context.Context, dir string, interval time.Duration, classify string) error {
	if _, err := newBackend(); err != nil {
		return err
	}
	if interval <= 0 {
		return apperr.New(apperr.Usage, "--time %s: the interval must be positive.", interval)
	}
	if classify == "" {
		classify = "regex"
	}
	exe, err := executable()
	if err != nil {
		return apperr.Wrap(apperr.Service, err)
	}
	var echo io.Writer
	if runtime.GOOS == "linux" {
		echo = os.Stdout // the journal; launchd's stdout file would never rotate
	}
	p := &program{
		parent: ctx,
		done:   make(chan struct{}),
		sched: &scheduler{
			dir: dir, interval: interval, clock: clock.Real{},
			run: execRunner(exe, classify), pid: os.Getpid(), echo: echo,
		},
	}
	cfg := baseConfig()
	cfg.Option["RunWait"] = p.wait
	s, err := ksvc.New(p, cfg)
	if err != nil {
		return apperr.Wrap(apperr.Service, err)
	}
	if err := s.Run(); err != nil {
		return apperr.Wrap(apperr.Service, err)
	}
	if p.err != nil {
		return apperr.Wrap(apperr.Service, p.err)
	}
	return nil
}
