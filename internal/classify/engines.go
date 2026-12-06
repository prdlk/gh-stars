package classify

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// EngineNames are the supported LLM CLIs in resolution order.
var EngineNames = []string{"claude", "codex", "opencode"}

// Engine runs one prompt through an LLM CLI.
type Engine interface {
	Name() string
	Run(ctx context.Context, prompt, model string) (text, usedModel string, err error)
}

// EngineError is a failed engine call. Detail holds the redacted tail of stderr.
type EngineError struct {
	Engine string
	Msg    string
	Detail string
}

func (e *EngineError) Error() string { return e.Engine + ": " + e.Msg }

const (
	engineTimeout = 180 * time.Second
	engineGrace   = 2 * time.Second
	stdoutCap     = 1 << 20
	stderrKeep    = 4 << 10
)

// EnginesOnPath returns the supported engines found on PATH.
func EnginesOnPath() []string {
	out := []string{}
	for _, n := range EngineNames {
		if _, err := exec.LookPath(n); err == nil {
			out = append(out, n)
		}
	}
	return out
}

// NewEngine returns the engine with that name.
func NewEngine(name string) (Engine, error) {
	switch name {
	case "claude":
		return claude{}, nil
	case "codex":
		return codex{}, nil
	case "opencode":
		return opencode{}, nil
	}
	return nil, fmt.Errorf("unknown engine %q", name)
}

var secretRE = regexp.MustCompile(`(sk-[A-Za-z0-9_-]{8,}|gh[pousr]_[A-Za-z0-9]{8,}|Bearer\s+[A-Za-z0-9._~+/=-]+)`)

// Redact removes tokens from engine output before it is shown.
func Redact(s string) string { return secretRE.ReplaceAllString(s, "[redacted]") }

type capWriter struct {
	buf   bytes.Buffer
	limit int
	over  bool
}

func (w *capWriter) Write(p []byte) (int, error) {
	if room := w.limit - w.buf.Len(); room > 0 {
		if len(p) > room {
			w.buf.Write(p[:room])
			w.over = true
		} else {
			w.buf.Write(p)
		}
	} else if len(p) > 0 {
		w.over = true
	}
	return len(p), nil
}

type tailWriter struct{ buf []byte }

func (w *tailWriter) Write(p []byte) (int, error) {
	w.buf = append(w.buf, p...)
	if len(w.buf) > stderrKeep {
		w.buf = w.buf[len(w.buf)-stderrKeep:]
	}
	return len(p), nil
}

