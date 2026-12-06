// Package store owns the SQLite database: opening, migrations and all SQL.
package store

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	_ "modernc.org/sqlite" // driver "sqlite"

	"github.com/prdlk/gh-stars/internal/apperr"
)

//go:embed migrations/*.sql
var migrationFS embed.FS

// DB is an open database.
type DB struct {
	*sql.DB
	Path     string
	ReadOnly bool
}

type migration struct {
	version int
	name    string
	sql     string
}

func migrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrationFS, "migrations")
	if err != nil {
		return nil, err
	}
	var out []migration
	for _, e := range entries {
		n := e.Name()
		v, err := strconv.Atoi(strings.SplitN(n, "_", 2)[0])
		if err != nil {
			return nil, fmt.Errorf("migration %s: bad name", n)
		}
		b, err := migrationFS.ReadFile("migrations/" + n)
		if err != nil {
			return nil, err
		}
		out = append(out, migration{version: v, name: n, sql: string(b)})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].version < out[j].version })
	return out, nil
}

// SchemaVersion is the schema version this binary writes.
func SchemaVersion() int {
	ms, err := migrations()
	if err != nil || len(ms) == 0 {
		return 0
	}
	return ms[len(ms)-1].version
}

func uri(path string, params string) string {
	p := filepath.ToSlash(path)
	if vol := filepath.VolumeName(path); vol != "" {
		p = "/" + p
	}
	return "file:" + (&url.URL{Path: p}).EscapedPath() + "?" + params
}

// Exists reports whether the database file exists.
func Exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// OpenRW opens the database for writing, creating it and migrating it.
func OpenRW(ctx context.Context, path string) (*DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600); err != nil {
		return nil, err
	} else {
		f.Close()
	}
	params := "_txlock=immediate&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)&_pragma=busy_timeout(10000)"
	sdb, err := sql.Open("sqlite", uri(path, params))
	if err != nil {
		return nil, err
	}
	sdb.SetMaxOpenConns(1)
	db := &DB{DB: sdb, Path: path}
	if err := db.migrate(ctx); err != nil {
		sdb.Close()
		return nil, err
	}
	if err := db.seedVocab(ctx); err != nil {
		sdb.Close()
		return nil, err
	}
	return db, nil
}

// OpenRO opens an existing database read-only. A missing file is NotSynced. An
// older schema is migrated first through one read-write connection.
func OpenRO(ctx context.Context, path string) (*DB, error) {
	if !Exists(path) {
		return nil, apperr.New(apperr.NotSynced, "No local database at %s.", path).WithHint("Run: gh stars sync")
	}
	open := func() (*DB, error) {
		sdb, err := sql.Open("sqlite", uri(path, "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(2000)"))
		if err != nil {
			return nil, err
		}
		return &DB{DB: sdb, Path: path, ReadOnly: true}, nil
	}
	db, err := open()
	if err != nil {
		return nil, err
	}
	v, err := db.schemaVersion(ctx)
	if err != nil {
		db.Close()
		return nil, err
	}
	want := SchemaVersion()
	switch {
	case v > want:
		db.Close()
		return nil, apperr.New(apperr.Internal, "Database schema version %d is newer than this extension supports (%d).", v, want).
			WithHint("Run: gh extension upgrade stars")
	case v < want:
		db.Close()
		rw, err := OpenRW(ctx, path)
		if err != nil {
			return nil, err
		}
		rw.Close()
		return open()
	}
	return db, nil
}

func (db *DB) schemaVersion(ctx context.Context) (int, error) {
	var exists int
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master WHERE type='table' AND name='meta'`).Scan(&exists); err != nil {
		return 0, err
	}
	if exists == 0 {
		return 0, nil
	}
	s, err := db.Meta(ctx, "schema_version")
	if err != nil {
		return 0, err
	}
	v, _ := strconv.Atoi(s)
	return v, nil
}

func (db *DB) migrate(ctx context.Context) error {
	cur, err := db.schemaVersion(ctx)
	if err != nil {
		return err
	}
	ms, err := migrations()
	if err != nil {
		return err
	}
	if n := len(ms); n > 0 && cur > ms[n-1].version {
		return apperr.New(apperr.Internal, "Database schema version %d is newer than this extension supports (%d).", cur, ms[n-1].version).
			WithHint("Run: gh extension upgrade stars")
	}
	for _, m := range ms {
		if m.version <= cur {
			continue
		}
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, m.sql); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %s: %w", m.name, err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES ('schema_version', ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value`, strconv.Itoa(m.version)); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}

// Meta returns a meta value, or "" when the key is absent.
func (db *DB) Meta(ctx context.Context, key string) (string, error) {
	var v string
	err := db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return v, err
}

type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// SetMeta writes a meta value.
func (db *DB) SetMeta(ctx context.Context, key, value string) error {
	return setMeta(ctx, db, key, value)
}

func setMeta(ctx context.Context, x execer, key, value string) error {
	_, err := x.ExecContext(ctx, `INSERT INTO meta(key, value) VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, value)
	return err
}

// MetaInt returns a meta value as an integer, 0 when absent.
func (db *DB) MetaInt(ctx context.Context, key string) (int, error) {
	s, err := db.Meta(ctx, key)
	if err != nil || s == "" {
		return 0, err
	}
	return strconv.Atoi(s)
}

// Synced reports whether a list pass has completed.
func (db *DB) Synced(ctx context.Context) (bool, error) {
	v, err := db.Meta(ctx, "last_list_ok_at")
	return v != "", err
}

// RequireSynced returns NotSynced when no list pass has completed.
func (db *DB) RequireSynced(ctx context.Context) error {
	ok, err := db.Synced(ctx)
	if err != nil {
		return err
	}
	if !ok {
		return apperr.New(apperr.NotSynced, "The local database has no completed sync.").WithHint("Run: gh stars sync")
	}
	return nil
}
