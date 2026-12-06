package search

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/prdlk/gh-stars/internal/apperr"
	"github.com/prdlk/gh-stars/internal/store"
)

func TestLiteral(t *testing.T) {
	for in, want := range map[string]string{
		"owner/name":              `"owner/name"`,
		"node.js c++":             `"node.js" "c++"`,
		"topics:machine-learning": `topics:"machine-learning"`,
		`say "hi"`:                `"say" "hi"`,
		"foo:bar":                 `"foo:bar"`,
		`"" topics:`:              ``,
	} {
		if got := Literal(in); got != want {
			t.Errorf("Literal(%q) = %q, want %q", in, got, want)
		}
	}
}

func testDB(t *testing.T) *store.DB {
	t.Helper()
	ctx := context.Background()
	db, err := store.OpenRW(ctx, filepath.Join(t.TempDir(), "stars.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	run, _, _ := db.StartRun(ctx, "manual", time.Now())
	items := []store.ListItem{
		{NodeID: "A", NameWithOwner: "nodejs/node", Owner: "nodejs", Name: "node", URL: "u", StarredAt: "2026-03-01T00:00:00Z",
			Description: new("Node.js JavaScript runtime"), Topics: []string{"machine-learning", "runtime"}, Language: new("JavaScript"), Stars: 100},
		{NodeID: "B", NameWithOwner: "wasmerio/wasmer", Owner: "wasmerio", Name: "wasmer", URL: "u", StarredAt: "2026-02-01T00:00:00Z",
			Description: new("WebAssembly runtime"), Topics: []string{"wasm"}, Language: new("Rust"), Stars: 50},
		{NodeID: "C", NameWithOwner: "golang/go", Owner: "golang", Name: "go", URL: "u", StarredAt: "2026-01-01T00:00:00Z",
			Description: new("The Go programming language"), Language: new("Go"), Stars: 10},
	}
	if _, err := db.ApplyListPage(ctx, run.ID, 1, items, time.Now()); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestQueryModes(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	for _, c := range []struct {
		text, mode string
		total      int
	}{
		{"runtime", "fts5", 2},
		{"topics:wasm", "fts5", 1},
		{"nodejs/node", "literal", 1},
		{"node.js", "literal", 1},
		{"topics:machine-learning", "literal", 1},
		{"wasm OR golang", "fts5", 2},
	} {
		p, err := Query(ctx, db, c.text, Filters{}, 20, 0, true)
		if err != nil {
			t.Fatalf("%q: %v", c.text, err)
		}
		if p.Mode != c.mode || p.Total != c.total || len(p.Items) != c.total {
			t.Errorf("%q: mode %s total %d items %d, want %s %d", c.text, p.Mode, p.Total, len(p.Items), c.mode, c.total)
		}
		if c.mode == "literal" && p.Error == "" {
			t.Errorf("%q: literal mode must report the SQLite error", c.text)
		}
	}
	p, _ := Query(ctx, db, "runtime", Filters{Lang: "rust"}, 20, 0, true)
	if p.Total != 1 || p.Items[0].NameWithOwner != "wasmerio/wasmer" || p.Items[0].Snippet == nil {
		t.Fatalf("filtered query: %+v", p)
	}
}

func TestListFiltersAndSort(t *testing.T) {
	ctx := context.Background()
	db := testDB(t)
	p, err := List(ctx, db, Filters{MinStars: 20}, "stars", true, 50, 0)
	if err != nil {
		t.Fatal(err)
	}
	if p.Total != 2 || p.Items[0].NameWithOwner != "wasmerio/wasmer" {
		t.Fatalf("%+v", p.Items)
	}
	p, _ = List(ctx, db, Filters{StarredBefore: "2026-02-15"}, "starred", false, 50, 0)
	if p.Total != 2 || p.Items[0].NameWithOwner != "wasmerio/wasmer" {
		t.Fatalf("starred-before: %+v", p.Items)
	}
	if _, err := List(ctx, db, Filters{Category: "nonsense"}, "starred", false, 50, 0); !apperr.Is(err, apperr.Usage) {
		t.Fatalf("unknown category must be a usage error, got %v", err)
	}
	if _, err := List(ctx, db, Filters{StarredAfter: "yesterday"}, "starred", false, 50, 0); !apperr.Is(err, apperr.Usage) {
		t.Fatalf("bad date must be a usage error, got %v", err)
	}
	p, _ = List(ctx, db, Filters{Category: "unclassified"}, "name", true, 1, 1)
	if p.Total != 3 || len(p.Items) != 1 || p.Items[0].NameWithOwner != "nodejs/node" {
		t.Fatalf("paging: %+v", p.Items)
	}
}
