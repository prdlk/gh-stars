package syncer

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/prdlk/gh-stars/internal/apperr"
	"github.com/prdlk/gh-stars/internal/ghapi"
	"github.com/prdlk/gh-stars/internal/paths"
	"github.com/prdlk/gh-stars/internal/store"
)

// fakeClock advances only when slept on.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
	return ctx.Err()
}

func fixture(name string) string { return filepath.Join("..", "..", "testdata", "api", name) }

func syncWith(t *testing.T, dir, scenario string, opts Options) (*Summary, error) {
	t.Helper()
	t.Setenv(ghapi.EnvFixtures, fixture(scenario))
	clk := &fakeClock{now: time.Date(2026, 12, 5, 22, 0, 0, 0, time.UTC)}
	c, err := ghapi.New("github.com", clk)
	if err != nil {
		t.Fatal(err)
	}
	opts.Clock = clk
	return Run(context.Background(), dir, "github.com", c, opts)
}

func openDB(t *testing.T, dir string) *store.DB {
	t.Helper()
	db, err := store.OpenRO(context.Background(), paths.Account{Dir: dir, Host: "github.com", Login: "octo"}.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func TestBasicThenRepeat(t *testing.T) {
	dir := t.TempDir()
	sum, err := syncWith(t, dir, "basic", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Status != "ok" || sum.Stars.Added != 7 || sum.Stars.Total != 7 || sum.Readmes.Fetched != 7 || sum.Hydrate.Hydrated != 7 {
		t.Fatalf("first sync: %+v", sum)
	}
	sum, err = syncWith(t, dir, "basic", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Stars.Added != 0 || sum.Stars.Seen != 7 || sum.Hydrate.Hydrated != 0 || sum.Readmes.Fetched != 0 {
		t.Fatalf("second sync must find nothing to do: %+v", sum)
	}
	db := openDB(t, dir)
	var status, sha, text string
	if err := db.QueryRow(`SELECT m.status, m.sha, m.text FROM readmes m JOIN repos r ON r.id = m.repo_id
		WHERE r.name_with_owner = 'octo/dots'`).Scan(&status, &sha, &text); err != nil {
		t.Fatal(err)
	}
	if status != "ok" || sha != BlobSHA([]byte(text)) {
		t.Fatalf("REST fallback README: status %q sha %q", status, sha)
	}
	var path string
	if err := db.QueryRow(`SELECT m.path FROM readmes m JOIN repos r ON r.id = m.repo_id
		WHERE r.name_with_owner = 'psf/requests'`).Scan(&path); err != nil || path != "README.rst" {
		t.Fatalf("README.rst alias: %q %v", path, err)
	}
	var check string
	if err := db.QueryRow(`SELECT count(*) FROM repos_fts WHERE repos_fts MATCH 'readme:zanzibarquux'`).Scan(&check); err != nil || check != "1" {
		t.Fatalf("README text not indexed: %q %v", check, err)
	}
}

func TestUnstarAndPageShift(t *testing.T) {
	for _, tc := range []struct {
		scenario  string
		unstarred int
	}{{"unstar", 1}, {"page_shift", 0}} {
		t.Run(tc.scenario, func(t *testing.T) {
			dir := t.TempDir()
			if _, err := syncWith(t, dir, "basic", Options{NoReadme: true}); err != nil {
				t.Fatal(err)
			}
			sum, err := syncWith(t, dir, tc.scenario, Options{NoReadme: true})
			if err != nil {
				t.Fatal(err)
			}
			if sum.Stars.Unstarred != tc.unstarred || sum.Stars.Total != 7-tc.unstarred {
				t.Fatalf("%+v", sum.Stars)
			}
			// A removed star comes back when it reappears in the list.
			sum, err = syncWith(t, dir, "basic", Options{NoReadme: true})
			if err != nil {
				t.Fatal(err)
			}
			if sum.Stars.Restarred != tc.unstarred || sum.Stars.Total != 7 {
				t.Fatalf("restar: %+v", sum.Stars)
			}
		})
	}
}

func TestRenameKeepsIdentity(t *testing.T) {
	dir := t.TempDir()
	if _, err := syncWith(t, dir, "basic", Options{}); err != nil {
		t.Fatal(err)
	}
	if _, err := syncWith(t, dir, "rename", Options{}); err != nil {
		t.Fatal(err)
	}
	db := openDB(t, dir)
	var n int
	var name string
	if err := db.QueryRow(`SELECT count(*), max(name_with_owner) FROM repos WHERE node_id = 'R_kgDOFIXT001'`).Scan(&n, &name); err != nil {
		t.Fatal(err)
	}
	if n != 1 || name != "wasmerio/wasmer-runtime" {
		t.Fatalf("rename: %d rows, name %q", n, name)
	}
	var hits int
	if err := db.QueryRow(`SELECT count(*) FROM repos_fts WHERE repos_fts MATCH 'name:"wasmer-runtime"'`).Scan(&hits); err != nil || hits != 1 {
		t.Fatalf("FTS not updated on rename: %d %v", hits, err)
	}
}

func Test502ThenOK(t *testing.T) {
	sum, err := syncWith(t, t.TempDir(), "502_then_ok", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Status != "ok" || sum.Hydrate.Hydrated != 7 || sum.Hydrate.Failed != 0 {
		t.Fatalf("%+v", sum)
	}
}

func TestSecondaryLimitWaits(t *testing.T) {
	sum, err := syncWith(t, t.TempDir(), "secondary_limit", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Stars.Added != 7 {
		t.Fatalf("%+v", sum.Stars)
	}
}

func TestReadme304(t *testing.T) {
	dir := t.TempDir()
	if _, err := syncWith(t, dir, "basic", Options{}); err != nil {
		t.Fatal(err)
	}
	sum, err := syncWith(t, dir, "readme_304", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if sum.Readmes.Fetched != 1 || sum.Readmes.Changed != 0 {
		t.Fatalf("%+v", sum.Readmes)
	}
}

func TestConcurrentSyncIsBusy(t *testing.T) {
	dir := t.TempDir()
	if _, err := syncWith(t, dir, "basic", Options{}); err != nil {
		t.Fatal(err)
	}
	unlock, err := store.TryLock(paths.Account{Dir: dir, Host: "github.com", Login: "octo"}.SyncLock(), "sync")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	if _, err := syncWith(t, dir, "basic", Options{}); !apperr.Is(err, apperr.Busy) {
		t.Fatalf("want busy, got %v", err)
	}
}

func TestResumeContinuesAtListPage(t *testing.T) {
	dir := t.TempDir()
	if _, err := syncWith(t, dir, "basic", Options{}); err != nil {
		t.Fatal(err)
	}
	// Simulate a run that died after page 1 of a two-page list.
	acct := paths.Account{Dir: dir, Host: "github.com", Login: "octo"}
	db, err := store.OpenRW(context.Background(), acct.DBPath())
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 5, 21, 0, 0, 0, time.UTC)
	run, _, err := db.StartRun(context.Background(), "manual", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(context.Background(), `UPDATE sync_runs SET list_next_page = 1 WHERE id = ?`, run.ID); err != nil {
		t.Fatal(err)
	}
	db.Close()
	sum, err := syncWith(t, dir, "basic", Options{})
	if err != nil {
		t.Fatal(err)
	}
	if !sum.Resumed || sum.RunID != run.ID {
		t.Fatalf("want resume of run %d, got %+v", run.ID, sum)
	}
}
