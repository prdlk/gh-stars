package service

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/prdlk/gh-stars/internal/clock"
)

const (
	tickInterval = time.Minute      // the wall clock is compared this often
	retryDelay   = 15 * time.Minute // after a network or rate-limit failure
	maxRetries   = 3
	exitRateLim  = 5 // apperr.Exit(apperr.RateLimited)
	exitNetwork  = 9 // apperr.Exit(apperr.Network)
	maxChildOut  = 1 << 20
	maxChildErr  = 4 << 10
)

// childResult is the outcome of one child sync.
type childResult struct {
	exit   int // -1 when the process did not start or was killed
	stdout []byte
	stderr []byte
	err    error
}

// runner runs one child sync.
type runner func(ctx context.Context) childResult

// scheduler is the resident loop of RunScheduler.
type scheduler struct {
	dir      string
	interval time.Duration
	clock    clock.Clock
	run      runner
	pid      int
	echo     io.Writer // also receives each log line (the journal on systemd); may be nil
}

// now strips the monotonic reading so that comparisons use the wall clock: the
// monotonic clock stops while the machine sleeps.
func (s *scheduler) now() time.Time { return s.clock.Now().Round(0) }

// firstRun decides when the first run is due after the scheduler starts.
func firstRun(st *stateFile, interval time.Duration, now time.Time) time.Time {
	if st.NextRunAt != nil {
		if t, err := time.Parse(time.RFC3339, *st.NextRunAt); err == nil {
			return t
		}
	}
	if st.LastRun != nil {
		if t, err := time.Parse(time.RFC3339, st.LastRun.StartedAt); err == nil {
			return t.Add(interval)
		}
	}
	return now
}

// nextRun decides the next run after a child exited. retries counts the retries
// already made for the current failure streak.
func nextRun(start, finish time.Time, exit, retries int, interval time.Duration) (time.Time, int) {
	if (exit == exitNetwork || exit == exitRateLim) && retries < maxRetries {
		return finish.Add(retryDelay), retries + 1
	}
	return start.Add(interval), 0
}

func (s *scheduler) loop(ctx context.Context) error {
	st, err := loadState(s.dir)
	if err != nil {
		st = &stateFile{}
	}
	st.Interval = s.interval.String()
	st.PID = s.pid
	next := firstRun(st, s.interval, s.now())
	retries := 0
	if err := s.save(st, next); err != nil {
		return err
	}
	for {
		now := s.now()
		if now.Before(next) {
			wait := next.Sub(now)
			if wait > tickInterval {
				wait = tickInterval
			}
			if err := s.clock.Sleep(ctx, wait); err != nil {
				return nil
			}
			continue
		}
		if ctx.Err() != nil {
			return nil
		}
		start := now
		res := s.run(ctx)
		finish := s.now()
		st.LastRun = lastRunFrom(start, finish, res)
		if err := appendLog(s.dir, logLine(finish, res)); err != nil {
			fmt.Fprintf(os.Stderr, "gh-stars: writing the service log: %v\n", err)
		}
		if s.echo != nil {
			fmt.Fprintln(s.echo, logLine(finish, res))
		}
		next, retries = nextRun(start, finish, res.exit, retries, s.interval)
		if err := s.save(st, next); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return nil
		}
	}
}

func (s *scheduler) save(st *stateFile, next time.Time) error {
	st.NextRunAt = new(clock.Stamp(next))
	return saveState(s.dir, st)
}

// lastRunFrom turns a child result into the service.json record.
func lastRunFrom(start, finish time.Time, res childResult) *LastRun {
	lr := &LastRun{StartedAt: clock.Stamp(start), FinishedAt: new(clock.Stamp(finish)), ExitCode: res.exit, Status: "failed"}
	var sum struct {
		Status string `json:"status"`
	}
	if json.Unmarshal(bytes.TrimSpace(res.stdout), &sum) == nil {
		switch sum.Status {
		case "ok", "partial", "failed":
			lr.Status = sum.Status
		}
	}
	if code := stderrCode(res.stderr); code != "" {
		lr.ErrorCode = &code
	} else if res.exit < 0 {
		lr.ErrorCode = new("internal")
	} else {
		lr.ErrorCode = codeForExit(res.exit)
	}
	return lr
}

