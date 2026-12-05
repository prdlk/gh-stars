package ghapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"

	"github.com/prdlk/gh-stars/internal/apperr"
)

const hydrateQuery = `query Hydrate($ids: [ID!]!, $readme: Boolean!) {
  rateLimit { cost remaining resetAt }
  nodes(ids: $ids) {
    ... on Repository {
      id
      nameWithOwner
      viewerHasStarred
      pushedAt
      primaryLanguage { name }
      languages(first: 10, orderBy: {field: SIZE, direction: DESC}) { edges { size node { name } } }
      latestRelease { tagName publishedAt }
      defaultBranchRef { name target { ... on Commit { committedDate } } }
      r1: object(expression: "HEAD:README.md")  @include(if: $readme) { ...ReadmeBlob }
      r2: object(expression: "HEAD:readme.md")  @include(if: $readme) { ...ReadmeBlob }
      r3: object(expression: "HEAD:README.rst") @include(if: $readme) { ...ReadmeBlob }
      r4: object(expression: "HEAD:README")     @include(if: $readme) { ...ReadmeBlob }
    }
  }
}
fragment ReadmeBlob on Blob { oid byteSize isBinary isTruncated text }`

const repoQuery = `query Repo($owner: String!, $name: String!) {
  rateLimit { cost remaining resetAt }
  repository(owner: $owner, name: $name) {
    id databaseId nameWithOwner name owner { login } url description homepageUrl
    stargazerCount forkCount isArchived isFork isPrivate createdAt pushedAt viewerHasStarred
    primaryLanguage { name }
    languages(first: 10, orderBy: {field: SIZE, direction: DESC}) { edges { size node { name } } }
    repositoryTopics(first: 20) { nodes { topic { name } } }
    licenseInfo { spdxId }
    latestRelease { tagName publishedAt }
    defaultBranchRef { name target { ... on Commit { committedDate } } }
    r1: object(expression: "HEAD:README.md")  { ...ReadmeBlob }
    r2: object(expression: "HEAD:readme.md")  { ...ReadmeBlob }
    r3: object(expression: "HEAD:README.rst") { ...ReadmeBlob }
    r4: object(expression: "HEAD:README")     { ...ReadmeBlob }
  }
}
fragment ReadmeBlob on Blob { oid byteSize isBinary isTruncated text }`

// ReadmeNames are the four names the hydrate query tries, in order of preference.
var ReadmeNames = [4]string{"README.md", "readme.md", "README.rst", "README"}

type gqlBlob struct {
	OID         string  `json:"oid"`
	ByteSize    int64   `json:"byteSize"`
	IsBinary    bool    `json:"isBinary"`
	IsTruncated bool    `json:"isTruncated"`
	Text        *string `json:"text"`
}

type gqlRepo struct {
	ID               string  `json:"id"`
	NameWithOwner    string  `json:"nameWithOwner"`
	ViewerHasStarred bool    `json:"viewerHasStarred"`
	PushedAt         *string `json:"pushedAt"`
	PrimaryLanguage  *struct {
		Name string `json:"name"`
	} `json:"primaryLanguage"`
	Languages *struct {
		Edges []struct {
			Size int64 `json:"size"`
			Node struct {
				Name string `json:"name"`
			} `json:"node"`
		} `json:"edges"`
	} `json:"languages"`
	LatestRelease *struct {
		TagName     string  `json:"tagName"`
		PublishedAt *string `json:"publishedAt"`
	} `json:"latestRelease"`
	DefaultBranchRef *struct {
		Name   string `json:"name"`
		Target *struct {
			CommittedDate *string `json:"committedDate"`
		} `json:"target"`
	} `json:"defaultBranchRef"`
	R1 *gqlBlob `json:"r1"`
	R2 *gqlBlob `json:"r2"`
	R3 *gqlBlob `json:"r3"`
	R4 *gqlBlob `json:"r4"`

	// Repo query only.
	DatabaseID int64 `json:"databaseId"`
	Name       string
	Owner      struct {
		Login string `json:"login"`
	} `json:"owner"`
	URL              string  `json:"url"`
	Description      *string `json:"description"`
	HomepageURL      *string `json:"homepageUrl"`
	StargazerCount   int     `json:"stargazerCount"`
	ForkCount        int     `json:"forkCount"`
	IsArchived       bool    `json:"isArchived"`
	IsFork           bool    `json:"isFork"`
	IsPrivate        bool    `json:"isPrivate"`
	CreatedAt        *string `json:"createdAt"`
	RepositoryTopics struct {
		Nodes []struct {
			Topic struct {
				Name string `json:"name"`
			} `json:"topic"`
		} `json:"nodes"`
	} `json:"repositoryTopics"`
	LicenseInfo *struct {
		SpdxID string `json:"spdxId"`
	} `json:"licenseInfo"`
}

