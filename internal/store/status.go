package store

import (
	"context"
	"os"
)

// Counts are the numbers status reports.
type Counts struct {
	Starred       int `json:"starred"`
	Unstarred     int `json:"unstarred"`
	ReadmeOK      int `json:"readme_ok"`
	ReadmeMissing int `json:"readme_missing"`
	NeedsHydrate  int `json:"needs_hydrate"`
}

// ClassCounts are the classification numbers status reports.
type ClassCounts struct {
	Classified   int            `json:"classified"`
	Unclassified int            `json:"unclassified"`
	Stale        int            `json:"stale"`
	ByMethod     map[string]int `json:"by_method"`
}

// StatusCounts computes the counts of status in one read transaction.
func (db *DB) StatusCounts(ctx context.Context) (Counts, ClassCounts, error) {
	var c Counts
	cc := ClassCounts{ByMethod: map[string]int{"regex": 0, "llm": 0}}
	err := db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM repos WHERE unstarred_at IS NULL),
		(SELECT count(*) FROM repos WHERE unstarred_at IS NOT NULL),
		(SELECT count(*) FROM readmes m JOIN repos r ON r.id = m.repo_id WHERE r.unstarred_at IS NULL AND m.status = 'ok'),
		(SELECT count(*) FROM readmes m JOIN repos r ON r.id = m.repo_id WHERE r.unstarred_at IS NULL AND m.status = 'missing'),
		(SELECT count(*) FROM repos WHERE unstarred_at IS NULL AND detail_synced_at IS NULL),
		(SELECT count(*) FROM classifications c JOIN repos r ON r.id = c.repo_id WHERE r.unstarred_at IS NULL),
		(SELECT count(*) FROM classifications c JOIN repos r ON r.id = c.repo_id LEFT JOIN readmes m ON m.repo_id = r.id
		   WHERE r.unstarred_at IS NULL AND c.readme_sha IS NOT m.sha)`).
		Scan(&c.Starred, &c.Unstarred, &c.ReadmeOK, &c.ReadmeMissing, &c.NeedsHydrate, &cc.Classified, &cc.Stale)
	if err != nil {
		return c, cc, err
	}
	cc.Unclassified = c.Starred - cc.Classified
	rows, err := db.QueryContext(ctx, `SELECT c.method, count(*) FROM classifications c JOIN repos r ON r.id = c.repo_id
		WHERE r.unstarred_at IS NULL GROUP BY 1`)
	if err != nil {
		return c, cc, err
	}
	defer rows.Close()
	for rows.Next() {
		var m string
		var n int
		if err := rows.Scan(&m, &n); err != nil {
			return c, cc, err
		}
		cc.ByMethod[m] = n
	}
	return c, cc, rows.Err()
}

// SizeBytes is the size of the database file and its WAL.
func (db *DB) SizeBytes() int64 {
	var n int64
	for _, p := range []string{db.Path, db.Path + "-wal"} {
		if fi, err := os.Stat(p); err == nil {
			n += fi.Size()
		}
	}
	return n
}
