package service

import (
	"context"
	"flag"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prdlk/gh-stars/internal/clock"
	"github.com/prdlk/gh-stars/internal/paths"
)

var update = flag.Bool("update", false, "rewrite golden files")

func golden(t *testing.T, name, got string) {
	t.Helper()
	p := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("%v (run with -update)", err)
	}
	if got != string(want) {
		t.Errorf("%s differs from golden:\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

var tokenPattern = regexp.MustCompile(`gh[pousr]_`)

// testEnv is built the way Install builds it, from a shell that holds tokens.
func testEnv(t *testing.T) map[string]string {
	if runtime.GOOS == "windows" {
		t.Skip("the unit environment exists only on Linux and macOS")
	}
	shell := map[string]string{
		"GH_TOKEN":        "ghp_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		"GITHUB_TOKEN":    "gho_bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb",
		"GH_STARS_DIR":    "/home/u/my stars",
		"XDG_CONFIG_HOME": "/home/u/.config",
		"HOME":            "/home/u",
	}
	return buildEnv(func(k string) string { return shell[k] }, "/usr/bin/gh", []string{"/home/u/.local/bin", "/usr/bin"})
}

const testExe = "/home/u/.local/share/gh/extensions/gh-stars/gh-stars"

func TestBuildEnv(t *testing.T) {
	env := testEnv(t)
	want := []string{"GH_PATH", "GH_STARS_DIR", "PATH", "XDG_CONFIG_HOME"}
	if got := sortedKeys(env); !slices.Equal(got, want) {
		t.Fatalf("keys = %v, want %v", got, want)
	}
	if got, want := env["PATH"], "/usr/bin:/home/u/.local/bin:/usr/local/bin:/bin"; got != want {
		t.Errorf("PATH = %q, want %q", got, want)
	}
	for k, v := range env {
		if tokenPattern.MatchString(v) {
			t.Errorf("%s carries a token", k)
		}
	}
}

func TestSystemdUnit(t *testing.T) {
	unit := renderSystemdUnit(testExe, unitArgs(12*time.Hour, "claude"), testEnv(t))
	golden(t, "gh-stars-sync.service", unit)
	for _, s := range []string{"WantedBy=default.target\n", "Restart=on-failure\n", "RestartSec=300\n",
		`ExecStart=` + testExe + ` "sync" "--service=run" "--time=12h0m0s" "--classify=claude"`,
		`Environment="GH_STARS_DIR=/home/u/my stars"`} {
		if !strings.Contains(unit, s) {
			t.Errorf("unit lacks %q", s)
		}
	}
	if tokenPattern.MatchString(unit) {
		t.Error("unit contains a token")
	}
	if strings.Contains(unit, "multi-user.target") || strings.Contains(unit, "{{") {
		t.Error("unit has a system target or a template action")
	}
}

func TestSystemdEscaping(t *testing.T) {
	unit := renderSystemdUnit("/opt/my tools/gh-stars", []string{`a"b`, "50%", "$HOME"}, map[string]string{"X": `c:\d`})
	for _, s := range []string{
		`ConditionFileIsExecutable=/opt/my\x20tools/gh-stars`,
		`ExecStart=/opt/my\x20tools/gh-stars "a\"b" "50%%" "$$HOME"`,
		`Environment="X=c:\\d"`,
	} {
		if !strings.Contains(unit, s) {
			t.Errorf("unit lacks %q:\n%s", s, unit)
		}
	}
}

func TestPlist(t *testing.T) {
	plist := renderPlist("/Users/u/.local/share/gh/extensions/gh-stars/gh-stars", unitArgs(12*time.Hour, "regex"),
		map[string]string{"GH_PATH": "/opt/homebrew/bin/gh", "PATH": "/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin", "GH_STARS_DIR": "/Users/u/a&b"},
		"/Users/u/Library/Application Support/gh-stars/logs")
	golden(t, "gh-stars-sync.plist", plist)
	if !strings.Contains(plist, "<string>/Users/u/a&amp;b</string>") {
		t.Error("plist value is not XML-escaped")
	}
	if tokenPattern.MatchString(plist) {
		t.Error("plist contains a token")
	}
}

func TestSchtasksArgs(t *testing.T) {
	exe := `C:\Users\u\AppData\Local\GitHub CLI\extensions\gh-stars\gh-stars.exe`
	tr := `conhost.exe --headless "` + exe + `" sync --trigger=service --classify=regex --json`
	for _, c := range []struct {
		d      time.Duration
		sc, mo string
	}{
		{30 * time.Minute, "MINUTE", "30"},
		{12 * time.Hour, "MINUTE", "720"},
		{48 * time.Hour, "DAILY", "2"},
		{24 * time.Hour, "DAILY", "1"},
		{36 * time.Hour, "DAILY", "1"},
	} {
		got := schtasksCreateArgs(exe, c.d, "regex")
		want := []string{"/Create", "/F", "/TN", "gh-stars-sync", "/SC", c.sc, "/MO", c.mo, "/TR", tr}
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %q, want %q", c.d, got, want)
		}
	}
}

func TestTaskQuery(t *testing.T) {
	csvOut := "\r\n\"HostName\",\"TaskName\",\"Next Run Time\",\"Status\",\"Last Run Time\",\"Last Result\"\r\n" +
		"\"PC\",\"\\gh-stars-sync\",\"12/6/2026 10:00:00 AM\",\"Ready\",\"12/5/2026 10:00:00 PM\",\"5\"\r\n"
	q := parseTaskCSV(csvOut, time.UTC)
	if q.status != "Ready" || q.nextRun == nil || *q.nextRun != "2026-12-06T10:00:00Z" {
		t.Fatalf("status %q next %v", q.status, q.nextRun)
	}
	lr := q.lastRun
	if lr == nil || lr.StartedAt != "2026-12-05T22:00:00Z" || lr.Status != "partial" || lr.ErrorCode == nil || *lr.ErrorCode != "rate_limited" {
		t.Fatalf("last run %+v", lr)
	}
	never := strings.Replace(csvOut, `"5"`, `"267011"`, 1)
	if parseTaskCSV(never, time.UTC).lastRun != nil {
		t.Error("a task that never ran has a last run")
	}
	if !taskEnabled("<Task><Triggers><Enabled>false</Enabled></Triggers><Settings><Priority>7</Priority></Settings></Task>") {
		t.Error("a disabled trigger made the task disabled")
	}
	if taskEnabled("<Task><Settings>\n<Enabled>false</Enabled>\n</Settings></Task>") {
		t.Error("a disabled task reads as enabled")
	}
	utf16le := []byte{0xFF, 0xFE, '<', 0, 'a', 0, '>', 0}
	if got := decodeWindowsText(utf16le); got != "<a>" {
		t.Errorf("UTF-16 decode = %q", got)
	}
}

type fakeClock struct{ t time.Time }

func (c *fakeClock) Now() time.Time { return c.t }
func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.t = c.t.Add(d)
	return nil
}

