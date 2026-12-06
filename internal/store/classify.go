package store

import (
	"context"
	"strings"
	"time"

	"github.com/prdlk/gh-stars/internal/clock"
)

// ClassifyInput is what the classifier reads about one repository.
type ClassifyInput struct {
	ID              int64
	NameWithOwner   string
	Description     *string
	TopicsText      string
	PrimaryLanguage *string
	LanguagesJSON   string
	Excerpt         string
	ReadmeSHA       *string
	Method          *string // nil when never classified
	PrimaryCategory *string
	PrimaryDomain   *string
}

// Topics splits TopicsText.
func (c *ClassifyInput) Topics() []string { return strings.Fields(c.TopicsText) }

// ScopeOptions select the repositories of a classify run (PLAN.md section 6, Scope).
type ScopeOptions struct {
	All bool
	// WithNullPrimary adds classified repositories that still lack a primary
	// slug on one axis; engine runs use it so they finish what the rules left.
	WithNullPrimary bool
	Limit           int
}

// ClassifyScope returns the starred repositories in scope, in id order.
func (db *DB) ClassifyScope(ctx context.Context, o ScopeOptions) ([]ClassifyInput, error) {
	vv, err := db.VocabVersion(ctx)
	if err != nil {
		return nil, err
	}
	q := `SELECT r.id, r.name_with_owner, r.description, r.topics_text, r.primary_language, r.languages_json,
		  COALESCE(m.excerpt, ''), m.sha, c.method, r.primary_category, r.primary_domain
		FROM repos r
		LEFT JOIN readmes m ON m.repo_id = r.id
		LEFT JOIN classifications c ON c.repo_id = r.id
		WHERE r.unstarred_at IS NULL AND (?1 = 1 OR c.repo_id IS NULL OR c.readme_sha IS NOT m.sha
		  OR ((r.primary_category = 'other' OR r.primary_domain = 'other') AND c.vocab_version < ?2)
		  OR (?3 = 1 AND (r.primary_category IS NULL OR r.primary_domain IS NULL)))
		ORDER BY r.id`
	args := []any{b2i(o.All), vv, b2i(o.WithNullPrimary)}
	if o.Limit > 0 {
		q += ` LIMIT ?4`
		args = append(args, o.Limit)
	}
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ClassifyInput
	for rows.Next() {
		var c ClassifyInput
		if err := rows.Scan(&c.ID, &c.NameWithOwner, &c.Description, &c.TopicsText, &c.PrimaryLanguage,
			&c.LanguagesJSON, &c.Excerpt, &c.ReadmeSHA, &c.Method, &c.PrimaryCategory, &c.PrimaryDomain); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Labels are the slugs of one repository; an empty primary leaves that axis unclassified.
type Labels struct {
	Category   string
	Categories []string // secondary
	Domain     string
	Domains    []string // secondary
}

// Empty reports whether no axis has a primary slug.
func (l Labels) Empty() bool { return l.Category == "" && l.Domain == "" }

// ClassWrite is one classification result to store.
type ClassWrite struct {
	RepoID        int64
	Labels        Labels
	Clear         bool // remove labels and provenance instead
	Method        string
	Engine        string
	Model         string
	PromptVersion int
	RulesVersion  int
	VocabVersion  int
	ReadmeSHA     *string
}

func nullStr(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func nullInt(n int) any {
	if n == 0 {
		return nil
	}
	return n
}

// WriteClassifications stores results in one transaction with prepared statements.
func (db *DB) WriteClassifications(ctx context.Context, ws []ClassWrite, now time.Time) error {
	if len(ws) == 0 {
		return nil
	}
	ts := clock.Stamp(now)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	del, err := tx.PrepareContext(ctx, `DELETE FROM repo_labels WHERE repo_id = ?`)
	if err != nil {
		return err
	}
	defer del.Close()
	add, err := tx.PrepareContext(ctx, `INSERT OR IGNORE INTO repo_labels(repo_id, axis, slug, is_primary) VALUES (?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer add.Close()
	prim, err := tx.PrepareContext(ctx, `UPDATE repos SET primary_category = ?, primary_domain = ? WHERE id = ?`)
	if err != nil {
		return err
	}
	defer prim.Close()
	prov, err := tx.PrepareContext(ctx, `INSERT INTO classifications(repo_id, method, engine, model, prompt_version,
		rules_version, vocab_version, readme_sha, classified_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(repo_id) DO UPDATE SET method = excluded.method, engine = excluded.engine, model = excluded.model,
		  prompt_version = excluded.prompt_version, rules_version = excluded.rules_version,
		  vocab_version = excluded.vocab_version, readme_sha = excluded.readme_sha, classified_at = excluded.classified_at`)
	if err != nil {
		return err
	}
	defer prov.Close()
	unprov, err := tx.PrepareContext(ctx, `DELETE FROM classifications WHERE repo_id = ?`)
	if err != nil {
		return err
	}
	defer unprov.Close()

	for _, w := range ws {
		if _, err := del.ExecContext(ctx, w.RepoID); err != nil {
			return err
		}
		if w.Clear {
			if _, err := prim.ExecContext(ctx, nil, nil, w.RepoID); err != nil {
				return err
			}
			if _, err := unprov.ExecContext(ctx, w.RepoID); err != nil {
				return err
			}
			continue
		}
		l := w.Labels
		for _, ax := range []struct {
			axis    string
			primary string
			second  []string
		}{{AxisCategory, l.Category, l.Categories}, {AxisDomain, l.Domain, l.Domains}} {
			if ax.primary == "" {
				continue
			}
			if _, err := add.ExecContext(ctx, w.RepoID, ax.axis, ax.primary, 1); err != nil {
				return err
			}
			for _, s := range ax.second {
				if _, err := add.ExecContext(ctx, w.RepoID, ax.axis, s, 0); err != nil {
					return err
				}
			}
		}
		if _, err := prim.ExecContext(ctx, nullStr(l.Category), nullStr(l.Domain), w.RepoID); err != nil {
			return err
		}
		if _, err := prov.ExecContext(ctx, w.RepoID, w.Method, nullStr(w.Engine), nullStr(w.Model), nullInt(w.PromptVersion),
			nullInt(w.RulesVersion), w.VocabVersion, w.ReadmeSHA, ts); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ProposeSlug stores a proposed slug; it returns false when the slug exists.
func (db *DB) ProposeSlug(ctx context.Context, e VocabEntry, now time.Time) (bool, error) {
	res, err := db.ExecContext(ctx, `INSERT OR IGNORE INTO vocab(axis, slug, definition, status, source, created_at)
		VALUES (?, ?, ?, 'proposed', 'llm', ?)`, e.Axis, e.Slug, e.Definition, clock.Stamp(now))
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// AcceptSlugs activates proposed slugs ("all" = every proposed slug) and raises
// vocab_version once. It returns the slugs activated.
func (db *DB) AcceptSlugs(ctx context.Context, slugs []string) ([]string, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var accepted []string
	all := len(slugs) == 1 && slugs[0] == "all"
	rows, err := tx.QueryContext(ctx, `SELECT axis, slug FROM vocab WHERE status = 'proposed' ORDER BY axis, slug`)
	if err != nil {
		return nil, err
	}
	type key struct{ axis, slug string }
	var keys []key
	for rows.Next() {
		var k key
		if err := rows.Scan(&k.axis, &k.slug); err != nil {
			rows.Close()
			return nil, err
		}
		for _, s := range slugs {
			if all || s == k.slug || s == k.axis+"/"+k.slug {
				keys = append(keys, k)
				break
			}
		}
	}
	rows.Close()
	for _, k := range keys {
		if _, err := tx.ExecContext(ctx, `UPDATE vocab SET status = 'active' WHERE axis = ? AND slug = ?`, k.axis, k.slug); err != nil {
			return nil, err
		}
		accepted = append(accepted, k.axis+"/"+k.slug)
	}
	if len(accepted) > 0 {
		if err := bumpVocabVersion(ctx, tx); err != nil {
			return nil, err
		}
	}
	return accepted, tx.Commit()
}

// RetireSlugs retires non-seed slugs, removes the labels and provenance of the
// repositories that used them, and raises vocab_version once.
func (db *DB) RetireSlugs(ctx context.Context, slugs []string) ([]string, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var retired []string
	for _, s := range slugs {
		axis, slug, ok := strings.Cut(s, "/")
		if !ok {
			axis, slug = "", s
		}
		rows, err := tx.QueryContext(ctx, `SELECT axis, slug FROM vocab WHERE slug = ? AND (? = '' OR axis = ?)
			AND source != 'seed' AND status != 'retired'`, slug, axis, axis)
		if err != nil {
			return nil, err
		}
		type key struct{ axis, slug string }
		var keys []key
		for rows.Next() {
			var k key
			if err := rows.Scan(&k.axis, &k.slug); err != nil {
				rows.Close()
				return nil, err
			}
			keys = append(keys, k)
		}
		rows.Close()
		for _, k := range keys {
			stmts := []string{
				`DELETE FROM classifications WHERE repo_id IN (SELECT repo_id FROM repo_labels WHERE axis = ?1 AND slug = ?2)`,
				`UPDATE repos SET primary_category = NULL, primary_domain = NULL
				   WHERE id IN (SELECT repo_id FROM repo_labels WHERE axis = ?1 AND slug = ?2)`,
				`DELETE FROM repo_labels WHERE repo_id IN (SELECT repo_id FROM repo_labels WHERE axis = ?1 AND slug = ?2)`,
				`UPDATE vocab SET status = 'retired' WHERE axis = ?1 AND slug = ?2`,
			}
			for _, q := range stmts {
				if _, err := tx.ExecContext(ctx, q, k.axis, k.slug); err != nil {
					return nil, err
				}
			}
			retired = append(retired, k.axis+"/"+k.slug)
		}
	}
	if len(retired) > 0 {
		if err := bumpVocabVersion(ctx, tx); err != nil {
			return nil, err
		}
	}
	return retired, tx.Commit()
}

// TopTopics returns the n most frequent topics of starred repositories.
func (db *DB) TopTopics(ctx context.Context, n int) ([]FacetValue, error) {
	return db.Facet(ctx, "topic", n)
}

// DiscoverSample returns up to n starred repositories whose primary slug is
// NULL or other, for classify --discover.
func (db *DB) DiscoverSample(ctx context.Context, n int) ([]ClassifyInput, error) {
	rows, err := db.QueryContext(ctx, `SELECT r.id, r.name_with_owner, r.description, r.topics_text
		FROM repos r WHERE r.unstarred_at IS NULL AND (r.primary_category IS NULL OR r.primary_domain IS NULL
		  OR r.primary_category = 'other' OR r.primary_domain = 'other')
		ORDER BY r.starred_at DESC, r.id LIMIT ?`, n)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ClassifyInput
	for rows.Next() {
		var c ClassifyInput
		if err := rows.Scan(&c.ID, &c.NameWithOwner, &c.Description, &c.TopicsText); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
