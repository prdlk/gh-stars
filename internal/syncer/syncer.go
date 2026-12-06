// Package syncer runs a sync: the REST list pass, the removed-star check, the
// GraphQL hydrate and the classify step (PLAN.md section 4.2).
package syncer

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/prdlk/gh-stars/internal/apperr"
	"github.com/prdlk/gh-stars/internal/classify"
	"github.com/prdlk/gh-stars/internal/clock"
	"github.com/prdlk/gh-stars/internal/ghapi"
	"github.com/prdlk/gh-stars/internal/paths"
	"github.com/prdlk/gh-stars/internal/store"
)

// ReadmeMaxBytes is where stored README text is cut.
const ReadmeMaxBytes = 262144

// Options control one sync.
type Options struct {
	Trigger  string // manual or service
	Full     bool
	NoReadme bool
	// Classify runs after the hydrate phase; its result goes in the summary. May be nil.
	Classify func(ctx context.Context, db *store.DB) (any, error)
	// Progress receives phase progress; total is -1 when unknown. May be nil.
	Progress func(phase string, done, total int)
	Clock    clock.Clock
}

// Summary is the JSON summary of a sync (PLAN.md section 7).
type Summary struct {
	SchemaVersion int    `json:"schema_version"`
	RunID         int64  `json:"run_id"`
	Status        string `json:"status"`
	Resumed       bool   `json:"resumed"`
	DurationMS    int64  `json:"duration_ms"`
	Stars         struct {
		Total     int `json:"total"`
		Seen      int `json:"seen"`
		Added     int `json:"added"`
		Restarred int `json:"restarred"`
		Unstarred int `json:"unstarred"`
	} `json:"stars"`
	Hydrate struct {
		Hydrated int `json:"hydrated"`
		Failed   int `json:"failed"`
	} `json:"hydrate"`
	Readmes struct {
		Fetched int `json:"fetched"`
		Changed int `json:"changed"`
		Missing int `json:"missing"`
	} `json:"readmes"`
	Classify any `json:"classify"`
	Requests struct {
		REST    int `json:"rest"`
		GraphQL int `json:"graphql"`
	} `json:"requests"`
	RateLimit struct {
		RESTRemaining    *int `json:"rest_remaining"`
		GraphQLRemaining *int `json:"graphql_remaining"`
	} `json:"rate_limit"`
	Host  string `json:"host"`
	Login string `json:"login"`
}

// Counter is implemented by clients that count their requests.
type Counter interface {
	Remaining() (rest, graphql int)
}

type requestCounter interface {
	Counts() (rest, graphql int)
}

type runner struct {
	api   ghapi.API
	db    *store.DB
	opts  Options
	clk   clock.Clock
	run   store.SyncRun
	sum   *Summary
	phase string
}

