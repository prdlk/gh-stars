package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/prdlk/gh-stars/internal/clock"
)

func newDB(t *testing.T) *DB {
	t.Helper()
	db, err := OpenRW(context.Background(), filepath.Join(t.TempDir(), "stars.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func item(node, nwo string, topics ...string) ListItem {
	return ListItem{NodeID: node, NameWithOwner: nwo, Owner: "o", Name: nwo, URL: "https://x/" + nwo,
		Description: new("desc of " + nwo), StarredAt: "2026-01-01T00:00:00Z", Topics: topics, PushedAt: new("2026-01-01T00:00:00Z")}
}

func integrity(t *testing.T, db *DB) {
	t.Helper()
	if _, err := db.Exec(`INSERT INTO repos_fts(repos_fts, rank) VALUES ('integrity-check', 1)`); err != nil {
		t.Fatalf("FTS integrity-check: %v", err)
	}
}

func TestFTSTriggersStayConsistent(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	now := time.Now()
	run, _, err := db.StartRun(ctx, "manual", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ApplyListPage(ctx, run.ID, 1, []ListItem{item("A", "o/alpha", "wasm"), item("B", "o/beta")}, now); err != nil {
		t.Fatal(err)
	}
	integrity(t, db)
	var id int64
	if err := db.QueryRow(`SELECT id FROM repos WHERE node_id = 'A'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ApplyHydrate(ctx, id, DetailWrite{}, &ReadmeWrite{Status: "ok", SHA: "s1", Text: "first quokka text"}, now); err != nil {
		t.Fatal(err)
	}
	integrity(t, db)
	if _, err := db.ApplyHydrate(ctx, id, DetailWrite{}, &ReadmeWrite{Status: "ok", SHA: "s2", Text: "second numbat text"}, now); err != nil {
		t.Fatal(err)
	}
	integrity(t, db)
	// Rename and new topics through the list pass.
	renamed := item("A", "o/alpha2", "wasm", "runtime")
	if _, err := db.ApplyListPage(ctx, run.ID, 2, []ListItem{renamed}, now); err != nil {
		t.Fatal(err)
	}
	integrity(t, db)
	for q, want := range map[string]int{"numbat": 1, "quokka": 0, `name:"alpha2"`: 1, "topics:runtime": 1} {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM repos_fts WHERE repos_fts MATCH ?`, q).Scan(&n); err != nil || n != want {
			t.Errorf("MATCH %s: got %d (%v), want %d", q, n, err, want)
		}
	}
	if _, err := db.Exec(`DELETE FROM repos WHERE node_id = 'B'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DELETE FROM readmes WHERE repo_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	integrity(t, db)
}

func TestListPassKeepsClassification(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	now := time.Now()
	run, _, _ := db.StartRun(ctx, "manual", now)
	if _, err := db.ApplyListPage(ctx, run.ID, 1, []ListItem{item("A", "o/a")}, now); err != nil {
		t.Fatal(err)
	}
	var id int64
	db.QueryRow(`SELECT id FROM repos`).Scan(&id)
	if err := db.WriteClassifications(ctx, []ClassWrite{{RepoID: id, Method: "llm", VocabVersion: 1,
		Labels: Labels{Category: "library", Domain: "databases", Domains: []string{"cloud"}}}}, now); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ApplyListPage(ctx, run.ID, 1, []ListItem{item("A", "o/a")}, now); err != nil {
		t.Fatal(err)
	}
	var cat, dom string
	var labels int
	db.QueryRow(`SELECT primary_category, primary_domain, (SELECT count(*) FROM repo_labels) FROM repos`).Scan(&cat, &dom, &labels)
	if cat != "library" || dom != "databases" || labels != 3 {
		t.Fatalf("classification lost: %q %q %d labels", cat, dom, labels)
	}
}

func TestActivityBoundaries(t *testing.T) {
	ctx := context.Background()
	db := newDB(t)
	now := time.Now()
	run, _, _ := db.StartRun(ctx, "manual", now)
	cases := map[string]string{}
	var items []ListItem
	for i, c := range []struct {
		days int
		want string
	}{{29, "active"}, {31, "maintained"}, {179, "maintained"}, {181, "slow"}, {539, "slow"}, {541, "dormant"}} {
		node := string(rune('A' + i))
		it := item(node, "o/"+node)
		it.PushedAt = new(clock.Stamp(now.Add(-time.Duration(c.days) * 24 * time.Hour)))
		items = append(items, it)
		cases[node] = c.want
	}
	arch := item("Z", "o/z")
	arch.Archived = true
	empty := item("Y", "o/y")
	empty.PushedAt = nil
	items = append(items, arch, empty)
	cases["Z"], cases["Y"] = "archived", "unknown"
	if _, err := db.ApplyListPage(ctx, run.ID, 1, items, now); err != nil {
		t.Fatal(err)
	}
	for node, want := range cases {
		var got string
		if err := db.QueryRow(`SELECT activity FROM repos_v WHERE node_id = ?`, node).Scan(&got); err != nil || got != want {
			t.Errorf("%s: activity %q (%v), want %q", node, got, err, want)
		}
		var pushed *string
		var archived bool
		db.QueryRow(`SELECT pushed_at, is_archived FROM repos WHERE node_id = ?`, node).Scan(&pushed, &archived)
		if g := Activity(archived, nil, pushed, now); g != want {
			t.Errorf("%s: Go Activity %q, want %q", node, g, want)
		}
	}
}

func TestReadOnlyOpenOfMissingFile(t *testing.T) {
	_, err := OpenRO(context.Background(), filepath.Join(t.TempDir(), "nope.db"))
	if err == nil {
		t.Fatal("want not_synced")
	}
}
