// Package search turns filter flags and query text into SQL (PLAN.md section 5).
package search

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/prdlk/gh-stars/internal/apperr"
	"github.com/prdlk/gh-stars/internal/store"
)

// Filters are the flags shared by list and query. They combine with AND.
type Filters struct {
	Owner            string
	Lang             string
	Topics           []string
	Category         string
	Domain           string
	License          string
	Activity         string
	StarredAfter     string
	StarredBefore    string
	PushedAfter      string
	MinStars         int
	IncludeUnstarred bool
	// List is reserved for Star Lists (M9).
}

// Empty reports whether no filter is set.
func (f Filters) Empty() bool {
	return f.Owner == "" && f.Lang == "" && len(f.Topics) == 0 && f.Category == "" && f.Domain == "" &&
		f.License == "" && f.Activity == "" && f.StarredAfter == "" && f.StarredBefore == "" &&
		f.PushedAfter == "" && f.MinStars == 0 && !f.IncludeUnstarred
}

// Activities are the values of --activity.
var Activities = []string{"active", "maintained", "slow", "dormant", "archived", "unknown"}

func usage(format string, args ...any) error {
	return apperr.New(apperr.Usage, format, args...).WithHint("Run: gh stars facets")
}

// ParseDate accepts YYYY-MM-DD or RFC 3339 and returns the storage format.
func ParseDate(flag, s string) (string, error) {
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t.UTC().Format(time.RFC3339), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.UTC().Format(time.RFC3339), nil
	}
	return "", apperr.New(apperr.Usage, "--%s %q: use YYYY-MM-DD or RFC 3339.", flag, s)
}

// where returns the predicates over repos_v aliased r.
func (f Filters) where(ctx context.Context, db *store.DB) ([]string, []any, error) {
	var w []string
	var args []any
	if !f.IncludeUnstarred {
		w = append(w, "r.unstarred_at IS NULL")
	}
	if f.Owner != "" {
		w, args = append(w, "r.owner = ?"), append(args, f.Owner)
	}
	if f.Lang != "" {
		w, args = append(w, "r.primary_language = ?"), append(args, f.Lang)
	}
	for _, t := range f.Topics {
		w = append(w, "EXISTS (SELECT 1 FROM repo_topics t WHERE t.repo_id = r.id AND t.topic = ?)")
		args = append(args, t)
	}
	for _, ax := range []struct{ axis, val string }{{store.AxisCategory, f.Category}, {store.AxisDomain, f.Domain}} {
		if ax.val == "" {
			continue
		}
		if ax.val == "unclassified" {
			w = append(w, "r.primary_"+ax.axis+" IS NULL")
			continue
		}
		ok, err := db.IsActiveSlug(ctx, ax.axis, ax.val)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			return nil, nil, usage("--%s %q is not an active %s.", ax.axis, ax.val, ax.axis)
		}
		w = append(w, "EXISTS (SELECT 1 FROM repo_labels l WHERE l.repo_id = r.id AND l.axis = '"+ax.axis+"' AND l.slug = ?)")
		args = append(args, ax.val)
	}
	switch f.License {
	case "":
	case "none":
		w = append(w, "r.license_spdx IS NULL")
	default:
		w, args = append(w, "r.license_spdx = ?"), append(args, f.License)
	}
	if f.Activity != "" {
		valid := false
		for _, a := range Activities {
			valid = valid || a == f.Activity
		}
		if !valid {
			return nil, nil, apperr.New(apperr.Usage, "--activity %q: use one of %s.", f.Activity, strings.Join(Activities, ", "))
		}
		w, args = append(w, "r.activity = ?"), append(args, f.Activity)
	}
	for _, d := range []struct{ flag, val, pred string }{
		{"starred-after", f.StarredAfter, "r.starred_at >= ?"},
		{"starred-before", f.StarredBefore, "r.starred_at < ?"},
		{"pushed-after", f.PushedAfter, "r.pushed_at >= ?"},
	} {
		if d.val == "" {
			continue
		}
		v, err := ParseDate(d.flag, d.val)
		if err != nil {
			return nil, nil, err
		}
		w, args = append(w, d.pred), append(args, v)
	}
	if f.MinStars > 0 {
		w, args = append(w, "r.stargazer_count >= ?"), append(args, f.MinStars)
	}
	return w, args, nil
}

func and(w []string) string {
	if len(w) == 0 {
		return "1"
	}
	return strings.Join(w, " AND ")
}

// Sorts are the values of list --sort.
var Sorts = []string{"starred", "stars", "commit", "pushed", "name"}

func orderBy(field string, asc bool) (string, error) {
	col := map[string]string{
		"starred": "r.starred_at", "stars": "r.stargazer_count", "commit": "r.last_commit_at",
		"pushed": "r.pushed_at", "name": "r.name_with_owner",
	}[field]
	if col == "" {
		return "", apperr.New(apperr.Usage, "--sort %q: use one of %s.", field, strings.Join(Sorts, ", "))
	}
	dir := "DESC"
	if asc {
		dir = "ASC"
	}
	return fmt.Sprintf("%s IS NULL, %s %s, r.id", col, col, dir), nil
}

// Page is a page of results.
type Page struct {
	Total int
	Items []store.Repo
	// Query only.
	Mode  string
	Error string
}