// Run syncs the viewer's stars of host into dir. On a rate limit it returns the
// summary of the partial run together with the error.
func Run(ctx context.Context, dir, host string, api ghapi.API, opts Options) (*Summary, error) {
	clk := opts.Clock
	if clk == nil {
		clk = clock.Real{}
	}
	start := clk.Now()
	login, err := api.Viewer(ctx)
	if err != nil {
		return nil, err
	}
	acct := paths.Account{Dir: dir, Host: host, Login: login}
	unlock, err := store.TryLock(acct.SyncLock(), "sync")
	if err != nil {
		return nil, err
	}
	defer unlock()
	db, err := store.OpenRW(ctx, acct.DBPath())
	if err != nil {
		return nil, err
	}
	defer db.Close()
	for k, v := range map[string]string{"host": host, "login": login} {
		if err := db.SetMeta(ctx, k, v); err != nil {
			return nil, err
		}
	}
	if v, _ := db.Meta(ctx, "created_at"); v == "" {
		if err := db.SetMeta(ctx, "created_at", clock.Stamp(start)); err != nil {
			return nil, err
		}
	}
	if err := paths.WriteCurrent(dir, host, login); err != nil {
		return nil, err
	}
	if err := classify.RefreshExcerpts(ctx, db); err != nil {
		return nil, err
	}

	trigger := opts.Trigger
	if trigger == "" {
		trigger = "manual"
	}
	run, resumed, err := db.StartRun(ctx, trigger, clk.Now())
	if err != nil {
		return nil, err
	}
	sum := &Summary{SchemaVersion: 1, RunID: run.ID, Resumed: resumed, Host: host, Login: login}
	r := &runner{api: api, db: db, opts: opts, clk: clk, run: run, sum: sum, phase: "list"}

	runErr := r.phases(ctx)

	// Record the outcome even when ctx was cancelled.
	bg := context.WithoutCancel(ctx)
	if rc, ok := api.(requestCounter); ok {
		sum.Requests.REST, sum.Requests.GraphQL = rc.Counts()
		_ = db.AddRunCounts(bg, run.ID, store.RunCounts{RequestsREST: sum.Requests.REST, RequestsGraphQL: sum.Requests.GraphQL})
	}
	if c, ok := api.(Counter); ok {
		rest, gql := c.Remaining()
		if rest >= 0 {
			sum.RateLimit.RESTRemaining = &rest
		}
		if gql >= 0 {
			sum.RateLimit.GraphQLRemaining = &gql
		}
	}
	final, _ := db.Run(bg, run.ID)
	sum.Stars.Seen, sum.Stars.Added, sum.Stars.Restarred, sum.Stars.Unstarred = final.Seen, final.Added, final.Restarred, final.Unstarred
	_ = db.QueryRowContext(bg, `SELECT count(*) FROM repos WHERE unstarred_at IS NULL`).Scan(&sum.Stars.Total)

	status, phase, code, msg := "ok", "done", "", ""
	switch {
	case runErr == nil && sum.Hydrate.Failed > 0:
		status = "partial"
	case runErr != nil:
		e := apperr.As(runErr)
		status, phase, code, msg = "failed", r.phase, string(e.Code), e.Error()
		if e.Code == apperr.RateLimited {
			status = "partial"
		}
	}
	sum.Status = status
	sum.DurationMS = clk.Now().Sub(start).Milliseconds()
	if err := db.FinishRun(bg, run.ID, status, phase, code, msg, clk.Now()); err != nil && runErr == nil {
		runErr = err
	}
	if runErr != nil && apperr.As(runErr).Code != apperr.RateLimited {
		return nil, runErr
	}
	return sum, runErr
}

func (r *runner) setPhase(ctx context.Context, p string) error {
	r.phase = p
	return r.db.SetPhase(ctx, r.run.ID, p)
}

func (r *runner) progress(done, total int) {
	if r.opts.Progress != nil {
		r.opts.Progress(r.phase, done, total)
	}
}