func (g *gqlRepo) detail() Detail {
	d := Detail{NodeID: g.ID, NameWithOwner: g.NameWithOwner, ViewerHasStarred: g.ViewerHasStarred, PushedAt: g.PushedAt}
	if g.PrimaryLanguage != nil {
		d.PrimaryLanguage = &g.PrimaryLanguage.Name
	}
	if g.Languages != nil {
		for _, e := range g.Languages.Edges {
			d.Languages = append(d.Languages, Lang{Name: e.Node.Name, Bytes: e.Size})
		}
	}
	if g.LatestRelease != nil {
		d.ReleaseTag = &g.LatestRelease.TagName
		d.ReleaseAt = g.LatestRelease.PublishedAt
	}
	if g.DefaultBranchRef != nil {
		d.DefaultBranch = &g.DefaultBranchRef.Name
		if g.DefaultBranchRef.Target != nil {
			d.LastCommitAt = g.DefaultBranchRef.Target.CommittedDate
		}
	}
	for i, b := range [4]*gqlBlob{g.R1, g.R2, g.R3, g.R4} {
		if b == nil {
			continue
		}
		rb := &ReadmeBlob{Path: ReadmeNames[i], OID: b.OID, ByteSize: b.ByteSize, IsBinary: b.IsBinary, IsTruncated: b.IsTruncated}
		if b.Text != nil && !b.IsBinary {
			rb.Text = *b.Text
		}
		d.Readme = rb
		break
	}
	return d
}

// Hydrate reads details, and with withReadme the README, of up to 50 repositories.
// A 502, 504 or timeout returns ErrTimeout so the caller can halve the batch.
func (c *Client) Hydrate(ctx context.Context, ids []string, withReadme bool) (HydratePage, error) {
	data, _, err := c.graphql(ctx, hydrateQuery, map[string]any{"ids": ids, "readme": withReadme}, true)
	if err != nil {
		return HydratePage{}, err
	}
	var d struct {
		Nodes []*gqlRepo `json:"nodes"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return HydratePage{}, apperr.New(apperr.API, "Hydrate: unreadable response: %v", err)
	}
	p := HydratePage{Found: make(map[string]Detail, len(ids))}
	for _, n := range d.Nodes {
		if n != nil && n.ID != "" {
			p.Found[n.ID] = n.detail()
		}
	}
	return p, nil
}

// Readme calls the REST README endpoint with the raw media type. A stored ETag
// makes the request conditional; 304 and 404 are results, not errors.
func (c *Client) Readme(ctx context.Context, owner, name, etag string) (Readme, error) {
	path := "repos/" + url.PathEscape(owner) + "/" + url.PathEscape(name) + "/readme"
	r, err := c.restGet(ctx, path, "application/vnd.github.raw+json", etag)
	if err != nil {
		return Readme{}, err
	}
	switch r.status {
	case http.StatusOK:
		return Readme{Status: 200, Text: r.body, ETag: r.header.Get("ETag")}, nil
	case http.StatusNotModified:
		return Readme{Status: 304, ETag: etag}, nil
	case http.StatusNotFound:
		return Readme{Status: 404}, nil
	}
	return Readme{}, apiError(r, "GET "+path)
}

// Repo reads one repository by name, for fetch. A missing repository is NotFound.
func (c *Client) Repo(ctx context.Context, owner, name string) (RepoFull, error) {
	data, errs, err := c.graphql(ctx, repoQuery, map[string]any{"owner": owner, "name": name}, false)
	if err != nil {
		return RepoFull{}, err
	}
	var d struct {
		Repository *gqlRepo `json:"repository"`
	}
	if err := json.Unmarshal(data, &d); err != nil {
		return RepoFull{}, apperr.New(apperr.API, "Repo: unreadable response: %v", err)
	}
	if d.Repository == nil || len(errs) > 0 && d.Repository.ID == "" {
		return RepoFull{}, apperr.New(apperr.NotFound, "Repository %s/%s does not exist or is not visible.", owner, name)
	}
	g := d.Repository
	r := RepoFull{
		Detail: g.detail(), DatabaseID: g.DatabaseID, Owner: g.Owner.Login, Name: g.Name, URL: g.URL,
		Description: g.Description, HomepageURL: g.HomepageURL, StargazerCount: g.StargazerCount,
		ForkCount: g.ForkCount, IsArchived: g.IsArchived, IsFork: g.IsFork, IsPrivate: g.IsPrivate, CreatedAt: g.CreatedAt,
	}
	for _, t := range g.RepositoryTopics.Nodes {
		r.Topics = append(r.Topics, t.Topic.Name)
	}
	if g.LicenseInfo != nil {
		r.LicenseSPDX = &g.LicenseInfo.SpdxID
	}
	return r, nil
}
