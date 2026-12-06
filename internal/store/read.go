package store

import (
	"context"
	"encoding/json"
	"strings"
)

// Repo is a row of repos_v with the fields read commands output.
type Repo struct {
	ID              int64
	NodeID          string
	DatabaseID      *int64
	NameWithOwner   string
	Owner           string
	Name            string
	URL             string
	Description     *string
	HomepageURL     *string
	StarredAt       string
	StargazerCount  int
	ForkCount       int
	PrimaryLanguage *string
	LanguagesJSON   string
	TopicsText      string
	LicenseSPDX     *string
	IsArchived      bool
	IsFork          bool
	IsPrivate       bool
	DefaultBranch   *string
	CreatedAt       *string
	PushedAt        *string
	LastCommitAt    *string
	ReleaseTag      *string
	ReleaseAt       *string
	PrimaryCategory *string
	PrimaryDomain   *string
	FirstSeenAt     string
	SyncedAt        string
	UnstarredAt     *string
	Activity        string

	// Set by queries that compute them.
	Score   float64
	Snippet *string
	// Set by LoadLabels; primary first.
	Categories []string
	Domains    []string
}

// RepoCols selects a Repo from repos_v aliased r, in ScanRepo order.
const RepoCols = `r.id, r.node_id, r.database_id, r.name_with_owner, r.owner, r.name, r.url, r.description,
	r.homepage_url, r.starred_at, r.stargazer_count, r.fork_count, r.primary_language, r.languages_json,
	r.topics_text, r.license_spdx, r.is_archived, r.is_fork, r.is_private, r.default_branch, r.created_at,
	r.pushed_at, r.last_commit_at, r.release_tag, r.release_at, r.primary_category, r.primary_domain,
	r.first_seen_at, r.synced_at, r.unstarred_at, r.activity`

// ScanRepo scans RepoCols followed by extra destinations.
func ScanRepo(row interface{ Scan(...any) error }, extra ...any) (Repo, error) {
	var r Repo
	dest := []any{&r.ID, &r.NodeID, &r.DatabaseID, &r.NameWithOwner, &r.Owner, &r.Name, &r.URL, &r.Description,
		&r.HomepageURL, &r.StarredAt, &r.StargazerCount, &r.ForkCount, &r.PrimaryLanguage, &r.LanguagesJSON,
		&r.TopicsText, &r.LicenseSPDX, &r.IsArchived, &r.IsFork, &r.IsPrivate, &r.DefaultBranch, &r.CreatedAt,
		&r.PushedAt, &r.LastCommitAt, &r.ReleaseTag, &r.ReleaseAt, &r.PrimaryCategory, &r.PrimaryDomain,
		&r.FirstSeenAt, &r.SyncedAt, &r.UnstarredAt, &r.Activity}
	err := row.Scan(append(dest, extra...)...)
	return r, err
}

// Topics returns the repository's topics.
func (r *Repo) Topics() []string {
	if r.TopicsText == "" {
		return []string{}
	}
	return strings.Fields(r.TopicsText)
}

// Languages returns the languages by size, largest first.
func (r *Repo) Languages() []Lang {
	out := []Lang{}
	_ = json.Unmarshal([]byte(r.LanguagesJSON), &out)
	return out
}

// LoadLabels fills Categories and Domains, primary first.
func (db *DB) LoadLabels(ctx context.Context, repos []Repo) error {
	if len(repos) == 0 {
		return nil
	}
	idx := make(map[int64]int, len(repos))
	args := make([]any, len(repos))
	ph := make([]string, len(repos))
	for i := range repos {
		idx[repos[i].ID] = i
		args[i] = repos[i].ID
		ph[i] = "?"
		repos[i].Categories, repos[i].Domains = []string{}, []string{}
	}
	rows, err := db.QueryContext(ctx, `SELECT repo_id, axis, slug FROM repo_labels WHERE repo_id IN (`+
		strings.Join(ph, ",")+`) ORDER BY repo_id, axis, is_primary DESC, slug`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var axis, slug string
		if err := rows.Scan(&id, &axis, &slug); err != nil {
			return err
		}
		r := &repos[idx[id]]
		if axis == AxisCategory {
			r.Categories = append(r.Categories, slug)
		} else {
			r.Domains = append(r.Domains, slug)
		}
	}
	return rows.Err()
}

