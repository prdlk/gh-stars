package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/prdlk/gh-stars/internal/clock"
)

// Lang is one language of a repository.
type Lang struct {
	Name  string `json:"name"`
	Bytes int64  `json:"bytes"`
}

// HydrateTarget is a repository the hydrate phase must read.
type HydrateTarget struct {
	ID         int64
	NodeID     string
	Owner      string
	Name       string
	NeedReadme bool
	ReadmeSHA  string
	ReadmeETag string
}

// HydrateTargets selects the starred repositories whose details or README are
// missing or older than their last push, details older than 30 days, or all with full.
func (db *DB) HydrateTargets(ctx context.Context, now time.Time, full, noReadme bool) ([]HydrateTarget, error) {
	cutoff := clock.Stamp(now.Add(-30 * 24 * time.Hour))
	rows, err := db.QueryContext(ctx, `
		SELECT r.id, r.node_id, r.owner, r.name,
		  (?1 = 0 AND (?2 = 1 OR m.repo_id IS NULL OR m.fetched_pushed_at IS NOT r.pushed_at)) AS need_readme,
		  COALESCE(m.sha, ''), COALESCE(m.etag, '')
		FROM repos r LEFT JOIN readmes m ON m.repo_id = r.id
		WHERE r.unstarred_at IS NULL AND (
		  ?2 = 1 OR r.detail_synced_at IS NULL OR r.detail_pushed_at IS NOT r.pushed_at OR r.detail_synced_at < ?3
		  OR (?1 = 0 AND (m.repo_id IS NULL OR m.fetched_pushed_at IS NOT r.pushed_at)))
		ORDER BY r.id`, b2i(noReadme), b2i(full), cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []HydrateTarget
	for rows.Next() {
		var t HydrateTarget
		if err := rows.Scan(&t.ID, &t.NodeID, &t.Owner, &t.Name, &t.NeedReadme, &t.ReadmeSHA, &t.ReadmeETag); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// DetailWrite is what a hydrate result stores on a repository.
type DetailWrite struct {
	PrimaryLanguage *string
	Languages       []Lang
	ReleaseTag      *string
	ReleaseAt       *string
	DefaultBranch   *string
	LastCommitAt    *string
}

// ReadmeWrite is a README to store. With NotModified only the fetch time moves.
type ReadmeWrite struct {
	Status      string // ok, missing, binary
	Path        string
	SHA         string
	ETag        string
	Text        string
	Excerpt     string
	ByteSize    int64
	Truncated   bool
	NotModified bool
}

// ApplyHydrate stores one repository's details and README in one transaction.
// changed reports whether the README content (its SHA or status) changed.
func (db *DB) ApplyHydrate(ctx context.Context, repoID int64, d DetailWrite, rm *ReadmeWrite, now time.Time) (changed bool, err error) {
	ts := clock.Stamp(now)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	langs := d.Languages
	if langs == nil {
		langs = []Lang{}
	}
	lj, _ := json.Marshal(langs)
	if _, err := tx.ExecContext(ctx, `UPDATE repos SET primary_language = ?, languages_json = ?, release_tag = ?,
		release_at = ?, default_branch = COALESCE(?, default_branch), last_commit_at = ?,
		detail_synced_at = ?, detail_pushed_at = pushed_at WHERE id = ?`,
		d.PrimaryLanguage, string(lj), d.ReleaseTag, d.ReleaseAt, d.DefaultBranch, d.LastCommitAt, ts, repoID); err != nil {
		return false, err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM repo_languages WHERE repo_id = ?`, repoID); err != nil {
		return false, err
	}
	for _, l := range d.Languages {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO repo_languages(repo_id, language, bytes) VALUES (?, ?, ?)`,
			repoID, l.Name, l.Bytes); err != nil {
			return false, err
		}
	}
	if rm != nil {
		if changed, err = writeReadme(ctx, tx, repoID, rm, ts); err != nil {
			return false, err
		}
	}
	return changed, tx.Commit()
}

// WriteReadme stores a README outside a hydrate, for fetch --refresh.
func (db *DB) WriteReadme(ctx context.Context, repoID int64, rm *ReadmeWrite, now time.Time) (bool, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	changed, err := writeReadme(ctx, tx, repoID, rm, clock.Stamp(now))
	if err != nil {
		return false, err
	}
	return changed, tx.Commit()
}

func writeReadme(ctx context.Context, tx *sql.Tx, repoID int64, rm *ReadmeWrite, ts string) (bool, error) {
	var oldSHA, oldStatus string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(sha, ''), status FROM readmes WHERE repo_id = ?`, repoID).Scan(&oldSHA, &oldStatus)
	exists := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}
	if exists && (rm.NotModified || (oldSHA == rm.SHA && oldStatus == rm.Status)) {
		_, err := tx.ExecContext(ctx, `UPDATE readmes SET fetched_at = ?,
			fetched_pushed_at = (SELECT pushed_at FROM repos WHERE id = ?),
			etag = COALESCE(NULLIF(?, ''), etag), path = COALESCE(NULLIF(?, ''), path) WHERE repo_id = ?`,
			ts, repoID, rm.ETag, rm.Path, repoID)
		return false, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO readmes(repo_id, status, path, sha, etag, text, excerpt, byte_size,
		is_truncated, fetched_at, fetched_pushed_at)
		VALUES (?1, ?2, NULLIF(?3, ''), NULLIF(?4, ''), NULLIF(?5, ''), ?6, ?7, ?8, ?9, ?10, (SELECT pushed_at FROM repos WHERE id = ?1))
		ON CONFLICT(repo_id) DO UPDATE SET status = excluded.status, path = excluded.path, sha = excluded.sha,
		  etag = excluded.etag, text = excluded.text, excerpt = excluded.excerpt, byte_size = excluded.byte_size,
		  is_truncated = excluded.is_truncated, fetched_at = excluded.fetched_at,
		  fetched_pushed_at = excluded.fetched_pushed_at`,
		repoID, rm.Status, rm.Path, rm.SHA, rm.ETag, rm.Text, rm.Excerpt, rm.ByteSize, b2i(rm.Truncated), ts)
	return true, err
}

// MarkGone marks repositories whose node no longer resolves as removed.
func (db *DB) MarkGone(ctx context.Context, repoIDs []int64, now time.Time) error {
	ts := clock.Stamp(now)
	for _, id := range repoIDs {
		if _, err := db.ExecContext(ctx, `UPDATE repos SET unstarred_at = ? WHERE id = ? AND unstarred_at IS NULL`, ts, id); err != nil {
			return err
		}
	}
	return nil
}

// Excerpts returns (repo id, readme text) for every README, for re-cleaning.
func (db *DB) ReadmeTexts(ctx context.Context) (map[int64]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT repo_id, text FROM readmes WHERE status = 'ok'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var t string
		if err := rows.Scan(&id, &t); err != nil {
			return nil, err
		}
		out[id] = t
	}
	return out, rows.Err()
}

