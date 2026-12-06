package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/prdlk/gh-stars/internal/clock"
)

// ListItem is one repository from the REST star list, already normalized:
// empty description and homepage are nil.
type ListItem struct {
	NodeID        string
	DatabaseID    int64
	NameWithOwner string
	Owner         string
	Name          string
	URL           string
	Description   *string
	Homepage      *string
	StarredAt     string
	Stars         int
	Forks         int
	Language      *string
	Topics        []string
	License       *string
	Archived      bool
	Fork          bool
	Private       bool
	DefaultBranch *string
	CreatedAt     *string
	PushedAt      *string
}

// SyncRun is a row of sync_runs.
type SyncRun struct {
	ID           int64
	Trigger      string
	Status       string
	Phase        string
	StartedAt    string
	FinishedAt   *string
	ListNextPage int
	RunCounts
	ErrorCode    *string
	ErrorMessage *string
}

// RunCounts are the counters of a run. AddRunCounts adds them.
type RunCounts struct {
	Seen, Added, Restarred, Unstarred int
	Hydrated, HydrateFailed           int
	ReadmesFetched, ReadmesChanged    int
	RequestsREST, RequestsGraphQL     int
}

const runCols = `id, trigger, status, phase, started_at, finished_at, list_next_page, seen, added, restarred,
	unstarred, hydrated, hydrate_failed, readmes_fetched, readmes_changed, requests_rest, requests_graphql,
	error_code, error_message`

func scanRun(row interface{ Scan(...any) error }) (SyncRun, error) {
	var r SyncRun
	err := row.Scan(&r.ID, &r.Trigger, &r.Status, &r.Phase, &r.StartedAt, &r.FinishedAt, &r.ListNextPage,
		&r.Seen, &r.Added, &r.Restarred, &r.Unstarred, &r.Hydrated, &r.HydrateFailed, &r.ReadmesFetched,
		&r.ReadmesChanged, &r.RequestsREST, &r.RequestsGraphQL, &r.ErrorCode, &r.ErrorMessage)
	return r, err
}

// LastRun returns the newest sync run, or nil.
func (db *DB) LastRun(ctx context.Context) (*SyncRun, error) {
	r, err := scanRun(db.QueryRowContext(ctx, `SELECT `+runCols+` FROM sync_runs ORDER BY id DESC LIMIT 1`))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &r, nil
}

// Run returns one sync run.
func (db *DB) Run(ctx context.Context, id int64) (SyncRun, error) {
	return scanRun(db.QueryRowContext(ctx, `SELECT `+runCols+` FROM sync_runs WHERE id = ?`, id))
}

// StartRun resumes the newest run when it stopped in the list phase less than
// six hours ago, or inserts a new run. The run id is the generation.
func (db *DB) StartRun(ctx context.Context, trigger string, now time.Time) (SyncRun, bool, error) {
	last, err := db.LastRun(ctx)
	if err != nil {
		return SyncRun{}, false, err
	}
	if last != nil && (last.Status == "running" || last.Status == "failed") && last.Phase == "list" {
		if started, err := time.Parse(time.RFC3339, last.StartedAt); err == nil && now.Sub(started) < 6*time.Hour {
			if _, err := db.ExecContext(ctx, `UPDATE sync_runs SET status = 'running', trigger = ?, finished_at = NULL,
				error_code = NULL, error_message = NULL WHERE id = ?`, trigger, last.ID); err != nil {
				return SyncRun{}, false, err
			}
			r, err := db.Run(ctx, last.ID)
			return r, true, err
		}
	}
	res, err := db.ExecContext(ctx, `INSERT INTO sync_runs(trigger, status, phase, started_at) VALUES (?, 'running', 'list', ?)`,
		trigger, clock.Stamp(now))
	if err != nil {
		return SyncRun{}, false, err
	}
	id, _ := res.LastInsertId()
	r, err := db.Run(ctx, id)
	return r, false, err
}

// SetPhase records the phase of a run.
func (db *DB) SetPhase(ctx context.Context, runID int64, phase string) error {
	_, err := db.ExecContext(ctx, `UPDATE sync_runs SET phase = ? WHERE id = ?`, phase, runID)
	return err
}

func addRunCounts(ctx context.Context, x execer, runID int64, c RunCounts) error {
	_, err := x.ExecContext(ctx, `UPDATE sync_runs SET seen = seen + ?, added = added + ?, restarred = restarred + ?,
		unstarred = unstarred + ?, hydrated = hydrated + ?, hydrate_failed = hydrate_failed + ?,
		readmes_fetched = readmes_fetched + ?, readmes_changed = readmes_changed + ?,
		requests_rest = requests_rest + ?, requests_graphql = requests_graphql + ? WHERE id = ?`,
		c.Seen, c.Added, c.Restarred, c.Unstarred, c.Hydrated, c.HydrateFailed, c.ReadmesFetched, c.ReadmesChanged,
		c.RequestsREST, c.RequestsGraphQL, runID)
	return err
}

// AddRunCounts adds c to the counters of a run.
func (db *DB) AddRunCounts(ctx context.Context, runID int64, c RunCounts) error {
	return addRunCounts(ctx, db, runID, c)
}

// FinishRun records the end of a run.
func (db *DB) FinishRun(ctx context.Context, runID int64, status, phase, errCode, errMsg string, now time.Time) error {
	_, err := db.ExecContext(ctx, `UPDATE sync_runs SET status = ?, phase = ?, finished_at = ?,
		error_code = NULLIF(?, ''), error_message = NULLIF(?, '') WHERE id = ?`,
		status, phase, clock.Stamp(now), errCode, errMsg, runID)
	return err
}

