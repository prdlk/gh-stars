package service

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"

	"github.com/prdlk/gh-stars/internal/clock"
	"github.com/prdlk/gh-stars/internal/paths"
)

// stateFile is <dir>/service.json.
type stateFile struct {
	Interval    string   `json:"interval"`
	Classify    string   `json:"classify,omitempty"`
	InstalledAt string   `json:"installed_at,omitempty"`
	NextRunAt   *string  `json:"next_run_at"`
	LastRun     *LastRun `json:"last_run"`
	PID         int      `json:"pid,omitempty"`
}

func loadState(dir string) (*stateFile, error) {
	b, err := os.ReadFile(paths.ServiceState(dir))
	if err != nil {
		return nil, err
	}
	st := &stateFile{}
	if err := json.Unmarshal(b, st); err != nil {
		return nil, err
	}
	return st, nil
}

// saveState writes service.json through a temporary file and a rename.
func saveState(dir string, st *stateFile) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	b, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	p := paths.ServiceState(dir)
	tmp, err := os.CreateTemp(dir, ".service.json.*")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), p); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}

// writeInstallState records a new installation and keeps the last run, so that
// the next run is the last start plus the new interval.
func writeInstallState(dir string, interval time.Duration, classify string, now time.Time) error {
	st, err := loadState(dir)
	if err != nil {
		st = &stateFile{}
	}
	st.Interval = interval.String()
	st.Classify = classify
	st.InstalledAt = clock.Stamp(now)
	st.PID = 0
	st.NextRunAt = nil
	if st.LastRun != nil {
		if t, err := time.Parse(time.RFC3339, st.LastRun.StartedAt); err == nil {
			st.NextRunAt = new(clock.Stamp(t.Add(interval)))
		}
	}
	return saveState(dir, st)
}

// maxLogSize is the size at which service.log rotates to service.log.1.
const maxLogSize = 1 << 20

// appendLog appends one line to <dir>/logs/service.log, rotating first when the
// line would take the file past maxLogSize.
func appendLog(dir, line string) error {
	ld := paths.LogDir(dir)
	if err := os.MkdirAll(ld, 0o700); err != nil {
		return err
	}
	p := filepath.Join(ld, "service.log")
	if fi, err := os.Stat(p); err == nil && fi.Size() > 0 && fi.Size()+int64(len(line))+1 > maxLogSize {
		if err := os.Rename(p, p+".1"); err != nil {
			return err
		}
	}
	f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(line + "\n"); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}