func (r *runner) phases(ctx context.Context) error {
	if err := r.list(ctx); err != nil {
		return err
	}
	if err := r.setPhase(ctx, "verify"); err != nil {
		return err
	}
	if err := r.verify(ctx); err != nil {
		return err
	}
	if err := r.setPhase(ctx, "hydrate"); err != nil {
		return err
	}
	if err := r.hydrate(ctx); err != nil {
		return err
	}
	if r.opts.Classify != nil {
		if err := r.setPhase(ctx, "classify"); err != nil {
			return err
		}
		res, err := r.opts.Classify(ctx, r.db)
		r.sum.Classify = res
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *runner) list(ctx context.Context) error {
	seen := 0
	for page := r.run.ListNextPage; ; page++ {
		p, err := r.api.StarredPage(ctx, page)
		if err != nil {
			return err
		}
		items := make([]store.ListItem, 0, len(p.Items))
		for _, s := range p.Items {
			items = append(items, toListItem(s))
		}
		c, err := r.db.ApplyListPage(ctx, r.run.ID, page, items, r.clk.Now())
		if err != nil {
			return err
		}
		seen += c.Seen
		r.progress(seen, -1)
		if !p.HasNext || len(p.Items) == 0 {
			break
		}
	}
	return r.db.ListDone(ctx, r.clk.Now())
}

func nullIfEmpty(s *string) *string {
	if s == nil || strings.TrimSpace(*s) == "" {
		return nil
	}
	return s
}

func toListItem(s ghapi.Star) store.ListItem {
	rr := s.Repo
	it := store.ListItem{
		NodeID: rr.NodeID, DatabaseID: rr.ID, NameWithOwner: rr.FullName, Owner: rr.Owner.Login, Name: rr.Name,
		URL: rr.HTMLURL, Description: nullIfEmpty(rr.Description), Homepage: nullIfEmpty(rr.Homepage),
		StarredAt: s.StarredAt, Stars: rr.StargazersCount, Forks: rr.ForksCount, Language: nullIfEmpty(rr.Language),
		Topics: rr.Topics, Archived: rr.Archived, Fork: rr.Fork, Private: rr.Private,
		CreatedAt: rr.CreatedAt, PushedAt: rr.PushedAt,
	}
	if rr.License != nil && rr.License.SPDXID != "" {
		it.License = &rr.License.SPDXID
	}
	if rr.DefaultBranch != "" {
		it.DefaultBranch = &rr.DefaultBranch
	}
	return it
}

func (r *runner) verify(ctx context.Context) error {
	ids, err := r.db.Unverified(ctx, r.run.ID)
	if err != nil {
		return err
	}
	for i := 0; i < len(ids); i += 100 {
		batch := ids[i:min(i+100, len(ids))]
		state, err := r.api.StarredState(ctx, batch)
		if err != nil {
			return err
		}
		if _, err := r.db.ApplyStarredState(ctx, r.run.ID, batch, state, r.clk.Now()); err != nil {
			return err
		}
		r.progress(i+len(batch), len(ids))
	}
	return nil
}

const (
	batchStart = 25
	batchMax   = 50
	batchStep  = 5
	// fastBatch is "under 3 s" of request time plus the 0.4x pacing sleep the client adds.
	fastBatch = 4200 * time.Millisecond
)

func (r *runner) hydrate(ctx context.Context) error {
	targets, err := r.db.HydrateTargets(ctx, r.clk.Now(), r.opts.Full, r.opts.NoReadme)
	if err != nil {
		return err
	}
	var withReadme, without []store.HydrateTarget
	for _, t := range targets {
		if t.NeedReadme {
			withReadme = append(withReadme, t)
		} else {
			without = append(without, t)
		}
	}
	total, done := len(targets), 0
	size, streak := batchStart, 0
	for _, group := range []struct {
		ts     []store.HydrateTarget
		readme bool
	}{{withReadme, true}, {without, false}} {
		queue := group.ts
		fails := map[string]int{}
		for len(queue) > 0 {
			n := min(size, len(queue))
			batch := queue[:n]
			ids := make([]string, n)
			for i, t := range batch {
				ids[i] = t.NodeID
			}
			t0 := r.clk.Now()
			page, err := r.api.Hydrate(ctx, ids, group.readme)
			if errors.Is(err, ghapi.ErrTimeout) {
				streak = 0
				if size > 1 {
					size = max(1, size/2)
					continue
				}
				fails[ids[0]]++
				if fails[ids[0]] >= 2 {
					r.sum.Hydrate.Failed++
					_ = r.db.AddRunCounts(ctx, r.run.ID, store.RunCounts{HydrateFailed: 1})
					queue = queue[1:]
					done++
				}
				continue
			}
			if err != nil {
				return err
			}
			if r.clk.Now().Sub(t0) < fastBatch {
				if streak++; streak >= 4 {
					size, streak = min(batchMax, size+batchStep), 0
				}
			} else {
				streak = 0
			}
			if err := r.applyBatch(ctx, batch, page, group.readme); err != nil {
				return err
			}
			queue = queue[n:]
			done += n
			r.progress(done, total)
		}
	}
	return nil
}

func (r *runner) applyBatch(ctx context.Context, batch []store.HydrateTarget, page ghapi.HydratePage, readme bool) error {
	var gone []int64
	var counts store.RunCounts
	for _, t := range batch {
		d, ok := page.Found[t.NodeID]
		if !ok {
			gone = append(gone, t.ID)
			continue
		}
		var rm *store.ReadmeWrite
		if readme && t.NeedReadme {
			var err error
			rm, err = r.readme(ctx, t, d.Readme)
			if err != nil {
				return err
			}
			counts.ReadmesFetched++
			if rm.Status == "missing" {
				r.sum.Readmes.Missing++
			}
		}
		changed, err := r.db.ApplyHydrate(ctx, t.ID, toDetailWrite(d), rm, r.clk.Now())
		if err != nil {
			return err
		}
		counts.Hydrated++
		if changed {
			counts.ReadmesChanged++
		}
	}
	if len(gone) > 0 {
		if err := r.db.MarkGone(ctx, gone, r.clk.Now()); err != nil {
			return err
		}
		counts.Unstarred = len(gone)
	}
	r.sum.Hydrate.Hydrated += counts.Hydrated
	r.sum.Readmes.Fetched += counts.ReadmesFetched
	r.sum.Readmes.Changed += counts.ReadmesChanged
	return r.db.AddRunCounts(ctx, r.run.ID, counts)
}

func toDetailWrite(d ghapi.Detail) store.DetailWrite {
	w := store.DetailWrite{PrimaryLanguage: d.PrimaryLanguage, ReleaseTag: d.ReleaseTag, ReleaseAt: d.ReleaseAt,
		DefaultBranch: d.DefaultBranch, LastCommitAt: d.LastCommitAt}
	for _, l := range d.Languages {
		w.Languages = append(w.Languages, store.Lang{Name: l.Name, Bytes: l.Bytes})
	}
	return w
}

// readme turns the GraphQL blob, or the REST fallback when none of the four
// names exists, into the row to store.
func (r *runner) readme(ctx context.Context, t store.HydrateTarget, b *ghapi.ReadmeBlob) (*store.ReadmeWrite, error) {
	if b != nil {
		return BlobReadme(b), nil
	}
	res, err := r.api.Readme(ctx, t.Owner, t.Name, t.ReadmeETag)
	if err != nil {
		return nil, err
	}
	return RESTReadme(res), nil
}

// BlobReadme converts a README found through GraphQL.
func BlobReadme(b *ghapi.ReadmeBlob) *store.ReadmeWrite {
	if b.IsBinary {
		return &store.ReadmeWrite{Status: "binary", Path: b.Path, SHA: b.OID, ByteSize: b.ByteSize}
	}
	text := classify.TruncateBytes(b.Text, ReadmeMaxBytes)
	return &store.ReadmeWrite{Status: "ok", Path: b.Path, SHA: b.OID, Text: text, Excerpt: classify.Clean(text),
		ByteSize: b.ByteSize, Truncated: b.IsTruncated || len(text) < len(b.Text)}
}

// RESTReadme converts a response of the REST README endpoint.
func RESTReadme(res ghapi.Readme) *store.ReadmeWrite {
	switch res.Status {
	case 304:
		return &store.ReadmeWrite{NotModified: true, ETag: res.ETag}
	case 404:
		return &store.ReadmeWrite{Status: "missing"}
	}
	full := string(res.Text)
	text := classify.TruncateBytes(full, ReadmeMaxBytes)
	return &store.ReadmeWrite{Status: "ok", SHA: BlobSHA(res.Text), ETag: res.ETag, Text: text,
		Excerpt: classify.Clean(text), ByteSize: int64(len(res.Text)), Truncated: len(text) < len(full)}
}

// BlobSHA is the git blob SHA-1 of b, equal to GraphQL Blob.oid.
func BlobSHA(b []byte) string {
	h := sha1.New()
	fmt.Fprintf(h, "blob %s\x00", strconv.Itoa(len(b)))
	h.Write(b)
	return hex.EncodeToString(h.Sum(nil))
}