var t0 = time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

// runScheduler runs the loop with a runner that takes 2 minutes and exits with
// the given codes in turn, then stops. It returns the start times.
func runScheduler(t *testing.T, dir string, interval time.Duration, exits []int) []time.Time {
	t.Helper()
	clk := &fakeClock{t: t0}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var starts []time.Time
	s := &scheduler{dir: dir, interval: interval, clock: clk, pid: 4242, run: func(context.Context) childResult {
		starts = append(starts, clk.t)
		i := len(starts) - 1
		clk.t = clk.t.Add(2 * time.Minute)
		if i == len(exits)-1 {
			cancel()
		}
		status := "ok"
		if exits[i] != 0 {
			status = "partial"
		}
		return childResult{exit: exits[i], stdout: []byte(`{"schema_version":1,"status":"` + status + `"}` + "\n")}
	}}
	if err := s.loop(ctx); err != nil {
		t.Fatal(err)
	}
	if len(starts) != len(exits) {
		t.Fatalf("ran %d times, want %d", len(starts), len(exits))
	}
	return starts
}

func offsets(starts []time.Time) []time.Duration {
	out := make([]time.Duration, len(starts))
	for i, s := range starts {
		out[i] = s.Sub(t0)
	}
	return out
}

func TestSchedulerFirstRun(t *testing.T) {
	for _, c := range []struct {
		name  string
		state *stateFile
		want  time.Duration
	}{
		{"never run", nil, 0},
		{"overdue", &stateFile{LastRun: &LastRun{StartedAt: clock.Stamp(t0.Add(-13 * time.Hour))}}, 0},
		{"due later", &stateFile{LastRun: &LastRun{StartedAt: clock.Stamp(t0.Add(-time.Hour))}}, 11 * time.Hour},
		{"stored next run", &stateFile{NextRunAt: new(clock.Stamp(t0.Add(15 * time.Minute)))}, 15 * time.Minute},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if c.state != nil {
				if err := saveState(dir, c.state); err != nil {
					t.Fatal(err)
				}
			}
			got := offsets(runScheduler(t, dir, 12*time.Hour, []int{0}))
			if got[0] != c.want {
				t.Errorf("first run at +%s, want +%s", got[0], c.want)
			}
		})
	}
}