// runCLI runs name with args in a new empty directory, the prompt on stdin
// (closed after it), a 180 s timeout and a capped stdout.
func runCLI(ctx context.Context, engine, prompt string, env []string, args func(dir string) []string) (stdout []byte, dir string, cleanup func(), err error) {
	dir, err = os.MkdirTemp("", "gh-stars-"+engine+"-")
	if err != nil {
		return nil, "", func() {}, err
	}
	cleanup = func() { os.RemoveAll(dir) }
	ctx, cancel := context.WithTimeout(ctx, engineTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, engine, args(dir)...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(prompt)
	out := &capWriter{limit: stdoutCap}
	errTail := &tailWriter{}
	cmd.Stdout, cmd.Stderr = out, errTail
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	cmd.Cancel = func() error {
		if runtime.GOOS == "windows" {
			return cmd.Process.Kill()
		}
		return cmd.Process.Signal(os.Interrupt)
	}
	cmd.WaitDelay = engineGrace
	runErr := cmd.Run()
	detail := Redact(strings.TrimSpace(string(errTail.buf)))
	switch {
	case ctx.Err() == context.DeadlineExceeded:
		return nil, dir, cleanup, &EngineError{Engine: engine, Msg: "timed out after 180s", Detail: detail}
	case runErr != nil:
		var ee *exec.ExitError
		if errors.As(runErr, &ee) {
			return out.buf.Bytes(), dir, cleanup, &EngineError{Engine: engine, Msg: fmt.Sprintf("exited with status %d", ee.ExitCode()), Detail: detail}
		}
		return nil, dir, cleanup, &EngineError{Engine: engine, Msg: runErr.Error(), Detail: detail}
	case out.over:
		return nil, dir, cleanup, &EngineError{Engine: engine, Msg: "output exceeded 1 MiB", Detail: detail}
	}
	return out.buf.Bytes(), dir, cleanup, nil
}

func usedModel(model string) string {
	if model == "" {
		return "default"
	}
	return model
}

type claude struct{}

func (claude) Name() string { return "claude" }

// ClaudeArgs is the claude command line (PLAN.md section 6, Engines).
func ClaudeArgs(model string) []string {
	a := []string{"-p", "--safe-mode", "--tools", "", "--disallowedTools", "mcp__*", "--strict-mcp-config",
		"--disable-slash-commands", "--no-session-persistence", "--permission-prompts", "none", "--output-format", "json"}
	if model != "" {
		a = append(a, "--model", model)
	}
	return a
}

func (claude) Run(ctx context.Context, prompt, model string) (string, string, error) {
	out, _, cleanup, err := runCLI(ctx, "claude", prompt, nil, func(string) []string { return ClaudeArgs(model) })
	defer cleanup()
	var r struct {
		IsError bool   `json:"is_error"`
		Result  string `json:"result"`
	}
	if jerr := json.Unmarshal(bytes.TrimSpace(out), &r); jerr == nil && r.IsError {
		return "", "", &EngineError{Engine: "claude", Msg: Redact(r.Result)}
	}
	if err != nil {
		return "", "", err
	}
	if jerr := json.Unmarshal(bytes.TrimSpace(out), &r); jerr != nil {
		return "", "", &EngineError{Engine: "claude", Msg: "unreadable JSON output"}
	}
	return r.Result, usedModel(model), nil
}

type codex struct{}

func (codex) Name() string { return "codex" }

// CodexArgs is the codex command line for a working directory dir.
func CodexArgs(dir, model string) []string {
	a := []string{"exec", "--skip-git-repo-check", "--ephemeral", "--ignore-rules", "-s", "read-only", "-C", dir,
		"-c", `web_search="disabled"`, "-c", "mcp_servers={}", "-c", `approval_policy="never"`, "--color", "never",
		"-o", filepath.Join(dir, "last.txt")}
	if model != "" {
		a = append(a, "-m", model)
	}
	return append(a, "-")
}

func (codex) Run(ctx context.Context, prompt, model string) (string, string, error) {
	_, dir, cleanup, err := runCLI(ctx, "codex", prompt, nil, func(dir string) []string { return CodexArgs(dir, model) })
	defer cleanup()
	if err != nil {
		return "", "", err
	}
	b, rerr := os.ReadFile(filepath.Join(dir, "last.txt"))
	if rerr != nil {
		return "", "", &EngineError{Engine: "codex", Msg: "no last message written"}
	}
	return string(b), usedModel(model), nil
}

type opencode struct{}

func (opencode) Name() string { return "opencode" }

// OpencodeAgent is the agent definition that denies every tool.
const OpencodeAgent = `{"agents":{"gh-stars-classify":{"description":"Classifies repositories. No tools.","mode":"primary","permissions":[{"action":"*","resource":"*","effect":"deny"}]}}}`

// OpencodeArgs is the opencode command line.
func OpencodeArgs(model string) []string {
	a := []string{"run", "--agent", "gh-stars-classify", "--format", "json", "--archived"}
	if model != "" {
		a = append(a, "--model", model)
	}
	return a
}

func (opencode) Run(ctx context.Context, prompt, model string) (string, string, error) {
	out, _, cleanup, err := runCLI(ctx, "opencode", prompt, []string{"OPENCODE_CONFIG_CONTENT=" + OpencodeAgent},
		func(string) []string { return OpencodeArgs(model) })
	defer cleanup()
	if err != nil {
		return "", "", err
	}
	var text strings.Builder
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 64<<10), stdoutCap)
	for sc.Scan() {
		var ev struct {
			Type string `json:"type"`
			Part struct {
				Text string `json:"text"`
			} `json:"part"`
			Error json.RawMessage `json:"error"`
		}
		if json.Unmarshal(sc.Bytes(), &ev) != nil {
			continue
		}
		switch ev.Type {
		case "text":
			text.WriteString(ev.Part.Text)
		case "error":
			msg := strings.TrimSpace(string(ev.Error))
			if msg == "" {
				msg = "error event"
			}
			return "", "", &EngineError{Engine: "opencode", Msg: Redact(msg)}
		}
	}
	return text.String(), usedModel(model), nil
}
