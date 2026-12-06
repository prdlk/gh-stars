package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/cli/go-gh/v2/pkg/browser"
	"github.com/cli/go-gh/v2/pkg/repository"
	"github.com/spf13/cobra"

	"github.com/prdlk/gh-stars/internal/apperr"
	"github.com/prdlk/gh-stars/internal/clock"
	"github.com/prdlk/gh-stars/internal/ghapi"
	"github.com/prdlk/gh-stars/internal/paths"
	"github.com/prdlk/gh-stars/internal/store"
	"github.com/prdlk/gh-stars/internal/syncer"
	"github.com/prdlk/gh-stars/internal/tui"
)

// fetched is one repository as fetch shows it.
type fetched struct {
	repo           store.Repo
	readme         *store.ReadmeWrite // README of an API-sourced repository
	stored         *store.StoredReadme
	classification *store.Classification
	starred        bool
	source         string // db or api
}

func (f *fetched) readmeText() string {
	switch {
	case f.stored != nil:
		return f.stored.Text
	case f.readme != nil:
		return f.readme.Text
	}
	return ""
}

func (f *fetched) readmeMeta() (path, sha, status any, truncated bool) {
	switch {
	case f.stored != nil:
		return nilIfEmpty(f.stored.Path), nilIfEmpty(f.stored.SHA), f.stored.Status, f.stored.Truncated
	case f.readme != nil:
		return nullable(f.readme.Path), nullable(f.readme.SHA), f.readme.Status, f.readme.Truncated
	}
	return nil, nil, "missing", false
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func (f *fetched) json() obj {
	o := obj{{"schema_version", schemaVersion}}
	all, _ := resolveFields("all", false)
	o = append(o, itemObj(&f.repo, all)...)
	path, sha, status, trunc := f.readmeMeta()
	var class any
	if f.classification != nil {
		class = f.classification
	}
	return append(o, kv{"readme", f.readmeText()}, kv{"readme_path", path}, kv{"readme_sha", sha},
		kv{"readme_status", status}, kv{"readme_truncated", trunc}, kv{"classification", class},
		kv{"starred", f.starred}, kv{"source", f.source})
}

// loadStored reads a stored repository with its README and labels.
func loadStored(ctx context.Context, db *store.DB, r *store.Repo) (*fetched, error) {
	repos := []store.Repo{*r}
	if err := db.LoadLabels(ctx, repos); err != nil {
		return nil, err
	}
	f := &fetched{repo: repos[0], starred: r.UnstarredAt == nil, source: "db"}
	var err error
	if f.stored, err = db.Readme(ctx, r.ID); err != nil {
		return nil, err
	}
	if f.classification, err = db.ClassificationOf(ctx, r.ID); err != nil {
		return nil, err
	}
	return f, nil
}

func repoFromAPI(full ghapi.RepoFull, now time.Time) store.Repo {
	langs := make([]store.Lang, 0, len(full.Languages))
	for _, l := range full.Languages {
		langs = append(langs, store.Lang{Name: l.Name, Bytes: l.Bytes})
	}
	lj, _ := json.Marshal(langs)
	db := full.DatabaseID
	return store.Repo{
		NodeID: full.NodeID, DatabaseID: &db, NameWithOwner: full.NameWithOwner, Owner: full.Owner, Name: full.Name,
		URL: full.URL, Description: nonEmpty(full.Description), HomepageURL: nonEmpty(full.HomepageURL),
		StargazerCount: full.StargazerCount, ForkCount: full.ForkCount, PrimaryLanguage: full.PrimaryLanguage,
		LanguagesJSON: string(lj), TopicsText: strings.Join(full.Topics, " "), LicenseSPDX: full.LicenseSPDX,
		IsArchived: full.IsArchived, IsFork: full.IsFork, IsPrivate: full.IsPrivate, DefaultBranch: full.DefaultBranch,
		CreatedAt: full.CreatedAt, PushedAt: full.PushedAt, LastCommitAt: full.LastCommitAt, ReleaseTag: full.ReleaseTag,
		ReleaseAt: full.ReleaseAt, Activity: store.Activity(full.IsArchived, full.LastCommitAt, full.PushedAt, now),
		Categories: []string{}, Domains: []string{},
	}
}

func nonEmpty(p *string) *string {
	if p == nil || strings.TrimSpace(*p) == "" {
		return nil
	}
	return p
}

// apiReadme returns the README of an API result: the GraphQL blob, or the REST fallback.
func apiReadme(ctx context.Context, c *ghapi.Client, full ghapi.RepoFull, etag string) (*store.ReadmeWrite, error) {
	if full.Readme != nil {
		return syncer.BlobReadme(full.Readme), nil
	}
	res, err := c.Readme(ctx, full.Owner, full.Name, etag)
	if err != nil {
		return nil, err
	}
	return syncer.RESTReadme(res), nil
}

type fetcher struct {
	acct   paths.Account
	db     *store.DB // read-only; nil when there is no database
	client *ghapi.Client
}

func (ft *fetcher) api(host string) (*ghapi.Client, error) {
	if ft.client != nil {
		return ft.client, nil
	}
	c, err := ghapi.New(host, clock.Real{})
	ft.client = c
	return c, err
}

// refresh reads a stored repository from the API and rewrites its row.
func (ft *fetcher) refresh(ctx context.Context, host string, r *store.Repo) (*fetched, error) {
	c, err := ft.api(host)
	if err != nil {
		return nil, err
	}
	full, err := c.Repo(ctx, r.Owner, r.Name)
	if err != nil {
		return nil, err
	}
	var etag string
	if ft.db != nil {
		if m, _ := ft.db.Readme(ctx, r.ID); m != nil && m.ETag != nil {
			etag = *m.ETag
		}
	}
	rm, err := apiReadme(ctx, c, full, etag)
	if err != nil {
		return nil, err
	}
	rw, err := store.OpenRW(ctx, ft.acct.DBPath())
	if err != nil {
		return nil, err
	}
	defer rw.Close()
	now := time.Now()
	if err := rw.UpdateRepoFields(ctx, r.ID, store.RepoFields{
		NameWithOwner: full.NameWithOwner, Owner: full.Owner, Name: full.Name, URL: full.URL,
		Description: nonEmpty(full.Description), Homepage: nonEmpty(full.HomepageURL), Stars: full.StargazerCount,
		Forks: full.ForkCount, Topics: full.Topics, License: full.LicenseSPDX, Archived: full.IsArchived,
		Fork: full.IsFork, Private: full.IsPrivate, PushedAt: full.PushedAt,
	}); err != nil {
		return nil, err
	}
	d := store.DetailWrite{PrimaryLanguage: full.PrimaryLanguage, ReleaseTag: full.ReleaseTag, ReleaseAt: full.ReleaseAt,
		DefaultBranch: full.DefaultBranch, LastCommitAt: full.LastCommitAt}
	for _, l := range full.Languages {
		d.Languages = append(d.Languages, store.Lang{Name: l.Name, Bytes: l.Bytes})
	}
	if _, err := rw.ApplyHydrate(ctx, r.ID, d, rm, now); err != nil {
		return nil, err
	}
	nr, err := rw.RepoByName(ctx, full.NameWithOwner)
	if err != nil || nr == nil {
		return nil, apperr.New(apperr.Internal, "refreshed row vanished")
	}
	return loadStored(ctx, rw, nr)
}

func (ft *fetcher) fromAPI(ctx context.Context, host, owner, name string) (*fetched, error) {
	c, err := ft.api(host)
	if err != nil {
		return nil, err
	}
	full, err := c.Repo(ctx, owner, name)
	if err != nil {
		return nil, err
	}
	rm, err := apiReadme(ctx, c, full, "")
	if err != nil {
		return nil, err
	}
	return &fetched{repo: repoFromAPI(full, time.Now()), readme: rm, starred: full.ViewerHasStarred, source: "api"}, nil
}

func newFetchCmd(s *ioStreams) *cobra.Command {
	var refresh bool
	cmd := &cobra.Command{
		Use:   "fetch <owner/repo>",
		Short: "Show one repository with its README",
		Long: `Show every stored field of a repository and its README, from the local
database. A repository that is not starred is read from the API, shown and
discarded. --refresh reads a stored repository from the API first.`,
		Args: func(cmd *cobra.Command, args []string) error {
			if len(args) != 1 {
				return apperr.New(apperr.Usage, "fetch takes one argument: owner/repo or a URL.")
			}
			return nil
		},
		RunE: run(func(cmd *cobra.Command, args []string) error {
			ctx := cmd.Context()
			ref, err := repository.Parse(args[0])
			if err != nil {
				return apperr.New(apperr.Usage, "%q is not owner/repo or a repository URL.", args[0])
			}
			host := paths.Host()
			if ref.Host != "" && !strings.EqualFold(ref.Host, host) && os.Getenv(paths.EnvFixtures) == "" {
				host = ref.Host
			}
			ft := &fetcher{}
			if acct, ok, err := paths.Resolve(); err == nil && ok && strings.EqualFold(acct.Host, host) && store.Exists(acct.DBPath()) {
				ft.acct = acct
				if ft.db, err = store.OpenRO(ctx, acct.DBPath()); err != nil {
					return err
				}
				defer ft.db.Close()
			}
			nwo := ref.Owner + "/" + ref.Name
			var f *fetched
			var stored *store.Repo
			if ft.db != nil {
				if stored, err = ft.db.RepoByName(ctx, nwo); err != nil {
					return err
				}
			}
			switch {
			case stored != nil && !refresh:
				f, err = loadStored(ctx, ft.db, stored)
			case stored != nil:
				f, err = ft.refresh(ctx, host, stored)
			default:
				f, err = ft.fromAPI(ctx, host, ref.Owner, ref.Name)
				if err != nil && ft.db == nil && !apperr.Is(err, apperr.NotFound) {
					return apperr.New(apperr.NotSynced, "No local database, and the API call failed: %v", err).WithHint("Run: gh stars sync")
				}
			}
			if err != nil {
				return err
			}
			switch {
			case s.jsonOut:
				return s.emitJSON(f.json())
			case s.tui():
				return tui.RunFetch(ctx, s.in, s.out, toDetail(f), tui.FetchOptions{
					Refresh: fetchRefresher(ft, host),
					Open:    openURL(s),
				})
			}
			return printFetch(s, f)
		}),
	}
	cmd.Flags().BoolVar(&refresh, "refresh", false, "Read the repository from the API and update the stored row first")
	return cmd
}

func toDetail(f *fetched) *tui.Detail {
	path, _, _, _ := f.readmeMeta()
	p, _ := path.(string)
	return &tui.Detail{Repo: f.repo, Readme: f.readmeText(), ReadmePath: p, Starred: f.starred}
}

// fetchRefresher is the `r` key of the fetch view: --refresh for stored rows,
// a new API read otherwise.
func fetchRefresher(ft *fetcher, host string) func(ctx context.Context, d *tui.Detail) (*tui.Detail, error) {
	return func(ctx context.Context, d *tui.Detail) (*tui.Detail, error) {
		var f *fetched
		var err error
		if d.Repo.ID != 0 && ft.db != nil {
			f, err = ft.refresh(ctx, host, &d.Repo)
		} else {
			f, err = ft.fromAPI(ctx, host, d.Repo.Owner, d.Repo.Name)
		}
		if err != nil {
			return nil, err
		}
		return toDetail(f), nil
	}
}

func openURL(s *ioStreams) func(string) error {
	return func(u string) error {
		return browser.New("", s.errOut, s.errOut).Browse(u)
	}
}

func printFetch(s *ioStreams, f *fetched) error {
	r := &f.repo
	langs := make([]string, 0)
	for _, l := range r.Languages() {
		langs = append(langs, l.Name)
	}
	lines := []kv{
		{"repository", r.NameWithOwner}, {"url", r.URL}, {"description", str(r.Description)},
		{"homepage", str(r.HomepageURL)}, {"stars", r.StargazerCount}, {"forks", r.ForkCount},
		{"language", str(r.PrimaryLanguage)}, {"languages", strings.Join(langs, ", ")},
		{"topics", strings.Join(r.Topics(), ", ")}, {"license", str(r.LicenseSPDX)}, {"activity", r.Activity},
		{"last_commit", str(r.LastCommitAt)}, {"release", strings.TrimSpace(str(r.ReleaseTag) + " " + str(r.ReleaseAt))},
		{"category", strings.Join(r.Categories, ", ")}, {"domains", strings.Join(r.Domains, ", ")},
		{"starred", f.starred}, {"starred_at", r.StarredAt}, {"source", f.source},
	}
	for _, l := range lines {
		fmt.Fprintf(s.out, "%s: %s\n", l.K, clean(scalar(l.V)))
	}
	fmt.Fprintln(s.out)
	_, err := fmt.Fprint(s.out, f.readmeText())
	return err
}