// ApplyListPage stores one page of the star list in one transaction and moves
// the run's list cursor past it.
func (db *DB) ApplyListPage(ctx context.Context, runID int64, page int, items []ListItem, now time.Time) (RunCounts, error) {
	var c RunCounts
	ts := clock.Stamp(now)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return c, err
	}
	defer tx.Rollback()
	prev, err := tx.PrepareContext(ctx, `SELECT id, topics_text, unstarred_at IS NOT NULL FROM repos WHERE node_id = ?`)
	if err != nil {
		return c, err
	}
	defer prev.Close()
	up, err := tx.PrepareContext(ctx, `INSERT INTO repos(node_id, database_id, name_with_owner, owner, name, url,
		description, homepage_url, starred_at, stargazer_count, fork_count, primary_language, topics_text,
		license_spdx, is_archived, is_fork, is_private, default_branch, created_at, pushed_at,
		first_seen_at, synced_at, sync_gen)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(node_id) DO UPDATE SET database_id = excluded.database_id,
		  name_with_owner = excluded.name_with_owner, owner = excluded.owner, name = excluded.name,
		  url = excluded.url, description = excluded.description, homepage_url = excluded.homepage_url,
		  starred_at = excluded.starred_at, stargazer_count = excluded.stargazer_count,
		  fork_count = excluded.fork_count, primary_language = excluded.primary_language,
		  topics_text = excluded.topics_text, license_spdx = excluded.license_spdx,
		  is_archived = excluded.is_archived, is_fork = excluded.is_fork, is_private = excluded.is_private,
		  default_branch = excluded.default_branch, created_at = excluded.created_at,
		  pushed_at = excluded.pushed_at, synced_at = excluded.synced_at, sync_gen = excluded.sync_gen,
		  unstarred_at = NULL
		RETURNING id`)
	if err != nil {
		return c, err
	}
	defer up.Close()
	delTopics, err := tx.PrepareContext(ctx, `DELETE FROM repo_topics WHERE repo_id = ?`)
	if err != nil {
		return c, err
	}
	defer delTopics.Close()
	addTopic, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO repo_topics(repo_id, topic) VALUES (?, ?)`)
	if err != nil {
		return c, err
	}
	defer addTopic.Close()

	for _, it := range items {
		topics := strings.Join(it.Topics, " ")
		var (
			oldID     int64
			oldTopics string
			wasUnstar bool
		)
		err := prev.QueryRowContext(ctx, it.NodeID).Scan(&oldID, &oldTopics, &wasUnstar)
		isNew := errors.Is(err, sql.ErrNoRows)
		if err != nil && !isNew {
			return c, err
		}
		var id int64
		if err := up.QueryRowContext(ctx, it.NodeID, it.DatabaseID, it.NameWithOwner, it.Owner, it.Name, it.URL,
			it.Description, it.Homepage, it.StarredAt, it.Stars, it.Forks, it.Language, topics, it.License,
			b2i(it.Archived), b2i(it.Fork), b2i(it.Private), it.DefaultBranch, it.CreatedAt, it.PushedAt,
			ts, ts, runID).Scan(&id); err != nil {
			return c, err
		}
		c.Seen++
		switch {
		case isNew:
			c.Added++
		case wasUnstar:
			c.Restarred++
		}
		if isNew || oldTopics != topics {
			if _, err := delTopics.ExecContext(ctx, id); err != nil {
				return c, err
			}
			for _, t := range it.Topics {
				if _, err := addTopic.ExecContext(ctx, id, t); err != nil {
					return c, err
				}
			}
		}
	}
	if err := addRunCounts(ctx, tx, runID, c); err != nil {
		return c, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE sync_runs SET list_next_page = ? WHERE id = ?`, page+1, runID); err != nil {
		return c, err
	}
	return c, tx.Commit()
}

// ListDone records a completed list pass.
func (db *DB) ListDone(ctx context.Context, now time.Time) error {
	return db.SetMeta(ctx, "last_list_ok_at", clock.Stamp(now))
}

// Unverified returns the node IDs of starred rows the list pass of gen did not return.
func (db *DB) Unverified(ctx context.Context, gen int64) ([]string, error) {
	return queryStrings(ctx, db, `SELECT node_id FROM repos WHERE unstarred_at IS NULL AND sync_gen < ? ORDER BY id`, gen)
}

// ApplyStarredState marks the ids that are not starred (absent from state, or
// false) as removed, and moves the starred ones to gen. It returns the number removed.
func (db *DB) ApplyStarredState(ctx context.Context, gen int64, ids []string, state map[string]bool, now time.Time) (int, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	removed := 0
	ts := clock.Stamp(now)
	for _, id := range ids {
		if state[id] {
			if _, err := tx.ExecContext(ctx, `UPDATE repos SET sync_gen = ? WHERE node_id = ?`, gen, id); err != nil {
				return 0, err
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, `UPDATE repos SET unstarred_at = ? WHERE node_id = ?`, ts, id); err != nil {
			return 0, err
		}
		removed++
	}
	if err := addRunCounts(ctx, tx, gen, RunCounts{Unstarred: removed}); err != nil {
		return 0, err
	}
	return removed, tx.Commit()
}

func queryStrings(ctx context.Context, db *DB, q string, args ...any) ([]string, error) {
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
