// Package skill installs the agent skill file that teaches agents to use gh stars.
package skill

import (
	_ "embed"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

//go:embed SKILL.md
var Content string

// Marker identifies a file this extension wrote.
const Marker = "<!-- gh-stars skill v"

// Target is one place a skill can be installed.
type Target struct {
	Name string // claude or agents
	Path string // the SKILL.md path
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func claudeDir(home string) string {
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		return d
	}
	return filepath.Join(home, ".claude")
}

// All returns both targets.
func All(home string) []Target {
	return []Target{
		{Name: "claude", Path: filepath.Join(claudeDir(home), "skills", "gh-stars", "SKILL.md")},
		{Name: "agents", Path: filepath.Join(home, ".agents", "skills", "gh-stars", "SKILL.md")},
	}
}

// InstallTargets chooses where install writes: the claude target when the
// Claude directory exists, the agents target when ~/.agents, ~/.codex or
// ~/.config/opencode exists, and the agents target alone when none exists.
func InstallTargets(home string) []Target {
	all := All(home)
	var out []Target
	if exists(claudeDir(home)) {
		out = append(out, all[0])
	}
	for _, d := range []string{".agents", ".codex", filepath.Join(".config", "opencode")} {
		if exists(filepath.Join(home, d)) {
			out = append(out, all[1])
			break
		}
	}
	if len(out) == 0 {
		out = append(out, all[1])
	}
	return out
}

// Result is the outcome for one target.
type Result struct {
	Target string `json:"target"`
	Path   string `json:"path"`
	Action string `json:"action"` // written, skipped, removed, absent
	Reason string `json:"reason,omitempty"`
}

func ours(path string) (bool, bool) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, false
	}
	return true, err == nil && strings.Contains(string(b), Marker)
}

// Install writes the skill to the chosen targets. A file without the marker is
// overwritten only with force.
func Install(home string, force bool) ([]Result, error) {
	var out []Result
	for _, t := range InstallTargets(home) {
		present, mine := ours(t.Path)
		if present && !mine && !force {
			out = append(out, Result{Target: t.Name, Path: t.Path, Action: "skipped", Reason: "file exists and was not written by gh stars; use --force"})
			continue
		}
		if err := os.MkdirAll(filepath.Dir(t.Path), 0o755); err != nil {
			return out, err
		}
		if err := os.WriteFile(t.Path, []byte(Content), 0o644); err != nil {
			return out, err
		}
		out = append(out, Result{Target: t.Name, Path: t.Path, Action: "written"})
	}
	return out, nil
}

// Uninstall removes the skill directories whose file carries the marker.
func Uninstall(home string) ([]Result, error) {
	var out []Result
	for _, t := range All(home) {
		present, mine := ours(t.Path)
		switch {
		case !present:
			out = append(out, Result{Target: t.Name, Path: t.Path, Action: "absent"})
		case !mine:
			out = append(out, Result{Target: t.Name, Path: t.Path, Action: "skipped", Reason: "file was not written by gh stars"})
		default:
			if err := os.RemoveAll(filepath.Dir(t.Path)); err != nil {
				return out, err
			}
			out = append(out, Result{Target: t.Name, Path: t.Path, Action: "removed"})
		}
	}
	return out, nil
}
