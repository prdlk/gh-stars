package service

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/cli/go-gh/v2"

	"github.com/prdlk/gh-stars/internal/apperr"
)

// executable is the running binary with symlinks resolved. `gh extension upgrade`
// replaces the file at the same path.
func executable() (string, error) {
	p, err := os.Executable()
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	return filepath.Abs(p)
}

func ghExecutable() (string, error) {
	p, err := gh.Path()
	if err != nil {
		return "", apperr.New(apperr.Service, "gh was not found: %v", err).WithHint("Install the GitHub CLI and put it on PATH.")
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", apperr.Wrap(apperr.Service, err)
	}
	return abs, nil
}

// tokenVars are the variables that would give the shell a credential the service never sees.
var tokenVars = []string{"GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN"}

// withoutTokens returns env with the token variables removed.
func withoutTokens(env []string) []string {
	out := make([]string, 0, len(env))
next:
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		for _, t := range tokenVars {
			if strings.EqualFold(k, t) {
				continue next
			}
		}
		out = append(out, kv)
	}
	return out
}

// checkCredentials requires that gh has a stored token for host without the
// token environment variables. The token itself is discarded.
func checkCredentials(ghPath, host string) error {
	if host == "" {
		host = "github.com"
	}
	cmd := exec.Command(ghPath, "auth", "token", "--hostname", host)
	cmd.Env = withoutTokens(os.Environ())
	var stderr bytes.Buffer
	cmd.Stderr = &stderr // stdout stays nil: the token goes to the null device
	if err := cmd.Run(); err != nil {
		e := apperr.New(apperr.Auth, "The service cannot authenticate to %s: gh has no stored login for it.", host).
			WithHint(fmt.Sprintf("Run: gh auth login --hostname %s (GH_TOKEN and GITHUB_TOKEN do not reach the service)", host))
		if d := strings.TrimSpace(stderr.String()); d != "" {
			e = e.WithDetail(d)
		}
		e.Err = err
		return e
	}
	return nil
}

var engineNames = []string{"claude", "codex", "opencode"}

// engineDirs returns the absolute directories of the engines the service needs on
// its PATH: the named engine, or every engine found for "auto".
func engineDirs(classify string, warn func(string)) ([]string, error) {
	var names []string
	switch classify {
	case "claude", "codex", "opencode":
		names = []string{classify}
	case "auto":
		names = engineNames
	default:
		return nil, nil
	}
	var dirs []string
	for _, n := range names {
		p, err := exec.LookPath(n)
		if err != nil {
			continue
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			continue
		}
		dirs = append(dirs, filepath.Dir(abs))
	}
	if len(dirs) == 0 {
		if classify != "auto" {
			return nil, apperr.New(apperr.NoEngine, "--classify=%s: %s is not on PATH.", classify, classify).
				WithHint("Install it, or use --classify=regex")
		}
		warn("No LLM engine (claude, codex, opencode) is on PATH; the service will classify with rules only.")
	}
	return dirs, nil
}

// passVars are copied into the unit environment only when set at install time.
var passVars = []string{"GH_HOST", "GH_CONFIG_DIR", "GH_STARS_DIR", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"}

// buildEnv is the service environment. It never contains a token.
func buildEnv(getenv func(string) string, ghPath string, engineDirs []string) map[string]string {
	env := map[string]string{"GH_PATH": ghPath}
	for _, k := range passVars {
		if v := getenv(k); v != "" {
			env[k] = v
		}
	}
	var dirs []string
	seen := map[string]bool{}
	add := func(d string) {
		if d != "" && !seen[d] {
			seen[d] = true
			dirs = append(dirs, d)
		}
	}
	add(filepath.Dir(ghPath))
	for _, d := range engineDirs {
		add(d)
	}
	if runtime.GOOS != "windows" {
		for _, d := range []string{"/usr/local/bin", "/usr/bin", "/bin"} {
			add(d)
		}
	}
	env["PATH"] = strings.Join(dirs, string(os.PathListSeparator))
	return env
}
