package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/prdlk/gh-stars/internal/ghapi"
	"github.com/prdlk/gh-stars/internal/paths"
	"github.com/prdlk/gh-stars/internal/store"
)

var update = flag.Bool("update", false, "rewrite golden files")

func fixtures(name string) string {
	p, _ := filepath.Abs(filepath.Join("..", "..", "testdata", "api", name))
	return p
}

func runCLI(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	var out, errOut bytes.Buffer
	s := &ioStreams{in: strings.NewReader(""), out: &out, errOut: &errOut}
	code = execute(context.Background(), s, args)
	return out.String(), errOut.String(), code
}

// synced returns a data directory holding a sync of the basic scenario.
func synced(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv(paths.EnvDir, dir)
	t.Setenv("GH_HOST", "github.com")
	t.Setenv("PATH", t.TempDir()) // no LLM engine
	t.Setenv(ghapi.EnvFixtures, fixtures("basic"))
	if _, stderr, code := runCLI(t, "sync", "--json"); code != 0 {
		t.Fatalf("sync exit %d: %s", code, stderr)
	}
	return dir
}

func golden(t *testing.T, name, got string) {
	t.Helper()
	p := filepath.Join("testdata", name)
	if *update {
		os.MkdirAll("testdata", 0o755)
		if err := os.WriteFile(p, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("%v (run with -update)", err)
	}
	if string(want) != got {
		t.Errorf("%s differs from golden:\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

// Fields without wall-clock dependence (activity is computed against now).
const stableFields = "name_with_owner,stargazer_count,primary_language,topics,primary_category,primary_domain,starred_at,license_spdx,categories,domains"

func TestOutputsGolden(t *testing.T) {
	synced(t)
	for _, c := range []struct {
		name string
		args []string
	}{
		{"list.tsv", []string{"list", "--fields", stableFields}},
		{"list.csv", []string{"list", "--csv", "--fields", stableFields}},
		{"list.json", []string{"list", "--json", "--fields", stableFields}},
		{"list_sorted.json", []string{"list", "--sort", "stars", "--asc", "--limit", "3", "--json", "--fields", "name_with_owner,stargazer_count"}},
		{"query.json", []string{"query", "runtime OR terminal", "--json", "--fields", "name_with_owner,snippet"}},
		{"query_literal.json", []string{"query", "cli/cli", "--json", "--fields", "name_with_owner"}},
		{"query_jq.txt", []string{"query", "--lang", "go", "--jq", ".items[].name_with_owner"}},
		{"facets.json", []string{"facets", "language", "license", "topic", "--limit", "3", "--json"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			out, stderr, code := runCLI(t, c.args...)
			if code != 0 {
				t.Fatalf("exit %d: %s", code, stderr)
			}
			golden(t, c.name, out)
		})
	}
}

func TestFetchJSON(t *testing.T) {
	synced(t)
	out, _, code := runCLI(t, "fetch", "psf/requests", "--json")
	if code != 0 {
		t.Fatal(code)
	}
	var f map[string]any
	if err := json.Unmarshal([]byte(out), &f); err != nil {
		t.Fatal(err)
	}
	if f["readme_path"] != "README.rst" || f["source"] != "db" || f["starred"] != true || !strings.Contains(f["readme"].(string), "HTTP for Humans") {
		t.Fatalf("%v", f)
	}
	out, _, code = runCLI(t, "fetch", "https://github.com/not/starred", "--json")
	if code != 0 || !strings.Contains(out, `"source":"api"`) || !strings.Contains(out, `"starred":false`) {
		t.Fatalf("not starred: %d %s", code, out)
	}
}

func TestErrorEnvelope(t *testing.T) {
	dir := synced(t)
	cases := []struct {
		name string
		args []string
		code string
		exit int
		prep func(t *testing.T) func()
	}{
		{"usage flag", []string{"list", "--nope", "--json"}, "usage", 2, nil},
		{"usage category", []string{"list", "--category", "nonsense", "--json"}, "usage", 2, nil},
		{"usage fields", []string{"list", "--fields", "bogus", "--json"}, "usage", 2, nil},
		{"usage query", []string{"query", "--json"}, "usage", 2, nil},
		{"bad_query", []string{"query", `"`, "--json"}, "bad_query", 2, nil},
		{"not_found", []string{"fetch", "no/such", "--json"}, "not_found", 7, func(t *testing.T) func() {
			t.Setenv(ghapi.EnvFixtures, fixtures("not_found"))
			return func() {}
		}},
		{"no_engine", []string{"classify", "--json"}, "no_engine", 6, nil},
		{"busy", []string{"sync", "--json"}, "busy", 8, func(t *testing.T) func() {
			unlock, err := store.TryLock(paths.Account{Dir: dir, Host: "github.com", Login: "octo"}.SyncLock(), "sync")
			if err != nil {
				t.Fatal(err)
			}
			return unlock
		}},
		{"not_synced", []string{"query", "x", "--json"}, "not_synced", 3, func(t *testing.T) func() {
			t.Setenv(paths.EnvDir, t.TempDir())
			return func() {}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.prep != nil {
				defer c.prep(t)()
			}
			out, stderr, exit := runCLI(t, c.args...)
			if exit != c.exit || out != "" {
				t.Fatalf("exit %d (want %d), stdout %q, stderr %s", exit, c.exit, out, stderr)
			}
			var e struct {
				SchemaVersion int `json:"schema_version"`
				Error         struct {
					Code    string `json:"code"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if err := json.Unmarshal([]byte(stderr), &e); err != nil || e.Error.Code != c.code || e.SchemaVersion != 1 || e.Error.Message == "" {
				t.Fatalf("stderr %q: %v", stderr, err)
			}
		})
	}
}

func TestStatusBeforeSync(t *testing.T) {
	t.Setenv(paths.EnvDir, t.TempDir())
	t.Setenv("GH_HOST", "github.com")
	out, _, code := runCLI(t, "status", "--json")
	if code != 0 || !strings.Contains(out, `"synced":false`) {
		t.Fatalf("%d %s", code, out)
	}
}

func TestSkillInstall(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	if _, stderr, code := runCLI(t, "skill", "install"); code != 0 {
		t.Fatal(stderr)
	}
	p := filepath.Join(home, ".agents", "skills", "gh-stars", "SKILL.md")
	if _, err := os.Stat(p); err != nil {
		t.Fatal(err)
	}
	// A foreign file is not overwritten without --force.
	os.WriteFile(p, []byte("mine"), 0o644)
	if _, _, code := runCLI(t, "skill", "install"); code != 2 {
		t.Fatalf("want usage error, got %d", code)
	}
	if _, _, code := runCLI(t, "skill", "install", "--force"); code != 0 {
		t.Fatal(code)
	}
	if _, _, code := runCLI(t, "skill", "uninstall"); code != 0 {
		t.Fatal(code)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Fatal("skill not removed")
	}
}