func TestSchedulerBackoff(t *testing.T) {
	dir := t.TempDir()
	got := offsets(runScheduler(t, dir, 12*time.Hour, []int{exitNetwork, exitRateLim, exitNetwork, exitNetwork, 0, 0}))
	want := []time.Duration{0, 17 * time.Minute, 34 * time.Minute, 51 * time.Minute,
		51*time.Minute + 12*time.Hour, 51*time.Minute + 24*time.Hour}
	if !slices.Equal(got, want) {
		t.Fatalf("starts %v, want %v", got, want)
	}
	st, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	last := t0.Add(want[5])
	if st.PID != 4242 || st.Interval != "12h0m0s" || st.LastRun == nil || st.LastRun.StartedAt != clock.Stamp(last) ||
		st.LastRun.Status != "ok" || st.LastRun.ErrorCode != nil || *st.NextRunAt != clock.Stamp(last.Add(12*time.Hour)) {
		t.Errorf("state %+v last %+v", st, st.LastRun)
	}
	b, err := os.ReadFile(logPath(dir))
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) != 6 || lines[0] != `2026-12-05T10:02:00Z exit=9 {"schema_version":1,"status":"partial"}` {
		t.Errorf("log:\n%s", b)
	}
}

func TestLastRunFrom(t *testing.T) {
	res := childResult{exit: 4, stderr: []byte("list 100/200\n{\"schema_version\":1,\"error\":{\"code\":\"auth\",\"message\":\"x\"}}\n")}
	lr := lastRunFrom(t0, t0.Add(time.Minute), res)
	if lr.Status != "failed" || lr.ErrorCode == nil || *lr.ErrorCode != "auth" || lr.ExitCode != 4 || *lr.FinishedAt != "2026-12-05T10:01:00Z" {
		t.Errorf("%+v", lr)
	}
	if got := logLine(t0, res); got != `2026-12-05T10:00:00Z exit=4 {"schema_version":1,"error":{"code":"auth","message":"x"}}` {
		t.Errorf("log line %q", got)
	}
}

func TestAppendLogRotates(t *testing.T) {
	dir := t.TempDir()
	p := logPath(dir)
	if err := appendLog(dir, "first"); err != nil {
		t.Fatal(err)
	}
	if err := appendLog(dir, "second"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "first\nsecond\n" {
		t.Fatalf("log %q", b)
	}
	big := strings.Repeat("x", maxLogSize-10) + "\n"
	if err := os.WriteFile(p, []byte(big), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := appendLog(dir, "short"); err != nil { // 1 MiB - 4 bytes: still fits
		t.Fatal(err)
	}
	if err := appendLog(dir, "next line"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "next line\n" {
		t.Errorf("after rotation the log holds %d bytes", len(b))
	}
	if b, _ := os.ReadFile(p + ".1"); string(b) != big+"short\n" {
		t.Errorf("rotated log holds %d bytes", len(b))
	}
}

func TestInstallStateKeepsLastRun(t *testing.T) {
	dir := t.TempDir()
	if err := saveState(dir, &stateFile{Interval: "12h0m0s", PID: 7, NextRunAt: new("2026-01-01T00:00:00Z"),
		LastRun: &LastRun{StartedAt: clock.Stamp(t0), Status: "ok"}}); err != nil {
		t.Fatal(err)
	}
	if err := writeInstallState(dir, time.Hour, "auto", t0.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	st, err := loadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if st.Interval != "1h0m0s" || st.Classify != "auto" || st.PID != 0 || st.InstalledAt != "2026-12-05T10:01:00Z" ||
		st.LastRun == nil || *st.NextRunAt != "2026-12-05T11:00:00Z" {
		t.Errorf("%+v", st)
	}
	if _, err := os.Stat(paths.ServiceState(dir)); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("temporary files left: %v", entries)
	}
}