// SetExcerpts rewrites excerpts and records the cleaner version in one transaction.
func (db *DB) SetExcerpts(ctx context.Context, ex map[int64]string, cleanerVersion int) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	st, err := tx.PrepareContext(ctx, `UPDATE readmes SET excerpt = ? WHERE repo_id = ?`)
	if err != nil {
		return err
	}
	defer st.Close()
	for id, e := range ex {
		if _, err := st.ExecContext(ctx, e, id); err != nil {
			return err
		}
	}
	if err := setMeta(ctx, tx, "cleaner_version", itoa(cleanerVersion)); err != nil {
		return err
	}
	return tx.Commit()
}

// RepoFields are the list-pass fields fetch --refresh rewrites.
type RepoFields struct {
	NameWithOwner, Owner, Name, URL string
	Description, Homepage           *string
	Stars, Forks                    int
	Topics                          []string
	License                         *string
	Archived, Fork, Private         bool
	PushedAt                        *string
}

// UpdateRepoFields rewrites the list-pass fields of one repository and its topics.
func (db *DB) UpdateRepoFields(ctx context.Context, repoID int64, f RepoFields) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE repos SET name_with_owner = ?, owner = ?, name = ?, url = ?,
		description = ?, homepage_url = ?, stargazer_count = ?, fork_count = ?, topics_text = ?, license_spdx = ?,
		is_archived = ?, is_fork = ?, is_private = ?, pushed_at = ? WHERE id = ?`,
		f.NameWithOwner, f.Owner, f.Name, f.URL, f.Description, f.Homepage, f.Stars, f.Forks,
		strings.Join(f.Topics, " "), f.License, b2i(f.Archived), b2i(f.Fork), b2i(f.Private), f.PushedAt, repoID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM repo_topics WHERE repo_id = ?`, repoID); err != nil {
		return err
	}
	for _, t := range f.Topics {
		if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO repo_topics(repo_id, topic) VALUES (?, ?)`, repoID, t); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// Activity computes the activity level the way repos_v does, for rows that are not stored.
func Activity(archived bool, lastCommitAt, pushedAt *string, now time.Time) string {
	if archived {
		return "archived"
	}
	ref := lastCommitAt
	if ref == nil {
		ref = pushedAt
	}
	if ref == nil {
		return "unknown"
	}
	t, err := time.Parse(time.RFC3339, *ref)
	if err != nil {
		return "unknown"
	}
	days := now.Sub(t).Hours() / 24
	switch {
	case days <= 30:
		return "active"
	case days <= 180:
		return "maintained"
	case days <= 540:
		return "slow"
	}
	return "dormant"
}
