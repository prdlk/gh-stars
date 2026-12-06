package cli

import (
	"strings"

	"github.com/prdlk/gh-stars/internal/apperr"
	"github.com/prdlk/gh-stars/internal/store"
)

type field struct {
	name string
	get  func(r *store.Repo) any
}

func nilIfEmpty(p *string) any {
	if p == nil {
		return nil
	}
	return *p
}

// catalog is the field catalog of list and query in output order (PLAN.md section 10).
var catalog = []field{
	{"name_with_owner", func(r *store.Repo) any { return r.NameWithOwner }},
	{"description", func(r *store.Repo) any { return nilIfEmpty(r.Description) }},
	{"stargazer_count", func(r *store.Repo) any { return r.StargazerCount }},
	{"primary_language", func(r *store.Repo) any { return nilIfEmpty(r.PrimaryLanguage) }},
	{"topics", func(r *store.Repo) any { return r.Topics() }},
	{"activity", func(r *store.Repo) any { return r.Activity }},
	{"primary_category", func(r *store.Repo) any { return nilIfEmpty(r.PrimaryCategory) }},
	{"primary_domain", func(r *store.Repo) any { return nilIfEmpty(r.PrimaryDomain) }},
	{"starred_at", func(r *store.Repo) any { return nullable(r.StarredAt) }},
	{"score", func(r *store.Repo) any { return r.Score }},
	{"snippet", func(r *store.Repo) any { return nilIfEmpty(r.Snippet) }},
	{"node_id", func(r *store.Repo) any { return r.NodeID }},
	{"owner", func(r *store.Repo) any { return r.Owner }},
	{"name", func(r *store.Repo) any { return r.Name }},
	{"url", func(r *store.Repo) any { return r.URL }},
	{"homepage_url", func(r *store.Repo) any { return nilIfEmpty(r.HomepageURL) }},
	{"fork_count", func(r *store.Repo) any { return r.ForkCount }},
	{"languages", func(r *store.Repo) any { return r.Languages() }},
	{"license_spdx", func(r *store.Repo) any { return nilIfEmpty(r.LicenseSPDX) }},
	{"is_archived", func(r *store.Repo) any { return r.IsArchived }},
	{"is_fork", func(r *store.Repo) any { return r.IsFork }},
	{"is_private", func(r *store.Repo) any { return r.IsPrivate }},
	{"default_branch", func(r *store.Repo) any { return nilIfEmpty(r.DefaultBranch) }},
	{"created_at", func(r *store.Repo) any { return nilIfEmpty(r.CreatedAt) }},
	{"pushed_at", func(r *store.Repo) any { return nilIfEmpty(r.PushedAt) }},
	{"last_commit_at", func(r *store.Repo) any { return nilIfEmpty(r.LastCommitAt) }},
	{"release_tag", func(r *store.Repo) any { return nilIfEmpty(r.ReleaseTag) }},
	{"release_at", func(r *store.Repo) any { return nilIfEmpty(r.ReleaseAt) }},
	{"categories", func(r *store.Repo) any { return nonNil(r.Categories) }},
	{"domains", func(r *store.Repo) any { return nonNil(r.Domains) }},
	{"first_seen_at", func(r *store.Repo) any { return nullable(r.FirstSeenAt) }},
	{"synced_at", func(r *store.Repo) any { return nullable(r.SyncedAt) }},
	{"unstarred_at", func(r *store.Repo) any { return nilIfEmpty(r.UnstarredAt) }},
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

var defaultFields = []string{"name_with_owner", "description", "stargazer_count", "primary_language", "topics",
	"activity", "primary_category", "primary_domain", "starred_at"}

var queryOnly = map[string]bool{"score": true, "snippet": true}

// resolveFields parses --fields for list (query=false) or query.
func resolveFields(spec string, query bool) ([]field, error) {
	byName := make(map[string]field, len(catalog))
	var names []string
	for _, f := range catalog {
		if !query && queryOnly[f.name] {
			continue
		}
		byName[f.name] = f
		names = append(names, f.name)
	}
	var want []string
	switch strings.TrimSpace(spec) {
	case "":
		want = defaultFields
		if query {
			want = append(append([]string{}, defaultFields...), "score", "snippet")
		}
	case "all":
		want = names
	default:
		for _, n := range strings.Split(spec, ",") {
			if n = strings.TrimSpace(n); n != "" {
				want = append(want, n)
			}
		}
	}
	out := make([]field, 0, len(want))
	seen := map[string]bool{}
	for _, n := range want {
		f, ok := byName[n]
		if !ok {
			return nil, apperr.New(apperr.Usage, "Unknown field %q.", n).WithHint("Fields: " + strings.Join(names, ", "))
		}
		if !seen[n] {
			seen[n] = true
			out = append(out, f)
		}
	}
	return out, nil
}

func hasField(fs []field, name string) bool {
	for _, f := range fs {
		if f.name == name {
			return true
		}
	}
	return false
}

func itemObj(r *store.Repo, fs []field) obj {
	o := make(obj, len(fs))
	for i, f := range fs {
		o[i] = kv{f.name, f.get(r)}
	}
	return o
}