// stderrCode reads error.code from the last JSON error object on stderr.
func stderrCode(stderr []byte) string {
	lines := strings.Split(strings.TrimSpace(string(stderr)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		var e struct {
			Error *struct {
				Code string `json:"code"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(strings.TrimSpace(lines[i])), &e) == nil && e.Error != nil && e.Error.Code != "" {
			return e.Error.Code
		}
	}
	return ""
}

// codeForExit maps an exit status back to an error code (PLAN.md section 7).
// Where two codes share a status, the first one is used.
func codeForExit(exit int) *string {
	var c string
	switch exit {
	case 0:
		return nil
	case 2:
		c = "usage"
	case 3:
		c = "not_synced"
	case 4:
		c = "auth"
	case 5:
		c = "rate_limited"
	case 6:
		c = "engine_failed"
	case 7:
		c = "not_found"
	case 8:
		c = "busy"
	case 9:
		c = "network"
	case 10:
		c = "service"
	case 130:
		c = "interrupted"
	default:
		c = "internal"
	}
	return &c
}

// statusForExit is the run status implied by an exit status alone.
func statusForExit(exit int) string {
	switch exit {
	case 0:
		return "ok"
	case exitRateLim:
		return "partial"
	}
	return "failed"
}

// logLine is one service.log line: time, exit code, and the child's JSON summary
// (or its error object, or the start failure).
func logLine(t time.Time, res childResult) string {
	detail := oneLine(res.stdout)
	if detail == "" {
		detail = oneLine(res.stderr)
		if i := strings.LastIndex(detail, "{\"schema_version\""); i > 0 {
			detail = detail[i:]
		}
	}
	if detail == "" && res.err != nil {
		detail = res.err.Error()
	}
	return fmt.Sprintf("%s exit=%d %s", clock.Stamp(t), res.exit, detail)
}

func oneLine(b []byte) string {
	return strings.Join(strings.Fields(string(b)), " ")
}

// capBuffer keeps at most max bytes: the head, or with tail the last bytes.
type capBuffer struct {
	buf  []byte
	max  int
	tail bool
}

func (c *capBuffer) Write(p []byte) (int, error) {
	n := len(p)
	if c.tail {
		c.buf = append(c.buf, p...)
		if len(c.buf) > c.max {
			c.buf = append(c.buf[:0], c.buf[len(c.buf)-c.max:]...)
		}
		return n, nil
	}
	if room := c.max - len(c.buf); room > 0 {
		if len(p) > room {
			p = p[:room]
		}
		c.buf = append(c.buf, p...)
	}
	return n, nil
}

// execRunner starts `<exe> sync --trigger=service --classify=<mode> --json`.
// A stop interrupts the child so that it finishes its transaction, and kills it 30 s later.
func execRunner(exe, classify string) runner {
	return func(ctx context.Context) childResult {
		cmd := exec.CommandContext(ctx, exe, "sync", "--trigger=service", "--classify="+classify, "--json")
		cmd.Cancel = func() error { return cmd.Process.Signal(os.Interrupt) }
		cmd.WaitDelay = 30 * time.Second
		out := &capBuffer{max: maxChildOut}
		errb := &capBuffer{max: maxChildErr, tail: true}
		cmd.Stdout, cmd.Stderr = out, errb
		err := cmd.Run()
		exit := -1
		if cmd.ProcessState != nil {
			exit = cmd.ProcessState.ExitCode()
		}
		return childResult{exit: exit, stdout: out.buf, stderr: errb.buf, err: err}
	}
}
