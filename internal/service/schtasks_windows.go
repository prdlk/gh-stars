package service

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/prdlk/gh-stars/internal/apperr"
)

// schtasks manages a per-user Task Scheduler task. The task is not resident, so
// there is no scheduler loop on Windows.
type schtasks struct{}

func newBackend() (backend, error) { return schtasks{}, nil }

func (schtasks) manager() string  { return "schtasks" }
func (schtasks) unitPath() string { return `\` + Name }

func runSchtasks(args ...string) ([]byte, error) {
	cmd := exec.Command("schtasks.exe", args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if d := strings.TrimSpace(decodeWindowsText(stderr.Bytes())); d != "" {
			return out, fmt.Errorf("schtasks %s: %s", args[0], d)
		}
		return out, fmt.Errorf("schtasks %s: %w", args[0], err)
	}
	return out, nil
}

func (schtasks) installed() bool {
	_, err := runSchtasks("/Query", "/TN", Name)
	return err == nil
}

func (s schtasks) status() string {
	xml, err := runSchtasks("/Query", "/TN", Name, "/XML")
	if err != nil {
		return StateNotInstalled
	}
	if !taskEnabled(decodeWindowsText(xml)) {
		return StateStopped
	}
	if out, err := runSchtasks("/Query", "/TN", Name, "/FO", "CSV", "/V"); err == nil {
		if q := parseTaskCSV(decodeWindowsText(out), time.Local); q.status == "Could not start" {
			return StateFailed
		}
	}
	return StateRunning
}

func (schtasks) install(sp *spec) error {
	_, err := runSchtasks(schtasksCreateArgs(sp.exe, sp.interval, sp.classify)...)
	return err
}

func (schtasks) uninstall() error {
	_, err := runSchtasks("/Delete", "/TN", Name, "/F")
	return err
}

func (schtasks) start() error {
	if _, err := runSchtasks("/Change", "/TN", Name, "/ENABLE"); err != nil {
		return err
	}
	_, err := runSchtasks("/Run", "/TN", Name)
	return err
}

func (schtasks) stop() error {
	_, _ = runSchtasks("/End", "/TN", Name) // fails when the task is not running
	_, err := runSchtasks("/Change", "/TN", Name, "/DISABLE")
	return err
}

func (schtasks) describe(info *Info, st *stateFile) {
	out, err := runSchtasks("/Query", "/TN", Name, "/FO", "CSV", "/V")
	if err != nil {
		return
	}
	q := parseTaskCSV(decodeWindowsText(out), time.Local)
	if q.nextRun != nil {
		info.NextRunAt = q.nextRun
	}
	if info.LastRun == nil {
		info.LastRun = q.lastRun
	}
}

func (schtasks) afterInstall(sp *spec, warn func(string)) {
	var set []string
	for _, k := range passVars {
		if os.Getenv(k) != "" {
			set = append(set, k)
		}
	}
	if len(set) > 0 {
		warn(fmt.Sprintf("The task runs with your user environment; %s set only in this shell will not reach it.", strings.Join(set, ", ")))
	}
}

// RunScheduler is not used on Windows: Task Scheduler starts each sync itself.
func RunScheduler(ctx context.Context, dir string, interval time.Duration, classify string) error {
	return apperr.New(apperr.Unsupported, "The resident scheduler does not run on Windows; Task Scheduler starts each sync.").
		WithHint("Run: gh stars sync --service")
}