// List returns starred repositories matching f, sorted.
func List(ctx context.Context, db *store.DB, f Filters, sortField string, asc bool, limit, offset int) (*Page, error) {
	w, args, err := f.where(ctx, db)
	if err != nil {
		return nil, err
	}
	ob, err := orderBy(sortField, asc)
	if err != nil {
		return nil, err
	}
	p := &Page{}
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM repos_v r WHERE `+and(w), args...).Scan(&p.Total); err != nil {
		return nil, err
	}
	q := `SELECT ` + store.RepoCols + ` FROM repos_v r WHERE ` + and(w) + ` ORDER BY ` + ob
	if limit > 0 {
		q += fmt.Sprintf(" LIMIT %d OFFSET %d", limit, offset)
	} else if offset > 0 {
		q += fmt.Sprintf(" LIMIT -1 OFFSET %d", offset)
	}
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		r, err := store.ScanRepo(rows)
		if err != nil {
			return nil, err
		}
		p.Items = append(p.Items, r)
	}
	return p, rows.Err()
}

// Columns are the FTS columns a query may name.
var Columns = []string{"name", "description", "topics", "readme"}

// Literal rewrites text as quoted terms (mode literal). It returns "" when no term remains.
func Literal(text string) string {
	var out []string
	for _, piece := range strings.Fields(text) {
		piece = strings.ReplaceAll(piece, `"`, "")
		if piece == "" {
			continue
		}
		if col, rest, ok := strings.Cut(piece, ":"); ok {
			isCol := false
			for _, c := range Columns {
				isCol = isCol || strings.EqualFold(c, col)
			}
			if isCol {
				if rest == "" {
					continue
				}
				out = append(out, strings.ToLower(col)+`:"`+rest+`"`)
				continue
			}
		}
		out = append(out, `"`+piece+`"`)
	}
	return strings.Join(out, " ")
}

// Query runs a ranked full-text search. text goes to FTS5 unchanged first; on
// an SQLite error it runs again in literal mode. With snippet false the
// snippet stage is skipped. Empty text lists by starred date.
func Query(ctx context.Context, db *store.DB, text string, f Filters, limit, offset int, snippet bool) (*Page, error) {
	if strings.TrimSpace(text) == "" {
		p, err := List(ctx, db, f, "starred", false, limit, offset)
		if p != nil {
			p.Mode = "none"
		}
		return p, err
	}
	w, args, err := f.where(ctx, db)
	if err != nil {
		return nil, err
	}
	p, err := runFTS(ctx, db, text, w, args, limit, offset, snippet)
	if err == nil {
		p.Mode = "fts5"
		return p, nil
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	lit := Literal(text)
	if lit == "" {
		return nil, apperr.New(apperr.BadQuery, "The query has no searchable terms.").WithDetail(err.Error())
	}
	p, err2 := runFTS(ctx, db, lit, w, args, limit, offset, snippet)
	if err2 != nil {
		return nil, apperr.New(apperr.BadQuery, "The query failed in fts5 and literal mode: %s", err2.Error()).WithHint(err2.Error())
	}
	p.Mode, p.Error = "literal", err.Error()
	return p, nil
}

func runFTS(ctx context.Context, db *store.DB, match string, w []string, args []any, limit, offset int, snippet bool) (*Page, error) {
	pred := and(w)
	p := &Page{}
	countArgs := append([]any{match}, args...)
	if err := db.QueryRowContext(ctx, `SELECT count(*) FROM repos_fts JOIN repos_v r ON r.id = repos_fts.rowid
		WHERE repos_fts MATCH ? AND `+pred, countArgs...).Scan(&p.Total); err != nil {
		return nil, err
	}
	lim := limit
	if lim <= 0 {
		lim = -1
	}
	top := `WITH top AS MATERIALIZED (
		SELECT repos_fts.rowid AS id, bm25(repos_fts, 10.0, 4.0, 6.0, 1.0) AS score
		FROM repos_fts JOIN repos_v r ON r.id = repos_fts.rowid
		WHERE repos_fts MATCH ?1 AND ` + numbered(pred, 4) + `
		ORDER BY score, repos_fts.rowid LIMIT ?2 OFFSET ?3) `
	var q string
	if snippet {
		q = top + `SELECT ` + store.RepoCols + `, top.score, s.snip
		FROM top JOIN repos_v r ON r.id = top.id
		JOIN (SELECT rowid AS id, snippet(repos_fts, -1, '«', '»', '…', 16) AS snip
		      FROM repos_fts WHERE repos_fts MATCH ?1 AND rowid IN (SELECT id FROM top)) s ON s.id = top.id
		ORDER BY top.score, top.id`
	} else {
		q = top + `SELECT ` + store.RepoCols + `, top.score, NULL
		FROM top JOIN repos_v r ON r.id = top.id ORDER BY top.score, top.id`
	}
	rows, err := db.QueryContext(ctx, q, append([]any{match, lim, offset}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var score float64
		var snip *string
		r, err := store.ScanRepo(rows, &score, &snip)
		if err != nil {
			return nil, err
		}
		r.Score = score
		if snip != nil {
			s := strings.Join(strings.Fields(*snip), " ")
			r.Snippet = &s
		}
		p.Items = append(p.Items, r)
	}
	return p, rows.Err()
}

// numbered rewrites the n-th and later "?" placeholders as ?N, ?N+1, … so they
// can follow the numbered ?1-?3 of the FTS statement.
func numbered(pred string, from int) string {
	var b strings.Builder
	n := from
	for _, c := range pred {
		if c == '?' {
			fmt.Fprintf(&b, "?%d", n)
			n++
			continue
		}
		b.WriteRune(c)
	}
	return b.String()
}
