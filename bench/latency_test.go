//go:build bench

// TestReadLatency builds the binary, generates a synthetic database and times
// read commands from process start to exit (PLAN.md section 11). Run with
//
//	go test -tags bench -run TestReadLatency -v ./bench/
//
// GH_STARS_BENCH_N sets the repository count (default 5000). With
// GH_STARS_BENCH_GATE=1 a median over twice its target fails the test.
package bench

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/prdlk/gh-stars/internal/benchgen"
)

func median(ds []time.Duration) time.Duration {
	slices.Sort(ds)
	return ds[len(ds)/2]
}

func TestReadLatency(t *testing.T) {
	n := 5000
	if s := os.Getenv("GH_STARS_BENCH_N"); s != "" {
		n, _ = strconv.Atoi(s)
	}
	tmp := t.TempDir()
	bin := filepath.Join(tmp, "gh-stars")
	build := exec.Command("go", "build", "-trimpath", "-ldflags=-s -w", "-o", bin, "..")
	build.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	dir := filepath.Join(tmp, "data")
	start := time.Now()
	if _, err := benchgen.Generate(context.Background(), dir, n, 1); err != nil {
		t.Fatal(err)
	}
	t.Logf("generated %d repositories in %s", n, time.Since(start).Round(time.Millisecond))

	cases := []struct {
		name   string
		args   []string
		target time.Duration
	}{
		{"list --json", []string{"list", "--json"}, 50 * time.Millisecond},
		{"query --json (common term)", []string{"query", "install", "--json"}, 50 * time.Millisecond},
		{"query --json (two terms)", []string{"query", "server client", "--json"}, 50 * time.Millisecond},
		{"query --json --fields (no snippet)", []string{"query", "the", "--json", "--fields", "name_with_owner"}, 50 * time.Millisecond},
		{"fetch --json", []string{"fetch", "owner7/repo7", "--json"}, 30 * time.Millisecond},
		{"classify --regex (full corpus)", []string{"classify", "--regex", "--all", "--json"}, time.Second},
	}
	gate := os.Getenv("GH_STARS_BENCH_GATE") == "1"
	summary := fmt.Sprintf("| Command (%d repositories) | Median | Target |\n| --- | --- | --- |\n", n)
	for _, c := range cases {
		var ds []time.Duration
		runs := 20
		if c.target >= time.Second {
			runs = 3
		}
		for range runs {
			cmd := exec.Command(bin, c.args...)
			cmd.Env = append(os.Environ(), "GH_STARS_DIR="+dir, "GH_HOST=github.com", "GH_STARS_API_FIXTURES=")
			t0 := time.Now()
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("%s: %v\n%s", c.name, err, out[:min(len(out), 500)])
			}
			ds = append(ds, time.Since(t0))
		}
		m := median(ds)
		t.Logf("%-40s median %8s  target %s", c.name, m.Round(100*time.Microsecond), c.target)
		summary += fmt.Sprintf("| `%s` | %s | %s |\n", c.name, m.Round(100*time.Microsecond), c.target)
		if gate && m > 2*c.target {
			t.Errorf("%s: median %s is over twice the target %s", c.name, m, c.target)
		}
	}
	if p := os.Getenv("GITHUB_STEP_SUMMARY"); p != "" {
		f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY|os.O_CREATE, 0o644)
		if err == nil {
			fmt.Fprint(f, summary)
			f.Close()
		}
	}
}