// RepoByName returns the stored repository with that owner/name, or nil.
func (db *DB) RepoByName(ctx context.Context, nameWithOwner string) (*Repo, error) {
	rows, err := db.QueryContext(ctx, `SELECT `+RepoCols+` FROM repos_v r WHERE r.name_with_owner = ?
		ORDER BY r.unstarred_at IS NOT NULL, r.id LIMIT 1`, nameWithOwner)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	r, err := ScanRepo(rows)
	if err != nil {
		return nil, err
	}
	return &r, rows.Close()
}

// StoredReadme is a row of readmes.
type StoredReadme struct {
	Status    string
	Path      *string
	SHA       *string
	ETag      *string
	Text      string
	Excerpt   string
	Truncated bool
}

// Readme returns the stored README of a repository, or nil.
func (db *DB) Readme(ctx context.Context, repoID int64) (*StoredReadme, error) {
	rows, err := db.QueryContext(ctx, `SELECT status, path, sha, etag, text, excerpt, is_truncated FROM readmes WHERE repo_id = ?`, repoID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var m StoredReadme
	if err := rows.Scan(&m.Status, &m.Path, &m.SHA, &m.ETag, &m.Text, &m.Excerpt, &m.Truncated); err != nil {
		return nil, err
	}
	return &m, nil
}

// Classification is a row of classifications.
type Classification struct {
	Method        string  `json:"method"`
	Engine        *string `json:"engine"`
	Model         *string `json:"model"`
	PromptVersion *int    `json:"prompt_version"`
	VocabVersion  int     `json:"vocab_version"`
	ClassifiedAt  string  `json:"classified_at"`
}

// ClassificationOf returns the provenance of a repository's labels, or nil.
func (db *DB) ClassificationOf(ctx context.Context, repoID int64) (*Classification, error) {
	rows, err := db.QueryContext(ctx, `SELECT method, engine, model, prompt_version, vocab_version, classified_at
		FROM classifications WHERE repo_id = ?`, repoID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	if !rows.Next() {
		return nil, rows.Err()
	}
	var c Classification
	if err := rows.Scan(&c.Method, &c.Engine, &c.Model, &c.PromptVersion, &c.VocabVersion, &c.ClassifiedAt); err != nil {
		return nil, err
	}
	return &c, nil
}

// FacetValue is one value of a facet with its count.
type FacetValue struct {
	Value      *string `json:"value"`
	Count      int     `json:"count"`
	Definition *string `json:"definition,omitempty"`
}

// Facets is the list of facet axes in output order.
var Facets = []string{"category", "domain", "language", "topic", "license", "activity", "owner"}

// Facet counts the values of one axis over starred repositories. limit 0 means no limit.
func (db *DB) Facet(ctx context.Context, axis string, limit int) ([]FacetValue, error) {
	var q string
	switch axis {
	case AxisCategory, AxisDomain:
		q = `SELECT v.slug AS value, (SELECT count(*) FROM repo_labels l JOIN repos r ON r.id = l.repo_id
		       WHERE l.axis = v.axis AND l.slug = v.slug AND r.unstarred_at IS NULL) AS n, v.definition AS def
		     FROM vocab v WHERE v.axis = '` + axis + `' AND v.status = 'active'`
	case "language":
		q = `SELECT primary_language AS value, count(*) AS n, NULL AS def FROM repos WHERE unstarred_at IS NULL AND primary_language IS NOT NULL GROUP BY 1`
	case "topic":
		q = `SELECT t.topic AS value, count(*) AS n, NULL AS def FROM repo_topics t JOIN repos r ON r.id = t.repo_id WHERE r.unstarred_at IS NULL GROUP BY 1`
	case "license":
		q = `SELECT license_spdx AS value, count(*) AS n, NULL AS def FROM repos WHERE unstarred_at IS NULL GROUP BY 1`
	case "activity":
		q = `SELECT activity AS value, count(*) AS n, NULL AS def FROM repos_v WHERE unstarred_at IS NULL GROUP BY 1`
	case "owner":
		q = `SELECT owner AS value, count(*) AS n, NULL AS def FROM repos WHERE unstarred_at IS NULL GROUP BY 1`
	default:
		return nil, nil
	}
	q = `SELECT value, n, def FROM (` + q + `) ORDER BY n DESC, value IS NULL, value`
	if limit > 0 {
		q += ` LIMIT ` + itoa(limit)
	}
	rows, err := db.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []FacetValue{}
	for rows.Next() {
		var f FacetValue
		if err := rows.Scan(&f.Value, &f.Count, &f.Definition); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}
