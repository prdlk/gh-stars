package service

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/prdlk/gh-stars/internal/clock"
)

// The unit and the plist are rendered here and handed to kardianos/service as a
// template with no actions, so what the tests check is exactly what is written.
// kardianos's own systemd unit has WantedBy=multi-user.target (never reached by a
// user manager), Restart=always and RestartSec=120, and does not quote values in
// Environment= lines.

// renderSystemdUnit renders the systemd user unit.
func renderSystemdUnit(exe string, args []string, env map[string]string) string {
	var b strings.Builder
	b.WriteString("[Unit]\n")
	b.WriteString("Description=" + description + "\n")
	b.WriteString("ConditionFileIsExecutable=" + systemdPath(exe) + "\n\n")
	b.WriteString("[Service]\nType=simple\n")
	b.WriteString("ExecStart=" + systemdPath(exe))
	for _, a := range args {
		b.WriteString(" " + systemdQuote(a, true))
	}
	b.WriteString("\nRestart=on-failure\nRestartSec=300\n")
	for _, k := range sortedKeys(env) {
		b.WriteString("Environment=" + systemdQuote(k+"="+env[k], false) + "\n")
	}
	b.WriteString("\n[Install]\nWantedBy=default.target\n")
	return b.String()
}

// systemdPath escapes an unquoted path: a space becomes \x20, % becomes %%.
func systemdPath(s string) string {
	return strings.NewReplacer(`\`, `\\`, " ", `\x20`, "%", "%%").Replace(s)
}

// systemdQuote double-quotes a value; exec also doubles $ so no variable is expanded.
func systemdQuote(s string, exec bool) string {
	r := []string{`\`, `\\`, `"`, `\"`, "%", "%%"}
	if exec {
		r = append(r, "$", "$$")
	}
	if !exec && !strings.ContainsAny(s, " \t\"\\%") {
		return s
	}
	return `"` + strings.NewReplacer(r...).Replace(s) + `"`
}

// renderPlist renders the launchd agent.
func renderPlist(exe string, args []string, env map[string]string, logDir string) string {
	x := xmlEscape
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + x(Name) + `</string>
	<key>ProgramArguments</key>
	<array>
`)
	for _, a := range append([]string{exe}, args...) {
		b.WriteString("\t\t<string>" + x(a) + "</string>\n")
	}
	b.WriteString("\t</array>\n")
	if len(env) > 0 {
		b.WriteString("\t<key>EnvironmentVariables</key>\n\t<dict>\n")
		for _, k := range sortedKeys(env) {
			b.WriteString("\t\t<key>" + x(k) + "</key>\n\t\t<string>" + x(env[k]) + "</string>\n")
		}
		b.WriteString("\t</dict>\n")
	}
	b.WriteString(`	<key>RunAtLoad</key>
	<true/>
	<key>KeepAlive</key>
	<true/>
	<key>StandardOutPath</key>
	<string>` + x(logDir+"/"+Name+".out.log") + `</string>
	<key>StandardErrorPath</key>
	<string>` + x(logDir+"/"+Name+".err.log") + `</string>
</dict>
</plist>
`)
	return b.String()
}

var xmlEscape = strings.NewReplacer(`&`, "&amp;", `'`, "&#39;", `<`, "&lt;", `>`, "&gt;", `"`, "&#34;").Replace

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// schtasksCreateArgs is the argument list of `schtasks.exe` that creates the task.
// Intervals of 24 hours or more run daily, rounded down to whole days.
func schtasksCreateArgs(exe string, interval time.Duration, classify string) []string {
	tr := fmt.Sprintf(`conhost.exe --headless "%s" sync --trigger=service --classify=%s --json`, exe, classify)
	sc, mo := "MINUTE", int(interval/time.Minute)
	if interval >= 24*time.Hour {
		sc, mo = "DAILY", int(interval/(24*time.Hour))
	}
	return []string{"/Create", "/F", "/TN", Name, "/SC", sc, "/MO", strconv.Itoa(mo), "/TR", tr}
}

// decodeWindowsText turns schtasks output into a string; /XML output can be UTF-16.
func decodeWindowsText(b []byte) string {
	if len(b) >= 2 && b[0] == 0xFF && b[1] == 0xFE {
		u := make([]uint16, 0, len(b)/2)
		for i := 2; i+1 < len(b); i += 2 {
			u = append(u, uint16(b[i])|uint16(b[i+1])<<8)
		}
		return string(utf16.Decode(u))
	}
	return string(bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF}))
}

// taskEnabled reads <Settings><Enabled> from `schtasks /Query /XML`; absent means enabled.
func taskEnabled(xml string) bool {
	i := strings.Index(xml, "<Settings>")
	if i < 0 {
		return true
	}
	s := xml[i:]
	if j := strings.Index(s, "</Settings>"); j >= 0 {
		s = s[:j]
	}
	k := strings.Index(s, "<Enabled>")
	if k < 0 {
		return true
	}
	return !strings.HasPrefix(strings.TrimSpace(s[k+len("<Enabled>"):]), "false")
}

// taskQuery is what `schtasks /Query /FO CSV /V` reports, on an English system.
type taskQuery struct {
	status  string
	nextRun *string
	lastRun *LastRun
}

// Task Scheduler result codes that are not exit codes of the task.
const (
	schedTaskHasNotRun = 267011 // SCHED_S_TASK_HAS_NOT_RUN
	schedTaskRunning   = 267009 // SCHED_S_TASK_RUNNING
)

// parseTaskCSV reads the verbose CSV of one task. Column names are localized, so
// anything it cannot read is left empty.
func parseTaskCSV(out string, loc *time.Location) taskQuery {
	var q taskQuery
	r := csv.NewReader(strings.NewReader(strings.TrimSpace(out)))
	r.FieldsPerRecord = -1
	rows, err := r.ReadAll()
	if err != nil || len(rows) < 2 {
		return q
	}
	col := map[string]int{}
	for i, h := range rows[0] {
		col[strings.TrimSpace(h)] = i
	}
	get := func(name string) string {
		if i, ok := col[name]; ok && i < len(rows[1]) {
			return strings.TrimSpace(rows[1][i])
		}
		return ""
	}
	q.status = get("Status")
	if t, ok := parseTaskTime(get("Next Run Time"), loc); ok {
		q.nextRun = new(clock.Stamp(t))
	}
	res, err := strconv.Atoi(get("Last Result"))
	t, ok := parseTaskTime(get("Last Run Time"), loc)
	if err == nil && ok && res != schedTaskHasNotRun && res != schedTaskRunning {
		lr := &LastRun{StartedAt: clock.Stamp(t), ExitCode: res, Status: statusForExit(res)}
		lr.ErrorCode = codeForExit(res)
		q.lastRun = lr
	}
	return q
}

func parseTaskTime(s string, loc *time.Location) (time.Time, bool) {
	for _, layout := range []string{"1/2/2006 3:04:05 PM", "2006-01-02 15:04:05", "2006/01/02 15:04:05"} {
		if t, err := time.ParseInLocation(layout, s, loc); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}
